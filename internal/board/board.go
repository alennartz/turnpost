package board

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

func validLimit(limit int) error {
	if limit < 1 || limit > 50 {
		return errors.New("limit must be between 1 and 50")
	}
	return nil
}

func newID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

func threadNumber(ctx context.Context, conn sqlRunner, id string) (int64, error) {
	var number int64
	err := conn.QueryRowContext(ctx, "SELECT number FROM threads WHERE id = ?", strings.ToLower(id)).Scan(&number)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrThreadNotFound
	}
	return number, err
}

func messagePosition(ctx context.Context, conn sqlRunner, thread int64, id string) (int64, error) {
	var position int64
	err := conn.QueryRowContext(ctx, "SELECT position FROM messages WHERE thread_number = ? AND id = ?", thread, strings.ToLower(id)).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrMessageNotInThread
	}
	return position, err
}

func (b *sqliteBoard) CreateThread(ctx context.Context, input CreateThreadInput) (CreateThreadResult, error) {
	chunks, err := embedDocument(ctx, b.embedder, input.Body)
	if err != nil {
		return CreateThreadResult{}, err
	}
	threadID, err := newID()
	if err != nil {
		return CreateThreadResult{}, err
	}
	messageID, err := newID()
	if err != nil {
		return CreateThreadResult{}, err
	}
	createdAt := time.Now().UTC().Format(time.RFC3339Nano)
	err = writeTransaction(ctx, b.db, func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `INSERT INTO threads(id, name, created_by, created_at) VALUES (?, ?, ?, ?)`, threadID, input.Name, input.AgentID, createdAt)
		if err != nil {
			return err
		}
		number, err := result.LastInsertId()
		if err != nil {
			return err
		}
		return insertMessage(ctx, conn, number, 1, messageID, input.AgentID, createdAt, input.Body, chunks)
	})
	if err != nil {
		return CreateThreadResult{}, err
	}
	return CreateThreadResult{ThreadID: threadID, MessageID: messageID}, nil
}

