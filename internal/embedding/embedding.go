package embedding

import (
	"context"
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"
)

type embedder struct {
	model Model
}

var errNoFittingChunk = errors.New("no remaining document text fits within the embedding token limit")

// New creates an embedder that uses model for both documents and queries.
func New(model Model) Embedder {
	return &embedder{model: model}
}

func (e *embedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	limit, err := e.tokenLimit(ctx)
	if err != nil {
		return nil, err
	}
	if !utf8.ValidString(text) {
		return nil, errors.New("embedding query is not valid UTF-8")
	}
	count, err := countTokens(ctx, e.model, text)
	if err != nil {
		return nil, err
	}
	if count > limit {
		return nil, fmt.Errorf("embedding query uses %d tokens, exceeding the limit of %d", count, limit)
	}
	return embed(ctx, e.model, text)
}

func (e *embedder) EmbedDocument(ctx context.Context, text string) ([]Chunk, error) {
	limit, err := e.tokenLimit(ctx)
	if err != nil {
		return nil, err
	}
	indexed, err := indexText(ctx, text)
	if err != nil {
		return nil, err
	}
	if len(indexed.offsets) == 1 {
		return []Chunk{}, nil
	}

	c := chunker{ctx: ctx, model: e.model, text: indexed, limit: limit}
	// Small inputs can be checked directly without searching for a boundary.
	if len(text) <= limit {
		count, err := c.count(0, len(indexed.offsets)-1)
		if err != nil {
			return nil, err
		}
		if count <= limit {
			vector, err := embed(ctx, e.model, text)
			if err != nil {
				return nil, err
			}
			return []Chunk{{Text: text, Vector: vector}}, nil
		}
	}

	c.special, err = countTokens(ctx, e.model, "")
	if err != nil {
		return nil, err
	}
	if c.special > limit {
		return nil, fmt.Errorf("embedding special tokens use %d tokens, exceeding the limit of %d", c.special, limit)
	}

	var chunks []Chunk
	start, previousEnd := 0, 0
	for previousEnd < len(indexed.offsets)-1 {
		previousStart := start
		start, err = c.fitOverlap(previousStart, previousEnd)
		if err != nil {
			return nil, err
		}
		end, err := c.furthestEnd(start, previousEnd+1)
		if errors.Is(err, errNoFittingChunk) && start < previousEnd {
			start = previousEnd
			end, err = c.furthestEnd(start, previousEnd+1)
		}
		if err != nil {
			return nil, err
		}
		if previousEnd > 0 && start == previousEnd && end > previousEnd+1 {
			start, err = c.findOverlap(previousStart, previousEnd, end)
			if err != nil {
				return nil, err
			}
			if start < previousEnd {
				end, err = c.furthestEnd(start, previousEnd+1)
				if err != nil {
					return nil, err
				}
			}
		}
		if end < len(indexed.offsets)-1 {
			end, err = c.preferredEnd(start, previousEnd+1, end)
			if err != nil {
				return nil, err
			}
		}
		chunkText := c.slice(start, end)
		vector, err := embed(ctx, e.model, chunkText)
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, Chunk{Text: chunkText, Vector: vector})
		previousEnd = end
	}
	return chunks, nil
}

func (e *embedder) tokenLimit(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if e.model == nil {
		return 0, errors.New("embedding model is nil")
	}
	limit := e.model.TokenLimit()
	if limit <= 0 {
		return 0, fmt.Errorf("invalid embedding token limit %d", limit)
	}
	return limit, nil
}

func countTokens(ctx context.Context, model Model, text string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	count, err := model.CountTokens(ctx, text)
	if err != nil {
		return 0, fmt.Errorf("count embedding tokens: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if count < 0 {
		return 0, fmt.Errorf("invalid embedding token count %d", count)
	}
	return count, nil
}

func embed(ctx context.Context, model Model, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	vector, err := model.Embed(ctx, text)
	if err != nil {
		return nil, fmt.Errorf("embed text: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return append([]float32(nil), vector...), nil
}

type boundary uint8

const (
	noBoundary boundary = iota
	whitespaceBoundary
	sentenceBoundary
	paragraphBoundary
)

type indexedText struct {
	text       string
	offsets    []int
	boundaries []boundary
}

func indexText(ctx context.Context, text string) (indexedText, error) {
	indexed := indexedText{text: text, offsets: []int{0}, boundaries: []boundary{noBoundary}}
	var previous rune
	lineBreaks := 0
	for offset := 0; offset < len(text); {
		if len(indexed.offsets)%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return indexedText{}, err
			}
		}
		r, size := utf8.DecodeRuneInString(text[offset:])
		if r == utf8.RuneError && size == 1 {
			return indexedText{}, errors.New("embedding document is not valid UTF-8")
		}

		kind := noBoundary
		if unicode.IsSpace(r) {
			kind = whitespaceBoundary
			if isSentenceEnd(previous) {
				indexed.boundaries[len(indexed.boundaries)-1] = sentenceBoundary
			}
			if isLineBreak(r) && !(r == '\n' && previous == '\r') {
				lineBreaks++
			}
			if lineBreaks >= 2 || r == '\u2029' {
				kind = paragraphBoundary
			}
		} else {
			lineBreaks = 0
			if r == '。' || r == '！' || r == '？' {
				kind = sentenceBoundary
			}
		}
		offset += size
		indexed.offsets = append(indexed.offsets, offset)
		indexed.boundaries = append(indexed.boundaries, kind)
		previous = r
	}
	return indexed, nil
}

func isSentenceEnd(r rune) bool {
	switch r {
	case '.', '!', '?', '。', '！', '？':
		return true
	default:
		return false
	}
}

func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\u0085', '\u2028', '\u2029':
		return true
	default:
		return false
	}
}

