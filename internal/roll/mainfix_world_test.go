package roll_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const (
	mfRepo = "sf/ai-software-factory-code"
	mfC1   = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	mfC3   = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

// mfWorkflows records the starts and signals of the cards the roller files.
type mfWorkflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
	signals []string
}

func (w *mfWorkflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *mfWorkflows) Signal(_ context.Context, id, name string, _ factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.signals = append(w.signals, id+" "+name)
	return nil
}

func (w *mfWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }

// mfFlux is a Flux Kustomization that never resumes late.
type mfFlux struct{ suspended bool }

func (f *mfFlux) KustomizationState(context.Context, string, string) (kube.FluxState, error) {
	return kube.FluxState{}, nil
}

func (f *mfFlux) SuspendKustomization(_ context.Context, _, _ string, suspend bool) error {
	f.suspended = suspend
	return nil
}

// mfPolls is a store that lets the roller's Run begin n polls: the call that
// would start poll n+1 blocks until the context ends, so n polls ran whole.
type mfPolls struct {
	factoryd.RollerStore
	mu    sync.Mutex
	calls int
	n     int
	done  chan struct{}
	once  sync.Once
}

func (s *mfPolls) SettleRollRequests(ctx context.Context) ([]factoryd.RollRequest, error) {
	s.mu.Lock()
	s.calls++
	over := s.calls > s.n
	s.mu.Unlock()
	if over {
		s.once.Do(func() { close(s.done) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.RollerStore.SettleRollRequests(ctx)
}

// mfWorld is main's roller on a real database and the fake Forgejo.
type mfWorld struct {
	t      *testing.T
	F      *forgetest.Forgejo
	Client *forge.Forgejo
	S      *factoryd.PGStore
	WF     *mfWorkflows
	Flux   *mfFlux
	Roller *factoryd.Roller
	Policy policy.Version
}

func mfNewWorld(t *testing.T) *mfWorld {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "roll"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.DB().ExecContext(context.Background(), `TRUNCATE tasks, cases, case_steps, case_signals, events, intake_events, alerts, policy_versions,
		policy_activations, holds, task_deps, queue_pauses, roll_requests, rolls, releases, merge_queue, project_rolls RESTART IDENTITY CASCADE`); err != nil {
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
	version, _, err := s.RecordPolicy(context.Background(), "mainfix", tree)
	if err != nil {
		t.Fatal(err)
	}
	f := forgetest.New(t)
	f.AddRepo(mfRepo, nil)
	f.Grant(mfRepo, f.BotUser, "admin")
	f.AddToken("actions-token", f.BotUser)
	client := &forge.Forgejo{BaseURL: f.URL, PublicURL: "https://git.example", BotUser: f.BotUser, BotPassword: f.BotPassword,
		Seeded: map[string]string{policy.SecretCIRegistrar: "actions-token", policy.SecretMerge: "actions-token", policy.SecretGate: "actions-token", policy.SecretChat: "actions-token"}}
	if _, err := client.EnsureLabels(context.Background(), "sf", "ai-software-factory-code", factoryd.ProjectIssueLabels(policy.Tracks{})); err != nil {
		t.Fatal(err)
	}
	o := objectstest.New(t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, Store: s, Events: s}
	w := &mfWorld{Policy: version, t: t, F: f, Client: client, S: s, WF: &mfWorkflows{}, Flux: &mfFlux{}}
	w.Roller = &factoryd.Roller{Forgejo: client, Store: s, Workflows: w.WF, Timeline: tl, Repo: kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"},
		Token: "actions-token", Budget: func() policy.Budget {
			return policy.Budget{TaskDefaultEUR: 1.5, PlanEUR: 1.5, TaskMaxEUR: 4, DayEUR: 20, MonthEUR: 50}
		},
		Scrub: redact.New(), Flux: w.Flux, Poll: time.Hour}
	return w
}

// Polls runs the roller's poll n times, each whole.
func (w *mfWorld) Polls(n int) {
	w.t.Helper()
	ps := &mfPolls{RollerStore: w.Roller.Store, n: n, done: make(chan struct{})}
	r := *w.Roller
	r.Store, r.Poll = ps, time.Nanosecond
	ctx, cancel := context.WithCancel(context.Background())
	end := make(chan struct{})
	go func() { r.Run(ctx); close(end) }()
	<-ps.done
	cancel()
	<-end
	*w.Roller = r
	w.Roller.Store, w.Roller.Poll = ps.RollerStore, time.Hour
}

// Run adds a push run of main at sha with jobs.
func (w *mfWorld) Run(status, sha string, jobs ...forgetest.Job) *forgetest.Run {
	return w.F.AddRun(mfRepo, forgetest.Run{CommitSHA: sha, PrettyRef: "main", Event: "push", TriggerEvent: "push", Status: status, Created: time.Now()}, jobs...)
}

func (w *mfWorld) Pause() (factoryd.QueuePause, bool) {
	w.t.Helper()
	p, ok, err := w.S.QueuePause(context.Background(), mfRepo)
	if err != nil {
		w.t.Fatal(err)
	}
	return p, ok
}

func (w *mfWorld) Task(id string) kernel.Task {
	w.t.Helper()
	tk, ok, err := w.S.Task(context.Background(), id)
	if err != nil || !ok {
		w.t.Fatalf("task %s: %v (found %v)", id, err, ok)
	}
	return tk
}

// Issues are the open and closed issues of the repository, oldest first.
func (w *mfWorld) Issues() []*forgetest.Issue { return w.F.Repo(mfRepo).Issues }

func mfJob(name, status string, attempt int64, log string) forgetest.Job {
	return forgetest.Job{Name: name, Status: status, Attempt: attempt, Logs: map[string]string{"1": log, "2": log}}
}

var _ = slices.Contains[[]string]
var _ = strings.Contains

// Status posts a commit status of context on sha, linked to job i of run.
func (w *mfWorld) Status(sha, context, state string, run *forgetest.Run, i int) {
	w.t.Helper()
	body, _ := json.Marshal(map[string]string{"state": state, "context": context,
		"target_url": fmt.Sprintf("/%s/actions/runs/%d/jobs/%d", mfRepo, run.Index, i)})
	req, _ := http.NewRequest(http.MethodPost, w.F.URL+"/api/v1/repos/"+mfRepo+"/statuses/"+sha, bytes.NewReader(body))
	req.Header.Set("Authorization", "token actions-token")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusCreated {
		w.t.Fatalf("status: %v %v", res, err)
	}
	res.Body.Close()
}

// Commit commits a file on main and answers the commit.
func (w *mfWorld) Commit(msg string) string {
	return w.F.Commit(mfRepo, "main", msg, map[string]string{msg + ".txt": msg})
}

// Card files a fix-forward card of a red commit with its issue on the forge:
// t gives the fields it sets.
func (w *mfWorld) Card(t kernel.Task) kernel.Task {
	w.t.Helper()
	is := w.F.AddIssue(mfRepo, w.F.BotUser, "Fix main", "red")
	t.Repository, t.IssueNumber = mfRepo, is.Number
	if t.ID == "" {
		t.ID = kernel.NewTaskID()
	}
	if t.Kind == "" {
		t.Kind, t.Track = "agent", "direct"
	}
	if err := w.S.CreateTask(context.Background(), t); err != nil {
		w.t.Fatal(err)
	}
	if t.MergeCommit != "" {
		if _, err := w.S.DB().ExecContext(context.Background(), `UPDATE tasks SET merge_commit = $2 WHERE id = $1`, t.ID, t.MergeCommit); err != nil {
			w.t.Fatal(err)
		}
	}
	if t.Gate != "" {
		if err := w.S.SetGate(context.Background(), t.ID, t.Gate, time.Now()); err != nil {
			w.t.Fatal(err)
		}
	}
	return w.Task(t.ID)
}

// PauseOf pauses the queue at run for a fix card that the pause names, red
// since since.
func (w *mfWorld) PauseOf(run *forgetest.Run, sha string, since time.Time, fix, revert string) {
	w.t.Helper()
	if _, err := w.S.PauseQueue(context.Background(), factoryd.QueuePause{Project: mfRepo, RunID: run.ID, SHA: sha, Since: since, FixTask: fix}); err != nil {
		w.t.Fatal(err)
	}
	if revert != "" {
		if err := w.S.SetQueuePauseRevert(context.Background(), mfRepo, revert); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *mfWorld) Issue(n int64) *forgetest.Issue {
	w.t.Helper()
	for _, is := range w.Issues() {
		if is.Number == n {
			return is
		}
	}
	w.t.Fatalf("no issue %d", n)
	return nil
}

// Head files a card in the merge queue, waiting for its turn.
func (w *mfWorld) Head() kernel.Task {
	w.t.Helper()
	t := w.Card(kernel.Task{Status: "in-review"})
	if err := w.S.SetGate(context.Background(), t.ID, factoryd.GateMergeQueue, time.Now()); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.S.DB().ExecContext(context.Background(), `INSERT INTO merge_queue (project, task_id, entered_at) VALUES ($1, $2, now())`, mfRepo, t.ID); err != nil {
		w.t.Fatal(err)
	}
	return t
}

// Pulls are the pull requests of the repository.
func (w *mfWorld) Pulls() []*forgetest.Issue {
	var out []*forgetest.Issue
	for _, is := range w.Issues() {
		if is.Pull != nil {
			out = append(out, is)
		}
	}
	return out
}

// Fork is the bot's fork of the repository.
func (w *mfWorld) Fork() string {
	return w.F.BotUser + "/ai-software-factory-code"
}

// Write commits content to path on main and answers the commit.
func (w *mfWorld) Write(path, content string) string {
	return w.F.Commit(mfRepo, "main", "write "+path, map[string]string{path: content})
}

// mfStore lets a test run code or fail a call at the roller's store.
type mfStore struct {
	factoryd.RollerStore
	onCreateTask       func(t kernel.Task) error
	onSetQueuePauseRev func() error
	onQueuePause       func() (bool, error)
	onTask             func(id string) error
	onPauseQueue       func(p factoryd.QueuePause) error
}

func (s *mfStore) CreateTask(ctx context.Context, t kernel.Task) error {
	if s.onCreateTask != nil {
		if err := s.onCreateTask(t); err != nil {
			return err
		}
	}
	return s.RollerStore.CreateTask(ctx, t)
}

func (s *mfStore) SetQueuePauseRevert(ctx context.Context, project, taskID string) error {
	if s.onSetQueuePauseRev != nil {
		if err := s.onSetQueuePauseRev(); err != nil {
			return err
		}
	}
	return s.RollerStore.SetQueuePauseRevert(ctx, project, taskID)
}

// Hook puts the roller's store behind an mfStore.
func (w *mfWorld) Hook() *mfStore {
	h := &mfStore{RollerStore: w.Roller.Store}
	w.Roller.Store = h
	return h
}

// FixPull files a pull request of a fix card on the forge and sets it on the card.
func (w *mfWorld) FixPull(fix kernel.Task, merged bool) *forgetest.Issue {
	w.t.Helper()
	w.F.Commit(mfRepo, "fix-"+fix.ID, "fix", map[string]string{"fix.txt": "fix"})
	pr := w.F.AddPull(mfRepo, mfRepo, "fix-"+fix.ID, "main", w.F.BotUser, "the fix")
	if _, err := w.S.DB().ExecContext(context.Background(), `UPDATE tasks SET pr_number = $2 WHERE id = $1`, fix.ID, pr.Number); err != nil {
		w.t.Fatal(err)
	}
	w.F.Edit(func() { pr.Pull.Merged = merged; pr.Pull.MergeCommit = mfC1 })
	return pr
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Age moves the pause's start back by d.
func (w *mfWorld) Age(d time.Duration) {
	w.t.Helper()
	if _, err := w.S.DB().ExecContext(context.Background(), `UPDATE queue_pauses SET since = since - $1::interval`, fmt.Sprintf("%d seconds", int(d.Seconds()))); err != nil {
		w.t.Fatal(err)
	}
}

// Finish ends run and its first job in status, as a re-run's end does.
func (w *mfWorld) Finish(run *forgetest.Run, status string, logs ...string) {
	w.F.Edit(func() {
		run.Status = status
		run.Jobs[0].Status = status
		for i, l := range logs {
			run.Jobs[0].Logs[strconv.Itoa(i+1)] = l
		}
	})
}

// mfRunnerLost is the log of a job whose runner shut down under it.
const mfRunnerLost = "2026-01-01T00:00:00.0000000Z #31 building\n" +
	"2026-01-01T00:00:30.0000000Z \u2699\ufe0f [runner]: context canceled\\nGet \"https://127.0.0.1:2376/containers/6e2d/archive\": context canceled\n" +
	"2026-01-01T00:00:31.0000000Z \U0001F3C1  Job failed\n"

func (s *mfStore) QueuePause(ctx context.Context, project string) (factoryd.QueuePause, bool, error) {
	if s.onQueuePause != nil {
		if hide, err := s.onQueuePause(); err != nil || hide {
			return factoryd.QueuePause{}, false, err
		}
	}
	return s.RollerStore.QueuePause(ctx, project)
}

func (s *mfStore) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	if s.onTask != nil {
		if err := s.onTask(id); err != nil {
			return kernel.Task{}, false, err
		}
	}
	return s.RollerStore.Task(ctx, id)
}

type mfTransport struct {
	next  http.RoundTripper
	fails func(*http.Request) bool
}

func (t mfTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.fails(r) {
		return nil, errors.New("connection reset")
	}
	return t.next.RoundTrip(r)
}

// FailOnce makes the first request that match accepts fail at the network.
func (w *mfWorld) FailOnce(match func(*http.Request) bool) {
	done := false
	w.Client.HTTP = &http.Client{Transport: mfTransport{next: http.DefaultTransport, fails: func(r *http.Request) bool {
		if done || !match(r) {
			return false
		}
		done = true
		return true
	}}}
}

// HumanRevert files a human-lane revert card with an open pull request.
func (w *mfWorld) HumanRevert() (kernel.Task, *forgetest.Issue) {
	w.t.Helper()
	rev := w.Card(kernel.Task{Source: factoryd.SourceRevert, Kind: "human", Status: "waiting-human"})
	w.F.Commit(mfRepo, "rev-"+rev.ID, "revert", map[string]string{"r.txt": "r"})
	pr := w.F.AddPull(mfRepo, mfRepo, "rev-"+rev.ID, "main", w.F.BotUser, "Revert")
	if _, err := w.S.DB().ExecContext(context.Background(), `UPDATE tasks SET pr_number = $2 WHERE id = $1`, rev.ID, pr.Number); err != nil {
		w.t.Fatal(err)
	}
	return w.Task(rev.ID), pr
}

func (s *mfStore) PauseQueue(ctx context.Context, p factoryd.QueuePause) (bool, error) {
	if s.onPauseQueue != nil {
		if err := s.onPauseQueue(p); err != nil {
			return false, err
		}
	}
	return s.RollerStore.PauseQueue(ctx, p)
}

type mfNoLeases struct{}

func (mfNoLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (mfNoLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// Runner is the gates' runner over the world's store and forge.
func (w *mfWorld) Runner() *factoryd.Runner {
	w.t.Helper()
	v := w.Policy
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-", WorkerImage: "reg/worker@sha256:abc", SandboxBaseImage: "reg/sandbox-base@sha256:bcd",
		RegistryHost: "store.test", GatewayURL: "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL: "http://forgejo-http.forgejo.svc.cluster.local:3000", Models: factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens: 8192, HeadroomTokens: 16384, EgressCanary: "example.com:443", EgressDirectIP: "192.0.2.7:443",
		Supervisor: factoryd.SupervisorConfig{RepetitionEvents: 24}, Leases: mfNoLeases{}, Gates: &factoryd.GateWatch{},
		Policy: func() policy.Version { return v }, PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
		Workflows: w.WF, LastFailure: func(context.Context, string, string) (string, error) { return "", nil }, Timeline: w.Roller.Timeline,
	}
	r, err := factoryd.NewRunner(cfg, w.S, nil, w.Client, nil, cfg.Timeline.Objects, &factoryd.SupervisorModel{})
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// Activity runs the runner's activity name and decodes its answer into out.
func (w *mfWorld) Activity(r *factoryd.Runner, name string, out any, args ...any) error {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestActivityEnvironment()
	env.SetTestTimeout(30 * time.Second)
	r.RegisterActivities(env)
	val, err := env.ExecuteActivity(name, args...)
	if err != nil {
		return err
	}
	return val.(converter.EncodedValue).Get(out)
}
