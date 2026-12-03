package embedding_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"unicode"
	"unicode/utf8"

	"turnpost/internal/embedding"
)

const fakeSpecialTokens = 2

var (
	errFakeTokenLimit = errors.New("fake model token limit exceeded")
	errFakeUnicode    = errors.New("fake model received invalid UTF-8")
)

type fakeModel struct {
	limit      int
	countErr   error
	embedErr   error
	embedErrOn string
}

func (m fakeModel) TokenLimit() int {
	return m.limit
}

func (m fakeModel) CountTokens(_ context.Context, text string) (int, error) {
	if m.countErr != nil {
		return 0, m.countErr
	}
	if !utf8.ValidString(text) {
		return 0, errFakeUnicode
	}
	tokens := fakeSpecialTokens
	for _, r := range text {
		tokens++
		if r >= utf8.RuneSelf {
			tokens++
		}
	}
	return tokens, nil
}

func (m fakeModel) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tokens, err := m.CountTokens(ctx, text)
	if err != nil {
		return nil, err
	}
	if tokens > m.limit {
		return nil, errFakeTokenLimit
	}
	if m.embedErr != nil && (m.embedErrOn == "" || strings.Contains(text, m.embedErrOn)) {
		return nil, m.embedErr
	}

	digest := sha256.Sum256([]byte(text))
	vector := make([]float32, 384)
	for i := 0; i < 4; i++ {
		vector[i*96+int(digest[i])%96] = 0.5
	}
	return vector, nil
}

func TestEmbedDocumentCoversTextWithinTokenLimit(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		limit int
	}{
		{name: "short Unicode message", text: "café 🧭", limit: 10},
		{name: "exact token limit", text: "abcdef", limit: 8},
		{name: "one token over limit", text: "abcdefg", limit: 8},
		{name: "multitoken characters", text: "a🧭b🦊c🐱d🦉", limit: 10},
		{name: "repeated content", text: strings.Repeat("repeat ", 8), limit: 14},
		{
			name:  "paragraphs and Unicode",
			text:  "  Café in Zürich.\n\n第二段は猫と🧭です。 More text follows.\n\nLast: cafe\u0301 👩‍💻.\n\n",
			limit: 14,
		},
		{
			name:  "unbroken Unicode",
			text:  "🐱🧭🦊🍣🌍é你好👩‍💻🐘ζλмΩ🐝🌲🦉🎈🚲🎯🧩🐬🌻🐙",
			limit: 12,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := fakeModel{limit: tt.limit}
			var embedder embedding.Embedder = embedding.New(model)
			chunks, err := embedder.EmbedDocument(context.Background(), tt.text)
			if err != nil {
				t.Fatalf("EmbedDocument: %v", err)
			}
			assertCompleteDocument(t, model, tt.text, chunks)
		})
	}
}

func TestEmbedDocumentUsesAvailableCapacityForAnUnbrokenUnit(t *testing.T) {
	tests := []struct {
		name          string
		text          string
		limit         int
		tokensPerRune int
	}{
		{
			name:          "full token budget",
			text:          "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789",
			limit:         12,
			tokensPerRune: 1,
		},
		{
			name:          "indivisible multitoken characters",
			text:          "🐱🧭🦊🍣🌍é你好🐘ζλмΩ🐝🌲🦉🎈🚲🎯🧩🐬🌻🐙",
			limit:         11,
			tokensPerRune: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := fakeModel{limit: tt.limit}
			var embedder embedding.Embedder = embedding.New(model)

			chunks, err := embedder.EmbedDocument(context.Background(), tt.text)
			if err != nil {
				t.Fatalf("EmbedDocument: %v", err)
			}
			assertCompleteDocument(t, model, tt.text, chunks)

			capacity := (tt.limit - fakeSpecialTokens) / tt.tokensPerRune
			maxOverlap := (tt.limit / 5) / tt.tokensPerRune
			freshCapacity := capacity - maxOverlap
			remaining := utf8.RuneCountInString(tt.text) - capacity
			maxChunks := 1 + (remaining+freshCapacity-1)/freshCapacity
			if len(chunks) > maxChunks {
				t.Errorf("%d chunks exceed the %d needed using the available capacity", len(chunks), maxChunks)
			}
		})
	}
}

func TestEmbedDocumentUsesAvailableWhitespaceBoundary(t *testing.T) {
	const text = "abc def ghi jkl mno pqr stu vwx yz"
	model := fakeModel{limit: 16}
	var embedder embedding.Embedder = embedding.New(model)

	chunks, err := embedder.EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatalf("EmbedDocument: %v", err)
	}
	assertCompleteDocument(t, model, text, chunks)

	firstEnd := utf8.RuneCountInString(chunks[0].Text)
	runes := []rune(text)
	if firstEnd < len(runes) && !unicode.IsSpace(runes[firstEnd-1]) && !unicode.IsSpace(runes[firstEnd]) {
		t.Errorf("first chunk %q splits a word despite an available whitespace boundary", chunks[0].Text)
	}
	if len(chunks) > 4 {
		t.Errorf("%d chunks leave available whitespace boundaries and model capacity unused", len(chunks))
	}
}

