package taskflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A plan card's merge turn, where merges are one at a time, runs the
// criteria gate again when a test the card carries came due since its
// gate ran: the criterion's other carrier merged in between. With nothing
// new due the card merges on its one gate run. With conflict due, the
// turn's run finds its test missing, the finding goes back to a second
// session instead of the merge, and the second pass's gate runs it and
// passes, so the merge after the second approval reads nothing new due:
// three gate runs, two sessions.
func TestATestThatCameDueByTheMergeTurnRunsBeforeTheMerge(t *testing.T) {
	for _, tc := range []struct {
		name           string
		due            []string
		runs, sessions int
		secondApproval bool
	}{
		{"nothing new is due", nil, 1, 1, false},
		{"a shared criterion came due", []string{"conflict"}, 3, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRig(t, func(h *rig) {
				h.state = activityio.RunState{Source: kernel.SourcePlan}
				h.carriedDue = tc.due
				h.criteriaResults = []gateresults.CriteriaResult{{},
					{Findings: []string{"criterion conflict: no test TestConflict in ./internal/server"}, Carried: []string{"conflict"}},
					{Carried: []string{"conflict"}}}
			})
			h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if tc.secondApproval {
				h.signalAfter(5*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			}
			if final := h.run(); final != "done" {
				t.Fatalf("final = %q; want done", final)
			}
			if h.criteriaRuns != tc.runs || len(h.sessions) != tc.sessions {
				t.Fatalf("gate runs = %d, sessions = %d; want %d and %d", h.criteriaRuns, len(h.sessions), tc.runs, tc.sessions)
			}
		})
	}
}
