package roll_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

const (
	grCode      = "sf/code"
	grRegistry  = "git.example/sf/"
	grNamespace = "factory"
)

// grDigest is the sha256 digest whose 64 hex digits are all c.
func grDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

var (
	grOld, grNew       = grDigest("0"), grDigest("1")
	grRunner           = grDigest("2")
	grWorkerOld        = grDigest("3")
	grBase, grFakeProv = grDigest("5"), grDigest("6")
	grGate             = grDigest("7")
)

// grPins are the digests the code repository's manifests pin: factoryd's own
// image and the gateway's (one image, two Deployments), the worker, the runner,
// the sandbox base, the gate (in factoryd's env and in the factory's own gate's
// Deployment) and the fake provider.
type grPins struct{ factoryd, gateway, worker, runner, base, gate, fake string }

func grOldPins() grPins {
	return grPins{factoryd: grOld, gateway: grOld, worker: grWorkerOld, runner: grRunner, base: grBase, gate: grGate, fake: grFakeProv}
}

// files are the manifests under k8s/ that pin p, as main CI writes them.
func (p grPins) files() map[string]string {
	return map[string]string{
		"k8s/factoryd.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: factoryd
spec:
  template:
    spec:
      containers:
      - name: factoryd
        image: ` + grRegistry + `factory-gateway@` + p.factoryd + `
        env:
        - name: CI_RUNNER_IMAGE
          value: ` + grRegistry + `ci-runner@` + p.runner + `
        - name: WORKER_IMAGE
          value: ` + grRegistry + `opencode-worker@` + p.worker + `
        - name: SANDBOX_BASE_IMAGE
          value: ` + grRegistry + `sandbox-base@` + p.base + `
        - name: GATE_IMAGE
          value: ` + grRegistry + `gate@` + p.gate + `
`,
		"k8s/deployment.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: factory-gateway
spec:
  template:
    spec:
      containers:
      - name: gateway
        image: ` + grRegistry + `factory-gateway@` + p.gateway + `
`,
		"k8s/fake-provider.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: fake-provider
spec:
  template:
    spec:
      containers:
      - name: fake-provider
        image: ` + grRegistry + `fake-provider@` + p.fake + `
`,
		"k8s/gate-factory.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: gate
  namespace: factory-agents-gate-factory
spec:
  template:
    spec:
      containers:
      - name: gate
        image: ` + grRegistry + `gate@` + p.gate + `
`,
	}
}

// grDeployment is a Deployment Flux applied at applied, carrying image and the
// env values, whose new ReplicaSet became available at ready ("" while it still rolls).
func grDeployment(applied, ready, image string, env ...string) string {
	var vars []string
	for _, e := range env {
		vars = append(vars, fmt.Sprintf(`{"name":"X","value":%q}`, e))
	}
	conditions := ""
	if ready != "" {
		conditions = fmt.Sprintf(`{"type":"Progressing","status":"True","reason":"NewReplicaSetAvailable","lastUpdateTime":%q}`, ready)
	}
	return fmt.Sprintf(`{"metadata":{"managedFields":[{"manager":"kubectl","time":"2020-01-01T00:00:00Z"},{"manager":"kustomize-controller","time":%q}]},`+
		`"spec":{"template":{"spec":{"containers":[{"image":%q,"env":[%s]}]}}},"status":{"conditions":[%s]}}`,
		applied, image, strings.Join(vars, ","), conditions)
}

func grT(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

// grWatch is a RollWatcher on a fake Forgejo holding the code repository, a
// fake API server holding its Deployments and a real store. Run goes on a
// turnstile: each of its steps starts when the test lets one through, and
// step answers once the step is over.
type grWatch struct {
	t       *testing.T
	f       *forgetest.Forgejo
	c       *forge.Forgejo
	api     *kubetest.Server
	s       *factoryd.PGStore
	reader  func(name string) map[string]grPoint
	logs    *bytes.Buffer
	turn    chan struct{}
	arrived chan struct{}
	mu      sync.Mutex
	quit    chan struct{}
	done    chan struct{}
}

func newGrWatch(t *testing.T, timeout time.Duration) *grWatch {
	t.Helper()
	return newGrWatchOn(t, timeout, grOldPins().files())
}

// newGrWatchOn is newGrWatch on a repository that starts with files.
func newGrWatchOn(t *testing.T, timeout time.Duration, files map[string]string) *grWatch {
	t.Helper()
	w := &grWatch{t: t, turn: make(chan struct{}), arrived: make(chan struct{}), logs: &bytes.Buffer{}}
	w.f = forgetest.New(t)
	w.f.AddUser(grProjectsUser, "projects-pw")
	w.f.AddToken(grProjectsToken, grProjectsUser)
	w.f.AddRepo(grCode, files)
	w.f.Grant(grCode, w.f.BotUser, "write")
	w.f.Grant(grCode, grProjectsUser, "read")
	proxy := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/commits") {
			quit := w.quitChan()
			select {
			case w.arrived <- struct{}{}:
			case <-quit:
				return
			}
			select {
			case <-w.turn:
			case <-quit:
				return
			}
		}
		httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: strings.TrimPrefix(w.f.URL, "http://")}).ServeHTTP(rw, r)
	}))
	t.Cleanup(proxy.Close)
	w.c = &forge.Forgejo{BaseURL: proxy.URL, PublicURL: "https://git.example", BotUser: w.f.BotUser, BotPassword: w.f.BotPassword, ProjectsToken: grProjectsToken}
	w.api = kubetest.New(t)
	w.s, _ = grStore(t, map[string]string{"demo": grRepo})
	log.SetOutput(w.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	t.Cleanup(w.halt)
	w.start(timeout)
	return w
}

