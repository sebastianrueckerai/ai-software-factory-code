package upkeep_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func TestAMergedMoveWhoseJudgmentFailsIsRevertedAndOneCardTellsIt(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.statuses(followFluxRed, followFluxGreen)
	r.report(in.Head, followStatus{followCheck, "success", ""})
	followMove(t, r, in)
	move, back := r.pull(1), r.pull(2)
	if want := "factory/follow-return-" + textutil.ShortSHA(move.MergeCommit); back.Head != want || !back.Merged {
		t.Fatalf("the return = %+v, want its pull request %s merged", back, want)
	}
	if got := r.fj.Issue(followRepo, 2).Title; got != "Return the follow routine's move of part litellm" {
		t.Fatalf("title = %q", got)
	}
	m := textutil.ShortSHA(move.MergeCommit)
	_, text, _ := r.failureCard()
	followWant(t, text,
		"The follow move of part litellm failed. Try it again?",
		"part litellm (lane alone) in pull request #1: ghcr.io/berriai/litellm: 1.102.4 to 1.108.17",
		"The move failed: the chain is red on the merge commit "+m+": required context flux/flux-system: failure (HelmRelease platform/litellm: upgrade retries exhausted)",
		"The factory returned the move: pull request #2 reverted the merge "+m+", and its checks and Flux's statuses are success.",
		"About this part: The migration does not go back.",
		"The maker's release notes: https://example.org/litellm/releases",
		"Try the move again opens a new pull request for the same versions")
	if run := r.lastRun(); run.Outcome != "failed" || !strings.HasPrefix(run.Note, "part litellm: the chain is red on the merge commit "+m) {
		t.Fatalf("run = %+v", run)
	}
	if runs := r.wf.Runs(); len(runs) != 0 {
		t.Fatalf("a failed move started a run: %+v", runs)
	}
}
