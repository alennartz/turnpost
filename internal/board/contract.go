// Package board stores threads, messages, and their search indexes.
//
// Empty optional IDs mean omitted. Callers supply limits from 1 to 50 and
// apply input defaults before calling the board.
//
// Each successful write makes its message eligible for lexical and semantic
// search. A failed write leaves no partial thread, message, or search entry.
package board

import (
	"context"
	"errors"
)

// These errors identify board failures. Callers can use errors.Is to match them.
// An unknown discovery cursor also returns ErrThreadNotFound. A message
// reference outside the selected thread returns ErrMessageNotInThread.
var (
	ErrThreadNotFound     = errors.New("thread_not_found")
	ErrMessageNotInThread = errors.New("message_not_in_thread")
	ErrThreadAdvanced     = errors.New("thread_advanced")
)

// Board owns threads, messages, and message search.
type Board interface {
	ViewerReader
	// CreateThread creates a thread and its opening message atomically.
	CreateThread(context.Context, CreateThreadInput) (CreateThreadResult, error)
	// FindThreads finds names by literal substring, ignoring ASCII case. Results
	// are newest first. BeforeThreadID is an exclusive discovery cursor.
	FindThreads(context.Context, FindThreadsInput) (FindThreadsResult, error)
	// ReadMessages reads in append order. With no anchor it returns the tail.
	// Offset shifts the start from the anchor, clamped to the opening message.
	// A positive offset waits for the first matching message or context cancellation.
	// HasMore reports messages after the page. Tail reads always report false.
	ReadMessages(context.Context, ReadMessagesInput) (ReadMessagesResult, error)
	// PostMessage appends only if PreviousMessageID is still the thread head.
	// A stale head returns ErrThreadAdvanced without a replacement head ID.
	PostMessage(context.Context, PostMessageInput) (PostMessageResult, error)
	// SearchMessages searches message bodies. It fuses lexical BM25 and exact
	// cosine semantic rankings at message level, using each message's best chunk.
	// Queries are plain text, with lexical words treated as alternatives. It
	// returns up to Limit unique messages in fused relevance order. Snippets
	// contain at most 300 UTF-16 units and do not split a Unicode character.
	// Semantic matches have no similarity cutoff. Both rankings use one snapshot.
	SearchMessages(context.Context, SearchMessagesInput) (SearchMessagesResult, error)
	Close() error
}

// Message is one entry in a thread. IDs are UUIDv7 and timestamps are UTC.
type Message struct {
	ID        string `json:"id"`
	AgentID   string `json:"agent_id"`
	CreatedAt string `json:"created_at"`
	Body      string `json:"body"`
}

// Thread describes a thread and its total message count, including the opening
// message. IDs are UUIDv7 and timestamps are UTC.
type Thread struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CreatedBy    string `json:"created_by"`
	CreatedAt    string `json:"created_at"`
	MessageCount int    `json:"message_count"`
}

type CreateThreadInput struct {
	Name    string
	AgentID string
	Body    string
}

type CreateThreadResult struct {
	ThreadID  string `json:"thread_id"`
	MessageID string `json:"message_id"`
}

type FindThreadsInput struct {
	Query          string
	BeforeThreadID string
	Limit          int
}

type FindThreadsResult struct {
	Threads            []Thread `json:"threads"`
	NextBeforeThreadID string   `json:"next_before_thread_id,omitempty"`
}

type ReadMessagesInput struct {
	ThreadID        string
	AnchorMessageID string
	Offset          int
	Limit           int
}

type ReadMessagesResult struct {
	Messages []Message `json:"messages"`
	HasMore  bool      `json:"has_more"`
}

type PostMessageInput struct {
	ThreadID          string
	PreviousMessageID string
	AgentID           string
	Body              string
}

type PostMessageResult struct {
	MessageID string `json:"message_id"`
}

type SearchMessagesInput struct {
	Query string
	Limit int
}

// SearchHit identifies a matching message and includes a bounded preview.
type SearchHit struct {
	ThreadID   string `json:"thread_id"`
	ThreadName string `json:"thread_name"`
	MessageID  string `json:"message_id"`
	AgentID    string `json:"agent_id"`
	CreatedAt  string `json:"created_at"`
	Snippet    string `json:"snippet"`
}

type SearchMessagesResult struct {
	Messages []SearchHit `json:"messages"`
}
