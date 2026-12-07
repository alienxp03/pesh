package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const indexVersion = 6

// Keep this cache filename generation stable for in-place schema migrations.
const indexCacheGeneration = 4
const maxDisplayTitleRunes = 160
const defaultSearchLimit = 100

const (
	sourcePi    = "pi"
	sourceCodex = "codex"
)

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
 id INTEGER PRIMARY KEY, path TEXT NOT NULL UNIQUE, cwd TEXT NOT NULL, title TEXT NOT NULL,
 mtime INTEGER NOT NULL, size INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS session_time ON sessions(mtime DESC);
CREATE INDEX IF NOT EXISTS session_folder ON sessions(cwd, mtime DESC);
CREATE TABLE IF NOT EXISTS messages (
 id INTEGER PRIMARY KEY, session_id INTEGER NOT NULL, role TEXT NOT NULL, text TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS message_session ON messages(session_id, id);`

const compressedSearchSchema = `
DROP TRIGGER IF EXISTS message_add;
DROP TRIGGER IF EXISTS message_remove;
DROP TABLE IF EXISTS search;
CREATE VIEW message_text AS SELECT id,session_id,role,sent_at,
 CASE WHEN typeof(text)='blob' THEN pesh_unpack(text) ELSE text END AS text FROM messages;
CREATE VIRTUAL TABLE search USING fts5(text, content='message_text', content_rowid='id', tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS message_add AFTER INSERT ON messages BEGIN
 INSERT INTO search(rowid,text) VALUES(new.id,CASE WHEN typeof(new.text)='blob' THEN pesh_unpack(new.text) ELSE new.text END);
END;
CREATE TRIGGER IF NOT EXISTS message_remove AFTER DELETE ON messages BEGIN
 INSERT INTO search(search,rowid,text) VALUES('delete',old.id,CASE WHEN typeof(old.text)='blob' THEN pesh_unpack(old.text) ELSE old.text END);
END;
INSERT INTO search(search) VALUES('rebuild');`

type session struct {
	ID               int64
	Path, CWD, Title string
	Source, NativeID string
	Origin           string
	Modified         time.Time
	Archived         bool
	sourceRevision   string
	hasMessageTimes  bool
	hasSubagentMatch bool
}

type stamp struct{ mtime, size int64 }
type indexedFile struct {
	stamp
	hasMessageTimes bool
}
type sessionFile struct {
	path, parent string
	stamp        stamp
}
type message struct {
	role, text string
	marked     string // FTS highlight markers, separate from Markdown source
	sentAt     int64
}
type progress struct {
	busy     bool
	revision uint64
	err      error
}

func openIndex(ctx context.Context, path string) (*sql.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(3000)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err = db.ExecContext(ctx, `PRAGMA journal_mode=WAL;`); err == nil {
		err = setupSchema(ctx, db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func setupSchema(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version == indexVersion {
		return nil
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > indexVersion {
		return fmt.Errorf("unsupported cache version %d", version)
	}
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	if version == 0 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN sent_at INTEGER NOT NULL DEFAULT 0;
		 ALTER TABLE sessions ADD COLUMN has_message_times INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return err
		}
	}
	if version < 2 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN parent_id INTEGER;
		 CREATE INDEX session_parent ON sessions(parent_id) WHERE parent_id IS NOT NULL;`); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err := conn.ExecContext(ctx, `UPDATE messages SET text=pesh_pack(CAST(text AS BLOB))
		 WHERE length(CAST(text AS BLOB))>=?`, minCompressedText); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, compressedSearchSchema); err != nil {
			return err
		}
	}
	if version < 4 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN source TEXT NOT NULL DEFAULT 'pi';
		 ALTER TABLE sessions ADD COLUMN native_id TEXT NOT NULL DEFAULT '';
		 ALTER TABLE sessions ADD COLUMN archived INTEGER NOT NULL DEFAULT 0;
		 ALTER TABLE sessions ADD COLUMN source_revision TEXT NOT NULL DEFAULT '';
		 CREATE INDEX session_source ON sessions(source,mtime DESC);`); err != nil {
			return err
		}
	}
	if version < 5 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN origin TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if version < 6 {
		if _, err := conn.ExecContext(ctx, `CREATE TABLE refreshed_sources (source TEXT PRIMARY KEY) WITHOUT ROWID`); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", indexVersion)); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `COMMIT`)
	return err
}

func sessionFiles(root, cwd string) ([]sessionFile, error) {
	entries, err := readSessionDir(root)
	if err != nil {
		return nil, err
	}
	files, children, err := scanSessionDir(root, entries)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "--") || !strings.HasSuffix(entry.Name(), "--") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		entries, err := readSessionDir(path)
		if err != nil {
			return nil, err
		}
		parents, runs, err := scanSessionDir(path, entries)
		if err != nil {
			return nil, err
		}
		files = append(files, parents...)
		children = append(children, runs...)
	}
	current := "--" + strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(strings.TrimPrefix(cwd, "/")) + "--"
	sort.Slice(files, func(i, j int) bool {
		a, b := files[i], files[j]
		ac, bc := filepath.Base(filepath.Dir(a.path)) == current, filepath.Base(filepath.Dir(b.path)) == current
		if ac != bc {
			return ac
		}
		return a.stamp.mtime > b.stamp.mtime
	})
	// A child can be indexed only after its parent has a row in the cache.
	return append(files, children...), nil
}

func readSessionDir(path string) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

func scanSessionDir(dir string, entries []fs.DirEntry) (parents, children []sessionFile, err error) {
	// Look for siblings by name so a normal session costs no extra filesystem calls.
	dirs := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() {
			dirs[entry.Name()] = true
		}
	}
	for _, entry := range entries {
		stem, jsonl := strings.CutSuffix(entry.Name(), ".jsonl")
		if !jsonl || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		path := filepath.Join(dir, entry.Name())
		parents = append(parents, sessionFile{path: path, stamp: stamp{info.ModTime().UnixNano(), info.Size()}})
		if dirs[stem] {
			runs, err := subagentFiles(filepath.Join(dir, stem), path)
			if err != nil {
				return nil, nil, err
			}
			children = append(children, runs...)
		}
	}
	return parents, children, nil
}

// pi-subagents stores a child at <parent stem>/<run ID>/run-N/session.jsonl.
func subagentFiles(dir, parent string) ([]sessionFile, error) {
	runs, err := readSessionDir(dir)
	if err != nil {
		return nil, err
	}
	var files []sessionFile
	for _, run := range runs {
		if !run.IsDir() {
			continue
		}
		runDir := filepath.Join(dir, run.Name())
		tasks, err := readSessionDir(runDir)
		if err != nil {
			return nil, err
		}
		for _, task := range tasks {
			index, found := strings.CutPrefix(task.Name(), "run-")
			if !task.IsDir() || !found {
				continue
			}
			if _, err := strconv.ParseUint(index, 10, 64); err != nil {
				continue
			}
			path := filepath.Join(runDir, task.Name(), "session.jsonl")
			info, err := os.Lstat(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if info.Mode().IsRegular() {
				files = append(files, sessionFile{path: path, parent: parent, stamp: stamp{info.ModTime().UnixNano(), info.Size()}})
			}
		}
	}
	return files, nil
}

func parseSession(ctx context.Context, source io.Reader) (cwd, title, nativeID string, messages []message, err error) {
	r := bufio.NewReaderSize(source, 64*1024)
	var first string
	for {
		if err := ctx.Err(); err != nil {
			return "", "", "", nil, err
		}
		line, readErr := readPiRecord(ctx, r)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", "", "", nil, readErr
		}
		if len(line) > 0 {
			var entry struct {
				Type, CWD, Name, ID string
				Timestamp           json.RawMessage
				Message             struct {
					Role               string
					Content, Timestamp json.RawMessage
				}
			}
			if json.Unmarshal(line, &entry) == nil {
				switch entry.Type {
				case "session":
					cwd, nativeID = entry.CWD, entry.ID
				case "session_info":
					title = strings.TrimSpace(entry.Name)
				case "message":
					role := entry.Message.Role
					if role != "user" && role != "assistant" {
						break
					}
					text := visibleText(entry.Message.Content)
					if strings.TrimSpace(text) == "" {
						break
					}
					if first == "" && role == "user" {
						first = strings.Join(strings.Fields(text), " ")
						runes := []rune(first)
						if len(runes) > 160 {
							first = string(runes[:160]) + "…"
						}
					}
					sentAt := parseMessageTime(entry.Timestamp)
					if sentAt == 0 {
						sentAt = parseMessageTime(entry.Message.Timestamp)
					}
					messages = append(messages, message{role: role, text: text, sentAt: sentAt})
				}
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	if cwd != "" {
		cwd = filepath.Clean(cwd)
	}
	if title != "" {
		messages = append([]message{{role: "title", text: title}}, messages...)
	} else {
		title = first
	}
	return cwd, title, nativeID, messages, nil
}

// Pi writes compact records with the envelope fields in this order. Other
// layouts still go through JSON decoding. Skip tool output before copying or
// decoding the payload, which can be several MiB on a single line.
func piToolResult(line []byte) bool {
	line, ok := bytes.CutPrefix(line, []byte(`{"type":"message","id":`))
	if !ok {
		return false
	}
	for _, next := range []string{`,"parentId":`, `,"timestamp":`, `,"message":`} {
		if bytes.HasPrefix(line, []byte(`null`)) {
			line = line[len(`null`):]
		} else {
			if len(line) == 0 || line[0] != '"' {
				return false
			}
			value, rest, found := bytes.Cut(line[1:], []byte(`"`))
			if !found || bytes.ContainsRune(value, '\\') {
				return false
			}
			line = rest
		}
		line, ok = bytes.CutPrefix(line, []byte(next))
		if !ok {
			return false
		}
	}
	return bytes.HasPrefix(line, []byte(`{"role":"toolResult",`)) ||
		bytes.HasPrefix(line, []byte(`{"role":"toolResult"}`))
}

