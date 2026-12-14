package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// world is a runner on its own Postgres database, an object store and a Forgejo
// that holds no repository, so a card's activity reads and writes a small world.
type world struct {
	t        *testing.T
	pg       *factoryd.PGStore
	store    *objectstest.Store
	objects  *objects.S3
	fj       *forgetest.Forgejo
	f        *forge.Forgejo
	tree     policy.Tree
	v        policy.Version
	r        *factoryd.Runner
	tl       *factoryd.Timeline
	recorded int
}

var (
	worldOnce  sync.Once
	worldStore *factoryd.PGStore
	worldErr   error
)

// newWorldStore is the package's one Postgres database, emptied: its tables are
// truncated, its migrations stay.
func newWorldStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	worldOnce.Do(func() {
		worldStore, worldErr = factoryd.OpenStore(context.Background(), schematest.DSN(t, "workflow"))
	})
	if worldErr != nil {
		t.Fatal(worldErr)
	}
	s := worldStore
	mustExec(t, s, `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename NOT LIKE '%migration%' LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`)
	return s
}

func mustExec(t *testing.T, s *factoryd.PGStore, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func mustQuery[T any](t *testing.T, db *factoryd.PGStore, q string, scan func(any) error, args ...any) T {
	t.Helper()
	var out T
	row := db.DB().QueryRowContext(t.Context(), q, args...)
	if err := scan(row.Scan(&out)); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return out
}

// newWorld builds the world on the testdata tree with project app on sf/app;
// change edits the tree before its first record.
func newWorld(t *testing.T, change func(*policy.Tree)) *world {
	t.Helper()
	w := &world{t: t, pg: newWorldStore(t), store: objectstest.New(t), fj: forgetest.New(t)}

	w.objects = &objects.S3{Endpoint: w.store.URL, Region: w.store.Region, Bucket: w.store.Bucket, AccessKey: w.store.AccessKey, SecretKey: w.store.SecretKey}
	w.f = &forge.Forgejo{BaseURL: w.fj.URL, PublicURL: "https://git.example", BotUser: w.fj.BotUser, BotPassword: w.fj.BotPassword}
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	if w.tree, err = policy.ParseTree(files); err != nil {
		t.Fatal(err)
	}
	w.tree.Projects = map[string]policy.ProjectConfig{"app": {Repository: "sf/app", Objects: policy.ObjectsFactory}}
	w.tree.Document.Budget.TaskDefaultEUR, w.tree.Document.Budget.PlanEUR = 5, 5
	if change != nil {
		change(&w.tree)
	}
	w.record()
	cfg := w.cfgWith(noWorkflows{})
	back := &callBack{}
	comp := &factoryd.Completion{Store: w.pg, Forgejo: w.f, LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: back.srv(t), MasterKey: "mk"}}
	if w.r, err = factoryd.NewRunner(cfg, w.pg, kubeFake{}, w.f, comp, w.objects, &factoryd.SupervisorModel{}); err != nil {
		t.Fatal(err)
	}
	w.tl = &factoryd.Timeline{Objects: w.objects, Events: w.pg, Store: w.pg}
	return w
}

// cfgWith is the world's runner config with wf as its workflow client.
func (w *world) cfgWith(wf factoryd.Workflows) factoryd.RunnerConfig {
	return factoryd.RunnerConfig{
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
		Policy:               func() policy.Version { return w.v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return w.v, true, nil },
		Workflows:            wf,
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
	}
}

// record puts the world's tree in force.
func (w *world) record() {
	w.t.Helper()
	w.recorded++
	v, _, err := w.pg.RecordPolicy(w.t.Context(), fmt.Sprintf("workflow-%d", w.recorded), w.tree)
	if err != nil {
		w.t.Fatal(err)
	}
	w.v = v
}

// cardID is the card the world's rows read.
const cardID = "t1900"

type workflowWorld struct {
	*world
	start time.Time
}

// bareWorld stands the clock at a minute before now, with no card yet.
func bareWorld(t *testing.T) *workflowWorld {
	t.Helper()
	return &workflowWorld{world: newWorld(t, nil), start: time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)}
}

