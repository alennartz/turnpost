package board

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"turnpost/internal/embedding"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ErrBackfillRequired means the existing board must be migrated while stopped.
var ErrBackfillRequired = errors.New("board search backfill required")

const boardSchema = `
CREATE TABLE threads (
  number INTEGER PRIMARY KEY,
  id TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL
) STRICT;
CREATE TABLE messages (
  thread_number INTEGER NOT NULL REFERENCES threads(number),
  position INTEGER NOT NULL,
  id TEXT NOT NULL UNIQUE,
  agent_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  body TEXT NOT NULL,
  PRIMARY KEY (thread_number, position)
) STRICT, WITHOUT ROWID;`

const searchSchema = `
CREATE TABLE board_search_meta (version INTEGER NOT NULL) STRICT;
CREATE VIRTUAL TABLE board_message_fts USING fts5(message_id UNINDEXED, body);
CREATE TABLE board_message_chunks (
  message_id TEXT NOT NULL REFERENCES messages(id),
  chunk_index INTEGER NOT NULL,
  chunk_text TEXT NOT NULL,
  vector BLOB NOT NULL,
  PRIMARY KEY (message_id, chunk_index)
) STRICT, WITHOUT ROWID;`

const searchVersion = 1

type sqliteBoard struct {
	db       *sql.DB
	embedder embedding.Embedder
}

// Open opens an initialized board. Legacy boards must first pass Backfill.
func Open(path string, embedder embedding.Embedder) (Board, error) {
	if embedder == nil {
		return nil, errors.New("nil embedder")
	}
	db, err := openDatabase(path, false)
	if err != nil {
		return nil, err
	}
	if err := initialize(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	ctx := context.Background()
	if err := retryBusy(ctx, func() error {
		_, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL")
		return err
	}); err != nil {
		db.Close()
		return nil, fmt.Errorf("enable WAL: %w", err)
	}
	return &sqliteBoard{db: db, embedder: embedder}, nil
}

func openDatabase(path string, existing bool) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("empty database path")
	}
	values := url.Values{"_pragma": {"busy_timeout(100)", "foreign_keys(1)"}}
	var dsn string
	if path == ":memory:" {
		if existing {
			return nil, errors.New("backfill requires an existing database file")
		}
		dsn = path + "?" + values.Encode()
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if existing {
			values.Set("mode", "rw")
		}
		u := url.URL{Scheme: "file", Path: absolute, RawQuery: values.Encode()}
		dsn = u.String()
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type sqlRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func writeTransaction(ctx context.Context, db *sql.DB, operation func(*sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	if err := beginImmediate(ctx, conn); err != nil {
		return err
	}
	if err := operation(conn); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}

func beginImmediate(ctx context.Context, conn *sql.Conn) error {
	return retryBusy(ctx, func() error {
		_, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		return err
	})
}

func retryBusy(ctx context.Context, operation func() error) error {
	for {
		err := operation()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var sqliteErr *sqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqlite3.SQLITE_BUSY {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func tableExists(ctx context.Context, conn sqlRunner, name string) (bool, error) {
	var exists bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?
	)`, name).Scan(&exists)
	return exists, err
}

func searchReady(ctx context.Context, conn sqlRunner) (bool, error) {
	exists, err := tableExists(ctx, conn, "board_search_meta")
	if err != nil || !exists {
		return false, err
	}
	var count, minVersion, maxVersion int
	if err := conn.QueryRowContext(ctx, `SELECT count(*), coalesce(min(version), 0), coalesce(max(version), 0) FROM board_search_meta`).Scan(&count, &minVersion, &maxVersion); err != nil {
		return false, fmt.Errorf("read search schema version: %w", err)
	}
	if count != 1 || minVersion != searchVersion || maxVersion != searchVersion {
		return false, errors.New("unsupported board search schema version")
	}
	for _, name := range []string{"threads", "messages", "board_message_fts", "board_message_chunks"} {
		exists, err := tableExists(ctx, conn, name)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, fmt.Errorf("board schema is missing %s", name)
		}
	}
	return true, nil
}

func initialize(ctx context.Context, db *sql.DB) error {
	return writeTransaction(ctx, db, func(conn *sql.Conn) error {
		ready, err := searchReady(ctx, conn)
		if err != nil || ready {
			return err
		}
		threads, err := tableExists(ctx, conn, "threads")
		if err != nil {
			return err
		}
		messages, err := tableExists(ctx, conn, "messages")
		if err != nil {
			return err
		}
		if threads || messages {
			return ErrBackfillRequired
		}
		if _, err := conn.ExecContext(ctx, boardSchema); err != nil {
			return fmt.Errorf("create board schema: %w", err)
		}
		if _, err := conn.ExecContext(ctx, searchSchema); err != nil {
			return fmt.Errorf("create search schema: %w", err)
		}
		_, err = conn.ExecContext(ctx, "INSERT INTO board_search_meta(version) VALUES (?)", searchVersion)
		return err
	})
}

// Backfill indexes an existing legacy board atomically. Stop all services that
// use the database before calling it. An initialized board needs no backfill.
func Backfill(ctx context.Context, path string, embedder embedding.Embedder) error {
	if embedder == nil {
		return errors.New("nil embedder")
	}
	db, err := openDatabase(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return writeTransaction(ctx, db, func(conn *sql.Conn) error {
		ready, err := searchReady(ctx, conn)
		if err != nil || ready {
			return err
		}
		threads, err := tableExists(ctx, conn, "threads")
		if err != nil {
			return err
		}
		messages, err := tableExists(ctx, conn, "messages")
		if err != nil {
			return err
		}
		if !threads || !messages {
			return errors.New("not a legacy board database")
		}
		if _, err := conn.ExecContext(ctx, searchSchema); err != nil {
			return fmt.Errorf("create search schema: %w", err)
		}
		rows, err := conn.QueryContext(ctx, "SELECT id, body FROM messages ORDER BY thread_number, position")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, body string
			if err := rows.Scan(&id, &body); err != nil {
				return err
			}
			chunks, err := embedDocument(ctx, embedder, body)
			if err != nil {
				return fmt.Errorf("embed message %s: %w", id, err)
			}
			if err := indexMessage(ctx, conn, id, body, chunks); err != nil {
				return fmt.Errorf("index message %s: %w", id, err)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, "INSERT INTO board_search_meta(version) VALUES (?)", searchVersion)
		return err
	})
}

func (b *sqliteBoard) Close() error {
	return b.db.Close()
}
