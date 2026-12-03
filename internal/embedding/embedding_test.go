package embedding_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"turnpost/internal/embedding"
)

func TestEmbedDocumentPrefersNearbyStructuralBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name   string
		text   string
		limit  int
		suffix string
	}{
		{
			name:   "paragraph",
			text:   "First paragraph.\n\nSecond paragraph continues well beyond the token limit.",
			limit:  23,
			suffix: "First paragraph.",
		},
		{
			name:   "sentence",
			text:   "A first sentence. Second sentence continues well beyond the token limit.",
			limit:  22,
			suffix: ".",
		},
		{
			name:   "sentence without spaces",
			text:   "ありがとう。次の文はもっと長い文章です。さらに文が続きます。",
			limit:  16,
			suffix: "。",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			model := fakeModel{limit: tt.limit}
			chunks, err := embedding.New(model).EmbedDocument(context.Background(), tt.text)
			if err != nil {
				t.Fatal(err)
			}
			assertCompleteDocument(t, model, tt.text, chunks)
			if len(chunks) < 2 || !strings.HasSuffix(strings.TrimRightFunc(chunks[0].Text, unicode.IsSpace), tt.suffix) {
				t.Errorf("first chunk does not end at a nearby %s boundary: %q", tt.name, chunks[0].Text)
			}
		})
	}
}

func TestEmbedDocumentChecksNonMonotoneTokenCounts(t *testing.T) {
	const text = "ABCDabcdefghZ"
	model := nonMonotoneModel{}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	assertOverlappingRepresentation(t, model, text, chunks)
}

