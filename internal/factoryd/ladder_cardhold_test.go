package factoryd

import (
	"context"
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
