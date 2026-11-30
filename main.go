package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
)

var version = "0.1.0"

func paths() (root string, codex codexSource, cache, legacy string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", codex, "", "", err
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
		return "", codex, "", "", err
	}
	codex.home = os.Getenv("CODEX_HOME")
	if codex.home == "" {
		codex.home = filepath.Join(home, ".codex")
	}
	codex.home, err = filepath.Abs(codex.home)
	if err != nil {
		return "", codex, "", "", err
	}
	codex.sqliteHome = os.Getenv("CODEX_SQLITE_HOME")
	if codex.sqliteHome == "" {
		codex.sqliteHome = codex.home
	}
	codex.sqliteHome, err = filepath.Abs(codex.sqliteHome)
	if err != nil {
		return "", codex, "", "", err
	}
	cache = os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		cache, err = os.UserCacheDir()
		if err != nil {
			return "", codex, "", "", err
		}
	}
	digest := sha256.Sum256([]byte(root + "\x00" + codex.home + "\x00" + codex.sqliteHome))
	piDigest := sha256.Sum256([]byte(root))
	dir := filepath.Join(cache, "pesh")
	cache = filepath.Join(dir, fmt.Sprintf("index-v%d-%x.sqlite", indexVersion, digest[:12]))
	legacy = filepath.Join(dir, fmt.Sprintf("index-v3-%x.sqlite", piDigest[:12]))
	if _, err := os.Stat(legacy); errors.Is(err, os.ErrNotExist) {
		legacy = filepath.Join(dir, fmt.Sprintf("index-v1-%x.sqlite", piDigest[:12]))
	}
	return root, codex, cache, legacy, nil
}

func run() error {
	showVersion := flag.Bool("version", false, "print the version")
	global := flag.Bool("g", false, "start in Global scope")
	source := flag.String("source", "all", "show sessions from all, pi, or codex")
	archived := flag.Bool("archived", false, "include archived Codex sessions")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: pesh [-g] [--source all|pi|codex] [--archived] [--version]\n-g starts in Global scope. The default is the current folder.\nBrowse Pi and Codex sessions. j/k move, / searches, and Tab changes scope.\nIn Search mode, Enter applies and Esc cancels. In Normal mode, Enter resumes and q or Esc quits.")
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("pesh", version)
		return nil
	}
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected argument: %s", flag.Arg(0))
	}
	scope := searchScope{includeArchive: *archived}
	switch *source {
	case "all":
	case sourcePi, sourceCodex:
		scope.source = *source
	default:
		return fmt.Errorf("unknown source %q (use all, pi, or codex)", *source)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, codex, cache, legacy, err := paths()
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
	go func() {
		defer close(done)
		watchIndex(ctx, db, root, cwd, codex, scope.source == sourceCodex, func(p progress) { state.Store(&p) })
	}()
	defer func() { cancel(); <-done }()
	return runUI(ctx, db, cwd, *global, scope, &state)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "pesh:", err)
		os.Exit(1)
	}
}