func (w *grWatch) quitChan() chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.quit
}

// start runs a fresh watcher, on fresh metrics, until halt, and answers once it
// has reached its first commit query.
func (w *grWatch) start(timeout time.Duration) {
	m, reader := grMetrics(w.t)
	w.reader = func(name string) map[string]grPoint { return grHistograms(w.t, reader, name) }
	w.mu.Lock()
	w.quit, w.done = make(chan struct{}), make(chan struct{})
	quit, done := w.quit, w.done
	w.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-quit
		cancel()
	}()
	watcher := w.watcher(m, timeout)
	go func() {
		defer close(done)
		watcher.Run(ctx)
	}()
	<-w.arrived
}

// halt stops the running watcher and waits for it.
func (w *grWatch) halt() {
	w.mu.Lock()
	quit, done := w.quit, w.done
	w.mu.Unlock()
	select {
	case <-quit:
	default:
		close(quit)
	}
	<-done
}

// restart stops the watcher and starts another on the same store: factoryd
// booting again.
func (w *grWatch) restart(timeout time.Duration) {
	w.t.Helper()
	w.halt()
	w.start(timeout)
}

// watcher is a RollWatcher of the rig, on its own metrics.
func (w *grWatch) watcher(m *telemetry.Metrics, timeout time.Duration) *roll.RollWatcher {
	return &roll.RollWatcher{Forgejo: w.c, Owner: "sf", Repo: "code", Branch: "main", Token: grProjectsToken, Namespace: grNamespace,
		Kube: grKubeOn(w.t, w.api), Store: w.s, Metrics: m, Poll: time.Nanosecond, Timeout: timeout}
}

// step lets the watcher through one step and answers when it has finished it.
func (w *grWatch) step() {
	w.t.Helper()
	w.turn <- struct{}{}
	<-w.arrived
}

func (w *grWatch) steps(n int) {
	w.t.Helper()
	for range n {
		w.step()
	}
}

// deploy sets what the fake API server holds of Deployment name.
func (w *grWatch) deploy(name, body string) {
	w.api.Put("/apis/apps/v1/namespaces/"+grNamespace+"/deployments/"+name, body)
}

// roll commits pins on main, answering the commit; run says when its push run was created.
func (w *grWatch) roll(p grPins, run string) string {
	w.t.Helper()
	sha := w.f.Commit(grCode, "main", "roll", p.files())
	if run != "" {
		w.f.AddRun(grCode, forgetest.Run{CommitSHA: sha, Event: "push", Status: "success", Created: grT(run)})
	}
	return sha
}

// rows are the rolls the store holds, by sha/image.
func (w *grWatch) rows() map[string]factoryd.Roll {
	w.t.Helper()
	rs, err := w.s.DB().Query(`SELECT sha, image, deployment, pushed_at, applied_at, live_at FROM rolls`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rs.Close()
	out := map[string]factoryd.Roll{}
	for rs.Next() {
		var r factoryd.Roll
		if err := rs.Scan(&r.SHA, &r.Image, &r.Deployment, &r.PushedAt, &r.AppliedAt, &r.LiveAt); err != nil {
			w.t.Fatal(err)
		}
		r.PushedAt, r.AppliedAt, r.LiveAt = r.PushedAt.UTC(), r.AppliedAt.UTC(), r.LiveAt.UTC()
		out[r.SHA+"/"+r.Image] = r
	}
	return out
}

// reads are the requests the fake API server received for Deployment name.
func (w *grWatch) reads(name string) int {
	n := 0
	for _, r := range w.api.Requests() {
		if strings.HasSuffix(r.Path, "/deployments/"+name) {
			n++
		}
	}
	return n
}

type grPoint struct {
	Count uint64
	Sum   float64
}

// grHistograms maps each attribute set of histogram name to its count and sum.
func grHistograms(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]grPoint {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]grPoint{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			h, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				t.Fatalf("%s: unexpected %T", name, m.Data)
			}
			for _, dp := range h.DataPoints {
				out[dp.Attributes.Encoded(attribute.DefaultEncoder())] = grPoint{dp.Count, dp.Sum}
			}
		}
	}
	return out
}
