package upkeep_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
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
	canaryRepo    = "canary/canary"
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

// followWorkflows records the cards that start. A canary card that starts
// runs canary, which by default merges a pull request of it.
type followWorkflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
	canary  func(id string)
}

func (w *followWorkflows) Start(ctx context.Context, id string) error {
	w.mu.Lock()
	w.started = append(w.started, id)
	run := w.canary
	w.mu.Unlock()
	if run != nil {
		run(id)
	}
	return nil
}

// followMaps are the cluster's ConfigMaps by "namespace/name". answer runs
// after each write.
type followMaps struct {
	mu     sync.Mutex
	data   map[string]map[string]string
	writes []string // the phase or the result of each write
	answer func(map[string]map[string]string)
	read   func(map[string]map[string]string) // runs before each read
	nodes  []kube.NodeState
}

func (m *followMaps) Nodes(context.Context) ([]kube.NodeState, error) { return m.nodes, nil }

func (m *followMaps) ConfigMapData(_ context.Context, namespace, name string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.read != nil {
		m.read(m.data)
	}
	d, ok := m.data[namespace+"/"+name]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return maps.Clone(d), nil
}

func (m *followMaps) SetConfigMapData(_ context.Context, namespace, name string, data map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.data[namespace+"/"+name]; !ok {
		return kernel.ErrNotFound
	}
	m.data[namespace+"/"+name] = maps.Clone(data)
	m.writes = append(m.writes, cmp.Or(data["phase"], data["result"]))
	if m.answer != nil {
		m.answer(m.data)
	}
	return nil
}

func (m *followMaps) put(name string, data map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[name] = data
}

// guard answers every ask of a part's move at once, by phase; a phase
// without an answer gets none.
func guard(answers map[string]string) func(map[string]map[string]string) {
	return func(all map[string]map[string]string) {
		ask := all["factory/part-move"]
		if a := answers[ask["phase"]]; a != "" {
			all["part-guard/state"] = map[string]string{"id": ask["id"], "deadline": ask["deadline"], "phase": a, "why": "no space left"}
		}
	}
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

// followRig is the infra project's runner with its update routine and the
// parts litellm (stores data), cache and talos (by hand), on a fake Forgejo
// that holds the infra repository and the canary's, a store of the outside
// files that a test can empty, and the cluster's ConfigMaps.
type followRig struct {
	t      *testing.T
	fj     *forgetest.Forgejo
	f      *forge.Forgejo
	pg     *upkeep.Store
	runner *upkeep.Jobs
	wf     *followWorkflows
	alerts *followAlerts
	maps   *followMaps

	mu    sync.Mutex
	probe []string
	busy  func() []string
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
	fj.AddUser("factory-config", "config-pw")
	fj.AddToken("config-tok", "factory-config")
	fj.Grant(followRepo, "factory-config", "read")
	fj.AddUser("factory-chat", "chat-pw")
	fj.AddToken("chat-tok", "factory-chat")
	fj.Grant(followRepo, "factory-chat", "write")
	fj.Grant(followRepo, factoryd.GateUser, "write")
	repo := fj.Repo(followRepo)
	repo.Labels = append(repo.Labels, forgetest.Label{ID: 1, Name: "routine"})
	fj.AddRepo(canaryRepo, map[string]string{"canary.txt": "first\n"})
	fj.Grant(canaryRepo, fj.BotUser, "write")
	r := &followRig{t: t, fj: fj, wf: &followWorkflows{}, alerts: &followAlerts{}, busy: func() []string { return nil },
		moveStatus: followFluxGreen, returnStatus: followFluxGreen,
		maps: &followMaps{data: map[string]map[string]string{"factory/part-move": nil, "factory/node-canary-request": nil, "factory/node-canary-result": nil,
			"part-guard/state": nil, "node-update/state": nil}}}
	r.wf.canary = r.mergeCanary
	fj.HoldDownloads("upstream")
	fj.After("POST /api/v1/repos/"+followRepo+"/pulls/{n}/merge", func(req *http.Request, status int) {
		if n, err := strconv.ParseInt(req.PathValue("n"), 10, 64); err == nil && status < 300 {
			r.afterMerge(n)
		}
	})
	r.f = &forge.Forgejo{BaseURL: fj.URL, PublicURL: "https://git.example", BotUser: fj.BotUser, BotPassword: fj.BotPassword,
		Seeded: map[string]string{policy.SecretGate: "gate-tok", policy.SecretConfig: "config-tok", policy.SecretChat: "chat-tok"}, HTTP: followClient()}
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
	if _, err := pg.EnsureProjectRows(ctx, []string{followProject, kernel.CanaryProject}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.DB().ExecContext(ctx, `UPDATE projects SET ready_at = now()`); err != nil {
		t.Fatal(err)
	}
	o := objectstest.New(t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.OneShotClient()}, Store: pg, Events: pg}
	runner := &upkeep.Jobs{Store: pg, Routines: pg, Forgejo: r.f, Timeline: tl, Policy: func() policy.Version { return v }, Workflows: r.wf}
	rollout := &factoryd.RolloutChecks{Alerts: r.alerts, Probe: func(context.Context) []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(r.probe)
	}}
	runner.Parts = &upkeep.PartDeps{Pauses: pg, Kube: r.maps, Namespace: "factory",
		Busy: func(context.Context) ([]string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.busy(), nil
		},
		Chain:   &chain.ChainPoller{Forgejo: r.f, Store: pg, Projects: pg, Policy: runner.Policy, Rollout: rollout, Now: time.Now},
		Rollout: rollout}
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
	tokens := *tree.Projects["ai-software-factory-infra"].Tokens
	tokens.Gate = policy.SecretGate // for a main that asks for approvals
	coder := tree.Projects["ai-software-factory-code"]
	coder.Repository, coder.Routines, coder.Companions = canaryRepo, nil, nil
	tree.Projects = map[string]policy.ProjectConfig{kernel.CanaryProject: coder, followProject: {
		Repository: followRepo, MergeRule: "human", Objects: policy.ObjectsSeed, Agents: policy.AgentsNone,
		Namespaces: []string{"platform", "forgejo"},
		Tokens:     &tokens,
		Parts: []policy.Part{
			{Name: "litellm", Paths: []string{"k8s/platform/litellm"}, Notes: "https://example.org/litellm/releases"},
			{Name: "cache", Paths: []string{followCache}},
			{Name: "talos", ByHand: true},
		},
		Routines: []policy.Routine{{Name: "follow", Title: "Follow the lists", Files: policy.FilesPullRequest, Pass: policy.PassUpdate, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}}},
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
	if strings.HasPrefix(pr.Head, "factory/part-return-") {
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

// run is a run of the update routine, started by trigger.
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

// step runs activity on card id in a bubble of fake time, under the longest
// bound of a part's move.
func step[T any](t *testing.T, r *followRig, name, id string, args ...any) (out T, err error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		var ts testsuite.WorkflowTestSuite
		env := ts.NewTestWorkflowEnvironment()
		env.SetTestTimeout(30 * 24 * time.Hour)
		upkeep.Register(env, r.runner)
		env.RegisterWorkflowWithOptions(func(ctx workflow.Context) (T, error) {
			var v T
			ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 8 * 24 * time.Hour, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
			err := workflow.ExecuteActivity(ctx, name, append([]any{id}, args...)...).Get(ctx, &v)
			return v, err
		}, workflow.RegisterOptions{Name: "step"})
		env.ExecuteWorkflow("step")
		if err = env.GetWorkflowError(); err == nil {
			err = env.GetWorkflowResult(&out)
		}
	})
	return out, err
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// cards are the project's cards, oldest first.
func (r *followRig) cards() []kernel.Task {
	r.t.Helper()
	cards, err := r.pg.ProjectTasks(context.Background(), followRepo)
	if err != nil {
		r.t.Fatal(err)
	}
	slices.SortFunc(cards, func(a, b kernel.Task) int { return int(a.IssueNumber - b.IssueNumber) })
	return cards
}

// card is the newest card of part.
func (r *followRig) card(part string) kernel.Task {
	r.t.Helper()
	for _, c := range slices.Backward(r.cards()) {
		if strings.HasPrefix(c.Objective, "Move "+part+" from ") {
			return c
		}
	}
	r.t.Fatalf("no card of part %s", part)
	return kernel.Task{}
}

func (r *followRig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), query, args...); err != nil {
		r.t.Fatal(err)
	}
}

