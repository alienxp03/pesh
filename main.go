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

var version = "0.2.0"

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
	cache = filepath.Join(dir, fmt.Sprintf("index-v%d-%x.sqlite", indexCacheGeneration, digest[:12]))
	legacy = filepath.Join(dir, fmt.Sprintf("index-v3-%x.sqlite", piDigest[:12]))
	if _, err := os.Stat(legacy); errors.Is(err, os.ErrNotExist) {
		legacy = filepath.Join(dir, fmt.Sprintf("index-v1-%x.sqlite", piDigest[:12]))
	}
	return root, codex, cache, legacy, nil
}

func run() error {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "skill":
			return runSkill(os.Args[2:], os.Stdout)
		case "search", "show":
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
			defer cancel()
			if os.Args[1] == "show" {
				return runShow(ctx, os.Args[2:], os.Stdout)
			}
			return runSearch(ctx, os.Args[2:], os.Stdout)
		}
	}
	showVersion := flag.Bool("version", false, "print the version")
	global := flag.Bool("g", false, "start in Global scope")
	switchMode := flag.Bool("switch", false, "switch via PESH_SWITCH_COMMAND instead of resuming")
	source := flag.String("source", "all", "show sessions from all, pi, or codex")
	archived := flag.Bool("archived", false, "include archived Codex sessions")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: pesh [-g] [--switch] [--source all|pi|codex] [--archived] [--version]\n       "+searchUsage+"\n       "+showUsage+"\n       "+skillUsage+"\n-g starts in Global scope. The default is the current folder.\nBrowse Pi and Codex sessions. j/k move, / searches, and Tab changes scope.\nIn Search mode, Enter applies and Esc cancels. In Normal mode, Enter resumes and q or Esc quits.\nWith --switch, Enter runs the executable in PESH_SWITCH_COMMAND instead.\nRun pesh COMMAND --help for command examples and flags.")
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("pesh", version)
		return nil
	}
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected argument: %s", flag.Arg(0))
	}
	var switchCommand string
	if *switchMode {
		switchCommand = os.Getenv("PESH_SWITCH_COMMAND")
		if switchCommand == "" {
			return fmt.Errorf("--switch requires PESH_SWITCH_COMMAND")
		}
	}
	scope, err := newSearchScope(*source, *archived)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, codex, cache, legacy, err := paths()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	db, err := openPickerIndex(ctx, cache, legacy)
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
		watchIndex(ctx, db, cache, root, cwd, codex, scope.source == sourceCodex, func(p progress) { state.Store(&p) })
	}()
	defer func() { cancel(); <-done }()
	return runUI(ctx, db, cwd, *global, scope, &state, switchCommand)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "pesh:", err)
		os.Exit(1)
	}
}
