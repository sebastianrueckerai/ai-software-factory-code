package planning_test

import (
	"net/http"
	"net/http/httptest"

	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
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

const (
	repo         = "linkshort/linkshort"
	botUser      = "factory-agent"
	projectToken = "projects-tok"
)

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// workflows records the starts and signals of the task workflows.
type workflows struct {
	factoryd.Workflows
	mu         sync.Mutex
	started    []string
	signals    []string
	terminated []string
}

func (w *workflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *workflows) Signal(_ context.Context, id, name string, sig factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.signals = append(w.signals, fmt.Sprintf("%s %s %s", id, name, sig.Body))
	return nil
}

func (w *workflows) Reopen(_ context.Context, id, signal string, _ factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id+" reopen "+signal)
	return nil
}

func (w *workflows) Terminate(_ context.Context, id, _, reason string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.terminated = append(w.terminated, id+" "+reason)
	return nil
}

func (w *workflows) Alive(context.Context, string) (bool, error) { return false, nil }

func (w *workflows) startedIDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.started...)
}

func (w *workflows) signalLines() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.signals...)
}

// world is the planning part's world: the real store on Postgres, a fake
// Forgejo holding linkshort/linkshort, the object store of the timelines,
// the cluster's API and the runner over them, under the fixture policy.
type world struct {
	t       *testing.T
	pg      *factoryd.PGStore
	f       *forgetest.Forgejo
	fj      *forge.Forgejo
	objects *objects.S3
	kube    *kubetest.Server
	kubeC   *kube.InClusterKube
	wf      *workflows
	version policy.Version
	cfg     factoryd.RunnerConfig
	runner  *factoryd.Runner
}

// newWorld is a world with an empty store. Every test of a package shares
// one database and finds it truncated.
func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	pg, err := factoryd.OpenStore(ctx, schematest.DSN(t, "planning"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { pg.Close() })
	if _, err := pg.DB().ExecContext(ctx, `TRUNCATE tasks, cases, case_steps, case_signals, events, intake_events, releases, projects, roll_requests,
		policy_versions, policy_activations, merge_queue, task_deps, queue_pauses, plan_drafts, plan_questions, approval_requests, image_parks RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := pg.RecordPolicy(ctx, "planning", tree)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, pg: pg, version: v, wf: &workflows{}, f: forgetest.New(t)}
	w.f.AddUser("factory-projects", "pw")
	w.f.AddToken(projectToken, "factory-projects")
	w.f.AddRepo(repo, map[string]string{"README.md": "hi\n", "main.go": "package main\n"})
	w.f.Grant(repo, w.f.BotUser, "write")
	w.f.Grant(repo, "factory-projects", "write")
	w.fj = &forge.Forgejo{BaseURL: w.f.URL, PublicURL: "https://git.example", BotUser: w.f.BotUser, BotPassword: w.f.BotPassword, ProjectsToken: projectToken}

	w.kube = kubetest.New(t)
	old := kube.SaDirForTest(w.kube.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", w.kube.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", w.kube.Port)
	if w.kubeC, err = kube.NewInClusterKube(); err != nil {
		t.Fatal(err)
	}
	o := objectstest.New(t)
	w.objects = &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}
	w.cfg = factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-", WorkerImage: "reg/worker@sha256:abc", SandboxBaseImage: "reg/sandbox-base@sha256:bcd",
		RegistryHost: "store.test", GatewayURL: "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL: "http://forgejo-http.forgejo.svc.cluster.local:3000", FactoryNamespace: "factory",
		Models: factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"}, AnswerTokens: 8192, HeadroomTokens: 16384,
		EgressCanary: "example.com:443", EgressDirectIP: "192.0.2.7:443", Supervisor: factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases: noLeases{}, Gates: &factoryd.GateWatch{},
		Policy:        func() policy.Version { return v },
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
		Workflows:     w.wf, LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
	w.build()
	return w
}

// build makes the runner of the world's configuration.
func (w *world) build() {
	w.t.Helper()
	r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj, nil, w.objects, &factoryd.SupervisorModel{})
	if err != nil {
		w.t.Fatal(err)
	}
	w.runner = r
}

// litellmKeys is a LiteLLM admin over a server that holds no keys.
func litellmKeys(t *testing.T) *factoryd.LiteLLMAdmin {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`{"keys":[],"total_pages":1}`))
	}))
	t.Cleanup(srv.Close)
	return &factoryd.LiteLLMAdmin{BaseURL: srv.URL, MasterKey: "mk"}
}

// activity runs the runner's activity name and decodes its answer into out
// (nil for none).
func (w *world) activity(name string, out any, args ...any) error {
	w.t.Helper()
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestActivityEnvironment()
	env.SetTestTimeout(time.Minute)
	w.runner.RegisterActivities(env)
	val, err := env.ExecuteActivity(name, args...)
	if err != nil {
		return err
	}
	if out != nil {
		return val.(converter.EncodedValue).Get(out)
	}
	return nil
}

// create stores task t, failing the test when the store refuses it.
func (w *world) create(t kernel.Task) kernel.Task {
	w.t.Helper()
	if err := w.pg.CreateTask(context.Background(), t); err != nil {
		w.t.Fatal(err)
	}
	return t
}

// task reads task id back.
func (w *world) task(id string) kernel.Task {
	w.t.Helper()
	t, ok, err := w.pg.Task(context.Background(), id)
	if err != nil || !ok {
		w.t.Fatalf("Task(%s) = %v, %v", id, ok, err)
	}
	return t
}