func assertOverlappingRepresentation(t *testing.T, model embedding.Model, text string, chunks []embedding.Chunk) {
	t.Helper()
	if len(chunks) < 2 {
		t.Fatal("expected multiple chunks")
	}
	specialTokens, err := model.CountTokens(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	previousStart, previousEnd := 0, 0
	for i, chunk := range chunks {
		start := strings.Index(text, chunk.Text)
		end := start + len(chunk.Text)
		if start < 0 || end <= previousEnd || (i == 0 && start != 0) {
			t.Fatalf("chunk %d does not add the next text: %q", i, chunk.Text)
		}
		if i > 0 {
			if start < previousStart || start >= previousEnd {
				t.Fatalf("chunk %d does not overlap its predecessor: %q", i, chunk.Text)
			}
			overlap, _ := model.CountTokens(context.Background(), text[start:previousEnd])
			if overlap-specialTokens > model.TokenLimit()/5 {
				t.Fatalf("chunk %d overlap uses %d content tokens", i, overlap-specialTokens)
			}
		}
		count, _ := model.CountTokens(context.Background(), chunk.Text)
		if count > model.TokenLimit() {
			t.Fatalf("chunk %d uses %d tokens", i, count)
		}
		want, err := model.Embed(context.Background(), chunk.Text)
		if err != nil || !reflect.DeepEqual(chunk.Vector, want) {
			t.Fatalf("chunk %d vector does not represent its text", i)
		}
		previousStart, previousEnd = start, end
	}
	if previousEnd != len(text) {
		t.Error("chunks do not cover the complete document")
	}
}

func TestEmbedDocumentFindsMergedSuffixOverlap(t *testing.T) {
	const text = "xxabY"
	model := mergedSuffixModel{}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	assertOverlappingRepresentation(t, model, text, chunks)
}

func TestEmbedDocumentFindsOverlapWhenFreshTextMerges(t *testing.T) {
	const text = "abcAB"
	model := mergedFutureModel{}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	assertOverlappingRepresentation(t, model, text, chunks)
}

type mergedFutureModel struct{}

func (mergedFutureModel) TokenLimit() int { return 5 }

func (mergedFutureModel) CountTokens(_ context.Context, text string) (int, error) {
	if text == "cA" {
		return 6, nil
	}
	return 2 + utf8.RuneCountInString(text), nil
}

func (m mergedFutureModel) Embed(ctx context.Context, text string) ([]float32, error) {
	count, _ := m.CountTokens(ctx, text)
	if count > m.TokenLimit() {
		return nil, errFakeTokenLimit
	}
	vector := make([]float32, 0, len(text))
	for _, r := range text {
		vector = append(vector, float32(r))
	}
	return vector, nil
}

type mergedSuffixModel struct{}

func (mergedSuffixModel) TokenLimit() int { return 5 }

func (mergedSuffixModel) CountTokens(_ context.Context, text string) (int, error) {
	switch text {
	case "b":
		return 4, nil
	case "ab":
		return 3, nil
	case "xxab":
		return 5, nil
	default:
		return 2 + utf8.RuneCountInString(text), nil
	}
}

func (m mergedSuffixModel) Embed(ctx context.Context, text string) ([]float32, error) {
	count, _ := m.CountTokens(ctx, text)
	if count > m.TokenLimit() {
		return nil, errFakeTokenLimit
	}
	vector := make([]float32, 0, len(text))
	for _, r := range text {
		vector = append(vector, float32(r))
	}
	return vector, nil
}

type nonMonotoneModel struct{}

func (nonMonotoneModel) TokenLimit() int { return 10 }

func (nonMonotoneModel) CountTokens(_ context.Context, text string) (int, error) {
	switch {
	case text == "efgh" || text == "abcdefgh":
		return 4, nil
	case text == "abcdefghZ" || text == "ABCDabcdefghZ":
		return 11, nil
	case strings.HasPrefix(text, "ABCD") && len(text) >= 9 && len(text) <= 12:
		return 10, nil
	default:
		return 2 + utf8.RuneCountInString(text), nil
	}
}

func (m nonMonotoneModel) Embed(ctx context.Context, text string) ([]float32, error) {
	count, _ := m.CountTokens(ctx, text)
	if count > m.TokenLimit() {
		return nil, errFakeTokenLimit
	}
	vector := make([]float32, 0, len(text))
	for _, r := range text {
		vector = append(vector, float32(r))
	}
	return vector, nil
}

func TestEmbedDocumentMakesProgressWhenOverlapCannotFit(t *testing.T) {
	for _, tt := range []struct {
		name  string
		text  string
		limit int
	}{
		{name: "zero overlap budget", text: "abcdef", limit: 3},
		{name: "character larger than overlap budget", text: "🐱🧭🦊", limit: 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			model := fakeModel{limit: tt.limit}
			chunks, err := embedding.New(model).EmbedDocument(context.Background(), tt.text)
			if err != nil {
				t.Fatal(err)
			}
			var covered strings.Builder
			for _, chunk := range chunks {
				if chunk.Text == "" {
					t.Fatal("an empty chunk cannot add new content")
				}
				count, err := model.CountTokens(context.Background(), chunk.Text)
				if err != nil || count > model.TokenLimit() {
					t.Fatalf("chunk %q has %d tokens, error %v", chunk.Text, count, err)
				}
				covered.WriteString(chunk.Text)
			}
			if covered.String() != tt.text {
				t.Errorf("chunks cover %q, want %q", covered.String(), tt.text)
			}
		})
	}
}

func TestEmbedDocumentMakesProgressWhenOverlapLeavesNoCapacity(t *testing.T) {
	const text = "aaaaaaaaaa🧭"
	model := compressedRunModel{}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	var covered strings.Builder
	for _, chunk := range chunks {
		covered.WriteString(chunk.Text)
	}
	if covered.String() != text {
		t.Errorf("chunks cover %q, want %q", covered.String(), text)
	}
}

func TestEmbedDocumentRetainsZeroTokenOverlap(t *testing.T) {
	const text = "a b c"
	model := zeroCostSpaceModel{}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) < 2 {
		t.Fatal("expected multiple chunks")
	}
	position := 0
	for i, chunk := range chunks {
		start := strings.Index(text, chunk.Text)
		if start < 0 || start+len(chunk.Text) <= position {
			t.Fatalf("chunk %d does not add the next text: %q", i, chunk.Text)
		}
		if i > 0 {
			if start >= position {
				t.Fatalf("chunk %d lost available zero-token overlap", i)
			}
			overlapTokens, _ := model.CountTokens(context.Background(), text[start:position])
			if overlapTokens != 2 {
				t.Fatalf("chunk %d overlap is not free of content tokens", i)
			}
		}
		position = start + len(chunk.Text)
	}
	if position != len(text) {
		t.Error("chunks do not cover the complete document")
	}
}

type zeroCostSpaceModel struct{}

