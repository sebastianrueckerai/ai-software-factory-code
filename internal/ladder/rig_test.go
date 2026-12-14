package ladder_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// at is a Monday 05:40 Berlin, before the day's clock.
var at = time.Date(2026, 10, 12, 5, 40, 0, 0, time.UTC)

const (
	codeProject = "ai-software-factory-code"
	demoProject = "demo-app"
	demoRepo    = "demo-app/demo-app"
)

// world is one test's factory: the store on its database, the forge fake,
// the model gateway, the runner over the fixture tree, and the flows' fake.
type world struct {
	t    *testing.T
	pg   *factoryd.PGStore
	fj   *forgetest.Forgejo
	f    *forge.Forgejo
	obj  objects.ObjectStore
	gw   *gatewayFake
	cfg  factoryd.RunnerConfig
	r    *factoryd.Runner
	wf   *fakeFlows
	tree policy.Tree
	v    policy.Version
	kube *kube.InClusterKube
}

// ladderTree is the fixture tree: the factory's policy.yaml, the maintenance
// process and demo-app, autonomous, direct coder.
func ladderTree(t *testing.T) policy.Tree {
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
repository: demo-app/demo-app
merge_rule: auto
objects: factory
agents: coder
process: maintenance
namespaces: [demo-staging]
envelope: {monthly_eur: 5, server_types: [cx23], max_count: 1, max_lease_hours: 2, volume_max_gb: 0}
egress: [api.example.com]
`
	files := map[string][]byte{
		"policy.yaml":                []byte(policy.Header("policy.yaml") + "\n" + policyYAML),
		"processes/maintenance.yaml": []byte(policy.Header("processes/maintenance.yaml") + "\n" + processYAML),
		"projects/demo-app.yaml":     []byte(policy.Header("projects/demo-app.yaml") + "\n" + demoYAML),
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// fakeFlows records what the parts hand to Temporal.
type fakeFlows struct {
	mu        sync.Mutex
	started   []string
	signalled []string
}

func (f *fakeFlows) Start(_ context.Context, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, taskID)
	return nil
}

func (f *fakeFlows) Signal(_ context.Context, taskID, signal string, sig factoryd.TaskSignal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signalled = append(f.signalled, taskID+" "+signal)
	return nil
}

func (f *fakeFlows) StartRoutineRun(context.Context, factoryd.RoutineRunInput) error   { return nil }
func (f *fakeFlows) Reopen(context.Context, string, string, factoryd.TaskSignal) error { return nil }
func (f *fakeFlows) Alive(context.Context, string) (bool, error)                       { return false, nil }
func (f *fakeFlows) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionDead, nil
}
func (f *fakeFlows) Terminate(context.Context, string, string, string) error    { return nil }
func (f *fakeFlows) RunningRuns(context.Context) ([]factoryd.RunningRun, error) { return nil, nil }

// liteHub is a LiteLLM admin with no keys, as an empty hub holds.
func liteHub(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/key/list") || strings.HasPrefix(r.URL.Path, "/user/list") {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"data": []}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// priceBook is the alias price book, every alias free.
type priceBook map[string]policy.Price

func (p priceBook) Price(_ context.Context, alias string) (policy.Price, error) {
	if _, ok := p[alias]; !ok {
		return policy.Price{}, fmt.Errorf("no price for %q", alias)
	}
	return policy.Price{}, nil
}

// noLeases reads no leased servers.
type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) {
	return nil, nil
}

func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// newStore opens the store on its database and empties it.
func newStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(t.Context(), schematest.DSN(t, "ladder"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.DB().ExecContext(context.Background(), `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename NOT LIKE '%migration%' LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(context.Background(), `INSERT INTO routine_merge_cursor (last_event_id)
		SELECT 0 WHERE NOT EXISTS (SELECT 1 FROM routine_merge_cursor)`); err != nil {
		t.Fatal(err)
	}
	return s
}

// newWorld builds the world over the fixture tree; newWorldFor builds it
// over a tree change first.
func newWorld(t *testing.T) *world {
	return newWorldFor(t, nil)
}

