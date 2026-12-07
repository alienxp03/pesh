package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLIReadsCommittedIndexDuringRefresh(t *testing.T) {
	root, _ := cliTestRoots(t, t.TempDir())
	file := filepath.Join(root, "session.jsonl")
	writeSession(t, file, root, "Older session", "indexed answer", "original reply")
	ctx := context.Background()
	if err := runSearch(ctx, []string{"--source", "pi", "indexed answer"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	_, _, path, legacy, err := paths()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := tryIndexRefresh(path)
	if lock == nil || err != nil {
		t.Fatalf("expected refresh lock: %v", err)
	}
	defer lock.Close()
	writer, err := openUserIndex(ctx, path, legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET title='uncommitted title'`); err != nil {
		t.Fatal(err)
	}
	// The second process cannot hold the writer lock and only sees committed rows.
	if second, err := tryIndexRefresh(path); second != nil || err != nil {
		if second != nil {
			second.Close()
		}
		t.Fatalf("expected the writer to exclude another writer: %v", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := runSearch(readCtx, []string{"--source", "pi", "indexed answer"}, &out); err != nil ||
		!strings.Contains(out.String(), "Older session") || strings.Contains(out.String(), "uncommitted title") {
		t.Fatalf("search did not use the committed index: %v %s", err, &out)
	}
	out.Reset()
	if err := runShow(readCtx, []string{"--source", "pi", file}, &out); err != nil || !strings.Contains(out.String(), "original reply") {
		t.Fatalf("show should read a known session without waiting for the writer: %v %s", err, &out)
	}
	for _, args := range [][]string{
		{"--since", "24h"}, // Pi was refreshed, but Codex has never been refreshed.
		{"--source", "pi", "--wait", "indexed answer"},
	} {
		waitCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
		out.Reset()
		err := runSearch(waitCtx, args, &out)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || out.Len() != 0 {
			t.Fatalf("expected search %v to wait without emitting incomplete JSON: %v %s", args, err, &out)
		}
	}
}
