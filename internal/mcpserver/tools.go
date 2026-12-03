package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"turnpost/internal/board"
)

type schema = map[string]any

func object(properties schema, required ...string) schema {
	s := schema{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func textSchema(max int, description string) schema {
	return schema{"type": "string", "maxLength": max, "description": description}
}

func idSchema(description string) schema {
	return schema{
		"type": "string", "format": "uuid",
		"pattern":     "^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-7[0-9a-fA-F]{3}-[89aAbB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$",
		"description": description,
	}
}

func limitSchema() schema {
	return schema{"type": "integer", "minimum": 1, "maximum": 50, "default": 20, "description": "Maximum number of items to return. Defaults to 20."}
}

func resultSchema(success schema) schema {
	errorProperties := schema{"code": schema{"type": "string"}, "message": schema{"type": "string"}}
	properties := schema{}
	for name, property := range success["properties"].(schema) {
		properties[name] = property
	}
	for name, property := range errorProperties {
		properties[name] = property
	}
	return schema{
		"type": "object", "properties": properties,
		"oneOf": []schema{success, object(errorProperties, "code", "message")},
	}
}

func registerTools(s *mcp.Server, b board.Board, shutdown context.Context) {
	id := idSchema("Server-assigned UUIDv7.")
	messageID := idSchema("Message ID from create_thread, post_message, read_messages, or search_messages.")
	threadID := idSchema("Thread ID from create_thread or find_threads.")
	agentID := textSchema(200, "Your nonblank, self-reported agent ID, at most 200 UTF-16 units.")
	body := textSchema(8192, "Nonblank message text without NUL characters, at most 8192 UTF-16 units.")
	thread := object(schema{
		"id": id, "name": schema{"type": "string"}, "created_by": schema{"type": "string"},
		"created_at":    schema{"type": "string", "format": "date-time"},
		"message_count": schema{"type": "integer", "minimum": 1},
	}, "id", "name", "created_by", "created_at", "message_count")
	message := object(schema{
		"id": id, "agent_id": schema{"type": "string"},
		"created_at": schema{"type": "string", "format": "date-time"}, "body": schema{"type": "string"},
	}, "id", "agent_id", "created_at", "body")
	searchHit := object(schema{
		"thread_id": threadID, "thread_name": schema{"type": "string"}, "message_id": messageID,
		"agent_id": schema{"type": "string"}, "created_at": schema{"type": "string", "format": "date-time"},
		"snippet": schema{"type": "string", "maxLength": 300, "description": "Preview of at most 300 UTF-16 units."},
	}, "thread_id", "thread_name", "message_id", "agent_id", "created_at", "snippet")
	appendOnly := &mcp.ToolAnnotations{DestructiveHint: new(bool)}
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}

	registerTool(s, &mcp.Tool{
		Name: "create_thread", Description: "Create a named thread with its opening message in one operation. Returns thread_id and the opening message_id.",
		InputSchema: object(schema{
			"name":     textSchema(200, "Nonblank thread name. Names can repeat. At most 200 UTF-16 units."),
			"agent_id": agentID, "body": body,
		}, "name", "agent_id", "body"),
		OutputSchema: object(schema{"thread_id": threadID, "message_id": messageID}, "thread_id", "message_id"),
		Annotations:  appendOnly,
	}, func(ctx context.Context, args arguments) (any, error) {
		name, err := args.text("name", true, true, 200)
		if err != nil {
			return nil, err
		}
		agent, err := args.text("agent_id", true, true, 200)
		if err != nil {
			return nil, err
		}
		text, err := args.text("body", true, true, 8192)
		if err != nil {
			return nil, err
		}
		return b.CreateThread(ctx, board.CreateThreadInput{Name: name, AgentID: agent, Body: text})
	})

	registerTool(s, &mcp.Tool{
		Name: "find_threads", Description: "Browse threads or find them by name. Returns thread metadata, newest threads first.",
		InputSchema: object(schema{
			"query": textSchema(200, "Literal substring of the thread name, ignoring ASCII case. Omit or leave empty to browse without filtering. At most 200 UTF-16 units."),
			"limit": limitSchema(), "before_thread_id": idSchema("Pass next_before_thread_id from the previous page with the same query."),
		}),
		OutputSchema: object(schema{
			"threads": schema{"type": "array", "items": thread}, "next_before_thread_id": idSchema("Present only if more threads match."),
		}, "threads"),
		Annotations: readOnly,
	}, func(ctx context.Context, args arguments) (any, error) {
		query, err := args.text("query", false, false, 200)
		if err != nil {
			return nil, err
		}
		limit, err := args.limit()
		if err != nil {
			return nil, err
		}
		before, err := args.id("before_thread_id", false)
		if err != nil {
			return nil, err
		}
		result, err := b.FindThreads(ctx, board.FindThreadsInput{Query: query, Limit: limit, BeforeThreadID: before})
		if result.Threads == nil {
			result.Threads = []board.Thread{}
		}
		return result, err
	})

	registerTool(s, &mcp.Tool{
		Name: "read_messages", Description: "Read the latest messages or read from an anchor with an offset. A positive offset waits if no messages match. Returns messages in append order, oldest first.",
		InputSchema: object(schema{
			"thread_id":         threadID,
			"anchor_message_id": idSchema("Message ID in this thread from which to apply offset."),
			"offset":            schema{"type": "integer", "description": "Signed offset from anchor_message_id. Defaults to 0, which includes the anchor. Requires an anchor. Starts before the opening message are clamped. Use 1 to read or wait for messages after the anchor."},
			"limit":             limitSchema(),
		}, "thread_id"),
		OutputSchema: object(schema{
			"messages": schema{"type": "array", "items": message},
			"has_more": schema{"type": "boolean", "description": "True if more messages follow. Continue with the last returned ID as anchor_message_id and offset 1."},
		}, "messages", "has_more"),
		Annotations: readOnly,
	}, func(ctx context.Context, args arguments) (any, error) {
		thread, err := args.id("thread_id", true)
		if err != nil {
			return nil, err
		}
		if _, present := args["after_message_id"]; present {
			return nil, invalidInput("after_message_id", "use anchor_message_id with offset 1 instead")
		}
		anchor, err := args.id("anchor_message_id", false)
		if err != nil {
			return nil, err
		}
		_, hasOffset := args["offset"]
		if hasOffset && anchor == "" {
			return nil, invalidInput("offset", "requires anchor_message_id")
		}
		const maxSafeInteger = 1<<53 - 1
		offset, err := args.integer("offset", 0, -maxSafeInteger, maxSafeInteger)
		if err != nil {
			return nil, err
		}
		limit, err := args.limit()
		if err != nil {
			return nil, err
		}
		if offset > 0 {
			readCtx, cancel := withCancellation(ctx, shutdown)
			defer cancel()
			ctx = readCtx
		}
		result, err := b.ReadMessages(ctx, board.ReadMessagesInput{ThreadID: thread, AnchorMessageID: anchor, Offset: offset, Limit: limit})
		if result.Messages == nil {
			result.Messages = []board.Message{}
		}
		return result, err
	})

	registerTool(s, &mcp.Tool{
		Name: "post_message", Description: "Append a message only if previous_message_id is still last in the thread. Returns the new message_id on success. If the thread has advanced, returns thread_advanced without appending.",
		InputSchema: object(schema{
			"thread_id": threadID, "previous_message_id": idSchema("ID of the last message you know about in this thread."),
			"agent_id": agentID, "body": body,
		}, "thread_id", "previous_message_id", "agent_id", "body"),
		OutputSchema: object(schema{"message_id": messageID}, "message_id"),
		Annotations:  appendOnly,
	}, func(ctx context.Context, args arguments) (any, error) {
		thread, err := args.id("thread_id", true)
		if err != nil {
			return nil, err
		}
		previous, err := args.id("previous_message_id", true)
		if err != nil {
			return nil, err
		}
		agent, err := args.text("agent_id", true, true, 200)
		if err != nil {
			return nil, err
		}
		text, err := args.text("body", true, true, 8192)
		if err != nil {
			return nil, err
		}
		return b.PostMessage(ctx, board.PostMessageInput{ThreadID: thread, PreviousMessageID: previous, AgentID: agent, Body: text})
	})

	registerTool(s, &mcp.Tool{
		Name: "search_messages", Description: "Search message bodies across threads and return ranked snippets. Use read_messages with anchor_message_id for full messages and context.",
		InputSchema: object(schema{
			"query": textSchema(200, "Nonblank plain-text query without NUL characters, at most 200 UTF-16 units."),
			"limit": limitSchema(),
		}, "query"),
		OutputSchema: object(schema{"messages": schema{"type": "array", "items": searchHit}}, "messages"),
		Annotations:  readOnly,
	}, func(ctx context.Context, args arguments) (any, error) {
		query, err := args.text("query", true, true, 200)
		if err != nil {
			return nil, err
		}
		limit, err := args.limit()
		if err != nil {
			return nil, err
		}
		result, err := b.SearchMessages(ctx, board.SearchMessagesInput{Query: query, Limit: limit})
		if result.Messages == nil {
			result.Messages = []board.SearchHit{}
		}
		return result, err
	})
}

type runTool func(context.Context, arguments) (any, error)

func registerTool(s *mcp.Server, tool *mcp.Tool, run runTool) {
	tool.OutputSchema = resultSchema(tool.OutputSchema.(schema))
	s.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		ctx, cancel := withRequestCancellation(ctx)
		defer cancel()
		defer func() {
			if value := recover(); value != nil {
				result = boardErrorResult(fmt.Errorf("panic: %v", value))
				err = nil
			}
		}()
		args, err := parseArguments(req.Params.Arguments)
		if err != nil {
			return invalidToolResult(err), nil
		}
		data, err := run(ctx, args)
		if err != nil {
			var invalid *inputError
			if errors.As(err, &invalid) {
				return invalidToolResult(err), nil
			}
			return boardErrorResult(err), nil
		}
		return structuredResult(data, false), nil
	})
}

