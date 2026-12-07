package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func cliTestRoots(t *testing.T, dir string) (string, string) {
	t.Helper()
	piRoot := filepath.Join(dir, "pi")
	codexRoot := filepath.Join(dir, "codex")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", piRoot)
	t.Setenv("CODEX_HOME", codexRoot)
	t.Setenv("CODEX_SQLITE_HOME", codexRoot)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	return piRoot, codexRoot
}

func TestSearchCommandOutputsMatchesFromSharedIndex(t *testing.T) {
	dir := t.TempDir()
	piRoot, codexRoot := cliTestRoots(t, dir)
	if err := os.MkdirAll(piRoot, 0700); err != nil {
		t.Fatal(err)
	}
	piFile := filepath.Join(piRoot, "session.jsonl")
	cwd, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	pi := []byte(`{"type":"session","id":"pi-example","cwd":` + string(cwd) + `}` + "\n" +
		`{"type":"message","message":{"role":"user","content":"shared phrase"}}` + "\n")
	if err := os.WriteFile(piFile, pi, 0600); err != nil {
		t.Fatal(err)
	}
	activeFile := filepath.Join(codexRoot, "sessions", "rollout-test.jsonl")
	archiveFile := filepath.Join(codexRoot, "archived_sessions", "rollout-test.jsonl")
	events := []string{
		`{"type":"event_msg","payload":{"type":"user_message","message":"shared phrase about a database"}}`,
		`{"type":"event_msg","payload":{"type":"agent_message","message":"The migration is ready"}}`,
	}
	for range 20 {
		events = append(events, `{"type":"event_msg","payload":{"type":"agent_message","message":"An unrelated follow-up"}}`)
	}
	writeCodexRollout(t, activeFile, codexTestParent, dir, "cli", events...)
	writeCodexRollout(t, archiveFile, codexTestArchive, dir, "cli",
		`{"type":"event_msg","payload":{"type":"user_message","message":"shared phrase about a database migration"}}`)
	start := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for path, modified := range map[string]time.Time{piFile: start.Add(-time.Second), activeFile: start, archiveFile: start.Add(24 * time.Hour)} {
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}

	run := func(args ...string) []searchResult {
		t.Helper()
		var stdout bytes.Buffer
		if err := runSearch(context.Background(), args, &stdout); err != nil {
			t.Fatal(err)
		}
		var results []searchResult
		if err := json.Unmarshal(stdout.Bytes(), &results); err != nil {
			t.Fatalf("stdout was not a JSON array: %s, %v", stdout.String(), err)
		}
		if results == nil {
			t.Fatal("expected an array, got null")
		}
		return results
	}
	rows := run("--source", "codex", "--json", "shared phrase")
	if len(rows) != 1 || rows[0].Source != sourceCodex || rows[0].ID != codexTestParent || rows[0].Path != "" ||
		rows[0].CWD != dir || rows[0].Modified.IsZero() || rows[0].Archived {
		t.Fatalf("wrong Codex result: %+v", rows)
	}
	wantExcerpt := searchExcerpt{Role: "user", Text: "shared phrase about a database", MatchEnd: len("shared phrase")}
	if rows[0].Excerpt == nil || *rows[0].Excerpt != wantExcerpt {
		t.Fatalf("expected an excerpt from before the last 20 messages: %+v", rows[0].Excerpt)
	}
	ref := rows[0].MatchRef
	var contextOutput bytes.Buffer
	if err := runShow(context.Background(), []string{"--around", ref, "--context", "1"}, &contextOutput); err != nil {
		t.Fatal(err)
	}
	var nearby showResult
	if err := json.Unmarshal(contextOutput.Bytes(), &nearby); err != nil {
		t.Fatal(err)
	}
	if nearby.ID != codexTestParent || nearby.MatchIndex == nil || *nearby.MatchIndex != 0 ||
		len(nearby.Messages) != 2 || nearby.Messages[0].Text != wantExcerpt.Text || nearby.Messages[1].Text != "The migration is ready" {
		t.Fatalf("expected the old match and the next message, got %+v", nearby)
	}
	// Reindexing an append can replace all SQLite message IDs.
	writeCodexRollout(t, activeFile, codexTestParent, dir, "cli", append(events,
		`{"type":"event_msg","payload":{"type":"agent_message","message":"Later update"}}`)...)
	if err := os.Chtimes(activeFile, start, start); err != nil {
		t.Fatal(err)
	}
	if refreshed := run("--source", "codex", "shared phrase"); len(refreshed) != 1 || refreshed[0].MatchRef != ref {
		t.Fatalf("appending messages should not change the match reference: %+v", refreshed)
	}
	if rows := run("shared phrase"); len(rows) != 2 {
		t.Fatalf("combined search should refresh both sources: %+v", rows)
	}
	if rows := run("--source", "pi", "--cwd", dir, "shared phrase"); len(rows) != 1 || rows[0].ID != "pi-example" || rows[0].Path != piFile {
		t.Fatalf("wrong Pi result: %+v", rows)
	}
	archived := run("--archived", "--source", "codex", "shared phrase")
	if len(archived) != 2 || !archived[0].Archived || archived[0].MatchRef == "" {
		t.Fatalf("archived filter did not include the archived Codex result: %+v", archived)
	}
	contextOutput.Reset()
	if err := runShow(context.Background(), []string{"--around", archived[0].MatchRef}, &contextOutput); err == nil || contextOutput.Len() != 0 {
		t.Fatalf("opening an archived match without --archived: %v %q", err, &contextOutput)
	}
	if err := runShow(context.Background(), []string{"--archived", "--around", archived[0].MatchRef}, &contextOutput); err != nil {
		t.Fatal(err)
	}
	if rows := run("--limit", "1", "--exclude-session", codexTestParent, "shared phrase"); len(rows) != 1 || rows[0].ID != "pi-example" {
		t.Fatalf("exclude before applying the result limit: %+v", rows)
	}
	if rows := run("--archived", "--exclude-session", codexTestParent, "--exclude-session", piFile, "shared phrase"); len(rows) != 1 || rows[0].ID != codexTestArchive {
		t.Fatalf("repeat exclusions by ID or Pi path: %+v", rows)
	}
	if rows := run("--cwd", filepath.Join(dir, "elsewhere"), "shared phrase"); len(rows) != 0 {
		t.Fatalf("results escaped the working directory filter: %+v", rows)
	}
	if rows := run("plainly missing"); len(rows) != 0 {
		t.Fatalf("unexpected match: %+v", rows)
	}
	if rows := run("MIGRATION", "database", "shared phrase"); len(rows) != 1 || rows[0].ID != codexTestParent || rows[0].Excerpt == nil || *rows[0].Excerpt != wantExcerpt {
		t.Fatalf("separate terms should match across messages and show the message with most matches: %+v", rows)
	}
	if rows := run("database", "missing"); len(rows) != 0 {
		t.Fatalf("partial matches should be excluded: %+v", rows)
	}
	if rows := run("--archived", "database migration"); len(rows) != 1 || rows[0].ID != codexTestArchive {
		t.Fatalf("a quoted phrase should match as a unit: %+v", rows)
	}
	if rows := run("--archived", "--since", "2026-11-30T01:00:00+01:00", "--until", "2026-12-01", "database", "migration"); len(rows) != 1 || rows[0].ID != codexTestParent {
		t.Fatalf("time range should include its start and exclude its end: %+v", rows)
	}
	if rows := run("--until", "2026-11-30"); len(rows) != 1 || rows[0].ID != "pi-example" || rows[0].Excerpt != nil {
		t.Fatalf("time-only search should work with an open start: %+v", rows)
	}
	if rows := run("--archived", "--since", "2026-12-01"); len(rows) != 1 || rows[0].ID != codexTestArchive {
		t.Fatalf("time-only search should work with an open end: %+v", rows)
	}
}