func newWorldFor(t *testing.T, change func(*policy.Tree)) *world {
	t.Helper()
	pg := newStore(t)
	tree := ladderTree(t)
	if change != nil {
		change(&tree)
	}
	w := &world{t: t, pg: pg, wf: &fakeFlows{}, tree: tree}
	kt := kubetest.New(t)
	// the pod fake: a session's end forgets its namespace through it
	old := kube.SaDirForTest(kt.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", kt.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", kt.Port)
	kube, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	w.kube = kube
	w.fj = forgetest.New(t)
	w.fj.AddRepo(demoRepo, map[string]string{"README.md": "demo\n"})
	w.fj.Grant(demoRepo, w.fj.BotUser, "write")
	w.fj.AddRepo("sf/"+codeProject, map[string]string{"README.md": "code\n"})
	st := objectstest.New(t)
	w.obj = &objects.S3{Endpoint: st.URL, Region: st.Region, Bucket: st.Bucket, AccessKey: st.AccessKey, SecretKey: st.SecretKey}
	if _, err := pg.DB().ExecContext(t.Context(), `INSERT INTO projects (name) VALUES ($1)`, demoProject); err != nil {
		t.Fatal(err)
	}
	v, _, err := pg.RecordPolicy(t.Context(), "ladder-1", tree)
	if err != nil {
		t.Fatal(err)
	}
	w.v = v
	w.f = &forge.Forgejo{BaseURL: w.fj.URL, PublicURL: "https://git.example", BotUser: w.fj.BotUser, BotPassword: w.fj.BotPassword}
	w.gw = newGatewayFake(t)
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		Prices:               priceBook{"factory/small": {}, "factory/big": {}, "factory/supervisor": {}, "factory/operator": {}, "factory/pulse": {}},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24, WallClockCap: 6 * time.Hour},
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return w.v },
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) {
			return w.v, true, nil
		},
		Workflows:   w.wf,
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
	w.cfg = cfg
	w.r = w.build(pg, kube)
	return w
}

// reTree puts tree in force again: the runner's policy reads it from now
// on.
func (w *world) reTree(change func(*policy.Tree)) {
	w.t.Helper()
	change(&w.tree)
	v, _, err := w.pg.RecordPolicy(w.t.Context(), "ladder-2", w.tree)
	if err != nil {
		w.t.Fatal(err)
	}
	w.v = v
}

// build makes the runner of the world's configuration over its fakes: the
// tests that wrap one fake rebuild it.
func (w *world) build(pg *factoryd.PGStore, kube *kube.InClusterKube) *factoryd.Runner {
	w.t.Helper()
	supervisor := &factoryd.SupervisorModel{GatewayURL: w.gw.URL, Token: "gw-token",
		Budget: worker.TokenBudget{AnswerTokens: 8192, HeadroomTokens: 16384}}
	runner, err := factoryd.NewRunner(w.cfg, pg, kube, w.f, &factoryd.Completion{Store: pg, Forgejo: w.f, LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: liteHub(w.t).URL, MasterKey: "mk", HTTP: liteHub(w.t).Client()}}, w.obj, supervisor)
	if err != nil {
		w.t.Fatal(err)
	}
	return runner
}

// repo adds the project's repository with the bot's write and the labels
// the factory's registration created.
func (w *world) repo() {
	w.t.Helper()
	w.fj.Grant(demoRepo, w.fj.BotUser, "write")
	tracks := w.tree.Processes[w.tree.Projects[demoProject].Process].Tracks
	if _, err := w.f.EnsureLabels(w.t.Context(), "demo-app", "demo-app", factoryd.ProjectIssueLabels(tracks)); err != nil {
		w.t.Fatal(err)
	}
}

