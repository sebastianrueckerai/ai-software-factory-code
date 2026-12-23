package agentdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Window is the context window the fake gateway serves for every alias,
// the answer to a client's window ask.
const Window = 128000

// Recorded is one chat call as it crossed the wire: the literal POST body
// plus the task and purpose headers the gateway bills by.
type Recorded struct {
	Raw     []byte
	Task    string
	Purpose string
}

// Gateway is an in-process stand-in for the real model gateway. It records
// every /v1/chat/completions POST verbatim and answers with the scripted
// content — as a completion for unstreamed requests, as an SSE stream ending
// on [DONE] for streamed ones, as the arguments of the tool a request
// forces — so the real client completes its call.
type Gateway struct {
	URL     string
	content string
	srv     *httptest.Server
	mu      sync.Mutex
	recs    []Recorded
}

// labelAnswer answers a label post with a choice and a noul that both sit
// at 0.51: below the bounds the policy gives label steps, so the capture
// records the chat request that follows a doubtful label.
var labelAnswer = []byte(`{"answers":{"label":{"choice":"small","probabilities":{"small":0.51},"noul":0.51}},"usage":{"input_tokens":1}}`)

func NewGateway(content string) *Gateway {
	g := &Gateway{content: content}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	g.URL = g.srv.URL
	return g
}

func (g *Gateway) Close() { g.srv.Close() }

// Bodies returns the recorded calls in the order they crossed the wire.
func (g *Gateway) Bodies() []Recorded {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]Recorded, len(g.recs))
	copy(out, g.recs)
	return out
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	// the window ask is no chat call: it is not recorded, and the served
	// window and the fake's model behind the alias answer it
	if strings.HasPrefix(r.URL.Path, "/v1/window/") {
		json.NewEncoder(w).Encode(struct { // #nosec G104 -- a handler whose write fails has no reader to tell
			Window int    `json:"window"`
			Model  string `json:"model"`
		}{Window, "fake/" + strings.TrimPrefix(r.URL.Path, "/v1/window/")})
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	label := false
	g.mu.Lock()
	g.recs = append(g.recs, Recorded{Raw: raw, Task: r.Header.Get("X-Factory-Task"), Purpose: r.Header.Get("X-Factory-Purpose")})
	if r.URL.Path == "/v1/systemone" {
		label = true
	}
	g.mu.Unlock()
	if label {
		w.Header().Set("Content-Type", "application/json")
		// below every bound the policy sets, so the chat request follows
		_, _ = w.Write(labelAnswer)
		return
	}
	var req struct {
		Stream     bool            `json:"stream"`
		ToolChoice json.RawMessage `json:"tool_choice"`
	}
	stream := json.Unmarshal(raw, &req) == nil && req.Stream
	// a forced tool is an object that names it; "required" names none
	var forced struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	_ = json.Unmarshal(req.ToolChoice, &forced)
	w.Header().Set("Content-Type", "application/json")
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	w.WriteHeader(http.StatusOK)
	message := map[string]any{"content": g.content}
	if name := forced.Function.Name; name != "" {
		message = map[string]any{"content": nil, "tool_calls": []any{map[string]any{"index": 0, "id": "call_1", "type": "function",
			"function": map[string]any{"name": name, "arguments": g.content}}}}
	}
	if stream {
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": message}}})
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		fmt.Fprint(w, "data: [DONE]\n\n")
		return
	}
	answer, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": message}}})
	w.Write(answer) // #nosec G104 -- a handler whose write fails has no reader to tell
}

// PNG is a one-pixel PNG, the image every look's capture shows its model.
func PNG() ([]byte, error) {
	var b bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 210, G: 120, B: 30, A: 255})
	if err := png.Encode(&b, img); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
