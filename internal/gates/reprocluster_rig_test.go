package gates_test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// g8cluster is a fake API server behind the runner's Kubernetes client. A pod the runner creates
// gets the status and the log of the next script; with no script left it runs and its log ends.
type g8cluster struct {
	api  *kubetest.Server
	kube *kube.InClusterKube

	mu      sync.Mutex
	scripts []g8script
	pods    []string
}

// g8script is what becomes of one pod: its status object and its log.
type g8script struct {
	status string
	log    string
}

// g8reports is a script of a pod that runs and reports exit and output as a reproduction run.
func g8reports(exit int, output string) g8script {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "repro", Repro: &harness.Repro{Exit: exit, Output: output}})
	// the worker ends every line it prints
	return g8script{status: `{"phase":"Running","podIP":"127.0.0.1"}`, log: string(b) + "\n"}
}

func g8newCluster(t *testing.T) *g8cluster {
	t.Helper()
	c := &g8cluster{api: kubetest.New(t)}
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
	k.HTTP.Transport = &g8podPlacer{next: tr, c: c}
	c.kube = k
	return c
}

// script queues what becomes of the next pods created, one script each.
func (c *g8cluster) script(s ...g8script) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scripts = append(c.scripts, s...)
}

// created is how many pods were created so far.
func (c *g8cluster) created() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pods)
}

// spec is the JSON of the spec the runner posted for the n-th pod created.
func (c *g8cluster) spec(n int) string {
	c.mu.Lock()
	name := c.pods[n]
	c.mu.Unlock()
	for _, rq := range c.api.Requests() {
		if rq.Method != http.MethodPost || !strings.HasSuffix(rq.Path, "/pods") {
			continue
		}
		var o map[string]any
		if json.Unmarshal(rq.Body, &o) == nil && o["metadata"].(map[string]any)["name"] == name {
			b, _ := json.Marshal(o["spec"])
			return string(b)
		}
	}
	return ""
}

// g8podPlacer is the scheduler: a pod created gets its script's status and log.
type g8podPlacer struct {
	next http.RoundTripper
	c    *g8cluster
}

var g8podsPath = regexp.MustCompile(`^/api/v1/namespaces/([^/]+)/pods$`)

func (p *g8podPlacer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := p.next.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || resp.StatusCode != http.StatusCreated || !g8podsPath.MatchString(req.URL.Path) {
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
	s := g8script{status: `{"phase":"Running","podIP":"127.0.0.1"}`}
	if len(p.c.scripts) > 0 {
		s, p.c.scripts = p.c.scripts[0], p.c.scripts[1:]
	}
	path := req.URL.Path + "/" + body.Metadata.Name
	labels, _ := json.Marshal(body.Metadata.Labels)
	p.c.api.Put(path, `{"metadata":{"name":"`+body.Metadata.Name+`","labels":`+string(labels)+`},"status":`+s.status+`}`)
	p.c.api.SetLog(path, s.log)
	return resp, nil
}

// g8podRig is the rig with its runner on the cluster, a task that has a reproduction command.
func g8podRig(t *testing.T, change func(*kernel.Task)) (*rig, *g8cluster) {
	t.Helper()
	r := newRig(t, nil)
	c := g8newCluster(t)
	r.cfg.Cluster = r.pg
	runner, err := factoryd.NewRunner(r.cfg, r.pg, c.kube, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, r.gateway.supervisor())
	if err != nil {
		t.Fatal(err)
	}
	r.runner = runner
	r.card(func(tk *kernel.Task) {
		tk.ReproCommand = "go test ./internal/x -run TestY"
		if change != nil {
			change(tk)
		}
	})
	return r, c
}
