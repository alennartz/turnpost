package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"turnpost/internal/board"
	"turnpost/internal/mcpserver"
)

type blockingBoard struct {
	board.Board
	gate          chan struct{}
	createStarted chan struct{}
	createEnded   chan error
	searchStarted chan struct{}
	stop          chan struct{}
}

func (b *blockingBoard) CreateThread(ctx context.Context, _ board.CreateThreadInput) (board.CreateThreadResult, error) {
	select {
	case b.gate <- struct{}{}:
		defer func() { <-b.gate }()
	case <-ctx.Done():
		return board.CreateThreadResult{}, ctx.Err()
	case <-b.stop:
		return board.CreateThreadResult{}, errors.New("test stopped")
	}
	close(b.createStarted)
	select {
	case <-ctx.Done():
		b.createEnded <- ctx.Err()
		return board.CreateThreadResult{}, ctx.Err()
	case <-b.stop:
		b.createEnded <- errors.New("test stopped")
		return board.CreateThreadResult{}, errors.New("test stopped")
	}
}

func (b *blockingBoard) SearchMessages(ctx context.Context, _ board.SearchMessagesInput) (board.SearchMessagesResult, error) {
	close(b.searchStarted)
	select {
	case b.gate <- struct{}{}:
		defer func() { <-b.gate }()
		return board.SearchMessagesResult{Messages: []board.SearchHit{}}, nil
	case <-ctx.Done():
		return board.SearchMessagesResult{}, ctx.Err()
	case <-b.stop:
		return board.SearchMessagesResult{}, errors.New("test stopped")
	}
}

type waitingReadBoard struct {
	board.Board
	started chan struct{}
}

func (b waitingReadBoard) ReadMessages(ctx context.Context, _ board.ReadMessagesInput) (board.ReadMessagesResult, error) {
	close(b.started)
	<-ctx.Done()
	return board.ReadMessagesResult{}, ctx.Err()
}

func TestShutdownEndsWaitingRead(t *testing.T) {
	shutdown, stop := context.WithCancel(context.Background())
	defer stop()
	b := waitingReadBoard{started: make(chan struct{})}
	srv := httptest.NewUnstartedServer(nil)
	handler, err := mcpserver.New(shutdown, b, srv.Listener.Addr())
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = handler
	srv.Start()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := fmt.Sprintf(`{"thread_id":%q,"anchor_message_id":%q,"offset":1}`, threadID, messageID)
	read := sendAsync(ctx, srv.URL+"/mcp", "", "read_messages", args)
	select {
	case <-b.started:
	case response := <-read:
		t.Fatalf("read failed to start: %+v", response)
	case <-ctx.Done():
		t.Fatal("read did not start")
	}
	stop()
	if response := <-read; response.err != nil || response.status != http.StatusOK {
		t.Fatalf("waiting read did not end on shutdown: %+v", response)
	}
}

type asyncResponse struct {
	status int
	body   []byte
	err    error
}

func sendAsync(ctx context.Context, url, version, tool, arguments string) <-chan asyncResponse {
	result := make(chan asyncResponse, 1)
	go func() {
		meta := ""
		if version == "2026-07-28" {
			meta = `,"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
		}
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s%s}}`, tool, arguments, meta)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBufferString(body))
		if err != nil {
			result <- asyncResponse{err: err}
			return
		}
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		if version != "" {
			req.Header.Set("Mcp-Protocol-Version", version)
		}
		if version == "2026-07-28" {
			req.Header.Set("Mcp-Method", "tools/call")
			req.Header.Set("Mcp-Name", tool)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			result <- asyncResponse{err: err}
			return
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		result <- asyncResponse{status: resp.StatusCode, body: data, err: err}
	}()
	return result
}

func TestDisconnectedClientCancelsOnlyItsOperation(t *testing.T) {
	for _, version := range []string{"", "2025-03-26", "2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			b := &blockingBoard{
				gate: make(chan struct{}, 1), createStarted: make(chan struct{}),
				createEnded: make(chan error, 1), searchStarted: make(chan struct{}), stop: make(chan struct{}),
			}
			srv := httptest.NewUnstartedServer(nil)
			handler, err := mcpserver.New(context.Background(), b, srv.Listener.Addr())
			if err != nil {
				t.Fatal(err)
			}
			srv.Config.Handler = handler
			srv.Start()
			defer srv.Close()
			defer close(b.stop)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			create := sendAsync(ctx, srv.URL+"/mcp", version, "create_thread", `{"name":"test","agent_id":"agent","body":"message"}`)
			select {
			case <-b.createStarted:
			case response := <-create:
				t.Fatalf("create failed to start: status %d, body %s, error %v", response.status, response.body, response.err)
			case <-time.After(5 * time.Second):
				t.Fatal("create did not start")
			}
			search := sendAsync(context.Background(), srv.URL+"/mcp", version, "search_messages", `{"query":"message"}`)
			select {
			case <-b.searchStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("search did not start")
			}
			cancel()
			select {
			case err := <-b.createEnded:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("create ended with %v, want context.Canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("create continued after its client disconnected")
			}
			select {
			case response := <-search:
				if response.err != nil || response.status != http.StatusOK {
					t.Fatalf("unrelated search failed: %+v", response)
				}
				var reply rpcReply
				if err := json.Unmarshal(response.body, &reply); err != nil || reply.Error != nil {
					t.Fatalf("unrelated search response: %s", response.body)
				}
				var result toolReply
				if err := json.Unmarshal(reply.Result, &result); err != nil || result.IsError {
					t.Fatalf("unrelated search result: %s", response.body)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("search did not resume after the cancelled create")
			}
			select {
			case response := <-create:
				if !errors.Is(response.err, context.Canceled) {
					t.Fatalf("create client error: %v", response.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("create client did not return")
			}
		})
	}
}
