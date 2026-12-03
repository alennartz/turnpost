package board_test

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"turnpost/internal/board"
	"turnpost/internal/embedding"
)

var (
	errEmbedding = errors.New("embedding unavailable")
	uuidV7       = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

type fakeEmbedder struct {
	documents map[string][]embedding.Chunk
	queries   map[string][]float32
	fail      map[string]bool
}

func vector(x, y, z, w float32) []float32 {
	v := make([]float32, 384)
	v[0], v[1], v[2], v[3] = x, y, z, w
	return v
}

func (e *fakeEmbedder) EmbedDocument(_ context.Context, text string) ([]embedding.Chunk, error) {
	if e.fail[text] {
		return []embedding.Chunk{{Text: text, Vector: vector(0, 1, 0, 0)}}, errEmbedding
	}
	if chunks, ok := e.documents[text]; ok {
		return chunks, nil
	}
	return []embedding.Chunk{{Text: text, Vector: vector(0, 1, 0, 0)}}, nil
}

func (e *fakeEmbedder) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	if v, ok := e.queries[text]; ok {
		return v, nil
	}
	return vector(1, 0, 0, 0), nil
}

func hybrid(embedder embedding.Embedder) board.EmbeddingConfig {
	return board.EmbeddingConfig{Embedder: embedder, Model: "test-model", Dimensions: 384}
}

func openBoard(t *testing.T, path string, embedder embedding.Embedder) (board.Board, func()) {
	t.Helper()
	return openConfiguredBoard(t, path, hybrid(embedder))
}

func openConfiguredBoard(t *testing.T, path string, config board.EmbeddingConfig) (board.Board, func()) {
	t.Helper()
	b, err := board.Open(path, config)
	if err != nil {
		t.Fatalf("open board: %v", err)
	}
	closed := false
	closeBoard := func() {
		if !closed {
			closed = true
			if err := b.Close(); err != nil {
				t.Errorf("close board: %v", err)
			}
		}
	}
	t.Cleanup(closeBoard)
	return b, closeBoard
}

func databasePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "board.sqlite")
}

func assertUUIDv7(t *testing.T, value string) {
	t.Helper()
	if !uuidV7.MatchString(value) {
		t.Errorf("ID %q is not a UUIDv7", value)
	}
}

func assertUTCTimestamp(t *testing.T, value string) {
	t.Helper()
	stamp, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Errorf("timestamp %q is not RFC3339: %v", value, err)
		return
	}
	if _, offset := stamp.Zone(); offset != 0 {
		t.Errorf("timestamp %q is not UTC", value)
	}
}

func createThread(t *testing.T, b board.Board, name, agent, body string) board.CreateThreadResult {
	t.Helper()
	result, err := b.CreateThread(context.Background(), board.CreateThreadInput{
		Name: name, AgentID: agent, Body: body,
	})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	assertUUIDv7(t, result.ThreadID)
	assertUUIDv7(t, result.MessageID)
	return result
}

func postMessage(t *testing.T, b board.Board, threadID, previousID, agent, body string) string {
	t.Helper()
	result, err := b.PostMessage(context.Background(), board.PostMessageInput{
		ThreadID: threadID, PreviousMessageID: previousID, AgentID: agent, Body: body,
	})
	if err != nil {
		t.Fatalf("post message: %v", err)
	}
	assertUUIDv7(t, result.MessageID)
	return result.MessageID
}

func readMessages(t *testing.T, b board.Board, input board.ReadMessagesInput) board.ReadMessagesResult {
	t.Helper()
	result, err := b.ReadMessages(context.Background(), input)
	if err != nil {
		t.Fatalf("read messages: %v", err)
	}
	return result
}

func assertMessageIDs(t *testing.T, page board.ReadMessagesResult, hasMore bool, ids ...string) {
	t.Helper()
	if len(page.Messages) != len(ids) {
		t.Fatalf("got %d messages, want %d", len(page.Messages), len(ids))
	}
	for i, id := range ids {
		if page.Messages[i].ID != id {
			t.Errorf("message %d ID = %q, want %q", i, page.Messages[i].ID, id)
		}
	}
	if page.HasMore != hasMore {
		t.Errorf("has more = %t, want %t", page.HasMore, hasMore)
	}
}

func findThreads(t *testing.T, b board.Board, input board.FindThreadsInput) board.FindThreadsResult {
	t.Helper()
	result, err := b.FindThreads(context.Background(), input)
	if err != nil {
		t.Fatalf("find threads: %v", err)
	}
	return result
}

