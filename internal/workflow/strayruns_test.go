package workflow_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

type strayWorkflows struct {
	factoryd.Workflows
	running    []activityio.RunningRun
	terminated []string
}

func (s *strayWorkflows) RunningRuns(context.Context) ([]activityio.RunningRun, error) {
	return s.running, nil
}
func (s *strayWorkflows) Start(context.Context, string) error { return nil }
func (s *strayWorkflows) Signal(context.Context, string, string, activityio.TaskSignal) error {
	return nil
}
func (s *strayWorkflows) Terminate(_ context.Context, taskID, _, _ string) error {
	s.terminated = append(s.terminated, taskID)
	return nil
}

// The heal ends the run of a card that has been closed, failed or done
// longer than the quiet wait, and no other: not a card that just ended, a
// merged or a running one, nor a run no card owns.
func TestTheHealEndsOnlyTheRunsOfCardsFinalPastTheQuietWait(t *testing.T) {
	g := newCardWorld(t, nil)
	ctx := t.Context()
	now := time.Now().UTC()
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	var listed []activityio.RunningRun
	for i, c := range []kernel.Task{
		{ID: "old-closed", Status: "closed", FinishedAt: ago(48 * time.Hour)},
		{ID: "old-failed", Status: "failed", FinishedAt: ago(72 * time.Hour)},
		{ID: "old-done", Status: "done", FinishedAt: ago(48 * time.Hour)},
		{ID: "fresh", Status: "closed", FinishedAt: ago(time.Second)},
		{ID: "merged", Status: "merged", FinishedAt: ago(48 * time.Hour)},
		{ID: "running", Status: "running"},
	} {
		c.Kind, c.Track, c.Repository, c.IssueNumber = "agent", "direct", "sf/app", int64(3000+i)
		if err := g.pg.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
		if c.FinishedAt != nil {
			if _, err := g.pg.DB().ExecContext(ctx, `UPDATE tasks SET finished_at = $2 WHERE id = $1`, c.ID, *c.FinishedAt); err != nil {
				t.Fatal(err)
			}
		}
		listed = append(listed, activityio.RunningRun{TaskID: c.ID, RunID: "r-" + c.ID})
	}
	listed = append(listed, activityio.RunningRun{TaskID: "unknown", RunID: "r-unknown"})
	wf := &strayWorkflows{running: listed}
	in := &intake.Intake{Store: g.pg, Forgejo: g.f, Workflows: wf, BotUser: g.fj.BotUser}
	intake.HealPass(ctx, g.pg, wf, in, nil, func(context.Context, string) (bool, error) { return false, nil }, nil)
	slices.Sort(wf.terminated)
	if want := []string{"old-closed", "old-done", "old-failed"}; !slices.Equal(wf.terminated, want) {
		t.Fatalf("terminated %q, want %q", wf.terminated, want)
	}
}
