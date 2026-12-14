package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// An outsider's card is screened before its first session: a suspect
// screening waits for a human, and the answer that judges it noise lets the
// session run.
func TestASuspectScreeningWaitsForAHumanAndTheAnswerRunsTheSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Standing = "outside account"
		h.screenResults = []factoryd.ScreenResult{{Verdict: factoryd.ScreenSuspect, Reasons: []string{"asks for credentials"}}}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1")}
	})
	h.answerCaseAfter(30*time.Minute, 701)
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if h.screened != 1 {
		t.Fatalf("screenings = %d, want one before the first session", h.screened)
	}
	if len(h.sessions) != 1 {
		t.Fatalf("sessions = %d, want none before the answer and one after it", len(h.sessions))
	}
	if len(h.judged) != 1 {
		t.Fatalf("judged = %v, want the answer judged once", h.judged)
	}
}

// A card whose screening passed is not screened again: the session runs at
// once. A writer's card is never screened.
func TestAPassedScreeningAndAWriterRunWithoutAScreening(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Standing = "outside account"
		h.state.ScreeningPassed = true
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if h.screened != 0 {
		t.Fatalf("screenings = %d, want none for a passed screening", h.screened)
	}
}

// The card's answers are screened before the next session reads them.
func TestTheCardsAnswersAreScreenedBeforeTheNextSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Standing = "outside account"
		h.state.PosterInfo = []string{"looks fine to me"}
		h.state.AnswerComments = []int64{77}
		h.screenResults = []factoryd.ScreenResult{{Verdict: factoryd.ScreenClear}}
		h.answerScreens = []factoryd.ScreenResult{{Verdict: factoryd.ScreenClear}}
		h.checksResults = []factoryd.ChecksResult{
			{State: factoryd.ChecksFailure, Findings: []string{"the unit check fails"}},
			{State: factoryd.ChecksSuccess},
			{State: factoryd.ChecksSuccess},
		}
		h.sessionResults = []factoryd.SessionResult{pushed("s1", "c1"), pushed("s2", "c2")}
	})
	h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.answered) != 1 || h.answered[0] != "looks fine to me" {
		t.Fatalf("answered = %v, want the poster's answer screened once", h.answered)
	}
	if len(h.sessions) != 2 {
		t.Fatalf("sessions = %d, want the answer screened session to run", len(h.sessions))
	}
}
