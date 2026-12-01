package factoryd

import (
	"strings"
	"testing"
)

// The answer ladder holds each text to its cap and a tenth over it
// (TestAnswerToolsCarryTheLimits), so a door keeps what it passed whole.

func TestReviewSummaryStandsWholeInsideTheSlack(t *testing.T) {
	summary := strings.Repeat("s", 550)
	if rv := parseReview(`{"verdict":"concerns","summary":"` + summary + `","findings":["f.go: a fault"]}`); rv.Summary != summary {
		t.Fatalf("summary of 550 characters parsed to %d runes (Note %q), want it whole", len([]rune(rv.Summary)), rv.Note)
	}
}

func TestAuditWhyAndFileStandWholeInsideTheSlack(t *testing.T) {
	why, file := strings.Repeat("w", 330), strings.Repeat("f", 400)
	fs, err := auditFindings(`{"findings":[{"item":1,"file":"` + file + `","line":3,"why":"` + why + `"}]}`)
	if len(fs) != 1 || fs[0].Why != why || fs[0].File != file {
		t.Fatalf("auditFindings = %v, %v; want one finding whose why of 330 and file of 400 stand whole", fs, err)
	}
}

func TestGateDecisionTextStandsWholeInsideTheSlack(t *testing.T) {
	long := strings.Repeat("d", 1100)
	d := checkGateDecision(GateDecisionAnswer{Action: "escalate", Diagnosis: long, Recommendation: long}, []SupervisorAction{ActionEscalate}, nil)
	if d.Diagnosis != long || d.Recommendation != long {
		t.Errorf("1100 characters parsed to %d and %d runes, want each whole", len([]rune(d.Diagnosis)), len([]rune(d.Recommendation)))
	}
}

func TestCheckinGuidanceIsNotCutAtTheGateBound(t *testing.T) {
	long := strings.Repeat("g", 1500)
	a, err := parseCheckinAnswer(`{"decision":"continue","guidance":"`+long+`"}`, &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1"})
	if err != nil || a.Guidance != long {
		t.Fatalf("guidance of 1500 characters parsed to %d (err %v), want 1500 whole", len(a.Guidance), err)
	}
}
