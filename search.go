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
	"unicode/utf8"
)

const searchUsage = "pesh search [--source all|pi|codex] [--cwd DIR] [--repo DIR] [--archived] [--since TIME] [--until TIME] [--limit N] [--exclude-session ID] [--wait] [TERM ...]"

type sessionResult struct {
	Source   string    `json:"source"`
	Origin   string    `json:"origin,omitempty"`
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	CWD      string    `json:"cwd"`
	Path     string    `json:"path,omitempty"`
	Modified time.Time `json:"modified"`
	Archived bool      `json:"archived"`
}

type searchResult struct {
	sessionResult
	SubagentMatch bool           `json:"subagent_match"`
	Excerpt       *searchExcerpt `json:"excerpt,omitempty"`
	MatchRef      string         `json:"match_ref,omitempty"`
}

type searchExcerpt struct {
	Role       string `json:"role"`
	Text       string `json:"text"`
	MatchStart int    `json:"match_start"`
	MatchEnd   int    `json:"match_end"`
}

func sessionOutput(row session) sessionResult {
	result := sessionResult{
		Source: row.Source, Origin: row.Origin, ID: row.NativeID, Title: row.Title, CWD: row.CWD,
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
	wait := flags.Bool("wait", false, "wait to refresh even if a concurrent refresh is running")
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
	var excluded []string
	flags.Func("exclude-session", "omit this session ID or Pi path (repeatable)", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("expected a session ID or Pi path")
		}
		excluded = append(excluded, value)
		return nil
	})
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := fmt.Fprintln(out, "Usage: "+searchUsage+`
Search local sessions and write a JSON array with the newest matches first.
Term matches include one excerpt with up to 80 characters on each side.
All terms must match. Quote a phrase to match it as a unit.
Provide a term, a folder or repo, or a time bound. Put flags before terms.
--limit N sets the maximum result count (default 100).
--exclude-session ID omits a session ID or Pi path. Repeat to omit more.
--wait always waits to refresh instead of reading the committed index during another refresh.
Use a result's match_ref with pesh show --around to read nearby messages.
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
	scope.excludedSessions = excluded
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

	db, err := openCLIIndex(ctx, scope.source, scope.cwd, !*wait)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if project.isGit() {
		scope.repoFolders, err = repoSessionFolders(ctx, tx, project)
		if err != nil {
			return fmt.Errorf("find repository session folders: %w", err)
		}
	}
	rows, err := searchSessionTerms(ctx, tx, terms, scope)
	if err != nil {
		return err
	}
	matches, err := searchExcerpts(ctx, tx, rows, terms, scope.includeArchive)
	if err != nil {
		return err
	}
	results := make([]searchResult, 0, len(rows))
	for _, row := range rows {
		match := matches[row.ID]
		results = append(results, searchResult{
			sessionResult: sessionOutput(row), SubagentMatch: row.hasSubagentMatch, Excerpt: match.excerpt, MatchRef: match.ref,
		})
	}
	return json.NewEncoder(out).Encode(results)
}

type searchMatch struct {
	excerpt *searchExcerpt
	ref     string
}

func searchExcerpts(ctx context.Context, db indexQueryer, sessions []session, terms []string, includeArchive bool) (map[int64]searchMatch, error) {
	if len(sessions) == 0 || len(terms) == 0 {
		return nil, nil
	}
	ids := make([]int64, len(sessions))
	for i, session := range sessions {
		ids[i] = session.ID
	}
	encodedIDs, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	phrases := make([]string, len(terms))
	for i, term := range terms {
		phrases[i] = matchPhrase(term)
	}
	encodedPhrases, err := json.Marshal(phrases)
	if err != nil {
		return nil, err
	}
	// Prefer conversation text (including child runs), then the message that
	// matches the most terms. Load text only for the selected rows.
	rows, err := db.QueryContext(ctx, `WITH candidates AS (
	 SELECT coalesce(s.parent_id,s.id) AS session_id,m.id AS message_id,m.role,s.path,s.id AS matched_session,
	  row_number() OVER (PARTITION BY coalesce(s.parent_id,s.id)
	   ORDER BY m.role='title',count(*) DESC,m.id) AS position
	 FROM json_each(?) term CROSS JOIN search CROSS JOIN messages m ON m.id=search.rowid
	 CROSS JOIN sessions s ON s.id=m.session_id
	 WHERE search MATCH term.value AND (s.archived=0 OR ?)
	 AND coalesce(s.parent_id,s.id) IN (SELECT value FROM json_each(?))
	 GROUP BY m.id
	), picked AS MATERIALIZED (
	 SELECT session_id,message_id,role,path,matched_session FROM candidates WHERE position=1
	)
	SELECT picked.session_id,picked.role,highlight(search,0,?,?),picked.path,
	 CASE WHEN picked.role IN ('user','assistant') THEN (
	  SELECT count(*) FROM messages before
	  WHERE before.session_id=picked.matched_session AND before.id<picked.message_id AND before.role IN ('user','assistant')
	 ) ELSE -1 END,
	 CASE WHEN picked.role IN ('user','assistant') THEN m.text ELSE '' END
	FROM picked CROSS JOIN search ON search.rowid=picked.message_id
	CROSS JOIN message_text m ON m.id=picked.message_id WHERE search MATCH ?`,
		string(encodedPhrases), includeArchive, string(encodedIDs), matchOpen, matchClose, strings.Join(phrases, " OR "))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	matches := make(map[int64]searchMatch, len(sessions))
	for rows.Next() {
		var id int64
		var ordinal int
		var role, marked, path, messageText string
		if err := rows.Scan(&id, &role, &marked, &path, &ordinal, &messageText); err != nil {
			return nil, err
		}
		if excerpt := excerptAroundMatch(marked, role); excerpt != nil {
			match := searchMatch{excerpt: excerpt}
			if ordinal >= 0 {
				match.ref = encodeMatchRef(path, ordinal, role, messageText)
			}
			matches[id] = match
		}
	}
	return matches, rows.Err()
}

func excerptAroundMatch(marked, role string) *searchExcerpt {
	const contextChars = 80
	before, rest, ok := strings.Cut(marked, matchOpen)
	if !ok {
		return nil
	}
	match, after, ok := strings.Cut(rest, matchClose)
	if !ok {
		return nil
	}
	after = strings.ReplaceAll(strings.ReplaceAll(after, matchOpen, ""), matchClose, "")
	if chars := []rune(before); len(chars) > contextChars {
		before = "…" + string(chars[len(chars)-contextChars:])
	}
	if chars := []rune(after); len(chars) > contextChars {
		after = string(chars[:contextChars]) + "…"
	}
	start := utf8.RuneCountInString(before)
	return &searchExcerpt{Role: role, Text: before + match + after, MatchStart: start, MatchEnd: start + utf8.RuneCountInString(match)}
}