func readPiRecord(ctx context.Context, r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	keep := !piToolResult(line)
	if keep && err != bufio.ErrBufferFull {
		return line, err
	}
	var record []byte
	for {
		if keep {
			record = append(record, line...)
		}
		if err != bufio.ErrBufferFull {
			return record, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, err = r.ReadSlice('\n')
	}
}

func parseMessageTime(raw json.RawMessage) int64 {
	var ms int64
	if json.Unmarshal(raw, &ms) == nil && ms > 0 {
		return ms
	}
	var stamp string
	if json.Unmarshal(raw, &stamp) == nil {
		if parsed, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
			return parsed.UnixMilli()
		}
	}
	return 0
}

func readSessionID(path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	reader := bufio.NewScanner(file)
	if !reader.Scan() {
		return ""
	}
	var header struct{ Type, ID string }
	if json.Unmarshal(reader.Bytes(), &header) != nil || header.Type != "session" {
		return ""
	}
	return header.ID
}

func visibleText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct{ Type, Text string }
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, block := range blocks {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

var errMessageLayoutChanged = errors.New("indexed messages do not match the session file")

func shortDisplayTitle(title string) string {
	count, cutoff := 0, 0
	for offset := range title {
		if count == maxDisplayTitleRunes-1 {
			cutoff = offset
		}
		if count == maxDisplayTitleRunes {
			return title[:cutoff] + "…"
		}
		count++
	}
	return title
}

type parsedSession struct {
	sessionFile
	cwd, title, nativeID string
	messages             []message
}

func parseSessionFile(ctx context.Context, file sessionFile) (*parsedSession, error) {
	source, err := os.Open(file.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer source.Close()
	cwd, title, nativeID, messages, err := parseSession(ctx, io.LimitReader(source, file.stamp.size))
	if err != nil || !filepath.IsAbs(cwd) {
		return nil, err
	}
	if title == "" {
		title = "Untitled session"
	}
	return &parsedSession{file, cwd, shortDisplayTitle(title), nativeID, messages}, nil
}

func writePiSessions(ctx context.Context, db *sql.DB, sessions []*parsedSession) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	written := false
	for _, s := range sessions {
		ok, err := s.write(ctx, tx)
		if err != nil {
			return false, err
		}
		written = written || ok
	}
	return written, tx.Commit()
}

func (s *parsedSession) write(ctx context.Context, tx *sql.Tx) (bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO sessions(path,cwd,title,mtime,size,native_id,has_message_times,parent_id)
 SELECT ?,?,?,?,?,?,1,p.id FROM (SELECT 1) LEFT JOIN sessions p ON p.path=? AND p.parent_id IS NULL
 WHERE ?='' OR p.id IS NOT NULL
 ON CONFLICT(path) DO UPDATE SET cwd=excluded.cwd,title=excluded.title,mtime=excluded.mtime,size=excluded.size,
 native_id=excluded.native_id,has_message_times=1,parent_id=excluded.parent_id
 WHERE excluded.mtime >= sessions.mtime RETURNING id`,
		s.path, s.cwd, s.title, s.stamp.mtime, s.stamp.size, s.nativeID, s.parent, s.parent).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := replaceMessages(ctx, tx, id, s.messages); err != nil {
		return false, err
	}
	return true, nil
}

func replaceMessages(ctx context.Context, tx *sql.Tx, id int64, messages []message) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id=?`, id); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO messages(session_id,role,text,sent_at) VALUES(?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, msg := range messages {
		packed, err := packText(msg.text)
		if err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, id, msg.role, packed, msg.sentAt); err != nil {
			return err
		}
	}
	return nil
}

