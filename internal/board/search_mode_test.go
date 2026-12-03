package board_test

import (
	"errors"
	"testing"

	"turnpost/internal/board"
	"turnpost/internal/embedding"
)

func TestBM25SearchRanksOnlyMatchingMessages(t *testing.T) {
	b, _ := openConfiguredBoard(t, databasePath(t), board.EmbeddingConfig{})
	thread := createThread(t, b, "First", "alice", "beacon apples oranges")
	reply := postMessage(t, b, thread.ThreadID, thread.MessageID, "bob", "beacon beacon beacon")
	createThread(t, b, "Other", "carol", "fresh coffee beans")

	result := searchMessages(t, b, "beacon", 10)
	if len(result.Messages) != 2 || result.Messages[0].MessageID != reply || result.Messages[1].MessageID != thread.MessageID {
		t.Fatalf("BM25 hits = %+v", result.Messages)
	}
	if result := searchMessages(t, b, "unmatched", 10); len(result.Messages) != 0 {
		t.Fatalf("search without a match = %+v", result.Messages)
	}
}

func TestBackfillSwitchesSearchModesAndModels(t *testing.T) {
	path := databasePath(t)
	lexical := board.EmbeddingConfig{}
	const firstBody = "heliograph signal"
	const secondBody = "dispatch arrived"
	const query = "optical telegraph"
	b, closeBoard := openConfiguredBoard(t, path, lexical)
	first := createThread(t, b, "First", "alice", firstBody)
	second := createThread(t, b, "Second", "bob", secondBody)
	closeBoard()

	fake := &fakeEmbedder{
		documents: map[string][]embedding.Chunk{
			firstBody:  {{Text: firstBody, Vector: []float32{1, 0}}},
			secondBody: {{Text: secondBody, Vector: []float32{0, 1}}},
		},
		queries: map[string][]float32{query: {1, 0}},
		fail:    map[string]bool{secondBody: true},
	}
	hybrid := board.EmbeddingConfig{Embedder: fake, Model: "first-model", Dimensions: 2}
	requireBackfill(t, path, hybrid)
	if err := board.Backfill(t.Context(), path, hybrid); !errors.Is(err, errEmbedding) {
		t.Fatalf("failed backfill = %v, want embedding error", err)
	}
	b, closeBoard = openConfiguredBoard(t, path, lexical)
	requireHit(t, searchMessages(t, b, "heliograph", 1), first.MessageID)
	closeBoard()

	delete(fake.fail, secondBody)
	if err := board.Backfill(t.Context(), path, hybrid); err != nil {
		t.Fatal(err)
	}
	b, closeBoard = openConfiguredBoard(t, path, hybrid)
	requireHit(t, searchMessages(t, b, query, 1), first.MessageID)
	closeBoard()

	replacement := hybrid
	replacement.Model = "replacement-model"
	requireBackfill(t, path, replacement)
	fake.documents[firstBody] = []embedding.Chunk{{Text: firstBody, Vector: []float32{0, 1}}}
	fake.documents[secondBody] = []embedding.Chunk{{Text: secondBody, Vector: []float32{1, 0}}}
	if err := board.Backfill(t.Context(), path, replacement); err != nil {
		t.Fatal(err)
	}
	b, closeBoard = openConfiguredBoard(t, path, replacement)
	requireHit(t, searchMessages(t, b, query, 1), second.MessageID)
	closeBoard()

	requireBackfill(t, path, lexical)
	if err := board.Backfill(t.Context(), path, lexical); err != nil {
		t.Fatal(err)
	}
	b, _ = openConfiguredBoard(t, path, lexical)
	requireHit(t, searchMessages(t, b, "dispatch", 1), second.MessageID)
	if result := searchMessages(t, b, query, 10); len(result.Messages) != 0 {
		t.Fatalf("BM25 returned semantic matches: %+v", result.Messages)
	}
}

func requireBackfill(t *testing.T, path string, config board.EmbeddingConfig) {
	t.Helper()
	b, err := board.Open(path, config)
	if b != nil {
		b.Close()
	}
	if !errors.Is(err, board.ErrBackfillRequired) {
		t.Fatalf("open with a different search configuration = %v, want ErrBackfillRequired", err)
	}
}
