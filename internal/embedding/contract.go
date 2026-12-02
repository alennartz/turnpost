package embedding

import "context"

type Chunk struct {
	Text   string
	Vector []float32
}

type Embedder interface {
	EmbedDocument(ctx context.Context, text string) ([]Chunk, error)
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
}

type Model interface {
	// TokenLimit is the maximum encoding length, including special tokens.
	TokenLimit() int
	// CountTokens counts the full encoding used by Embed, including special
	// tokens. It accepts empty text and honors cancellation while waiting.
	CountTokens(ctx context.Context, text string) (int, error)
	// Embed embeds the complete input and rejects encodings over TokenLimit.
	Embed(ctx context.Context, text string) ([]float32, error)
}
