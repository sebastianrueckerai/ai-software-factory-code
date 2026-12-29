package gates_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	g1Approve  = `{"summary":"ok","findings":[],"strict_improvement":false}`
	g1Makefile = "diff --git a/Makefile b/Makefile\n+check:\n"
)

// g1Review runs the model review of the rig's pull request at its head.
func g1Review(r *rig, gates gateresults.GateResults) (gateresults.Review, error) {
	r.t.Helper()
	return run[gateresults.Review](r.t, r, stepnames.ActivityModelReview, r.task, r.pull(), r.head, gates, []gateresults.Review(nil), 1)
}

// g1ReviewRig is the rig with the review's diff served as diff.
func g1ReviewRig(t *testing.T, diff string) *rig {
	t.Helper()
	r := newRig(t, g1Classes())
	g1Pull(r, map[string]string{"README.md": "x\n"})
	g1Serve(r, diff)
	return r
}

// g1InGate puts the card in gate since now, and answers that time.
func g1InGate(r *rig, gate string) time.Time {
	r.t.Helper()
	since := time.Now()
	if err := r.pg.SetGate(r.t.Context(), r.task, gate, since); err != nil {
		r.t.Fatal(err)
	}
	return since
}

// g1Started checks the last step named step carries started no earlier than from and no later
// than the step's own time.
func g1Started(r *rig, step string, from time.Time) {
	r.t.Helper()
	m := r.timelineStep(step)
	started, err := time.Parse(time.RFC3339, m["started"].(string))
	if err != nil {
		r.t.Fatalf("%s started = %v: %v", step, m["started"], err)
	}
	at, _ := time.Parse(time.RFC3339, m["time"].(string))
	if started.Before(from.Truncate(time.Second)) || started.After(at) {
		r.t.Fatalf("%s started %s, want within [%s, %s]", step, started, from, at)
	}
}

// g1DiffFile is the diff of a new file of size bytes whose first lines are added.
func g1DiffFile(path string, size int, added ...string) string {
	head := fmt.Sprintf("diff --git a/%s b/%s\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", path, path, path, len(added)+1)
	for _, l := range added {
		head += "+" + l + "\n"
	}
	return head + "+" + strings.Repeat("x", size-len(head)-2) + "\n"
}

// The review's answer carries one decision, its findings: a finding holds
// the merge, so the verdict is concerns whatever the answer's other
// fields; a follow-up holds nothing, and the verdict over follow-ups alone
// approves, with each follow-up on the card's review line and the pull
// request's comment.
func TestTheReviewsFindingsAreItsOneDecision(t *testing.T) {
	const followUp = "web/src/api.ts: append the revision only when it is a number"
	for _, tc := range []struct {
		name, answer, verdict string
		findings, followUps   []string
	}{
		{"a finding holds the merge", `{"summary":"a write error is lost","findings":["web/src/ListPage.tsx: a 404 on delete leaves the stale row"],"strict_improvement":true}`,
			"concerns", []string{"web/src/ListPage.tsx: a 404 on delete leaves the stale row"}, nil},
		{"a follow-up holds nothing", `{"summary":"fine","findings":[],"follow_ups":["` + followUp + `"],"strict_improvement":true}`,
			"approve", nil, []string{followUp}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := g1ReviewRig(t, g1Makefile)
			r.gateway.answer(tc.answer)
			rv, err := g1Review(r, gateresults.GateResults{Policy: gateresults.PolicyGate{Class: "normal", Outcome: policy.OutcomeAuto}})
			if err != nil {
				t.Fatal(err)
			}
			if rv.Verdict != tc.verdict || !slices.Equal(rv.Findings, tc.findings) || !slices.Equal(rv.FollowUps, tc.followUps) {
				t.Fatalf("review %+v, want %s with findings %q and follow-ups %q", rv, tc.verdict, tc.findings, tc.followUps)
			}
			line := r.timelineStep("model_review")
			if got := fmt.Sprint(line["follow_ups"]); tc.followUps != nil && got != fmt.Sprint([]any{followUp}) {
				t.Fatalf("the card's review line holds follow-ups %s, want %q", got, followUp)
			}
			if c := r.comments(); tc.followUps != nil && (len(c) != 1 || !strings.Contains(c[0], "\n- Follow-up. It does not hold the merge.\n\n  "+followUp)) {
				t.Fatalf("comments %q, want the follow-up", c)
			}
		})
	}
}

func TestTheReviewIsOneBigCallOnTheTasksAccountAndPostsItsVerdict(t *testing.T) {
	r := g1ReviewRig(t, g1Makefile)
	r.gateway.answer(`{"summary":"the target skips vet","findings":["Makefile: check does not run go vet"],"strict_improvement":false}`)
	gates := gateresults.GateResults{Policy: gateresults.PolicyGate{Class: "normal", Outcome: policy.OutcomeRequiresApproval}}
	from := time.Now()
	g1InGate(r, gateresults.GateReview)
	rv, err := g1Review(r, gates)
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
			t.Fatalf("review input lacks %q: %s", want, calls[0].user)
		}
	}
	c := r.comments()
	if len(c) != 1 || !strings.Contains(c[0], "The model review (big) of "+r.head) || !strings.Contains(c[0], "Verdict: **concerns**") || !strings.Contains(c[0], "one of the conditions of the merge rule auto") {
		t.Fatalf("comments = %q", c)
	}
	g1Started(r, "model_review", from)
}

// A summary over its cap is no fault of the review's answer: it is cut at a
// word, between characters of more than one byte, while the schema the
// model sees keeps the cap.
func TestALongReviewSummaryIsCutNotRefused(t *testing.T) {
	tool := prompts.AnswerTool(reflect.TypeFor[factoryd.ReviewAnswer]())
	if got := tool.Parameters["properties"].(map[string]any)["summary"].(map[string]any)["maxLength"]; got != 500 {
		t.Errorf("the schema's summary maxLength %v, want 500", got)
	}
	answer := `{"summary":"` + strings.Repeat("é ", 400) + `","findings":[],"strict_improvement":false}`
	if _, faults, _ := tool.Check([]byte(answer), false); len(faults) != 0 {
		t.Fatalf("faults %v, want none", faults)
	}
	r := g1ReviewRig(t, g1Makefile)
	r.gateway.answer(answer)
	rv, err := g1Review(r, gateresults.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	// 550 characters end on a space: 274 pairs and one é stand before it
	if got, want := rv.Summary, strings.Repeat("é ", 274)+"é…"; got != want {
		t.Errorf("summary %q, want %q", got, want)
	}
	if calls := r.gateway.asked(); len(calls) != 1 {
		t.Errorf("%d model calls, want the one review", len(calls))
	}
}