func (zeroCostSpaceModel) TokenLimit() int { return 3 }

func (zeroCostSpaceModel) CountTokens(_ context.Context, text string) (int, error) {
	return 2 + len(strings.ReplaceAll(text, " ", "")), nil
}

func (m zeroCostSpaceModel) Embed(ctx context.Context, text string) ([]float32, error) {
	count, _ := m.CountTokens(ctx, text)
	if count > m.TokenLimit() {
		return nil, errFakeTokenLimit
	}
	return []float32{float32(len(text))}, nil
}

func TestEmbedDocumentHandlesCharactersThatOnlyFitWhenMerged(t *testing.T) {
	const text = "🐱🧭🐱🧭"
	model := mergedCharactersModel{}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	var covered strings.Builder
	for _, chunk := range chunks {
		count, err := model.CountTokens(context.Background(), chunk.Text)
		if err != nil || count > model.TokenLimit() {
			t.Fatalf("chunk %q has %d tokens, error %v", chunk.Text, count, err)
		}
		covered.WriteString(chunk.Text)
	}
	if covered.String() != text {
		t.Errorf("chunks cover %q, want %q", covered.String(), text)
	}
}

type mergedCharactersModel struct{}

func (mergedCharactersModel) TokenLimit() int { return 3 }

func (mergedCharactersModel) CountTokens(_ context.Context, text string) (int, error) {
	runes := []rune(text)
	count := 2
	for i := 0; i < len(runes); i++ {
		if runes[i] == '🐱' && i+1 < len(runes) && runes[i+1] == '🧭' {
			count++
			i++
		} else {
			count += 2
		}
	}
	return count, nil
}

func (m mergedCharactersModel) Embed(ctx context.Context, text string) ([]float32, error) {
	count, _ := m.CountTokens(ctx, text)
	if count > m.TokenLimit() {
		return nil, errFakeTokenLimit
	}
	return []float32{float32(utf8.RuneCountInString(text))}, nil
}

func TestEmbedDocumentRejectsUnrepresentableUnicode(t *testing.T) {
	model := fakeModel{limit: 3}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), "a🐱")
	if err == nil {
		t.Fatal("expected an error when a Unicode character exceeds the token limit")
	}
	if len(chunks) != 0 {
		t.Error("returned a partial document representation")
	}
}

func TestEmbedderRejectsInvalidUTF8(t *testing.T) {
	text := "valid" + string([]byte{0xff})
	embedder := embedding.New(fakeModel{limit: 30})
	if _, err := embedder.EmbedDocument(context.Background(), text); err == nil {
		t.Error("document accepted invalid UTF-8")
	}
	if _, err := embedder.EmbedQuery(context.Background(), text); err == nil {
		t.Error("query accepted invalid UTF-8")
	}
}

func TestEmbedderPreservesReplacementCharacter(t *testing.T) {
	const text = "before � after"
	model := fakeModel{limit: 10}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	assertCompleteDocument(t, model, text, chunks)
}

func TestEmbedQueryRejectsOverLimitInsteadOfTruncating(t *testing.T) {
	model := truncatingModel{limit: 6}
	if _, err := embedding.New(model).EmbedQuery(context.Background(), "long query"); err == nil {
		t.Fatal("over-limit query must fail rather than return a truncated vector")
	}
	got, err := embedding.New(model).EmbedQuery(context.Background(), "safe")
	if err != nil {
		t.Fatal(err)
	}
	want, err := model.Embed(context.Background(), "safe")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v; model error %v", got, want, err)
	}
}

type truncatingModel struct{ limit int }

func (m truncatingModel) TokenLimit() int { return m.limit }

func (m truncatingModel) CountTokens(_ context.Context, text string) (int, error) {
	return utf8.RuneCountInString(text) + 2, nil
}

func (m truncatingModel) Embed(_ context.Context, text string) ([]float32, error) {
	runes := []rune(text)
	if len(runes) > m.limit-2 {
		runes = runes[:m.limit-2]
	}
	vector := make([]float32, len(runes))
	for i, r := range runes {
		vector[i] = float32(r)
	}
	return vector, nil
}

