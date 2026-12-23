package digest_test

import (
	"context"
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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

const (
	stepNs       = "factory-agents-x"
	stepPod      = "p1"
	stepToken    = "msg-tok"
	stepPlanText = "Plan\nStore card first, page card second.\n"
)

// stepLong is 900 lines of exactly 100 bytes each, 90,000 bytes, with a fact on line 1 and another
// among the last 50.
func stepLong() string {
	var b strings.Builder
	for i := 1; i <= 900; i++ {
		line := fmt.Sprintf("line %d", i)
		switch i {
		case 1:
			line = "FACT-first " + line
		case 890:
			line = "FACT-last " + line
		}
		fmt.Fprintf(&b, "%-99s\n", line)
	}
	return b.String()
}

// stepFacts is the stub model: it answers the FACT words its input holds, the digest so far among
// them, each once.
func stepFacts(text string) string {
	var facts []string
	for _, w := range strings.Fields(text) {
		if strings.HasPrefix(w, "FACT-") && !slices.Contains(facts, w) {
			facts = append(facts, w)
		}
	}
	return "facts: " + strings.Join(facts, " ")
}

// stepModel is the small model: the gateway's window is read over HTTP by the real operator
// model, the call itself is scripted.
type stepModel struct {
	*factoryd.OperatorModel
	mu    sync.Mutex
	calls []string
	// answer is every call's answer; reply, when set, answers from the call's text
	answer string
	reply  func(text string) string
	err    error
	// refuses, when set, says which calls err answers; nil is every call
	refuses func(text string) bool
}

func (m *stepModel) Digest(_ context.Context, taskID, thread, ask, text string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, taskID+"|"+thread+"|"+ask+"|"+text)
	err := m.err
	if m.refuses != nil && !m.refuses(text) {
		err = nil
	}
	if m.reply != nil {
		return m.reply(text), err
	}
	return m.answer, err
}

// stepEnv is a runner whose kube is a fake API server holding the pod of card t1410's session, whose
// pod address leads to a worker that serves the workspace files, and whose small model's window is
// read from a gateway that serves it.
type stepEnv struct {
	*digestWorld
	runner *factoryd.Runner
	kube   *kubetest.Server

	mu       sync.Mutex
	files    map[string]string
	workerIn []string

	window     int
	windowSeen []string
	gatewayURL string
}

// newU4Env is a world at minute 100 with card t1410 running a session in pod p1.
func newU4Env(t *testing.T) *stepEnv {
	t.Helper()
	e := &stepEnv{digestWorld: newDigest(t, 100, nil), kube: kubetest.New(t), window: 100_000,
		files: map[string]string{"docs/plan.md": stepPlanText, "docs/long.md": stepLong(), "docs/empty.md": "", "docs/logo.png": "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"}}
	worker := httptest.NewServer(http.HandlerFunc(e.serveWorker))
	t.Cleanup(worker.Close)
	gw := httptest.NewServer(http.HandlerFunc(e.serveWindow))
	t.Cleanup(gw.Close)
	e.gatewayURL = gw.URL
	_, port, _ := net.SplitHostPort(worker.Listener.Addr().String())
	e.kube.Put("/api/v1/namespaces/"+stepNs+"/pods/"+stepPod, `{"status":{"phase":"Running","podIP":"127.0.0.1"}}`)
	e.runner = e.stepRunner(t, port)
	if err := e.pg.PutLiveSession(t.Context(), sessionfacts.LiveSession{TaskID: cardID, SessionID: "s1", Namespace: stepNs, Pod: stepPod, MessageToken: stepToken}); err != nil {
		t.Fatal(err)
	}
	return e
}

// stepRunner is the world's runner built again with the fake kube, the worker on port.
func (e *stepEnv) stepRunner(t *testing.T, port string) *factoryd.Runner {
	t.Helper()
	old := kube.SaDirForTest(e.kube.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", e.kube.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", e.kube.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	cfg := e.runnerConfig()
	cfg.GatewayURL = e.gatewayURL
	cfg.WorkerPort, _ = strconv.Atoi(port)
	r, err := factoryd.NewRunner(cfg, e.pg, k, e.f, nil, e.objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(r.WaitRungs)
	return r
}

// serveWorker is the pod's worker: POST /size and POST /file read a workspace file.
func (e *stepEnv) serveWorker(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	e.workerIn = append(e.workerIn, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
	e.mu.Unlock()
	var in struct{ Path string }
	_ = json.Unmarshal(b, &in)
	body, ok := e.files[in.Path]
	switch {
	case !ok:
		http.Error(w, "no file "+in.Path+" in the workspace", http.StatusNotFound)
	case r.URL.Path == "/size":
		io.WriteString(w, strconv.Itoa(len(body)))
	default:
		io.WriteString(w, body)
	}
}

// serveWindow is the gateway's GET /v1/window/{alias}.
func (e *stepEnv) serveWindow(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.windowSeen = append(e.windowSeen, r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get(gateway.HeaderFactoryTask))
	window := e.window
	e.mu.Unlock()
	fmt.Fprintf(w, `{"window":%d}`, window)
}

// model is the small model with the gateway's window and the scripted answers.
func (e *stepEnv) model(window int, answer string) *stepModel {
	e.mu.Lock()
	e.window = window
	e.mu.Unlock()
	return &stepModel{OperatorModel: &factoryd.OperatorModel{GatewayURL: e.gatewayURL, Token: "gw-token"}, answer: answer}
}

// digest posts body to the runner's digest door and answers its status and trimmed body.
func (e *stepEnv) digest(m factoryd.Digester, body string) (int, string) {
	e.t.Helper()
	rr := httptest.NewRecorder()
	e.runner.DigestHandler(m)(rr, httptest.NewRequest(http.MethodPost, "/internal/digest", strings.NewReader(body)))
	return rr.Code, strings.TrimSpace(rr.Body.String())
}

func (e *stepEnv) in(taskID, path, ask string) string {
	b, _ := json.Marshal(map[string]string{"task_id": taskID, "path": path, "ask": ask})
	return string(b)
}
