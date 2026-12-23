package upkeep_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

const (
	followProject = "ai-software-factory-infra"
	followRepo    = "sf/" + followProject
	followFork    = "factory-agent/" + followProject
	followLitellm = "k8s/platform/litellm/helmrelease.yaml"
	followCache   = "k8s/platform/build-cache/registry.yaml"
	followCheck   = "config-check / check (pull_request)"
	followPush    = "config-check / config-check (push)"
)

func followZeros(c string) string { return strings.Repeat(c, 64) }

// followLists are the upstream lists of the fixture tree: litellm 1.108.17
// and registry 3 with their digests.
func followLists() map[string]string {
	return map[string]string{
		"upstream-images.txt": "ghcr.io/berriai/litellm:1.108.17@sha256:" + followZeros("d") + " patch\n" +
			"docker.io/library/registry:3@sha256:" + followZeros("8") + "\n",
		"upstream-files.txt": "node v24.22.3 node-v24.22.3-linux-x64.tar.xz https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz " + followZeros("a") + "\n",
	}
}

func followLitellmAt(tag, d string) string {
	return "# pin ghcr.io/berriai/litellm\n      tag: \"" + tag + "@sha256:" + followZeros(d) + "\"\n"
}

func followRegistryAt(d string) string {
	return "# pin docker.io/library/registry\nimage: reg/registry:3@sha256:" + followZeros(d) + "\n"
}

// followBehind is the tree with litellm at 1.102.4 and the registry's digest
// behind the lists.
func followBehind() map[string]string {
	files := followLists()
	files[followLitellm] = followLitellmAt("1.102.4", "0")
	files[followCache] = followRegistryAt("0")
	return files
}

// followClient is a client that keeps no connection: a goroutine that waits on
// an idle connection would keep a synctest bubble from advancing its clock.
func followClient() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
}

type followStatus struct{ context, state, description string }

var (
	followFluxGreen = []followStatus{{"flux/flux-system", "success", ""}, {"flux/platform", "success", ""}}
	followFluxRed   = []followStatus{{"flux/flux-system", "failure", "HelmRelease platform/litellm: upgrade retries exhausted"}, {"flux/platform", "success", ""}}
)

// followMoves is the Temporal side of the follow routine in memory: the
// moves started, and those a test says run, by part.
type followMoves struct {
	mu      sync.Mutex
	started []factoryd.FollowMoveInput
	running map[string]factoryd.FollowMoveInput
	failing error
}

func (m *followMoves) StartFollowMove(_ context.Context, in factoryd.FollowMoveInput) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.started = append(m.started, in)
	return m.failing
}

func (m *followMoves) RunningFollowMove(_ context.Context, _, part string) (factoryd.FollowMoveInput, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.running[part]
	return in, ok, nil
}

// runs marks the moves in as running.
func (m *followMoves) runs(in ...factoryd.FollowMoveInput) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = map[string]factoryd.FollowMoveInput{}
	for _, mv := range in {
		m.running[mv.Part] = mv
	}
}

func (m *followMoves) Started() []factoryd.FollowMoveInput {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.started)
}

// followWorkflows records the routine runs a move starts.
type followWorkflows struct {
	factoryd.Workflows
	mu   sync.Mutex
	runs []activityio.RoutineRunInput
}

func (w *followWorkflows) StartRoutineRun(_ context.Context, in activityio.RoutineRunInput) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.runs = append(w.runs, in)
	return nil
}

func (w *followWorkflows) Runs() []activityio.RoutineRunInput {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.runs)
}

// followAlerts are the alert rows the judgment reads: rows, and then from
// the second read on when a test sets it.
type followAlerts struct {
	mu         sync.Mutex
	rows, then []alerts.Alert
	reads      int
}

func (a *followAlerts) NewestAlertRows(context.Context, string, string) ([]alerts.Alert, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reads++; a.reads > 1 && a.then != nil {
		return slices.Clone(a.then), nil
	}
	return slices.Clone(a.rows), nil
}

func (a *followAlerts) set(rows ...alerts.Alert) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = rows
}

