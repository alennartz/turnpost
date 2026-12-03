package mcpserver_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"turnpost/internal/board"
	"turnpost/internal/mcpserver"
)

const (
	threadID  = "018c83f2-1234-7000-8000-000000000001"
	messageID = "018c83f2-1234-7000-8000-000000000002"
)

type fakeBoard struct {
	board.ViewerReader
	create       board.CreateThreadInput
	find         board.FindThreadsInput
	read         board.ReadMessagesInput
	post         board.PostMessageInput
	search       board.SearchMessagesInput
	findResult   board.FindThreadsResult
	readResult   board.ReadMessagesResult
	searchResult board.SearchMessagesResult
	writes       int
	err          error
	panicMessage string
}

func (b *fakeBoard) CreateThread(_ context.Context, in board.CreateThreadInput) (board.CreateThreadResult, error) {
	b.create = in
	b.writes++
	return board.CreateThreadResult{ThreadID: threadID, MessageID: messageID}, b.err
}
func (b *fakeBoard) FindThreads(_ context.Context, in board.FindThreadsInput) (board.FindThreadsResult, error) {
	b.find = in
	return b.findResult, b.err
}
func (b *fakeBoard) ReadMessages(_ context.Context, in board.ReadMessagesInput) (board.ReadMessagesResult, error) {
	b.read = in
	if b.panicMessage != "" {
		panic(b.panicMessage)
	}
	return b.readResult, b.err
}
func (b *fakeBoard) PostMessage(_ context.Context, in board.PostMessageInput) (board.PostMessageResult, error) {
	b.post = in
	b.writes++
	return board.PostMessageResult{MessageID: messageID}, b.err
}
func (b *fakeBoard) SearchMessages(_ context.Context, in board.SearchMessagesInput) (board.SearchMessagesResult, error) {
	b.search = in
	return b.searchResult, b.err
}
func (*fakeBoard) Close() error { return nil }

type client struct {
	url string
	t   *testing.T
}

type rpcReply struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type toolReply struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

func setup(t *testing.T) (*fakeBoard, client) {
	t.Helper()
	b := &fakeBoard{}
	srv := httptest.NewUnstartedServer(nil)
	h, err := mcpserver.New(context.Background(), b, srv.Listener.Addr())
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = h
	srv.Start()
	t.Cleanup(srv.Close)
	return b, client{url: srv.URL + "/mcp", t: t}
}

func (c client) request(body []byte) (int, rpcReply) {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var result rpcReply
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		c.t.Fatalf("decode response status %d: %v", resp.StatusCode, err)
	}
	return resp.StatusCode, result
}

func (c client) callRaw(name, rawArgs string) toolReply {
	c.t.Helper()
	body := fmt.Appendf(nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, rawArgs)
	status, reply := c.request(body)
	if status != http.StatusOK || reply.Error != nil {
		c.t.Fatalf("call %s: status %d, error %+v", name, status, reply.Error)
	}
	var result toolReply
	if err := json.Unmarshal(reply.Result, &result); err != nil {
		c.t.Fatal(err)
	}
	return result
}

func (c client) call(name string, args any) toolReply {
	c.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.callRaw(name, string(raw))
}

func (r toolReply) data(t *testing.T, dst any) {
	t.Helper()
	if r.IsError || len(r.StructuredContent) == 0 || len(r.Content) != 1 || r.Content[0].Type != "text" {
		t.Fatalf("invalid success result: %+v", r)
	}
	var text, structured any
	if err := json.Unmarshal([]byte(r.Content[0].Text), &text); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(r.StructuredContent, &structured); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(text, structured) {
		t.Fatalf("text and structured content differ: %v vs %v", text, structured)
	}
	if err := json.Unmarshal(r.StructuredContent, dst); err != nil {
		t.Fatal(err)
	}
}