func (b *sqliteBoard) FindThreads(ctx context.Context, input FindThreadsInput) (FindThreadsResult, error) {
	if err := validLimit(input.Limit); err != nil {
		return FindThreadsResult{}, err
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return FindThreadsResult{}, err
	}
	defer tx.Rollback()
	var before int64
	if input.BeforeThreadID != "" {
		before, err = threadNumber(ctx, tx, input.BeforeThreadID)
		if err != nil {
			return FindThreadsResult{}, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id, t.name, t.created_by, t.created_at,
		coalesce((SELECT m.position FROM messages m WHERE m.thread_number = t.number
			ORDER BY m.position DESC LIMIT 1), 0)
		FROM threads t
		WHERE (? = '' OR t.number < ?) AND instr(lower(t.name), lower(?)) > 0
		ORDER BY t.number DESC LIMIT ?`, input.BeforeThreadID, before, input.Query, input.Limit+1)
	if err != nil {
		return FindThreadsResult{}, err
	}
	defer rows.Close()
	result := FindThreadsResult{Threads: make([]Thread, 0, input.Limit)}
	for rows.Next() {
		var thread Thread
		if err := rows.Scan(&thread.ID, &thread.Name, &thread.CreatedBy, &thread.CreatedAt, &thread.MessageCount); err != nil {
			return FindThreadsResult{}, err
		}
		result.Threads = append(result.Threads, thread)
	}
	if err := rows.Err(); err != nil {
		return FindThreadsResult{}, err
	}
	if len(result.Threads) > input.Limit {
		result.Threads = result.Threads[:input.Limit]
		result.NextBeforeThreadID = result.Threads[len(result.Threads)-1].ID
	}
	return result, nil
}

func (b *sqliteBoard) ReadMessages(ctx context.Context, input ReadMessagesInput) (ReadMessagesResult, error) {
	if err := validLimit(input.Limit); err != nil {
		return ReadMessagesResult{}, err
	}
	if input.Offset != 0 && input.AnchorMessageID == "" {
		return ReadMessagesResult{}, errors.New("offset requires an anchor")
	}
	for {
		result, err := b.readMessagePage(ctx, input)
		if err != nil || input.Offset <= 0 || len(result.Messages) > 0 {
			return result, err
		}
		select {
		case <-ctx.Done():
			return ReadMessagesResult{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (b *sqliteBoard) readMessagePage(ctx context.Context, input ReadMessagesInput) (ReadMessagesResult, error) {
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return ReadMessagesResult{}, err
	}
	defer tx.Rollback()
	thread, err := threadNumber(ctx, tx, input.ThreadID)
	if err != nil {
		return ReadMessagesResult{}, err
	}
	var rows *sql.Rows
	if input.AnchorMessageID != "" {
		var position int64
		position, err = messagePosition(ctx, tx, thread, input.AnchorMessageID)
		if err != nil {
			return ReadMessagesResult{}, err
		}
		start, offset := position, int64(input.Offset)
		if offset < 0 {
			var index int64
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE thread_number = ? AND position < ?`, thread, position).Scan(&index); err != nil {
				return ReadMessagesResult{}, err
			}
			start, offset = math.MinInt64, max(0, index+offset)
		}
		rows, err = tx.QueryContext(ctx, `SELECT id, agent_id, created_at, body FROM messages
			WHERE thread_number = ? AND position >= ? ORDER BY position LIMIT ? OFFSET ?`, thread, start, input.Limit+1, offset)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT id, agent_id, created_at, body FROM messages
			WHERE thread_number = ? ORDER BY position DESC LIMIT ?`, thread, input.Limit)
	}
	if err != nil {
		return ReadMessagesResult{}, err
	}
	messages, err := scanMessages(rows)
	if err != nil {
		return ReadMessagesResult{}, err
	}
	result := ReadMessagesResult{Messages: messages}
	if input.AnchorMessageID == "" {
		slices.Reverse(result.Messages)
	} else if len(result.Messages) > input.Limit {
		result.Messages = result.Messages[:input.Limit]
		result.HasMore = true
	}
	return result, nil
}

func scanMessages(rows *sql.Rows) ([]Message, error) {
	defer rows.Close()
	messages := []Message{}
	for rows.Next() {
		var message Message
		if err := rows.Scan(&message.ID, &message.AgentID, &message.CreatedAt, &message.Body); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}

func (b *sqliteBoard) PostMessage(ctx context.Context, input PostMessageInput) (PostMessageResult, error) {
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return PostMessageResult{}, err
	}
	_, _, err = validatePost(ctx, tx, input)
	rollbackErr := tx.Rollback()
	if err != nil {
		return PostMessageResult{}, err
	}
	if rollbackErr != nil {
		return PostMessageResult{}, rollbackErr
	}
	chunks, err := embedDocument(ctx, b.embedder, input.Body)
	if err != nil {
		return PostMessageResult{}, err
	}
	messageID, err := newID()
	if err != nil {
		return PostMessageResult{}, err
	}
	err = writeTransaction(ctx, b.db, func(conn *sql.Conn) error {
		thread, head, err := validatePost(ctx, conn, input)
		if err != nil {
			return err
		}
		return insertMessage(ctx, conn, thread, head+1, messageID, input.AgentID, time.Now().UTC().Format(time.RFC3339Nano), input.Body, chunks)
	})
	if err != nil {
		return PostMessageResult{}, err
	}
	return PostMessageResult{MessageID: messageID}, nil
}

func validatePost(ctx context.Context, conn sqlRunner, input PostMessageInput) (int64, int64, error) {
	thread, err := threadNumber(ctx, conn, input.ThreadID)
	if err != nil {
		return 0, 0, err
	}
	previous, err := messagePosition(ctx, conn, thread, input.PreviousMessageID)
	if err != nil {
		return 0, 0, err
	}
	var head int64
	if err := conn.QueryRowContext(ctx, `SELECT position FROM messages WHERE thread_number = ? ORDER BY position DESC LIMIT 1`, thread).Scan(&head); err != nil {
		return 0, 0, err
	}
	if previous != head {
		return 0, 0, ErrThreadAdvanced
	}
	if head == math.MaxInt64 {
		return 0, 0, errors.New("message position exhausted")
	}
	return thread, head, nil
}

func insertMessage(ctx context.Context, conn sqlRunner, thread, position int64, id, agentID, createdAt, body string, chunks []encodedChunk) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO messages(thread_number, position, id, agent_id, created_at, body)
		VALUES (?, ?, ?, ?, ?, ?)`, thread, position, id, agentID, createdAt, body)
	if err != nil {
		return fmt.Errorf("insert message: %w", err)
	}
	return indexMessage(ctx, conn, id, body, chunks)
}