func searchMessages(t *testing.T, b board.Board, query string, limit int) board.SearchMessagesResult {
	t.Helper()
	result, err := b.SearchMessages(context.Background(), board.SearchMessagesInput{Query: query, Limit: limit})
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	if len(result.Messages) > limit {
		t.Fatalf("search returned %d messages, limit %d", len(result.Messages), limit)
	}
	seen := make(map[string]bool)
	for _, hit := range result.Messages {
		if seen[hit.MessageID] {
			t.Errorf("search returned message %q more than once", hit.MessageID)
		}
		seen[hit.MessageID] = true
		if hit.Snippet == "" {
			t.Errorf("message %q has an empty snippet", hit.MessageID)
		}
		if !utf8.ValidString(hit.Snippet) {
			t.Errorf("snippet for %q is not valid Unicode", hit.MessageID)
		}
		if units := len(utf16.Encode([]rune(hit.Snippet))); units > 300 {
			t.Errorf("snippet for %q has %d UTF-16 units, limit 300", hit.MessageID, units)
		}
	}
	return result
}

func requireHit(t *testing.T, result board.SearchMessagesResult, messageID string) board.SearchHit {
	t.Helper()
	for _, hit := range result.Messages {
		if hit.MessageID == messageID {
			return hit
		}
	}
	t.Fatalf("search did not return message %q", messageID)
	return board.SearchHit{}
}

func TestThreadDiscoveryAndCursorReads(t *testing.T) {
	b, _ := openBoard(t, databasePath(t), &fakeEmbedder{})
	openingBody := "  Opening\n\nMessage  "
	older := createThread(t, b, "Release % Ops", "alice", openingBody)
	createThread(t, b, "Release X Ops", "bob", "Not a literal match")
	newer := createThread(t, b, "Release % Ops", "carol", "First")
	second := postMessage(t, b, newer.ThreadID, newer.MessageID, "bob", "Second")
	third := postMessage(t, b, newer.ThreadID, second, "alice", "Third")
	fourth := postMessage(t, b, newer.ThreadID, third, "bob", "Fourth")

	opening := readMessages(t, b, board.ReadMessagesInput{ThreadID: older.ThreadID, Limit: 1})
	assertMessageIDs(t, opening, false, older.MessageID)
	if opening.Messages[0].AgentID != "alice" || opening.Messages[0].Body != openingBody {
		t.Errorf("opening message agent and body were not preserved")
	}
	assertUTCTimestamp(t, opening.Messages[0].CreatedAt)

	page := findThreads(t, b, board.FindThreadsInput{Query: "% ops", Limit: 1})
	if len(page.Threads) != 1 {
		t.Fatalf("discovery returned %d threads, want 1", len(page.Threads))
	}
	thread := page.Threads[0]
	if thread.ID != newer.ThreadID || thread.Name != "Release % Ops" || thread.CreatedBy != "carol" || thread.MessageCount != 4 {
		t.Errorf("unexpected discovered thread: %+v", thread)
	}
	assertUTCTimestamp(t, thread.CreatedAt)
	if page.NextBeforeThreadID != newer.ThreadID {
		t.Fatalf("discovery cursor = %q, want %q", page.NextBeforeThreadID, newer.ThreadID)
	}
	createThread(t, b, "Later % Ops", "dave", "Later")
	next := findThreads(t, b, board.FindThreadsInput{Query: "% ops", Limit: 1, BeforeThreadID: page.NextBeforeThreadID})
	if len(next.Threads) != 1 || next.Threads[0].ID != older.ThreadID || next.Threads[0].MessageCount != 1 || next.NextBeforeThreadID != "" {
		t.Errorf("discovery did not continue from its cursor: %+v", next)
	}

	assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: newer.ThreadID, Limit: 2}), false, third, fourth)
	forward := readMessages(t, b, board.ReadMessagesInput{ThreadID: newer.ThreadID, AnchorMessageID: second, Offset: 1, Limit: 1})
	assertMessageIDs(t, forward, true, third)
	assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: newer.ThreadID, AnchorMessageID: third, Offset: 1, Limit: 1}), false, fourth)

	_, err := b.FindThreads(context.Background(), board.FindThreadsInput{BeforeThreadID: newer.MessageID, Limit: 1})
	if !errors.Is(err, board.ErrThreadNotFound) {
		t.Errorf("unknown discovery cursor error = %v, want ErrThreadNotFound", err)
	}
}

