package console

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// fakeRoutines is the Routines port over views and runs set by a test.
// runs are keyed by project+"/"+routine, newest first; skips holds the
// login of a pending Skip once, "" once undone, and a skip of a routine
// without a schedule is refused, as the service's; ran lists each Run now as
// project/routine. runNow, when set, is the run a Run now leaves, which
// the fake numbers after the newest and stores; without it a Run now
// leaves no run. A Run now leaves a pending skip, as the store does.
type fakeRoutines struct {
	mu     sync.Mutex
	views  []factoryd.RoutineView
	runs   map[string][]factoryd.RoutineRun
	skips  map[string]string
	ran    []string
	runNow func(project, routine string) (factoryd.RoutineRun, error)
	// limits are the limits Runs was asked for, runsErr its failure, and
	// onSkip changes the views when a Skip once is set or undone, under mu
	limits  []int
	runsErr error
	onSkip  func(project, routine string, skip bool)
	// needsMe holds the side a live toggle set, "human by <login>" or
	// "agent by <login>", "" once undone
	needsMe map[string]string
}

// known reports whether project's board shows routine, as the service's
// routine key does; the caller holds mu.
func (f *fakeRoutines) known(project, routine string) error {
	if slices.ContainsFunc(f.views, func(v factoryd.RoutineView) bool { return v.Project == project && v.Routine.Name == routine }) {
		return nil
	}
	return fmt.Errorf("routine %s of project %q: %w", routine, project, factoryd.ErrNotFound)
}

func (f *fakeRoutines) Views(_ context.Context, project string) ([]factoryd.RoutineView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []factoryd.RoutineView
	for _, v := range f.views {
		if v.Project == project {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *fakeRoutines) Runs(_ context.Context, project, routine string, limit int) ([]factoryd.RoutineRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.known(project, routine); err != nil {
		return nil, err
	}
	f.limits = append(f.limits, limit)
	if f.runsErr != nil {
		return nil, f.runsErr
	}
	runs := f.runs[project+"/"+routine]
	return slices.Clone(runs[:min(limit, len(runs))]), nil
}

func (f *fakeRoutines) RunOfTask(_ context.Context, taskID string) (factoryd.RoutineRun, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var first factoryd.RoutineRun
	for _, runs := range f.runs {
		for _, run := range runs {
			if run.TaskID == taskID && (first.Run == 0 || run.Run < first.Run) {
				first = run
			}
		}
	}
	return first, first.Run > 0, nil
}

func (f *fakeRoutines) Skip(_ context.Context, project, routine string, skip bool, by string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.known(project, routine); err != nil {
		return err
	}
	if i := slices.IndexFunc(f.views, func(v factoryd.RoutineView) bool { return v.Routine.Name == routine }); skip && len(f.views[i].Routine.Schedule) == 0 {
		return factoryd.ErrOnDemand
	}
	if f.skips == nil {
		f.skips = map[string]string{}
	}
	if !skip {
		by = ""
	}
	f.skips[project+"/"+routine] = by
	if f.onSkip != nil {
		f.onSkip(project, routine, skip)
	}
	return nil
}

func (f *fakeRoutines) RunNow(_ context.Context, project, routine string) error {
	key := project + "/" + routine
	f.mu.Lock()
	err := f.known(project, routine)
	if err == nil {
		f.ran = append(f.ran, key)
	}
	hook := f.runNow
	f.mu.Unlock()
	if err != nil || hook == nil {
		return err
	}
	run, err := hook(project, routine)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runs == nil {
		f.runs = map[string][]factoryd.RoutineRun{}
	}
	run.Project, run.Routine, run.Run, run.Trigger = project, routine, 1, cmp.Or(run.Trigger, factoryd.TriggerRunNow)
	if runs := f.runs[key]; len(runs) > 0 {
		run.Run = runs[0].Run + 1
	}
	f.runs[key] = append([]factoryd.RoutineRun{run}, f.runs[key]...)
	return nil
}

func (f *fakeRoutines) NeedsMe(_ context.Context, project, routine string, needsMe *bool, by string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.known(project, routine); err != nil {
		return err
	}
	if f.needsMe == nil {
		f.needsMe = map[string]string{}
	}
	side := ""
	if needsMe != nil {
		side = map[bool]string{true: "human", false: "agent"}[*needsMe] + " by " + by
	}
	f.needsMe[project+"/"+routine] = side
	return nil
}

// weeklyBump is the code project's weekly bump as its board shows it
// with a Skip once pending: the next run after the skipped one.
func weeklyBump() factoryd.RoutineView {
	return factoryd.RoutineView{Project: "ai-software-factory-code",
		Routine: policy.Routine{Name: "weekly-bump", Title: "Weekly bump", Files: policy.FilesHuman, Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}}},
		State:   factoryd.RoutineState{Project: "ai-software-factory-code", Routine: "weekly-bump"},
		Next:    time.Date(2026, 10, 20, 6, 0, 0, 0, time.UTC), NextWords: "Mon 20 Oct 06:00", NextLayout: "Mon 2 Jan 15:04", Column: "queued"}
}

