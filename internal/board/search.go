package board

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"turnpost/internal/embedding"
)

const vectorDimensions = 384

type encodedChunk struct {
	text   string
	vector []byte
}

func encodeVector(vector []float32) ([]byte, error) {
	if len(vector) != vectorDimensions {
		return nil, fmt.Errorf("embedding has %d dimensions, want %d", len(vector), vectorDimensions)
	}
	encoded := make([]byte, vectorDimensions*4)
	var squaredNorm float64
	for i, value := range vector {
		v := float64(value)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errors.New("embedding contains a non-finite value")
		}
		squaredNorm += v * v
		binary.LittleEndian.PutUint32(encoded[i*4:], math.Float32bits(value))
	}
	if squaredNorm == 0 {
		return nil, errors.New("embedding has zero norm")
	}
	return encoded, nil
}

func embedDocument(ctx context.Context, embedder embedding.Embedder, body string) ([]encodedChunk, error) {
	chunks, err := embedder.EmbedDocument(ctx, body)
	if err != nil {
		return nil, err
	}
	if len(chunks) == 0 {
		return nil, errors.New("embedding returned no chunks")
	}
	encoded := make([]encodedChunk, len(chunks))
	for i, chunk := range chunks {
		if chunk.Text == "" || !utf8.ValidString(chunk.Text) {
			return nil, fmt.Errorf("chunk %d has empty or invalid text", i)
		}
		vector, err := encodeVector(chunk.Vector)
		if err != nil {
			return nil, fmt.Errorf("chunk %d: %w", i, err)
		}
		encoded[i] = encodedChunk{text: chunk.Text, vector: vector}
	}
	return encoded, nil
}

func indexMessage(ctx context.Context, conn sqlRunner, id, body string, chunks []encodedChunk) error {
	if _, err := conn.ExecContext(ctx, "INSERT INTO board_message_fts(message_id, body) VALUES (?, ?)", id, body); err != nil {
		return fmt.Errorf("index message text: %w", err)
	}
	for i, chunk := range chunks {
		if _, err := conn.ExecContext(ctx, `INSERT INTO board_message_chunks(message_id, chunk_index, chunk_text, vector)
			VALUES (?, ?, ?, ?)`, id, i, chunk.text, chunk.vector); err != nil {
			return fmt.Errorf("index message chunk: %w", err)
		}
	}
	return nil
}

func cosine(query []float32, queryNorm float64, encoded []byte) (float64, error) {
	if len(encoded) != vectorDimensions*4 {
		return 0, errors.New("stored embedding has invalid length")
	}
	var dot, squaredNorm float64
	for i, q := range query {
		value := float64(math.Float32frombits(binary.LittleEndian.Uint32(encoded[i*4:])))
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, errors.New("stored embedding contains a non-finite value")
		}
		dot += float64(q) * value
		squaredNorm += value * value
	}
	if squaredNorm == 0 {
		return 0, errors.New("stored embedding has zero norm")
	}
	return dot / (queryNorm * math.Sqrt(squaredNorm)), nil
}

