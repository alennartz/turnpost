package board_test

import (
	"testing"

	"turnpost/internal/board"
	"turnpost/internal/embedding"
)

func TestSemanticRankingUsesCosineAndBestChunk(t *testing.T) {
	fake := &fakeEmbedder{
		documents: map[string][]embedding.Chunk{
			"strong alignment": {
				{Text: "strong align", Vector: vector(-2, 0, 0, 0)},
				{Text: "alignment", Vector: vector(0.1, 0, 0, 0)},
			},
			"large weak alignment": {{Text: "large weak alignment", Vector: vector(100, 100, 0, 0)}},
			"negative alignment":   {{Text: "negative alignment", Vector: vector(-1, 0, 0, 0)}},
		},
		queries: map[string][]float32{"semantic concept": vector(3, 0, 0, 0)},
	}
	b, _ := openBoard(t, databasePath(t), fake)
	strong := createThread(t, b, "Strong", "alice", "strong alignment")
	weak := createThread(t, b, "Weak", "bob", "large weak alignment")
	negative := createThread(t, b, "Negative", "carol", "negative alignment")
	result := searchMessages(t, b, "semantic concept", 3)
	if len(result.Messages) != 3 || result.Messages[0].MessageID != strong.MessageID ||
		result.Messages[1].MessageID != weak.MessageID || result.Messages[2].MessageID != negative.MessageID {
		t.Fatalf("cosine ranking = %+v", result.Messages)
	}
}

func TestRankedSearchHitsKeepTheirMessageMetadata(t *testing.T) {
	const query = "separate concept"
	const highBody = "A message from a different agent"
	const middleBody = "Another thread's opening message"
	fake := &fakeEmbedder{
		documents: map[string][]embedding.Chunk{
			highBody:   {{Text: highBody, Vector: vector(1, 0, 0, 0)}},
			middleBody: {{Text: middleBody, Vector: vector(0.8, 0.6, 0, 0)}},
		},
		queries: map[string][]float32{query: vector(1, 0, 0, 0)},
	}
	b, _ := openBoard(t, databasePath(t), fake)
	createThread(t, b, "Other", "alice", "Other content")
	high := createThread(t, b, "High", "alice", "Opening")
	posted := postMessage(t, b, high.ThreadID, high.MessageID, "bob", highBody)
	middle := createThread(t, b, "Middle", "carol", middleBody)
	highMessage := readMessages(t, b, board.ReadMessagesInput{ThreadID: high.ThreadID, AnchorMessageID: posted, Limit: 1}).Messages[0]
	middleMessage := readMessages(t, b, board.ReadMessagesInput{ThreadID: middle.ThreadID, AnchorMessageID: middle.MessageID, Limit: 1}).Messages[0]

	result := searchMessages(t, b, query, 2)
	if len(result.Messages) != 2 {
		t.Fatalf("got %d results, want 2", len(result.Messages))
	}
	want := []struct {
		threadID, threadName string
		message              board.Message
	}{
		{high.ThreadID, "High", highMessage},
		{middle.ThreadID, "Middle", middleMessage},
	}
	for i, expected := range want {
		hit := result.Messages[i]
		if hit.ThreadID != expected.threadID || hit.ThreadName != expected.threadName ||
			hit.MessageID != expected.message.ID || hit.AgentID != expected.message.AgentID || hit.CreatedAt != expected.message.CreatedAt {
			t.Errorf("result %d has wrong metadata: %+v", i, hit)
		}
	}
}

func TestLexicalQueriesTreatWordsAsAlternativesNotOperators(t *testing.T) {
	fake := &fakeEmbedder{
		documents: map[string][]embedding.Chunk{
			"Café signal":   {{Text: "Café signal", Vector: vector(-1, 0, 0, 0)}},
			"MANGO signal":  {{Text: "MANGO signal", Vector: vector(0, 1, 0, 0)}},
			"other content": {{Text: "other content", Vector: vector(1, 0, 0, 0)}},
		},
	}
	b, _ := openBoard(t, databasePath(t), fake)
	cafe := createThread(t, b, "First", "alice", "Café signal")
	mango := createThread(t, b, "Second", "bob", "MANGO signal")
	createThread(t, b, "Other", "carol", "other content")
	result := searchMessages(t, b, `"CAFE" (mango*)`, 2)
	requireHit(t, result, cafe.MessageID)
	requireHit(t, result, mango.MessageID)
}
