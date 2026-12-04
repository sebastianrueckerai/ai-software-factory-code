// Package fakemodel writes the answers of a scripted chat completions
// server in the OpenAI wire format: the one the harness streams and
// factoryd's typed calls read.
package fakemodel

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// model is the name every answer carries: a scripted model has none of
// its own, and no reader of the answer goes by it.
const model = "factory-main"

// Answer writes one completion: streamed as server-sent events when the
// caller asked for a stream, one JSON body otherwise. A tool set answers
// a call of it with args as its arguments; plain text ends the session. n
// numbers the call's id.
func Answer(w http.ResponseWriter, stream bool, n int, tool string, args any, text string) {
	usage := map[string]any{"prompt_tokens": 120, "completion_tokens": 45, "total_tokens": 165}
	delta, message, finish := any(map[string]any{"role": "assistant", "content": text}),
		map[string]any{"role": "assistant", "content": text}, "stop"
	if tool != "" {
		b, _ := json.Marshal(args)
		call := map[string]any{"index": 0, "id": fmt.Sprintf("call_%d", n), "type": "function",
			"function": map[string]any{"name": tool, "arguments": string(b)}}
		delta, finish = map[string]any{"role": "assistant", "tool_calls": []any{call}}, "tool_calls"
		message["tool_calls"] = []any{call}
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "cmpl", "object": "chat.completion", "created": 1, "model": model, // #nosec G104 -- a caller that hung up fails on its short body
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}}, "usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range []map[string]any{
		{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}},
		{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, "usage": usage},
	} {
		chunk["id"], chunk["object"], chunk["created"], chunk["model"] = "cmpl", "chat.completion.chunk", 1, model
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}
