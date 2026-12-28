package gates_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// podCluster is a fake API server behind the runner's Kubernetes client. A
// pod the runner creates goes to the phase and the log the next script
// names; with no script left it runs and its log ends at once.
type podCluster struct {
	api  *kubetest.Server
	kube *kube.InClusterKube

	mu      sync.Mutex
	scripts []podScript
	pods    []string          // the pods created, by name
	labels  map[string]string // the labels of each pod, by path
	// logDelay is how long each pod's log takes to answer: the pod's run
	logDelay time.Duration
	// listsFail is how many listings of a task's pods the API server still answers with a 500
	listsFail int
	// stuck: a pod's deletion is taken and the pod stays, as one a
	// finalizer holds terminating
	stuck bool
}

// podScript is what becomes of one pod: its status object and its log.
type podScript struct {
	status string
	log    string
	refuse string // the API server's refusal to create the pod, with its message
	code   int    // the status of the refusal, 403 for 0
}

// podRuns is a script of a pod that runs, with log as its log.
func podRuns(log string) podScript {
	return podScript{status: `{"phase":"Running","podIP":"127.0.0.1"}`, log: log}
}

func newPodCluster(t *testing.T) *podCluster {
	t.Helper()
	c := &podCluster{api: kubetest.New(t), labels: map[string]string{}}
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
	k.HTTP.Transport = &podPlacer{next: tr, c: c}
	c.kube = k
	return c
}

// script queues what becomes of the next pods created, one script each.
func (c *podCluster) script(s ...podScript) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scripts = append(c.scripts, s...)
}

// created is the names of the pods created so far.
func (c *podCluster) created() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.pods...)
}

// spec is the JSON of the spec the runner posted for the n-th pod created.
func (c *podCluster) spec(n int) string {
	b, _ := json.Marshal(c.podSpec(c.created()[n]))
	return string(b)
}

// podSpec is the spec the runner posted for pod name.
func (c *podCluster) podSpec(name string) map[string]any {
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

// podPlacer is the scheduler: a pod created gets its script's status and log.
type podPlacer struct {
	next http.RoundTripper
	c    *podCluster
}

var podsPath = regexp.MustCompile(`^/api/v1/namespaces/([^/]+)/pods$`)

func (p *podPlacer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && podsPath.MatchString(req.URL.Path) && strings.Contains(req.URL.Query().Get("labelSelector"), "factory.ai/task=") {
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
	if req.Method == http.MethodPost && podsPath.MatchString(req.URL.Path) {
		p.c.mu.Lock()
		refused := len(p.c.scripts) > 0 && p.c.scripts[0].refuse != ""
		var message string
		code := http.StatusForbidden
		if refused {
			code = cmp.Or(p.c.scripts[0].code, code)
			message, p.c.scripts = p.c.scripts[0].refuse, p.c.scripts[1:]
		}
		p.c.mu.Unlock()
		if refused {
			body, _ := json.Marshal(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": http.StatusText(code), "code": code, "message": message})
			return &http.Response{StatusCode: code, Status: http.StatusText(code), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
		}
	}
	if req.Method == http.MethodDelete && strings.Contains(req.URL.Path, "/pods/") {
		p.c.mu.Lock()
		stuck := p.c.stuck
		p.c.mu.Unlock()
		if stuck {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"kind":"Pod","apiVersion":"v1"}`)), Request: req}, nil
		}
	}
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/log") {
		p.c.mu.Lock()
		d := p.c.logDelay
		p.c.mu.Unlock()
		time.Sleep(d)
	}
	resp, err := p.next.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || resp.StatusCode != http.StatusCreated {
		return resp, err
	}
	m := podsPath.FindStringSubmatch(req.URL.Path)
	if m == nil {
		return resp, err
	}
	sent := sentBody(req)
	var body struct {
		Metadata struct {
			Name   string
			Labels map[string]string
		} `json:"metadata"`
	}
	if json.Unmarshal(sent, &body) != nil {
		return resp, err
	}
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	p.c.pods = append(p.c.pods, body.Metadata.Name)
	s := podRuns("")
	if len(p.c.scripts) > 0 {
		s, p.c.scripts = p.c.scripts[0], p.c.scripts[1:]
	}
	path := req.URL.Path + "/" + body.Metadata.Name
	labels, _ := json.Marshal(body.Metadata.Labels)
	p.c.labels[path] = string(labels)
	p.c.api.Put(path, podObject(body.Metadata.Name, string(labels), s.status))
	p.c.api.SetLog(path, s.log)
	return resp, nil
}

// podObject is a pod's object with its labels, so a selector finds it.
func podObject(name, labels, status string) string {
	return `{"metadata":{"name":"` + name + `","labels":` + labels + `},"status":` + status + `}`
}

// sentBody is the body req sent, read again: the fake API server's last
// request may be another goroutine's by the time the response is back.
func sentBody(req *http.Request) []byte {
	if req.GetBody == nil {
		return nil
	}
	rc, err := req.GetBody()
	if err != nil {
		return nil
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return b
}