type chunker struct {
	ctx     context.Context
	model   Model
	text    indexedText
	limit   int
	special int
}

func (c chunker) slice(start, end int) string {
	return c.text.text[c.text.offsets[start]:c.text.offsets[end]]
}

func (c chunker) count(start, end int) (int, error) {
	return countTokens(c.ctx, c.model, c.slice(start, end))
}

// fitOverlap chooses a suffix of the previous chunk, then shortens it if the
// suffix would leave no room for the next Unicode character.
func (c chunker) fitOverlap(previousStart, previousEnd int) (int, error) {
	if previousEnd == 0 {
		return 0, nil
	}
	start, err := c.overlapStart(previousStart, previousEnd)
	if err != nil {
		return 0, err
	}
	count, err := c.count(start, previousEnd+1)
	if err != nil {
		return 0, err
	}
	if count <= c.limit {
		if start == previousEnd {
			return c.findOverlap(previousStart, previousEnd, previousEnd+1)
		}
		return start, nil
	}
	count, err = c.count(previousEnd, previousEnd+1)
	if err != nil {
		return 0, err
	}
	if count > c.limit {
		return start, nil
	}

	invalid, valid := start, previousEnd
	for valid-invalid > 1 {
		mid := invalid + (valid-invalid)/2
		overlapTokens, err := c.count(mid, previousEnd)
		if err != nil {
			return 0, err
		}
		count, err := c.count(mid, previousEnd+1)
		if err != nil {
			return 0, err
		}
		if overlapTokens-c.special <= c.limit/5 && count <= c.limit {
			valid = mid
		} else {
			invalid = mid
		}
	}
	if valid == previousEnd {
		return c.findOverlap(previousStart, previousEnd, previousEnd+1)
	}
	return valid, nil
}

func (c chunker) findOverlap(previousStart, previousEnd, freshEnd int) (int, error) {
	for start := previousEnd - 1; start >= previousStart; start-- {
		count, err := c.count(start, previousEnd)
		if err != nil {
			return 0, err
		}
		if count-c.special > c.limit/5 {
			continue
		}
		count, err = c.count(start, freshEnd)
		if err != nil {
			return 0, err
		}
		if count <= c.limit {
			return start, nil
		}
	}
	return previousEnd, nil
}

func (c chunker) overlapStart(previousStart, previousEnd int) (int, error) {
	budget := c.limit / 5
	valid := previousEnd
	for step := 1; ; {
		candidate := previousStart
		if step < previousEnd-previousStart {
			candidate = previousEnd - step
		}
		count, err := c.count(candidate, previousEnd)
		if err != nil {
			return 0, err
		}
		if count-c.special > budget {
			invalid := candidate
			for valid-invalid > 1 {
				mid := invalid + (valid-invalid)/2
				count, err := c.count(mid, previousEnd)
				if err != nil {
					return 0, err
				}
				if count-c.special <= budget {
					valid = mid
				} else {
					invalid = mid
				}
			}
			return valid, nil
		}
		valid = candidate
		if candidate == previousStart {
			return valid, nil
		}
		if step > (previousEnd-previousStart)/2 {
			step = previousEnd - previousStart
		} else {
			step *= 2
		}
	}
}

func (c chunker) furthestEnd(start, minimumEnd int) (int, error) {
	last := len(c.text.offsets) - 1
	valid := minimumEnd
	for ; valid <= last; valid++ {
		count, err := c.count(start, valid)
		if err != nil {
			return 0, err
		}
		if count <= c.limit {
			break
		}
	}
	if valid > last {
		return 0, errNoFittingChunk
	}
	for step := 1; valid < last; {
		candidate := last
		if step < last-valid {
			candidate = valid + step
		}
		count, err := c.count(start, candidate)
		if err != nil {
			return 0, err
		}
		if count > c.limit {
			invalid := candidate
			for invalid-valid > 1 {
				mid := valid + (invalid-valid)/2
				count, err := c.count(start, mid)
				if err != nil {
					return 0, err
				}
				if count <= c.limit {
					valid = mid
				} else {
					invalid = mid
				}
			}
			return valid, nil
		}
		valid = candidate
		if step > (last-valid)/2 {
			step = last - valid
		} else {
			step *= 2
		}
	}
	return valid, nil
}

func (c chunker) preferredEnd(start, minimumEnd, maximumEnd int) (int, error) {
	var candidates [4]int
	for end := maximumEnd; end >= minimumEnd; end-- {
		kind := c.text.boundaries[end]
		if kind != noBoundary && candidates[kind] == 0 {
			candidates[kind] = end
		}
	}
	// Keep most of the content budget even when an earlier boundary is available.
	contentBudget := c.limit - c.special
	minimumTokens := c.special + contentBudget - contentBudget/5
	for kind := paragraphBoundary; kind >= whitespaceBoundary; kind-- {
		end := candidates[kind]
		if end == 0 {
			continue
		}
		count, err := c.count(start, end)
		if err != nil {
			return 0, err
		}
		if count <= c.limit && count >= minimumTokens {
			return end, nil
		}
	}
	return maximumEnd, nil
}
