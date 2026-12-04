package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"
)

const showUsage = "pesh show [--source all|pi|codex] [--archived] [--last N] ID"

type showMessage struct {
	Role      string     `json:"role"`
	Text      string     `json:"text"`
	Timestamp *time.Time `json:"timestamp"`
}

type showResult struct {
	sessionResult
	Messages []showMessage `json:"messages"`
}

func runShow(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("show", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	source := flags.String("source", "all", "find the session in all, pi, or codex")
	archived := flags.Bool("archived", false, "allow archived Codex sessions")
	last := flags.Int("last", 20, "number of most recent messages to read")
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
Use --archived to read archived Codex sessions. Flags can go before or after ID.
Example: pesh show --source codex ID --last 20`)
		return err
	}
	if err != nil {
		return err
	}
	if reference == "" || flags.NArg() != 0 {
		return fmt.Errorf("provide one session ID or Pi session path")
	}
	if *last < 1 {
		return fmt.Errorf("--last must be a positive integer")
	}
	scope, err := newSearchScope(*source, *archived)
	if err != nil {
		return err
	}
	db, err := openCLIIndex(ctx, scope.source, "")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := findSession(ctx, tx, scope, reference)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("session %q not found", reference)
	}
	if err != nil {
		return err
	}
	messages, err := readLastMessages(ctx, tx, row.ID, *last)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(showResult{sessionResult: sessionOutput(row), Messages: messages})
}

func findSession(ctx context.Context, tx *sql.Tx, scope searchScope, reference string) (session, error) {
	// Check indexed IDs and exact Pi paths first. Read the header only for
	// Pi entries from older caches that predate indexed IDs.
	const query = `SELECT id,path,cwd,title,mtime,source,native_id,archived,origin FROM sessions
	 WHERE (?='' OR source=?) AND (archived=0 OR ?)
	 AND (native_id=? OR (source='pi' AND (path=? OR native_id='')))
	 ORDER BY (native_id=? OR path=?) DESC,mtime DESC,id DESC`
	rows, err := tx.QueryContext(ctx, query, scope.source, scope.source, scope.includeArchive, reference, reference, reference, reference)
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
		if row.NativeID == reference || (row.Source == sourcePi && row.Path == reference) {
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
