package taskflow_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

func queueStages() []policy.Stage {
	return []policy.Stage{
		{Name: "screening", OnFindings: "human", Enabled: true, When: "outsider"},
		{Name: "policy", OnFindings: "fail", Enabled: true},
		{Name: "migration", OnFindings: "human", Enabled: true},
		{Name: "reproduction", OnFindings: "agent", Enabled: true},
		{Name: "checks", OnFindings: "agent", Enabled: true},
		{Name: "review", OnFindings: "agent", Enabled: true},
		{Name: "approval", OnFindings: "human", Enabled: true},
		{Name: "merge", OnFindings: "human", Enabled: true},
	}
}

func queueConfig() *activityio.TaskConfig {
	return &activityio.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder,
		Session: policy.SessionCode, Stages: queueStages(), Queue: policy.QueueProject}
}

// One card of a project holds the merge queue's turn: it enters the queue
// before its checks, leaves it when its approval waits for a human, and
// takes its turn again before the merge.
func TestAQueuedCardLeavesTheQueueForItsApprovalAndTakesItsTurnAgain(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.taskCfg = queueConfig()
	})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if h.enterQueue != 2 {
		t.Fatalf("queue entries = %d, want the first and the turn before the merge", h.enterQueue)
	}
	// the card leaves for the approval wait and its turn ends at the merge
	if len(h.leaves) != 2 || h.leaves[0] != "the approval waits for a human" ||
		h.leaves[1] != "pull request merged by factory-merge after sebastian's approval" {
		t.Fatalf("queue leaves = %v, want the approval's leave and the turn's end at the merge", h.leaves)
	}
	if len(h.merges) != 1 {
		t.Fatalf("merges = %v, want the merge at the turn the card holds", h.merges)
	}
}

