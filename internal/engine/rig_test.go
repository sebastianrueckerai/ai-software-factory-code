package engine_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const repo = "demo/demo"

// flows records what the bound hands to Temporal.
type flows struct {
	mu      sync.Mutex
	started []string
	signals []string
}

func (f *flows) Start(_ context.Context, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, taskID)
	return nil
}

func (f *flows) Signal(_ context.Context, taskID, signal string, _ factoryd.TaskSignal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, taskID+" "+signal)
	return nil
}

func (f *flows) Reopen(_ context.Context, taskID, signal string, _ factoryd.TaskSignal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, taskID+" "+signal)
	return nil
}

func (f *flows) StartRoutineRun(context.Context, factoryd.RoutineRunInput) error { return nil }
func (f *flows) Terminate(context.Context, string, string, string) error         { return nil }
func (f *flows) Alive(context.Context, string) (bool, error)                     { return true, nil }
func (f *flows) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionRunning, nil
}
func (f *flows) RunningRuns(context.Context) ([]factoryd.RunningRun, error) { return nil, nil }

// liteHub is a LiteLLM admin with no keys, as an empty hub holds.
func liteHub(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/key/list"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
}

// engineTree is the fixture tree: the factory's policy, the maintenance
// process and demo-app, autonomous, direct coder.
func engineTree(t *testing.T) policy.Tree {
	t.Helper()
	const policyYAML = `version: 1
budget:
  task_default_eur: 2
  plan_eur: 2
  task_max_eur: 5
  day_eur: 20
  month_eur: 50
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
limits: {sessions: 3, agent_time: 20m, check_in: 20m, supervisor_timeout: 6m, stronger_after: 1}
classes:
  coder:
    session: code
    models: [small, big]
    tools: {}
    review_model: big
    supervisor_model: supervisor
prices:
  max_output_tokens: {small: 32768, big: 32768, supervisor: 32768, operator: 32768, pulse: 32768}
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: requires_approval}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: migration, paths: ["internal/*/migrations/**", "internal/policy/schema.sql"]}
    - {class: high, paths: ["k8s/**", "**/Dockerfile*", "go.mod", "go.sum"]}
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`
	const processYAML = `tracks:
  direct: {class: coder}
merge: {queue: none}
stages:
  - {name: checks, on_findings: agent, enabled: true}
  - {name: policy, on_findings: fail, enabled: true}
  - {name: review, on_findings: agent, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`
	const demoYAML = `autonomy: autonomous
repository: demo/demo
merge_rule: auto
objects: factory
agents: coder
process: maintenance
`
	files := map[string][]byte{
		"policy.yaml":                []byte(policy.Header("policy.yaml") + "\n" + policyYAML),
		"processes/maintenance.yaml": []byte(policy.Header("processes/maintenance.yaml") + "\n" + processYAML),
		"projects/demo.yaml":         []byte(policy.Header("projects/demo.yaml") + "\n" + demoYAML),
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// world is one test's engine: the store on its database, the forge fake,
// the runner over the demo project, and the flows' fake.
type world struct {
	t     *testing.T
	pg    *factoryd.PGStore
	fj    *forgetest.Forgejo
	f     *forge.Forgejo
	obj   objects.ObjectStore
	kube  *kube.InClusterKube
	r     *factoryd.Runner
	flows *flows
}

// newStore is the package's one Postgres database, emptied: its tables are
// truncated, its migrations stay.
func newStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	var (
		store *factoryd.PGStore
		err   error
	)
	store, err = factoryd.OpenStore(context.Background(), schematest.DSN(t, "engine"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(t.Context(), `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename NOT LIKE '%migration%' LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	return store
}

// demoTree is the policy tree of the tests: the demo project's repository
// at the work bound.
func demoTree(wip int, budget *policy.ProjectBudget) policy.Tree {
	return policy.Tree{Projects: map[string]policy.ProjectConfig{
		"demo": {Repository: repo, WorkInProgress: wip, Budget: budget}}}
}

// bounded is the work bound over the store's cards and the flows' fake.
func bounded(store factoryd.Store, wip int, f factoryd.Workflows, now func() time.Time, budget *policy.ProjectBudget) factoryd.BoundedWorkflows {
	return factoryd.BoundedWorkflows{Workflows: f, Store: store,
		Policy: func() policy.Tree { return demoTree(wip, budget) }, Now: now}
}

// bench is the work bound's own world: the store and the flows' fake,
// no runner.
func bench(t *testing.T) *world {
	t.Helper()
	return &world{t: t, pg: newStore(t), flows: &flows{}}
}

// newWorld builds the world on the demo project at the bound; change edits
// the runner's configuration.
func newWorld(t *testing.T, wip int, change func(*factoryd.RunnerConfig)) *world {
	t.Helper()
	pg := newStore(t)
	tree := engineTree(t)
	demo := tree.Projects["demo"]
	demo.WorkInProgress = wip
	tree.Projects["demo"] = demo
	kt := kubetest.New(t)
	old := kube.SaDirForTest(kt.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", kt.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", kt.Port)
	kube, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatalf("NewInClusterKube: %v", err)
	}
	w := &world{t: t, pg: pg, fj: forgetest.New(t), kube: kube, flows: &flows{}}
	w.fj.AddRepo("demo/demo", map[string]string{"README.md": "# app\n"}).Collaborators[w.fj.BotUser] = "write"
	st := objectstest.New(t)
	w.obj = &objects.S3{Endpoint: st.URL, Region: st.Region, Bucket: st.Bucket, AccessKey: st.AccessKey, SecretKey: st.SecretKey}
	if _, err := pg.DB().ExecContext(t.Context(), `INSERT INTO projects (name) VALUES ('demo')`); err != nil {
		t.Fatal(err)
	}
	var v policy.Version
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
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return v },
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) {
			return v, true, nil
		},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
	if change != nil {
		change(&cfg)
	}
	if v, _, err = pg.RecordPolicy(t.Context(), "engine-1", tree); err != nil {
		t.Fatal(err)
	}
	w.f = &forge.Forgejo{BaseURL: w.fj.URL, PublicURL: "https://git.example", BotUser: w.fj.BotUser, BotPassword: w.fj.BotPassword}
	cfg.Workflows = bounded(pg, wip, w.flows, nil, tree.Projects["demo"].Budget)
	hub := liteHub(t)
	t.Cleanup(hub.Close)
	comp := &factoryd.Completion{Store: pg, Forgejo: w.f,
		LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: hub.URL, MasterKey: "mk"}}
	if w.r, err = factoryd.NewRunner(cfg, pg, kube, w.f, comp, w.obj, &factoryd.SupervisorModel{}); err != nil {
		t.Fatal(err)
	}
	return w
}

// task stores card t.
func (w *world) task(t kernel.Task) kernel.Task {
	if err := w.pg.CreateTask(w.t.Context(), t); err != nil {
		w.t.Fatal(err)
	}
	return t
}

// actEnv registers the runner's activities on a test activity environment.
func (w *world) actEnv() *testsuite.TestActivityEnvironment {
	w.t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	w.r.RegisterActivities(env)
	return env
}

// runAct runs the named activity and answers its error.
func (w *world) runAct(name string, args ...any) error {
	w.t.Helper()
	_, err := w.actEnv().ExecuteActivity(name, args...)
	return err
}

type noLeases struct{}

func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) { return nil, nil }
func (noLeases) LiveAddresses(context.Context) (map[string][]string, error)         { return nil, nil }