func lexicalExpression(query string) string {
	var words []string
	var word strings.Builder
	seen := make(map[string]bool)
	flush := func() {
		if word.Len() == 0 {
			return
		}
		text := word.String()
		word.Reset()
		key := strings.ToLower(text)
		if !seen[key] {
			seen[key] = true
			words = append(words, `"`+text+`"`)
		}
	}
	for _, r := range query {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Co, r) || (word.Len() > 0 && unicode.IsMark(r)) {
			word.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return strings.Join(words, " OR ")
}

const snippetUnits = 300

func snippet(body string) string {
	body = strings.ToValidUTF8(body, "�")
	units := 0
	for i, r := range body {
		width := 1
		if r > 0xffff {
			width = 2
		}
		if units+width > snippetUnits {
			return body[:i]
		}
		units += width
	}
	return body
}

type rankedMessage struct {
	id         string
	similarity float64
	score      float64
}

func (b *sqliteBoard) SearchMessages(ctx context.Context, input SearchMessagesInput) (SearchMessagesResult, error) {
	if err := validLimit(input.Limit); err != nil {
		return SearchMessagesResult{}, err
	}
	query, err := b.embedder.EmbedQuery(ctx, input.Query)
	if err != nil {
		return SearchMessagesResult{}, err
	}
	if _, err := encodeVector(query); err != nil {
		return SearchMessagesResult{}, fmt.Errorf("query embedding: %w", err)
	}
	var querySquaredNorm float64
	for _, value := range query {
		querySquaredNorm += float64(value) * float64(value)
	}
	queryNorm := math.Sqrt(querySquaredNorm)
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return SearchMessagesResult{}, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT m.id, c.vector
		FROM messages m JOIN threads t ON t.number = m.thread_number
		LEFT JOIN board_message_chunks c ON c.message_id = m.id
		ORDER BY m.thread_number, m.position, c.chunk_index`)
	if err != nil {
		return SearchMessagesResult{}, err
	}
	messages := make(map[string]*rankedMessage)
	for rows.Next() {
		var id string
		var vector []byte
		if err := rows.Scan(&id, &vector); err != nil {
			rows.Close()
			return SearchMessagesResult{}, err
		}
		similarity, err := cosine(query, queryNorm, vector)
		if err != nil {
			rows.Close()
			return SearchMessagesResult{}, fmt.Errorf("message %s: %w", id, err)
		}
		message, exists := messages[id]
		if !exists {
			messages[id] = &rankedMessage{id: id, similarity: similarity}
		} else if similarity > message.similarity {
			message.similarity = similarity
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return SearchMessagesResult{}, err
	}
	if err := rows.Close(); err != nil {
		return SearchMessagesResult{}, err
	}
	semantic := make([]*rankedMessage, 0, len(messages))
	for _, message := range messages {
		semantic = append(semantic, message)
	}
	sort.Slice(semantic, func(i, j int) bool {
		if semantic[i].similarity != semantic[j].similarity {
			return semantic[i].similarity > semantic[j].similarity
		}
		return semantic[i].id < semantic[j].id
	})
	for i, message := range semantic {
		message.score = 1 / (60.0 + float64(i+1))
	}
	if expression := lexicalExpression(input.Query); expression != "" {
		rows, err := tx.QueryContext(ctx, `SELECT message_id FROM board_message_fts
			WHERE board_message_fts MATCH ? ORDER BY bm25(board_message_fts), message_id`, expression)
		if err != nil {
			return SearchMessagesResult{}, err
		}
		defer rows.Close()
		for rank := 1; rows.Next(); rank++ {
			var id string
			if err := rows.Scan(&id); err != nil {
				return SearchMessagesResult{}, err
			}
			message, exists := messages[id]
			if !exists {
				return SearchMessagesResult{}, fmt.Errorf("search index references unknown message %s", id)
			}
			message.score += 1 / (60.0 + float64(rank))
		}
		if err := rows.Err(); err != nil {
			return SearchMessagesResult{}, err
		}
		if err := rows.Close(); err != nil {
			return SearchMessagesResult{}, err
		}
	}
	sort.Slice(semantic, func(i, j int) bool {
		if semantic[i].score != semantic[j].score {
			return semantic[i].score > semantic[j].score
		}
		return semantic[i].id < semantic[j].id
	})
	if len(semantic) > input.Limit {
		semantic = semantic[:input.Limit]
	}
	return loadSearchHits(ctx, tx, semantic)
}

func loadSearchHits(ctx context.Context, conn sqlRunner, ranked []*rankedMessage) (SearchMessagesResult, error) {
	result := SearchMessagesResult{Messages: make([]SearchHit, len(ranked))}
	if len(ranked) == 0 {
		return result, nil
	}
	positions := make(map[string]int, len(ranked))
	args := make([]any, len(ranked))
	for i, message := range ranked {
		positions[message.id] = i
		args[i] = message.id
	}
	placeholders := strings.Repeat("?,", len(ranked)-1) + "?"
	rows, err := conn.QueryContext(ctx, `SELECT t.id, t.name, m.id, m.agent_id, m.created_at, m.body
		FROM messages m JOIN threads t ON t.number = m.thread_number
		WHERE m.id IN (`+placeholders+`)`, args...)
	if err != nil {
		return SearchMessagesResult{}, err
	}
	defer rows.Close()
	found := 0
	for rows.Next() {
		var hit SearchHit
		var body string
		if err := rows.Scan(&hit.ThreadID, &hit.ThreadName, &hit.MessageID, &hit.AgentID, &hit.CreatedAt, &body); err != nil {
			return SearchMessagesResult{}, err
		}
		position, exists := positions[hit.MessageID]
		if !exists {
			return SearchMessagesResult{}, fmt.Errorf("unexpected ranked message %s", hit.MessageID)
		}
		hit.Snippet = strings.Clone(snippet(body))
		result.Messages[position] = hit
		found++
	}
	if err := rows.Err(); err != nil {
		return SearchMessagesResult{}, err
	}
	if found != len(ranked) {
		return SearchMessagesResult{}, errors.New("ranked message missing from search snapshot")
	}
	return result, nil
}
