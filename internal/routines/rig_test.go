package routines_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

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

// codeProject is the fixture tree's code project.
const codeProject = "ai-software-factory-code"

// at is the Monday 12 October 2026, 05:40 Berlin the clocks stand at.
var at = time.Date(2026, 10, 12, 5, 40, 0, 0, berlin)

var berlin = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	return loc
}()

// fixtureTree is the policy fixture tree: the code project's weekly bump
// (Mondays 06:00 in Berlin) and audit (every 20 merges), policy.yaml's
// template pass (hourly and on each configuration version), and linkshort,
// the one project with a template.
func fixtureTree(t *testing.T) policy.Tree {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// withRoutines is tr with project's own routines replaced by rs.
func withRoutines(tr policy.Tree, project string, rs ...policy.Routine) policy.Tree {
	projects := make(map[string]policy.ProjectConfig, len(tr.Projects))
	for name, p := range tr.Projects {
		projects[name] = p
	}
	p := projects[project]
	p.Routines = rs
	projects[project] = p
	tr.Projects = projects
	return tr
}

// fakeSchedules is Temporal's schedules in memory.
type fakeSchedules struct {
	have             map[string]factoryd.ScheduleSpec
	updates, deletes int
}

func (f *fakeSchedules) List(context.Context) (map[string]factoryd.ScheduleSpec, error) {
	out := make(map[string]factoryd.ScheduleSpec, len(f.have))
	for id, s := range f.have {
		out[id] = s
	}
	return out, nil
}

func (f *fakeSchedules) Create(_ context.Context, s factoryd.ScheduleSpec) error {
	if f.have == nil {
		f.have = map[string]factoryd.ScheduleSpec{}
	}
	f.have[s.ID] = s
	return nil
}

func (f *fakeSchedules) Update(_ context.Context, s factoryd.ScheduleSpec) error {
	if f.have == nil {
		f.have = map[string]factoryd.ScheduleSpec{}
	}
	f.have[s.ID] = s
	f.updates++
	return nil
}

func (f *fakeSchedules) Delete(_ context.Context, id string) error {
	if f.have == nil {
		f.have = map[string]factoryd.ScheduleSpec{}
	}
	delete(f.have, id)
	f.deletes++
	return nil
}

// fakeWorkflows records the routine runs and card runs started, and fails
// while fail is set.
type fakeWorkflows struct {
	runs    []factoryd.RoutineRunInput
	started []string
	fail    error
}

func (w *fakeWorkflows) StartRoutineRun(_ context.Context, in factoryd.RoutineRunInput) error {
	if w.fail != nil {
		return w.fail
	}
	w.runs = append(w.runs, in)
	return nil
}

func (w *fakeWorkflows) Start(_ context.Context, taskID string) error {
	w.started = append(w.started, taskID)
	return nil
}

func (w *fakeWorkflows) Signal(context.Context, string, string, factoryd.TaskSignal) error {
	return nil
}

func (w *fakeWorkflows) Reopen(context.Context, string, string, factoryd.TaskSignal) error {
	return nil
}

func (w *fakeWorkflows) Terminate(context.Context, string, string, string) error { return nil }

func (w *fakeWorkflows) RunningRuns(context.Context) ([]factoryd.RunningRun, error) {
	return nil, nil
}

func (w *fakeWorkflows) Alive(context.Context, string) (bool, error) { return false, nil }

func (w *fakeWorkflows) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionGone, nil
}

var (
	storeOnce sync.Once
	sharedPg  *factoryd.PGStore
	sharedErr error
	versions  sync.Mutex
	versionN  int
)

