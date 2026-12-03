package mcpserver_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"turnpost/internal/board"
)

func TestDiscoveredSchemasAcceptToolResults(t *testing.T) {
	b, c := setup(t)
	status, reply := c.request([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if status != 200 || reply.Error != nil {
		t.Fatalf("list tools: %d %+v", status, reply.Error)
	}
	var list struct {
		Tools []struct {
			Name         string          `json:"name"`
			OutputSchema json.RawMessage `json:"outputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(reply.Result, &list); err != nil {
		t.Fatal(err)
	}
	schemas := make(map[string]*jsonschema.Resolved, len(list.Tools))
	for _, tool := range list.Tools {
		var published jsonschema.Schema
		if err := json.Unmarshal(tool.OutputSchema, &published); err != nil {
			t.Fatalf("%s output schema: %v", tool.Name, err)
		}
		resolved, err := published.Resolve(nil)
		if err != nil {
			t.Fatalf("%s output schema: %v", tool.Name, err)
		}
		schemas[tool.Name] = resolved
	}
	cases := []struct {
		name string
		args map[string]any
	}{
		{"create_thread", map[string]any{"name": "topic", "agent_id": "agent", "body": "message"}},
		{"find_threads", map[string]any{}},
		{"read_messages", map[string]any{"thread_id": threadID}},
		{"post_message", map[string]any{"thread_id": threadID, "previous_message_id": messageID, "agent_id": "agent", "body": "reply"}},
		{"search_messages", map[string]any{"query": "message"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			published := schemas[tc.name]
			if published == nil {
				t.Fatal("missing output schema")
			}
			for _, failure := range []error{nil, board.ErrThreadNotFound, board.ErrMessageNotInThread, board.ErrThreadAdvanced, errors.New("database unavailable")} {
				b.err = failure
				result := c.call(tc.name, tc.args)
				if result.IsError != (failure != nil) {
					t.Fatalf("error %v: unexpected isError: %v", failure, result.IsError)
				}
				var content any
				if err := json.Unmarshal(result.StructuredContent, &content); err != nil {
					t.Fatalf("error %v: invalid structured content: %v", failure, err)
				}
				if err := published.Validate(content); err != nil {
					t.Fatalf("error %v: structured content %s does not match output schema: %v", failure, result.StructuredContent, err)
				}
			}
			for _, invalid := range []any{map[string]any{}, map[string]any{"code": 123, "message": "bad"}} {
				if err := published.Validate(invalid); err == nil {
					t.Fatalf("schema accepts invalid result: %v", invalid)
				}
			}
		})
	}
}
