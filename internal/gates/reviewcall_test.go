package gates_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	g1Approve  = `{"verdict":"approve","summary":"ok","findings":[],"strict_improvement":false}`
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
	r := newRig(t, g1Classes(0))
	g1Pull(r, map[string]string{"README.md": "x\n"})
	g1Serve(r, diff)
	return r
}

// g1InGate puts the card in gate since now.
func g1InGate(r *rig, gate string) {
	r.t.Helper()
	if err := r.pg.SetGate(r.t.Context(), r.task, gate, time.Now()); err != nil {
		r.t.Fatal(err)
	}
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

func TestTheReviewIsOneBigCallOnTheTasksAccountAndPostsItsVerdict(t *testing.T) {
	r := g1ReviewRig(t, g1Makefile)
	r.gateway.answer(`{"verdict":"concerns","summary":"the target skips vet","findings":["Makefile: check does not run go vet"],"strict_improvement":false}`)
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
