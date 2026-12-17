package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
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
	have             map[string]upkeep.ScheduleSpec
	updates, deletes int
}

func (f *fakeSchedules) List(context.Context) (map[string]upkeep.ScheduleSpec, error) {
	out := make(map[string]upkeep.ScheduleSpec, len(f.have))
	for id, s := range f.have {
		out[id] = s
	}
	return out, nil
}

func (f *fakeSchedules) Create(_ context.Context, s upkeep.ScheduleSpec) error {
	if f.have == nil {
		f.have = map[string]upkeep.ScheduleSpec{}
	}
	f.have[s.ID] = s
	return nil
}

func (f *fakeSchedules) Update(_ context.Context, s upkeep.ScheduleSpec) error {
	if f.have == nil {
		f.have = map[string]upkeep.ScheduleSpec{}
	}
	f.have[s.ID] = s
	f.updates++
	return nil
}

func (f *fakeSchedules) Delete(_ context.Context, id string) error {
	if f.have == nil {
		f.have = map[string]upkeep.ScheduleSpec{}
	}
	delete(f.have, id)
	f.deletes++
	return nil
}

// fakeWorkflows records the routine runs and card runs started, and fails
// while fail is set.
type fakeWorkflows struct {
	runs    []activityio.RoutineRunInput
	started []string
	fail    error
}

func (w *fakeWorkflows) StartRoutineRun(_ context.Context, in activityio.RoutineRunInput) error {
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

func (w *fakeWorkflows) Signal(context.Context, string, string, activityio.TaskSignal) error {
	return nil
}

func (w *fakeWorkflows) Reopen(context.Context, string, string, activityio.TaskSignal) error {
	return nil
}

func (w *fakeWorkflows) Terminate(context.Context, string, string, string) error { return nil }

func (w *fakeWorkflows) RunningRuns(context.Context) ([]activityio.RunningRun, error) {
	return nil, nil
}

func (w *fakeWorkflows) Alive(context.Context, string) (bool, error) { return false, nil }

func (w *fakeWorkflows) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionGone, nil
}

func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(w.t.Context(), q, args...); err != nil {
		w.t.Fatalf("%s: %v", q, err)
	}
}

// world is the scheduled jobs and a store on the fixture tree, with the code project
// in the store, a Forgejo that holds no repository, and a recorder of the
// routine runs started.
type world struct {
	t    *testing.T
	pg   *upkeep.Store
	fj   *forgetest.Forgejo
	f    *forge.Forgejo
	tree policy.Tree
	v    policy.Version
	r    *upkeep.Jobs
	wf   *fakeWorkflows
}

// newWorld is a world over tr; change edits the tree before it is recorded.
func newWorld(t *testing.T, tr policy.Tree, change func(*policy.Tree)) *world {
	t.Helper()
	w := &world{t: t, pg: &upkeep.Store{PGStore: factorydtest.Store(t, "routines")}, fj: forgetest.New(t), wf: &fakeWorkflows{}, tree: tr}
	w.f = &forge.Forgejo{BaseURL: w.fj.URL, PublicURL: "https://git.example", BotUser: w.fj.BotUser, BotPassword: w.fj.BotPassword}
	if change != nil {
		change(&w.tree)
	}
	v, _, err := w.pg.RecordPolicy(t.Context(), "routines", w.tree)
	if err != nil {
		t.Fatal(err)
	}
	w.v = v
	st := objectstest.New(t)
	obj := &objects.S3{Endpoint: st.URL, Region: st.Region, Bucket: st.Bucket, AccessKey: st.AccessKey, SecretKey: st.SecretKey}
	w.r = &upkeep.Jobs{Store: w.pg, Routines: w.pg, Forgejo: w.f, Timeline: &factoryd.Timeline{Objects: obj, Events: w.pg, Store: w.pg},
		Policy: func() policy.Version { return w.v }, Workflows: w.wf, GitBaseURL: factorydtest.Config(nil).GitBaseURL}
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

// routines is the factory's routines service over the store, the fake
// schedules and the recorded workflow starts.
func (w *world) routines(sched *fakeSchedules) *upkeep.Routines {
	return &upkeep.Routines{Store: w.pg, Events: w.pg, Current: func() policy.Version { return w.v },
		Schedules: sched, Workflows: w.wf, Now: func() time.Time { return at }}
}

// run is one run of routine, due at when.
func (w *world) run(project, routine, trigger string, when time.Time) (upkeep.RoutineRunResult, error) {
	return w.r.RoutineRun(w.t.Context(), activityio.RoutineRunInput{Project: project, Routine: routine, Trigger: trigger, Due: when})
}

// events are the details of the routine_ran events, oldest first.
func (w *world) events() []map[string]any {
	w.t.Helper()
	rows, err := w.pg.DB().QueryContext(w.t.Context(), `SELECT detail FROM events WHERE kind = $1 ORDER BY id`, kernel.EventRoutineRan)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		var detail map[string]any
		if err := rows.Scan(&raw); err != nil {
			w.t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &detail); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// runs are the routine's runs oldest first.
func (w *world) runs(project, routine string) []kernel.RoutineRun {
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