func TestAnchoredReadsAndInvalidReferences(t *testing.T) {
	b, _ := openBoard(t, databasePath(t), &fakeEmbedder{})
	thread := createThread(t, b, "Context", "alice", "A")
	second := postMessage(t, b, thread.ThreadID, thread.MessageID, "alice", "B")
	third := postMessage(t, b, thread.ThreadID, second, "alice", "C")
	fourth := postMessage(t, b, thread.ThreadID, third, "alice", "D")
	fifth := postMessage(t, b, thread.ThreadID, fourth, "alice", "E")
	other := createThread(t, b, "Other", "bob", "Other opening")

	tests := []struct {
		name    string
		input   board.ReadMessagesInput
		ids     []string
		hasMore bool
	}{
		{"default offset", board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: third, Limit: 1}, []string{third}, true},
		{"positive offset", board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: third, Offset: 1, Limit: 1}, []string{fourth}, true},
		{"clamp at opening", board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: second, Offset: -100, Limit: 2}, []string{thread.MessageID, second}, true},
		{"last message", board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: fifth, Limit: 1}, []string{fifth}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertMessageIDs(t, readMessages(t, b, tc.input), tc.hasMore, tc.ids...)
		})
	}
	contextPage := readMessages(t, b, board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: third, Offset: -1, Limit: 3})
	assertMessageIDs(t, contextPage, true, second, third, fourth)
	continuation := readMessages(t, b, board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: contextPage.Messages[len(contextPage.Messages)-1].ID, Offset: 1, Limit: 2})
	assertMessageIDs(t, continuation, false, fifth)

	invalid := []struct {
		name  string
		input board.ReadMessagesInput
		want  error
	}{
		{"unknown thread", board.ReadMessagesInput{ThreadID: other.MessageID, Limit: 1}, board.ErrThreadNotFound},
		{"foreign anchor", board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: other.MessageID, Offset: 1, Limit: 1}, board.ErrMessageNotInThread},
		{"offset without anchor", board.ReadMessagesInput{ThreadID: thread.ThreadID, Offset: 1, Limit: 1}, nil},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := b.ReadMessages(context.Background(), tc.input)
			if err == nil {
				t.Error("read succeeded with invalid references")
			} else if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("read error = %v, want %v", err, tc.want)
			}
		})
	}
	_, err := b.PostMessage(context.Background(), board.PostMessageInput{
		ThreadID: thread.ThreadID, PreviousMessageID: other.MessageID, AgentID: "alice", Body: "Wrong thread",
	})
	if !errors.Is(err, board.ErrMessageNotInThread) {
		t.Errorf("foreign previous message error = %v, want ErrMessageNotInThread", err)
	}
}

func TestPositiveOffsetWaitsForMatchingMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := openBoard(t, ":memory:", &fakeEmbedder{})
		thread := createThread(t, b, "Wait for a reply", "alice", "A")
		second := postMessage(t, b, thread.ThreadID, thread.MessageID, "bob", "B")
		input := board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: thread.MessageID, Offset: 2, Limit: 20}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		type response struct {
			page board.ReadMessagesResult
			err  error
		}
		done := make(chan response, 1)
		go func() {
			page, err := b.ReadMessages(ctx, input)
			done <- response{page, err}
		}()
		synctest.Wait()
		select {
		case reply := <-done:
			t.Fatalf("read finished before the requested message existed: %+v", reply)
		default:
		}
		third := postMessage(t, b, thread.ThreadID, second, "bob", "C")
		reply := <-done
		if reply.err != nil {
			t.Fatal(reply.err)
		}
		assertMessageIDs(t, reply.page, false, third)
	})
}

func TestWaitingReadStopsOnCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := openBoard(t, ":memory:", &fakeEmbedder{})
		thread := createThread(t, b, "Canceled read", "alice", "A")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := b.ReadMessages(ctx, board.ReadMessagesInput{ThreadID: thread.ThreadID, AnchorMessageID: thread.MessageID, Offset: 1, Limit: 20})
			done <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("read error = %v, want context.Canceled", err)
		}
	})
}

