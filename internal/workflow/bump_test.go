package workflow_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func bumpState() factoryd.RunState {
	return factoryd.RunState{Status: "in-review", PR: factoryd.PullRequest{Number: 2400}, Head: "c7", FactoryPR: true, Bump: true}
}

var red = factoryd.ChecksResult{State: factoryd.ChecksFailure, Failed: []factoryd.FailedCheck{{Name: "image-build"}}}

// A bump card's pull request is the factory's own: its run starts no session. A red check
// runs once more, and one that passes there lands the card.
func TestABumpCardRunsNoSessionAndRerunsARedCheckOnce(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state = bumpState()
		h.checksResults = []factoryd.ChecksResult{red, {State: factoryd.ChecksSuccess}}
	})
	h.signalAfter(time.Hour, factoryd.SignalPRMerged, factoryd.TaskSignal{Author: "sebastian", PR: 2400})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if len(h.sessions) != 0 || !slices.Equal(h.reruns, []string{"c7"}) {
		t.Fatalf("sessions %d, re-runs %v; want no session and one re-run of c7", len(h.sessions), h.reruns)
	}
}

// A bump card whose checks stay red after their one re-run records them and closes: no
// second re-run, no approval asked, no session. A head the queue's sync moved is a new head
// and gets its own re-run.
func TestABumpCardWhoseChecksStayRedRecordsThemAndCloses(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state = bumpState()
		h.checksResults = []factoryd.ChecksResult{red}
	})
	var recorded [][]factoryd.FailedCheck
	h.env.OnActivity(factoryd.ActivityBumpRed, mock.Anything, "t1", mock.Anything).Return(
		func(_ context.Context, _ string, failed []factoryd.FailedCheck) error {
			recorded = append(recorded, failed)
			return nil
		})
	if final := h.run(); final != "closed" {
		t.Fatalf("final = %q, want closed", final)
	}
	if len(recorded) != 1 || len(recorded[0]) != 1 || recorded[0][0].Name != "image-build" {
		t.Fatalf("recorded = %+v, want the red check once", recorded)
	}
	if len(h.reruns) != 1 || len(h.sessions) != 0 || len(h.askedBy) != 0 {
		t.Fatalf("re-runs %v, sessions %d, asks %v; want one re-run, no session, no ask", h.reruns, len(h.sessions), h.askedBy)
	}
}

// A trial's card holds its own pull request alone: the merge and the approval of the trial
// before it, which reach it late, count for nothing, and its own approval merges its own.
func TestATrialCardIgnoresTheSignalsOfAnotherPullRequest(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state = bumpState()
		h.state.PR.Number, h.state.Head = 2402, "g2"
	})
	start := h.now()
	h.signalAfter(10*time.Minute, factoryd.SignalPRMerged, factoryd.TaskSignal{Author: "factory-agent", PR: 2401})
	h.signalAfter(20*time.Minute, factoryd.SignalApproved, factoryd.TaskSignal{Author: factoryd.ChatUser, PR: 2401})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: factoryd.ChatUser, PR: 2402})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if len(h.merges) != 1 || h.merges[0] != "2402 g2 "+factoryd.ChatUser {
		t.Fatalf("merges = %v, want only #2402 on its own approval", h.merges)
	}
	if waited := h.now().Sub(start); waited < 2*time.Hour {
		t.Fatalf("the card ended %v in, before its own approval", waited)
	}
}

// A card of a plan whose branch carries no change keeps its open pull request: when main
// already holds its work (the proofs it cites pass there), the round runs on to the merge
// press and closes only there, never PR-less.
func TestAChangelessRoundKeepsItsPullRequest(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Source = kernel.SourcePlan
		h.sessionResults = []factoryd.SessionResult{
			stopped("s1", factoryd.OutcomeNoPush, &factoryd.CheckInOutcome{Decision: factoryd.CheckHandover, Handover: "nothing to merge on the branch",
				Record: &factoryd.CheckInRecord{Moment: factoryd.CheckInSession}}),
			{Outcome: factoryd.OutcomePushed, SessionID: "s2", Commit: "c2"},
		}
	})
	h.env.OnActivity(factoryd.ActivityProofsAtMain, mock.Anything, "t1").Return(factoryd.ProofsAtMain{Head: "29b0d33aa", Met: true, Reason: "proofs met at 29b0d33"}, nil)
	h.signalAfter(time.Hour, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Body: "go on", Comment: 602})
	h.signalAfter(2*time.Hour, factoryd.SignalPRMerged, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.runLoose(); final != "done" || h.finals[0][1] != "pull request merged" {
		t.Fatalf("finals %v, want the card kept for its merge press, not closed PR-less", h.finals)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("sessions %d, want the round to run on", len(h.sessions))
	}
}
