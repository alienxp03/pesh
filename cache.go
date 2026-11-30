package main

import (
	"bytes"
	"compress/flate"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"modernc.org/sqlite"
)

const minCompressedText = 128

var textWriters, textReaders sync.Pool

type textReader struct {
	input  bytes.Reader
	reader io.ReadCloser
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("pesh_pack", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		text, ok := args[0].([]byte)
		if !ok {
			return nil, fmt.Errorf("expected cache text, got %T", args[0])
		}
		return packText(string(text))
	})
	sqlite.MustRegisterDeterministicScalarFunction("pesh_unpack", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		compressed, ok := args[0].([]byte)
		if !ok {
			return nil, fmt.Errorf("expected compressed text, got %T", args[0])
		}
		return unpackText(compressed)
	})
}

func packText(text string) (driver.Value, error) {
	if len(text) < minCompressedText {
		return text, nil
	}
	var buf bytes.Buffer
	writer, _ := textWriters.Get().(*flate.Writer)
	if writer == nil {
		var err error
		writer, err = flate.NewWriter(&buf, flate.BestSpeed)
		if err != nil {
			return nil, err
		}
	} else {
		writer.Reset(&buf)
	}
	defer func() {
		writer.Reset(io.Discard)
		textWriters.Put(writer)
	}()
	if _, err := io.WriteString(writer, text); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if buf.Len() >= len(text) {
		return text, nil
	}
	return buf.Bytes(), nil
}

func unpackText(data []byte) (string, error) {
	state, _ := textReaders.Get().(*textReader)
	if state == nil {
		state = &textReader{}
		state.input.Reset(data)
		state.reader = flate.NewReader(&state.input)
	} else {
		state.input.Reset(data)
		if err := state.reader.(flate.Resetter).Reset(&state.input, nil); err != nil {
			return "", err
		}
	}
	defer func() {
		state.reader.Close()
		state.input.Reset(nil)
		textReaders.Put(state)
	}()
	text, err := io.ReadAll(state.reader)
	return string(text), err
}

func openUserIndex(ctx context.Context, path, legacy string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		// If the old cache is absent or damaged, the normal scan can rebuild it.
		_ = seedIndex(ctx, path, legacy)
	}
	return openIndex(ctx, path)
}

// Leave the indexed title in messages. Keep a pending entry so an interrupted
// launch can finish reclaiming space after the display rows have been shortened.
func compactCachedTitles(ctx context.Context, db *sql.DB) (bool, error) {
	const compactTitles = "display-title-compaction"
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS pending_maintenance (
	 name TEXT PRIMARY KEY
	) WITHOUT ROWID`); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE sessions SET title=substr(title,1,?)||'…' WHERE length(title)>?`,
		maxDisplayTitleRunes-1, maxDisplayTitleRunes)
	if err != nil {
		return false, err
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if updated > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pending_maintenance(name) VALUES(?)`, compactTitles); err != nil {
			return false, err
		}
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_maintenance WHERE name=?)`, compactTitles).Scan(&pending); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if !pending {
		return false, nil
	}
	if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
		return updated > 0, err
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM pending_maintenance WHERE name=?`, compactTitles); err != nil {
		return updated > 0, err
	}
	// A concurrent reader can delay truncation until the database next closes.
	_, err = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return updated > 0, err
}

// Make a SQLite snapshot so older builds and any running readers can keep using
// the old cache. Publish only the complete cache if another launch has not won.
func seedIndex(ctx context.Context, path, legacy string) error {
	info, err := os.Stat(legacy)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("old cache is not a regular file")
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".index-upgrade-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	defer os.Remove(name + "-wal")
	defer os.Remove(name + "-shm")
	if err := temp.Close(); err != nil {
		return err
	}

	uri := url.URL{Scheme: "file", Path: legacy, RawQuery: "mode=ro&_pragma=busy_timeout(3000)"}
	old, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	_, snapshotErr := old.ExecContext(ctx, `VACUUM INTO ?`, name)
	if err := errors.Join(snapshotErr, old.Close()); err != nil {
		return err
	}
	db, err := openIndex(ctx, name)
	if err != nil {
		return err
	}
	_, vacuumErr := db.ExecContext(ctx, `VACUUM`)
	if err := errors.Join(vacuumErr, db.Close()); err != nil {
		return err
	}
	if err := os.Link(name, path); !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}