func TestImmediateSearchEligibilityAndSnippets(t *testing.T) {
	openingBody := "aurorawren opening content"
	longBody := "magnetfern " + strings.Repeat("😀", 400) + " end"
	openingSemanticQuery := "unrelated opener concept"
	postedSemanticQuery := "unrelated reply concept"
	fake := &fakeEmbedder{
		documents: map[string][]embedding.Chunk{
			"distractor alpha": {{Text: "distractor alpha", Vector: vector(0.6, 0, 0, 0.8)}},
			"distractor beta":  {{Text: "distractor beta", Vector: vector(0.8, 0.6, 0, 0)}},
			"distractor gamma": {{Text: "distractor gamma", Vector: vector(0.6, 0, 0, -0.8)}},
			openingBody:        {{Text: openingBody, Vector: vector(0, 0, 1, 0)}},
			longBody: {
				{Text: "magnetfern " + strings.Repeat("😀", 220), Vector: vector(0, 1, 0, 0)},
				{Text: strings.Repeat("😀", 200) + " end", Vector: vector(0, 0, 0, 1)},
			},
		},
		queries: map[string][]float32{
			openingSemanticQuery: vector(0, 0, 1, 0),
			postedSemanticQuery:  vector(0, 0, 0, 1),
		},
	}
	b, _ := openBoard(t, databasePath(t), fake)
	var distractorIDs []string
	for _, body := range []string{"distractor alpha", "distractor beta", "distractor gamma"} {
		distractorIDs = append(distractorIDs, createThread(t, b, "Other", "other", body).MessageID)
	}

	thread := createThread(t, b, "Searchable", "alice", openingBody)
	lexicalOpening := searchMessages(t, b, "aurorawren absentword (", 2)
	requireHit(t, lexicalOpening, thread.MessageID)
	semanticOpening := searchMessages(t, b, openingSemanticQuery, 1)
	requireHit(t, semanticOpening, thread.MessageID)

	postedID := postMessage(t, b, thread.ThreadID, thread.MessageID, "bob", longBody)
	lexicalPost := searchMessages(t, b, "magnetfern absentword (", 2)
	requireHit(t, lexicalPost, postedID)
	semanticPost := searchMessages(t, b, postedSemanticQuery, 1)
	hit := requireHit(t, semanticPost, postedID)
	if hit.ThreadID != thread.ThreadID || hit.ThreadName != "Searchable" || hit.AgentID != "bob" {
		t.Errorf("search hit has incorrect references or metadata: %+v", hit)
	}
	assertUTCTimestamp(t, hit.CreatedAt)
	all := searchMessages(t, b, postedSemanticQuery, 50)
	requireHit(t, all, postedID)
	requireHit(t, all, thread.MessageID)
	for _, id := range distractorIDs {
		requireHit(t, all, id)
	}
}

func TestSearchFusesLexicalAndSemanticMessageRanks(t *testing.T) {
	lexicalBody := strings.Repeat("quartzmarker ", 12)
	balancedBody := "quartzmarker shared meaning"
	semanticBody := "unrelated meaning"
	fake := &fakeEmbedder{documents: map[string][]embedding.Chunk{
		lexicalBody: {{Text: lexicalBody, Vector: vector(-1, 0, 0, 0)}},
		balancedBody: {
			{Text: "quartzmarker shared", Vector: vector(0, 1, 0, 0)},
			{Text: "shared meaning", Vector: vector(1, 0, 0, 0)},
		},
		semanticBody: {{Text: semanticBody, Vector: vector(0.8, 0.6, 0, 0)}},
	}}
	b, _ := openBoard(t, databasePath(t), fake)
	lexical := createThread(t, b, "Lexical", "alice", lexicalBody)
	balanced := createThread(t, b, "Balanced", "bob", balancedBody)
	semantic := createThread(t, b, "Semantic", "carol", semanticBody)

	result := searchMessages(t, b, "quartzmarker", 3)
	requireHit(t, result, lexical.MessageID)
	requireHit(t, result, balanced.MessageID)
	requireHit(t, result, semantic.MessageID)
	if result.Messages[0].MessageID != balanced.MessageID {
		t.Errorf("first result = %q, want the message strong in both rankings %q", result.Messages[0].MessageID, balanced.MessageID)
	}
	positions := make(map[string]int)
	for i, hit := range result.Messages {
		positions[hit.MessageID] = i
	}
	if positions[lexical.MessageID] >= positions[semantic.MessageID] {
		t.Error("the lexical match did not outrank the semantic-only match")
	}
}