// Fill timestamps on existing message rows without rewriting the FTS index.
func backfillMessageTimes(ctx context.Context, db *sql.DB, file sessionFile, nativeID string, messages []message) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var sessionID int64
	err = tx.QueryRowContext(ctx, `UPDATE sessions SET has_message_times=1,native_id=?
	 WHERE path=? AND mtime=? AND size=? AND has_message_times=0 RETURNING id`, nativeID, file.path, file.stamp.mtime, file.stamp.size).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,role FROM messages WHERE session_id=? ORDER BY id`, sessionID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var role string
		if err := rows.Scan(&id, &role); err != nil {
			return false, err
		}
		if len(ids) >= len(messages) || role != messages[len(ids)].role {
			return false, errMessageLayoutChanged
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(ids) != len(messages) {
		return false, errMessageLayoutChanged
	}
	stmt, err := tx.PrepareContext(ctx, `UPDATE messages SET sent_at=? WHERE id=?`)
	if err != nil {
		return false, err
	}
	defer stmt.Close()
	for i, id := range ids {
		if sentAt := messages[i].sentAt; sentAt != 0 {
			if _, err := stmt.ExecContext(ctx, sentAt, id); err != nil {
				return false, err
			}
		}
	}
	return true, tx.Commit()
}

func deleteSession(ctx context.Context, db *sql.DB, path string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const sessionAndChildren = `path=? OR parent_id=(SELECT id FROM sessions WHERE path=?)`
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id IN (SELECT id FROM sessions WHERE `+sessionAndChildren+`)`, path, path); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE `+sessionAndChildren, path, path); err != nil {
		return err
	}
	return tx.Commit()
}

func readStamps(ctx context.Context, db *sql.DB) (map[string]indexedFile, error) {
	rows, err := db.QueryContext(ctx, `SELECT path,mtime,size,has_message_times FROM sessions WHERE source='pi'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := map[string]indexedFile{}
	for rows.Next() {
		var path string
		var s indexedFile
		if err := rows.Scan(&path, &s.mtime, &s.size, &s.hasMessageTimes); err != nil {
			return nil, err
		}
		known[path] = s
	}
	return known, rows.Err()
}