// The cheap turn merges main into the gated head c1 on no file of the pull request, so c1's green
// holds for the synced head: the approval asks on the synced head and names c1 as the head whose
// checks hold, the one the merge reads too.
func TestTheCheapTurnsApprovalNamesTheHeadWhoseChecksHold(t *testing.T) {
	var asked []gateresults.ApprovalInput
	var merged []string
	h := newRig(t, func(h *rig) { h.taskCfg = queueConfig() })
	h.env.OnActivity(stepnames.ActivityChangeSet, mock.Anything, "t1", mock.Anything).Return("the card's change", nil)
	h.env.OnActivity(stepnames.ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(activityio.SyncResult{To: "synced"}, nil)
	h.env.OnActivity(stepnames.ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(func(_ context.Context, _ string, in gateresults.ApprovalInput) error {
		asked = append(asked, in)
		return nil
	})
	h.env.OnActivity(stepnames.ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _ string, _ int64, commit, _, checked string, _ []string) (gateresults.MergeResult, error) {
			merged = append(merged, commit+" on the checks of "+checked)
			return gateresults.MergeResult{Merged: true}, nil
		})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(asked) != 1 || asked[0].Commit != "synced" || asked[0].CheckedHead != "c1" {
		t.Fatalf("the approval requests = %+v, want one on synced naming c1's checks", asked)
	}
	if len(merged) != 1 || merged[0] != "synced on the checks of c1" {
		t.Fatalf("merges = %v, want synced on the checks of c1", merged)
	}
}

// A push after the cheap turn moves the head past the one the request names: the merge of the
// synced head is refused as moved, and the request asked again names the pushed head with no
// checked head, so its own checks decide it and c1's green holds for no head it did not check.
func TestAPushAfterTheCheapTurnAsksAgainOnThePushedHeadsOwnChecks(t *testing.T) {
	var asked []gateresults.ApprovalInput
	var merged []string
	h := newRig(t, func(h *rig) { h.taskCfg = queueConfig(); h.branchHead = "pushed" })
	h.env.OnActivity(stepnames.ActivityChangeSet, mock.Anything, "t1", mock.Anything).Return("the card's change", nil)
	h.env.OnActivity(stepnames.ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(_ context.Context, _ string, _ int64, from string) (activityio.SyncResult, error) {
		if from == "c1" {
			return activityio.SyncResult{To: "synced"}, nil
		}
		return activityio.SyncResult{To: from}, nil
	})
	h.env.OnActivity(stepnames.ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(func(_ context.Context, _ string, in gateresults.ApprovalInput) error {
		asked = append(asked, in)
		return nil
	})
	h.env.OnActivity(stepnames.ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _ string, _ int64, commit, _, checked string, _ []string) (gateresults.MergeResult, error) {
			merged = append(merged, commit+" on the checks of "+checked)
			if len(merged) == 1 {
				return gateresults.MergeResult{MovedHead: true, Refusal: "the head moved to pushed"}, nil
			}
			return gateresults.MergeResult{Merged: true}, nil
		})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(asked) != 2 || asked[0].Commit != "synced" || asked[0].CheckedHead != "c1" || asked[1].Commit != "pushed" || asked[1].CheckedHead != "" {
		t.Fatalf("the approval requests = %+v, want synced naming c1, then pushed naming none", asked)
	}
	if want := []string{"synced on the checks of c1", "pushed on the checks of "}; !slices.Equal(merged, want) {
		t.Fatalf("merges = %v, want %v", merged, want)
	}
}

// askAgainRig is the cheap turn of TestTheCheapTurnsApprovalNamesTheHeadWhoseChecksHold with the
// branch at head: the approval requests and the merges it records, each merge merged.
func askAgainRig(t *testing.T, head string) (h *rig, asked *[]gateresults.ApprovalInput, merged *[]string) {
	asked, merged = &[]gateresults.ApprovalInput{}, &[]string{}
	h = newRig(t, func(h *rig) { h.taskCfg = queueConfig(); h.branchHead = head })
	h.env.OnActivity(stepnames.ActivityChangeSet, mock.Anything, "t1", mock.Anything).Return("the card's change", nil)
	h.env.OnActivity(stepnames.ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(_ context.Context, _ string, _ int64, from string) (activityio.SyncResult, error) {
		if from == "c1" {
			return activityio.SyncResult{To: "synced"}, nil
		}
		return activityio.SyncResult{To: from}, nil
	})
	h.env.OnActivity(stepnames.ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(func(_ context.Context, _ string, in gateresults.ApprovalInput) error {
		*asked = append(*asked, in)
		return nil
	})
	h.env.OnActivity(stepnames.ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _ string, _ int64, commit, _, checked string, _ []string) (gateresults.MergeResult, error) {
			*merged = append(*merged, commit+" on the checks of "+checked)
			return gateresults.MergeResult{Merged: true}, nil
		})
	return h, asked, merged
}

// A push past the synced head withdrew the request on synced: the heal pass's ask_again takes
// the pushed head through its own checks to a request of its own, with no human act between,
// and the approval of that request merges the pushed head.
func TestAnAskAgainAfterAPushAsksOnThePushedHeadOnceItsChecksAreGreen(t *testing.T) {
	h, asked, merged := askAgainRig(t, "pushed")
	h.signalAfter(2*time.Hour, stepnames.SignalAskAgain, activityio.TaskSignal{Author: "factoryd"})
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(*asked) != 2 || (*asked)[0].Commit != "synced" || (*asked)[0].CheckedHead != "c1" || (*asked)[1].Commit != "pushed" || (*asked)[1].CheckedHead != "" {
		t.Fatalf("the approval requests = %+v, want synced naming c1, then pushed naming none", *asked)
	}
	if !slices.Contains(h.checksRead, "pushed") {
		t.Fatalf("checks read on %v, want the pushed head's own", h.checksRead)
	}
	if want := []string{"pushed on the checks of "}; !slices.Equal(*merged, want) {
		t.Fatalf("merges = %v, want %v", *merged, want)
	}
}

// A request withdrawn on the head it names, with the branch still there, is asked again on that
// head and on the checks that hold for it.
func TestAnAskAgainOnTheRequestsOwnHeadAsksAgainOnIt(t *testing.T) {
	h, asked, merged := askAgainRig(t, "synced")
	h.signalAfter(2*time.Hour, stepnames.SignalAskAgain, activityio.TaskSignal{Author: "factoryd"})
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(*asked) != 2 || (*asked)[0].Commit != "synced" || (*asked)[0].CheckedHead != "c1" || (*asked)[1].Commit != "synced" || (*asked)[1].CheckedHead != "c1" {
		t.Fatalf("the approval requests = %+v, want synced naming c1 twice", *asked)
	}
	if want := []string{"synced on the checks of c1"}; !slices.Equal(*merged, want) {
		t.Fatalf("merges = %v, want %v", *merged, want)
	}
}

// A factory pull request whose checks were red has them on its card, no agent to
// send them to. The merge queue's turn merges main in on no file of the pull
// request, but c7's red holds for no green head: the synced head runs its own
// checks, and its approval request reads those, green here, not c7's red.
func TestTheCheapTurnOfAHeadWithRedChecksRunsTheSyncedHeadsChecks(t *testing.T) {
	var asked []gateresults.ApprovalInput
	h := newRig(t, func(h *rig) {
		factoryPRCard(h, activityio.RunState{Status: "queued", Source: kernel.SourceTemplateUpdate})
		h.taskCfg = queueConfig()
		h.checksResults = []activityio.ChecksResult{{State: activityio.ChecksFailure, Findings: []string{"check checks: failure"}}, {State: activityio.ChecksSuccess}}
	})
	h.env.OnActivity(stepnames.ActivityChangeSet, mock.Anything, "t1", mock.Anything).Return("the card's change", nil)
	h.env.OnActivity(stepnames.ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(_ context.Context, _ string, _ int64, from string) (activityio.SyncResult, error) {
		if from == "c7" {
			return activityio.SyncResult{To: "synced"}, nil
		}
		return activityio.SyncResult{To: from}, nil
	})
	h.env.OnActivity(stepnames.ActivityHeadChecks, mock.Anything, "t1", mock.Anything).Return(func(_ context.Context, _, sha string) (activityio.ChecksResult, error) {
		if sha == "c7" {
			return activityio.ChecksResult{State: activityio.ChecksFailure, Findings: []string{"check checks: failure"}}, nil
		}
		return activityio.ChecksResult{State: activityio.ChecksSuccess}, nil
	})
	h.env.OnActivity(stepnames.ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(func(_ context.Context, _ string, in gateresults.ApprovalInput) error {
		asked = append(asked, in)
		return nil
	})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	h.run()
	if want := []string{"c7", "synced"}; !slices.Equal(h.checksRead, want) {
		t.Fatalf("checks waited on %v, want %v", h.checksRead, want)
	}
	if len(asked) != 1 || asked[0].Commit != "synced" || asked[0].CheckedHead != "" || asked[0].RedChecks {
		t.Fatalf("the approval requests = %+v, want one on synced with its own green checks", asked)
	}
}

// A merge that the move of a part holds waits and is asked for again, for a
// card in its turn and for a roll alike. A human's close ends the wait.
func TestAMergeHeldByThePauseIsAskedForAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		roll, close bool
		final       string
		merges      int
	}{
		"a card in its turn": {final: "done", merges: 3},
		"a roll":             {roll: true, final: "done", merges: 3},
		"a close":            {close: true, final: "closed", merges: 1},
	} {
		t.Run(name, func(t *testing.T) {
			merges := 0
			h := newRig(t, func(h *rig) {
				if h.state.Roll = tc.roll; !tc.roll {
					h.taskCfg = queueConfig()
				}
			})
			h.env.OnActivity(stepnames.ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
				func(context.Context, string, int64, string, string, string, []string) (gateresults.MergeResult, error) {
					if merges++; merges < 3 {
						return gateresults.MergeResult{Paused: "waits for the update of forgejo"}, nil
					}
					return gateresults.MergeResult{Merged: true}, nil
				})
			h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if tc.close {
				h.signalAfter(2*time.Hour+time.Minute, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
			}
			if final := h.run(); final != tc.final || merges != tc.merges {
				t.Fatalf("final %q after %d merges, want %s after %d", final, merges, tc.final, tc.merges)
			}
		})
	}
}

// Main turns red under the turn of a card, and the fix moves main. The held
// merge takes its turn again: the turn merges main in, and the card merges the
// head that holds the fix, never the one from before it. A fix that touches a
// file of the pull request sends that head through its own checks first.
func TestAMergeHeldByARedMainMergesOnTheMainThatFixedIt(t *testing.T) {
	for name, tc := range map[string]struct {
		overlap []string
		want    []string
		checks  []string
	}{
		"the fix touches no file of the card": {want: []string{"c1 on the checks of ", "synced on the checks of c1"}, checks: []string{"c1"}},
		"the fix touches a file of the card":  {overlap: []string{"a.go"}, want: []string{"c1 on the checks of ", "synced on the checks of "}, checks: []string{"c1", "synced"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) { h.taskCfg = queueConfig() })
			h.env.OnActivity(stepnames.ActivityChangeSet, mock.Anything, "t1", mock.Anything).Return("the card's change", nil)
			var merged []string
			h.env.OnActivity(stepnames.ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(_ context.Context, _ string, _ int64, from string) (activityio.SyncResult, error) {
				if from == "c1" && len(merged) > 0 {
					return activityio.SyncResult{To: "synced", Overlap: tc.overlap}, nil
				}
				return activityio.SyncResult{To: from}, nil
			})
			h.env.OnActivity(stepnames.ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
				func(_ context.Context, _ string, _ int64, commit, _, checked string, _ []string) (gateresults.MergeResult, error) {
					merged = append(merged, commit+" on the checks of "+checked)
					if len(merged) == 1 {
						return gateresults.MergeResult{Paused: "waits on main, which is red: card #7 is on it"}, nil
					}
					return gateresults.MergeResult{Merged: true}, nil
				})
			h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(); final != "done" || !slices.Equal(merged, tc.want) {
				t.Fatalf("final %q, merges %q; want done and %q", final, merged, tc.want)
			}
			if !slices.Equal(h.checksRead, tc.checks) {
				t.Errorf("checks read on %q, want %q", h.checksRead, tc.checks)
			}
		})
	}
}