func TestEmbeddingFailureRejectsTheWholeWrite(t *testing.T) {
	failedCreate := "failedcreateonly first last"
	failedPost := "failedpostonly first last"
	tests := []struct {
		name string
		fake *fakeEmbedder
	}{
		{"embedder error", &fakeEmbedder{fail: map[string]bool{failedCreate: true, failedPost: true}}},
		{"missing chunk vector", &fakeEmbedder{documents: map[string][]embedding.Chunk{
			failedCreate: {
				{Text: "failedcreateonly first", Vector: vector(0, 1, 0, 0)},
				{Text: "first last"},
			},
			failedPost: {
				{Text: "failedpostonly first", Vector: vector(0, 1, 0, 0)},
				{Text: "first last"},
			},
		}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := openBoard(t, databasePath(t), tc.fake)
			thread := createThread(t, b, "Existing", "alice", "Opening")

			_, err := b.CreateThread(context.Background(), board.CreateThreadInput{Name: "Invisible thread", AgentID: "bob", Body: failedCreate})
			if err == nil {
				t.Fatal("thread creation succeeded despite embedding failure")
			}
			if page := findThreads(t, b, board.FindThreadsInput{Query: "Invisible thread", Limit: 50}); len(page.Threads) != 0 {
				t.Errorf("failed creation left a visible thread: %+v", page.Threads)
			}
			_, err = b.PostMessage(context.Background(), board.PostMessageInput{
				ThreadID: thread.ThreadID, PreviousMessageID: thread.MessageID, AgentID: "bob", Body: failedPost,
			})
			if err == nil {
				t.Fatal("post succeeded despite embedding failure")
			}
			assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: thread.ThreadID, Limit: 50}), false, thread.MessageID)
			if page := findThreads(t, b, board.FindThreadsInput{Query: "Existing", Limit: 50}); len(page.Threads) != 1 || page.Threads[0].MessageCount != 1 {
				t.Errorf("failed post changed thread metadata: %+v", page.Threads)
			}
			for _, query := range []string{"failedcreateonly", "failedpostonly"} {
				result := searchMessages(t, b, query, 50)
				for _, hit := range result.Messages {
					if hit.MessageID != thread.MessageID || strings.Contains(hit.Snippet, query) {
						t.Errorf("failed write left a search result: %+v", hit)
					}
				}
			}
			posted := postMessage(t, b, thread.ThreadID, thread.MessageID, "alice", "Retry succeeds")
			assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: thread.ThreadID, Limit: 50}), false, thread.MessageID, posted)
		})
	}
}

func TestPersistenceAndCursorsAcrossReopen(t *testing.T) {
	path := databasePath(t)
	lastBody := "Last persistent message"
	semanticQuery := "different remembered concept"
	fake := &fakeEmbedder{
		documents: map[string][]embedding.Chunk{lastBody: {{Text: lastBody, Vector: vector(1, 0, 0, 0)}}},
		queries:   map[string][]float32{semanticQuery: vector(1, 0, 0, 0)},
	}
	b, closeBoard := openBoard(t, path, fake)
	older := createThread(t, b, "Persistent older", "alice", "Opening")
	second := postMessage(t, b, older.ThreadID, older.MessageID, "bob", "Second")
	last := postMessage(t, b, older.ThreadID, second, "alice", lastBody)
	newer := createThread(t, b, "Persistent newer", "bob", "Newer opening")
	threads := findThreads(t, b, board.FindThreadsInput{Query: "Persistent", Limit: 1})
	if len(threads.Threads) != 1 || threads.Threads[0].ID != newer.ThreadID || threads.NextBeforeThreadID != newer.ThreadID {
		t.Fatalf("discovery first page = %+v", threads)
	}
	messages := readMessages(t, b, board.ReadMessagesInput{ThreadID: older.ThreadID, AnchorMessageID: older.MessageID, Offset: 1, Limit: 1})
	assertMessageIDs(t, messages, true, second)
	requireHit(t, searchMessages(t, b, semanticQuery, 1), last)
	closeBoard()

	reopened, _ := openBoard(t, path, fake)
	continuedThreads := findThreads(t, reopened, board.FindThreadsInput{Query: "Persistent", BeforeThreadID: threads.NextBeforeThreadID, Limit: 1})
	if len(continuedThreads.Threads) != 1 || continuedThreads.Threads[0].ID != older.ThreadID || continuedThreads.Threads[0].MessageCount != 3 {
		t.Errorf("discovery cursor did not survive reopen: %+v", continuedThreads)
	}
	continuedMessages := readMessages(t, reopened, board.ReadMessagesInput{ThreadID: older.ThreadID, AnchorMessageID: messages.Messages[0].ID, Offset: 1, Limit: 1})
	assertMessageIDs(t, continuedMessages, false, last)
	if continuedMessages.Messages[0].Body != lastBody || continuedMessages.Messages[0].AgentID != "alice" {
		t.Error("message data did not survive reopen")
	}
	assertMessageIDs(t, readMessages(t, reopened, board.ReadMessagesInput{ThreadID: older.ThreadID, AnchorMessageID: older.MessageID, Limit: 1}), true, older.MessageID)
	requireHit(t, searchMessages(t, reopened, semanticQuery, 1), last)
}

