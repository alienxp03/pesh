package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// All pesh processes use this lock before updating the shared index. Keep the
// file in place so existing descriptors and new callers always lock one inode.
func tryIndexRefresh(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return lock, nil
}

func waitForIndexRefresh(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(50 * time.Millisecond):
		return nil
	}
}

// Open an initialized cache without creating, migrating, or writing to it.
// A nil database means the initial schema setup still needs a writer.
func openIndexSnapshot(ctx context.Context, path string, readOnly bool) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	mode := "rw"
	if readOnly {
		mode = "ro"
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(3000)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		db.Close()
		return nil, err
	}
	if version != indexVersion {
		db.Close()
		if version > indexVersion {
			return nil, fmt.Errorf("unsupported cache version %d", version)
		}
		return nil, nil
	}
	return db, nil
}

func openPickerIndex(ctx context.Context, path, legacy string) (*sql.DB, error) {
	for ctx.Err() == nil {
		db, err := openIndexSnapshot(ctx, path, false)
		if db != nil || err != nil {
			return db, err
		}
		lock, err := tryIndexRefresh(path)
		if err != nil {
			return nil, err
		}
		if lock != nil {
			db, err := openUserIndex(ctx, path, legacy)
			lock.Close()
			return db, err
		}
		if err := waitForIndexRefresh(ctx); err != nil {
			return nil, err
		}
	}
	return nil, ctx.Err()
}

func openCLIIndex(ctx context.Context, source, cwd string, allowSnapshot bool) (*sql.DB, error) {
	root, codex, path, legacy, err := paths()
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		lock, err := tryIndexRefresh(path)
		if err != nil {
			return nil, err
		}
		if lock != nil {
			defer lock.Close()
			db, err := openUserIndex(ctx, path, legacy)
			if err != nil {
				return nil, fmt.Errorf("open search index: %w", err)
			}
			if _, err := compactCachedTitles(ctx, db); err != nil {
				db.Close()
				return nil, fmt.Errorf("maintain search index: %w", err)
			}
			if err := refreshIndex(ctx, db, root, cwd, codex, source, false, func(bool) {}); err != nil {
				db.Close()
				return nil, err
			}
			return db, nil
		}
		if allowSnapshot {
			db, err := openIndexSnapshot(ctx, path, true)
			if err != nil {
				return nil, err
			}
			if db != nil {
				ready, err := indexRefreshReady(ctx, db, source)
				if ready && err == nil {
					return db, nil
				}
				db.Close()
				if err != nil {
					return nil, err
				}
			}
		}
		if err := waitForIndexRefresh(ctx); err != nil {
			return nil, err
		}
	}
	return nil, ctx.Err()
}

func recordIndexRefresh(ctx context.Context, db *sql.DB, source string) error {
	_, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO refreshed_sources(source) VALUES(?)`, source)
	return err
}

func indexRefreshReady(ctx context.Context, db *sql.DB, source string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM refreshed_sources WHERE ?='' OR source=?`, source, source).Scan(&count)
	if source == "" {
		return count == 2, err
	}
	return count == 1, err
}

// Older caches can have conversation rows without native IDs. Read the
// headers once, without reindexing messages, before publishing Pi readiness.
func backfillPiSessionIDs(ctx context.Context, db *sql.DB) error {
	ready, err := indexRefreshReady(ctx, db, sourcePi)
	if err != nil || ready {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,path FROM sessions WHERE source='pi' AND native_id=''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	ids := make(map[int64]string)
	for rows.Next() {
		var id int64
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			return err
		}
		if nativeID := readSessionID(path); nativeID != "" {
			ids[id] = nativeID
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) > 0 {
		stmt, err := tx.PrepareContext(ctx, `UPDATE sessions SET native_id=? WHERE id=?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for id, nativeID := range ids {
			if _, err := stmt.ExecContext(ctx, nativeID, id); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO refreshed_sources(source) VALUES(?)`, sourcePi); err != nil {
		return err
	}
	return tx.Commit()
}

func refreshIndex(ctx context.Context, db *sql.DB, root, cwd string, codex codexSource, source string, preferCodex bool, notify func(bool)) error {
	pi := func() error {
		if err := syncIndex(ctx, db, root, cwd, notify); err != nil {
			return fmt.Errorf("refresh Pi sessions: %w", err)
		}
		if err := backfillPiSessionIDs(ctx, db); err != nil {
			return fmt.Errorf("backfill Pi session IDs: %w", err)
		}
		return nil
	}
	cx := func() error {
		if err := codex.sync(ctx, db, notify); err != nil {
			return fmt.Errorf("refresh Codex sessions: %w", err)
		}
		return recordIndexRefresh(ctx, db, sourceCodex)
	}
	switch {
	case source == sourcePi:
		return pi()
	case source == sourceCodex:
		return cx()
	case preferCodex:
		return errors.Join(cx(), pi())
	default:
		return errors.Join(pi(), cx())
	}
}
