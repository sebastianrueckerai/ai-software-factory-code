package roll_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// grWorkflows records the runs the group revert starts, signals and reopens.
type grWorkflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
	signals []string
	reopens []string
	// reopenErr, when set, is what Reopen answers.
	reopenErr error
}

func (w *grWorkflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *grWorkflows) Signal(_ context.Context, id, name string, _ factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.signals = append(w.signals, id+" "+name)
	return nil
}

func (w *grWorkflows) Reopen(_ context.Context, id, signal string, _ factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.reopenErr != nil {
		return w.reopenErr
	}
	w.reopens = append(w.reopens, id+" "+signal)
	return nil
}

type grNoLeases struct{}

func (grNoLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (grNoLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// grRig is plan p on sf/repo, whose merged cards c1 and c2 sit on main of a
// fake Forgejo as merges of real git history, under a Runner on a real store.
type grRig struct {
	t       *testing.T
	f       *forgetest.Forgejo
	c       *forge.Forgejo
	s       *factoryd.PGStore
	r       *factoryd.Runner
	objs    *objectstest.Store
	wf      *grWorkflows
	metrics *telemetry.Metrics
	reader  func(name string) map[string]float64
	plan    kernel.Task
	cards   []kernel.Task
	// planIssue is the number of the plan's issue.
	planIssue int64
	// base is the head of main before any card merged.
	base string
	// hook, when set, sees every request to Forgejo before Forgejo does.
	hook atomic.Pointer[func(*http.Request)]
}

func newGrRig(t *testing.T) *grRig {
	t.Helper()
	return newGrRigOn(t, func(s *factoryd.PGStore) factoryd.Store { return s })
}

// newGrRigOn is newGrRig with the Runner on the store that wrap makes of the real one.
func newGrRigOn(t *testing.T, wrap func(*factoryd.PGStore) factoryd.Store) *grRig {
	t.Helper()
	g := &grRig{t: t, wf: &grWorkflows{}}
	g.f, g.c = grForge(t, grRepo)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hook := g.hook.Load(); hook != nil {
			(*hook)(r)
		}
		httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: strings.TrimPrefix(g.f.URL, "http://")}).ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	g.c.BaseURL = proxy.URL
	var tree policy.Tree
	g.s, tree = grStore(t, map[string]string{"demo": grRepo})
	v := policy.Version{ID: 7, Commit: "c7", Tree: tree}
	g.objs = objectstest.New(t)
	var m *telemetry.Metrics
	m, reader := grMetrics(t)
	g.metrics, g.reader = m, func(name string) map[string]float64 { return grSums(t, reader, name) }
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases:               grNoLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
		Workflows:            g.wf,
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
		Metrics:              m,
	}
	store := &objects.S3{Endpoint: g.objs.URL, Region: g.objs.Region, Bucket: g.objs.Bucket, AccessKey: g.objs.AccessKey, SecretKey: g.objs.SecretKey}
	r, err := factoryd.NewRunner(cfg, wrap(g.s), grKube(t), g.c, &factoryd.Completion{Store: g.s, Forgejo: g.c, Metrics: m, LiteLLM: grLiteLLM(t)}, store, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	g.r = r
	g.base = g.f.Branch(grRepo, "main")
	g.planIssue = g.f.AddIssue(grRepo, g.f.BotUser, "the link API", "plan body").Number
	g.plan = kernel.Task{ID: "p", Kind: "agent", Track: policy.TrackPlan, Source: "webhook", Repository: grRepo, IssueNumber: g.planIssue, Status: "running", PlanName: "link API", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}
	if err := g.s.CreateTask(context.Background(), g.plan); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.DB().Exec(`UPDATE tasks SET plan_name = $1 WHERE id = 'p'`, g.plan.PlanName); err != nil {
		t.Fatal(err)
	}
	return g
}

// card merges a pull request that writes text to file on main and files the
// done plan card id that it merged, the pull request its issue.
func (g *grRig) card(id, file, text string) kernel.Task {
	g.t.Helper()
	n := grMerge(g.t, g.f, g.c, grRepo, id, map[string]string{file: text})
	pr, err := g.c.PullRequestState(context.Background(), "sf", "repo", n)
	if err != nil {
		g.t.Fatal(err)
	}
	c := kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "p", Repository: grRepo, Status: "queued",
		IssueNumber: n, PRNumber: n, MergeCommit: pr.MergeCommit, RiskClass: "standard", BudgetEUR: 1, Objective: "o"}
	if err := g.s.CreateTask(context.Background(), c); err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.s.DB().Exec(`UPDATE tasks SET status = 'done', finished_at = now(), merge_commit = $2 WHERE id = $1`, id, pr.MergeCommit); err != nil {
		g.t.Fatal(err)
	}
	c.Status = "done"
	g.cards = append(g.cards, c)
	return c
}

