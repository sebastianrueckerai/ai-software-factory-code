package upkeep_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// Whether the revert needs the gate's approval is main's protection's
// question: the infra repository's asks none, the code repository's one.
func TestTheRevertCarriesTheGatesApprovalExactlyWhenMainAsksForOne(t *testing.T) {
	for name, tc := range map[string]struct {
		approvals float64
		gate      bool
		merged    bool
		reviewers []string
		card      string
	}{
		"main asks none, no gate token": {merged: true,
			card: "The factory returned the move: pull request #2 reverted the merge "},
		"main asks one, a gate token": {approvals: 1, gate: true, merged: true, reviewers: []string{factoryd.GateUser},
			card: "The factory returned the move: pull request #2 reverted the merge "},
		"main asks one, no gate token": {approvals: 1,
			card: "The factory could not return the move: the factory holds no gate token for " + followRepo + ", so pull request #2 cannot be approved: its project file names none, or its registration has not run. Approve and merge it by hand."},
	} {
		t.Run(name, func(t *testing.T) {
			r, in := followOpened(t, followBehind())
			repo := r.fj.Repo(followRepo)
			r.fj.Edit(func() {
				repo.Protections["main"] = map[string]any{"enable_merge_whitelist": true, "merge_whitelist_usernames": []any{r.fj.BotUser},
					"required_approvals": tc.approvals, "dismiss_stale_approvals": true}
			})
			if err := r.f.ApprovePullRequest(context.Background(), "gate-tok", "sf", followProject, in.PR, in.Head, "the move's own approval"); err != nil {
				t.Fatal(err)
			}
			if !tc.gate {
				delete(r.f.Seeded, policy.SecretGate)
			}
			r.statuses(followFluxRed, followFluxGreen)
			r.report(in.Head, followStatus{followCheck, "success", ""})
			followMove(t, r, in)
			if back := r.pull(2); back.Merged != tc.merged {
				t.Fatalf("the return = %+v, want merged %v", back, tc.merged)
			}
			var reviewers []string
			for _, rv := range r.fj.Issue(followRepo, 2).Pull.Reviews {
				reviewers = append(reviewers, rv.User)
			}
			if !slices.Equal(reviewers, tc.reviewers) {
				t.Fatalf("reviewers of the return = %v, want %v", reviewers, tc.reviewers)
			}
			_, text, _ := r.failureCard()
			followWant(t, text, tc.card)
		})
	}
}
