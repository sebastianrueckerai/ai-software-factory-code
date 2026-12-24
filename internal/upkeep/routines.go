package upkeep

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// Routines starts the routines' runs (roadmap 267): a Temporal schedule
// for each cron trigger of the tree, the merge counters for the merge
// triggers, and the runs of the event triggers and of Run now.
type Routines struct {
	Store     RoutineStore
	Events    MergeEvents
	Current   func() policy.Version
	Schedules Schedules
	Workflows factoryd.Workflows
	Now       func() time.Time
}

// MergeEvents reads the merges the merge pass counts.
type MergeEvents interface {
	// MergedEvents are the pull_request_merged events with an id above
	// after, oldest first, at most limit.
	MergedEvents(ctx context.Context, after int64, limit int) ([]kernel.Event, error)
}

// RoutineView is a routine as a project's board shows it. Project is the
// board's project and State.Project the routine's key in the store, ""
// for policy.yaml's template pass, which runs once for every project with
// a template.
type RoutineView struct {
	Project string
	Routine policy.Routine
	State   RoutineState
	// Next is the next cron run, the one after when a Skip once is
	// pending, zero for a routine without a cron trigger, and Soon says
	// it is under an hour away and the run after it a day or more later.
	Next time.Time
	Soon bool
	// NextWords is "Mon 06:00" within a week, else "Mon 20 Oct 06:00",
	// Next in NextLayout in the policy's zone, "after 6 more merges" (past
	// a pending skip's run too), the event's words, or "" for a routine
	// that runs on demand.
	NextWords  string
	NextLayout string
	// MergesLeft are the merges before the next merge-counted run, 0
	// for a routine whose next run is a time or an event.
	MergesLeft int
	// Last is the newest run, zero before the first.
	Last kernel.RoutineRun
	// Open is the open card of the routine's runs, nil for none, and Held
	// says the newest run was held: it filed nothing, as the card of a run
	// before is still open. Last.Note says so ("held: #781 is still
	// open").
	Open *kernel.Task
	Held bool
	// Column is the preview's column, always "queued":
	// needs-you holds only what needs a human's action now, and a
	// routine's work lands there only as its filed card waiting on the
	// human, through the normal card flow.
	Column string
}

const (
	// mergeBatch bounds the events one read of the merge pass takes.
	mergeBatch = 100
	// reconcileEvery sets back a schedule changed or deleted by hand in
	// Temporal.
	reconcileEvery = time.Hour
)

// Loop reconciles the schedules at its start, at each new version and
// every reconcileEvery, starts the configuration-version routines once
// per version, and passes the merges every poll until ctx ends. A failure
// logs once until it recovers.
func (r *Routines) Loop(ctx context.Context, poll time.Duration) {
	var reconciled, started int64
	var at time.Time
	var last string
	for {
		v := r.Current()
		var errs []error
		if v.ID != reconciled || r.Now().Sub(at) >= reconcileEvery {
			err := r.Reconcile(ctx)
			if err == nil {
				reconciled, at = v.ID, r.Now()
			}
			errs = append(errs, err)
		}
		if v.ID != started {
			err := r.ConfigurationVersion(ctx)
			if err == nil {
				started = v.ID
			}
			errs = append(errs, err)
		}
		errs = append(errs, r.MergePass(ctx))
		if err := errors.Join(errs...); err != nil && err.Error() != last {
			log.Printf("routines: %v", err)
			last = err.Error()
		} else if err == nil {
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

// Reconcile makes Temporal's routine schedules the tree's cron triggers:
// it creates the missing, updates the changed and deletes the rest. It
// creates the state row of every routine first, which the merge pass
// bumps.
func (r *Routines) Reconcile(ctx context.Context) error {
	tree := r.Current().Tree
	zone := tree.Document.TimeZone
	if zone == "" {
		zone = "UTC"
	}
	desired := map[string]ScheduleSpec{}
	for key, rs := range ownRoutines(tree) {
		for _, rt := range rs {
			if _, err := r.Store.RoutineState(ctx, key, rt.Name); err != nil {
				return err
			}
			// never 0, which reads back as the server's default
			window := 24 * time.Hour
			if rt.MissedRule() == policy.MissedSkip {
				window = 10 * time.Second
			}
			for i, t := range rt.Schedule {
				if t.Cron == "" {
					continue
				}
				in := activityio.RoutineRunInput{Project: key, Routine: rt.Name, Trigger: "cron"}
				id := factoryd.RoutineRunPrefix(in) + "/" + strconv.Itoa(i)
				desired[id] = ScheduleSpec{ID: id, Cron: t.Cron, TimeZone: zone, CatchupWindow: window, Input: in}
			}
		}
	}
	have, err := r.Schedules.List(ctx)
	if err != nil {
		return fmt.Errorf("list the schedules: %w", err)
	}
	changed := 0
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(desired)) {
		want := desired[id]
		got, ok := have[id]
		var err error
		switch {
		case !ok:
			// a schedule List did not see yet stands: it takes the spec
			if err = r.Schedules.Create(ctx, want); errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
				err = r.Schedules.Update(ctx, want)
			}
		case got.Cron != want.Cron || got.TimeZone != want.TimeZone || got.CatchupWindow != want.CatchupWindow:
			err = r.Schedules.Update(ctx, want)
		default:
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("schedule %s: %w", id, err))
			continue
		}
		changed++
	}
	for _, id := range slices.Sorted(maps.Keys(have)) {
		if _, ok := desired[id]; ok {
			continue
		}
		if err := r.Schedules.Delete(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("delete schedule %s: %w", id, err))
			continue
		}
		changed++
	}
	if changed > 0 {
		log.Printf("routines: reconciled %d schedules", changed)
	}
	return errors.Join(errs...)
}

