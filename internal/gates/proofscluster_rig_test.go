package gates_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// cluster is a fake API server behind the runner's Kubernetes client. A
// pod the runner creates goes to the phase and the log the next script
// names; with no script left it runs and its log ends at once.
type proofsCluster struct {
	api  *kubetest.Server
	kube *kube.InClusterKube

	mu      sync.Mutex
	scripts []proofsPodScript
	pods    []string          // the pods created, by name
	labels  map[string]string // the labels of each pod, by path
	// listsFail is how many listings of a task's pods the API server still answers with a 500
	listsFail int
}

// proofsPodScript is what becomes of one pod: its status object and its log.
type proofsPodScript struct {
	status string
	log    string
	refuse string // the API server's refusal to create the pod, with its message
}

// proofsRuns is a script of a pod that runs, with log as its log.
func proofsRuns(log string) proofsPodScript {
	return proofsPodScript{status: `{"phase":"Running","podIP":"127.0.0.1"}`, log: log}
}

func newProofsCluster(t *testing.T) *proofsCluster {
	t.Helper()
	c := &proofsCluster{api: kubetest.New(t), labels: map[string]string{}}
	old := kube.SaDirForTest(c.api.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", c.api.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", c.api.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	tr := k.HTTP.Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	k.HTTP.Transport = &proofsPodPlacer{next: tr, c: c}
	c.kube = k
	return c
}

// script queues what becomes of the next pods created, one script each.
func (c *proofsCluster) script(s ...proofsPodScript) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scripts = append(c.scripts, s...)
}

// created is the names of the pods created so far.
func (c *proofsCluster) created() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.pods...)
}

// podSpec is the spec the runner posted for pod name.
func (c *proofsCluster) podSpec(name string) map[string]any {
	for _, rq := range c.api.Requests() {
		if rq.Method != http.MethodPost || !strings.HasSuffix(rq.Path, "/pods") {
			continue
		}
		var o map[string]any
		if json.Unmarshal(rq.Body, &o) == nil && o["metadata"].(map[string]any)["name"] == name {
			return o["spec"].(map[string]any)
		}
	}
	return nil
}

// proofsPodPlacer is the scheduler: a pod created gets its script's status and log.
type proofsPodPlacer struct {
	next http.RoundTripper
	c    *proofsCluster
}

var proofsPodsPath = regexp.MustCompile(`^/api/v1/namespaces/([^/]+)/pods$`)

func (p *proofsPodPlacer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && proofsPodsPath.MatchString(req.URL.Path) && strings.Contains(req.URL.Query().Get("labelSelector"), "factory.ai/task=") {
		p.c.mu.Lock()
		fail := p.c.listsFail > 0
		if fail {
			p.c.listsFail--
		}
		p.c.mu.Unlock()
		if fail {
			body := `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"InternalError","code":500,"message":"the pod list broke"}`
			return &http.Response{StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		}
	}
	if req.Method == http.MethodPost && proofsPodsPath.MatchString(req.URL.Path) {
		p.c.mu.Lock()
		refused := len(p.c.scripts) > 0 && p.c.scripts[0].refuse != ""
		var message string
		if refused {
			message, p.c.scripts = p.c.scripts[0].refuse, p.c.scripts[1:]
		}
		p.c.mu.Unlock()
		if refused {
			body, _ := json.Marshal(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": http.StatusForbidden, "message": message})
			return &http.Response{StatusCode: http.StatusForbidden, Status: "403 Forbidden", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
		}
	}
	resp, err := p.next.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || resp.StatusCode != http.StatusCreated {
		return resp, err
	}
	m := proofsPodsPath.FindStringSubmatch(req.URL.Path)
	if m == nil {
		return resp, err
	}
	reqs := p.c.api.Requests()
	var body struct {
		Metadata struct {
			Name   string
			Labels map[string]string
		} `json:"metadata"`
	}
	if json.Unmarshal(reqs[len(reqs)-1].Body, &body) != nil {
		return resp, err
	}
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	p.c.pods = append(p.c.pods, body.Metadata.Name)
	s := proofsRuns("")
	if len(p.c.scripts) > 0 {
		s, p.c.scripts = p.c.scripts[0], p.c.scripts[1:]
	}
	path := req.URL.Path + "/" + body.Metadata.Name
	labels, _ := json.Marshal(body.Metadata.Labels)
	p.c.labels[path] = string(labels)
	p.c.api.Put(path, g6podObject(body.Metadata.Name, string(labels), s.status))
	p.c.api.SetLog(path, s.log)
	return resp, nil
}

// g6podObject is a pod's object with its labels, so a selector finds it.
func g6podObject(name, labels, status string) string {
	return `{"metadata":{"name":"` + name + `","labels":` + labels + `},"status":` + status + `}`
}

// proofsWorker is the proofs pod's worker: it takes POST /proofs and
// records the bearer and the list.
type proofsWorker struct {
	mu     sync.Mutex
	status int
	proofs int // the status of POST /proofs when not 0
	auth   []string
	lists  []string
}

func newProofsWorker(t *testing.T, r *factoryd.Runner) *proofsWorker {
	t.Helper()
	w := &proofsWorker{status: http.StatusNoContent}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		w.mu.Lock()
		defer w.mu.Unlock()
		status := w.status
		if req.URL.Path == "/proofs" {
			w.auth = append(w.auth, req.Header.Get("Authorization"))
			w.lists = append(w.lists, string(bytes.TrimSpace(b)))
			if w.proofs != 0 {
				status = w.proofs
			}
		}
		rw.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	r.SetTestEndpoints(srv.Listener.Addr().(*net.TCPAddr).Port, "http://forgejo-http.forgejo.svc.cluster.local:3000")
	return w
}