// followRig is the infra project's runner with its follow routine and the
// parts litellm (alone), cache (human) and talos (hand), on a fake Forgejo
// that holds the infra repository, a store of the outside files that a test
// can empty, and the model gateway of the judgment.
type followRig struct {
	t       *testing.T
	fj      *forgetest.Forgejo
	f       *forge.Forgejo
	pg      *upkeep.Store
	runner  *upkeep.Jobs
	moves   *followMoves
	wf      *followWorkflows
	alerts  *followAlerts
	gateway atomic.Int64

	mu    sync.Mutex
	probe []string
	// what the statuses of a merge commit become once a pull request merges
	moveStatus, returnStatus []followStatus
}

// newFollowRig is the rig on files; edit changes the project's parts.
func newFollowRig(t *testing.T, files map[string]string, edit ...func(parts []policy.Part)) *followRig {
	t.Helper()
	ctx := context.Background()
	fj := forgetest.New(t)
	fj.AddRepo(followRepo, files)
	fj.Grant(followRepo, fj.BotUser, "write")
	fj.AddUser(factoryd.GateUser, "gate-pw")
	fj.AddToken("gate-tok", factoryd.GateUser)
	fj.AddUser("ci-registrar", "ci-pw")
	fj.AddToken("actions-tok", "ci-registrar")
	fj.Grant(followRepo, "ci-registrar", "read")
	fj.Grant(followRepo, factoryd.GateUser, "write")
	r := &followRig{t: t, fj: fj, moves: &followMoves{}, wf: &followWorkflows{}, alerts: &followAlerts{},
		moveStatus: followFluxGreen, returnStatus: followFluxGreen}
	r.gateway.Store(http.StatusOK)
	fj.HoldDownloads("upstream")
	fj.After("POST /api/v1/repos/"+followRepo+"/pulls/{n}/merge", func(req *http.Request, status int) {
		if n, err := strconv.ParseInt(req.PathValue("n"), 10, 64); err == nil && status < 300 {
			r.afterMerge(n)
		}
	})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(int(r.gateway.Load()))
		reply, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": nil,
			"tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": prompts.AnswerToolName, "arguments": `{"ok": true}`}}}}}}})
		_, _ = w.Write(reply)
	}))
	t.Cleanup(gw.Close)

	r.f = &forge.Forgejo{BaseURL: fj.URL, PublicURL: "https://git.example", BotUser: fj.BotUser, BotPassword: fj.BotPassword,
		Seeded: map[string]string{policy.SecretGate: "gate-tok", policy.SecretMerge: "merge-tok", policy.SecretCIRegistrar: "actions-tok"}, HTTP: followClient()}
	pg := &upkeep.Store{PGStore: factorydtest.Store(t, "upkeep")}
	r.pg = pg

	tree := followTree(t)
	for _, e := range edit {
		e(tree.Projects[followProject].Parts)
	}
	v, _, err := pg.RecordPolicy(ctx, "follow-tree", tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.EnsureProjectRows(ctx, []string{followProject}); err != nil {
		t.Fatal(err)
	}
	o := objectstest.New(t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.OneShotClient()}, Store: pg, Events: pg}
	runner := &upkeep.Jobs{Store: pg, Routines: pg, Forgejo: r.f, Timeline: tl, Policy: func() policy.Version { return v }, Workflows: r.wf,
		Supervisor: &factoryd.SupervisorModel{GatewayURL: gw.URL, HTTP: followClient(), Budget: worker.TokenBudget{AnswerTokens: 512, HeadroomTokens: 512}}}
	runner.Follow = &upkeep.FollowDeps{Moves: r.moves, Cards: pg,
		Chain: &chain.ChainPoller{Forgejo: r.f, Projects: pg, Policy: runner.Policy},
		Rollout: &factoryd.RolloutChecks{Alerts: r.alerts, Probe: func(context.Context) []string {
			r.mu.Lock()
			defer r.mu.Unlock()
			return slices.Clone(r.probe)
		}}}
	r.runner = runner
	return r
}

