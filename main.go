package main

import (
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
)

var version = "0.1.0"

func paths() (root, cache, legacy string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", "", err
	}
	root = os.Getenv("PI_CODING_AGENT_SESSION_DIR")
	if root == "" {
		agent := os.Getenv("PI_CODING_AGENT_DIR")
		if agent == "" {
			agent = filepath.Join(home, ".pi", "agent")
		}
		root = filepath.Join(agent, "sessions")
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", "", "", err
	}
	cache = os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		cache, err = os.UserCacheDir()
		if err != nil {
			return "", "", "", err
		}
	}
	digest := sha256.Sum256([]byte(root))
	dir := filepath.Join(cache, "pesh")
	cache = filepath.Join(dir, fmt.Sprintf("index-v%d-%x.sqlite", indexVersion, digest[:12]))
	legacy = filepath.Join(dir, fmt.Sprintf("index-v1-%x.sqlite", digest[:12]))
	return root, cache, legacy, nil
}

func run() error {
	showVersion := flag.Bool("version", false, "print the version")
	global := flag.Bool("g", false, "start in Global scope")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: pesh [-g] [--version]\n-g starts in Global scope; default is the current folder.\nBrowse Pi sessions. j/k move; / searches; Tab changes scope.\nIn Search mode, Enter applies and Esc cancels. In Normal mode, Enter resumes and q or Esc quits.")
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("pesh", version)
		return nil
	}
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected argument: %s", flag.Arg(0))
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, cache, legacy, err := paths()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0700); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	db, err := openUserIndex(ctx, cache, legacy)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("open search index: %w", err)
	}
	defer db.Close()
	var state atomic.Pointer[progress]
	state.Store(&progress{busy: true})
	done := make(chan struct{})
	go func() { defer close(done); watchIndex(ctx, db, root, cwd, func(p progress) { state.Store(&p) }) }()
	defer func() { cancel(); <-done }()
	return runUI(ctx, db, cwd, *global, &state)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "pesh:", err)
		os.Exit(1)
	}
}
