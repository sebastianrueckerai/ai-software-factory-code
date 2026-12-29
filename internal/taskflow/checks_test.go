package taskflow_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Checks that the pause of a part's move held back are waited for again, as
// often as it takes, and the card does not end.
func TestChecksHeldByAPauseAreWaitedForAgain(t *testing.T) {
	held := activityio.ChecksResult{State: activityio.ChecksHeld}
	h := newRig(t, func(h *rig) {
		h.checksResults = []activityio.ChecksResult{held, held, held, {State: activityio.ChecksSuccess}}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" || len(h.checksRead) != 4 || len(h.sessions) != 1 {
		t.Fatalf("final %q after %d waits and %d sessions; want done after 4 waits and one session", final, len(h.checksRead), len(h.sessions))
	}
}

// A red head's checks are the findings for the agent: the failed check is
// named with its log tail, and no merge is tried.
func TestARedHeadChecksAreFindingsForTheAgent(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.checksResults = []activityio.ChecksResult{
			{State: activityio.ChecksFailure, Findings: []string{"unit fails: FAIL: TestLogin"}},
			{State: activityio.ChecksSuccess},
		}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	in := h.sessions[1]
	if !slices.Contains(in.Findings, "unit fails: FAIL: TestLogin") {
		t.Fatalf("second session findings = %v, want the red head's findings carried", in.Findings)
	}
	if len(h.merges) != 1 || h.merges[0] == "9 c1 sebastian" {
		t.Fatalf("merges = %v, want none at the red head and one at the fixed one", h.merges)
	}
}

// Red checks cancel the review beside them, whose stub runs on into the next
// head's review: under -race this fails if the rig's stubs share its state
// with no lock.
func TestACanceledReviewsStubSharesTheRigSafely(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.checksResults = []activityio.ChecksResult{{State: activityio.ChecksFailure, Findings: []string{"unit fails"}}, {State: activityio.ChecksSuccess}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
		h.duringReview = func(head string) {
			if head == "c1" {
				time.Sleep(50 * time.Millisecond)
			}
		}
	})
	h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
}

// A head that a red main held back starts no session. Once main is green the
// card merges main in and checks that head. When main did not move, a re-run
// made it green, and the head's own checks run again. A head whose checks turn
// green under the wait goes on as it is.
func TestAHeadHeldByARedMainIsCheckedOnTheGreenMain(t *testing.T) {
	held, red, green := activityio.ChecksResult{State: activityio.ChecksMainRed}, activityio.ChecksResult{State: activityio.ChecksFailure, Findings: []string{"check unit: failure"}}, activityio.ChecksResult{State: activityio.ChecksSuccess}
	for name, tc := range map[string]struct {
		main string // the head after the merge of main
		then activityio.ChecksResult
		want []string
	}{
		"main moved":            {main: "synced", then: red, want: []string{"c1", "c1", "c1", "synced"}},
		"a re-run greened main": {main: "c1", then: red, want: []string{"c1", "c1", "c1", "rerun"}},
		"the head turned green": {main: "synced", then: green, want: []string{"c1", "c1", "c1"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) { h.checksResults = []activityio.ChecksResult{held, held, tc.then, green} })
			h.env.OnActivity(stepnames.ActivityChangeSet, mock.Anything, "t1", mock.Anything).Return("the card's change", nil)
			h.env.OnActivity(stepnames.ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, "c1").Return(activityio.SyncResult{To: tc.main}, nil)
			h.env.OnActivity(stepnames.ActivityRerunChecks, mock.Anything, "t1", "c1").Return("rerun", nil)
			h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(); final != "done" || len(h.sessions) != 1 || !slices.Equal(h.checksRead, tc.want) {
				t.Fatalf("final %q, %d sessions, checks read on %q; want done, one session and %q", final, len(h.sessions), h.checksRead, tc.want)
			}
		})
	}
}

// Proofs at a red main prove nothing: the card asks again until main is green,
// and closes on what they say then, with no session between.
func TestTheProofsAtMainWaitForAGreenMain(t *testing.T) {
	asks := 0
	h := newRig(t, func(h *rig) {
		h.state.Source = kernel.SourcePlan
		h.sessionResults = []activityio.SessionResult{{Outcome: activityio.OutcomeNoPush, SessionID: "s1"}}
	})
	h.env.OnActivity(stepnames.ActivityProofsAtMain, mock.Anything, "t1", mock.Anything).Return(func(context.Context, string, time.Time) (gateresults.ProofsAtMain, error) {
		if asks++; asks < 3 {
			return gateresults.ProofsAtMain{Waits: "waits on main, which is red: card #7 is on it"}, nil
		}
		return gateresults.ProofsAtMain{Met: true, Reason: "proofs met"}, nil
	})
	if final := h.run(); final != "done" || asks != 3 || len(h.sessions) != 1 {
		t.Fatalf("final %q after %d asks and %d sessions; want done after 3 asks and one session", final, asks, len(h.sessions))
	}
}