func watchIndex(ctx context.Context, db *sql.DB, path, root, cwd string, codex codexSource, preferCodex bool, report func(progress)) {
	// Compare data_version on the same connection to notice commits by other
	// processes, including when this picker skips a refresh.
	reader, err := db.Conn(ctx)
	if err != nil {
		report(progress{err: err})
		return
	}
	defer reader.Close()
	var dataVersion, revision uint64
	titlesReady := false
	for ctx.Err() == nil {
		var current uint64
		err := reader.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&current)
		if err == nil && dataVersion != current {
			dataVersion = current
			revision++
		}
		notify := func(working bool) {
			if !working {
				revision++
			}
			report(progress{busy: true, revision: revision})
		}
		lock, lockErr := tryIndexRefresh(path)
		if lock != nil {
			var titlesErr error
			if !titlesReady {
				var shortened bool
				shortened, titlesErr = compactCachedTitles(ctx, db)
				titlesReady = titlesErr == nil
				if shortened {
					notify(false)
				}
			}
			err = errors.Join(err, titlesErr, refreshIndex(ctx, db, root, cwd, codex, "", preferCodex, notify))
			lock.Close()
		}
		report(progress{busy: lock == nil && lockErr == nil, revision: revision, err: errors.Join(err, lockErr)})
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func syncIndex(ctx context.Context, db *sql.DB, root, cwd string, notify func(bool)) error {
	known, err := readStamps(ctx, db)
	if err != nil {
		return err
	}
	files, err := sessionFiles(root, cwd)
	if err != nil {
		return err
	}
	busy := false
	var firstErr error
	changed := func() {
		if !busy {
			busy = true
			notify(true)
		}
	}
	const batchSize, batchBytes = 32, 64 << 20
	batch := make([]*parsedSession, 0, batchSize)
	var inputBytes int64
	var published bool
	result := func(path string, written bool, err error) {
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("index %s: %w", filepath.Base(path), err)
		}
		if written && err == nil {
			published = true
			notify(false)
		}
	}
	flush := func() {
		if len(batch) == 0 {
			return
		}
		written, err := writePiSessions(ctx, db, batch)
		if err == nil || len(batch) == 1 || ctx.Err() != nil {
			result(batch[0].path, written, err)
		} else {
			// The batch rolled back. Isolate a bad session without dropping its neighbors.
			for i, s := range batch {
				written, err := writePiSessions(ctx, db, batch[i:i+1])
				result(s.path, written, err)
			}
		}
		clear(batch)
		batch, inputBytes = batch[:0], 0
	}
	for _, file := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		old, exists := known[file.path]
		delete(known, file.path)
		unchanged := exists && old.stamp == file.stamp
		if unchanged && old.hasMessageTimes {
			continue
		}
		changed()
		if inputBytes+file.stamp.size > batchBytes {
			flush()
		}
		s, err := parseSessionFile(ctx, file)
		if s == nil {
			result(file.path, false, err)
			continue
		}
		if unchanged {
			flush()
			written, err := backfillMessageTimes(ctx, db, file, s.nativeID, s.messages)
			if !errors.Is(err, errMessageLayoutChanged) {
				result(file.path, written, err)
				continue
			}
		}
		batch = append(batch, s)
		inputBytes += file.stamp.size
		// Publish the first result before parsing more files or collecting a batch.
		if !published || len(batch) == batchSize || inputBytes >= batchBytes {
			flush()
		}
	}
	flush()
	for path := range known {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		changed()
		if err := deleteSession(ctx, db, path); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		notify(false)
	}
	return firstErr
}

