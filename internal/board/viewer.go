package board

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// ViewerReader reads pages without changing the board or using the embedder.
// Each page uses one snapshot. Empty cursors select the newest page.
type ViewerReader interface {
	// ListActiveThreads finds names by literal substring, ignoring ASCII case.
	// Threads descend by latest message time, then latest message ID.
	// The exclusive cursor identifies the last returned latest message.
	ListActiveThreads(ctx context.Context, query, before string, limit int) (ActiveThreadsPage, error)
	// ViewThread returns messages in append order, before an exclusive message ID.
	ViewThread(ctx context.Context, threadID, before string, limit int) (ThreadPage, error)
}

// ActiveThread includes a latest message preview of at most 300 UTF-16 units.
type ActiveThread struct {
	Thread
	LatestMessage Message `json:"latest_message"`
}

type ActiveThreadsPage struct {
	Threads    []ActiveThread `json:"threads"`
	NextBefore string         `json:"next_before,omitempty"`
}

type ThreadPage struct {
	Thread     Thread    `json:"thread"`
	Messages   []Message `json:"messages"`
	NextBefore string    `json:"next_before,omitempty"`
}

// Compare UTC timestamps at full precision, including legacy millisecond timestamps.
const activityTime = `(substr(m.created_at, 1, 19) || rtrim(substr(m.created_at, 20), '.0Z'))`

func (b *sqliteBoard) ListActiveThreads(ctx context.Context, query, before string, limit int) (ActiveThreadsPage, error) {
	if err := validLimit(limit); err != nil {
		return ActiveThreadsPage{}, err
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return ActiveThreadsPage{}, err
	}
	defer tx.Rollback()
	before = strings.ToLower(before)
	var cutoff string
	if before != "" {
		err := tx.QueryRowContext(ctx, `SELECT `+activityTime+` FROM messages m WHERE m.id = ?`, before).Scan(&cutoff)
		if errors.Is(err, sql.ErrNoRows) {
			return ActiveThreadsPage{}, ErrThreadNotFound
		}
		if err != nil {
			return ActiveThreadsPage{}, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id, t.name, t.created_by, t.created_at, m.position,
		m.id, m.agent_id, m.created_at, substr(CAST(m.body AS BLOB), 1, ?)
		FROM threads t JOIN messages m ON m.id = (
			SELECT id FROM messages WHERE thread_number = t.number ORDER BY position DESC LIMIT 1
		)
		WHERE instr(lower(t.name), lower(?)) > 0 AND (? = '' OR (`+activityTime+`, m.id) < (?, ?))
		ORDER BY `+activityTime+` DESC, m.id DESC LIMIT ?`, snippetUnits*utf8.UTFMax, query, before, cutoff, before, limit+1)
	if err != nil {
		return ActiveThreadsPage{}, err
	}
	defer rows.Close()
	page := ActiveThreadsPage{Threads: []ActiveThread{}}
	for rows.Next() {
		if len(page.Threads) == limit {
			page.NextBefore = page.Threads[limit-1].LatestMessage.ID
			break
		}
		var t ActiveThread
		m := &t.LatestMessage
		if err := rows.Scan(&t.ID, &t.Name, &t.CreatedBy, &t.CreatedAt, &t.MessageCount, &m.ID, &m.AgentID, &m.CreatedAt, &m.Body); err != nil {
			return ActiveThreadsPage{}, err
		}
		m.Body = snippet(m.Body)
		page.Threads = append(page.Threads, t)
	}
	return page, rows.Err()
}

func (b *sqliteBoard) ViewThread(ctx context.Context, threadID, before string, limit int) (ThreadPage, error) {
	if err := validLimit(limit); err != nil {
		return ThreadPage{}, err
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return ThreadPage{}, err
	}
	defer tx.Rollback()
	var number int64
	var t Thread
	err = tx.QueryRowContext(ctx, `SELECT number, id, name, created_by, created_at,
		(SELECT max(position) FROM messages WHERE thread_number = threads.number)
		FROM threads WHERE id = ?`, strings.ToLower(threadID)).Scan(&number, &t.ID, &t.Name, &t.CreatedBy, &t.CreatedAt, &t.MessageCount)
	if errors.Is(err, sql.ErrNoRows) {
		return ThreadPage{}, ErrThreadNotFound
	}
	if err != nil {
		return ThreadPage{}, err
	}
	end := int64(t.MessageCount)
	if before != "" {
		position, err := messagePosition(ctx, tx, number, before)
		if err != nil {
			return ThreadPage{}, err
		}
		end = position - 1
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, agent_id, created_at, body FROM messages
		WHERE thread_number = ? AND position <= ? ORDER BY position DESC LIMIT ?`, number, end, limit+1)
	if err != nil {
		return ThreadPage{}, err
	}
	messages, err := scanMessages(rows)
	if err != nil {
		return ThreadPage{}, err
	}
	page := ThreadPage{Thread: t, Messages: messages}
	if len(messages) > limit {
		page.Messages = messages[:limit]
		page.NextBefore = page.Messages[limit-1].ID
	}
	slices.Reverse(page.Messages)
	return page, nil
}