// open is part's card with its pull request open: the finder files it and
// its run starts.
func (r *followRig) open(part string) (kernel.Task, taskflow.PartOpened) {
	r.t.Helper()
	r.mustRun("cron")
	c := r.card(part)
	r.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, c.ID)
	opened := must[taskflow.PartOpened](r.t)(step[taskflow.PartOpened](r.t, r, taskflow.ActivityPartOpen, c.ID))
	r.exec(`UPDATE tasks SET status = 'in-review' WHERE id = $1`, c.ID)
	return r.card(part), opened
}

func (r *followRig) land(c kernel.Task) taskflow.PartLanded {
	r.t.Helper()
	landed := must[taskflow.PartLanded](r.t)(step[taskflow.PartLanded](r.t, r, taskflow.ActivityPartLand, c.ID))
	if landed.Why != "" {
		r.t.Fatalf("the merge: %s", landed.Why)
	}
	return landed
}

// mergeCanary opens and merges the pull request of canary card id.
func (r *followRig) mergeCanary(id string) {
	ctx := context.Background()
	if c, _, err := r.pg.Task(ctx, id); err != nil || c.Source != kernel.SourceCanary {
		return
	}
	head := r.fj.Commit(canaryRepo, "add-"+id, "add the line", map[string]string{"canary.txt": "first\n" + id + "\n"})
	pr, err := r.f.CreatePullRequest(ctx, "canary", "canary", "add-"+id, "main", "the line", "")
	if err == nil {
		err = r.f.MergePullRequestAsBot(ctx, "canary", "canary", pr.Number, head, forge.Attribution{Role: "test"}, "the line")
	}
	if err == nil {
		err = r.pg.SetTaskPR(ctx, id, pr.Number)
	}
	if err != nil {
		r.t.Error(err)
	}
}

func (r *followRig) steps(id string) []string {
	r.t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), id, kernel.EventPartStep, 20)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range slices.Backward(events) {
		out = append(out, e.Detail["step"].(string))
	}
	return out
}

func (r *followRig) pull(n int64) forge.PullRequestRef {
	r.t.Helper()
	pr, err := r.f.PullRequestState(context.Background(), "sf", followProject, n)
	if err != nil {
		r.t.Fatal(err)
	}
	return pr
}