func followTree(t *testing.T) policy.Tree {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{followProject: {
		Repository: followRepo, MergeRule: "human", Objects: policy.ObjectsSeed, Agents: policy.AgentsNone,
		Namespaces: []string{"platform", "forgejo"},
		Tokens:     &policy.SeedTokens{Gate: policy.SecretGate, Merge: policy.SecretMerge, Actions: policy.SecretCIRegistrar},
		Parts: []policy.Part{
			{Name: "litellm", Lane: policy.LaneAlone, Paths: []string{"k8s/platform/litellm"}, Notes: "https://example.org/litellm/releases", After: "The migration does not go back."},
			{Name: "cache", Lane: policy.LaneHuman, Paths: []string{followCache}, Notes: "https://example.org/registry/releases"},
			{Name: "talos", Lane: policy.LaneHand},
		},
		Routines: []policy.Routine{{Name: "follow", Title: "Follow the lists", Files: policy.FilesPullRequest, Pass: policy.PassFollow, Schedule: []policy.Trigger{{Cron: "0 6 * * 2"}}}},
		Chain:    policy.ChainConfig{Requires: []string{"flux/flux-system", "flux/platform"}},
	}}
	return tree
}

// afterMerge is a merge of pull request n: Flux's report on the merge commit.
func (r *followRig) afterMerge(n int64) {
	ctx := context.Background()
	pr, err := r.f.PullRequestState(ctx, "sf", followProject, n)
	if err != nil {
		r.t.Error(err)
		return
	}
	r.mu.Lock()
	statuses := r.moveStatus
	if strings.HasPrefix(pr.Head, "factory/follow-return-") {
		statuses = r.returnStatus
	}
	r.mu.Unlock()
	r.report(pr.MergeCommit, statuses...)
}

// report posts statuses on sha as the bot.
func (r *followRig) report(sha string, statuses ...followStatus) {
	r.t.Helper()
	for _, s := range statuses {
		body, _ := json.Marshal(map[string]string{"context": s.context, "state": s.state, "description": s.description})
		req, _ := http.NewRequest(http.MethodPost, r.fj.URL+"/api/v1/repos/"+followRepo+"/statuses/"+sha, bytes.NewReader(body))
		req.SetBasicAuth(r.fj.BotUser, r.fj.BotPassword)
		req.Header.Set("Content-Type", "application/json")
		res, err := followClient().Do(req)
		if err != nil {
			r.t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode >= 300 {
			r.t.Fatalf("status %s on %s: %d", s.context, sha, res.StatusCode)
		}
	}
}

func (r *followRig) setProbe(failing ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.probe = failing
}

// run is a run of the follow routine, started by trigger.
func (r *followRig) run(trigger string) (upkeep.RoutineRunResult, error) {
	return r.runner.RoutineRun(context.Background(), activityio.RoutineRunInput{Project: followProject, Routine: "follow", Trigger: trigger, Due: time.Now()})
}

func (r *followRig) mustRun(trigger string) upkeep.RoutineRunResult {
	r.t.Helper()
	res, err := r.run(trigger)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func (m *followMoves) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failing = err
}

// lastRun is the newest run row of the follow routine.
func (r *followRig) lastRun() kernel.RoutineRun {
	r.t.Helper()
	runs, err := r.pg.RoutineRuns(context.Background(), followProject, "follow", 1)
	if err != nil || len(runs) != 1 {
		r.t.Fatalf("runs = %+v, %v", runs, err)
	}
	return runs[0]
}

// branches are the bot's branches on its fork of the infra repository.
func (r *followRig) branches() []string {
	bs := r.fj.Branches(followFork)
	slices.Sort(bs)
	return bs
}

// partBranches are the branches of the bot's fork that the follow routine
// made for part.
func (r *followRig) partBranches(part string) []string {
	var found []string
	for _, b := range r.branches() {
		if strings.HasPrefix(b, "factory/follow-"+part+"-") {
			found = append(found, b)
		}
	}
	return found
}

// moveBranch is the one branch of the bot's fork that the follow routine made.
func (r *followRig) moveBranch(part string) string {
	r.t.Helper()
	found := r.partBranches(part)
	if len(found) != 1 {
		r.t.Fatalf("branches of %s = %v, want one", part, found)
	}
	return found[0]
}

// comments are the texts of the comments of pull request n.
func (r *followRig) comments(n int64) []string {
	var out []string
	for _, c := range r.fj.Issue(followRepo, n).Comments {
		out = append(out, c.Body)
	}
	return out
}

// failureCard is the project's standing failure card and its ask text.
func (r *followRig) failureCard() (kernel.Task, string, bool) {
	r.t.Helper()
	ctx := context.Background()
	card, ok, err := r.pg.StandingQuestion(ctx, followRepo, "The follow move of ")
	if err != nil {
		r.t.Fatal(err)
	}
	if !ok {
		return kernel.Task{}, "", false
	}
	return card, r.askOf(card.ID), true
}

// askOf is the card id's ask and its info.
func (r *followRig) askOf(id string) string {
	r.t.Helper()
	events, err := r.pg.ProjectEvents(context.Background(), followRepo, 0, 1000)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range events {
		if e.TaskID == id && e.Kind == kernel.EventQuestionAsked {
			return e.Detail["ask"].(string) + "\n" + e.Detail["info"].(string)
		}
	}
	r.t.Fatalf("the card %s has no ask", id)
	return ""
}

func followWant(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%q lacks %q", got, w)
		}
	}
}

