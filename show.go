package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"
)

const showUsage = "pesh show [--source all|pi|codex] [--archived] [--refresh] [--last N] ID\n       pesh show [--source all|pi|codex] [--archived] --around MATCH_REF [--context N]"

type showMessage struct {
	Role      string     `json:"role"`
	Text      string     `json:"text"`
	Timestamp *time.Time `json:"timestamp"`
}

type showResult struct {
	sessionResult
	Messages   []showMessage `json:"messages"`
	MatchIndex *int          `json:"match_index,omitempty"`
}

// Search references use a conversation ordinal, not a SQLite row ID: a
// refresh can replace every row even when the session only gained a message.
type matchReference struct {
	Path    string `json:"p"`
	Ordinal int    `json:"n"`
	Digest  string `json:"d"`
}

func matchDigest(role, text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(role+"\x00"+text)))
}

func encodeMatchRef(path string, ordinal int, role, text string) string {
	data, _ := json.Marshal(matchReference{path, ordinal, matchDigest(role, text)})
	return base64.RawURLEncoding.EncodeToString(data)
}

func decodeMatchRef(value string) (matchReference, error) {
	var ref matchReference
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || json.Unmarshal(data, &ref) != nil || ref.Path == "" || ref.Ordinal < 0 || len(ref.Digest) != 64 {
		return matchReference{}, fmt.Errorf("invalid match reference; use match_ref from pesh search")
	}
	return ref, nil
}

