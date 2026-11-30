package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const searchUsage = "pesh search [--source all|pi|codex] [--cwd DIR] [--repo DIR] [--archived] [--since TIME] [--until TIME] [--limit N] [TERM ...]"

type sessionResult struct {
	Source   string    `json:"source"`
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	CWD      string    `json:"cwd"`
	Path     string    `json:"path,omitempty"`
	Modified time.Time `json:"modified"`
	Archived bool      `json:"archived"`
}

type searchResult struct {
	sessionResult
	SubagentMatch bool `json:"subagent_match"`
}

func sessionOutput(row session) sessionResult {
	result := sessionResult{
		Source: row.Source, ID: row.NativeID, Title: row.Title, CWD: row.CWD,
		Modified: row.Modified.UTC(), Archived: row.Archived,
	}
	if row.Source == sourcePi {
		result.Path = row.Path
		if result.ID == "" {
			result.ID = readSessionID(row.Path)
		}
	}
	return result
}

func newSearchScope(source string, archived bool) (searchScope, error) {
	switch source {
	case "all":
		source = ""
	case sourcePi, sourceCodex:
	default:
		return searchScope{}, fmt.Errorf("unknown source %q (use all, pi, or codex)", source)
	}
	return searchScope{source: source, includeArchive: archived}, nil
}

func parseSearchTime(value string, now time.Time) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t, err = time.Parse(time.DateOnly, value)
	}
	if err != nil {
		age, ageErr := time.ParseDuration(value)
		if days, ok := strings.CutSuffix(value, "d"); ok {
			const day = 24 * time.Hour
			if count, err := strconv.ParseUint(days, 10, 64); err == nil && count <= uint64(math.MaxInt64/day) {
				age, ageErr = time.Duration(count)*day, nil
			}
		}
		if ageErr != nil || age < 0 {
			return time.Time{}, fmt.Errorf("expected a UTC date (YYYY-MM-DD), RFC3339 timestamp, or age such as 24h or 7d")
		}
		t = now.Add(-age)
	}
	if !t.Equal(time.Unix(0, t.UnixNano())) {
		return time.Time{}, fmt.Errorf("time is outside the range supported by the index")
	}
	return t, nil
}

func runSearch(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("search", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	source := flags.String("source", "all", "show sessions from all, pi, or codex")
	cwd := flags.String("cwd", "", "restrict results to an exact working directory")
	repo := flags.String("repo", "", "restrict results to a Git repository and its linked worktrees")
	archived := flags.Bool("archived", false, "include archived Codex sessions")
	limit := flags.Int("limit", defaultSearchLimit, "maximum number of results")
	jsonOutput := flags.Bool("json", true, "write JSON results")
	now := time.Now()
	var since, until time.Time
	setTime := func(bound *time.Time) func(string) error {
		return func(value string) error {
			var err error
			*bound, err = parseSearchTime(value, now)
			return err
		}
	}
	flags.Func("since", "include sessions modified at or after TIME", setTime(&since))
	flags.Func("until", "include sessions modified before TIME", setTime(&until))
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := fmt.Fprintln(out, "Usage: "+searchUsage+`
Search local sessions and write a JSON array with the newest matches first.
All terms must match. Quote a phrase to match it as a unit.
Provide a term, a folder or repo, or a time bound. Put flags before terms.
--limit N sets the maximum result count (default 100).
--cwd DIR matches the exact folder. --repo DIR includes subfolders and linked Git worktrees.
--since matches sessions modified at or after TIME. --until matches those modified before TIME.
TIME accepts a UTC date (YYYY-MM-DD), an RFC3339 timestamp, or an age such as 24h or 7d.

  pesh search --repo . --limit 10 "database migration"
  pesh show --source codex ID --last 20

Use the source and ID from a search result in the show command.`)
		return err
	} else if err != nil {
		return err
	}
	if !*jsonOutput {
		return fmt.Errorf("pesh search supports JSON output")
	}
	if *limit < 1 {
		return fmt.Errorf("--limit must be a positive integer")
	}
	if !since.IsZero() && !until.IsZero() && !since.Before(until) {
		return fmt.Errorf("--since must be earlier than --until")
	}
	terms := flags.Args()
	if len(terms) == 0 && *cwd == "" && *repo == "" && since.IsZero() && until.IsZero() {
		return fmt.Errorf("provide a search term, --cwd, --repo, --since, or --until")
	}
	for i, term := range terms {
		terms[i] = strings.TrimSpace(term)
		if terms[i] == "" || shortQuery(terms[i]) {
			return fmt.Errorf("each search term must contain at least three characters")
		}
	}
	scope, err := newSearchScope(*source, *archived)
	if err != nil {
		return err
	}
	scope.modifiedSince, scope.modifiedUntil = since, until
	scope.limit = *limit
	if *cwd != "" {
		scope.cwd, err = filepath.Abs(*cwd)
		if err != nil {
			return err
		}
	}
	var project projectRef
	if *repo != "" {
		repoDir, err := filepath.Abs(*repo)
		if err != nil {
			return err
		}
		repoDir, err = filepath.EvalSymlinks(repoDir)
		if err != nil {
			return fmt.Errorf("--repo %q: %w", *repo, err)
		}
		info, err := os.Stat(repoDir)
		if err != nil {
			return fmt.Errorf("--repo %q: %w", *repo, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("--repo %q must be a directory", *repo)
		}
		project = resolveProject(repoDir)
		if !project.isGit() {
			return fmt.Errorf("--repo %q must be inside a Git repository", *repo)
		}
	}

	db, err := openCLIIndex(ctx, scope.source, scope.cwd)
	if err != nil {
		return err
	}
	defer db.Close()
	if project.isGit() {
		scope.repoFolders, err = repoSessionFolders(ctx, db, project)
		if err != nil {
			return fmt.Errorf("find repository session folders: %w", err)
		}
	}
	rows, err := searchSessionTerms(ctx, db, terms, scope)
	if err != nil {
		return err
	}
	results := make([]searchResult, 0, len(rows))
	for _, row := range rows {
		results = append(results, searchResult{sessionResult: sessionOutput(row), SubagentMatch: row.hasSubagentMatch})
	}
	return json.NewEncoder(out).Encode(results)
}

func openCLIIndex(ctx context.Context, source, cwd string) (*sql.DB, error) {
	root, codex, path, legacy, err := paths()
	if err != nil {
		return nil, err
	}
	db, err := openUserIndex(ctx, path, legacy)
	if err != nil {
		return nil, fmt.Errorf("open search index: %w", err)
	}
	if _, err := compactCachedTitles(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("maintain search index: %w", err)
	}
	notify := func(bool) {}
	if source != sourceCodex {
		if err := syncIndex(ctx, db, root, cwd, notify); err != nil {
			db.Close()
			return nil, fmt.Errorf("refresh Pi sessions: %w", err)
		}
	}
	if source != sourcePi {
		if err := codex.sync(ctx, db, notify); err != nil {
			db.Close()
			return nil, fmt.Errorf("refresh Codex sessions: %w", err)
		}
	}
	return db, nil
}