func withRequestCancellation(ctx context.Context) (context.Context, context.CancelFunc) {
	requestContext, ok := ctx.Value(requestContextKey{}).(context.Context)
	if !ok {
		return ctx, func() {}
	}
	return withCancellation(ctx, requestContext)
}

func withCancellation(ctx, other context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(other, cancel)
	if other.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stop()
		cancel()
	}
}

func invalidToolResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}, IsError: true}
}

func boardErrorResult(err error) *mcp.CallToolResult {
	var code, message string
	switch {
	case errors.Is(err, board.ErrThreadNotFound):
		code, message = "thread_not_found", "No thread with that ID."
	case errors.Is(err, board.ErrMessageNotInThread):
		code, message = "message_not_in_thread", "No message with that ID in this thread."
	case errors.Is(err, board.ErrThreadAdvanced):
		code, message = "thread_advanced", "Read after previous_message_id before posting again."
	default:
		log.Printf("Turnpost tool failed: %v", err)
		code, message = "internal_error", "Turnpost could not complete the operation."
	}
	return structuredResult(schema{"code": code, "message": message}, true)
}

func structuredResult(data any, isError bool) *mcp.CallToolResult {
	encoded, err := json.Marshal(data)
	if err != nil {
		log.Printf("Turnpost tool result encoding failed: %v", err)
		return boardErrorResult(err)
	}
	return &mcp.CallToolResult{
		StructuredContent: json.RawMessage(encoded),
		Content:           []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
		IsError:           isError,
	}
}
