package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestTheModelReviewPostsItsVerdictOnThePullRequest(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.answer(`{"verdict":"concerns","summary":"the target skips vet","findings":["Makefile: check does not run go vet"],"strict_improvement":false}`)
	gates := factoryd.GateResults{Policy: factoryd.PolicyGate{Class: "normal", Outcome: policy.OutcomeRequiresApproval}}
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, gates, []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "concerns" || rv.Findings[0] != "Makefile: check does not run go vet" {
		t.Fatalf("review = %+v", rv)
	}
	calls := r.gateway.asked()
	if len(calls) != 1 || calls[0].model != "big" || calls[0].task != r.task || calls[0].purpose != "review" {
		t.Fatalf("calls = %+v", calls)
	}
	for _, want := range []string{"Add a make check target", "+check:", `"Class":"normal"`} {
		if !strings.Contains(calls[0].user, want) {
			t.Errorf("review input lacks %q: %s", want, calls[0].user)
		}
	}
	if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], "Verdict: **concerns**") {
		t.Fatalf("comments = %q", c)
	}
	r.timelineStep("model_review")
}
