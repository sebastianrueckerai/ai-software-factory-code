package gates_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// g8bigDiff commits a card branch head whose diff is over the review's
// 48 KiB part, so the review reads it in parts, one call each.
func g8bigDiff(t *testing.T, r *rig) string {
	t.Helper()
	body := "// a generated file\n"
	for i := range 850 {
		body += fmt.Sprintf("line %04d: the generated filler that makes the diff a part past the review's bound\n", i)
	}
	return r.fj.Commit(repoFull, "card", "a big generated file", map[string]string{"big.gen": body + "go f()\n"})
}

func TestTheReviewReadsABigDiffInPartsAndJoinsTheVerdicts(t *testing.T) {
	r := newRig(t, nil)
	head := g8bigDiff(t, r)
	r.gateway.answer(`{"verdict":"approve","summary":"part one is fine","findings":[],"strict_improvement":true}`,
		`{"verdict":"approve","summary":"part two is fine","findings":[],"strict_improvement":true}`,
		`{"verdict":"approve","summary":"part three is fine","findings":[],"strict_improvement":true}`)
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "approve" || rv.StrictImprovement == nil || !*rv.StrictImprovement {
		t.Fatalf("review = %+v, want the parts' joined approval", rv)
	}
	calls := r.gateway.asked()
	if len(calls) != 3 {
		t.Fatalf("model calls = %d, want one a part", len(calls))
	}
	var first string
	for i, c := range calls {
		if c.model != "big" || c.purpose != "review" || c.task != r.task {
			t.Fatalf("call %d = %+v, want the review model on the task", i+1, c)
		}
		if strings.Contains(c.user, `"brief"`) {
			first = c.user
		} else if !strings.Contains(c.user, "Add a make check target") || strings.Contains(c.user, `"gates"`) {
			t.Errorf("a part call's input = %.200s, want the objective and no gates", c.user)
		}
	}
	if first == "" {
		t.Fatal("no call carried the first part's brief")
	}
	// the first call carries the brief, the file list of the whole diff
	// and its concurrency summary
	for _, want := range []string{"Add a make check target", "big.gen piece 1 of 2", "goroutine"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first part's input lacks %q", want)
		}
	}
	// the comment says how much the model read
	if cm := r.comments(); len(cm) != 1 || !strings.Contains(cm[0], "Read in 3 parts") {
		t.Fatalf("comments = %q, want the read line", cm)
	}
}

// A part that answers no verdict is a note the review holds; the parts
// after it that share its note are named with it.

// A failed call that the gateway refused for no headroom is its part's
// note: each part is asked once more by its answer ladder alone, and the
// note names every part.
func TestAReviewOfFailedCallsNamesThePartsAndAsksEachTwice(t *testing.T) {
	r := newRig(t, nil)
	head := g8bigDiff(t, r)
	for range 6 { // the first pass and each part's ladder ask
		r.gateway.reply(reply{status: http.StatusBadGateway})
	}
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "" || !strings.Contains(rv.Note, "parts 1 to 3 of 3") || !strings.Contains(rv.Note, "502") {
		t.Fatalf("review = %+v, want both parts' failure named", rv)
	}
	if n := len(r.gateway.asked()); n != 6 {
		t.Fatalf("model calls = %d, want each part's ladder ask beside its call", n)
	}
}
