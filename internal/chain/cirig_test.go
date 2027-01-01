package chain_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

const (
	ciCode      = "sf/code"
	ciInfra     = "sf/infra"
	ciPrefix    = "factory-agents-ci-"
	ciRunnerPod = "ci-runner"
	ciRegSecret = "ci-runner-registration"
	ciImage     = "reg/runner@sha256:abc"
	ciFactoryd  = "reg/factory-gateway@sha256:def"
	ciGitBase   = "http://forgejo-http.forgejo.svc.cluster.local:3000"
	ciNodeIP    = "198.51.100.1/32"
	gib         = int64(1) << 30
	mib         = int64(1) << 20
)

// ciRig is the CI spawner's world: the real Kubernetes client against a
// fake API server with one roomy node, a fake Forgejo holding the code
// repository and its CI user, and a fake Hetzner project for build VMs.
// run starts the spawner in a bubble whose clock the test moves: a poll
// comes every minute from 2000-01-01T00:00:00Z.
type ciRig struct {
	t       *testing.T
	api     *kubetest.Server
	kube    *kube.InClusterKube
	kubeOut *ciFaults
	fj      *forgetest.Forgejo
	forgejo *forge.Forgejo
	fjOut   *ciFaults
	cloud   *hcloudtest.Cloud
	hc      *hcloud.Client
	reg     *cloudres.Memory
	bao     *ciBao
	logs    *syncBuffer

	mu       sync.Mutex
	repos    []factoryd.CIRepo
	reposErr error

	// cfg is the spawner's configuration before run; Repos and Placer are
	// the rig's
	cfg   chain.CIConfig
	vmMax int
	// noMachines starts the spawner as on a base without build machines
	noMachines bool
	// metrics are the build VMs' meter; nil is the no-op one
	metrics *telemetry.Metrics
	// raiseAccounts takes what the sweeps of the store accounts left (onAccounts)
	raiseAccounts func(ctx context.Context, holds []chain.RunnerHold, clean bool, now time.Time) error
	// before runs on the spawner before Run starts
	before []func(s *chain.CISpawner)
	// placer, when set, completes the spawner's placer before Run starts
	placer func(p *factoryd.Placer)

	spawner   *chain.CISpawner
	builds    *chain.BuildVMs
	collector *cloudres.Collector
	cancel    context.CancelFunc
}

