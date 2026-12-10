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

// fakeWorkerEndpoint is a worker's message endpoint answering status. It
// records POST /message's text, POST /push's token and POST /proofs's
// list; onPush runs at each POST /push, and a token taken (204) lets a
// log held at tokenLogs go on. Like the worker's handler, it builds each
// message's prompt from its step and text, and answers 400 when the
// profile cannot render the text.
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

func reads(from, n int) string {
	var s string
	for i := from; i < from+n; i++ {
		s += envLine(harness.Event{Kind: harness.EventToolCall,
			Detail: map[string]any{"tool": "read", "status": "completed", "args": map[string]any{"filePath": fmt.Sprint("/w/", i, ".go")}}}) + "\n"
	}
	return s
}

func commands(from, n int) string { return commandsAt(from, n, time.Time{}) }

// commandsAt are commands the pod stamped at.
func commandsAt(from, n int, at time.Time) string {
	var s string
	for i := from; i < from+n; i++ {
		s += envLine(harness.Event{Kind: harness.EventCommand, Time: at, Detail: map[string]any{"command": fmt.Sprint("ls ", i), "exit": 0}}) + "\n"
	}
	return s
}

// withoutWipAsks drops the interim push's /wip asks from the endpoint's
// texts: one runs at every check-in, racing the check-in's own message,
// so the texts' order around it is nothing a test wants to pin.
func withoutWipAsks(texts []string) []string {
	return slices.DeleteFunc(slices.Clone(texts), func(s string) bool { return s == "POST /wip " })
}

func pushRequestLine(commit string) string {
	return pushAskLine(commit, 1)
}

// pushAskLine is the worker's push request at its ask's own ordinal: a
// re-ask after a refused push asks at a higher ordinal for a fresh token.
func pushAskLine(commit string, own int) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "push", Push: &harness.PushRequest{Commit: commit, Own: own}})
	return string(b)
}

// writeMints are the write tokens minted so far.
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

// stoppedWorker is what a worker prints after its SIGTERM: it commits its
// work in progress, asks for the push token, pushes and reports.
func stoppedWorker(task string) string { return stoppedWorkerAt(task, "c-wip") }

// stoppedWorkerAt is stoppedWorker with its work in progress at commit.
func stoppedWorkerAt(task, commit string) string {
	return sigtermLogs + pushRequestLine(commit) + "\n" + tokenLogs + pushedLine(commit) + "\n" +
		resultLine(false, "stopped; work in progress pushed to factory/"+task+" at "+commit) + "\n"
}
