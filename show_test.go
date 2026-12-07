package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestShowCommandReadsIndexedTranscript(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pi, codex := cliTestRoots(t, dir)
	const piID = "pi-example"
	piFile := filepath.Join(pi, "session.jsonl")
	if err := os.MkdirAll(pi, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(piFile, []byte(`{"type":"session","id":"pi-example","cwd":`+strconv.Quote(dir)+"}\n"+
		`{"type":"message","message":{"role":"user","content":"Pi question"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeCodexRollout(t, filepath.Join(codex, "sessions", "rollout-test.jsonl"), codexTestParent, dir, "cli",
		`{"type":"event_msg","payload":{"type":"user_message","message":"Old question"}}`,
		`{"type":"event_msg","timestamp":"2026-11-30T10:00:00Z","payload":{"type":"user_message","message":"New question"}}`,
		`{"type":"event_msg","payload":{"type":"agent_message","message":"`+strings.Repeat("answer ", 60)+`"}}`)
	writeCodexRollout(t, filepath.Join(codex, "archived_sessions", "rollout-test.jsonl"), codexTestArchive, dir, "cli",
		`{"type":"event_msg","payload":{"type":"user_message","message":"Archived question"}}`)
	run := func(args ...string) showResult {
		t.Helper()
		var stdout bytes.Buffer
		if err := runShow(ctx, args, &stdout); err != nil {
			t.Fatal(err)
		}
		var result showResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := run("--source", "codex", codexTestParent, "--last", "2")
	if result.ID != codexTestParent || result.Source != sourceCodex || len(result.Messages) != 2 {
		t.Fatalf("unexpected Codex transcript: %+v", result)
	}
	first, second := result.Messages[0], result.Messages[1]
	expectedTime := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if first.Role != "user" || first.Text != "New question" || first.Timestamp == nil || !first.Timestamp.Equal(expectedTime) ||
		second.Role != "assistant" || second.Text != strings.Repeat("answer ", 60) || second.Timestamp != nil {
		t.Fatalf("unexpected messages: %+v", result.Messages)
	}
	if result := run(codexTestArchive, "--source", "codex", "--archived"); !result.Archived || result.ID != codexTestArchive {
		t.Fatalf("unexpected archived transcript: %+v", result)
	}
	for _, args := range [][]string{{"--source", "codex", codexTestArchive}, {"--last", "0", piID}, {"missing"}} {
		var stdout bytes.Buffer
		if err := runShow(ctx, args, &stdout); err == nil || stdout.Len() != 0 {
			t.Fatalf("invalid show %v returned %v and %q", args, err, stdout.String())
		}
	}
	if result := run("--source", "pi", piFile); result.Source != sourcePi || result.ID != piID || result.Path != piFile {
		t.Fatalf("unexpected Pi transcript by path: %+v", result)
	}
	_, _, cache, _, err := paths()
	if err != nil {
		t.Fatal(err)
	}
	db, err := openIndex(ctx, cache)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE sessions SET native_id='' WHERE path=?`, piFile); err != nil {
		t.Fatal(err)
	}
	if result := run("--source", "pi", piID); result.ID != piID || len(result.Messages) != 1 || result.Messages[0].Text != "Pi question" {
		t.Fatalf("unexpected Pi transcript from an older cache: %+v", result)
	}
	// Simulate the first Pi refresh after a cache upgrade, with a missing
	// indexed ID but an already indexed transcript.
	if _, err := db.Exec(`DELETE FROM refreshed_sources WHERE source='pi'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE messages SET sent_at=123 WHERE role='user' AND session_id=(SELECT id FROM sessions WHERE path=?)`, piFile); err != nil {
		t.Fatal(err)
	}
	var excluded bytes.Buffer
	if err := runSearch(ctx, []string{"--source", "pi", "--exclude-session", piID, "Pi question"}, &excluded); err != nil || excluded.String() != "[]\n" {
		t.Fatalf("exclude Pi IDs recovered from older cache headers: %v, %s", err, &excluded)
	}
	var nativeID string
	var preserved bool
	if err := db.QueryRow(`SELECT native_id, EXISTS(SELECT 1 FROM messages WHERE session_id=sessions.id AND sent_at=123) FROM sessions WHERE path=?`, piFile).Scan(&nativeID, &preserved); err != nil || nativeID != piID || !preserved {
		t.Fatalf("backfill should store the native ID without replacing messages: %q %t %v", nativeID, preserved, err)
	}
	f, err := os.OpenFile(piFile, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"type":"message","message":{"role":"assistant","content":"New reply"}}` + "\n")
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatalf("append to Pi transcript: %v, %v", err, closeErr)
	}
	if result := run("--source", "pi", piID, "--last", "1"); len(result.Messages) != 1 || result.Messages[0].Text != "Pi question" {
		t.Fatalf("known sessions should read the cache by default: %+v", result)
	}
	if result := run("--source", "pi", piID, "--refresh", "--last", "1"); len(result.Messages) != 1 || result.Messages[0].Text != "New reply" {
		t.Fatalf("--refresh should load the latest conversation: %+v", result)
	}
}

func TestShowRejectsChangedMatch(t *testing.T) {
	root, _ := cliTestRoots(t, t.TempDir())
	file := filepath.Join(root, "session.jsonl")
	writeSession(t, file, root, "Session", "Original prompt", "Answer")
	ctx := context.Background()
	var out bytes.Buffer
	if err := runSearch(ctx, []string{"--source", "pi", "Original prompt"}, &out); err != nil {
		t.Fatal(err)
	}
	var rows []searchResult
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].MatchRef == "" {
		t.Fatalf("expected a match: %v %s", err, &out)
	}
	writeSession(t, file, root, "Session", "Rewritten conversation prompt", "Answer")
	out.Reset()
	if err := runSearch(ctx, []string{"--source", "pi", "Rewritten conversation prompt"}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runShow(ctx, []string{"--around", rows[0].MatchRef}, &out); err == nil || !strings.Contains(err.Error(), "match changed") || out.Len() > 0 {
		t.Fatalf("expected a stale reference error: %v %s", err, &out)
	}
}