func TestEmbedQueryReturnsModelVector(t *testing.T) {
	const text = "café 🧭"
	model := fakeModel{limit: 12}
	var embedder embedding.Embedder = embedding.New(model)

	got, err := embedder.EmbedQuery(context.Background(), text)
	if err != nil {
		t.Fatalf("EmbedQuery: %v", err)
	}
	want, err := model.Embed(context.Background(), text)
	if err != nil {
		t.Fatalf("fake model: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Error("query vector does not represent the complete query")
	}
}

func TestEmbedderPropagatesModelErrors(t *testing.T) {
	countErr := errors.New("tokenizer failed")
	embedErr := errors.New("inference failed")

	for _, tt := range []struct {
		name  string
		model fakeModel
	}{
		{name: "token counter", model: fakeModel{limit: 12, countErr: countErr}},
		{name: "embedding model", model: fakeModel{limit: 12, embedErr: embedErr}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var embedder embedding.Embedder = embedding.New(tt.model)
			t.Run("document", func(t *testing.T) {
				_, err := embedder.EmbedDocument(context.Background(), "message")
				if err == nil {
					t.Error("EmbedDocument did not report the model failure")
				}
			})
			t.Run("query", func(t *testing.T) {
				_, err := embedder.EmbedQuery(context.Background(), "query")
				if err == nil {
					t.Error("EmbedQuery did not report the model failure")
				}
			})
		})
	}
}

type busyModel struct {
	fakeModel
	ready <-chan struct{}
}

func (m busyModel) CountTokens(ctx context.Context, text string) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-m.ready:
		return m.fakeModel.CountTokens(ctx, text)
	}
}

func (m busyModel) Embed(ctx context.Context, text string) ([]float32, error) {
	if _, err := m.CountTokens(ctx, text); err != nil {
		return nil, err
	}
	return m.fakeModel.Embed(ctx, text)
}

func TestEmbedderCancelsWhileModelIsBusy(t *testing.T) {
	for _, name := range []string{"document", "query"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ready := make(chan struct{})
				defer close(ready)
				e := embedding.New(busyModel{fakeModel: fakeModel{limit: 32}, ready: ready})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					if name == "document" {
						_, err := e.EmbedDocument(ctx, "a document")
						result <- err
					} else {
						_, err := e.EmbedQuery(ctx, "a query")
						result <- err
					}
				}()
				synctest.Wait()
				cancel()
				synctest.Wait()
				select {
				case err := <-result:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("error = %v; want context.Canceled", err)
					}
				default:
					t.Fatal("embedding still waits for the model after cancellation")
				}
			})
		})
	}
}

func TestEmbedDocumentReportsFailureOnLaterContent(t *testing.T) {
	const text = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz🟥"
	healthyModel := fakeModel{limit: 12}
	var healthy embedding.Embedder = embedding.New(healthyModel)
	chunks, err := healthy.EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatalf("EmbedDocument with healthy model: %v", err)
	}
	assertCompleteDocument(t, healthyModel, text, chunks)

	model := fakeModel{limit: 12, embedErr: errors.New("inference failed on later content"), embedErrOn: "🟥"}
	var embedder embedding.Embedder = embedding.New(model)
	_, err = embedder.EmbedDocument(context.Background(), text)
	if err == nil {
		t.Error("EmbedDocument did not report the failure on later content")
	}
}

func assertCompleteDocument(t *testing.T, model fakeModel, text string, chunks []embedding.Chunk) {
	t.Helper()
	if len(chunks) == 0 {
		t.Fatal("nonempty message produced no chunks")
	}

	message := []rune(text)
	ends := map[int]bool{}
	previousLength := 0
	for i, chunk := range chunks {
		if !utf8.ValidString(chunk.Text) {
			t.Fatalf("chunk %d contains invalid UTF-8", i)
		}
		if chunk.Text == "" {
			t.Fatalf("chunk %d is empty", i)
		}
		tokens, err := model.CountTokens(context.Background(), chunk.Text)
		if err != nil {
			t.Fatalf("CountTokens for chunk %d: %v", i, err)
		}
		if tokens > model.TokenLimit() {
			t.Fatalf("chunk %d uses %d tokens including special tokens; limit is %d", i, tokens, model.TokenLimit())
		}
		want, err := model.Embed(context.Background(), chunk.Text)
		if err != nil {
			t.Fatalf("fake model for chunk %d: %v", i, err)
		}
		if !reflect.DeepEqual(chunk.Vector, want) {
			t.Errorf("chunk %d vector does not represent its text", i)
		}

		length := utf8.RuneCountInString(chunk.Text)
		nextEnds := map[int]bool{}
		if i == 0 {
			if length <= len(message) && string(message[:length]) == chunk.Text {
				nextEnds[length] = true
			}
		} else {
			for previousEnd := range ends {
				for start := 0; start < previousEnd; start++ {
					end := start + length
					if end <= previousEnd || end > len(message) {
						continue
					}
					overlap := previousEnd - start
					if overlap > previousLength {
						overlap = previousLength
					}
					overlapTokens, err := model.CountTokens(context.Background(), string(message[previousEnd-overlap:previousEnd]))
					if err != nil {
						t.Fatalf("CountTokens for overlap before chunk %d: %v", i, err)
					}
					if overlapTokens-fakeSpecialTokens > model.TokenLimit()/5 {
						continue
					}
					if string(message[start:end]) == chunk.Text {
						nextEnds[end] = true
					}
				}
			}
		}
		if len(nextEnds) == 0 {
			t.Fatalf("chunk %d cannot extend the message with valid overlap: %q", i, chunk.Text)
		}
		ends = nextEnds
		previousLength = length
	}
	if !ends[len(message)] {
		t.Error("chunks do not cover the complete message")
	}
}