func newCIRig(t *testing.T) *ciRig {
	t.Helper()
	r := &ciRig{t: t, logs: &syncBuffer{}, vmMax: 2}
	r.api = kubetest.New(t)
	old := kube.SaDirForTest(r.api.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", r.api.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", r.api.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	r.kubeOut = &ciFaults{next: noKeepAlive(k.HTTP.Transport), after: r.apiServer}
	k.HTTP.Transport = r.kubeOut
	r.kube = k
	r.api.Put("/api/v1/namespaces/factory/secrets/forgejo-registry",
		`{"type":"kubernetes.io/dockerconfigjson","data":{".dockerconfigjson":"`+base64.StdEncoding.EncodeToString([]byte(`{"auths":{}}`))+`"}}`)
	r.node("n1", "100Gi", "8", "16Gi", "[]")
	r.api.Put("/apis/apps/v1/namespaces/factory/deployments/factoryd", `{"spec":{"template":{"spec":{"containers":[{"image":"`+ciFactoryd+`"}]}}}}`)

	r.fj = forgetest.New(t)
	r.fj.AddRepo(ciCode, map[string]string{"README.md": "x\n"})
	r.fj.AddUser("ci-code", "pw")
	r.fj.Grant(ciCode, "ci-code", "write")
	r.fj.AddOrg("sf", r.fj.AdminUser)
	r.fj.AddRepo(ciInfra, map[string]string{"README.md": "x\n"})
	r.fj.AddUser("ci-config", "pw")
	r.fj.AddToken("ci-config-tok", "ci-config")
	r.fj.Grant(ciInfra, "ci-config", "read")
	r.fj.AddUser("factory-ci", "pw")
	r.fj.Grant(ciCode, "factory-ci", "admin")
	r.fj.Grant(ciInfra, "factory-ci", "admin")
	r.fjOut = &ciFaults{next: noKeepAlive(http.DefaultTransport)}
	r.forgejo = &forge.Forgejo{BaseURL: r.fj.URL, HTTP: &http.Client{Transport: r.fjOut}}

	r.cloud = hcloudtest.New(t)
	r.hc = &hcloud.Client{Token: hcloudtest.Token, BaseURL: r.cloud.URL, HTTP: &http.Client{Transport: noKeepAlive(http.DefaultTransport)}}
	r.reg = cloudres.NewMemory()
	r.bao = newCIBao(t, r.fj)

	r.repos = []factoryd.CIRepo{{Repo: kernel.Repo{Owner: "sf", Name: "code"}}}
	r.cfg = chain.CIConfig{FactoryNamespace: "factory", RunnerImage: ciImage, PullSecret: "forgejo-registry", GitBaseURL: ciGitBase,
		Infra:        &forge.ConfigTree{Forgejo: r.forgejo, Token: "ci-config-tok", Repo: kernel.Repo{Owner: "sf", Name: "infra"}, Branch: "main", Dir: "factory"},
		OpenBao:      r.bao.client("factoryd"),
		Signer:       r.bao.client("factoryd-images"),
		PollInterval: time.Minute,
		StagingSecrets: func(_ context.Context, project string) (string, string, error) {
			return "KEY='of " + project + "'\n", "::add-mask::of " + project + "\n", nil
		}}

	prev := log.Writer()
	log.SetOutput(r.logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	return r
}

// noKeepAlive is rt's transport without kept connections: a connection
// kept across the bubble's end would outlive it.
func noKeepAlive(rt http.RoundTripper) *http.Transport {
	tr := rt.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	return tr
}

// setRepos replaces the repositories served.
func (r *ciRig) setRepos(repos ...factoryd.CIRepo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repos = repos
}

func (r *ciRig) reposNow(context.Context) ([]factoryd.CIRepo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.repos), r.reposErr
}

// node stores a Ready node with the allocatable quantities, its taints a
// JSON list.
func (r *ciRig) node(name, storage, cpu, memory, taints string) {
	r.api.Put("/api/v1/nodes/"+name, `{"spec":{"taints":`+taints+`},"status":{"allocatable":{"ephemeral-storage":"`+storage+`","cpu":"`+cpu+
		`","memory":"`+memory+`"},"conditions":[{"type":"Ready","status":"True"}],"nodeInfo":{"bootID":"boot-`+name+`"}}}`)
}

// job adds a run of the code repository with one job of the labels,
// waiting for a runner under handle h-<id>.
func (r *ciRig) job(id int64, name string, labels ...string) *forgetest.Job {
	return r.jobIn(ciCode, forgetest.Job{ID: id, Name: name, Status: "waiting", RunsOn: labels, Handle: fmt.Sprintf("h-%d", id)})
}

func (r *ciRig) jobIn(full string, j forgetest.Job) *forgetest.Job {
	return r.fj.AddRun(full, forgetest.Run{Event: "pull_request", Status: "waiting"}, j).Jobs[0]
}

// setJob changes job j while no request is served.
func (r *ciRig) setJob(j *forgetest.Job, status string, task int64) {
	r.fj.Edit(func() { j.Status, j.TaskID = status, task })
}

// run starts the spawner in a bubble, lets its first poll end, runs body
// and stops it.
func (r *ciRig) run(body func()) {
	r.t.Helper()
	synctest.Test(r.t, func(t *testing.T) {
		r.start()
		defer r.stop()
		body()
	})
}

// start builds the spawner and starts its Run; its first poll ends
// before start returns.
func (r *ciRig) start() {
	r.t.Helper()
	var err error
	if !r.noMachines {
		nodeIPs := []string{ciNodeIP}
		r.collector = &cloudres.Collector{Project: "ci", Registry: r.reg, Provider: r.hc, OwnerDone: chain.CIOwnerDone(r.kube), DeleteOff: true, NodeIPs: nodeIPs, ReleaseAttempts: 1}
		r.builds, err = chain.NewBuildVMs(chain.BuildVMConfig{Max: r.vmMax, AllowedSources: nodeIPs, Lease: 75 * time.Minute, Metrics: r.metrics},
			r.hc, r.reg, r.collector)
		if err != nil {
			r.t.Fatal(err)
		}
		r.collector.Deleted = r.builds.Deleted
	}
	cfg := r.cfg
	cfg.Repos = r.reposNow
	cfg.Accounts = &chain.RunAccounts{Forgejo: r.forgejo, OpenBao: cfg.OpenBao, Kube: r.kube, Raise: r.raiseAccounts}
	cfg.Placer = &factoryd.Placer{Kube: r.kube, Repos: cfg.Repos}
	if r.placer != nil {
		r.placer(cfg.Placer)
	}
	r.spawner, err = chain.NewCISpawner(cfg, r.forgejo, r.kube, r.builds)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, f := range r.before {
		f(r.spawner)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go r.spawner.Run(ctx)
	// half a poll on, every wait inside the first poll has ended
	time.Sleep(r.cfg.PollInterval / 2)
	synctest.Wait()
}

// stop ends Run and waits for it.
func (r *ciRig) stop() {
	r.cancel()
	time.Sleep(r.cfg.PollInterval / 2)
	synctest.Wait()
}

// restart stops the spawner and starts a new one, as a restarted
// factoryd does: nothing but the cluster and Forgejo carries over.
func (r *ciRig) restart() {
	r.stop()
	r.start()
}

// poll moves the clock one poll on.
func (r *ciRig) poll() { r.wait(r.cfg.PollInterval) }

// wait moves the clock d on, one poll at a time: from half a poll after
// one tick to half a poll after the next, so each poll's own waits end.
func (r *ciRig) wait(d time.Duration) {
	r.t.Helper()
	for range int(d / r.cfg.PollInterval) {
		time.Sleep(r.cfg.PollInterval)
		synctest.Wait()
	}
}

// inNamespace are the paths of every object the spawner creates in a CI
// namespace.
var inNamespace = []string{"pods/ci-runner", "secrets/ci-runner-registration", "secrets/forgejo-registry", "secrets/buildkit-client", "secrets/infra-files", "secrets/main-images", "secrets/run-logins",
	"serviceaccounts/ci-runner", "resourcequotas/ci", "limitranges/ci"}

// apiServer does what the API server does beyond the fake once a request
// succeeded: a secret created holds its stringData as data, and a
// namespace deleted takes its objects with it.
func (r *ciRig) apiServer(req *http.Request, status int) {
	switch {
	case req.Method == http.MethodPost && status == http.StatusCreated && strings.HasSuffix(req.URL.Path, "/secrets"):
		sent := sentBody(req)
		var body struct {
			Metadata   struct{ Name string } `json:"metadata"`
			StringData map[string]string     `json:"stringData"`
		}
		if json.Unmarshal(sent, &body) != nil || body.StringData == nil {
			return
		}
		p := req.URL.Path + "/" + body.Metadata.Name
		obj, ok := r.api.Object(p)
		if !ok {
			return
		}
		out := maps.Clone(obj)
		data := map[string]string{}
		for k, v := range body.StringData {
			data[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
		delete(out, "stringData")
		out["data"] = data
		b, _ := json.Marshal(out)
		r.api.Put(p, string(b))
	case req.Method == http.MethodDelete && status == http.StatusOK:
		name, ok := strings.CutPrefix(req.URL.Path, "/api/v1/namespaces/")
		if !ok || strings.Contains(name, "/") {
			return
		}
		ctx := context.Background()
		for _, o := range inNamespace {
			_, _ = r.kube.Delete(ctx, req.URL.Path+"/"+o)
		}
		_, _ = r.kube.Delete(ctx, "/apis/cilium.io/v2/namespaces/"+name+"/ciliumnetworkpolicies/ci-egress")
		_, _ = r.kube.Delete(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+name+"/rolebindings/factoryd")
	}
}

func ns(id int64) string { return fmt.Sprintf("%s%d", ciPrefix, id) }

// object is the stored object at path, nil when there is none.
func (r *ciRig) object(p string) map[string]any {
	o, _ := r.api.Object(p)
	return o
}

func (r *ciRig) namespace(id int64) map[string]any {
	return r.object("/api/v1/namespaces/" + ns(id))
}

func (r *ciRig) pod(id int64) map[string]any {
	return r.object("/api/v1/namespaces/" + ns(id) + "/pods/" + ciRunnerPod)
}

// secretData is the decoded data of a secret, nil when there is none.
func (r *ciRig) secretData(namespace, name string) map[string]string {
	o := r.object("/api/v1/namespaces/" + namespace + "/secrets/" + name)
	if o == nil {
		return nil
	}
	out := map[string]string{}
	data, _ := o["data"].(map[string]any)
	for k, v := range data {
		b, _ := base64.StdEncoding.DecodeString(v.(string))
		out[k] = string(b)
	}
	return out
}

// setPod sets the status of job id's runner pod, a JSON object.
func (r *ciRig) setPod(id int64, status string) {
	r.t.Helper()
	p := "/api/v1/namespaces/" + ns(id) + "/pods/" + ciRunnerPod
	o := r.object(p)
	if o == nil {
		r.t.Fatalf("job %d has no runner pod", id)
	}
	var st any
	if err := json.Unmarshal([]byte(status), &st); err != nil {
		r.t.Fatal(err)
	}
	out := map[string]any{}
	for k, v := range o {
		out[k] = v
	}
	out["status"] = st
	b, _ := json.Marshal(out)
	r.api.Put(p, string(b))
}

// spec, container and init are the runner pod's spec, first container
// and init containers.
func spec(pod map[string]any) map[string]any { return pod["spec"].(map[string]any) }

func container(pod map[string]any) map[string]any {
	return spec(pod)["containers"].([]any)[0].(map[string]any)
}

// registered are the names of the code repository's runners registered
// so far, in order; deleted the ids deregistered.
func (r *ciRig) registered() []string {
	var out []string
	for _, req := range r.fj.Requests() {
		if req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/actions/runners") {
			var b struct{ Name string }
			_ = json.Unmarshal(req.Body, &b)
			out = append(out, strings.TrimPrefix(req.Path, "/api/v1/repos/")+" "+b.Name)
		}
	}
	return out
}

func (r *ciRig) deleted() []string {
	var out []string
	for _, req := range r.fj.Requests() {
		if req.Method == http.MethodDelete && strings.Contains(req.Path, "/actions/runners/") {
			out = append(out, strings.TrimPrefix(req.Path, "/api/v1/repos/"))
		}
	}
	return out
}

// runners are the runners registered in full now, by name.
func (r *ciRig) runners(full string) []string {
	var out []string
	repo := r.fj.Repo(full)
	r.fj.Edit(func() {
		for _, rn := range repo.Actions.Runners {
			out = append(out, rn.Name)
		}
	})
	return out
}

// namespaces are the CI namespaces that exist, by name.
func (r *ciRig) namespaces() []string {
	var out []string
	for i := int64(1); i < 200; i++ {
		if r.namespace(i) != nil {
			out = append(out, ns(i))
		}
	}
	return out
}

// faults answers the requests a rule matches in place of the server, and
// lets every other request through to next.
type ciFaults struct {
	mu    sync.Mutex
	next  http.RoundTripper
	rules []*ciFault
	// after sees each request next answered, with its status
	after func(req *http.Request, status int)
}

type ciFault struct {
	// path is a path.Match pattern, with "?" and a text the unescaped
	// query must hold when the query decides
	method, path string
	status       int
	body         string
	left         int // answers left; below 0 until cleared
}

// add answers the requests of method and path with status and body,
// times times, or until clear when times is below 0.
func (f *ciFaults) add(method, pattern string, status int, body string, times int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = append(f.rules, &ciFault{method: method, path: pattern, status: status, body: body, left: times})
}

func (f *ciFaults) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	var hit *ciFault
	for _, r := range f.rules {
		p, q, _ := strings.Cut(r.path, "?")
		query, _ := url.QueryUnescape(req.URL.RawQuery)
		if ok, _ := path.Match(p, req.URL.Path); ok && r.method == req.Method && r.left != 0 && strings.Contains(query, q) {
			hit = r
			r.left--
			break
		}
	}
	f.mu.Unlock()
	if hit == nil {
		res, err := f.next.RoundTrip(req)
		if err == nil && f.after != nil {
			f.after(req, res.StatusCode)
		}
		return res, err
	}
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return &http.Response{StatusCode: hit.status, Status: http.StatusText(hit.status), Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(hit.body)), Request: req, ProtoMajor: 1, ProtoMinor: 1}, nil
}

// kubeStatus is the API server's Status answer.
func kubeStatus(code int, reason, message string) string {
	b, _ := json.Marshal(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "code": code, "message": message})
	return string(b)
}

// syncBuffer is a log the spawner's goroutine writes while the test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuffer) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Reset()
}

// count is how many lines of the log hold line.
func (s *syncBuffer) count(line string) int { return strings.Count(s.String(), line) }

// captureLog collects what the standard logger writes during the test.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	b := &syncBuffer{}
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(b)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return b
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
