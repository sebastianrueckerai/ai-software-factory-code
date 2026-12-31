package taskflow_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A rollout the bound leaves unconfirmed is reverted by the factory's own
// pull request, and the roll ends failed naming it.
func TestARolloutLeftUnconfirmedIsReverted(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Roll = true
		h.rolloutResults = []cases.RolloutResult{{Confirmed: false}}
	})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "failed" {
		t.Fatalf("final = %q; want failed", final)
	}
	if len(h.reverts) != 1 {
		t.Fatalf("reverts = %v, want the factory's revert pull request", h.reverts)
	}
	if h.finals[0][1] == "" {
		t.Fatalf("reason = %q, want the end to name what was reverted", h.finals[0][1])
	}
}

// revertStuck is the watch's failure of the roll at 10:27 and the bot's
// refused merge of its revert, pull request #77, that ended it failed.
const (
	revertWatched = "the alert “5xx rate above 5 %” of namespace factory fired after the rollout: share of the service's requests that answered 5xx, in %"
	revertRefused = "the bot's merge failed: forgejo: refused: status 405: User not allowed to merge PR"
)

// rollClosed is the close that the roll's merge makes.
var rollClosed = time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)

// revertRig is a roll whose watch fails after the approval at 2h and
// whose revert answers reverts in turn, the last repeating. The roll's
// merge closed its issue: that close arrives during the watch.
func revertRig(t *testing.T, reverts ...cases.RollReverted) *rig {
	h := newRig(t, func(h *rig) { h.state.Roll = true })
	h.env.OnActivity(stepnames.ActivityWatchRoll, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(context.Context, string, time.Time, time.Duration) (cases.RollWatched, error) {
			h.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "factory-merge", At: rollClosed})
			return cases.RollWatched{Why: revertWatched}, nil
		})
	h.env.OnActivity(stepnames.ActivityRevertRoll, mock.Anything, "t1", int64(9), revertWatched).Return(
		func(context.Context, string, int64, string) (cases.RollReverted, error) {
			h.reverts = append(h.reverts, revertWatched)
			return reverts[min(len(h.reverts), len(reverts))-1], nil
		})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	return h
}

// answerRevertAfter answers the roll-revert case caseID with action at d.
func (h *rig) answerRevertAfter(d time.Duration, caseID int64, action string) {
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "sebastian", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: caseID, Rung: 3, By: "sebastian", Res: cases.Resolution{Action: action}}})
	}, d)
}

// A factoryd that dies in a revert misses its beats, and the next one lands
// the revert after a minute, not after the whole bound.
func TestARevertBeatsEachMinute(t *testing.T) {
	var beats time.Duration
	h := newRig(t, func(h *rig) {
		h.state.Roll = true
		h.rolloutResults = []cases.RolloutResult{{Confirmed: false}, {Confirmed: true}}
	})
	h.env.OnActivity(stepnames.ActivityRevertRoll, mock.Anything, "t1", int64(9), mock.Anything).Return(
		func(ctx context.Context, _ string, _ int64, _ string) (cases.RollReverted, error) {
			beats = activity.GetInfo(ctx).HeartbeatTimeout
			return cases.RollReverted{PR: 77}, nil
		})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "failed" || beats != time.Minute {
		t.Fatalf("final = %q, the revert's heartbeat timeout %s; want failed after a revert with 1m0s", final, beats)
	}
}

// A revert that does not merge leaves the roll waiting on a human's case
// that names its pull request, not failed: Merge the revert lands it
// again, and once it merged and the previous images run the roll ends
// failed naming the revert. The issue's close from the roll's own merge
// answers nothing.
func TestARevertThatCannotMergeAsksAHuman(t *testing.T) {
	h := revertRig(t, cases.RollReverted{PR: 77, Why: revertRefused}, cases.RollReverted{PR: 77})
	h.answerRevertAfter(3*time.Hour, 701, cases.ActMergeRevert)
	if final := h.run(); final != "failed" {
		t.Fatalf("final = %q, reason %q; want failed", final, h.finals[0][1])
	}
	if len(h.tripInputs) != 1 || h.tripInputs[0].Kind != casekinds.CaseRollRevert {
		t.Fatalf("trips = %+v, want one roll-revert case", h.tripInputs)
	}
	if want := "pull request #77 reverts it and did not merge: " + revertRefused; !strings.HasSuffix(h.tripInputs[0].Reason, want) {
		t.Fatalf("the case's reason %q does not end with %q", h.tripInputs[0].Reason, want)
	}
	if len(h.reverts) != 2 {
		t.Fatalf("%d reverts, want the first and the human's merge of it", len(h.reverts))
	}
	if want := revertWatched + "; pull request #77 reverted it, and the previous images run again. The change rolls again with the next push to main."; !strings.HasSuffix(h.finals[0][1], want) {
		t.Fatalf("reason %q does not end with %q", h.finals[0][1], want)
	}
}

