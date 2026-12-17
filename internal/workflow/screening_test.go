package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// An outsider's card is screened before its first session: a suspect
// screening waits for a human, and the answer that judges it noise lets the
// session run.
func TestASuspectScreeningWaitsForAHumanAndTheAnswerRunsTheSession(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.state.Standing = "outside account"
		h.screenResults = []activityio.ScreenResult{{Verdict: factoryd.ScreenSuspect, Reasons: []string{"asks for credentials"}}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1")}
	})
	h.answerCaseAfter(30*time.Minute, 701)
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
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
