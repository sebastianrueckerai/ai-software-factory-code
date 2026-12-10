// Package discordtest is a fake Discord API over HTTP for tests: the calls
// of the factory's connect and notification flow (the OAuth2 token
// exchange, the user's identity, the DM channel, a channel message sent and
// edited), each request kept as it arrived, and refusals a test sets per
// channel, for the DM or for every call. A DM channel is dm-1, dm-2, ...
// and a sent message m-1, m-2, ...
//
// It does not check the client's secrets, the scopes or the state.
package discordtest

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Server is one fake Discord API.
type Server struct {
	// URL is the API's base, the Discord client's BaseURL.
	URL string

	t         testing.TB
	srv       *httptest.Server
	mu        sync.Mutex
	user      string
	dms       int
	messages  int
	requests  []Request
	refuse    map[string]Refusal
	refuseDM  *Refusal
	refuseAll *Refusal
}

// Request is one call the server received.
type Request struct {
	Method      string
	Path        string
	Auth        string // the Authorization header
	ContentType string
	Body        string
	Form        url.Values // the parsed body of a form post
}

// Line is the request in one line: the call, its Authorization header and
// its body, a form's grant type and code in place of it.
func (r Request) Line() string {
	line := r.Method + " " + r.Path
	if r.Auth != "" {
		line += " " + r.Auth
	}
	if r.Form != nil {
		return line + " " + r.Form.Get("grant_type") + " " + r.Form.Get("code")
	}
	if r.Body != "" {
		line += " " + strings.TrimSpace(r.Body)
	}
	return line
}

// Refusal is Discord's refusal of a call: the HTTP status, its message
// and, for a rate limit, the Retry-After header's seconds.
type Refusal struct {
	Status     int
	Message    string
	RetryAfter int
	// Raw is the body sent as it is, in place of the JSON message (a
	// gateway's HTML page, say).
	Raw string
}

// New starts a fake API for the test, closed when it ends. The user it
// identifies has the id 42.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, user: "42", refuse: map[string]Refusal{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

// RefuseChannel makes every message sent to channel answer with r.
func (s *Server) RefuseChannel(channel string, r Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse[channel] = r
}

// RefuseDM makes the opening of a DM channel answer with r (nil: it opens).
func (s *Server) RefuseDM(r *Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseDM = r
}

// RefuseAll makes every call answer with r (nil: they answer as usual).
func (s *Server) RefuseAll(r *Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseAll = r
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
	b, _ := io.ReadAll(r.Body)
	req := Request{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization"),
		ContentType: r.Header.Get("Content-Type"), Body: string(b)}
	if req.ContentType == "application/x-www-form-urlencoded" {
		req.Form, _ = url.ParseQuery(req.Body)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if s.refuseAll != nil {
		refuse(w, *s.refuseAll)
		return
	}
	switch parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/"); {
	case r.Method == "POST" && r.URL.Path == "/oauth2/token":
		reply(w, `{"access_token":"user-token"}`)
	case r.Method == "GET" && r.URL.Path == "/users/@me":
		reply(w, fmt.Sprintf(`{"id":%q,"username":"ste"}`, s.user))
	case r.Method == "POST" && r.URL.Path == "/users/@me/channels":
		if s.refuseDM != nil {
			refuse(w, *s.refuseDM)
			return
		}
		s.dms++
		reply(w, fmt.Sprintf(`{"id":"dm-%d"}`, s.dms))
	case r.Method == "POST" && len(parts) == 3 && parts[0] == "channels" && parts[2] == "messages":
		if ref, ok := s.refuse[parts[1]]; ok {
			refuse(w, ref)
			return
		}
		s.messages++
		reply(w, fmt.Sprintf(`{"id":"m-%d"}`, s.messages))
	case r.Method == "PATCH" && len(parts) == 4 && parts[0] == "channels" && parts[2] == "messages":
		reply(w, fmt.Sprintf(`{"id":%q}`, parts[3]))
	default:
		s.t.Errorf("discordtest: unexpected request %s %s", r.Method, r.URL.Path)
		refuse(w, Refusal{Status: http.StatusNotFound, Message: "Unknown"})
	}
}

func refuse(w http.ResponseWriter, r Refusal) {
	if r.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(r.RetryAfter))
	}
	body := r.Raw
	if body == "" {
		w.Header().Set("Content-Type", "application/json")
		body = fmt.Sprintf(`{"message":%q}`, r.Message)
	}
	w.WriteHeader(r.Status)
	_, _ = io.WriteString(w, body)
}

func reply(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}
