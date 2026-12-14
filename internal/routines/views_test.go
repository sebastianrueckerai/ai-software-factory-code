package routines_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The board's routine cards: the next cron run past a pending skip, the
// merges left with a skip and past the count, the newest run with its open
// card and the held flag, the factory's template pass shown on a project's
// board with its own state, and on demand when no clock stands.
func TestTheBoardShowsTheRoutines(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	svc := w.routines(&fakeSchedules{})
	ctx := t.Context()
	if err := w.pg.SetRoutineMerges(ctx, codeProject, "audit", 14); err != nil {
		t.Fatal(err)
	}
	// the bump's last run filed t-1, open
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-1", Kind: "human", Status: "waiting-human", Repository: "sf/" + codeProject,
		IssueNumber: 781, Source: factoryd.SourceRoutine, Objective: "Update the fixed versions"}); err != nil {
		t.Fatal(err)
	}
	run, _, err := w.pg.BeginRoutineRun(ctx, factoryd.RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: at.Add(-7 * 24 * time.Hour), Trigger: "cron"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.RoutineRunFiled(ctx, codeProject, "weekly-bump", run.Run, "t-1", 781, ""); err != nil {
		t.Fatal(err)
	}
	vs, err := svc.Views(ctx, codeProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Fatalf("views %+v, want the bump's and the audit's", vs)
	}
	bump, audit := vs[0], vs[1]
	if !bump.Next.Equal(time.Date(2026, 10, 12, 6, 0, 0, 0, berlin)) || bump.NextWords != "Mon 06:00" || !bump.Soon ||
		bump.Column != "queued" || bump.Last.Run != 1 || bump.Open == nil || bump.Open.ID != "t-1" || bump.Held {
		t.Fatalf("the bump's card %+v, want the 06:00 run soon with t-1 open", bump)
	}
	if audit.Routine.Name != "audit" || audit.State.Merges != 14 || audit.NextWords != "after 6 more merges" ||
		audit.MergesLeft != 6 || !audit.Next.IsZero() || audit.Open != nil || audit.Last.Run != 0 {
		t.Fatalf("the audit's card %+v, want 6 merges left and no card", audit)
	}

	// the last run held names it on the board until the card ends
	if _, _, err := w.pg.BeginRoutineRun(ctx, factoryd.RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: at, Trigger: "cron"}, true); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.EndRoutineRun(ctx, codeProject, "weekly-bump", 2, "held", "held: #781 is still open", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	vs, err = svc.Views(ctx, codeProject)
	if err != nil {
		t.Fatal(err)
	}
	if vs[0].Last.Outcome != "held" || !vs[0].Held || vs[0].Open == nil || vs[0].Open.ID != "t-1" {
		t.Fatalf("the held card %+v, want the held run with t-1 open", vs[0])
	}
	w.closeCards()
	if vs, err = svc.Views(ctx, codeProject); err != nil || vs[0].Held || vs[0].Open != nil {
		t.Fatalf("the card ended: %+v %v, want no held run and no card", vs, err)
	}

	// a pending Skip once moves the next run past the one it skips
	for _, rt := range []string{"weekly-bump", "audit"} {
		if err := w.pg.SetRoutineSkip(ctx, codeProject, rt, true, "sebastian"); err != nil {
			t.Fatal(err)
		}
	}
	vs, err = svc.Views(ctx, codeProject)
	if err != nil {
		t.Fatal(err)
	}
	if !vs[0].Next.Equal(time.Date(2026, 10, 19, 6, 0, 0, 0, berlin)) || vs[0].Soon {
		t.Fatalf("the bump skips to %+v, want the Monday after", vs[0].Next)
	}
	if vs[1].NextWords != "after 26 more merges" || vs[1].MergesLeft != 26 {
		t.Fatalf("the audit skips to %+v, want 26 merges", vs[1])
	}
}

// The factory's template pass shows on a project's board with its own
// state, and a routine whose schedule is gone runs on demand.
func TestTheBoardShowsTheFactoryRoutineAndTheOnDemandOne(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	svc := w.routines(&fakeSchedules{})
	ctx := t.Context()
	if err := w.pg.SetRoutineSkip(ctx, "", "template-pass", true, "sebastian"); err != nil {
		t.Fatal(err)
	}
	vs, err := svc.Views(ctx, "linkshort")
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Project != "linkshort" || vs[0].State.Project != "" || !vs[0].State.SkipNext ||
		vs[0].NextWords != "Mon 07:03" || vs[0].Routine.Name != "template-pass" {
		t.Fatalf("linkshort's board %+v, want the factory's template pass with its own skipped state", vs)
	}
	if vs, err = svc.Views(ctx, "ai-software-factory-infra"); err != nil || len(vs) != 0 {
		t.Fatalf("a project without routines or a template shows %+v (%v), want none", vs, err)
	}

	// on demand: no next run, no merges, no words
	tr := fixtureTree(t)
	bump, _ := tr.Routine(codeProject, "weekly-bump")
	bump.Schedule = nil
	w = newWorld(t, withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit")), nil)
	vs, err = w.routines(&fakeSchedules{}).Views(ctx, codeProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 || vs[0].Routine.Words() != "on demand" || vs[0].NextWords != "" || !vs[0].Next.IsZero() ||
		vs[0].MergesLeft != 0 || vs[0].Soon {
		t.Fatalf("the on-demand card %+v, want no next run", vs[0])
	}
}

// FilesInForce is the side the next run files on: the config's, or the
// live toggle's.
func TestFilesInForceFollowsTheToggle(t *testing.T) {
	no, yes := false, true
	for _, tt := range []struct {
		needsMe *bool
		files   string
		want    string
	}{
		{nil, policy.FilesHuman, policy.FilesHuman},
		{&yes, policy.FilesAgent, policy.FilesHuman},
		{&no, policy.FilesHuman, policy.FilesAgent},
	} {
		if got := (factoryd.RoutineView{Routine: policy.Routine{Files: tt.files}, State: factoryd.RoutineState{NeedsMe: tt.needsMe}}).FilesInForce(); got != tt.want {
			t.Errorf("NeedsMe %v over %s files %s, want %s", tt.needsMe, tt.files, got, tt.want)
		}
	}
}
