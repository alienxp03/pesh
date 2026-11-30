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
}
