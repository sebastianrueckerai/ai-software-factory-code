package factoryd

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// The helpers of the session's worker endpoint and its log lines, shared
// by the tests that still drive a live session from internal/factoryd:
// the session part's fresh suite in internal/session holds the behaviours
// these once tested one to one.

type fakeWorkerEndpoint struct {
	mu     sync.Mutex
	status int
	auth   []string
	texts  []string
	// steps and models are the prompt step and the model of the messages,
	// in order
	steps  []string
	models []string
	briefs []string // the raw body of each POST /brief
	lists  []string // the raw body of each POST /proofs
	onPush func()
	// onTool answers POST /tool with its status and body; tools records
	// every ask as the tool's name with its args
	onTool func(name string, args map[string]any) (int, string)
	tools  []string
	// messageSeen carries one signal per POST /message: a test that
	// waits on it observes the worker's posts by synchronization, not
	// by polling its texts. nil: no signal is sent.
	messageSeen chan struct{}
}

func (f *fakeWorkerEndpoint) start(t *testing.T, r *Runner) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Step     string         `json:"step"`
			Text     string         `json:"text"`
			Model    string         `json:"model"`
			Token    string         `json:"token"`
			Session  string         `json:"session"`
			Record   string         `json:"record"`
			Handover string         `json:"handover"`
			Name     string         `json:"name"`
			Args     map[string]any `json:"args"`
		}
		b, _ := io.ReadAll(req.Body)
		json.Unmarshal(b, &in)
		// the worker builds the step's prompt again before the harness
		// sees the message: a text the step's profile cannot render is 400
		refused := ""
		if req.Method == http.MethodPost && req.URL.Path == "/message" {
			if _, err := prompts.Build(in.Step, in.Text); err != nil {
				refused = err.Error()
			}
		}
		f.mu.Lock()
		f.auth = append(f.auth, req.Header.Get("Authorization"))
		f.texts = append(f.texts, req.Method+" "+req.URL.Path+" "+in.Text+in.Token+in.Session+in.Record+in.Handover+in.Name)
		if req.URL.Path == "/message" {
			f.steps = append(f.steps, in.Step)
			f.models = append(f.models, in.Model)
		}
		switch req.URL.Path {
		case "/brief":
			f.briefs = append(f.briefs, string(b))
		case "/proofs":
			f.lists = append(f.lists, string(b))
		}
		status := f.status
		if req.Method == http.MethodPost && req.URL.Path == "/message" && f.messageSeen != nil {
			select {
			case f.messageSeen <- struct{}{}:
			default:
			}
		}
		f.mu.Unlock()
		if refused != "" {
			http.Error(w, refused, http.StatusBadRequest)
			return
		}
		if req.URL.Path == "/tool" {
			if args, err := json.Marshal(in.Args); err == nil {
				f.mu.Lock()
				f.tools = append(f.tools, in.Name+" "+string(args))
				f.mu.Unlock()
			}
			code, body := http.StatusOK, `{"output":"","cut":false}`
			if f.onTool != nil {
				f.mu.Lock()
				code, body = f.onTool(in.Name, in.Args)
				f.mu.Unlock()
			}
			w.WriteHeader(code)
			io.WriteString(w, body)
			return
		}
		if req.URL.Path == "/push" {
			if f.onPush != nil {
				f.onPush()
			}
			if kube, ok := r.kube.(*fakeKube); ok && status == http.StatusNoContent {
				kube.takeToken.Do(func() { close(kube.tokenTaken) })
			}
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	r.workerPort, _ = strconv.Atoi(port)
}

func threeReads() string {
	var lines []string
	for i := 0; i < 3; i++ {
		lines = append(lines, envLine(harness.Event{Kind: harness.EventToolCall, Time: time.Now(),
			Detail: map[string]any{"tool": "read", "status": "completed", "args": map[string]any{"filePath": "/w/a.go"}, "args_sha256": "h1"}}))
	}
	return strings.Join(lines, "\n") + "\n"
}

const readNudge = "You repeated the same call three times (read). Change approach, then continue."

func reads(from, n int) string {
	var s string
	for i := from; i < from+n; i++ {
		s += envLine(harness.Event{Kind: harness.EventToolCall,
			Detail: map[string]any{"tool": "read", "status": "completed", "args": map[string]any{"filePath": fmt.Sprint("/w/", i, ".go")}}}) + "\n"
	}
	return s
}

func commands(from, n int) string { return commandsAt(from, n, time.Time{}) }

func commandsAt(from, n int, at time.Time) string {
	var s string
	for i := from; i < from+n; i++ {
		s += envLine(harness.Event{Kind: harness.EventCommand, Time: at, Detail: map[string]any{"command": fmt.Sprint("ls ", i), "exit": 0}}) + "\n"
	}
	return s
}

func withoutWipAsks(texts []string) []string {
	return slices.DeleteFunc(slices.Clone(texts), func(s string) bool { return s == "POST /wip " })
}

func pushRequestLine(commit string) string {
	return pushAskLine(commit, 1)
}

func pushAskLine(commit string, own int) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "push", Push: &harness.PushRequest{Commit: commit, Own: own}})
	return string(b)
}

func writeMints(h *forgejoHub) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, call := range h.calls {
		if strings.Contains(call, " write:repository ") {
			out = append(out, call)
		}
	}
	return out
}

func stoppedWorker(task string) string { return stoppedWorkerAt(task, "c-wip") }

func stoppedWorkerAt(task, commit string) string {
	return sigtermLogs + pushRequestLine(commit) + "\n" + tokenLogs + pushedLine(commit) + "\n" +
		resultLine(false, "stopped; work in progress pushed to factory/"+task+" at "+commit) + "\n"
}

func watchStop(t *testing.T, runner *Runner, kube *fakeKube) (*fakeWorkerEndpoint, func() []string) {
	var mu sync.Mutex
	var order []string
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, what)
	}
	kube.onDeletePod = func() { note("delete pod") }
	worker := &fakeWorkerEndpoint{status: http.StatusNoContent, onPush: func() { note("POST /push") }}
	worker.start(t, runner)
	return worker, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(order)
	}
}
