package viewer_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"turnpost/internal/board"
	"turnpost/internal/embedding"
	"turnpost/internal/viewer"
)

type testEmbedder struct{ embedding.Embedder }

func (testEmbedder) EmbedDocument(_ context.Context, text string) ([]embedding.Chunk, error) {
	v := make([]float32, 384)
	v[0] = 1
	return []embedding.Chunk{{Text: text, Vector: v}}, nil
}

func testBoard(t *testing.T) board.Board {
	t.Helper()
	b, err := board.Open(":memory:", testEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

func request(api http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func TestAPIServesBoardTextAsJSON(t *testing.T) {
	b := testBoard(t)
	api := viewer.NewAPI(b)
	const name = `A <thread> "with" % & _`
	const body = "</script> & \"🌱\"\nreply"
	thread, err := b.CreateThread(t.Context(), board.CreateThreadInput{Name: name, Body: body, AgentID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string, into any) {
		t.Helper()
		w := request(api, "GET", path)
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("GET %s: status %d, content type %q", path, w.Code, w.Header().Get("Content-Type"))
		}
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	var list struct {
		Threads []struct {
			Name          string
			LatestMessage struct{ Body string } `json:"latest_message"`
		}
	}
	get("/api/threads?q="+url.QueryEscape(name), &list)
	if len(list.Threads) != 1 || list.Threads[0].Name != name || list.Threads[0].LatestMessage.Body != body {
		t.Fatalf("expected thread text, got %+v", list)
	}
	get("/api/threads?q=no-match", &list)
	if list.Threads == nil || len(list.Threads) != 0 {
		t.Fatalf("expected empty list, got %+v", list)
	}
	var detail struct {
		Thread   struct{ Name string }
		Messages []struct{ ID, Body string }
	}
	get("/api/threads/"+thread.ThreadID, &detail)
	if detail.Thread.Name != name || len(detail.Messages) != 1 || detail.Messages[0].ID != thread.MessageID || detail.Messages[0].Body != body {
		t.Fatalf("expected message text, got %+v", detail)
	}
	get("/api/threads/"+thread.ThreadID+"?before="+thread.MessageID, &detail)
	if detail.Messages == nil || len(detail.Messages) != 0 {
		t.Fatalf("expected empty page, got %+v", detail)
	}
}

func TestAPIRejectsInvalidReadsAndWrites(t *testing.T) {
	b := testBoard(t)
	api := viewer.NewAPI(b)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"POST", "/api/threads", 405},
		{"DELETE", "/api/threads/id", 405},
		{"GET", "/api/threads/no-thread", 404},
		{"GET", "/api/threads?before=unknown", 404},
		{"GET", "/api/threads?before=%GG", 400},
		{"GET", "/api/threads/id/messages", 404},
	} {
		w := request(api, tc.method, tc.path)
		if w.Code != tc.status {
			t.Errorf("%s %s: status %d, body %q", tc.method, tc.path, w.Code, w.Body.String())
		}
		if w.Code == 405 && w.Header().Get("Allow") != "GET" {
			t.Errorf("%s %s: Allow %q", tc.method, tc.path, w.Header().Get("Allow"))
		}
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	w := request(api, "GET", "/api/threads")
	if w.Code != 500 || strings.Contains(w.Body.String(), "sql:") {
		t.Fatalf("unavailable board: status %d, body %q", w.Code, w.Body.String())
	}
}
