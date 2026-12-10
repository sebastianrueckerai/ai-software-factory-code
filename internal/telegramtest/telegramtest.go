// Package telegramtest is a fake Telegram Bot API over HTTP for tests: the
// four methods the factory calls (getMe, setWebhook, sendMessage,
// editMessageText) under /bot<token>/<method>, each request kept as it
// arrived, and refusals a test sets per chat or for every call. A sent
// message gets the next message id, from 1.
//
// It does not check the token, rate limits by itself or deliver updates.
package telegramtest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Server is one fake Bot API.
type Server struct {
	// URL is the API's base, the Telegram client's BaseURL.
	URL string

	t         testing.TB
	srv       *httptest.Server
	mu        sync.Mutex
	username  string
	nextID    int64
	requests  []Request
	refuse    map[string]Refusal
	refuseAll *Refusal
}

// Request is one call the server received.
type Request struct {
	Method    string // getMe, setWebhook, sendMessage or editMessageText
	Token     string
	Chat      string
	MessageID int64
	Text      string
	// Button and ButtonURL are the one inline link button, empty for none.
	Button    string
	ButtonURL string
	// Webhook and Secret are setWebhook's url and secret_token.
	Webhook string
	Secret  string
}

// Line is the request in one line: the method, then what it carried.
func (r Request) Line() string {
	var b strings.Builder
	b.WriteString(r.Method)
	switch r.Method {
	case "setWebhook":
		fmt.Fprintf(&b, " %s %s", r.Webhook, r.Secret)
	case "sendMessage":
		fmt.Fprintf(&b, " %s %s", r.Chat, r.Text)
	case "editMessageText":
		fmt.Fprintf(&b, " %s %d %s", r.Chat, r.MessageID, r.Text)
	}
	if r.Button != "" {
		fmt.Fprintf(&b, " %s %s", r.Button, r.ButtonURL)
	}
	return b.String()
}

// Refusal is the API's refusal of a call: the HTTP status, its words and,
// for a rate limit, the retry_after it names.
type Refusal struct {
	Status      int
	Description string
	RetryAfter  int
}

// New starts a fake API for the test, closed when it ends.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, username: "factory_bot", refuse: map[string]Refusal{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

// Close stops the server; a call after it fails at the connection.
func (s *Server) Close() { s.srv.Close() }

// SetBotName sets the username getMe answers.
func (s *Server) SetBotName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.username = name
}

// RefuseChat makes every sendMessage to chat answer with r.
func (s *Server) RefuseChat(chat string, r Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse[chat] = r
}

// RefuseAll makes every call answer with r.
func (s *Server) RefuseAll(r Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseAll = &r
}

// Requests are the calls received so far, oldest first.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Lines are the calls received so far as Request.Line shows them.
func (s *Server) Lines() []string {
	var out []string
	for _, r := range s.Requests() {
		out = append(out, r.Line())
	}
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var p struct {
		ChatID      any    `json:"chat_id"`
		MessageID   int64  `json:"message_id"`
		Text        string `json:"text"`
		URL         string `json:"url"`
		SecretToken string `json:"secret_token"`
		ReplyMarkup *struct {
			Keyboard [][]struct {
				Text string `json:"text"`
				URL  string `json:"url"`
			} `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		s.t.Errorf("telegramtest: the body of %s is not JSON: %v", r.URL.Path, err)
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/bot")
	token, method, _ := strings.Cut(rest, "/")
	if !ok || r.Method != http.MethodPost {
		s.t.Errorf("telegramtest: unexpected request %s %s", r.Method, r.URL.Path)
		reply(w, http.StatusNotFound, `{"ok":false,"description":"Not Found"}`)
		return
	}
	req := Request{Method: method, Token: token, MessageID: p.MessageID, Text: p.Text, Webhook: p.URL, Secret: p.SecretToken}
	if p.ChatID != nil {
		req.Chat = fmt.Sprint(p.ChatID)
	}
	if p.ReplyMarkup != nil && len(p.ReplyMarkup.Keyboard) > 0 && len(p.ReplyMarkup.Keyboard[0]) > 0 {
		req.Button, req.ButtonURL = p.ReplyMarkup.Keyboard[0][0].Text, p.ReplyMarkup.Keyboard[0][0].URL
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if s.refuseAll != nil {
		refusal(w, *s.refuseAll)
		return
	}
	switch method {
	case "getMe":
		reply(w, http.StatusOK, fmt.Sprintf(`{"ok":true,"result":{"username":%q}}`, s.username))
	case "setWebhook", "editMessageText":
		reply(w, http.StatusOK, `{"ok":true,"result":true}`)
	case "sendMessage":
		if r, ok := s.refuse[req.Chat]; ok {
			refusal(w, r)
			return
		}
		s.nextID++
		reply(w, http.StatusOK, fmt.Sprintf(`{"ok":true,"result":{"message_id":%d}}`, s.nextID))
	default:
		s.t.Errorf("telegramtest: unexpected method %s", method)
		reply(w, http.StatusNotFound, `{"ok":false,"description":"Not Found"}`)
	}
}

func refusal(w http.ResponseWriter, r Refusal) {
	out := map[string]any{"ok": false, "error_code": r.Status, "description": r.Description}
	if r.RetryAfter > 0 {
		out["parameters"] = map[string]int{"retry_after": r.RetryAfter}
	}
	b, _ := json.Marshal(out)
	reply(w, r.Status, string(b))
}

func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body) // the client reads what arrives
}
