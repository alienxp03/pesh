package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

type codexSource struct {
	home, sqliteHome string
}

type codexThread struct {
	id, parent, path, cwd, title, origin string
	updated, recency, offset, ordinal    int64
	archived                             bool
	subagent                             bool
	stamp                                stamp
}

func codexKey(id string) string {
	if id == "" {
		return ""
	}
	return "codex:" + id
}

func isCodexID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func codexDatabase(path string) string {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(1000)"}
	return uri.String()
}

func (src codexSource) open(ctx context.Context) (*sql.DB, error) {
	state := filepath.Join(src.sqliteHome, "state_5.sqlite")
	history := filepath.Join(src.sqliteHome, "thread_history_1.sqlite")
	for _, path := range []string{state, history} {
		if _, err := os.Stat(path); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", codexDatabase(state))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS history; PRAGMA query_only=ON;`, codexDatabase(history)); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `SELECT thread_id,item_json,item_type,created_at_ms,rollout_ordinal,item_id FROM history.thread_items LIMIT 0`); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func codexOrigin(source, originator string) string {
	switch originator {
	case "Codex Desktop", "codex_work_desktop":
		return "app"
	case "codex-tui":
		return "cli"
	}
	switch source {
	case `{"custom":"chatgpt"}`:
		return "app"
	case "cli":
		return "cli"
	}
	return ""
}

func codexCatalog(ctx context.Context, tx *sql.Tx) (map[string]codexThread, error) {
	var hasOriginator bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('threads') WHERE name='originator')`).Scan(&hasOriginator); err != nil {
		return nil, err
	}
	originatorColumn := `''`
	if hasOriginator {
		originatorColumn = `coalesce(t.originator,'')`
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id, coalesce(e.parent_thread_id,''), coalesce(t.rollout_path,''), coalesce(t.cwd,''),
	 coalesce(nullif(trim(t.name),''),trim(t.title),''), coalesce(t.updated_at_ms,t.updated_at*1000),
	 coalesce(t.recency_at_ms,t.updated_at_ms,t.updated_at*1000), t.archived,
	 coalesce(p.next_rollout_byte_offset,-1),coalesce(p.next_rollout_ordinal,-1),
	 CASE WHEN json_valid(t.source) THEN json_type(t.source,'$.subagent') IS NOT NULL ELSE 0 END,
	 coalesce(t.source,''), `+originatorColumn+`
	 FROM threads t LEFT JOIN thread_spawn_edges e ON e.child_thread_id=t.id
	 LEFT JOIN history.thread_history_projection_state p ON p.thread_id=t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	threads := map[string]codexThread{}
	for rows.Next() {
		var t codexThread
		var source, originator string
		if err := rows.Scan(&t.id, &t.parent, &t.path, &t.cwd, &t.title, &t.updated, &t.recency, &t.archived,
			&t.offset, &t.ordinal, &t.subagent, &source, &originator); err != nil {
			return nil, err
		}
		if isCodexID(t.id) && filepath.IsAbs(t.cwd) {
			t.cwd = filepath.Clean(t.cwd)
			t.origin = codexOrigin(source, originator)
			threads[t.id] = t
		}
	}
	return threads, rows.Err()
}

func (src codexSource) sync(ctx context.Context, db *sql.DB, notify func(bool)) error {
	var projected *sql.Tx
	var threads map[string]codexThread
	store, err := src.open(ctx)
	if err == nil {
		defer store.Close()
		projected, err = store.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return fmt.Errorf("read Codex history: %w", err)
		}
		defer projected.Rollback()
		threads, err = codexCatalog(ctx, projected)
		for id, thread := range threads {
			if !src.isRolloutPath(thread.path) {
				thread.path = ""
				threads[id] = thread
			}
		}
	}
	if err != nil {
		detail := err.Error()
		if !errors.Is(err, fs.ErrNotExist) && !strings.Contains(detail, "no such table") && !strings.Contains(detail, "no such column") {
			return fmt.Errorf("read Codex catalog: %w", err)
		}
		projected = nil
		threads, err = src.rolloutCatalog(ctx)
		if err != nil {
			return fmt.Errorf("scan Codex rollouts: %w", err)
		}
	}
	return syncCodexThreads(ctx, db, projected, threads, notify)
}

func topCodexParent(thread codexThread, threads map[string]codexThread) string {
	// Flatten descendants to the same parent that the picker can resume.
	seen := map[string]bool{thread.id: true}
	root := ""
	for thread.parent != "" && !seen[thread.parent] {
		parent, exists := threads[thread.parent]
		if !exists {
			return root
		}
		seen[parent.id] = true
		root, thread = parent.id, parent
	}
	if thread.parent != "" {
		return ""
	}
	return root
}

func (t codexThread) revision() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q %q %q %q %q %v %v %d %d %d %d %d %d",
		t.path, t.parent, t.cwd, t.title, t.origin, t.archived, t.subagent, t.updated, t.recency, t.offset, t.ordinal, t.stamp.mtime, t.stamp.size))))
}

type codexChange struct {
	thread             codexThread
	previous, revision string
}

func syncCodexThreads(ctx context.Context, db *sql.DB, history *sql.Tx, threads map[string]codexThread, notify func(bool)) error {
	rows, err := db.QueryContext(ctx, `SELECT native_id,source_revision FROM sessions WHERE source='codex'`)
	if err != nil {
		return err
	}
	known := map[string]string{}
	for rows.Next() {
		var id, rev string
		if err := rows.Scan(&id, &rev); err != nil {
			rows.Close()
			return err
		}
		known[id] = rev
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	var changed []codexChange
	for _, thread := range threads {
		thread.parent = topCodexParent(thread, threads)
		if history != nil && thread.path != "" && (thread.parent != "" || (thread.offset < 0 && !thread.subagent)) {
			// Some linked children and older threads have messages only on disk.
			if info, err := os.Lstat(thread.path); err == nil && info.Mode().IsRegular() {
				thread.stamp = stamp{info.ModTime().UnixNano(), info.Size()}
			}
		}
		prev := known[thread.id]
		delete(known, thread.id)
		if rev := thread.revision(); rev != prev {
			changed = append(changed, codexChange{thread, prev, rev})
		}
	}
	if len(changed) == 0 && len(known) == 0 {
		return nil
	}
	sort.Slice(changed, func(i, j int) bool {
		a, b := changed[i].thread, changed[j].thread
		if (a.parent == "") != (b.parent == "") {
			return a.parent == ""
		}
		return a.recency > b.recency
	})
	notify(true)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, change := range changed {
		if err := updateCodexThread(ctx, tx, history, change); err != nil {
			return fmt.Errorf("index Codex thread %s: %w", change.thread.id, err)
		}
	}
	// The current catalog decides parentage. Children refreshed above may have
	// moved to a different parent since the previous scan.
	for id, rev := range known {
		args := []any{codexKey(id), rev}
		const stale = `SELECT id FROM sessions WHERE path=? AND source_revision=?`
		if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id IN (`+stale+`)`, args...); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id IN (`+stale+`)`, args...); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	notify(false)
	return nil
}

func updateCodexThread(ctx context.Context, tx, history *sql.Tx, change codexChange) error {
	thread := change.thread
	var messages []message
	var err error
	if history != nil {
		messages, err = projectedCodexMessages(ctx, history, thread.id)
		if err != nil {
			return err
		}
	}
	if thread.stamp.size > 0 && len(messages) == 0 {
		messages, err = rolloutCodexMessages(ctx, thread)
		if err != nil {
			return err
		}
	}
	title := thread.title
	if title != "" {
		messages = append([]message{{role: "title", text: title}}, messages...)
	} else {
		title = codexTitle(messages)
	}
	key, parentKey := codexKey(thread.id), codexKey(thread.parent)
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO sessions(path,cwd,title,mtime,size,has_message_times,parent_id,source,native_id,archived,source_revision,origin)
	 SELECT ?,?,?,?,0,1,p.id,'codex',?,?,?,? FROM (SELECT 1) LEFT JOIN sessions p ON p.path=? AND p.parent_id IS NULL
	 WHERE ?='' OR p.id IS NOT NULL
	 ON CONFLICT(path) DO UPDATE SET cwd=excluded.cwd,title=excluded.title,mtime=excluded.mtime,parent_id=excluded.parent_id,
	 archived=excluded.archived,source_revision=excluded.source_revision,origin=excluded.origin
	 WHERE sessions.source_revision=? RETURNING id`, key, thread.cwd, shortDisplayTitle(title), time.UnixMilli(thread.recency).UnixNano(),
		thread.id, thread.archived, change.revision, thread.origin, parentKey, parentKey, change.previous).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return replaceMessages(ctx, tx, id, messages)
}

