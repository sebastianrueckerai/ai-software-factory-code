package digest_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// stepWide is 20 lines of 8,600 bytes each, 172,000 bytes.
func stepWide() string { return strings.Repeat(strings.Repeat("w", 8_599)+"\n", 20) }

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
	// refuseOnce answers the first call with the gateway's refusal of a prompt past the window
	refuseOnce bool
}

func (m *stepModel) Digest(_ context.Context, taskID, thread, ask, text string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, taskID+"|"+thread+"|"+ask+"|"+text)
	if m.refuseOnce {
		m.refuseOnce = false
		return "", &policy.Refusal{Decision: gateway.RefusedContext, Reason: "the prompt is past the model's context window"}
	}
	if m.reply != nil {
		return m.reply(text), m.err
	}
	return m.answer, m.err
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
	// workerStatus, when set, answers every worker request with it
	workerStatus int

	window       int
	windowStatus int
	windowSeen   []string
	gatewayURL   string
}

// newU4Env is a world at minute 100 with card t1410 running a session in pod p1, and cards t1411
// (no session) and t1412 (done).
func newU4Env(t *testing.T) *stepEnv {
	t.Helper()
	e := &stepEnv{digestWorld: newDigest(t, 100, nil), kube: kubetest.New(t), window: 100_000,
		files: map[string]string{"docs/plan.md": stepPlanText, "docs/long.md": stepLong(), "docs/wide.md": stepWide()}}
	worker := httptest.NewServer(http.HandlerFunc(e.serveWorker))
	t.Cleanup(worker.Close)
	gw := httptest.NewServer(http.HandlerFunc(e.serveWindow))
	t.Cleanup(gw.Close)
	e.gatewayURL = gw.URL
	_, port, _ := net.SplitHostPort(worker.Listener.Addr().String())
	e.kube.Put("/api/v1/namespaces/"+stepNs+"/pods/"+stepPod, `{"status":{"phase":"Running","podIP":"127.0.0.1"}}`)
	e.runner = e.stepRunner(t, port)
	e.task(kernel.Task{ID: "t1411", Kind: "agent", Repository: "sf/app", IssueNumber: 1411, Status: "running", Track: policy.TrackDirect, CreatedAt: e.start})
	e.task(kernel.Task{ID: "t1412", Kind: "agent", Repository: "sf/app", IssueNumber: 1412, Status: "done", Track: policy.TrackDirect, CreatedAt: e.start})
	if err := e.pg.PutLiveSession(t.Context(), factoryd.LiveSession{TaskID: cardID, SessionID: "s1", Namespace: stepNs, Pod: stepPod, MessageToken: stepToken}); err != nil {
		t.Fatal(err)
	}
	return e
}

// stepRunner is the world's runner built again with the fake kube, the worker on port.
func (e *stepEnv) stepRunner(t *testing.T, port string) *factoryd.Runner {
	t.Helper()
	dir, host, kport := closingKube(t, e.kube)
	old := kube.SaDirForTest(dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", host)
	t.Setenv("KUBERNETES_SERVICE_PORT", kport)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           e.gatewayURL,
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return e.v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return e.v, true, nil },
		Workflows:            noWorkflows{},
	}
	r, err := factoryd.NewRunner(cfg, e.pg, k, e.f, nil, e.objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(port)
	r.SetTestEndpoints(p, "http://forgejo-http.forgejo.svc.cluster.local:3000")
	return r
}

// serveWorker is the pod's worker: POST /size and POST /file read a workspace file.
func (e *stepEnv) serveWorker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Connection", "close")
	b, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	e.workerIn = append(e.workerIn, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
	status := e.workerStatus
	e.mu.Unlock()
	var in struct{ Path string }
	_ = json.Unmarshal(b, &in)
	switch {
	case status != 0:
		http.Error(w, "the worker is down", status)
	case in.Path == "old.png":
		http.NotFound(w, r)
	case in.Path == "/etc/hostname":
		http.Error(w, "/etc/hostname is outside the workspace", http.StatusForbidden)
	case in.Path == "docs/big.md" && r.URL.Path == "/size":
		io.WriteString(w, "100000000")
	case in.Path == "docs/odd.md" && r.URL.Path == "/size":
		io.WriteString(w, "many")
	case in.Path == "docs/grown.md" && r.URL.Path == "/size":
		io.WriteString(w, "10")
	case in.Path == "docs/grown.md":
		io.WriteString(w, strings.Repeat("g", 10+(4<<10)+1))
	default:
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
}

// serveWindow is the gateway's GET /v1/window/{alias}.
func (e *stepEnv) serveWindow(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Connection", "close")
	e.mu.Lock()
	e.windowSeen = append(e.windowSeen, r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get(gateway.HeaderFactoryTask))
	status, window := e.windowStatus, e.window
	e.mu.Unlock()
	if status != 0 {
		http.Error(w, "the gateway has no window", status)
		return
	}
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

// closingKube is a TLS proxy before the fake API server that closes every connection after its response,
// so a test inside a synctest bubble leaves no idle connection whose goroutine waits on the real network
// and keeps the bubble's clock from moving. It answers the service-account directory, host and port that
// point a client at the proxy.
func closingKube(t *testing.T, k *kubetest.Server) (dir, host, port string) {
	t.Helper()
	target, err := url.Parse(k.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true} // #nosec G402 -- a test proxy to the fake API server
	proxy.ModifyResponse = func(r *http.Response) error {
		r.Header.Set("Connection", "close")
		return nil
	}
	srv := httptest.NewTLSServer(proxy)
	t.Cleanup(srv.Close)
	dir = t.TempDir()
	token, err := os.ReadFile(filepath.Join(k.Dir, "token"))
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	for name, b := range map[string][]byte{"token": token, "ca.crt": cert} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	host, port, _ = net.SplitHostPort(srv.Listener.Addr().String())
	return dir, host, port
}
