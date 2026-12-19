package proofs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	repoFull      = "sf/repo"
	projectsUser  = "factory-projects"
	projectsToken = "projects-tok"
)

var cards atomic.Int64

// rig is a card of sf/repo on a Postgres store, a fake Forgejo that holds
// the repository with main and the card's branch, and a fake object store
// for its timeline.
type rig struct {
	t       *testing.T
	pg      *factoryd.PGStore
	fj      *forgetest.Forgejo
	f       *forge.Forgejo
	objects *objects.S3
	runner  *factoryd.Runner
	cfg     factoryd.RunnerConfig
	n       int64  // the rig's number, unique in the package
	repo    string // the card's repository, owner/name
	task    string
	cluster *cluster
	gateway *gatewayFake
	worker  *workerEndpoint
	head    string // the card's head commit, on its branch
}

// newRig builds the rig; with cluster the runner reads the death records of
// CI runner pods from the store.
func newRig(t *testing.T, cluster bool) *rig { return newRigIn(t, cluster, repoFull) }

// newRigIn builds the rig with the card on repository full, which is the
// project's only when it is repoFull.
func newRigIn(t *testing.T, cluster bool, full string) *rig {
	t.Helper()
	return newRigWithin(t, cluster, full, 0)
}

// newRigWithin is newRigIn with the project's agent time set to within, when it is not 0.
func newRigWithin(t *testing.T, cluster bool, full string, within time.Duration) *rig {
	t.Helper()
	ctx := context.Background()
	pg := factorydtest.Store(t, "proofs")
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	project := policy.ProjectConfig{Repository: repoFull, Objects: policy.ObjectsFactory}
	if within != 0 {
		project.Time = &policy.Time{AgentTime: within}
	}
	tree.Projects = map[string]policy.ProjectConfig{"repo": project}
	v, _, err := pg.RecordPolicy(ctx, "proofs", tree)
	if err != nil {
		t.Fatal(err)
	}
	fj := forgetest.New(t)
	fj.AddUser(projectsUser, "projects-pw")
	fj.AddToken(projectsToken, projectsUser)
	fj.AddRepo(full, map[string]string{"README.md": "repo\n"})
	fj.Grant(full, fj.BotUser, "write")
	fj.Grant(full, projectsUser, "write")
	head := fj.Commit(full, "card", "the card's work", map[string]string{"x.go": "package x\n"})
	store := objectstest.New(t)
	obj := &objects.S3{Endpoint: store.URL, Region: store.Region, Bucket: store.Bucket, AccessKey: store.AccessKey, SecretKey: store.SecretKey}
	r := &rig{t: t, pg: pg, fj: fj, objects: obj, head: head, repo: full, n: cards.Add(1),
		f: &forge.Forgejo{BaseURL: fj.URL, PublicURL: "https://git.example", BotUser: fj.BotUser, BotPassword: fj.BotPassword, ProjectsToken: projectsToken}}
	r.cfg = factorydtest.Config(func() policy.Version { return v })
	r.cfg.ChecksPoll = 20 * time.Millisecond
	r.cfg.StartPoll = 20 * time.Millisecond
	if cluster {
		r.cfg.Cluster = pg
	}
	r.cluster, r.gateway = newCluster(t), newGatewayFake(t)
	r.worker = newWorkerEndpoint(t, &r.cfg)
	r.build()
	r.task = fmt.Sprintf("t-proofs-%d", r.n)
	if err := pg.CreateTask(ctx, kernel.Task{ID: r.task, Kind: "agent", Track: "direct", Status: "running", Repository: full, Objective: "fix it", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	return r
}

// build makes the runner of the rig's configuration and Forgejo client.
func (r *rig) build() {
	r.t.Helper()
	runner, err := factoryd.NewRunner(r.cfg, r.pg, r.cluster.kube, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, r.gateway.supervisor())
	if err != nil {
		r.t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	r.t.Cleanup(runner.WaitRungs)
	r.runner = runner
}

// await waits until cond holds, at most 20 s.
func await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(end) {
			t.Fatalf("waited 20s for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// activity runs activity name on the runner, the activity's context a child
// of ctx.
func (r *rig) activity(ctx context.Context, name string, args ...any) (converter.EncodedValue, error) {
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
	r.runner.RegisterActivities(env)
	return env.ExecuteActivity(name, args...)
}

// plan is the id of the rig's plan task, apart from the other rigs' in the
// shared store.
func (r *rig) plan() string { return "plan-" + r.task }

// seedPlan files p as revision 1 of the rig's plan task at status, with
// rows. The plan's issue takes a number of the rig's own, as the store
// holds one task per issue.
func (r *rig) seedPlan(p plans.Plan, status string, rows ...gateresults.PlanProof) {
	r.t.Helper()
	ctx := context.Background()
	for r.fj.AddIssue(r.repo, r.fj.BotUser, "earlier", "").Number < r.n {
	}
	issue := r.fj.AddIssue(r.repo, r.fj.BotUser, "the plan", "size the doors", "plan", "state/"+status)
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: r.plan(), Kind: "agent", Track: policy.TrackPlan, Status: status, Repository: r.repo, IssueNumber: issue.Number,
		Objective: "size the doors", Process: "maintenance", RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 5}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p), "sha1"); err != nil {
		r.t.Fatal(err)
	}
	if len(rows) > 0 {
		if _, err := r.pg.PutPlanProofs(ctx, r.plan(), 1, rows); err != nil {
			r.t.Fatal(err)
		}
	}
}

// cardOf creates the card of key under the rig's plan as task id, at status.
func (r *rig) cardOf(id, key, status string) {
	r.t.Helper()
	if err := r.pg.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Status: status, Repository: r.repo,
		Source: kernel.SourcePlan, Parent: r.plan(), PlanKey: key, Objective: "card", BudgetEUR: 5}); err != nil {
		r.t.Fatal(err)
	}
}

// step is the last line of step on the timeline of task, nil when there is none.
func (r *rig) step(task, step string) map[string]any {
	body, err := r.objects.Get(context.Background(), "sessions/"+task+"/timeline.jsonl")
	if err != nil {
		return nil
	}
	var last map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["step"] == step {
			last = m
		}
	}
	return last
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