// newCardWorld is a bareWorld with the running card cardID; change edits the
// card before it is stored.
func newCardWorld(t *testing.T, change func(*kernel.Task)) *workflowWorld {
	t.Helper()
	g := bareWorld(t)
	card := kernel.Task{ID: cardID, Kind: "agent", Repository: "sf/app", IssueNumber: 1, Source: "webhook", Status: "running", Track: policy.TrackDirect, BudgetEUR: 5, CreatedAt: g.start}
	if change != nil {
		change(&card)
	}
	g.task(card)
	g.fj.AddRepo("sf/app", map[string]string{"README.md": "# app\n"}).Collaborators[g.fj.BotUser] = "write"
	g.fj.AddIssue("sf/app", "poster", "the card's title", "the card's body", "agent")
	return g
}

// at is m minutes into the card's life.
func (g *workflowWorld) at(m int) time.Time { return g.start.Add(time.Duration(m) * time.Minute) }

// task stores card t.
func (w *world) task(t kernel.Task) {
	w.t.Helper()
	if err := w.pg.CreateTask(w.t.Context(), t); err != nil {
		w.t.Fatal(err)
	}
}

// line appends a timeline line of step to the card at minute m, as the
// timeline's writer does.
func (g *workflowWorld) line(m int, step string, detail map[string]any) {
	g.t.Helper()
	g.lineOf(cardID, g.at(m), step, detail)
}

// lineOf appends a timeline line of step to card id's timeline at time at.
func (w *world) lineOf(id string, at time.Time, step string, detail map[string]any) {
	w.t.Helper()
	entry := map[string]any{}
	for k, v := range detail {
		entry[k] = v
	}
	entry["time"] = at
	entry["step"] = step
	b, err := json.Marshal(entry)
	if err != nil {
		w.t.Fatal(err)
	}
	key := "sessions/" + id + "/timeline.jsonl"
	prev, _ := w.store.Object(key)
	w.store.Put(key, append(append(prev, b...), '\n'))
}

// event records an event of the card at minute m.
func (g *workflowWorld) event(m int, kind, actor string, detail map[string]any) {
	g.t.Helper()
	if _, err := g.pg.Record(g.t.Context(), kernel.Event{At: g.at(m), Repository: "sf/app", TaskID: cardID, IssueNumber: 1900, Kind: kind, Actor: actor, Detail: detail}); err != nil {
		g.t.Fatal(err)
	}
}

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }

func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

type noWorkflows struct{ factoryd.Workflows }

// liteFake stands a fake LiteLLM admin whose calls a test can read.
type liteFake struct {
	srv    *httptest.Server
	block  []string
	budget map[string]struct {
		Spend float64
		Max   float64
	}
}

func newLiteFake(t *testing.T) *liteFake {
	l := &liteFake{budget: map[string]struct{ Spend, Max float64 }{}}
	mux := http.NewServeMux()
	l.srv = httptest.NewServer(mux)
	t.Cleanup(l.srv.Close)
	return l
}

// actEnv builds a test activity environment with the world's runner's
// activities registered.
func (w *world) actEnv() *testsuite.TestActivityEnvironment {
	w.t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	w.r.RegisterActivities(env)
	return env
}

// run executes the named activity on the world's runner inside a test
// activity environment; out is filled from the activity's answer.
func (w *world) runAct(name string, args ...any) {
	w.t.Helper()
	_, err := w.actEnv().ExecuteActivity(name, args...)
	if err != nil {
		w.t.Fatalf("%s: %v", name, err)
	}
}

func actOut[T any](t *testing.T, env *testsuite.TestActivityEnvironment, name string, out *T, args ...any) {
	t.Helper()
	v, err := env.ExecuteActivity(name, args...)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := v.Get(out); err != nil {
		t.Fatal(err)
	}
}

// runActErr executes the named activity and returns its error, for tests
// that read the failure itself.
func (g *workflowWorld) runActErr(name string, args ...any) (struct{}, error) {
	g.t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	g.r.RegisterActivities(env)
	_, err := env.ExecuteActivity(name, args...)
	return struct{}{}, err
}

// kubeFake answers the Kube calls the activities make: every namespace
// operation succeeds, so a healed end cleans up without a cluster.
type kubeFake struct {
	kube.Kube
}

func (kubeFake) CreateNamespace(context.Context, string, map[string]string) error { return nil }

func (kubeFake) DeleteNamespace(context.Context, string) error { return nil }

func (kubeFake) PersistentVolumes(context.Context) ([]kube.PersistentVolume, error) {
	return nil, nil
}