func runShow(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("show", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	source := flags.String("source", "all", "find the session in all, pi, or codex")
	archived := flags.Bool("archived", false, "allow archived Codex sessions")
	last := flags.Int("last", 20, "number of most recent messages to read")
	around := flags.String("around", "", "read around match_ref from pesh search")
	contextSize := flags.Int("context", 3, "messages before and after a match")
	refresh := flags.Bool("refresh", false, "refresh the index before reading a known ID")
	var reference string
	err := flags.Parse(args)
	if err == nil && flags.NArg() > 0 {
		reference = flags.Arg(0)
		err = flags.Parse(flags.Args()[1:])
	}
	if errors.Is(err, flag.ErrHelp) {
		_, err := fmt.Fprintln(out, "Usage: "+showUsage+`
Read a session as JSON. Use the id from pesh search, or its path for Pi.
--last N returns the last N user and assistant messages in conversation order (default 20).
--refresh updates the index first. Known sessions otherwise use the indexed snapshot.
--around MATCH_REF reads the matched message and up to N messages on each side
(--context N; default 3). It returns match_index, a zero-based offset into messages.
Use --archived to read archived Codex sessions. Flags can go before or after ID.
Example: pesh show --source codex ID --last 20`)
		return err
	}
	if err != nil {
		return err
	}
	used := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { used[f.Name] = true })
	var match matchReference
	if used["around"] {
		if reference != "" || used["last"] || used["refresh"] {
			return fmt.Errorf("--around cannot be combined with a session ID, --last, or --refresh")
		}
		match, err = decodeMatchRef(*around)
		if err != nil {
			return err
		}
		if *contextSize < 0 || *contextSize > 1000 {
			return fmt.Errorf("--context must be between 0 and 1000")
		}
	} else {
		if reference == "" || flags.NArg() != 0 {
			return fmt.Errorf("provide one session ID or Pi session path")
		}
		if used["context"] {
			return fmt.Errorf("--context requires --around")
		}
		if *last < 1 {
			return fmt.Errorf("--last must be a positive integer")
		}
	}
	scope, err := newSearchScope(*source, *archived)
	if err != nil {
		return err
	}
	_, _, path, _, err := paths()
	if err != nil {
		return err
	}
	var result showResult
	if !*refresh {
		db, err := openIndexSnapshot(ctx, path, true)
		if err != nil {
			return err
		}
		if db != nil {
			result, err = showFromIndex(ctx, db, scope, reference, *last, match, *contextSize)
			db.Close()
			if err == nil {
				return json.NewEncoder(out).Encode(result)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
	}
	if match.Path != "" {
		return fmt.Errorf("match not found in the index; run search again and use --archived if needed")
	}
	// A cold or incomplete cache still supports direct lookup by ID.
	db, err := openCLIIndex(ctx, scope.source, "", false)
	if err != nil {
		return err
	}
	defer db.Close()
	result, err = showFromIndex(ctx, db, scope, reference, *last, match, *contextSize)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("session %q not found", reference)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

func showFromIndex(ctx context.Context, db *sql.DB, scope searchScope, reference string, last int, match matchReference, window int) (showResult, error) {
	var result showResult
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if match.Path != "" {
		reference = match.Path
	}
	row, err := findSession(ctx, tx, scope, reference, match.Path != "")
	if err != nil {
		return result, err
	}
	result.sessionResult = sessionOutput(row)
	if match.Path == "" {
		result.Messages, err = readLastMessages(ctx, tx, row.ID, last)
	} else {
		start := max(0, match.Ordinal-window)
		index := match.Ordinal - start
		result.Messages, err = readMessagesAround(ctx, tx, row.ID, start, index+1+window)
		if err == nil {
			if index >= len(result.Messages) || matchDigest(result.Messages[index].Role, result.Messages[index].Text) != match.Digest {
				return showResult{}, fmt.Errorf("match changed; run pesh search again")
			}
			result.MatchIndex = &index
		}
	}
	return result, err
}

func findSession(ctx context.Context, tx *sql.Tx, scope searchScope, reference string, exactPath bool) (session, error) {
	// Check indexed IDs and exact Pi paths first. Read the header only for
	// Pi entries from older caches that predate indexed IDs.
	const base = `SELECT id,path,cwd,title,mtime,source,native_id,archived,origin FROM sessions
	 WHERE (?='' OR source=?) AND (archived=0 OR ?)`
	query := base + ` AND path=?`
	args := []any{scope.source, scope.source, scope.includeArchive, reference}
	if !exactPath {
		query = base + ` AND (native_id=? OR (source='pi' AND (path=? OR native_id='')))
		 ORDER BY (native_id=? OR path=?) DESC,mtime DESC,id DESC`
		args = append(args, reference, reference, reference)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return session{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var row session
		var modified int64
		if err := rows.Scan(&row.ID, &row.Path, &row.CWD, &row.Title, &modified, &row.Source, &row.NativeID, &row.Archived, &row.Origin); err != nil {
			return session{}, err
		}
		if row.Source == sourcePi && row.NativeID == "" {
			row.NativeID = readSessionID(row.Path)
		}
		if exactPath || row.NativeID == reference || (row.Source == sourcePi && row.Path == reference) {
			row.Modified = time.Unix(0, modified)
			return row, nil
		}
	}
	if err := rows.Err(); err != nil {
		return session{}, err
	}
	return session{}, sql.ErrNoRows
}

func readLastMessages(ctx context.Context, tx *sql.Tx, id int64, last int) ([]showMessage, error) {
	rows, err := tx.QueryContext(ctx, `WITH recent AS MATERIALIZED (
	 SELECT id FROM messages WHERE session_id=? AND role IN ('user','assistant')
	 ORDER BY id DESC LIMIT ?
	) SELECT m.role,m.text,m.sent_at FROM recent CROSS JOIN message_text m ON m.id=recent.id ORDER BY recent.id`, id, last)
	return scanShowMessages(rows, err)
}

func readMessagesAround(ctx context.Context, tx *sql.Tx, id int64, start, count int) ([]showMessage, error) {
	rows, err := tx.QueryContext(ctx, `WITH nearby AS MATERIALIZED (
	 SELECT id FROM messages WHERE session_id=? AND role IN ('user','assistant')
	 ORDER BY id LIMIT ? OFFSET ?
	) SELECT m.role,m.text,m.sent_at FROM nearby CROSS JOIN message_text m ON m.id=nearby.id ORDER BY nearby.id`, id, count, start)
	return scanShowMessages(rows, err)
}

func scanShowMessages(rows *sql.Rows, err error) ([]showMessage, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]showMessage, 0)
	for rows.Next() {
		var message showMessage
		var sentAt int64
		if err := rows.Scan(&message.Role, &message.Text, &sentAt); err != nil {
			return nil, err
		}
		if sentAt != 0 {
			timestamp := time.UnixMilli(sentAt).UTC()
			message.Timestamp = &timestamp
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}