// The heal pass sends the roll's merge, and the close of its issue that the merge
// made, again on every pass: neither ends the wait for the human.
func TestTheHealPassAnswersNoQuestionAboutARevert(t *testing.T) {
	h := revertRig(t, cases.RollReverted{PR: 77, Why: revertRefused}, cases.RollReverted{PR: 77})
	for m := range 100 {
		h.env.RegisterDelayedCallback(func() {
			h.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "factory-merge", At: rollClosed})
			h.env.SignalWorkflow(stepnames.SignalPRMerged, activityio.TaskSignal{Author: "factoryd heal pass", PR: 9})
		}, 2*time.Hour+time.Duration(m+1)*time.Minute)
	}
	h.answerRevertAfter(5*time.Hour, 701, cases.ActMergeRevert)
	if final := h.run(); final != "failed" || len(h.tripInputs) != 1 || len(h.reverts) != 2 {
		t.Fatalf("final %q (%v), %d questions, %d reverts; want failed after the human's merge of the revert", final, h.finals, len(h.tripInputs), len(h.reverts))
	}
}

// Keep the change closes the revert's pull request and ends the roll done:
// its images stay live by a human's choice.
func TestKeepTheRollEndsItDone(t *testing.T) {
	h := revertRig(t, cases.RollReverted{PR: 77, Why: revertRefused})
	h.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, reason %q; want done", final, h.finals[0][1])
	}
	if len(h.kept) != 1 || h.kept[0] != 77 || len(h.reverts) != 1 {
		t.Fatalf("kept %v after %d reverts, want pull request 77 closed after the one", h.kept, len(h.reverts))
	}
	if want := revertRefused + "; a human kept the change, so it stays live and pull request #77 is closed"; !strings.HasSuffix(h.finals[0][1], want) {
		t.Fatalf("reason %q does not end with %q", h.finals[0][1], want)
	}
}

// A close that fails names the revert's pull request where the revert gave its
// number, and no number where it broke off before it could.
func TestAKeepThatCannotCloseNamesOnlyAKnownPullRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		rev  cases.RollReverted
		err  error
		want string
	}{
		{"known", cases.RollReverted{PR: 77, Why: revertRefused}, nil,
			revertRefused + "; a human kept the change, and closing pull request #77 failed: no answer. Close it by hand."},
		{"broken off", cases.RollReverted{}, temporal.NewNonRetryableApplicationError("cut", "cut", nil),
			"the revert did not run: cut; a human kept the change, and closing the revert's pull request failed: no answer. Close it by hand if it is open."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRig(t, func(h *rig) { h.state.Roll = true })
			h.env.OnActivity(stepnames.ActivityWatchRoll, mock.Anything, "t1", mock.Anything, mock.Anything).Return(cases.RollWatched{Why: revertWatched}, nil)
			h.env.OnActivity(stepnames.ActivityRevertRoll, mock.Anything, "t1", int64(9), revertWatched).Return(tc.rev, tc.err)
			h.env.OnActivity(stepnames.ActivityKeepRoll, mock.Anything, "t1", tc.rev.PR).Return("", temporal.NewNonRetryableApplicationError("no answer", "cut", nil))
			h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			h.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
			if final := h.run(); final != "failed" || !strings.HasSuffix(h.finals[0][1], tc.want) {
				t.Fatalf("final = %q, reason %q; want failed and a reason that ends with %q", final, h.finals[0][1], tc.want)
			}
		})
	}
}
