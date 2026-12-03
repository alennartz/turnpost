package board

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"turnpost/internal/embedding"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ErrBackfillRequired means the stopped board needs its search indexes built.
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
CREATE TABLE board_search_meta (
  version INTEGER NOT NULL,
  model TEXT NOT NULL,
  dimensions INTEGER NOT NULL
) STRICT;
CREATE VIRTUAL TABLE board_message_fts USING fts5(message_id UNINDEXED, body);
CREATE TABLE board_message_chunks (
  message_id TEXT NOT NULL REFERENCES messages(id),
  chunk_index INTEGER NOT NULL,
  chunk_text TEXT NOT NULL,
  vector BLOB NOT NULL,
  PRIMARY KEY (message_id, chunk_index)
) STRICT, WITHOUT ROWID;`

const searchVersion = 2

// BundledModel identifies the bundled model used by version 1 indexes.
const BundledModel = "granite-embedding-small-english-r2"

type indexModel struct {
	name       string
	dimensions int
}

// EmbeddingConfig selects hybrid search. Its zero value selects BM25 only.
// Model identifies the vector space, including the model revision.
type EmbeddingConfig struct {
	Embedder   embedding.Embedder
	Model      string
	Dimensions int
}

func (c EmbeddingConfig) indexModel() (indexModel, error) {
	if c.Embedder == nil && c.Model == "" && c.Dimensions == 0 {
		return indexModel{}, nil
	}
	if c.Embedder == nil || strings.TrimSpace(c.Model) == "" || c.Dimensions <= 0 {
		return indexModel{}, errors.New("hybrid search requires an embedder, model identity, and positive dimensions")
	}
	return indexModel{c.Model, c.Dimensions}, nil
}

type sqliteBoard struct {
	db        *sql.DB
	embedding EmbeddingConfig
}

// Open opens a board with the requested search configuration. Run Backfill
// before opening a legacy board or changing an existing board's search configuration.
func Open(path string, config EmbeddingConfig) (Board, error) {
	model, err := config.indexModel()
	if err != nil {
		return nil, err
	}
	db, err := openDatabase(path, false)
	if err != nil {
		return nil, err
	}
	if err := initialize(context.Background(), db, model); err != nil {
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
	return &sqliteBoard{db: db, embedding: config}, nil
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

func migrateAndReadIndexModel(ctx context.Context, conn sqlRunner) (indexModel, bool, error) {
	var model indexModel
	exists, err := tableExists(ctx, conn, "board_search_meta")
	if err != nil || !exists {
		return model, false, err
	}
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT count(*), coalesce(min(version), 0) FROM board_search_meta`).Scan(&count, &version); err != nil {
		return model, false, fmt.Errorf("read search schema version: %w", err)
	}
	if count != 1 || (version != 1 && version != searchVersion) {
		return model, false, errors.New("unsupported board search schema version")
	}
	for _, name := range []string{"threads", "messages", "board_message_fts", "board_message_chunks"} {
		exists, err := tableExists(ctx, conn, name)
		if err != nil {
			return model, false, err
		}
		if !exists {
			return model, false, fmt.Errorf("board schema is missing %s", name)
		}
	}
	if version == 1 {
		model = indexModel{BundledModel, 384}
		if err := upgradeSearchMetadata(ctx, conn, model); err != nil {
			return model, false, err
		}
	} else if err := conn.QueryRowContext(ctx, `SELECT model, dimensions FROM board_search_meta`).Scan(&model.name, &model.dimensions); err != nil {
		return model, false, fmt.Errorf("read search model: %w", err)
	}
	return model, true, nil
}

func upgradeSearchMetadata(ctx context.Context, conn sqlRunner, model indexModel) error {
	if _, err := conn.ExecContext(ctx, `ALTER TABLE board_search_meta ADD COLUMN model TEXT NOT NULL DEFAULT '';
		ALTER TABLE board_search_meta ADD COLUMN dimensions INTEGER NOT NULL DEFAULT 0;`); err != nil {
		return fmt.Errorf("upgrade search metadata: %w", err)
	}
	_, err := conn.ExecContext(ctx, `UPDATE board_search_meta SET version = ?, model = ?, dimensions = ?`, searchVersion, model.name, model.dimensions)
	return err
}

func initialize(ctx context.Context, db *sql.DB, wanted indexModel) error {
	return writeTransaction(ctx, db, func(conn *sql.Conn) error {
		model, exists, err := migrateAndReadIndexModel(ctx, conn)
		if err != nil {
			return err
		}
		if exists {
			if model != wanted {
				return fmt.Errorf("%w: search configuration changed", ErrBackfillRequired)
			}
			return nil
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
		return insertIndexModel(ctx, conn, wanted)
	})
}

func insertIndexModel(ctx context.Context, conn sqlRunner, model indexModel) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO board_search_meta(version, model, dimensions) VALUES (?, ?, ?)`, searchVersion, model.name, model.dimensions)
	return err
}

// Backfill builds a legacy board's indexes or replaces them for a change in
// search configuration. Stop all services that use the database first.
func Backfill(ctx context.Context, path string, config EmbeddingConfig) error {
	wanted, err := config.indexModel()
	if err != nil {
		return err
	}
	db, err := openDatabase(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return writeTransaction(ctx, db, func(conn *sql.Conn) error {
		model, exists, err := migrateAndReadIndexModel(ctx, conn)
		if err != nil || (exists && model == wanted) {
			return err
		}
		if exists {
			if _, err := conn.ExecContext(ctx, `DELETE FROM board_message_chunks;
				DELETE FROM board_message_fts;
				DELETE FROM board_search_meta;`); err != nil {
				return fmt.Errorf("clear search indexes: %w", err)
			}
			return rebuildSearch(ctx, conn, config, wanted)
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
		return rebuildSearch(ctx, conn, config, wanted)
	})
}

func rebuildSearch(ctx context.Context, conn sqlRunner, config EmbeddingConfig, model indexModel) error {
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
		chunks, err := config.embedDocument(ctx, body)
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
	return insertIndexModel(ctx, conn, model)
}

func (b *sqliteBoard) Close() error {
	return b.db.Close()
}
