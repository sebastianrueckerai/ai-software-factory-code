package factoryd

import (
	"context"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"
	"slices"
	"testing"
	"time"
)

// The workflow keeps a held card in the wait though no dependency is open,
// asking again every 10 minutes, and starts it once the hold ends. A run
// from before the change starts it at once.
func TestTheDependencyWaitHoldsAHeldCard(t *testing.T) {
	run := func(t *testing.T, old bool) []time.Duration {
		h := newWorkflowHarness(t)
		h.taskConfig = depsConfig()
		if old {
			h.env.OnGetVersion("card-hold", workflow.DefaultVersion, versionCardHold).Return(workflow.DefaultVersion)
		}
		start := h.env.Now()
		h.env.OnActivity(ActivityDependencies, mock.Anything, "t1").Return(func(ctx context.Context, taskID string) (DepState, error) {
			if h.env.Now().Sub(start) < 15*time.Minute {
				return DepState{Hold: "on hold: after the split"}, nil
			}
			return DepState{}, nil
		})
		var began []time.Duration
		h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(func(ctx context.Context, in SessionInput) (SessionResult, error) {
			began = append(began, h.env.Now().Sub(start))
			h.sessions = append(h.sessions, in)
			return pushed("s1", "c1"), nil
		})
		h.onChecks(ChecksResult{State: ChecksSuccess})
		h.signalAfter(3*time.Hour, SignalPRMerged, TaskSignal{PR: 9})
		h.run(t)
		return began
	}
	if began := run(t, false); !slices.Equal(began, []time.Duration{20 * time.Minute}) {
		t.Fatalf("sessions began at %v, want one at 20m, the first check after the hold ended", began)
	}
	if began := run(t, true); !slices.Equal(began, []time.Duration{0}) {
		t.Fatalf("a run from before began at %v, want at once", began)
	}
}

func TestHoldableTakesStartedCards(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name string
		task Task
		want bool
	}{
		{"running", Task{Status: "running"}, true},
		{"queued and resumed", Task{Status: "queued", ResumedAt: &now}, true},
		{"queued, never admitted", Task{Status: "queued"}, true},
		{"queued, admitted and never run", Task{Status: "queued", AdmittedAt: &now}, false},
		{"waiting-deps", Task{Status: "waiting-deps"}, true},
		{"in-review", Task{Status: "in-review"}, false},
		{"closing", Task{Status: "closing"}, false},
		{"merged", Task{Status: "merged"}, false},
		{"waiting-human", Task{Status: "waiting-human"}, false},
		{"waiting-poster", Task{Status: "waiting-poster"}, false},
		{"waiting-image", Task{Status: "waiting-image"}, false},
		{"a plan's planning run", Task{Status: "running", Track: policy.TrackPlan}, false},
		{"a plan's resumed wait", Task{Status: "queued", ResumedAt: &now, Track: policy.TrackPlan}, false},
		{"an unbound running card", Task{Status: "running", Source: SourceRoll}, false},
	} {
		c.task.Kind, c.task.IssueNumber = "agent", 7
		if c.task.Track == "" {
			c.task.Track = policy.TrackDirect
		}
		if got := c.task.Holdable(); got != c.want {
			t.Errorf("%s: Holdable = %t, want %t", c.name, got, c.want)
		}
	}
}

func TestHeldReadsEveryStatusThatIsNotFinal(t *testing.T) {
	for status, want := range map[string]bool{"running": true, "in-review": true, "waiting-human": true, "closing": true, "done": false, "failed": false, "closed": false} {
		if got := (Task{Status: status, Hold: &CardHold{Reason: "x"}}).Held(); got != want {
			t.Errorf("%s: Held = %t, want %t", status, got, want)
		}
	}
	if (Task{Status: "running"}).Held() {
		t.Error("a card with no hold is held")
	}
}