// ownRoutines are the tree's routines by their key in the store: "" for
// policy.yaml's, else the project's name.
func ownRoutines(tree policy.Tree) map[string][]policy.Routine {
	out := map[string][]policy.Routine{"": tree.Document.Routines}
	for name, p := range tree.Projects {
		out[name] = p.Routines
	}
	return out
}

// MergePass counts the merges after its cursor on their projects' state
// rows, then starts the run of each routine whose count is reached and
// keeps the count's remainder. A run that failed to start is tried again
// at the next pass.
func (r *Routines) MergePass(ctx context.Context) error {
	tree := r.Current().Tree
	if err := r.countMerges(ctx, tree); err != nil {
		return err
	}
	var errs []error
	for _, project := range slices.Sorted(maps.Keys(tree.Projects)) {
		rs := tree.Projects[project].Routines
		if !slices.ContainsFunc(rs, func(rt policy.Routine) bool { return rt.MergesEvery() > 0 }) {
			continue
		}
		states, err := r.Store.RoutineStates(ctx, project)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, st := range states {
			rt, _ := tree.Routine(project, st.Routine)
			every := rt.MergesEvery()
			if every == 0 || st.Merges < every {
				continue
			}
			in := activityio.RoutineRunInput{Project: project, Routine: rt.Name, Trigger: "merges", Due: r.Now()}
			if err := r.Workflows.StartRoutineRun(ctx, in); err != nil {
				errs = append(errs, fmt.Errorf("start %s/%s: %w", project, rt.Name, err))
				continue
			}
			// a crash before the count is set starts a second run at the
			// next pass, which a routine that holds while open holds
			if err := r.Store.SetRoutineMerges(ctx, project, rt.Name, st.Merges%every); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// countMerges adds the merges after the cursor to the state rows of their
// repositories' projects, a batch at a time, each batch with its cursor.
// A repository of no project counts for none.
func (r *Routines) countMerges(ctx context.Context, tree policy.Tree) error {
	after, err := r.Store.RoutineMergeCursor(ctx)
	if err != nil {
		return err
	}
	for {
		events, err := r.Events.MergedEvents(ctx, after, mergeBatch)
		if err != nil || len(events) == 0 {
			return err
		}
		merged := map[string]int{}
		for _, e := range events {
			if project, _, ok := tree.ProjectOf(e.Repository); ok {
				merged[project]++
			}
		}
		after = events[len(events)-1].ID
		if err := r.Store.CountRoutineMerges(ctx, after, merged); err != nil {
			return err
		}
		if len(events) < mergeBatch {
			return nil
		}
	}
}

// ConfigurationVersion starts the routines with on:
// configuration-version, policy.yaml's and each project's own, due when
// the version in force came into force: a second start for the same
// version, after a restart or a failed pass, is the same run.
func (r *Routines) ConfigurationVersion(ctx context.Context) error {
	v := r.Current()
	own := ownRoutines(v.Tree)
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(own)) {
		errs = append(errs, r.startOn(ctx, key, own[key], policy.OnConfigurationVersion, v.ActivatedAt))
	}
	return errors.Join(errs...)
}

// MainPushed starts project's routines with on: push-main.
func (r *Routines) MainPushed(ctx context.Context, project string) error {
	return r.startOn(ctx, project, r.Current().Tree.Projects[project].Routines, policy.OnPushMain, r.Now())
}

// ProjectReady starts the one run of ready project p's update routine,
// due at its ready time, so the lock files its seed brought move before
// the first daily scan reads them: once its default image is pinned, as the
// update pod runs on it, and while the routine has no run. A second start
// before the run's row exists has the same workflow ID, which Temporal
// refuses.
func (r *Routines) ProjectReady(ctx context.Context, p kernel.Project) error {
	t := r.Current().Tree
	i := slices.IndexFunc(t.ProjectRoutines(p.Name), policy.Routine.Updates)
	if p.ReadyAt.IsZero() || i < 0 || t.Projects[p.Name].Images["default"].Digest == "" {
		return nil
	}
	rt := t.ProjectRoutines(p.Name)[i]
	runs, err := r.Store.RoutineRuns(ctx, p.Name, rt.Name, 1)
	if err != nil || len(runs) > 0 {
		return err
	}
	return r.Workflows.StartRoutineRun(ctx, activityio.RoutineRunInput{Project: p.Name, Routine: rt.Name, Trigger: TriggerReady, Due: p.ReadyAt})
}

// startOn starts each of key's routines rs that has the trigger on.
func (r *Routines) startOn(ctx context.Context, key string, rs []policy.Routine, on string, due time.Time) error {
	var errs []error
	for _, rt := range rs {
		if rt.Has(on) {
			errs = append(errs, r.Workflows.StartRoutineRun(ctx, activityio.RoutineRunInput{Project: key, Routine: rt.Name, Trigger: on, Due: due}))
		}
	}
	return errors.Join(errs...)
}

// ErrOnDemand refuses a Skip once on a routine without a schedule, which
// runs on Run now alone.
var ErrOnDemand = errors.New("the routine runs on demand: it has no next run to skip")

// RunNow starts a run of project's routine, due now. A project's template
// pass runs the factory's.
func (r *Routines) RunNow(ctx context.Context, project, routine string) error {
	key, err := r.key(project, routine)
	if err != nil {
		return err
	}
	return r.Workflows.StartRoutineRun(ctx, activityio.RoutineRunInput{Project: key, Routine: routine, Trigger: TriggerRunNow, Due: r.Now()})
}

// Skip sets project's routine's Skip once for by, or with skip false
// clears it. A routine that runs on demand has no next run to skip:
// ErrOnDemand.
func (r *Routines) Skip(ctx context.Context, project, routine string, skip bool, by string) error {
	key, err := r.key(project, routine)
	if err != nil {
		return err
	}
	if rt, _ := r.Current().Tree.Routine(key, routine); skip && len(rt.Schedule) == 0 {
		return ErrOnDemand
	}
	return r.Store.SetRoutineSkip(ctx, key, routine, skip, by)
}

// NeedsMe sets project's routine's live side for by: with needsMe true
// its runs wait on a person, with false they run on their own, with nil
// the config's files files again.
func (r *Routines) NeedsMe(ctx context.Context, project, routine string, needsMe *bool, by string) error {
	key, err := r.key(project, routine)
	if err != nil {
		return err
	}
	return r.Store.SetRoutineNeedsMe(ctx, key, routine, needsMe, by)
}

// FilesInForce is the side the routine's next run files on: its config's
// files, or the live toggle's side.
func (rv RoutineView) FilesInForce() string { return filesInForce(rv.Routine, rv.State) }

// Runs are project's routine's last limit runs, newest first.
func (r *Routines) Runs(ctx context.Context, project, routine string, limit int) ([]kernel.RoutineRun, error) {
	key, err := r.key(project, routine)
	if err != nil {
		return nil, err
	}
	return r.Store.RoutineRuns(ctx, key, routine, limit)
}

// RunOfTask is the routine run that filed the task.
func (r *Routines) RunOfTask(ctx context.Context, taskID string) (kernel.RoutineRun, bool, error) {
	return r.Store.RoutineRunOfTask(ctx, taskID)
}

// key is routineKey in the version in force, ErrNotFound when project
// runs no such routine.
func (r *Routines) key(project, routine string) (string, error) {
	key, ok := routineKey(r.Current().Tree, project, routine)
	if !ok {
		return "", fmt.Errorf("routine %s of project %q: %w", routine, project, kernel.ErrNotFound)
	}
	return key, nil
}

// routineKey is the store's key of the routine name that project's board
// shows: project for the project's own, "" for policy.yaml's. False when
// project runs no such routine.
func routineKey(tree policy.Tree, project, name string) (string, bool) {
	if _, ok := tree.Routine(project, name); ok {
		return project, true
	}
	return "", slices.ContainsFunc(tree.ProjectRoutines(project), func(rt policy.Routine) bool { return rt.Name == name })
}

// Views are project's routines as its board shows them: its own, then
// policy.yaml's template pass when it has a template.
func (r *Routines) Views(ctx context.Context, project string) ([]RoutineView, error) {
	v := r.Current()
	loc, err := v.Document.Location()
	if err != nil {
		return nil, err
	}
	states := map[[2]string]RoutineState{}
	for _, key := range []string{project, ""} {
		sts, err := r.Store.RoutineStates(ctx, key)
		if err != nil {
			return nil, err
		}
		for _, st := range sts {
			states[[2]string{key, st.Routine}] = st
		}
	}
	now := r.Now()
	var out []RoutineView
	for _, rt := range v.ProjectRoutines(project) {
		key, _ := routineKey(v.Tree, project, rt.Name)
		st, ok := states[[2]string{key, rt.Name}]
		if !ok {
			st = RoutineState{Project: key, Routine: rt.Name}
		}
		view := RoutineView{Project: project, Routine: rt, State: st, Column: "queued"}
		if next, ok := rt.NextCron(now, loc); ok {
			if st.SkipNext {
				if after, ok := rt.NextCron(next, loc); ok {
					next = after
				}
			}
			// a run under an hour away is soon when the next comes a day
			// or more after it, 23 h across the spring's clock change: an
			// hourly pass is always under an hour away
			after, more := rt.NextCron(next, loc)
			view.Next, view.Soon = next, next.Sub(now) < time.Hour && (!more || after.Sub(next) >= 23*time.Hour)
			view.NextLayout = "Mon 15:04"
			if next.Sub(now) >= 7*24*time.Hour {
				view.NextLayout = "Mon 2 Jan 15:04"
			}
			view.NextWords = next.Format(view.NextLayout)
		} else if every := rt.MergesEvery(); every > 0 {
			n := max(every-st.Merges, 1)
			switch {
			case st.SkipNext && st.Merges >= every:
				// the pass's run takes the skip and keeps the remainder
				n = every - st.Merges%every
			case st.SkipNext:
				n += every
			}
			view.MergesLeft, view.NextWords = n, "after 1 more merge"
			if n > 1 {
				view.NextWords = fmt.Sprintf("after %d more merges", n)
			}
		} else if len(rt.Schedule) > 0 {
			view.NextWords = rt.Words()
		}
		runs, err := r.Store.RoutineRuns(ctx, key, rt.Name, 1)
		if err != nil {
			return nil, err
		}
		if len(runs) > 0 {
			view.Last = runs[0]
		}
		_, open, ok, err := r.Store.OpenRoutineRun(ctx, key, rt.Name, view.Last.Run+1)
		if err != nil {
			return nil, err
		}
		if ok {
			view.Open, view.Held = &open, view.Last.Outcome == "held"
		}
		out = append(out, view)
	}
	return out, nil
}
