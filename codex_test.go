package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	codexTestParent  = "01888888-1111-4444-8888-111111111111"
	codexTestChild   = "01888888-2222-4444-8888-222222222222"
	codexTestArchive = "01888888-3333-4444-8888-333333333333"
)

func TestCodexAndPiShareIndex(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src := codexSource{home: dir, sqliteHome: dir}
	state := openCodexFixture(t, dir, "state_5.sqlite", `
		CREATE TABLE threads(id TEXT PRIMARY KEY, rollout_path TEXT, cwd TEXT, name TEXT, title TEXT,
		 updated_at_ms INTEGER, updated_at INTEGER, recency_at_ms INTEGER, archived INTEGER, source TEXT);
		CREATE TABLE thread_spawn_edges(child_thread_id TEXT PRIMARY KEY,parent_thread_id TEXT);`)
	history := openCodexFixture(t, dir, "thread_history_1.sqlite", `
		CREATE TABLE thread_history_projection_state(thread_id TEXT PRIMARY KEY,next_rollout_byte_offset INTEGER,next_rollout_ordinal INTEGER);
		CREATE TABLE thread_items(thread_id TEXT,item_type TEXT,item_json TEXT,created_at_ms INTEGER,rollout_ordinal INTEGER,item_id TEXT);`)
	child := filepath.Join(dir, "sessions", "2026", "11", "30", "rollout-child.jsonl")
	writeCodexRollout(t, child, codexTestChild, dir, nil,
		`{"type":"event_msg","timestamp":"2026-11-30T18:00:00Z","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"reply","content":[{"type":"Text","text":"linked fallbackterm"}]}}}`)
	execCodexFixture(t, state, `INSERT INTO threads VALUES
		(?,'',?,'Preferred title','Lower priority',1000,1,1000,0,'cli'),
		(?,?,?,'','Child',2000,2,2000,0,'{"subagent":{"thread_spawn":{}}}'),
		(?,'',?,'','Archived title',3000,3,3000,1,'cli')`,
		codexTestParent, dir, codexTestChild, child, dir, codexTestArchive, dir)
	execCodexFixture(t, state, `INSERT INTO thread_spawn_edges VALUES(?,?)`, codexTestChild, codexTestParent)
	execCodexFixture(t, history, `INSERT INTO thread_history_projection_state VALUES(?,5,1),(?,7,1),(?,9,1)`,
		codexTestParent, codexTestChild, codexTestArchive)
	execCodexFixture(t, history, `INSERT INTO thread_items VALUES
		(?,'userMessage','{"type":"userMessage","content":[{"type":"text","text":"combined question"},{"type":"image","text":"hidden payload"}]}',1001,1,'user'),
		(?,'agentMessage','{"type":"agentMessage","text":"projected reply"}',1002,2,'assistant'),
		(?,'reasoning','{"type":"reasoning","text":"hidden payload"}',1003,3,'reasoning'),
		(?,'agentMessage','{"type":"agentMessage","text":"archiveterm"}',3001,1,'assistant')`,
		codexTestParent, codexTestParent, codexTestParent, codexTestArchive)
	db, err := openIndex(ctx, filepath.Join(dir, "pesh.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pi := filepath.Join(dir, "pi")
	writeSession(t, filepath.Join(pi, "main.jsonl"), dir, "Pi title", "combined question", "Pi reply")
	sync := func() {
		t.Helper()
		if err := syncIndex(ctx, db, pi, dir, func(bool) {}); err != nil {
			t.Fatal(err)
		}
		if err := src.sync(ctx, db, func(bool) {}); err != nil {
			t.Fatal(err)
		}
	}
	search := func(query string, scope searchScope) []session {
		t.Helper()
		rows, err := searchSessions(ctx, db, query, scope)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	sync()
	if rows := search("combined question", searchScope{cwd: dir}); len(rows) != 2 || rows[0].Source != sourcePi || rows[1].Source != sourceCodex {
		t.Fatalf("combined search: %+v", rows)
	}
	if rows := search("", searchScope{source: sourceCodex}); len(rows) != 1 || rows[0].Title != "Preferred title" || rows[0].Origin != "cli" {
		t.Fatalf("Codex filter: %+v", rows)
	}
	for _, query := range []string{"", "combined question"} {
		if rows := search(query, searchScope{source: sourcePi}); len(rows) != 1 || rows[0].Source != sourcePi {
			t.Fatalf("Pi filter for %q: %+v", query, rows)
		}
	}
	if rows := search("hidden payload", searchScope{}); len(rows) != 0 {
		t.Fatalf("internal data indexed: %+v", rows)
	}
	if rows := search("archiveterm", searchScope{}); len(rows) != 0 {
		t.Fatalf("archive appeared by default: %+v", rows)
	}
	if rows := search("archiveterm", searchScope{includeArchive: true}); len(rows) != 1 || !rows[0].Archived {
		t.Fatalf("archive search: %+v", rows)
	} else if _, _, err := resumeInvocation(rows[0]); err == nil {
		t.Fatal("archive can be opened without unarchiving")
	}
	rows := search("fallbackterm", searchScope{})
	if len(rows) != 1 || rows[0].NativeID != codexTestParent || !rows[0].hasSubagentMatch {
		t.Fatalf("linked child match: %+v", rows)
	}
	parent := rows[0]
	data, err := previewSession(ctx, db, parent.ID, "fallbackterm", false)
	if err != nil || !data.onlySubagents || data.best != 1 || len(data.messages) != 2 ||
		data.messages[1].marked != "linked "+matchOpen+"fallbackterm"+matchClose {
		t.Fatalf("child preview: %+v (%v)", data, err)
	}
	name, args, err := resumeInvocation(parent)
	if err != nil || name != "codex" || !slices.Equal(args, []string{"resume", codexTestParent}) {
		t.Fatalf("resume invocation: %q %v (%v)", name, args, err)
	}
	if err := src.sync(ctx, db, func(bool) { t.Error("unchanged Codex threads were indexed again") }); err != nil {
		t.Fatal(err)
	}

	// Desktop threads can be stored with source=vscode. An origin-only
	// change must also update the existing indexed row and switch payload.
	execCodexFixture(t, state, `ALTER TABLE threads ADD COLUMN originator TEXT`)
	execCodexFixture(t, state, `UPDATE threads SET source='vscode',originator='Codex Desktop' WHERE id=?`, codexTestParent)
	sync()
	if rows := search("", searchScope{source: sourceCodex}); len(rows) != 1 || rows[0].ID != parent.ID || sessionOutput(rows[0]).Origin != "app" {
		t.Fatalf("updated Codex origin: %+v", rows)
	}

	// The history can change at the same display timestamp. Keep native and
	// index IDs when a rollout moves and the projected message changes.
	execCodexFixture(t, history, `UPDATE thread_items SET item_json='{"type":"agentMessage","text":"editedterm"}'
		WHERE thread_id=? AND item_type='agentMessage'`, codexTestParent)
	execCodexFixture(t, history, `UPDATE thread_history_projection_state SET next_rollout_ordinal=2 WHERE thread_id=?`, codexTestParent)
	execCodexFixture(t, state, `UPDATE threads SET rollout_path='moved',name='New title' WHERE id=?`, codexTestParent)
	sync()
	if rows := search("editedterm", searchScope{}); len(rows) != 1 || rows[0].ID != parent.ID || rows[0].Title != "New title" {
		t.Fatalf("updated thread: %+v", rows)
	}
	if rows := search("projected reply", searchScope{}); len(rows) != 0 {
		t.Fatalf("stale projected text: %+v", rows)
	}
	longTitle := strings.Repeat("界", maxDisplayTitleRunes) + " Codex title tail"
	execCodexFixture(t, state, `UPDATE threads SET name=? WHERE id=?`, longTitle, codexTestParent)
	sync()
	if rows := search("Codex title tail", searchScope{}); len(rows) != 1 ||
		rows[0].ID != parent.ID || rows[0].Title != strings.Repeat("界", maxDisplayTitleRunes-1)+"…" {
		t.Fatalf("renamed Codex title did not keep its searchable tail: %+v", rows)
	}
	execCodexFixture(t, state, `DELETE FROM threads WHERE id IN (?,?)`, codexTestChild, codexTestParent)
	sync()
	if rows := search("combined question", searchScope{}); len(rows) != 1 || rows[0].Source != sourcePi {
		t.Fatalf("Codex deletion affected shared index: %+v", rows)
	}
}

func TestCodexRolloutCompatibility(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src := codexSource{home: dir, sqliteHome: dir}
	path := filepath.Join(dir, "sessions", "2026", "11", "30", "rollout-legacy.jsonl")
	writeCodexRollout(t, path, codexTestParent, dir, "cli",
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hidden injection"}]}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"keep visible prompt"}}`,
		`{"type":"event_msg","payload":{"type":"agent_message","message":"keep visible reply"}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"discarded turn"}}`,
		`{"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`)
	file := filepath.Join(dir, "session_index.jsonl")
	if err := os.WriteFile(file, []byte(`{"id":"`+codexTestParent+`","thread_name":"Preferred name"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := openIndex(ctx, filepath.Join(dir, "pesh.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := src.sync(ctx, db, func(bool) {}); err != nil {
		t.Fatal(err)
	}
	rows, err := searchSessions(ctx, db, "visible", searchScope{})
	if err != nil || len(rows) != 1 || rows[0].Title != "Preferred name" {
		t.Fatalf("legacy search: %+v (%v)", rows, err)
	}
	for _, query := range []string{"hidden injection", "discarded turn"} {
		rows, err := searchSessions(ctx, db, query, searchScope{})
		if err != nil || len(rows) != 0 {
			t.Fatalf("unexpected legacy text: %+v (%v)", rows, err)
		}
	}
}

func openCodexFixture(t *testing.T, dir, name, schema string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	execCodexFixture(t, db, schema)
	return db
}

func execCodexFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func writeCodexRollout(t *testing.T, path, id, cwd string, source any, events ...string) {
	t.Helper()
	head, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": id, "cwd": cwd, "source": source}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(string(head)+"\n"+strings.Join(events, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}
