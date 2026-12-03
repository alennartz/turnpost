package board_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"turnpost/internal/board"
)

func TestActiveThreadPages(t *testing.T) {
	ctx := context.Background()
	path := databasePath(t)
	b, _ := openBoard(t, path, &fakeEmbedder{})
	first := createThread(t, b, "Release %_ Mar", "alice", "opening")
	middle := createThread(t, b, "Release %_ Jun", "bob", "next")
	last := createThread(t, b, "Release %_ Sep", "carol", "last")
	createThread(t, b, "Release A Sep", "carol", "not a literal match")
	preview := strings.Repeat("木", 298) + "🌱"
	bumped := postMessage(t, b, first.ThreadID, first.MessageID, "viewer <> &", preview+"rest")

	// Pin times to cover ties and the precision difference between current and legacy boards.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for id, fraction := range map[string]string{bumped: ".100000001", middle.MessageID: ".1", last.MessageID: ".100"} {
		if _, err := db.Exec(`UPDATE messages SET created_at = ? WHERE id = ?`, "2024-03-01T00:00:00"+fraction+"Z", id); err != nil {
			t.Fatal(err)
		}
	}
	const query = "RELEASE %_"
	page := func(before string) board.ActiveThreadsPage {
		t.Helper()
		p, err := b.ListActiveThreads(ctx, query, before, 1)
		if err != nil || len(p.Threads) != 1 {
			t.Fatalf("list threads before %q: %+v, %v", before, p, err)
		}
		return p
	}
	newest := page("")
	thread := newest.Threads[0]
	if thread.ID != first.ThreadID || thread.MessageCount != 2 || thread.CreatedBy != "alice" || thread.LatestMessage.ID != bumped || thread.LatestMessage.AgentID != "viewer <> &" || thread.LatestMessage.Body != preview {
		t.Fatalf("unexpected active thread: %+v", thread)
	}
	if newest.NextBefore == "" {
		t.Fatal("missing activity cursor")
	}
	second := page(newest.NextBefore)
	if second.Threads[0].LatestMessage.ID != max(middle.MessageID, last.MessageID) || second.NextBefore == "" {
		t.Fatalf("unexpected second page: %+v", second)
	}
	boundary := second.Threads[0]
	postMessage(t, b, boundary.ID, boundary.LatestMessage.ID, "bob", "new activity")
	third := page(second.NextBefore)
	if third.Threads[0].LatestMessage.ID != min(middle.MessageID, last.MessageID) || third.NextBefore != "" {
		t.Fatalf("unexpected third page: %+v", third)
	}
	if _, err := b.ListActiveThreads(ctx, query, "missing", 1); !errors.Is(err, board.ErrThreadNotFound) {
		t.Fatalf("unknown activity cursor: %v", err)
	}
}

func TestViewThreadPages(t *testing.T) {
	ctx := context.Background()
	b, _ := openBoard(t, databasePath(t), &fakeEmbedder{})
	opening := createThread(t, b, "Thread name", "alice", "oldest")
	reply := postMessage(t, b, opening.ThreadID, opening.MessageID, "bob", "reply")
	body := strings.Repeat("message <>&\n", 80)
	head := postMessage(t, b, opening.ThreadID, reply, "carol", body)
	view := func(before string) board.ThreadPage {
		t.Helper()
		p, err := b.ViewThread(ctx, opening.ThreadID, before, 2)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	newest := view("")
	if newest.Thread.ID != opening.ThreadID || newest.Thread.Name != "Thread name" || newest.Thread.CreatedBy != "alice" || newest.Thread.MessageCount != 3 {
		t.Fatalf("wrong thread: %+v", newest.Thread)
	}
	if len(newest.Messages) != 2 || newest.Messages[0].ID != reply || newest.Messages[1].ID != head || newest.Messages[1].Body != body || newest.NextBefore != reply {
		t.Fatalf("wrong newest page: %+v", newest)
	}
	older := view(newest.NextBefore)
	if len(older.Messages) != 1 || older.Messages[0].ID != opening.MessageID || older.NextBefore != "" {
		t.Fatalf("wrong older page: %+v", older)
	}
	empty := view(opening.MessageID)
	if empty.Messages == nil || len(empty.Messages) != 0 || empty.NextBefore != "" {
		t.Fatalf("wrong empty page: %+v", empty)
	}
	other := createThread(t, b, "other", "bob", "opening")
	if _, err := b.ViewThread(ctx, opening.ThreadID, other.MessageID, 2); !errors.Is(err, board.ErrMessageNotInThread) {
		t.Fatalf("cross-thread cursor: %v", err)
	}
	if _, err := b.ViewThread(ctx, "missing", "", 2); !errors.Is(err, board.ErrThreadNotFound) {
		t.Fatalf("unknown thread: %v", err)
	}
}
