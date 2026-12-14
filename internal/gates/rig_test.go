package gates_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const repoFull = "sf/repo"

type noWorkflows struct{ factoryd.Workflows }

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

var (
	sharedOnce  sync.Once
	sharedStore *factoryd.PGStore
	sharedErr   error
)

// newStore is the package's one Postgres database, emptied: the tables that hold a row are
// truncated, the migrations stay.
func newStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	sharedOnce.Do(func() {
		sharedStore, sharedErr = factoryd.OpenStore(context.Background(), schematest.DSN(t, "gates"))
	})
	if sharedErr != nil {
		t.Fatal(sharedErr)
	}
	s := sharedStore
	exec(t, s, `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename NOT LIKE '%migration%' LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`)
	return s
}

func exec(t *testing.T, s *factoryd.PGStore, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func queryRow(t *testing.T, db *sql.DB, q string, args ...any) *sql.Row {
	t.Helper()
	return db.QueryRowContext(t.Context(), q, args...)
}

// rig is card t1 of sf/repo on the shared Postgres store: a Forgejo that holds main and the
// card's branch with pull request pr, a model gateway, an object store for its timeline, and
// the runner over them.
type rig struct {
	t       *testing.T
	pg      *factoryd.PGStore
	fj      *forgetest.Forgejo
	f       *forge.Forgejo
	objects *objects.S3
	gateway *gatewayFake
	tree    policy.Tree
	v       policy.Version
	cfg     factoryd.RunnerConfig
	runner  *factoryd.Runner
	task    string
	pr      int64
	base    string // main's head
	head    string // the card's head commit, on its branch "card"
	nrec    int
}

// newRig builds the rig with the card in review; change edits the policy tree before it is
// recorded.
func newRig(t *testing.T, change func(*policy.Tree)) *rig {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pg: newStore(t), fj: forgetest.New(t), gateway: newGatewayFake(t), task: "t1"}
	if r.tree, err = policy.ParseTree(files); err != nil {
		t.Fatal(err)
	}
	r.tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory}}
	if change != nil {
		change(&r.tree)
	}
	r.record()
	fj := r.fj
	fj.AddRepo(repoFull, map[string]string{"README.md": "repo\n"})
	for user, token := range map[string]string{factoryd.MergeUser: "merge-tok", factoryd.GateUser: "gate-tok", factoryd.ChatUser: "chat-tok"} {
		fj.AddUser(user, user+"-pw")
		fj.AddToken(token, user)
		fj.Grant(repoFull, user, "write")
	}
	fj.Grant(repoFull, fj.BotUser, "write")
	if _, err := r.pg.EnsureProjectRows(r.t.Context(), []string{"repo"}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetProjectTokens(r.t.Context(), "repo", factoryd.ProjectTokens{MergeToken: "merge-tok", GateToken: "gate-tok", ChatToken: "chat-tok"}); err != nil {
		t.Fatal(err)
	}
	r.base = fj.Branch(repoFull, "main")
	r.head = fj.Commit(repoFull, "card", "the card's work", map[string]string{"x.go": "package x\n", "Makefile": "check:\n"})
	r.pr = fj.AddPull(repoFull, repoFull, "card", "main", fj.BotUser, "the card").Number
	o := objectstest.New(t)
	r.objects = &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey}
	r.f = &forge.Forgejo{BaseURL: fj.URL, PublicURL: "https://git.example", BotUser: fj.BotUser, BotPassword: fj.BotPassword}
	r.cfg = factoryd.RunnerConfig{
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
		Policy:               func() policy.Version { return r.v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return r.v, true, nil },
		Workflows:            noWorkflows{},
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
		ChecksPoll:           20 * time.Millisecond,
	}
	r.build()
	r.card(nil)
	return r
}

// record puts the rig's tree in force.
func (r *rig) record() {
	r.t.Helper()
	r.nrec++
	v, _, err := r.pg.RecordPolicy(r.t.Context(), fmt.Sprintf("gates-%d", r.nrec), r.tree)
	if err != nil {
		r.t.Fatal(err)
	}
	r.v = v
}

// build makes the runner of the rig's configuration over the rig's Forgejo client and gateway.
func (r *rig) build() {
	r.t.Helper()
	runner, err := factoryd.NewRunner(r.cfg, r.pg, nil, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, r.gateway.supervisor())
	if err != nil {
		r.t.Fatal(err)
	}
	r.runner = runner
}

// card stores card t1, in review on pull request pr, replacing it if it exists; change edits it
// first.
func (r *rig) card(change func(*kernel.Task)) {
	r.t.Helper()
	t := kernel.Task{ID: r.task, Kind: "agent", Track: "direct", Status: "in-review", Repository: repoFull, Objective: "Add a make check target",
		SHA: r.base, IssueNumber: 4, Source: "api", PRNumber: r.pr, BudgetEUR: 5, RequiredCapabilities: []string{policy.ClassCoder}}
	if change != nil {
		change(&t)
	}
	exec(r.t, r.pg, `DELETE FROM tasks WHERE id = $1`, t.ID)
	if err := r.pg.CreateTask(r.t.Context(), t); err != nil {
		r.t.Fatal(err)
	}
}

// pull is the card's pull request as the activities take it.
func (r *rig) pull() factoryd.PullRequest {
	return factoryd.PullRequest{Number: r.pr, URL: r.fj.URL + "/" + repoFull + "/pulls/" + fmt.Sprint(r.pr)}
}

// await waits until cond holds; a result, never a fixed time, ends the wait.
func await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for !cond() {
		if time.Now().After(end) {
			t.Fatalf("waited 1m for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// activity runs activity name on the runner.
func (r *rig) activity(ctx context.Context, name string, args ...any) (converter.EncodedValue, error) {
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
	r.runner.RegisterActivities(env)
	return env.ExecuteActivity(name, args...)
}

// run runs activity name and decodes its answer into a T.
func run[T any](t *testing.T, r *rig, name string, args ...any) (T, error) {
	t.Helper()
	var out T
	val, err := r.activity(t.Context(), name, args...)
	if err != nil {
		return out, err
	}
	return out, val.Get(&out)
}

// timeline is the card's timeline, one JSON line per step.
func (r *rig) timeline() string {
	b, _ := r.objects.Get(r.t.Context(), "sessions/"+r.task+"/timeline.jsonl")
	return string(b)
}

// timelineStep is the last step named step on the card's timeline.
func (r *rig) timelineStep(step string) map[string]any {
	r.t.Helper()
	var last map[string]any
	for _, line := range strings.Split(strings.TrimSpace(r.timeline()), "\n") {
		var m map[string]any
		if err := jsonUnmarshal(line, &m); err == nil && m["step"] == step {
			last = m
		}
	}
	if last == nil {
		r.t.Fatalf("no %s step on the timeline: %s", step, r.timeline())
	}
	return last
}

// comments are the bodies of the pull request's comments, oldest first.
func (r *rig) comments() []string {
	var out []string
	for _, c := range r.fj.Issue(repoFull, r.pr).Comments {
		out = append(out, c.Body)
	}
	return out
}
