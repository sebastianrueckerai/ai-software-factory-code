package routines_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// captureLog redirects the standard logger into a buffer for one test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// fakeMerges are the merged events, or the failure while err stands; each
// read runs hook.
type fakeMerges struct {
	rows  []kernel.Event
	err   error
	reads int
	hook  func(reads int)
}

func (f *fakeMerges) MergedEvents(_ context.Context, after int64, limit int) ([]kernel.Event, error) {
	var out []kernel.Event
	for _, e := range f.rows {
		if e.ID > after && len(out) < limit {
			out = append(out, e)
		}
	}
	f.reads++
	if f.hook != nil {
		f.hook(f.reads)
	}
	return out, f.err
}

// The loop runs the factory's clocks: it reconciles at its start and at
// every configuration version and hourly, so a schedule deleted by hand in
// Temporal comes back; it starts the on: configuration-version routines
// once per version; it passes the merges every poll.
func TestTheLoopRunsTheClocks(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	merges := &fakeMerges{rows: []kernel.Event{{ID: 9, Repository: "sf/" + codeProject, Kind: factoryd.EventPullRequestMerged}}}
	now := at
	tree := w.tree
	v := policy.Version{ID: 7, Tree: tree, ActivatedAt: at.Add(-time.Hour)}
	sched := &fakeSchedules{}
	svc := &factoryd.Routines{Store: w.pg, Events: merges, Workflows: w.wf, Schedules: sched,
		Current: func() policy.Version { return v },
		Now:     func() time.Time { return now }}
	ctx, cancel := context.WithCancel(t.Context())
	merges.hook = func(reads int) {
		switch reads {
		case 1:
			// the start reconciled and started the template pass once
			if len(sched.have) != 2 {
				t.Errorf("the start left %d schedules, want 2", len(sched.have))
			}
			if len(w.wf.runs) != 1 || w.wf.runs[0].Trigger != "configuration-version" || !w.wf.runs[0].Due.Equal(v.ActivatedAt) {
				t.Errorf("the start ran %+v, want the template pass due at the version's activation", w.wf.runs)
			}
		case 2:
			// the merge pass counted the merge and moved its cursor
			if cursor, err := w.pg.RoutineMergeCursor(ctx); err != nil || cursor != 9 {
				t.Errorf("the merge pass left the cursor at %d (%v), want 9", cursor, err)
			}
			// a schedule deleted by hand within the hour stays deleted
			delete(sched.have, "routine//template-pass/0")
			now = now.Add(30 * time.Minute)
		case 3:
			if _, ok := sched.have["routine//template-pass/0"]; ok {
				t.Error("reconciled within the hour")
			}
			now = now.Add(31 * time.Minute)
		case 4:
			// the hour is over: the deleted schedule is back
			if _, ok := sched.have["routine//template-pass/0"]; !ok {
				t.Error("an hour on, the schedule deleted by hand is still missing")
			}
			// a new version: reconciled again and the template pass starts again
			v.ID, v.ActivatedAt = 8, now
			v.Tree = withRoutines(tree, codeProject, policy.Routine{Name: "weekly-bump", Title: "Weekly bump",
				Files: policy.FilesHuman, Schedule: []policy.Trigger{{Cron: "0 7 * * 1"}}})
		case 5:
			if got := sched.have["routine/"+codeProject+"/weekly-bump/0"].Cron; got != "0 7 * * 1" {
				t.Errorf("the new version's cron %q, want 0 7 * * 1", got)
			}
			if len(w.wf.runs) != 2 || w.wf.runs[1].Trigger != "configuration-version" || !w.wf.runs[1].Due.Equal(v.ActivatedAt) {
				t.Errorf("the runs %+v, want the new version's template pass due at its activation", w.wf.runs)
			}
			cancel()
		}
	}
	svc.Loop(ctx, time.Millisecond)
}

// A failure of the clocks logs once while it lasts, and again after a
// recovery when it comes back.
func TestTheLoopLogsAFailureOnceUntilItRecovers(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	down := errString("events down")
	merges := &fakeMerges{err: down}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logs := captureLog(t)
	merges.hook = func(reads int) {
		switch reads {
		case 2:
			merges.err = nil
		case 3:
			merges.err = down
		case 4:
			cancel()
		}
	}
	svc := w.routines(&fakeSchedules{})
	svc.Events = merges
	svc.Loop(ctx, time.Millisecond)
	if got := strings.Count(logs.String(), "events down"); got != 2 {
		t.Fatalf("the failure logged %d times, want once while it lasted and once after it came back:\n%s", got, logs.String())
	}
}

type errString string

func (e errString) Error() string { return string(e) }
