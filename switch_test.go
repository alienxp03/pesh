package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestSwitchEnterSendsSelectedSessionWithoutResuming(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openIndex(ctx, filepath.Join(dir, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO sessions(id,path,cwd,title,mtime,size) VALUES(1,'sample.jsonl','/demo','Sample',0,0);
		INSERT INTO messages(session_id,role,text) VALUES(1,'user','Find the live pane')`); err != nil {
		t.Fatal(err)
	}
	sink := filepath.Join(dir, "payload.json")
	t.Setenv("SWITCH_TEST_OUTPUT", sink)
	helper := filepath.Join(dir, "switch helper")
	m := &picker{ctx: ctx, db: db, switchCommand: helper, rows: []session{{ID: 1, Source: sourcePi, NativeID: "sample"}}}
	enter := tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})
	for _, tc := range []struct {
		script, wantError string
	}{
		{`echo 'No live pane matched' >&2; exit 1`, "switch: No live pane matched"},
		{`cat > "$SWITCH_TEST_OUTPUT"`, ""},
	} {
		if err := os.WriteFile(helper, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		_, cmd := m.Update(enter)
		if cmd == nil || !m.switching {
			t.Fatal("Enter did not start the switch handler")
		}
		if _, duplicate := m.Update(enter); duplicate != nil {
			t.Fatal("Enter started a second switch while the first was running")
		}
		_, after := m.Update(cmd())
		if tc.wantError != "" {
			if after != nil || m.err == nil || m.err.Error() != tc.wantError || m.switching {
				t.Fatalf("expected the picker to stay open with %q; got %v", tc.wantError, m.err)
			}
		} else if after == nil || after() != tea.Quit() || m.err != nil || m.switching {
			t.Fatalf("expected the picker to quit after switching; got %v", m.err)
		}
	}
	raw, err := os.ReadFile(sink)
	if err != nil {
		t.Fatal(err)
	}
	var result showResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result.ID != "sample" || result.Source != sourcePi || len(result.Messages) != 1 || result.Messages[0].Text != "Find the live pane" {
		t.Fatalf("unexpected switch payload: %+v", result)
	}
}