func matchPhrase(query string) string { return `"` + strings.ReplaceAll(query, `"`, `""`) + `"` }
func shortQuery(query string) bool    { return query != "" && utf8.RuneCountInString(query) < 3 }

type searchScope struct {
	cwd, source                  string
	includeArchive               bool
	repoFolders                  []string // nil means there is no repository filter
	excludedSessions             []string
	modifiedSince, modifiedUntil time.Time
	limit                        int
}

func searchSessions(ctx context.Context, db *sql.DB, query string, scope searchScope) ([]session, error) {
	if shortQuery(query) {
		return nil, nil
	}
	var terms []string
	if query != "" {
		terms = []string{query}
	}
	return searchSessionTerms(ctx, db, terms, scope)
}

type indexQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func searchSessionTerms(ctx context.Context, db indexQueryer, terms []string, scope searchScope) ([]session, error) {
	if scope.repoFolders != nil && len(scope.repoFolders) == 0 {
		return nil, nil
	}
	const columns = `s.id,s.path,s.cwd,s.title,s.mtime,s.has_message_times,s.source,s.native_id,s.archived,s.source_revision,s.origin`
	sqlText := `SELECT ` + columns + `,0 FROM sessions s WHERE s.parent_id IS NULL`
	var args []any
	if len(terms) > 0 {
		// Group and rank IDs before loading result titles and other display fields.
		if len(terms) == 1 {
			sqlText = `WITH sources AS (
			 SELECT m.session_id FROM search JOIN messages m ON m.id=search.rowid
			 WHERE search MATCH ? GROUP BY m.session_id`
			args = append(args, matchPhrase(terms[0]))
		} else {
			phrases := make([]string, len(terms))
			for i, term := range terms {
				phrases[i] = matchPhrase(term)
			}
			encoded, err := json.Marshal(phrases)
			if err != nil {
				return nil, err
			}
			sqlText = `WITH sources AS (
			 SELECT m.session_id,term.key AS term_id
			 FROM json_each(?) term CROSS JOIN search JOIN messages m ON m.id=search.rowid
			 WHERE search MATCH term.value GROUP BY term.key,m.session_id`
			args = append(args, string(encoded))
		}
		sqlText += `
		), hits AS (
		 SELECT coalesce(source.parent_id,source.id) AS id,max(source.parent_id IS NOT NULL) AS child
		 FROM sources CROSS JOIN sessions source ON source.id=sources.session_id WHERE 1`
		if !scope.includeArchive {
			sqlText += ` AND source.archived=0`
		}
		sqlText += ` GROUP BY 1`
		if len(terms) > 1 {
			sqlText += ` HAVING count(DISTINCT sources.term_id)=?`
			args = append(args, len(terms))
		}
		sqlText += `
		), ranked AS MATERIALIZED (
		 SELECT s.id,s.mtime,hits.child
		 FROM hits CROSS JOIN sessions s ON s.id=hits.id WHERE 1`
	}
	if !scope.includeArchive {
		sqlText += ` AND s.archived=0`
	}
	if scope.source != "" {
		sqlText += ` AND s.source=?`
		args = append(args, scope.source)
	}
	if scope.cwd != "" {
		sqlText += ` AND s.cwd=?`
		args = append(args, scope.cwd)
	}
	if !scope.modifiedSince.IsZero() {
		sqlText += ` AND s.mtime>=?`
		args = append(args, scope.modifiedSince.UnixNano())
	}
	if !scope.modifiedUntil.IsZero() {
		sqlText += ` AND s.mtime<?`
		args = append(args, scope.modifiedUntil.UnixNano())
	}
	if scope.repoFolders != nil {
		encoded, err := json.Marshal(scope.repoFolders)
		if err != nil {
			return nil, err
		}
		sqlText += ` AND s.cwd IN (SELECT value FROM json_each(?))`
		args = append(args, string(encoded))
	}
	if len(scope.excludedSessions) > 0 {
		encoded, err := json.Marshal(scope.excludedSessions)
		if err != nil {
			return nil, err
		}
		sqlText += ` AND NOT EXISTS (SELECT 1 FROM json_each(?) e
		 WHERE e.value=s.native_id OR (s.source='pi' AND e.value=s.path))`
		args = append(args, string(encoded))
	}
	limit := scope.limit
	if limit == 0 {
		limit = defaultSearchLimit
	}
	sqlText += ` ORDER BY s.mtime DESC,s.id DESC LIMIT ?`
	args = append(args, limit)
	if len(terms) > 0 {
		sqlText += `
		) SELECT ` + columns + `,ranked.child FROM ranked CROSS JOIN sessions s ON s.id=ranked.id
		 ORDER BY ranked.mtime DESC,ranked.id DESC`
	}
	rows, err := db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []session
	for rows.Next() {
		var s session
		var mtime int64
		if err := rows.Scan(&s.ID, &s.Path, &s.CWD, &s.Title, &mtime, &s.hasMessageTimes, &s.Source, &s.NativeID, &s.Archived, &s.sourceRevision, &s.Origin, &s.hasSubagentMatch); err != nil {
			return nil, err
		}
		s.Modified = time.Unix(0, mtime)
		out = append(out, s)
	}
	return out, rows.Err()
}

