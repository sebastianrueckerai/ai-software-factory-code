package console

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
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
	views  []upkeep.RoutineView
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
	if slices.ContainsFunc(f.views, func(v upkeep.RoutineView) bool { return v.Project == project && v.Routine.Name == routine }) {
		return nil
	}
	return fmt.Errorf("routine %s of project %q: %w", routine, project, kernel.ErrNotFound)
}

func (f *fakeRoutines) Views(_ context.Context, project string) ([]upkeep.RoutineView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []upkeep.RoutineView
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
	if i := slices.IndexFunc(f.views, func(v upkeep.RoutineView) bool { return v.Routine.Name == routine }); skip && len(f.views[i].Routine.Schedule) == 0 {
		return upkeep.ErrOnDemand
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
	run.Project, run.Routine, run.Run, run.Trigger = project, routine, 1, cmp.Or(run.Trigger, upkeep.TriggerRunNow)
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
func weeklyBump() upkeep.RoutineView {
	return upkeep.RoutineView{Project: "ai-software-factory-code",
		Routine: policy.Routine{Name: "weekly-bump", Title: "Weekly bump", Files: policy.FilesHuman, Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}}},
		State:   upkeep.RoutineState{Project: "ai-software-factory-code", Routine: "weekly-bump"},
		Next:    time.Date(2026, 10, 20, 6, 0, 0, 0, time.UTC), NextWords: "Mon 20 Oct 06:00", NextLayout: "Mon 2 Jan 15:04", Column: "queued"}
}

// htmxPost is post as htmx sends it: the answer is the board's fragment.
func htmxPost(path string, form url.Values) *http.Request {
	req := post(path, form)
	req.Header.Set("HX-Request", "true")
	return req
}