// newStore is the package's one Postgres database, emptied: its tables are
// truncated, its migrations stay.
func newStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	storeOnce.Do(func() {
		sharedPg, sharedErr = factoryd.OpenStore(context.Background(), schematest.DSN(t, "routines"))
	})
	if sharedErr != nil {
		t.Fatal(sharedErr)
	}
	s := sharedPg
	if _, err := s.DB().ExecContext(t.Context(), `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename NOT LIKE '%migration%' LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	// the merge pass's cursor is one row the migrations seed: the truncate
	// took it, so it is put back at 0
	if _, err := s.DB().ExecContext(t.Context(), `INSERT INTO routine_merge_cursor (last_event_id)
		SELECT 0 WHERE NOT EXISTS (SELECT 1 FROM routine_merge_cursor)`); err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(w.t.Context(), q, args...); err != nil {
		w.t.Fatalf("%s: %v", q, err)
	}
}

// world is a runner and a store on the fixture tree, with the code project
// in the store, a Forgejo that holds no repository, and a recorder of the
// routine runs started.
type world struct {
	t    *testing.T
	pg   *factoryd.PGStore
	fj   *forgetest.Forgejo
	f    *forge.Forgejo
	tree policy.Tree
	v    policy.Version
	r    *factoryd.Runner
	wf   *fakeWorkflows
	// passes, cards and passErr are what TemplatePass answers.
	passes  int
	cards   int
	passErr error
}

// newWorld is a world over tr; change edits the tree before it is recorded.
func newWorld(t *testing.T, tr policy.Tree, change func(*policy.Tree)) *world {
	t.Helper()
	w := &world{t: t, pg: newStore(t), fj: forgetest.New(t), wf: &fakeWorkflows{}, tree: tr}
	w.f = &forge.Forgejo{BaseURL: w.fj.URL, PublicURL: "https://git.example", BotUser: w.fj.BotUser, BotPassword: w.fj.BotPassword}
	if change != nil {
		change(&w.tree)
	}
	versions.Lock()
	versionN++
	name := fmt.Sprintf("routines-%d", versionN)
	versions.Unlock()
	v, _, err := w.pg.RecordPolicy(t.Context(), name, w.tree)
	if err != nil {
		t.Fatal(err)
	}
	w.v = v
	w.exec(`INSERT INTO projects (name) VALUES ($1)`, codeProject)
	st := objectstest.New(t)
	obj := &objects.S3{Endpoint: st.URL, Region: st.Region, Bucket: st.Bucket, AccessKey: st.AccessKey, SecretKey: st.SecretKey}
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
		Policy:               func() policy.Version { return w.v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return w.v, true, nil },
		Workflows:            w.wf,
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
	}
	if w.r, err = factoryd.NewRunner(cfg, w.pg, nil, w.f, nil, obj, &factoryd.SupervisorModel{}); err != nil {
		t.Fatal(err)
	}
	w.r.Routines = w.pg
	return w
}

// setTree records the tree as it stands now as the version in force.
func (w *world) setTree() {
	w.t.Helper()
	v, _, err := w.pg.RecordPolicy(w.t.Context(), fmt.Sprintf("routines-%p-%d", &w.tree, w.v.ID+1), w.tree)
	if err != nil {
		w.t.Fatal(err)
	}
	w.v = v
}

// repo adds the project's repository with the bot's write and the labels
// the factory's registration created, as a factory that registered the
// project holds.
func (w *world) repo() {
	w.t.Helper()
	w.fj.AddRepo("sf/"+codeProject, map[string]string{"README.md": "code\n"})
	w.fj.Grant("sf/"+codeProject, w.fj.BotUser, "write")
	tracks := w.tree.Processes[w.tree.Projects[codeProject].Process].Tracks
	if _, err := w.f.EnsureLabels(w.t.Context(), "sf", codeProject, factoryd.ProjectIssueLabels(tracks)); err != nil {
		w.t.Fatal(err)
	}
}

// templatePass counts the passes and answers cards.
func (w *world) templatePass() {
	w.t.Helper()
	w.r.TemplatePass = func(context.Context) (int, error) {
		w.passes++
		return w.cards, w.passErr
	}
}

// routines is the factory's routines service over the store, the fake
// schedules and the recorded workflow starts.
func (w *world) routines(sched *fakeSchedules) *factoryd.Routines {
	return &factoryd.Routines{Store: w.pg, Events: w.pg, Current: func() policy.Version { return w.v },
		Schedules: sched, Workflows: w.wf, Now: func() time.Time { return at }}
}

// run is one run of routine, due at when.
func (w *world) run(project, routine, trigger string, when time.Time) (factoryd.RoutineRunResult, error) {
	return w.r.RoutineRun(w.t.Context(), factoryd.RoutineRunInput{Project: project, Routine: routine, Trigger: trigger, Due: when})
}

// events are the routine_ran events oldest first.
func (w *world) events() []eventRow { return w.eventRows(kernel.EventRoutineRan) }

// eventRow is an event's row of one kind.
type eventRow struct {
	kind    string
	taskID  string
	detail  map[string]any
	repo    string
	issueNo int64
}

// eventRows are the events of kind oldest first.
func (w *world) eventRows(kind string) []eventRow {
	w.t.Helper()
	rows, err := w.pg.DB().QueryContext(w.t.Context(),
		`SELECT kind, coalesce(task_id, ''), coalesce(issue_number, 0), coalesce(repository, ''), detail FROM events WHERE kind = $1 ORDER BY id`, kind)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []eventRow
	for rows.Next() {
		var e eventRow
		var detail []byte
		if err := rows.Scan(&e.kind, &e.taskID, &e.issueNo, &e.repo, &detail); err != nil {
			w.t.Fatal(err)
		}
		if err := json.Unmarshal(detail, &e.detail); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// runs are the routine's runs oldest first.
func (w *world) runs(project, routine string) []factoryd.RoutineRun {
	w.t.Helper()
	rs, err := w.pg.RoutineRuns(w.t.Context(), project, routine, 100)
	if err != nil {
		w.t.Fatal(err)
	}
	for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
		rs[i], rs[j] = rs[j], rs[i]
	}
	return rs
}

// oneCard is the store's one task.
func (w *world) oneCard() kernel.Task {
	w.t.Helper()
	var n int
	var id string
	if err := w.pg.DB().QueryRowContext(w.t.Context(), `SELECT count(*), coalesce(min(id), '') FROM tasks`).Scan(&n, &id); err != nil || n != 1 {
		w.t.Fatalf("%d tasks (%v), want one", n, err)
	}
	card, ok, err := w.pg.Task(w.t.Context(), id)
	if err != nil || !ok {
		w.t.Fatalf("the one task: %v %v", ok, err)
	}
	return card
}

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }

func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) { return nil, nil }

// bumpAsHuman is the fixture tree with the weekly bump filed for a person:
// the routine the run rules are tested on.
func bumpAsHuman(t *testing.T) policy.Tree {
	t.Helper()
	tr := fixtureTree(t)
	bump, _ := tr.Routine(codeProject, "weekly-bump")
	bump.Files = policy.FilesHuman
	return withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit"))
}

func mustRoutine(t *testing.T, tr policy.Tree, project, name string) policy.Routine {
	t.Helper()
	rt, ok := tr.Routine(project, name)
	if !ok {
		t.Fatalf("no routine %s/%s", project, name)
	}
	return rt
}