// statuses are what Flux reports on the merge commit of a move and on the
// merge commit of its return.
func (r *followRig) statuses(move, back []followStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moveStatus, r.returnStatus = move, back
}

// followJudgeFlow runs the judgment's activity under the timeout the move's
// workflow gives it.
func followJudgeFlow(ctx workflow.Context, in factoryd.FollowMoveInput, landed upkeep.FollowLanded) (upkeep.FollowVerdict, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Hour, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	var v upkeep.FollowVerdict
	err := workflow.ExecuteActivity(ctx, upkeep.ActivityFollowJudge, in, landed).Get(ctx, &v)
	return v, err
}

// followBubble runs body in a bubble of fake time: the waits of a move cost
// no real time.
func followBubble(t *testing.T, body func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, body)
}

func followEnv(r *followRig) *testsuite.TestWorkflowEnvironment {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()
	env.SetTestTimeout(30 * 24 * time.Hour)
	upkeep.Register(env, r.runner)
	return env
}

// followMove runs the move's workflow for in to its end. A human's act runs
// at 90 s of the workflow's time.
func followMove(t *testing.T, r *followRig, in factoryd.FollowMoveInput, human ...func()) {
	t.Helper()
	followBubble(t, func(t *testing.T) {
		env := followEnv(r)
		for _, act := range human {
			env.RegisterDelayedCallback(act, 90*time.Second)
		}
		env.ExecuteWorkflow("FollowMove", in)
		if !env.IsWorkflowCompleted() || env.GetWorkflowError() != nil {
			t.Fatalf("completed %v, err %v", env.IsWorkflowCompleted(), env.GetWorkflowError())
		}
	})
}

// followLand merges the move's pull request and answers the merge.
func followLand(t *testing.T, r *followRig, in factoryd.FollowMoveInput) upkeep.FollowLanded {
	t.Helper()
	r.report(in.Head, followStatus{followCheck, "success", ""})
	landed, err := r.runner.FollowLand(context.Background(), in)
	if err != nil || landed.Why != "" {
		t.Fatalf("landed = %+v, %v", landed, err)
	}
	return landed
}

// followJudge merges the move's pull request and judges the merge, both in
// one bubble of fake time. during runs between them, once the merge stands.
func followJudge(t *testing.T, r *followRig, in factoryd.FollowMoveInput, during func(landed upkeep.FollowLanded)) (v upkeep.FollowVerdict, landed upkeep.FollowLanded) {
	t.Helper()
	followBubble(t, func(t *testing.T) {
		landed = followLand(t, r, in)
		if during != nil {
			during(landed)
		}
		env := followEnv(r)
		env.RegisterWorkflow(followJudgeFlow)
		env.ExecuteWorkflow(followJudgeFlow, in, landed)
		if err := env.GetWorkflowError(); err != nil {
			t.Fatal(err)
		}
		if err := env.GetWorkflowResult(&v); err != nil {
			t.Fatal(err)
		}
	})
	return v, landed
}

// followOpened is a rig whose first run opened the pull request of the move.
func followOpened(t *testing.T, files map[string]string) (*followRig, factoryd.FollowMoveInput) {
	t.Helper()
	r := newFollowRig(t, files)
	r.mustRun("cron")
	started := r.moves.Started()
	if len(started) != 1 {
		t.Fatalf("the pass started %v", started)
	}
	return r, started[0]
}