const (
	matchOpen  = "\x01"
	matchClose = "\x02"
)

type transcript struct {
	messages      []message
	matchedTitle  string
	best          int // index of the best conversation match, or -1
	onlySubagents bool
	source        string
}

func previewSession(ctx context.Context, db *sql.DB, id int64, query string, includeArchive bool) (transcript, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return transcript{}, err
	}
	defer tx.Rollback()
	out, err := readTranscript(ctx, tx, id, query)
	if err != nil || query == "" {
		return out, err
	}
	return appendSubagentMatches(ctx, tx, id, query, includeArchive, out)
}

func appendSubagentMatches(ctx context.Context, tx *sql.Tx, id int64, query string, includeArchive bool, out transcript) (transcript, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,title FROM sessions WHERE parent_id=? AND (archived=0 OR ?) ORDER BY mtime DESC,id DESC`, id, includeArchive)
	if err != nil {
		return out, err
	}
	children, err := scanSubagentTranscripts(rows)
	if err != nil {
		return out, err
	}
	parentMatched := out.best >= 0 || out.matchedTitle != ""
	for _, child := range children {
		data, err := readTranscript(ctx, tx, child.id, query)
		if err != nil {
			return out, err
		}
		if data.best < 0 && data.matchedTitle == "" {
			continue
		}
		if !parentMatched && !out.onlySubagents {
			out.messages = nil
			out.onlySubagents = true
		}
		if out.best < 0 {
			out.best = len(out.messages) + data.best + 1
		}
		out.messages = append(out.messages, message{role: "subagent", text: child.title, marked: data.matchedTitle})
		out.messages = append(out.messages, data.messages...)
	}
	return out, nil
}

type subagentTranscript struct {
	id    int64
	title string
}

func scanSubagentTranscripts(rows *sql.Rows) ([]subagentTranscript, error) {
	defer rows.Close()
	var children []subagentTranscript
	for rows.Next() {
		var child subagentTranscript
		if err := rows.Scan(&child.id, &child.title); err != nil {
			return nil, err
		}
		children = append(children, child)
	}
	return children, rows.Err()
}

func readTranscript(ctx context.Context, tx *sql.Tx, id int64, query string) (transcript, error) {
	out := transcript{best: -1}
	rows, err := tx.QueryContext(ctx, `SELECT id,role,text,sent_at FROM message_text WHERE session_id=? ORDER BY id`, id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	positions := map[int64]int{}
	var first, last int64
	for rows.Next() {
		var msg message
		var rowID int64
		if err := rows.Scan(&rowID, &msg.role, &msg.text, &msg.sentAt); err != nil {
			return out, err
		}
		if first == 0 {
			first = rowID
		}
		last = rowID
		if msg.role != "title" {
			if query != "" {
				positions[rowID] = len(out.messages)
			}
			out.messages = append(out.messages, msg)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if first == 0 || query == "" {
		return out, nil
	}
	// Run FTS once over the transcript's rowid range instead of once per message.
	hits, err := tx.QueryContext(ctx, `SELECT search.rowid,highlight(search,0,?,?) FROM search
	 CROSS JOIN messages m ON m.id=search.rowid WHERE search MATCH ? AND search.rowid BETWEEN ? AND ?
	 AND m.session_id=? ORDER BY rank,search.rowid`, matchOpen, matchClose, matchPhrase(query), first, last, id)
	if err != nil {
		return out, err
	}
	defer hits.Close()
	for hits.Next() {
		var rowID int64
		var text string
		if err := hits.Scan(&rowID, &text); err != nil {
			return out, err
		}
		if i, ok := positions[rowID]; ok {
			out.messages[i].marked = text
			if out.best < 0 {
				out.best = i
			}
		} else {
			out.matchedTitle = text
		}
	}
	return out, hits.Err()
}

func messageLabel(role, source string) string {
	switch role {
	case "user":
		return "You"
	case "assistant":
		if source == sourceCodex {
			return "Codex"
		}
		return "Pi"
	case "subagent":
		return "Match in subagent run"
	default:
		return "Session name"
	}
}