// history is main as the group revert tests read it: card c1 adds a.go, card x
// writes xFile, card c2 edits a.go.
func (g *grRig) history(xFile, xText string) {
	g.t.Helper()
	g.card("c1", "a.go", "package a\n\nfunc A() int { return 1 }\n")
	g.card("x", xFile, xText)
	g.card("c2", "a.go", "package a\n\nfunc A() int { return 2 }\n")
	g.cards = []kernel.Task{g.cards[0], g.cards[2]}
}

func (g *grRig) revert() (string, error) {
	g.t.Helper()
	return g.r.RevertGroup(context.Background(), g.plan, g.cards, "asked by sebastian: the api is wrong")
}

// pause is the standing queue pause of sf/repo.
func (g *grRig) pause() (factoryd.QueuePause, bool) {
	g.t.Helper()
	p, ok, err := g.s.QueuePause(context.Background(), grRepo)
	if err != nil {
		g.t.Fatal(err)
	}
	return p, ok
}

func (g *grRig) task(id string) kernel.Task {
	g.t.Helper()
	t, ok, err := g.s.Task(context.Background(), id)
	if err != nil || !ok {
		g.t.Fatalf("task %s: %v, %t", id, err, ok)
	}
	return t
}

// steps are plan p's timeline steps named step, without their time.
func (g *grRig) steps(step string) []map[string]any {
	g.t.Helper()
	raw, ok := g.objs.Object("sessions/p/timeline.jsonl")
	if !ok {
		return nil
	}
	var out []map[string]any
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) != nil || m["step"] != step {
			continue
		}
		delete(m, "time")
		out = append(out, m)
	}
	return out
}

// step appends a step to plan p's timeline as the planner's tools do.
func (g *grRig) step(step string, detail map[string]any) {
	g.t.Helper()
	detail["step"], detail["time"] = step, time.Now().UTC().Format(time.RFC3339)
	line, err := json.Marshal(detail)
	if err != nil {
		g.t.Fatal(err)
	}
	old, _ := g.objs.Object("sessions/p/timeline.jsonl")
	g.objs.Put("sessions/p/timeline.jsonl", append(old, append(line, '\n')...))
}

// forkBranch is the head of branch on the bot's fork of sf/repo, "" when it has none.
func (g *grRig) forkBranch(branch string) string {
	return g.f.Branch(g.f.BotUser+"/repo", branch)
}

// pauseFor stands a pause of plan p's revert card id of cards on sf/repo, begun since ago.
func (g *grRig) pauseFor(id string, ago time.Duration, cards ...string) factoryd.QueuePause {
	g.t.Helper()
	p := factoryd.QueuePause{Project: grRepo, Since: time.Now().Add(-ago), Plan: "p", Reverts: cards, RevertTask: id}
	if ok, err := g.s.PauseQueueForRevert(context.Background(), p); err != nil || !ok {
		g.t.Fatalf("pause: %t, %v", ok, err)
	}
	got, _ := g.pause()
	return got
}

// grReadFailing is a store whose Task reads fail where fail says, by their number from 1.
type grReadFailing struct {
	*factoryd.PGStore
	reads int
	fail  func(n int) bool
}

func (s *grReadFailing) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	s.reads++
	if s.fail(s.reads) {
		return kernel.Task{}, false, errors.New("the database is gone")
	}
	return s.PGStore.Task(ctx, id)
}

// grStaleRead is a store whose QueuePause answers the pause as it stood
// before another took its place.
type grStaleRead struct {
	*factoryd.PGStore
	stale factoryd.QueuePause
}

func (s *grStaleRead) QueuePause(context.Context, string) (factoryd.QueuePause, bool, error) {
	return s.stale, true, nil
}

// grKube is the pod's client on a fake API server that holds nothing.
func grKube(t *testing.T) *kube.InClusterKube {
	t.Helper()
	return grKubeOn(t, kubetest.New(t))
}

// grKubeOn is the pod's client on the fake API server api.
func grKubeOn(t *testing.T, api *kubetest.Server) *kube.InClusterKube {
	t.Helper()
	old := kube.SaDirForTest(api.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", api.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", api.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// grLiteLLM is the key admin of a LiteLLM that holds no keys.
func grLiteLLM(t *testing.T) *factoryd.LiteLLMAdmin {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[],"total_pages":1}`))
	}))
	t.Cleanup(srv.Close)
	return &factoryd.LiteLLMAdmin{BaseURL: srv.URL, MasterKey: "mk"}
}

// grPauseReadFails is a store whose QueuePause fails while fail is set.
type grPauseReadFails struct {
	*factoryd.PGStore
	fail bool
}

func (s *grPauseReadFails) QueuePause(ctx context.Context, project string) (factoryd.QueuePause, bool, error) {
	if s.fail {
		return factoryd.QueuePause{}, false, errors.New("the database is gone")
	}
	return s.PGStore.QueuePause(ctx, project)
}

// grLogs captures what the package logs until the test ends.
func grLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}
