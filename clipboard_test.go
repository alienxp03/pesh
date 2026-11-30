package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCopySessionWritesIDOrResumeCommand(t *testing.T) {
	dir := t.TempDir()
	sink := filepath.Join(dir, "clipboard")
	program := filepath.Join(dir, "pbcopy")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n/bin/cat > \"$PESH_TEST_CLIPBOARD\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("PESH_TEST_CLIPBOARD", sink)
	path := filepath.Join(dir, "unrelated-name.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"session\",\"id\":\"aabb-682c\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	row := session{Path: path}
	for _, tc := range []struct {
		command         bool
		payload, notice string
	}{
		{false, "aabb-682c", "Copied session ID"},
		{true, "pi --session aabb-682c", "Copied resume command"},
	} {
		got := copySession(context.Background(), row, "", tc.command)().(copyMsg)
		raw, err := os.ReadFile(sink)
		if err != nil || string(raw) != tc.payload || got.err != nil || got.notice != tc.notice {
			t.Fatalf("copy: %q, %+v, %v", raw, got, err)
		}
	}
	if got := copySession(context.Background(), row, "invalid\nID", false)().(copyMsg); got.err == nil {
		t.Fatal("clipboard accepted a control character")
	}
	if got := resumeCommandText("a'b ; c"); got != "pi --session 'a'\"'\"'b ; c'" {
		t.Fatalf("unsafe command quoting: %q", got)
	}
	codex := session{Source: sourceCodex, NativeID: codexTestParent}
	if got := copySession(context.Background(), codex, "", true)().(copyMsg); got.err != nil {
		t.Fatal(got.err)
	}
	if raw, err := os.ReadFile(sink); err != nil || string(raw) != "codex resume "+codex.NativeID {
		t.Fatalf("Codex resume command %q (%v)", raw, err)
	}
}
