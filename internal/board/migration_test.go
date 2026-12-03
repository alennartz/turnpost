package board_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"turnpost/internal/board"
	"turnpost/internal/embedding"
)

const legacySchema = `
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

func createLegacyBoard(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(legacySchema + `
INSERT INTO threads(number, id, name, created_by, created_at) VALUES
 (1, '018f1234-1234-7000-8000-000000000001', 'Legacy first', 'alice', '2024-05-01T10:00:00.000Z'),
 (2, '018f1234-1234-7000-8000-000000000002', 'Legacy second', 'bob', '2024-05-01T10:01:00.000Z');
INSERT INTO messages(thread_number, position, id, agent_id, created_at, body) VALUES
 (1, 1, '018f1234-1234-7000-8001-000000000001', 'alice', '2024-05-01T10:00:00.000Z', 'Opening legacy'),
 (1, 2, '018f1234-1234-7000-8001-000000000002', 'bob', '2024-05-01T10:00:01.000Z', 'legacybeacon reply'),
 (2, 1, '018f1234-1234-7000-8001-000000000003', 'bob', '2024-05-01T10:01:00.000Z', 'Other legacy');`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyBackfillPreservesBoardAndIsAtomic(t *testing.T) {
	const thread1 = "018f1234-1234-7000-8000-000000000001"
	const thread2 = "018f1234-1234-7000-8000-000000000002"
	const opening = "018f1234-1234-7000-8001-000000000001"
	const reply = "018f1234-1234-7000-8001-000000000002"
	path := databasePath(t)
	createLegacyBoard(t, path)
	fake := &fakeEmbedder{
		documents: map[string][]embedding.Chunk{
			"legacybeacon reply": {{Text: "legacybeacon reply", Vector: vector(1, 0, 0, 0)}},
		},
		queries: map[string][]float32{"remembered meaning": vector(1, 0, 0, 0)},
		fail:    map[string]bool{"Other legacy": true},
	}
	config := hybrid(fake)
	if b, err := board.Open(path, config); !errors.Is(err, board.ErrBackfillRequired) {
		if b != nil {
			b.Close()
		}
		t.Fatalf("open legacy board = %v, want ErrBackfillRequired", err)
	}
	if err := board.Backfill(context.Background(), path, config); !errors.Is(err, errEmbedding) {
		t.Fatalf("failed backfill = %v, want embedding error", err)
	}
	if b, err := board.Open(path, config); !errors.Is(err, board.ErrBackfillRequired) {
		if b != nil {
			b.Close()
		}
		t.Fatalf("open after failed backfill = %v, want ErrBackfillRequired", err)
	}
	delete(fake.fail, "Other legacy")
	if err := board.Backfill(context.Background(), path, config); err != nil {
		t.Fatalf("backfill retry: %v", err)
	}
	if err := board.Backfill(context.Background(), path, config); err != nil {
		t.Fatalf("repeat backfill: %v", err)
	}
	b, closeBoard := openBoard(t, path, fake)
	page := findThreads(t, b, board.FindThreadsInput{Query: "legacy", BeforeThreadID: thread2, Limit: 1})
	if len(page.Threads) != 1 || page.Threads[0].ID != thread1 || page.Threads[0].MessageCount != 2 {
		t.Fatalf("legacy thread cursor = %+v", page)
	}
	pageMessages := readMessages(t, b, board.ReadMessagesInput{ThreadID: thread1, AnchorMessageID: opening, Offset: 1, Limit: 1})
	assertMessageIDs(t, pageMessages, false, reply)
	if pageMessages.Messages[0].Body != "legacybeacon reply" || pageMessages.Messages[0].AgentID != "bob" || pageMessages.Messages[0].CreatedAt != "2024-05-01T10:00:01.000Z" {
		t.Fatalf("legacy message changed: %+v", pageMessages.Messages[0])
	}
	assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: thread1, AnchorMessageID: reply, Offset: -1, Limit: 2}), false, opening, reply)
	requireHit(t, searchMessages(t, b, "legacybeacon", 1), reply)
	requireHit(t, searchMessages(t, b, "remembered meaning", 1), reply)
	newID := postMessage(t, b, thread1, reply, "carol", "New reply")
	assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: thread1, AnchorMessageID: reply, Offset: 1, Limit: 1}), false, newID)
	closeBoard()
	reopened, _ := openBoard(t, path, fake)
	assertMessageIDs(t, readMessages(t, reopened, board.ReadMessagesInput{ThreadID: thread1, Limit: 3}), false, opening, reply, newID)
}

func TestVersionOneHybridIndexStillWorksWithTheBundledModel(t *testing.T) {
	path := databasePath(t)
	createLegacyBoard(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	packed := make([]byte, 384*4)
	packed[2], packed[3] = 0x80, 0x3f // float32(1) in little endian
	_, err = db.Exec(`
CREATE TABLE board_search_meta (version INTEGER NOT NULL) STRICT;
INSERT INTO board_search_meta VALUES (1);
CREATE VIRTUAL TABLE board_message_fts USING fts5(message_id UNINDEXED, body);
INSERT INTO board_message_fts(message_id, body) SELECT id, body FROM messages;
CREATE TABLE board_message_chunks (
  message_id TEXT NOT NULL REFERENCES messages(id),
  chunk_index INTEGER NOT NULL,
  chunk_text TEXT NOT NULL,
  vector BLOB NOT NULL,
  PRIMARY KEY (message_id, chunk_index)
) STRICT, WITHOUT ROWID;`)
	if err == nil {
		_, err = db.Exec(`INSERT INTO board_message_chunks SELECT id, 0, body, ? FROM messages`, packed)
	}
	db.Close()
	if err != nil {
		t.Fatal(err)
	}

	config := board.EmbeddingConfig{Embedder: &fakeEmbedder{}, Model: board.BundledModel, Dimensions: 384}
	b, closeBoard := openConfiguredBoard(t, path, config)
	const message = "018f1234-1234-7000-8001-000000000002"
	requireHit(t, searchMessages(t, b, "legacybeacon", 1), message)
	closeBoard()

	if err := board.Backfill(t.Context(), path, board.EmbeddingConfig{}); err != nil {
		t.Fatal(err)
	}
	b, _ = openConfiguredBoard(t, path, board.EmbeddingConfig{})
	requireHit(t, searchMessages(t, b, "legacybeacon", 1), message)
}

func TestDatabasePathWithURICharacters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board ?#%.sqlite")
	b, closeBoard := openBoard(t, path, &fakeEmbedder{})
	thread := createThread(t, b, "Path", "alice", "Opening")
	closeBoard()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database path: %v", err)
	}
	reopened, _ := openBoard(t, path, &fakeEmbedder{})
	assertMessageIDs(t, readMessages(t, reopened, board.ReadMessagesInput{ThreadID: thread.ThreadID, Limit: 1}), false, thread.MessageID)
}

func TestInMemoryBoard(t *testing.T) {
	b, _ := openBoard(t, ":memory:", &fakeEmbedder{})
	thread := createThread(t, b, "In memory", "alice", "memorymarker")
	requireHit(t, searchMessages(t, b, "memorymarker", 1), thread.MessageID)
}

func TestBackfillDoesNotCreateMissingBoard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	if err := board.Backfill(context.Background(), path, board.EmbeddingConfig{}); err == nil {
		t.Fatal("backfill accepted a missing database")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backfill created a database: %v", err)
	}
}
