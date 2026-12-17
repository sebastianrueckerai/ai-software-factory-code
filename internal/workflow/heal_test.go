package workflow_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// healWorkflows records the starts and signals the heal presses.
type healWorkflows struct {
	factoryd.Workflows
	started []string
	signals []string
}

func (h *healWorkflows) Signal(_ context.Context, taskID, name string, _ activityio.TaskSignal) error {
	h.signals = append(h.signals, taskID+" "+name)
	return nil
}

func (h *healWorkflows) Start(_ context.Context, taskID string) error {
	h.started = append(h.started, taskID)
	return nil
}

func (h *healWorkflows) RunningRuns(context.Context) ([]activityio.RunningRun, error) {
	return nil, nil
}

// The heal restarts every unfinished agent card's run and reopens a
// completed card still open on the board; a chat card is left be.
func TestHealPassRestartsEveryUnfinishedCard(t *testing.T) {
	g := newCardWorld(t, nil)
	ctx := context.Background()
	for _, c := range []kernel.Task{
		{ID: "t2001", Kind: "agent", Repository: "sf/app", IssueNumber: 1901, Source: "webhook", Status: "waiting-human", Track: "direct"},
		{ID: "t2002", Kind: "chat", Repository: "sf/app", IssueNumber: 1902, Source: "chat", Status: "running", Track: "direct"},
	} {
		if err := g.pg.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	wf := &healWorkflows{}
	in := &intake.Intake{Store: g.pg, Forgejo: g.f, Workflows: wf, BotUser: g.fj.BotUser}
	intake.HealPass(ctx, g.pg, wf, in, nil, func(context.Context, string) (bool, error) { return false, nil }, nil)
	if len(wf.started) == 0 {
		t.Fatal("the heal restarted no run")
	}
	for _, want := range []string{cardID, "t2001"} {
		found := false
		for _, id := range wf.started {
			if id == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("started = %v, want the agent card %s restarted", wf.started, want)
		}
	}
	for _, id := range wf.started {
		if id == "t2002" {
			t.Fatalf("started = %v, want the chat card left be", wf.started)
		}
	}
}
