// Package workertest is a fake of the agent-worker's message endpoint,
// the HTTP API a session dials on its pod's IP: the brief and the proof
// list it is given, the messages and workspace tools it is asked to run,
// and the push and record calls of a session's ends. It answers every
// post with one status, 204, or a tool's or push's scripted answer, and
// records what arrived.
package workertest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// Server is the fake worker endpoint of one runner.
type Server struct {
	mu     sync.Mutex
	posts  []string
	steps  []string
	briefs []string
	tools  []string
	srv    *httptest.Server

	onPush func()
	onTool func(name string, args map[string]any) (int, string)
	onWip  func() (string, []byte)
	// started answers /brief/due 409: the worker waits for no brief
	started bool
	t       testing.TB
}

// post is one request's body as the worker's handler reads it.
type post struct {
	Step     string         `json:"step"`
	Text     string         `json:"text"`
	Token    string         `json:"token"`
	Session  string         `json:"session"`
	Record   string         `json:"record"`
	Handover string         `json:"handover"`
	Name     string         `json:"name"`
	Summary  string         `json:"summary"`
	Args     map[string]any `json:"args"`
}

// New starts the fake. Its port is the WorkerPort a test gives the
// runner's configuration.
func New(t testing.TB) *Server {
	s := &Server{t: t}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	// No keep-alives: a session in a synctest bubble cannot carry a
	// connection's idle reader in an IO wait across a bubble wait.
	s.srv.Config.SetKeepAlivesEnabled(false)
	s.srv.Start()
	t.Cleanup(s.srv.Close)
	return s
}

// Port is the port the fake answers on.
func (s *Server) Port() int {
	_, port, _ := strings.Cut(s.srv.Listener.Addr().String(), ":")
	n, _ := strconv.Atoi(port)
	return n
}

// OnPush runs run at every POST /push before the answer.
func (s *Server) OnPush(run func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onPush = run
}

// OnTool answers the workspace tools with what it returns and records
// every ask as the tool's name with its JSON arguments.
func (s *Server) OnTool(answer func(name string, args map[string]any) (int, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onTool = answer
}

// OnWip answers every POST /wip with the commit and the git bundle it
// returns, as the worker's staging hands its work in progress over: the
// runner reads the commit from the answer's Wip-Commit header (the
// production wipCommitHeader) and the bundle from the body. Without an
// answer the fake keeps its default: 204, nothing to ship.
func (s *Server) OnWip(answer func() (string, []byte)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onWip = answer
}

// Started has the worker answer that its start waits for no brief.
func (s *Server) Started() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = true
}

// Posts is every request as "METHOD /path" with its token, session,
// record, handover, name and summary joined to the message's text.
func (s *Server) Posts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.posts...)
}

// Steps is the prompt step of the messages, in order.
func (s *Server) Steps() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.steps...)
}

// Briefs is the raw body of the brief pushes.
func (s *Server) Briefs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.briefs...)
}

// Tools is every workspace ask as the tool's name with its JSON arguments.
func (s *Server) Tools() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.tools...)
}

func (s *Server) serve(w http.ResponseWriter, req *http.Request) {
	var in post
	b, _ := io.ReadAll(req.Body)
	_ = json.Unmarshal(b, &in)
	// the worker builds the step's prompt again before the harness sees
	// the message: a text the step's profile cannot render is 400
	refused := ""
	if req.Method == http.MethodPost && req.URL.Path == "/message" {
		if _, err := prompts.Build(in.Step, in.Text); err != nil {
			refused = err.Error()
		}
	}
	s.mu.Lock()
	s.posts = append(s.posts, req.Method+" "+req.URL.Path+" "+in.Text+in.Token+in.Session+in.Record+in.Handover+in.Name+in.Summary)
	switch req.URL.Path {
	case "/brief":
		s.briefs = append(s.briefs, string(b))
	case "/message":
		s.steps = append(s.steps, in.Step)
	}
	onTool := s.onTool
	onPush := s.onPush
	onWip := s.onWip
	started := s.started
	s.mu.Unlock()
	if started && req.URL.Path == harness.BriefDuePath {
		http.Error(w, "started", http.StatusConflict)
		return
	}
	if refused != "" {
		http.Error(w, refused, http.StatusBadRequest)
		return
	}
	if req.URL.Path == "/tool" {
		if args, err := json.Marshal(in.Args); err == nil {
			s.mu.Lock()
			s.tools = append(s.tools, in.Name+" "+string(args))
			s.mu.Unlock()
		}
		code, body := http.StatusOK, `{"output":"","cut":false}`
		if onTool != nil {
			code, body = onTool(in.Name, in.Args)
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
		return
	}
	if req.URL.Path == "/push" && onPush != nil {
		onPush()
	}
	if req.URL.Path == "/wip" && onWip != nil {
		commit, bundle := onWip()
		w.Header().Set("Wip-Commit", commit)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bundle)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