// eventRows are the events of kind oldest first.
func (w *world) eventRows(kind string) []map[string]any {
	w.t.Helper()
	rows, err := w.pg.DB().QueryContext(w.t.Context(),
		`SELECT detail FROM events WHERE kind = $1 ORDER BY id`, kind)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var detail []byte
		var m map[string]any
		if err := rows.Scan(&detail); err != nil {
			w.t.Fatal(err)
		}
		if err := json.Unmarshal(detail, &m); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// trip runs one trip through the real activity, as a run's stop does.
func (w *world) trip(in factoryd.TripInput) factoryd.TripOutcome {
	w.t.Helper()
	env := new(testsuite.WorkflowTestSuite).NewTestActivityEnvironment()
	w.r.RegisterActivities(env)
	enc, err := env.ExecuteActivity(factoryd.ActivityOpenTrip, in)
	if err != nil {
		w.t.Fatalf("the trip: %v", err)
	}
	var out factoryd.TripOutcome
	if err := enc.Get(&out); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// act answers a case on a rung, as the human or the project agent does.
func (w *world) act(in factoryd.ActInput) factoryd.ActResult {
	w.t.Helper()
	res, err := w.r.Act(w.t.Context(), in)
	if err != nil {
		w.t.Fatalf("Act %+v: %v", in, err)
	}
	return res
}

// task puts a card in the store.
func (w *world) task(id, status string, change ...func(*kernel.Task)) kernel.Task {
	w.t.Helper()
	task := kernel.Task{ID: id, Kind: "agent", Status: status, Track: policy.TrackDirect,
		Repository: demoRepo, Source: kernel.SourceRoutine, Objective: "Do the work",
		RequiredCapabilities: []string{policy.ClassCoder}}
	for _, c := range change {
		c(&task)
	}
	if err := w.pg.CreateTask(w.t.Context(), task); err != nil {
		w.t.Fatal(err)
	}
	return task
}

// caseRow is a case's columns as the store holds them.
type caseRow struct {
	id     int64
	taskID string
	kind   factoryd.CaseKind
	status string
}

func (w *world) openCase(kind factoryd.CaseKind, taskID, problem string) factoryd.Case {
	w.t.Helper()
	c, _, err := w.pg.OpenCase(w.t.Context(), factoryd.Case{
		TaskID: taskID, Repository: demoRepo, Kind: kind, StateKey: taskID, Problem: problem})
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *world) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(w.t.Context(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) queryRow(query string, args ...any) *sql.Row {
	w.t.Helper()
	return w.pg.DB().QueryRowContext(w.t.Context(), query, args...)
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

// rung2Up hands a case the trip left at rung 2 up as the factory agent's
// turn ends it, and answers the face the hand-up asked for: the case's
// id, its comment and rung 3.
func (w *world) rung2Up(taskID string, out factoryd.TripOutcome) factoryd.TripOutcome {
	w.t.Helper()
	if out.Rung != 2 {
		return out
	}
	if _, err := w.r.HandUpRung2(w.t.Context(), taskID, out.CaseID, "", factoryd.RungTwoRecommendation{}, nil); err != nil {
		w.t.Fatalf("rung 2's hand-up of case %d: %v", out.CaseID, err)
	}
	c := w.caseByID(out.CaseID)
	return factoryd.TripOutcome{CaseID: c.ID, Comment: c.CommentID, Rung: 3}
}

// store methods the rows read through.
func (w *world) steps(id int64) []factoryd.CaseStep {
	w.t.Helper()
	steps, err := w.pg.CaseSteps(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return steps
}

// stepsOfRung is the case's newest step of rung rung.
func (w *world) stepsOfRung(id int64, rung int) factoryd.CaseStep {
	w.t.Helper()
	steps := w.steps(id)
	last := -1
	for i, s := range steps {
		if s.Rung == rung {
			last = i
		}
	}
	if last < 0 {
		w.t.Fatalf("case %d holds no step of rung %d: %+v", id, rung, steps)
	}
	return steps[last]
}

// humanCase is the card's case of kind handed up to the human by a rung 2
// step, as the ladder's climb leaves it.
func (w *world) humanCase(taskID string, kind factoryd.CaseKind, problem string) factoryd.Case {
	w.t.Helper()
	c := w.openCase(kind, taskID, problem)
	if _, err := w.pg.AppendCaseStep(w.t.Context(), factoryd.CaseStep{CaseID: c.ID, Rung: 2,
		Actor: kernel.ChatUser, Outcome: factoryd.StepHandedUp, Decision: factoryd.ActClose, Grounds: "the rung ended it"}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.pg.ToHuman(w.t.Context(), c.ID); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pg.Record(w.t.Context(), kernel.Event{TaskID: taskID, Repository: demoRepo,
		Kind: kernel.EventQuestionAsked, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail: map[string]any{"case_id": c.ID, "ask": problem, "offers": []factoryd.QuestionChoice{
			{Value: factoryd.AnswerKeepWaiting, Label: "Keep waiting"},
			{Value: factoryd.AnswerClose, Label: "End the card"},
		}}}); err != nil {
		w.t.Fatal(err)
	}
	return w.caseByID(c.ID)
}

// faceOf is the question row the case's face filed, its detail as the
// store keeps it.
func (w *world) faceOf(c factoryd.Case) map[string]any {
	w.t.Helper()
	for _, e := range w.eventRows(kernel.EventQuestionAsked) {
		if id, _ := e["case_id"].(float64); int64(id) == c.ID {
			return e
		}
	}
	w.t.Fatalf("case %d holds no question row", c.ID)
	return nil
}