type codexItem struct {
	Type, ID, Text string
	Content        []struct{ Type, Text string }
}

func (item codexItem) visible(at int64) (message, bool) {
	var role string
	switch strings.ToLower(item.Type) {
	case "usermessage":
		role = "user"
	case "agentmessage":
		role = "assistant"
	default:
		return message{}, false
	}
	text := item.Text
	if text == "" {
		var parts []string
		for _, part := range item.Content {
			if strings.EqualFold(part.Type, "text") {
				parts = append(parts, part.Text)
			}
		}
		text = strings.Join(parts, "\n")
	}
	return message{role: role, text: text, sentAt: at}, strings.TrimSpace(text) != ""
}

func projectedCodexMessages(ctx context.Context, history *sql.Tx, id string) ([]message, error) {
	rows, err := history.QueryContext(ctx, `SELECT item_json,coalesce(created_at_ms,0)
	 FROM history.thread_items WHERE thread_id=? AND item_type IN ('userMessage','agentMessage')
	 ORDER BY rollout_ordinal,item_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []message
	for rows.Next() {
		var raw []byte
		var at int64
		if err := rows.Scan(&raw, &at); err != nil {
			return nil, err
		}
		var item codexItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		if msg, visible := item.visible(at); visible {
			messages = append(messages, msg)
		}
	}
	return messages, rows.Err()
}

func codexTitle(messages []message) string {
	for _, msg := range messages {
		if msg.role != "user" {
			continue
		}
		title := []rune(strings.Join(strings.Fields(msg.text), " "))
		if len(title) > 160 {
			return string(title[:160]) + "…"
		}
		return string(title)
	}
	return "Untitled Codex session"
}