func TestExcerptAroundMatch(t *testing.T) {
	for _, n := range []int{79, 80, 81} {
		before, after := strings.Repeat("界", n), strings.Repeat("🌙", n)
		got := excerptAroundMatch(before+matchOpen+"Home Repo"+matchClose+after, "assistant")
		if n > 80 {
			before, after = "…"+strings.Repeat("界", 80), strings.Repeat("🌙", 80)+"…"
		}
		if got == nil || got.Role != "assistant" || got.Text != before+"Home Repo"+after || got.MatchStart != n || got.MatchEnd != n+9 {
			t.Errorf("%d characters on each side: %+v", n, got)
		}
	}
}

func TestSearchRepoAndLimit(t *testing.T) {
	main, branch := makeWorktreeFixture(t)
	other := t.TempDir()
	root, codex := cliTestRoots(t, t.TempDir())
	piFile := filepath.Join(root, "main.jsonl")
	otherFile := filepath.Join(root, "other.jsonl")
	codexFile := filepath.Join(codex, "sessions", "rollout-linked.jsonl")
	const term = "release checklist"
	writeSession(t, piFile, main, "Main checkout", term, "Ready")
	writeSession(t, otherFile, other, "Other folder", term, "Ready")
	writeCodexRollout(t, codexFile, codexTestParent, filepath.Join(branch, "nested"), "cli",
		`{"type":"event_msg","payload":{"type":"user_message","message":"release checklist"}}`)
	start := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for i, path := range []string{piFile, codexFile, otherFile} {
		modified := start.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) []searchResult {
		t.Helper()
		var stdout bytes.Buffer
		if err := runSearch(context.Background(), args, &stdout); err != nil {
			t.Fatal(err)
		}
		var results []searchResult
		if err := json.Unmarshal(stdout.Bytes(), &results); err != nil {
			t.Fatal(err)
		}
		return results
	}
	if rows := run("--repo", main, "--limit", "1", term); len(rows) != 1 || rows[0].ID != codexTestParent {
		t.Fatalf("limit should apply after filtering to the repo: %+v", rows)
	}
	if rows := run("--repo", filepath.Join(branch, "nested"), "--limit", "2"); len(rows) != 2 || rows[0].ID != codexTestParent || rows[1].Path != piFile {
		t.Fatalf("repo scope from a linked subfolder: %+v", rows)
	}
	for _, args := range [][]string{{"--repo", other}, {"--limit", "0", term}} {
		var stdout bytes.Buffer
		if err := runSearch(context.Background(), args, &stdout); err == nil || stdout.Len() != 0 {
			t.Fatalf("invalid search %v returned %v and %q", args, err, stdout.String())
		}
	}
}

func TestSearchRelativeTime(t *testing.T) {
	now := time.Date(2026, 11, 30, 15, 30, 0, 0, time.UTC)
	for input, age := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "24h": 24 * time.Hour, "1h30m": 90 * time.Minute} {
		got, err := parseSearchTime(input, now)
		if err != nil || !got.Equal(now.Add(-age)) {
			t.Errorf("%q: got %v, %v", input, got, err)
		}
	}
}

func TestSearchRejectsInvalidTimeRange(t *testing.T) {
	for _, args := range [][]string{
		{"--since", "-24h"},
		{"--since", "yesterday"},
		{"--since", "3000-01-01"},
		{"--since="},
		{"--since", "2026-12-01", "--until", "2026-11-30"},
		{"--since", "1d", "--until", "24h"},
	} {
		var stdout bytes.Buffer
		err := runSearch(context.Background(), args, &stdout)
		if err == nil || !strings.Contains(err.Error(), "since") || stdout.Len() != 0 {
			t.Errorf("%v: got %v and %q", args, err, stdout.String())
		}
	}
}