// htmxPost is post as htmx sends it: the answer is the board's fragment.
func htmxPost(path string, form url.Values) *http.Request {
	req := post(path, form)
	req.Header.Set("HX-Request", "true")
	return req
}

// Skip once marks the routine's next run for the member and answers the
// board alone; the undo clears the mark. Each is one event with its via
// on the project's repository.
func TestRoutineSkipAnswersWithTheBoardAlone(t *testing.T) {
	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{weeklyBump()}
	ck, s := r.loggedIn(t)
	const path = "/routines/ai-software-factory-code/weekly-bump/skip"

	rec := r.do(htmxPost(path, url.Values{"csrf": {s.csrf}}), ck)
	if !pressRefreshes(rec) {
		t.Fatalf("skip = %d:\n%s", rec.Code, rec.Body)
	}
	if by := r.routines.skips["ai-software-factory-code/weekly-bump"]; by != "sebastian" {
		t.Fatalf("the skip reached the port as %q", by)
	}
	rec = r.do(htmxPost(path, url.Values{"csrf": {s.csrf}, "undo": {"1"}}), ck)
	if !pressRefreshes(rec) {
		t.Fatalf("undo = %d:\n%s", rec.Code, rec.Body)
	}
	if by, ok := r.routines.skips["ai-software-factory-code/weekly-bump"]; !ok || by != "" {
		t.Fatalf("the undo left %q", by)
	}
	var got []string
	for _, e := range r.events.all() {
		got = append(got, fmt.Sprintf("%s %s %s %s %v", e.Kind, e.Repository, e.Actor, e.Via, e.Detail))
	}
	equal(t, "the events", got, []string{
		"routine_skipped sf/code sebastian button map[project:ai-software-factory-code routine:weekly-bump undo:false]",
		"routine_skipped sf/code sebastian button map[project:ai-software-factory-code routine:weekly-bump undo:true]",
	})

	// a browser's form goes back to the board; a routine the project
	// does not run is 404 and leaves no event
	rec = r.do(post(path, url.Values{"csrf": {s.csrf}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the form's skip = %d", rec.Code)
	}
	before := r.events.count()
	if rec = r.do(htmxPost("/routines/ai-software-factory-code/nightly/skip", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown routine = %d %s", rec.Code, rec.Body)
	}
	if r.events.count() != before {
		t.Fatal("an unknown routine left an event")
	}
	if rec = r.do(htmxPost("/routines/nowhere/weekly-bump/skip", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusNotFound {
		t.Fatalf("a missing project = %d %s", rec.Code, rec.Body)
	}
	if r.events.count() != before {
		t.Fatal("a missing project left an event")
	}
	// a routine that runs on demand has no next run to skip: 409 with the
	// act that runs it, and no event
	r.routines.views = append(r.routines.views, factoryd.RoutineView{Project: "ai-software-factory-code",
		Routine: policy.Routine{Name: "agent-map", Title: "Regenerate the agent context map", Files: policy.FilesReport, Pass: policy.PassAgentdoc}})
	rec = r.do(htmxPost("/routines/ai-software-factory-code/agent-map/skip", url.Values{"csrf": {s.csrf}}), ck)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Routine agent-map runs on demand: it has no next run to skip. Run now starts a run.") {
		t.Fatalf("the skip of an on-demand routine = %d %s", rec.Code, rec.Body)
	}
	if _, ok := r.routines.skips["ai-software-factory-code/agent-map"]; ok || r.events.count() != before {
		t.Fatal("the refused skip reached the port or left an event")
	}
}

// The live toggle: a human or agent routine's ghost names the side in
// force and its drawer offers its flip, an override offers the undo, and
// a pull-request routine offers none. Each flip is one event with its via,
// the undo follows the config again, and a routine the project does not
// run is 404 without an event.
func TestRoutineToggle(t *testing.T) {
	r := newRig(t)
	nightly := factoryd.RoutineView{Project: "ai-software-factory-code",
		Routine: policy.Routine{Name: "nightly", Title: "Nightly", Files: policy.FilesHuman, Schedule: []policy.Trigger{{Cron: "0 3 * * *"}}},
		State:   factoryd.RoutineState{Project: "ai-software-factory-code", Routine: "nightly"}}
	roll := factoryd.RoutineView{Project: "ai-software-factory-code",
		Routine: policy.Routine{Name: "roll-prs", Title: "Roll PRs", Files: policy.FilesPullRequest, Schedule: []policy.Trigger{{On: "push-main"}}},
		State:   factoryd.RoutineState{Project: "ai-software-factory-code", Routine: "roll-prs"}}
	no := false
	overridden := nightly
	overridden.Routine.Name, overridden.Routine.Title = "nightly-hold", "Nightly hold"
	overridden.State.Routine = "nightly-hold"
	overridden.State.NeedsMe, overridden.State.NeedsMeBy = &no, "sebastian"
	r.routines.views = []factoryd.RoutineView{weeklyBump(), audit(), overridden, roll}
	ck, s := r.loggedIn(t)
	queued := col(t, r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ck).Body.String(), "Queued")
	// the side shows on the ghost; its flip is the routine drawer's act
	form := `<form method="post" action="/routines/ai-software-factory-code/%s/needs-me" hx-post="/routines/ai-software-factory-code/%s/needs-me" hx-target="#drawer" hx-swap="innerHTML" class="answer" data-answer="%s">` +
		`<input type="hidden" name="csrf" value="` + s.csrf + `"><input type="hidden" name="project" value="ai-software-factory-code">` +
		`<input type="hidden" name="from" value="drawer"><input type="hidden" name="tab" value="overview">%s` + "\n" +
		`<button type="submit" class="pick">%s</button>`
	acts := func(name string) string {
		return r.do(httptest.NewRequest(http.MethodGet, "/routines/ai-software-factory-code/"+name+"/drawer?project=ai-software-factory-code", nil), ck).Body.String()
	}
	if want := fmt.Sprintf(form, "weekly-bump", "weekly-bump", factoryd.KeyRunAlone, `<input type="hidden" name="needs_me" value="0">`, "Let it run alone"); !strings.Contains(acts("weekly-bump"), want) {
		t.Fatalf("the bump's drawer lacks its flip to the agent side:\n%s", acts("weekly-bump"))
	}
	if !strings.Contains(ghostIn(t, queued, "weekly-bump"), "human card") {
		t.Fatalf("the bump's ghost names no side:\n%s", ghostIn(t, queued, "weekly-bump"))
	}
	if want := fmt.Sprintf(form, "audit", "audit", factoryd.AnswerNeedsMe, `<input type="hidden" name="needs_me" value="1">`, "Give it to me"); !strings.Contains(acts("audit"), want) {
		t.Fatalf("the audit's drawer lacks its flip to the human side:\n%s", acts("audit"))
	}
	if want := fmt.Sprintf(form, "nightly-hold", "nightly-hold", factoryd.KeyFollowFile, `<input type="hidden" name="undo" value="1">`, "Follow the file"); !strings.Contains(acts("nightly-hold"), want) {
		t.Fatalf("an overridden routine's drawer lacks the undo:\n%s", acts("nightly-hold"))
	}
	if !strings.Contains(ghostIn(t, queued, "nightly-hold"), "agent card") {
		t.Fatalf("the override's ghost names no side:\n%s", ghostIn(t, queued, "nightly-hold"))
	}
	if d := acts("roll-prs"); strings.Contains(d, "needs-me") {
		t.Fatalf("a pull-request routine carries the toggle:\n%s", d)
	}

	for _, tt := range []struct {
		routine, field, side string
	}{
		{"weekly-bump", "needs_me=0", "agent by sebastian"},
		{"audit", "needs_me=1", "human by sebastian"},
		{"nightly-hold", "undo=1", ""},
	} {
		name, value, _ := strings.Cut(tt.field, "=")
		rec := r.do(htmxPost("/routines/ai-software-factory-code/"+tt.routine+"/needs-me", url.Values{"csrf": {s.csrf}, name: {value}}), ck)
		if !pressRefreshes(rec) {
			t.Fatalf("%s = %d:\n%s", tt.field, rec.Code, rec.Body)
		}
		if got := r.routines.needsMe["ai-software-factory-code/"+tt.routine]; got != tt.side {
			t.Fatalf("%s reached the port as %q", tt.field, got)
		}
	}
	var got []string
	for _, e := range r.events.all() {
		got = append(got, fmt.Sprintf("%s %s %s %s %s %v", e.Kind, e.Repository, e.Actor, e.Via, e.TaskID, e.Detail))
	}
	equal(t, "the events", got, []string{
		"routine_needs_me sf/code sebastian button  map[needs_me:false project:ai-software-factory-code routine:weekly-bump undo:false]",
		"routine_needs_me sf/code sebastian button  map[needs_me:true project:ai-software-factory-code routine:audit undo:false]",
		"routine_needs_me sf/code sebastian button  map[needs_me:false project:ai-software-factory-code routine:nightly-hold undo:true]",
	})

	before := r.events.count()
	if rec := r.do(htmxPost("/routines/ai-software-factory-code/gone/needs-me", url.Values{"csrf": {s.csrf}, "needs_me": {"1"}}), ck); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown routine = %d %s", rec.Code, rec.Body)
	}
	if r.events.count() != before || len(r.routines.needsMe) != 3 {
		t.Fatal("an unknown routine toggled or left an event")
	}
}

// Run now starts a run and the action answers with what it did once its
// outcome is in: the card it filed and the column it waits in, the hold
// that kept it, or "Running…" when no outcome came within the wait. The
// button's press answers the board alone.
func TestRoutineRunNowAnswersHeld(t *testing.T) {
	wait, poll := runNowWait, runNowPoll
	runNowWait, runNowPoll = 50*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { runNowWait, runNowPoll = wait, poll })

	r := newRig(t)
	r.routines.views = []factoryd.RoutineView{weeklyBump()}
	r.tasks.set("", factoryd.Task{ID: "t-790", Kind: "human", Status: "waiting-human", Repository: "sf/code", IssueNumber: 790, Source: factoryd.SourceRoutine})
	ck, s := r.loggedIn(t)
	const path = "/routines/ai-software-factory-code/weekly-bump/run"
	leaves := func(run factoryd.RoutineRun) func(string, string) (factoryd.RoutineRun, error) {
		return func(string, string) (factoryd.RoutineRun, error) { return run, nil }
	}
	note := func(hook func(string, string) (factoryd.RoutineRun, error)) string {
		t.Helper()
		r.routines.runNow = hook
		text, err := r.c.doRoutineRun(t.Context(), actor{s: s, via: factoryd.ViaButton}, "ai-software-factory-code", "weekly-bump")
		if err != nil {
			t.Fatalf("run now: %v", err)
		}
		return text
	}
	// laterCron is a Run now whose held run a cron run lands after
	laterCron := func(project, routine string) (factoryd.RoutineRun, error) {
		r.routines.mu.Lock()
		defer r.routines.mu.Unlock()
		key := project + "/" + routine
		held := factoryd.RoutineRun{Project: project, Routine: routine, Run: r.routines.runs[key][0].Run + 1, Trigger: factoryd.TriggerRunNow,
			Outcome: "held", Note: "held: #781 is still open"}
		r.routines.runs[key] = append([]factoryd.RoutineRun{held}, r.routines.runs[key]...)
		return factoryd.RoutineRun{Trigger: "cron", Outcome: "no change"}, nil
	}

	equal(t, "held", note(leaves(factoryd.RoutineRun{Outcome: "held", Note: "held: #781 is still open"})), "Held: #781 is still open")
	equal(t, "filed", note(leaves(factoryd.RoutineRun{Outcome: "filed", TaskID: "t-790", Issue: 790})), "Filed #790 in Needs you")
	equal(t, "no change", note(leaves(factoryd.RoutineRun{Outcome: "no change"})), "No change")
	equal(t, "a report", note(leaves(factoryd.RoutineRun{Outcome: "reported", Note: "regenerated 4 files, commit d0c5d0c"})), "Regenerated 4 files, commit d0c5d0c")
	equal(t, "behind a later cron run", note(laterCron), "Held: #781 is still open")
	equal(t, "an earlier run's outcome", note(nil), "Running…")
	equal(t, "the run of another trigger", note(leaves(factoryd.RoutineRun{Trigger: "cron", Outcome: "filed", TaskID: "t-790", Issue: 790})), "Running…")
	equal(t, "a run without its outcome", note(leaves(factoryd.RoutineRun{})), "Running…")

	if len(r.routines.ran) != 8 {
		t.Fatalf("ran %v", r.routines.ran)
	}
	var got []string
	for _, e := range r.events.all() {
		got = append(got, fmt.Sprintf("%s %s %s %s %d %s %v", e.Kind, e.Repository, e.Actor, e.Via, e.IssueNumber, e.TaskID, e.Detail))
	}
	const detail = "map[outcome:%s project:ai-software-factory-code routine:weekly-bump]"
	equal(t, "the events", got, []string{
		"routine_run_now sf/code sebastian button 0  " + fmt.Sprintf(detail, "held"),
		"routine_run_now sf/code sebastian button 790 t-790 " + fmt.Sprintf(detail, "filed"),
		"routine_run_now sf/code sebastian button 0  " + fmt.Sprintf(detail, "no change"),
		"routine_run_now sf/code sebastian button 0  " + fmt.Sprintf(detail, "reported"),
		"routine_run_now sf/code sebastian button 0  " + fmt.Sprintf(detail, "held"),
		"routine_run_now sf/code sebastian button 0  " + fmt.Sprintf(detail, "pending"),
		"routine_run_now sf/code sebastian button 0  " + fmt.Sprintf(detail, "pending"),
		"routine_run_now sf/code sebastian button 0  " + fmt.Sprintf(detail, "pending"),
	})

	// a pending Skip once stays for the run it was set for
	if rec := r.do(htmxPost("/routines/ai-software-factory-code/weekly-bump/skip", url.Values{"csrf": {s.csrf}}), ck); !pressRefreshes(rec) {
		t.Fatalf("skip = %d %s", rec.Code, rec.Body)
	}
	equal(t, "a Run now beside a skip", note(leaves(factoryd.RoutineRun{Outcome: "no change"})), "No change")
	if by := r.routines.skips["ai-software-factory-code/weekly-bump"]; by != "sebastian" {
		t.Fatalf("the Run now took the skip: %q", by)
	}

	if rec := r.do(htmxPost(path, url.Values{"csrf": {s.csrf}}), ck); !pressRefreshes(rec) {
		t.Fatalf("the board's run now = %d %s", rec.Code, rec.Body)
	}
	before := r.events.count()
	if rec := r.do(htmxPost("/routines/ai-software-factory-code/nightly/run", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown routine = %d %s", rec.Code, rec.Body)
	}
	if r.events.count() != before || len(r.routines.ran) != 10 {
		t.Fatal("an unknown routine ran or left an event")
	}
}
