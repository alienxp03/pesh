package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSession(t *testing.T, path, cwd, name, prompt, reply string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, row := range []any{
		map[string]any{"type": "session", "cwd": cwd},
		map[string]any{"type": "session_info", "name": name},
		map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": prompt}},
		map[string]any{"type": "message", "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "thinking", "thinking": "hidden thought"}, map[string]string{"type": "text", "text": reply}, map[string]string{"type": "toolCall", "text": "hidden call"}}}},
		map[string]any{"type": "message", "message": map[string]any{"role": "toolResult", "content": "hidden output"}},
	} {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestIndexSearchAndRefresh(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	db, err := openIndex(filepath.Join(tmp, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(tmp, "sessions")
	cwd := filepath.Join(tmp, "repo")
	a := filepath.Join(root, "--repo--", "a.jsonl")
	b := filepath.Join(root, "--repo-sub--", "b.jsonl")
	writeSession(t, a, cwd, "First session", "Where is the refund?", `Read the "REFUND" policy.`)
	writeSession(t, b, filepath.Join(cwd, "sub"), "Second session", "Question", "Refund due today")
	writeSession(t, filepath.Join(root, "archive", "c.jsonl"), cwd, "Not active", "Ignored", "Refund")
	now := time.Now()
	if err := os.Chtimes(b, now.Add(time.Second), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	sync := func() {
		t.Helper()
		if err := syncIndex(ctx, db, root, cwd, func(bool) {}); err != nil {
			t.Fatal(err)
		}
	}
	search := func(scope, q string) []session {
		t.Helper()
		rows, err := searchSessions(ctx, db, scope, q)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	sync()
	if rows := search("", "refund"); len(rows) != 2 || rows[0].Path != b {
		t.Fatalf("global order/count: %v", rows)
	}
	if rows := search(cwd, ""); len(rows) != 1 || rows[0].Path != a {
		t.Fatalf("exact scope: %v", rows)
	}
	for _, q := range []string{"hidden", "re", "zzz"} {
		if rows := search("", q); len(rows) != 0 {
			t.Fatalf("unexpected hit for %q", q)
		}
	}
	rows := search("", `"refund"`)
	if len(rows) != 1 || rows[0].Path != a {
		t.Fatalf("literal quote match: %v", rows)
	}
	preview, err := previewSession(ctx, db, rows[0].ID, `"refund"`)
	if err != nil || len(preview.messages) != 2 || preview.best != 1 ||
		!strings.Contains(preview.messages[1].marked, matchOpen+`"REFUND"`+matchClose) || preview.messages[0].text != "Where is the refund?" {
		t.Fatalf("preview %+v, %v", preview, err)
	}
	preview, err = previewSession(ctx, db, rows[0].ID, "refund")
	if err != nil || len(preview.messages) != 2 || !strings.Contains(preview.messages[0].marked, matchOpen+"refund"+matchClose) ||
		!strings.Contains(preview.messages[1].marked, matchOpen+"REFUND"+matchClose) {
		t.Fatalf("all highlights %+v, %v", preview, err)
	}
	preview, err = previewSession(ctx, db, rows[0].ID, "first session")
	if err != nil || preview.matchedTitle != matchOpen+"First session"+matchClose || preview.best != -1 || len(preview.messages) != 2 {
		t.Fatalf("title match %+v, %v", preview, err)
	}
	preview, err = previewSession(ctx, db, rows[0].ID, "")
	if err != nil || len(preview.messages) != 2 || preview.messages[0].role != "user" || preview.messages[1].role != "assistant" || strings.Contains(preview.messages[1].text, "hidden") {
		t.Fatalf("conversation %+v, %v", preview, err)
	}
	writeSession(t, a, cwd, "Renamed", "Status?", "All clear now")
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	sync()
	if rows := search("", "refund"); len(rows) != 0 {
		t.Fatalf("stale hits: %v", rows)
	}
	if rows := search("", "Renamed"); len(rows) != 1 || rows[0].Title != "Renamed" {
		t.Fatalf("renamed hit: %v", rows)
	}
}

func TestMessageTimesBackfillPreservesSearchRows(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "time.jsonl")
	const user = "A refund question"
	const reply = "A refund answer"
	const first = `{"type":"session","cwd":"/demo"}` + "\n" +
		`{"type":"message","timestamp":"2026-11-30T17:19:23.456Z","message":{"role":"user","content":"A refund question"}}` + "\n" +
		`{"type":"message","timestamp":"not a timestamp","message":{"role":"assistant","timestamp":1796059290000,"content":"A refund answer"}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "legacy.sqlite")
	legacy, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO sessions(id,path,cwd,title,mtime,size) VALUES(1,?,'/demo',?,?,?)`, path, user, st.ModTime().UnixNano(), st.Size()); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO messages(id,session_id,role,text) VALUES(51,1,'user',?),(75,1,'assistant',?)`, user, reply); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openIndex(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before, err := searchSessions(ctx, db, "", "refund")
	if err != nil || len(before) != 1 || before[0].hasMessageTimes {
		t.Fatalf("warm discovery before backfill: %+v, %v", before, err)
	}
	if err := syncIndex(ctx, db, root, "/demo", func(bool) {}); err != nil {
		t.Fatal(err)
	}
	data, err := previewSession(ctx, db, 1, "refund")
	at, _ := time.Parse(time.RFC3339Nano, "2026-11-30T17:19:23.456Z")
	if err != nil || len(data.messages) != 2 || data.messages[0].sentAt != at.UnixMilli() || data.messages[1].sentAt != 1796059290000 {
		t.Fatalf("backfilled messages: %+v, %v", data, err)
	}
	var sameRows int
	if err := db.QueryRow(`SELECT count(*) FROM messages WHERE id IN (51,75)`).Scan(&sameRows); err != nil || sameRows != 2 {
		t.Fatalf("message rows were rebuilt: %d, %v", sameRows, err)
	}
	if err := syncIndex(ctx, db, root, "/demo", func(bool) { t.Error("already migrated session was processed again") }); err != nil {
		t.Fatal(err)
	}
}

func TestReadSessionIDUsesHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-the-session-id.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"session\",\"id\":\"aabb684c-9f52-4494-b85f-a4e39796c263\"}\n{\"type\":\"message\",\"id\":\"message-id\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if id := readSessionID(path); id != "aabb684c-9f52-4494-b85f-a4e39796c263" {
		t.Fatalf("wrong session ID: %q", id)
	}
}

func TestParseLongLineAndTruncatedTail(t *testing.T) {
	huge := strings.Repeat("a", 256*1024)
	input := `{"type":"session","cwd":"/repo"}` + "\n" + `{"type":"message","message":{"role":"user","content":"` + huge + `"}}` + "\n" + `{"type":"message"`
	cwd, title, messages, err := parseSession(context.Background(), strings.NewReader(input))
	if err != nil || cwd != "/repo" || len([]rune(title)) != 161 || len(messages) != 1 || messages[0].text != huge {
		t.Fatal("long line or partial tail was not handled")
	}
}
