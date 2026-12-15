package gates_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestAHeadThatMovesWhileTheReviewReadsIsANoteNamingWhereItMoved(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Edit(r, nil, map[string]string{"README.md": "x\n"}, g1Makefile)
	moved := r.fj.Commit(repoFull, "g1-branch", "a push lands while the review reads", map[string]string{"y.go": "package y\n"})
	pr := r.pr
	r.fj.Before(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", repoFull, pr), func(int) {
		r.fj.SetBranch(repoFull, "g1-branch", moved)
	})
	r.gateway.answer(g1Approve)
	// round 0: the review counts the round itself
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{}, []factoryd.Review(nil), 0)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "" || len(r.gateway.asked()) != 0 || rv.MovedTo != moved ||
		!strings.Contains(rv.Note, "head moved to "+moved+" after its checks passed on "+r.head) {
		t.Fatalf("review = %+v after %d calls, want the moved head's note and no call", rv, len(r.gateway.asked()))
	}
	if step := r.timelineStep("model_review"); step["round"] != float64(1) {
		t.Fatalf("model_review step = %v, want round 1 counted", step)
	}
}
