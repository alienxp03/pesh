package main

import (
	"os"
	"path/filepath"
	"testing"
)

func makeWorktreeFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	main := filepath.Join(root, "checkout")
	branch := filepath.Join(root, "checkout-refunds")
	admin := filepath.Join(main, ".git", "worktrees", "checkout-refunds")
	for _, dir := range []string{admin, filepath.Join(branch, "nested"), filepath.Join(main, "nested")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, text := range map[string]string{filepath.Join(branch, ".git"): "gitdir: " + admin + "\n", filepath.Join(admin, "commondir"): "../..\n"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return main, branch
}

func TestProjectNameResolvesWorktreeAndSubfolder(t *testing.T) {
	main, branch := makeWorktreeFixture(t)
	mainProject := resolveProject(main)
	for _, dir := range []string{main, branch, filepath.Join(main, "nested"), filepath.Join(branch, "nested")} {
		if got := resolveProject(dir); got != mainProject || got.name != "checkout" {
			t.Errorf("%s: project was %+v", dir, got)
		}
	}
	if got := resolveProject(filepath.Join(filepath.Dir(main), "plain")); got.name != "plain" {
		t.Errorf("non-repo project was %+v", got)
	}
}