func TestInitializeAndListTools(t *testing.T) {
	_, c := setup(t)
	status, init := c.request([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
	if status != http.StatusOK || init.Error != nil {
		t.Fatalf("initialize: %d %+v", status, init.Error)
	}
	var info struct {
		ProtocolVersion string                         `json:"protocolVersion"`
		ServerInfo      struct{ Name, Version string } `json:"serverInfo"`
		Instructions    string                         `json:"instructions"`
	}
	if err := json.Unmarshal(init.Result, &info); err != nil {
		t.Fatal(err)
	}
	if info.ProtocolVersion != "2025-11-25" || info.ServerInfo.Name != "turnpost" || info.ServerInfo.Version != "0.1.0" || !strings.Contains(info.Instructions, "thread_advanced") {
		t.Fatalf("unexpected initialize result: %+v", info)
	}
	status, list := c.request([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	if status != http.StatusOK || list.Error != nil {
		t.Fatalf("list: %d %+v", status, list.Error)
	}
	var result struct {
		Tools []struct {
			Name         string         `json:"name"`
			InputSchema  map[string]any `json:"inputSchema"`
			OutputSchema map[string]any `json:"outputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &result); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range result.Tools {
		got[tool.Name] = true
		if tool.InputSchema["type"] != "object" || tool.OutputSchema["type"] != "object" {
			t.Fatalf("missing schema for %s", tool.Name)
		}
	}
	for _, name := range []string{"create_thread", "find_threads", "read_messages", "post_message", "search_messages"} {
		if !got[name] {
			t.Errorf("missing tool %s", name)
		}
	}
}

func TestToolInputsAndResults(t *testing.T) {
	b, c := setup(t)
	var created board.CreateThreadResult
	c.call("create_thread", map[string]any{"name": "  Notes  ", "agent_id": "agent-a", "body": "body\n"}).data(t, &created)
	if created.ThreadID != threadID || created.MessageID != messageID || b.create.Name != "  Notes  " || b.create.Body != "body\n" {
		t.Fatalf("create: %+v, %+v", created, b.create)
	}

	var found board.FindThreadsResult
	c.call("find_threads", map[string]any{"before_thread_id": strings.ToUpper(threadID)}).data(t, &found)
	if b.find.Query != "" || b.find.Limit != 20 || b.find.BeforeThreadID != threadID || found.Threads == nil || found.NextBeforeThreadID != "" {
		t.Fatalf("find: %+v, %+v", found, b.find)
	}

	var page board.ReadMessagesResult
	c.call("read_messages", map[string]any{"thread_id": strings.ToUpper(threadID), "anchor_message_id": strings.ToUpper(messageID), "offset": -1, "limit": 50}).data(t, &page)
	if b.read.ThreadID != threadID || b.read.AnchorMessageID != messageID || b.read.Offset != -1 || b.read.Limit != 50 || page.Messages == nil || page.HasMore {
		t.Fatalf("read: %+v, %+v", page, b.read)
	}
	c.call("read_messages", map[string]any{"thread_id": threadID, "anchor_message_id": messageID}).data(t, &page)
	if b.read.AnchorMessageID != messageID || b.read.Offset != 0 || b.read.Limit != 20 {
		t.Fatalf("default anchor: %+v", b.read)
	}
	c.call("read_messages", map[string]any{"thread_id": threadID, "anchor_message_id": messageID, "offset": 1}).data(t, &page)
	if b.read.Offset != 1 {
		t.Fatalf("positive offset: %+v", b.read)
	}

	var posted board.PostMessageResult
	c.call("post_message", map[string]any{"thread_id": threadID, "previous_message_id": strings.ToUpper(messageID), "agent_id": "agent-b", "body": "reply"}).data(t, &posted)
	if posted.MessageID != messageID || b.post.PreviousMessageID != messageID || b.post.AgentID != "agent-b" || b.post.Body != "reply" {
		t.Fatalf("post: %+v, %+v", posted, b.post)
	}

	var hits board.SearchMessagesResult
	c.call("search_messages", map[string]any{"query": "hello"}).data(t, &hits)
	if b.search.Query != "hello" || b.search.Limit != 20 || hits.Messages == nil {
		t.Fatalf("search: %+v, %+v", hits, b.search)
	}
	c.call("search_messages", map[string]any{"query": "hello", "limit": 1}).data(t, &hits)
	if b.search.Limit != 1 {
		t.Fatalf("search limit: %+v", b.search)
	}
}

func TestPagesPreserveBoardResults(t *testing.T) {
	b, c := setup(t)
	const timestamp = "2025-01-02T03:04:05.000Z"
	b.findResult = board.FindThreadsResult{
		Threads:            []board.Thread{{ID: threadID, Name: "Topic", CreatedBy: "author", CreatedAt: timestamp, MessageCount: 2}},
		NextBeforeThreadID: threadID,
	}
	b.readResult = board.ReadMessagesResult{
		Messages: []board.Message{{ID: messageID, AgentID: "author", CreatedAt: timestamp, Body: "Body"}}, HasMore: true,
	}
	b.searchResult = board.SearchMessagesResult{Messages: []board.SearchHit{{
		ThreadID: threadID, ThreadName: "Topic", MessageID: messageID, AgentID: "author", CreatedAt: timestamp, Snippet: "Preview",
	}}}
	var threads board.FindThreadsResult
	c.call("find_threads", map[string]any{"query": "pic"}).data(t, &threads)
	if len(threads.Threads) != 1 || threads.Threads[0].ID != threadID || threads.Threads[0].Name != "Topic" ||
		threads.Threads[0].CreatedBy != "author" || threads.Threads[0].CreatedAt != timestamp ||
		threads.Threads[0].MessageCount != 2 || threads.NextBeforeThreadID != threadID {
		t.Fatalf("thread page: %+v", threads)
	}
	var page board.ReadMessagesResult
	c.call("read_messages", map[string]any{"thread_id": threadID}).data(t, &page)
	if len(page.Messages) != 1 || page.Messages[0].ID != messageID || page.Messages[0].AgentID != "author" ||
		page.Messages[0].CreatedAt != timestamp || page.Messages[0].Body != "Body" || !page.HasMore {
		t.Fatalf("message page: %+v", page)
	}
	var hits board.SearchMessagesResult
	c.call("search_messages", map[string]any{"query": "body"}).data(t, &hits)
	if len(hits.Messages) != 1 || hits.Messages[0].ThreadID != threadID || hits.Messages[0].ThreadName != "Topic" ||
		hits.Messages[0].MessageID != messageID || hits.Messages[0].AgentID != "author" ||
		hits.Messages[0].CreatedAt != timestamp || hits.Messages[0].Snippet != "Preview" {
		t.Fatalf("search results: %+v", hits)
	}
}

func TestBoardErrorsAreStructured(t *testing.T) {
	b, c := setup(t)
	for _, tc := range []struct {
		err           error
		code, message string
	}{
		{fmt.Errorf("wrapped: %w", board.ErrThreadNotFound), "thread_not_found", "No thread with that ID."},
		{board.ErrMessageNotInThread, "message_not_in_thread", "No message with that ID in this thread."},
		{board.ErrThreadAdvanced, "thread_advanced", "Read after previous_message_id before posting again."},
		{errors.New("database secret"), "internal_error", "Turnpost could not complete the operation."},
	} {
		b.err = tc.err
		r := c.call("read_messages", map[string]any{"thread_id": threadID})
		if !r.IsError || len(r.Content) != 1 {
			t.Fatalf("missing tool error for %v: %+v", tc.err, r)
		}
		var body map[string]any
		if err := json.Unmarshal(r.StructuredContent, &body); err != nil {
			t.Fatal(err)
		}
		if body["code"] != tc.code || body["message"] != tc.message || len(body) != 2 {
			t.Fatalf("unexpected error body: %v", body)
		}
		var text map[string]any
		if err := json.Unmarshal([]byte(r.Content[0].Text), &text); err != nil || !reflect.DeepEqual(text, body) {
			t.Fatalf("error text mismatch: %+v", r)
		}
	}
}

func TestUnexpectedBoardPanicIsAnInternalError(t *testing.T) {
	b, c := setup(t)
	b.panicMessage = "private failure"
	reply := c.call("read_messages", map[string]any{"thread_id": threadID})
	var data struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(reply.StructuredContent, &data); err != nil {
		t.Fatal(err)
	}
	if !reply.IsError || data.Code != "internal_error" || data.Message != "Turnpost could not complete the operation." {
		t.Fatalf("unexpected result: %+v, %+v", reply, data)
	}
}

func TestInvalidArguments(t *testing.T) {
	b, c := setup(t)
	for _, tc := range []struct{ tool, args string }{
		{"create_thread", `{"name":"x","agent_id":"a","body":" "}`},
		{"create_thread", `{"name":"x","agent_id":"a","body":"\u0000"}`},
		{"create_thread", `{"name":"x","agent_id":"a","body":"\ud800"}`},
		{"create_thread", `{"name":"x","agent_id":"a","body":"\udc00"}`},
		{"create_thread", `{"name":"x","agent_id":"a","body":"\ud800\u0041"}`},
		{"create_thread", fmt.Sprintf(`{"name":"x","agent_id":"a","body":%q}`, strings.Repeat("😀", 4097))},
		{"create_thread", `{"name":"x","agent_id":"\ufeff","body":"hello"}`},
		{"create_thread", `{"name":"x","agent_id":"a"}`},
		{"post_message", fmt.Sprintf(`{"thread_id":%q,"agent_id":"a","body":"missing previous"}`, threadID)},
		{"find_threads", `{"query":null}`},
		{"find_threads", `{"before_thread_id":"not-a-uuid"}`},
		{"read_messages", fmt.Sprintf(`{"thread_id":%q,"offset":0}`, threadID)},
		{"read_messages", fmt.Sprintf(`{"thread_id":%q,"after_message_id":%q}`, threadID, messageID)},
		{"read_messages", fmt.Sprintf(`{"thread_id":%q,"anchor_message_id":%q,"offset":null}`, threadID, messageID)},
		{"read_messages", fmt.Sprintf(`{"thread_id":%q,"anchor_message_id":%q,"offset":1.5}`, threadID, messageID)},
		{"read_messages", fmt.Sprintf(`{"thread_id":%q,"anchor_message_id":%q,"offset":9007199254740992}`, threadID, messageID)},
		{"read_messages", fmt.Sprintf(`{"thread_id":%q,"limit":51}`, threadID)},
		{"search_messages", `{}`},
		{"search_messages", `{"query":"\u0000"}`},
		{"search_messages", `{"query":"\ud800"}`},
		{"search_messages", fmt.Sprintf(`{"query":%q}`, strings.Repeat("a", 199)+"😀")},
		{"search_messages", `{"query":"hello","limit":null}`},
		{"search_messages", `{"query":"hello","limit":"1"}`},
		{"search_messages", `{"query":"hello","limit":0}`},
		{"search_messages", `{"query":"hello","limit":1.5}`},
		{"search_messages", `{"query":"hello","ignored":"\ud800"}`},
	} {
		t.Run(tc.tool+" "+tc.args, func(t *testing.T) {
			r := c.callRaw(tc.tool, tc.args)
			if !r.IsError {
				t.Fatalf("accepted invalid input: %+v", r)
			}
		})
	}
	if b.writes != 0 {
		t.Fatalf("invalid requests made %d writes", b.writes)
	}
}

func TestUnicodeBoundaries(t *testing.T) {
	b, c := setup(t)
	for _, query := range []string{strings.Repeat("a", 200), strings.Repeat("a", 198) + "😀", "\u0085", "�", `literal \\ud800`} {
		var hits board.SearchMessagesResult
		c.call("search_messages", map[string]any{"query": query}).data(t, &hits)
		if b.search.Query != query {
			t.Fatalf("query changed: %q", b.search.Query)
		}
	}
	var hits board.SearchMessagesResult
	c.callRaw("search_messages", `{"query":"\ud83d\ude00"}`).data(t, &hits)
	if b.search.Query != "😀" {
		t.Fatalf("surrogate pair: %q", b.search.Query)
	}
}

func TestMessageUTF16LengthBoundary(t *testing.T) {
	b, c := setup(t)
	var created board.CreateThreadResult
	body := strings.Repeat("😀", 4096)
	c.call("create_thread", map[string]any{"name": strings.Repeat("😀", 100), "agent_id": "a", "body": body}).data(t, &created)
	if b.create.Body != body {
		t.Fatal("accepted body changed")
	}
	for _, args := range []map[string]any{
		{"name": strings.Repeat("😀", 101), "agent_id": "a", "body": "valid"},
		{"name": "valid", "agent_id": strings.Repeat("😀", 101), "body": "valid"},
		{"name": "valid", "agent_id": "a", "body": body + "x"},
	} {
		if reply := c.call("create_thread", args); !reply.IsError {
			t.Fatalf("accepted overlong input: %+v", reply)
		}
	}
	if b.writes != 1 {
		t.Fatalf("invalid messages reached the board: %d writes", b.writes)
	}
}

func TestRequestBodyProtection(t *testing.T) {
	_, c := setup(t)
	prefix := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"padding":"`
	suffix := `"}}`
	atLimit := prefix + strings.Repeat("a", 64*1024-len(prefix)-len(suffix)) + suffix
	status, _ := c.request([]byte(atLimit))
	if status != http.StatusOK {
		t.Fatalf("body at limit: %d", status)
	}
	status, reply := c.request([]byte(atLimit + " "))
	if status != http.StatusRequestEntityTooLarge || reply.Error == nil || reply.Error.Code != -32000 {
		t.Fatalf("large body: %d %+v", status, reply)
	}
	for _, body := range [][]byte{
		[]byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`),
		append([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"value":"`), 0xff, '"', '}', '}'),
		[]byte(`{"jsonrpc":"2.0","id":"\ud800","method":"ping"}`),
		[]byte(`{"jsonrpc":"2.0","id":"\ud800","method":"tools/call","params":{"name":"search_messages","arguments":{"query":"\ud800"}}}`),
		[]byte(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"search_messages","arguments":{"query":"\ud800"}}}`),
		[]byte(`{"jsonrpc":"2.0"`),
	} {
		status, reply := c.request(body)
		if status != http.StatusBadRequest || reply.Error == nil {
			t.Fatalf("accepted malformed request %q: %d %+v", body, status, reply)
		}
	}
	status, _ = c.request(append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)...))
	if status != http.StatusOK {
		t.Fatalf("BOM: %d", status)
	}
}

func TestHTTPAccessRules(t *testing.T) {
	b := &fakeBoard{}
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 4321}
	h, err := mcpserver.New(context.Background(), b, addr)
	if err != nil {
		t.Fatal(err)
	}
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, tc := range []struct {
		method, path, host string
		origin             bool
		want               int
	}{
		{"POST", "/mcp", "127.0.0.1:4321", false, 200},
		{"POST", "/mcp?x=1", "LOCALHOST", false, 200},
		{"POST", "/mcp", "localhost:4321", false, 200},
		{"POST", "/mcp", "127.0.0.2:4321", false, 403},
		{"POST", "/mcp", "localhost:4322", false, 403},
		{"POST", "/mcp", "attacker.example", false, 403},
		{"POST", "/mcp", "localhost:4321", true, 403},
		{"POST", "/wrong", "localhost", false, 404},
		{"POST", "/mc%70", "localhost", false, 404},
		{"GET", "/mcp", "localhost", false, 405},
	} {
		t.Run(tc.method+" "+tc.path+" "+tc.host, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://"+tc.host+tc.path, strings.NewReader(ping))
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			if tc.origin {
				req.Header["Origin"] = []string{""}
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if tc.want == 405 && w.Header().Get("Allow") != "POST" {
				t.Fatalf("Allow: %q", w.Header().Get("Allow"))
			}
		})
	}
	for _, tc := range []struct {
		addr, host string
		status     int
	}{
		{"[::1]:4321", "[::1]:4321", 200},
		{"[::1]:4321", "evil.test", 403},
		{"0.0.0.0:4321", "evil.test", 200},
	} {
		addr, err := net.ResolveTCPAddr("tcp", tc.addr)
		if err != nil {
			t.Fatal(err)
		}
		h, err := mcpserver.New(context.Background(), b, addr)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "http://"+tc.host+"/mcp", strings.NewReader(ping))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("address %s host %s: %d", tc.addr, tc.host, w.Code)
		}
	}
}

func TestMediaTypeErrors(t *testing.T) {
	b := &fakeBoard{}
	h, err := mcpserver.New(context.Background(), b, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 4321})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		accept, contentType string
		status              int
		message             string
	}{
		{"", "", http.StatusNotAcceptable, "Not Acceptable: Client must accept both application/json and text/event-stream"},
		{"*/*", "application/json", http.StatusNotAcceptable, "Not Acceptable: Client must accept both application/json and text/event-stream"},
		{"application/json, text/event-stream", "", http.StatusUnsupportedMediaType, "Unsupported Media Type: Content-Type must be application/json"},
		{"application/json, text/event-stream", "text/plain; x=application/json", http.StatusUnsupportedMediaType, "Unsupported Media Type: Content-Type must be application/json"},
		{"application/json, text/event-stream", "Application/JSON; charset=utf-8", http.StatusOK, ""},
		{"application/json, text/event-stream", "application/json;", http.StatusOK, ""},
	} {
		t.Run(tc.accept+" "+tc.contentType, func(t *testing.T) {
			req := httptest.NewRequest("POST", "http://localhost:4321/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.message != "" {
				var reply rpcReply
				if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Error == nil || reply.Error.Code != -32000 || reply.Error.Message != tc.message {
					t.Fatalf("error: %s", w.Body.String())
				}
			}
		})
	}
}

func TestOversizeChunkDoesNotWaitForEndOfBody(t *testing.T) {
	_, c := setup(t)
	address, err := url.Parse(c.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", address.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: %s\r\nTransfer-Encoding: chunked\r\n\r\n10001\r\n%s\r\n", address.Host, strings.Repeat("x", 64*1024+1))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("server waited for the end of the oversized body: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status: %d", response.StatusCode)
	}
}

func TestChunkedOversize(t *testing.T) {
	b := &fakeBoard{}
	h, err := mcpserver.New(context.Background(), b, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 4321})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://localhost:4321/mcp", io.NopCloser(strings.NewReader(strings.Repeat("x", 64*1024+1))))
	req.ContentLength = -1
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge || w.Header().Get("Connection") != "close" {
		t.Fatalf("status %d headers %v", w.Code, w.Header())
	}
}
