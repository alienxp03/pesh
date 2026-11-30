package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillSetupInstallsOnceAndPreservesEdits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".agents", "skills", "pesh", "SKILL.md")
	var output bytes.Buffer
	if err := runSkill([]string{"setup", "--help"}, &output); err != nil || !strings.Contains(output.String(), skillUsage) {
		t.Fatalf("setup help returned %v and %q", err, output.String())
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("setup help changed the skill path: %v", err)
	}
	for _, prefix := range []string{"Installed ", "Already installed "} {
		output.Reset()
		if err := runSkill([]string{"setup"}, &output); err != nil || !strings.HasPrefix(output.String(), prefix) {
			t.Fatalf("setup returned %v and %q", err, output.String())
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != skillMarkdown {
			t.Fatalf("wrong installed content: %v", err)
		}
	}
	const edited = "local skill edits\n"
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runSkill([]string{"setup"}, io.Discard); err == nil {
		t.Fatal("setup accepted an existing edited skill")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != edited {
		t.Fatalf("setup changed an existing edited skill: %v", err)
	}
}
