package board_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"turnpost/internal/board"
)

func TestConcurrentOpenInitializesOneBoard(t *testing.T) {
	path := databasePath(t)
	const count = 16
	boards := make([]board.Board, count)
	errs := make([]error, count)
	var workers sync.WaitGroup
	start := make(chan struct{})
	for i := range boards {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			<-start
			boards[i], errs[i] = board.Open(path, hybrid(&fakeEmbedder{}))
		}(i)
	}
	close(start)
	workers.Wait()
	for i, b := range boards {
		if errs[i] != nil {
			t.Errorf("open board %d: %v", i, errs[i])
			continue
		}
		defer b.Close()
	}
	if t.Failed() {
		return
	}
	thread := createThread(t, boards[0], "Concurrent open", "alice", "Opening")
	for _, b := range boards {
		assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: thread.ThreadID, Limit: 1}), false, thread.MessageID)
	}
}

func TestWaitingWriterHonorsCancellation(t *testing.T) {
	path := databasePath(t)
	b, _ := openBoard(t, path, &fakeEmbedder{})
	thread := createThread(t, b, "Locked board", "alice", "Opening")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = b.PostMessage(ctx, board.PostMessageInput{
		ThreadID: thread.ThreadID, PreviousMessageID: thread.MessageID, AgentID: "bob", Body: "Cancelled post",
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("post while locked = %v, want deadline exceeded", err)
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: thread.ThreadID, Limit: 50}), false, thread.MessageID)
	retry := postMessage(t, b, thread.ThreadID, thread.MessageID, "bob", "Retry")
	assertMessageIDs(t, readMessages(t, b, board.ReadMessagesInput{ThreadID: thread.ThreadID, Limit: 50}), false, thread.MessageID, retry)
}

func TestSearchDuringConcurrentWrites(t *testing.T) {
	path := databasePath(t)
	first, _ := openBoard(t, path, &fakeEmbedder{})
	second, _ := openBoard(t, path, &fakeEmbedder{})
	thread := createThread(t, first, "Search while posting", "alice", "Opening")
	const posts = 30
	writesDone := make(chan error, 1)
	go func() {
		previous := thread.MessageID
		for i := range posts {
			result, err := first.PostMessage(context.Background(), board.PostMessageInput{
				ThreadID: thread.ThreadID, PreviousMessageID: previous, AgentID: "alice",
				Body: fmt.Sprintf("concurrentmarker %d", i),
			})
			if err != nil {
				writesDone <- err
				return
			}
			previous = result.MessageID
		}
		writesDone <- nil
	}()
	var searchErr error
	for i := 0; i < posts; i++ {
		_, err := second.SearchMessages(context.Background(), board.SearchMessagesInput{Query: "concurrentmarker", Limit: 50})
		if err != nil {
			searchErr = err
			break
		}
	}
	if err := <-writesDone; err != nil {
		t.Fatalf("concurrent post: %v", err)
	}
	if searchErr != nil {
		t.Fatalf("concurrent search: %v", searchErr)
	}
	result := searchMessages(t, second, "concurrentmarker", 50)
	if len(result.Messages) != posts+1 {
		t.Fatalf("search after writes returned %d messages, want %d", len(result.Messages), posts+1)
	}
}