func TestEmbeddingsRetainTheirVectors(t *testing.T) {
	model := &reusingModel{vector: make([]float32, 2)}
	e := embedding.New(model)
	chunks, err := e.EmbedDocument(context.Background(), "abcdefghijklmnopqrstuvwxyz")
	if err != nil {
		t.Fatal(err)
	}
	query, err := e.EmbedQuery(context.Background(), "query")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.EmbedQuery(context.Background(), "other"); err != nil {
		t.Fatal(err)
	}
	for _, chunk := range chunks {
		want := []float32{float32(len(chunk.Text)), float32(chunk.Text[0])}
		if !reflect.DeepEqual(chunk.Vector, want) {
			t.Errorf("chunk %q vector = %v, want %v", chunk.Text, chunk.Vector, want)
		}
	}
	if want := []float32{5, 'q'}; !reflect.DeepEqual(query, want) {
		t.Errorf("query vector = %v, want %v", query, want)
	}
}

type reusingModel struct {
	vector []float32
}

func (*reusingModel) TokenLimit() int { return 10 }

func (*reusingModel) CountTokens(_ context.Context, text string) (int, error) {
	return 2 + utf8.RuneCountInString(text), nil
}

func (m *reusingModel) Embed(_ context.Context, text string) ([]float32, error) {
	m.vector[0] = float32(len(text))
	m.vector[1] = float32(text[0])
	return m.vector, nil
}

func TestEmbedderPreservesErrorsAndCancellation(t *testing.T) {
	tokenErr := errors.New("tokenizer failure")
	embedErr := errors.New("inference failure")
	for _, tt := range []struct {
		name  string
		model embedding.Model
		want  error
	}{
		{name: "tokenizer", model: fakeModel{limit: 12, countErr: tokenErr}, want: tokenErr},
		{name: "inference", model: fakeModel{limit: 12, embedErr: embedErr}, want: embedErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := embedding.New(tt.model)
			if _, err := e.EmbedDocument(context.Background(), "message"); !errors.Is(err, tt.want) {
				t.Errorf("document error = %v, want %v", err, tt.want)
			}
			if _, err := e.EmbedQuery(context.Background(), "query"); !errors.Is(err, tt.want) {
				t.Errorf("query error = %v, want %v", err, tt.want)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e := embedding.New(fakeModel{limit: 12})
	if _, err := e.EmbedDocument(ctx, "message"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled document error = %v", err)
	}
	if _, err := e.EmbedQuery(ctx, "query"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled query error = %v", err)
	}
}

func TestEmbedDocumentReturnsNoPartialResultsAfterModelError(t *testing.T) {
	inferenceErr := errors.New("later chunk failed")
	model := fakeModel{limit: 12, embedErr: inferenceErr, embedErrOn: "🟥"}
	chunks, err := embedding.New(model).EmbedDocument(context.Background(), "ABCDEFGHIJKLMNOPQRSTUVWXYZ🟥")
	if !errors.Is(err, inferenceErr) {
		t.Fatalf("error = %v, want %v", err, inferenceErr)
	}
	if len(chunks) != 0 {
		t.Error("returned a partial document representation")
	}
}

func TestEmbedDocumentEmptyTextHasNoChunks(t *testing.T) {
	chunks, err := embedding.New(fakeModel{limit: 12}).EmbedDocument(context.Background(), "")
	if err != nil || len(chunks) != 0 {
		t.Fatalf("empty document produced %v, error %v", chunks, err)
	}
}

func BenchmarkEmbedDocumentUnmergeableOverlap(b *testing.B) {
	text := strings.Repeat("a", 8190) + "🧭"
	e := embedding.New(compressedRunModel{})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := e.EmbedDocument(context.Background(), text); err != nil {
			b.Fatal(err)
		}
	}
}

type compressedRunModel struct{}

func (compressedRunModel) TokenLimit() int { return 5 }

func (compressedRunModel) CountTokens(_ context.Context, text string) (int, error) {
	count := 2
	hasRun := false
	for _, r := range text {
		switch r {
		case 'a':
			hasRun = true
		case '🧭':
			count += 3
		}
	}
	if hasRun {
		count++
	}
	return count, nil
}

func (m compressedRunModel) Embed(ctx context.Context, text string) ([]float32, error) {
	count, _ := m.CountTokens(ctx, text)
	if count > m.TokenLimit() {
		return nil, errFakeTokenLimit
	}
	return []float32{float32(count)}, nil
}
