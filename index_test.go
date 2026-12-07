package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const legacySchema = schema + `
CREATE VIRTUAL TABLE search USING fts5(text, content='messages', content_rowid='id', tokenize='trigram');
CREATE TRIGGER message_add AFTER INSERT ON messages BEGIN
 INSERT INTO search(rowid,text) VALUES(new.id,new.text);
END;
CREATE TRIGGER message_remove AFTER DELETE ON messages BEGIN
 INSERT INTO search(search,rowid,text) VALUES('delete',old.id,old.text);
END;`

func writeSession(t *testing.T, path, cwd, name, prompt, reply string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, row := range []any{
		map[string]any{"type": "session", "cwd": cwd},
		map[string]any{"type": "session_info", "name": name},
		map[string]any{"type": "message", "message": map[string]any{"role": "user", "content": prompt}},
		map[string]any{"type": "message", "message": map[string]any{"role": "assistant", "content": []any{map[string]string{"type": "thinking", "thinking": "hidden thought"}, map[string]string{"type": "text", "text": reply}, map[string]string{"type": "toolCall", "text": "hidden call"}}}},
		map[string]any{"type": "message", "message": map[string]any{"role": "toolResult", "content": "hidden output"}},
	} {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestParsePiRecords(t *testing.T) {
	const envelope = `{"type":"message","id":"a","parentId":"b","timestamp":"2026-01-01T00:00:00Z","message":`
	longReply := strings.Repeat("reply ", 20_000)
	log := strings.Join([]string{
		`{"cwd":"/demo","type":"session","id":"session-id"}`,
		envelope + `{"role":"toolResult","content":"` + strings.Repeat("ignored", 50_000) + `"}}`,
		envelope + `{"role":"assistant","content":"` + longReply + `"}}`,
		`{ "message": { "content": "reordered", "role": "user" }, "type": "message" }`,
		`{"type":"message","message":{"role":"user","content":"toolResult is a word, not a role"}}`,
		`{"type":"message","message":{"role":"toolResult","content":"also ignored"}}`,
		envelope + `{"role":"toolResult","content":"truncated`,
	}, "\n")
	cwd, title, id, messages, err := parseSession(context.Background(), strings.NewReader(log))
	if err != nil || cwd != "/demo" || title != "reordered" || id != "session-id" {
		t.Fatalf("header = %q, %q, %q; err = %v", cwd, title, id, err)
	}
	if len(messages) != 3 || messages[0].text != longReply || messages[0].sentAt == 0 ||
		messages[1].text != "reordered" || messages[2].text != "toolResult is a word, not a role" {
		t.Fatalf("unexpected visible messages: %d", len(messages))
	}
	reader := bufio.NewReaderSize(strings.NewReader(envelope+`{"role":"toolResult","content":"`+longReply), 256)
	if record, err := readPiRecord(context.Background(), reader); record != nil || err != io.EOF {
		t.Fatalf("large tool record: length = %d, err = %v", len(record), err)
	}
}

func BenchmarkParsePiToolResult(b *testing.B) {
	log := `{"type":"session","cwd":"/demo"}` + "\n" +
		`{"type":"message","id":"a","parentId":"b","timestamp":"2026-01-01T00:00:00Z","message":{"role":"toolResult","content":"` +
		strings.Repeat("tool output ", 100_000) + `"}}` + "\n"
	b.SetBytes(int64(len(log)))
	b.ReportAllocs()
	for b.Loop() {
		if _, _, _, _, err := parseSession(context.Background(), strings.NewReader(log)); err != nil {
			b.Fatal(err)
		}
	}
}

func TestPiBatchPublishesFirstSessionAndIsolatesWriteErrors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openIndex(ctx, filepath.Join(dir, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(dir, "sessions")
	timeBase := time.Unix(100, 0)
	for i, name := range []string{"first", "broken", "last"} {
		path := filepath.Join(root, name+".jsonl")
		writeSession(t, path, dir, name, "shared phrase", "reply")
		modified := timeBase.Add(-time.Duration(i) * time.Second)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_session BEFORE INSERT ON sessions
	 WHEN new.title='broken' BEGIN SELECT RAISE(ABORT,'test write failure'); END`); err != nil {
		t.Fatal(err)
	}
	var counts []int
	err = syncIndex(ctx, db, root, dir, func(busy bool) {
		if busy {
			return
		}
		rows, err := searchSessions(ctx, db, "shared phrase", searchScope{})
		if err != nil {
			t.Fatal(err)
		}
		counts = append(counts, len(rows))
	})
	if err == nil || !strings.Contains(err.Error(), "broken.jsonl") {
		t.Fatalf("missing write error: %v", err)
	}
	if len(counts) != 2 || counts[0] != 1 || counts[1] != 2 {
		t.Fatalf("searchable sessions after each commit: %v", counts)
	}
}

func TestIndexSearchAndRefresh(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	db, err := openIndex(ctx, filepath.Join(tmp, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(tmp, "sessions")
	cwd := filepath.Join(tmp, "repo")
	a := filepath.Join(root, "--repo--", "a.jsonl")
	b := filepath.Join(root, "--repo-sub--", "b.jsonl")
	writeSession(t, a, cwd, "First session", "Where is the refund?", `Read the "REFUND" policy.`)
	writeSession(t, b, filepath.Join(cwd, "sub"), "Second session", "Question", "Refund due today")
	writeSession(t, filepath.Join(root, "archive", "c.jsonl"), cwd, "Not active", "Ignored", "Refund")
	now := time.Now()
	if err := os.Chtimes(b, now.Add(time.Second), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	sync := func() {
		t.Helper()
		if err := syncIndex(ctx, db, root, cwd, func(bool) {}); err != nil {
			t.Fatal(err)
		}
	}
	search := func(scope, q string) []session {
		t.Helper()
		rows, err := searchSessions(ctx, db, q, searchScope{cwd: scope})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	sync()
	if rows := search("", "refund"); len(rows) != 2 || rows[0].Path != b {
		t.Fatalf("global order/count: %v", rows)
	}
	if rows := search(cwd, ""); len(rows) != 1 || rows[0].Path != a {
		t.Fatalf("exact scope: %v", rows)
	}
	for _, q := range []string{"hidden", "re", "zzz"} {
		if rows := search("", q); len(rows) != 0 {
			t.Fatalf("unexpected hit for %q", q)
		}
	}
	rows := search("", `"refund"`)
	if len(rows) != 1 || rows[0].Path != a {
		t.Fatalf("literal quote match: %v", rows)
	}
	preview, err := previewSession(ctx, db, rows[0].ID, `"refund"`, false)
	if err != nil || len(preview.messages) != 2 || preview.best != 1 ||
		!strings.Contains(preview.messages[1].marked, matchOpen+`"REFUND"`+matchClose) || preview.messages[0].text != "Where is the refund?" {
		t.Fatalf("preview %+v, %v", preview, err)
	}
	preview, err = previewSession(ctx, db, rows[0].ID, "refund", false)
	if err != nil || len(preview.messages) != 2 || !strings.Contains(preview.messages[0].marked, matchOpen+"refund"+matchClose) ||
		!strings.Contains(preview.messages[1].marked, matchOpen+"REFUND"+matchClose) {
		t.Fatalf("all highlights %+v, %v", preview, err)
	}
	preview, err = previewSession(ctx, db, rows[0].ID, "first session", false)
	if err != nil || preview.matchedTitle != matchOpen+"First session"+matchClose || preview.best != -1 || len(preview.messages) != 2 {
		t.Fatalf("title match %+v, %v", preview, err)
	}
	preview, err = previewSession(ctx, db, rows[0].ID, "", false)
	if err != nil || len(preview.messages) != 2 || preview.messages[0].role != "user" || preview.messages[1].role != "assistant" || strings.Contains(preview.messages[1].text, "hidden") {
		t.Fatalf("conversation %+v, %v", preview, err)
	}
	writeSession(t, a, cwd, "Renamed", "Status?", "All clear now")
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	sync()
	if rows := search("", "refund"); len(rows) != 0 {
		t.Fatalf("stale hits: %v", rows)
	}
	if rows := search("", "Renamed"); len(rows) != 1 || rows[0].Title != "Renamed" {
		t.Fatalf("renamed hit: %v", rows)
	}
}

func TestDisplayTitleCompactionKeepsFullSearchableTitle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openIndex(ctx, filepath.Join(dir, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(dir, "sessions")
	const suffix = "title-tail-marker"
	full := strings.Repeat("界", 9000) + " " + suffix
	wantDisplay := strings.Repeat("界", maxDisplayTitleRunes-1) + "…"
	writeSession(t, filepath.Join(root, "example.jsonl"), dir, full, "Prompt", "Reply")
	if err := syncIndex(ctx, db, root, dir, func(bool) {}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		rows, err := searchSessions(ctx, db, suffix, searchScope{})
		if err != nil || len(rows) != 1 || rows[0].Title != wantDisplay {
			t.Fatalf("search did not return the capped title: %d results, %v", len(rows), err)
		}
		preview, err := previewSession(ctx, db, rows[0].ID, suffix, false)
		if err != nil || preview.matchedTitle != strings.TrimSuffix(full, suffix)+matchOpen+suffix+matchClose {
			t.Fatalf("full indexed title did not survive: %v", err)
		}
	}
	check()

	// Simulate the display row from an existing cache.
	if _, err := db.Exec(`UPDATE sessions SET title=?`, full); err != nil {
		t.Fatal(err)
	}
	if changed, err := compactCachedTitles(ctx, db); err != nil || !changed {
		t.Fatalf("compaction did not update the old display row: %t, %v", changed, err)
	}
	check()
	if changed, err := compactCachedTitles(ctx, db); err != nil || changed {
		t.Fatalf("compaction repeated on a capped title: %t, %v", changed, err)
	}
}

func TestSearchRanksGroupedResultsBeforeLimit(t *testing.T) {
	ctx := context.Background()
	db, err := openIndex(ctx, filepath.Join(t.TempDir(), "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		WITH RECURSIVE ids(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ids WHERE n<105)
		INSERT INTO sessions(id,path,cwd,title,mtime,size)
		SELECT n,'parent-'||n,'/test','Session',1000,0 FROM ids;
		INSERT INTO sessions(id,path,cwd,title,mtime,size,parent_id,archived) VALUES
		(106,'child-first','/test','Child',2000,0,105,0),
		(107,'child-second','/test','Child',2000,0,105,0),
		(108,'child-archived','/test','Child',2000,0,104,1);
		INSERT INTO messages(session_id,role,text,sent_at) SELECT id,'user','shared term',0 FROM sessions;
	`); err != nil {
		t.Fatal(err)
	}
	for _, archived := range []bool{false, true} {
		rows, err := searchSessions(ctx, db, "shared term", searchScope{cwd: "/test", source: sourcePi, includeArchive: archived})
		if err != nil || len(rows) != 100 {
			t.Fatalf("grouped result limit: %d, %v", len(rows), err)
		}
		for i, row := range rows {
			if row.ID != int64(105-i) || row.hasSubagentMatch != (i == 0 || (i == 1 && archived)) {
				t.Fatalf("wrong result at %d: %+v", i, row)
			}
		}
	}
}

func TestSubagentSearch(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := openIndex(ctx, filepath.Join(root, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cwd := filepath.Join(root, "repo")
	childCWD := filepath.Join(cwd, "worktree")
	project := filepath.Join(root, "--repo--")
	parent := filepath.Join(project, "parent.jsonl")
	child := filepath.Join(project, "parent", "job", "run-0", "session.jsonl")
	sibling := filepath.Join(project, "parent", "job", "run-1", "session.jsonl")
	writeSession(t, parent, cwd, "Parent session", "Original request", "shared result")
	writeSession(t, child, childCWD, "Child report", "Delegated request", "unique result and shared result"+strings.Repeat(" with an explanation", 30))
	writeSession(t, sibling, cwd, "Follow-up report", "Another task", "second unique result")
	writeSession(t, filepath.Join(project, "parent", "job", "archive", "session.jsonl"), cwd, "Backup", "Ignored", "ignored archive")
	writeSession(t, filepath.Join(project, "orphan", "job", "run-0", "session.jsonl"), cwd, "Orphan", "Ignored", "ignored orphan")
	flat := filepath.Join(root, "flat.jsonl")
	writeSession(t, flat, cwd, "Flat session", "Original request", "main transcript")
	writeSession(t, filepath.Join(root, "flat", "job", "run-0", "session.jsonl"), childCWD, "Flat child", "Delegated", "flat child hit")

	sync := func() {
		t.Helper()
		if err := syncIndex(ctx, db, root, cwd, func(bool) {}); err != nil {
			t.Fatal(err)
		}
	}
	search := func(scope, query string) []session {
		t.Helper()
		rows, err := searchSessions(ctx, db, query, searchScope{cwd: scope})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	preview := func(row session, query string) transcript {
		t.Helper()
		data, err := previewSession(ctx, db, row.ID, query, false)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	sync()
	if rows := search("", ""); len(rows) != 2 || rows[0].hasSubagentMatch || rows[1].hasSubagentMatch {
		t.Fatalf("recent sessions: %+v", rows)
	}
	if rows, err := searchSessionTerms(ctx, db, []string{"Original request", "Delegated request", "second unique result"}, searchScope{cwd: cwd}); err != nil || len(rows) != 1 || rows[0].Path != parent || !rows[0].hasSubagentMatch {
		t.Fatalf("multi-term search across the parent and linked runs: %+v, %v", rows, err)
	}
	if rows := search(cwd, "flat child hit"); len(rows) != 1 || rows[0].Path != flat {
		t.Fatalf("flat parent search: %+v", rows)
	}
	if rows := search(childCWD, "unique result"); len(rows) != 0 {
		t.Fatalf("child should inherit the parent's search scope: %+v", rows)
	}
	rows := search(cwd, "unique result")
	if len(rows) != 1 || rows[0].Path != parent || !rows[0].hasSubagentMatch {
		t.Fatalf("children should share one parent result: %+v", rows)
	}
	excerpts, err := searchExcerpts(ctx, db, rows, []string{"unique result"}, false)
	if err != nil {
		t.Fatal(err)
	}
	match := excerpts[rows[0].ID]
	if got := match.excerpt; got == nil || got.Role != "assistant" || !strings.HasPrefix(got.Text, "unique result and shared result") {
		t.Fatalf("expected a child message excerpt on the parent result: %+v", got)
	}
	ref, err := decodeMatchRef(match.ref)
	if err != nil {
		t.Fatal(err)
	}
	context, err := showFromIndex(ctx, db, searchScope{}, "", 0, ref, 1)
	if err != nil || context.Path != child || context.MatchIndex == nil || *context.MatchIndex != 1 || len(context.Messages) != 2 {
		t.Fatalf("expected context from the matched child: %+v, %v", context, err)
	}
	data := preview(rows[0], "unique result")
	frame := layoutTranscript(ctx, data, "unique result", 80, pickerTheme(true), nil)
	if !frame.onlySubagents || len(frame.matches) != 2 || frame.bestMatch < 0 ||
		!strings.Contains(strings.Join(frame.lines, "\n"), "Match in subagent run") {
		t.Fatalf("child-only preview: %+v", data)
	}
	if data := preview(rows[0], "Child report"); data.best != 0 || !data.onlySubagents ||
		data.messages[0].marked != matchOpen+"Child report"+matchClose {
		t.Fatalf("child title match: %+v", data)
	}
	data = preview(rows[0], "shared result")
	frame = layoutTranscript(ctx, data, "shared result", 80, pickerTheme(true), nil)
	if frame.onlySubagents || frame.bestMatch != 0 || frame.firstSubagentMatch != 2 ||
		len(frame.matches) != 2 || len(data.messages) != 5 || data.messages[4].marked == "" {
		t.Fatalf("parent and child preview: %+v", data)
	}
	if rows := search("", "ignored"); len(rows) != 0 {
		t.Fatalf("unexpected nested files: %+v", rows)
	}

	writeSession(t, child, childCWD, "Child report", "Delegated request", "replacement after refresh")
	sync()
	if rows := search(cwd, "replacement after refresh"); len(rows) != 1 || rows[0].Path != parent {
		t.Fatalf("updated child result: %+v", rows)
	}
	if err := os.Remove(sibling); err != nil {
		t.Fatal(err)
	}
	sync()
	if rows := search(cwd, "unique result"); len(rows) != 0 {
		t.Fatalf("stale child results: %+v", rows)
	}
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	sync()
	var remaining int
	if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE path=?`, child).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("orphaned child in index: %d, %v", remaining, err)
	}
}

func TestMessageTimesBackfillPreservesSearchRows(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "time.jsonl")
	const user = "A refund question"
	const reply = "A refund answer"
	const first = `{"type":"session","cwd":"/demo"}` + "\n" +
		`{"type":"message","timestamp":"2026-11-30T17:19:23.456Z","message":{"role":"user","content":"A refund question"}}` + "\n" +
		`{"type":"message","timestamp":"not a timestamp","message":{"role":"assistant","timestamp":1796059290000,"content":"A refund answer"}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "legacy.sqlite")
	legacy, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO sessions(id,path,cwd,title,mtime,size) VALUES(1,?,'/demo',?,?,?)`, path, user, st.ModTime().UnixNano(), st.Size()); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO messages(id,session_id,role,text) VALUES(51,1,'user',?),(75,1,'assistant',?)`, user, reply); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openIndex(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before, err := searchSessions(ctx, db, "refund", searchScope{})
	if err != nil || len(before) != 1 || before[0].hasMessageTimes {
		t.Fatalf("warm discovery before backfill: %+v, %v", before, err)
	}
	if err := syncIndex(ctx, db, root, "/demo", func(bool) {}); err != nil {
		t.Fatal(err)
	}
	data, err := previewSession(ctx, db, 1, "refund", false)
	at, _ := time.Parse(time.RFC3339Nano, "2026-11-30T17:19:23.456Z")
	if err != nil || len(data.messages) != 2 || data.messages[0].sentAt != at.UnixMilli() || data.messages[1].sentAt != 1796059290000 {
		t.Fatalf("backfilled messages: %+v, %v", data, err)
	}
	var sameRows int
	if err := db.QueryRow(`SELECT count(*) FROM messages WHERE id IN (51,75)`).Scan(&sameRows); err != nil || sameRows != 2 {
		t.Fatalf("message rows were rebuilt: %d, %v", sameRows, err)
	}
	if err := syncIndex(ctx, db, root, "/demo", func(bool) { t.Error("already migrated session was processed again") }); err != nil {
		t.Fatal(err)
	}
}

func TestCompressedCacheUpgrade(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	oldPath, newPath := filepath.Join(dir, "old.sqlite"), filepath.Join(dir, "new.sqlite")
	legacy, err := sql.Open("sqlite", oldPath)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.Exec(`PRAGMA journal_mode=WAL;` + legacySchema + `
		ALTER TABLE messages ADD COLUMN sent_at INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE sessions ADD COLUMN has_message_times INTEGER NOT NULL DEFAULT 0;
		PRAGMA user_version=1;`); err != nil {
		t.Fatal(err)
	}
	const prompt = "A plain prompt"
	long := strings.Repeat("The Žluťoučký horse ate apples. ", 25) + "100% ready"
	if _, err := legacy.Exec(`INSERT INTO sessions(id,path,cwd,title,mtime,size,has_message_times) VALUES(12,'/demo/session.jsonl','/demo','Legacy',1,1,1);
		INSERT INTO messages(id,session_id,role,text,sent_at) VALUES(51,12,'user',?,123),(72,12,'assistant',?,456)`, prompt, long); err != nil {
		t.Fatal(err)
	}
	db, err := openUserIndex(ctx, newPath, oldPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != indexVersion {
		t.Fatalf("new cache version %d, %v", version, err)
	}
	var plain, compressed string
	if err := db.QueryRow(`SELECT typeof(a.text),typeof(b.text) FROM messages a,messages b WHERE a.id=51 AND b.id=72`).Scan(&plain, &compressed); err != nil ||
		plain != "text" || compressed != "blob" {
		t.Fatalf("message storage %q/%q, %v", plain, compressed, err)
	}
	rows, err := searchSessions(ctx, db, "žluťoučký", searchScope{cwd: "/demo"})
	if err != nil || len(rows) != 1 || rows[0].ID != 12 {
		t.Fatalf("Unicode search %+v, %v", rows, err)
	}
	data, err := previewSession(ctx, db, 12, "100%", false)
	if err != nil || len(data.messages) != 2 || data.messages[0].text != prompt ||
		data.messages[1].text != long || data.messages[1].sentAt != 456 ||
		!strings.Contains(data.messages[1].marked, matchOpen+"100%"+matchClose) {
		t.Fatalf("migrated preview %+v, %v", data, err)
	}
	if err := legacy.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("old cache version %d, %v", version, err)
	}
	var legacyText string
	if err := legacy.QueryRow(`SELECT highlight(search,0,'<','>') FROM search WHERE search MATCH '"100%"'`).Scan(&legacyText); err != nil ||
		!strings.HasSuffix(legacyText, "<100%> ready") {
		t.Fatalf("old cache search unavailable: %v", err)
	}
}

func TestReadSessionIDUsesHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-the-session-id.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"session\",\"id\":\"aabb684c-9f52-4494-b85f-a4e39796c263\"}\n{\"type\":\"message\",\"id\":\"message-id\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if id := readSessionID(path); id != "aabb684c-9f52-4494-b85f-a4e39796c263" {
		t.Fatalf("wrong session ID: %q", id)
	}
}

func TestParseLongLineAndTruncatedTail(t *testing.T) {
	huge := strings.Repeat("a", 256*1024)
	input := `{"type":"session","cwd":"/repo"}` + "\n" + `{"type":"message","message":{"role":"user","content":"` + huge + `"}}` + "\n" + `{"type":"message"`
	cwd, title, _, messages, err := parseSession(context.Background(), strings.NewReader(input))
	if err != nil || cwd != "/repo" || len([]rune(title)) != 161 || len(messages) != 1 || messages[0].text != huge {
		t.Fatal("long line or partial tail was not handled")
	}
}