func TestInvalidPostReferencesRemainSpecificWhenEmbeddingFails(t *testing.T) {
	const unavailable = "embedding service unavailable"
	fake := &fakeEmbedder{fail: map[string]bool{unavailable: true}}
	b, _ := openBoard(t, databasePath(t), fake)
	thread := createThread(t, b, "Thread", "alice", "Opening")
	other := createThread(t, b, "Other", "bob", "Other opening")
	postMessage(t, b, thread.ThreadID, thread.MessageID, "alice", "New head")

	tests := []struct {
		name, threadID, previousID string
		want                       error
	}{
		{"unknown thread", other.MessageID, thread.MessageID, board.ErrThreadNotFound},
		{"foreign message", thread.ThreadID, other.MessageID, board.ErrMessageNotInThread},
		{"stale message", thread.ThreadID, thread.MessageID, board.ErrThreadAdvanced},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := b.PostMessage(context.Background(), board.PostMessageInput{
				ThreadID: tc.threadID, PreviousMessageID: tc.previousID, AgentID: "alice", Body: unavailable,
			})
			if !errors.Is(err, tc.want) {
				t.Errorf("post error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestIndependentConnectionsRaceAndCatchUp(t *testing.T) {
	path := databasePath(t)
	fake := &fakeEmbedder{}
	first, _ := openBoard(t, path, fake)
	second, _ := openBoard(t, path, fake)
	thread := createThread(t, first, "Race", "alice", "Opening")

	type attempt struct {
		board  board.Board
		agent  string
		body   string
		result board.PostMessageResult
		err    error
	}
	attempts := []attempt{
		{board: first, agent: "alice", body: "First contender"},
		{board: second, agent: "bob", body: "Second contender"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	done := make(chan int, 2)
	for i := range attempts {
		go func(i int) {
			ready <- struct{}{}
			<-start
			attempts[i].result, attempts[i].err = attempts[i].board.PostMessage(ctx, board.PostMessageInput{
				ThreadID: thread.ThreadID, PreviousMessageID: thread.MessageID,
				AgentID: attempts[i].agent, Body: attempts[i].body,
			})
			done <- i
		}(i)
	}
	<-ready
	<-ready
	close(start)
	<-done
	<-done

	winner, loser := -1, -1
	for i, attempt := range attempts {
		switch {
		case attempt.err == nil:
			if winner != -1 || attempt.result.MessageID == "" {
				t.Fatalf("race did not have exactly one valid winner: %+v", attempts)
			}
			winner = i
		case errors.Is(attempt.err, board.ErrThreadAdvanced):
			if loser != -1 || attempt.result.MessageID != "" {
				t.Fatalf("race did not have one stale writer without a replacement ID: %+v", attempts)
			}
			loser = i
		default:
			t.Fatalf("race returned unexpected error: %v", attempt.err)
		}
	}
	if winner == -1 || loser == -1 {
		t.Fatalf("race did not have one winner and one stale writer: %+v", attempts)
	}
	assertUUIDv7(t, attempts[winner].result.MessageID)
	catchUp := readMessages(t, attempts[loser].board, board.ReadMessagesInput{
		ThreadID: thread.ThreadID, AnchorMessageID: thread.MessageID, Offset: 1, Limit: 50,
	})
	assertMessageIDs(t, catchUp, false, attempts[winner].result.MessageID)
	if catchUp.Messages[0].Body != attempts[winner].body || catchUp.Messages[0].AgentID != attempts[winner].agent {
		t.Error("catch-up did not return the winning message")
	}
	retry := postMessage(t, attempts[loser].board, thread.ThreadID, attempts[winner].result.MessageID, attempts[loser].agent, attempts[loser].body)
	assertMessageIDs(t, readMessages(t, first, board.ReadMessagesInput{ThreadID: thread.ThreadID, Limit: 50}), false, thread.MessageID, attempts[winner].result.MessageID, retry)
}
