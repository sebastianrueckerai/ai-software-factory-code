package workflow_test

import (
	"context"
	"fmt"
	"testing"

	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	recorded int
	starts   healWorkflows // the runs the world starts
}

// newWorld builds the world on the testdata tree with project app on sf/app;
// change edits the tree before its first record.
func newWorld(t *testing.T, change func(*policy.Tree)) *world {
	t.Helper()
	w := &world{t: t, pg: factorydtest.Store(t, "workflow"), store: objectstest.New(t), fj: forgetest.New(t)}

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
	cfg := w.config()
	back := &callBack{}
	comp := &factoryd.Completion{Store: w.pg, Forgejo: w.f, LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: back.srv(t), MasterKey: "mk"}}
	if w.r, err = factoryd.NewRunner(cfg, w.pg, kubeFake{}, w.f, comp, w.objects, &factoryd.SupervisorModel{}); err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(w.r.WaitRungs)
	return w
}

// config is the world's runner config on its policy.
func (w *world) config() factoryd.RunnerConfig {
	cfg := factorydtest.Config(func() policy.Version { return w.v })
	cfg.Workflows = &w.starts
	return cfg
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

// newCardWorld stands the clock half an hour before now with the running card
// cardID; change edits the card before it is stored.
func newCardWorld(t *testing.T, change func(*kernel.Task)) *workflowWorld {
	t.Helper()
	g := &workflowWorld{world: newWorld(t, nil), start: time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)}
	card := kernel.Task{ID: cardID, Kind: "agent", Repository: "sf/app", IssueNumber: 1, Source: "webhook", Status: "running", Track: policy.TrackDirect, BudgetEUR: 5, CreatedAt: g.start}
	if change != nil {
		change(&card)
	}
	g.task(card)
	g.fj.AddRepo("sf/app", map[string]string{"README.md": "# app\n"}).Collaborators[g.fj.BotUser] = "write"
	g.fj.AddIssue("sf/app", "poster", "the card's title", "the card's body", "agent")
	return g
}

// task stores card t.
func (w *world) task(t kernel.Task) {
	w.t.Helper()
	if err := w.pg.CreateTask(w.t.Context(), t); err != nil {
		w.t.Fatal(err)
	}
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
