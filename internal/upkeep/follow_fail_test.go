package upkeep_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// followFailed is a rig whose first move failed its checks: its pull request
// is closed and the failure card stands.
func followFailed(t *testing.T) (*followRig, factoryd.FollowMoveInput, kernel.Task) {
	t.Helper()
	r, in := followOpened(t, followBehind())
	r.report(in.Head, followStatus{followCheck, "failure", ""})
	followMove(t, r, in)
	card, _, ok := r.failureCard()
	if !ok {
		t.Fatal("no failure card")
	}
	return r, in, card
}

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

func TestAReturnWhoseFluxStatusIsRedSaysSoOnTheCard(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.statuses(followFluxRed, []followStatus{{"flux/flux-system", "error", "still not ready"}, {"flux/platform", "success", ""}})
	r.report(in.Head, followStatus{followCheck, "success", ""})
	followMove(t, r, in)
	back := textutil.ShortSHA(r.pull(2).MergeCommit)
	_, text, _ := r.failureCard()
	followWant(t, text, "The factory could not return the move: the revert merged as "+back+", and the chain is red on the merge commit "+back+": required context flux/flux-system: error (still not ready). Pull request #2, the revert, stands. The cluster may still run the new versions: look at it first.")
}

func followConflictingMove(t *testing.T) (*followRig, factoryd.FollowMoveInput) {
	t.Helper()
	r, in := followOpened(t, followBehind())
	r.statuses(followFluxRed, followFluxGreen)
	r.whenMerged(func(forge.PullRequestRef) {
		r.fj.Commit(followRepo, "main", "someone else", map[string]string{followLitellm: "someone else's\n"})
	})
	r.report(in.Head, followStatus{followCheck, "success", ""})
	followMove(t, r, in)
	return r, in
}

func TestARevertThatConflictsWithMainIsNoReturnAndTheCardSaysSo(t *testing.T) {
	r, _ := followConflictingMove(t)
	move := r.pull(1)
	_, text, _ := r.failureCard()
	followWant(t, text, "The factory could not return the move: the revert of "+textutil.ShortSHA(move.MergeCommit)+" conflicts with main, which moved on since the merge. The cluster may still run the new versions: look at it first.")
	if _, err := r.f.PullRequestState(context.Background(), "sf", followProject, 2); err == nil {
		t.Fatal("a conflicting revert opened a pull request")
	}
}

func TestAMoveWhoseMergeIsRevertedAndRedOnItsPushCheckNamesTheRunAndTheCheck(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.statuses(
		append(append([]followStatus{}, followFluxGreen...), followStatus{followPush, "failure", "the store's copy of a line or a bootstrap line by its digest"}),
		append(append([]followStatus{}, followFluxGreen...), followStatus{followPush, "success", ""}))
	r.whenMerged(func(pr forge.PullRequestRef) {
		status, index := "failure", int64(12)
		if pr.Number != 1 {
			status, index = "success", 13
		}
		r.fj.AddRun(followRepo, forgetest.Run{Index: index, CommitSHA: pr.MergeCommit, PrettyRef: "main", Event: "push", TriggerEvent: "push", Status: status})
	})
	r.report(in.Head, followStatus{followCheck, "success", ""})
	followMove(t, r, in)
	if back := r.pull(2); !back.Merged {
		t.Fatalf("the return = %+v, want its pull request merged", back)
	}
	m := textutil.ShortSHA(r.pull(1).MergeCommit)
	_, text, _ := r.failureCard()
	followWant(t, text,
		"The move failed: the chain is red on the merge commit "+m+": CI run 12 failure (https://git.example/sf/ai-software-factory-infra/actions/runs/12); check “"+followPush+"” failure (the store's copy of a line or a bootstrap line by its digest)",
		"The factory returned the move: pull request #2 reverted the merge "+m+", and its checks and Flux's statuses are success.")
}

func TestAMoveWhoseJudgmentDidNotRunSaysTheFactoryDidNotReturnIt(t *testing.T) {
	r, in := followOpened(t, followBehind())
	merge := "0123456789abcdef0123456789abcdef01234567"
	err := r.runner.FollowFail(context.Background(), in, factoryd.FollowFailure{Why: "the judgment did not run: x", Merged: true, Commit: merge})
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := r.failureCard()
	followWant(t, text, "The move merged as "+textutil.ShortSHA(merge)+", and the factory did not return it: the judgment itself did not run. Look at the cluster, and revert the merge by hand if it needs it.")
}

func TestWhileTheFailureCardIsOpenARunDoesNothingAndASecondFailureFilesNoSecondCard(t *testing.T) {
	r, in, card := followFailed(t)
	for _, trigger := range []string{"cron", factoryd.TriggerRunNow} {
		res := r.mustRun(trigger)
		want := "held: the failure card " + factoryd.ShownName(card) + " is open: answer it, and the next run goes on"
		if res.Outcome != "held" || res.Note != want {
			t.Fatalf("%s run = %+v, want %q", trigger, res, want)
		}
	}
	if err := r.runner.FollowFail(context.Background(), in, factoryd.FollowFailure{Why: "again"}); err != nil {
		t.Fatal(err)
	}
	events, err := r.pg.ProjectEvents(context.Background(), followRepo, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	asks := 0
	for _, e := range events {
		if e.Kind == factoryd.EventQuestionAsked && strings.HasPrefix(e.Detail["ask"].(string), "The follow move of ") {
			asks++
		}
	}
	if asks != 1 {
		t.Fatalf("failure cards asked = %d, want 1", asks)
	}
}

func TestACardWhoseTargetIsGoneClosesByItselfAndTheRunGoesOn(t *testing.T) {
	next := followBehind()
	next["upstream-images.txt"] = strings.ReplaceAll(next["upstream-images.txt"], "1.108.17@sha256:"+followZeros("d"), "1.108.18@sha256:"+followZeros("e"))
	for name, tc := range map[string]struct {
		tree    map[string]string
		outcome string
		why     string
	}{
		"the lists carry another version of the part": {next, "reported", "The lists carry another version of part litellm, which the routine's next run moves, so there is nothing left to try again. Closing this issue."},
		"the part is not behind any more":             {followCurrent(), "no change", "Part litellm is not behind the lists any more, so there is nothing left to try again. Closing this issue."},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, card := followFailed(t)
			r.setTree(tc.tree)
			res := r.mustRun("cron")
			if res.Outcome != tc.outcome {
				t.Fatalf("run = %+v, want outcome %q", res, tc.outcome)
			}
			events, _ := r.pg.IntakeEvents(context.Background(), card.ID)
			if len(events) != 1 || events[0].Kind != factoryd.IntakeFactoryClosed || events[0].Body != tc.why {
				t.Fatalf("the card's close = %+v, want %q", events, tc.why)
			}
		})
	}
}

func TestACardWhoseMoveWasNotReturnedStaysOpenAndHoldsTheRuns(t *testing.T) {
	r, _ := followConflictingMove(t)
	card, _, _ := r.failureCard()
	next := followBehind()
	next["upstream-images.txt"] = strings.ReplaceAll(next["upstream-images.txt"], "1.108.17@sha256:"+followZeros("d"), "1.108.18@sha256:"+followZeros("e"))
	r.setTree(next)
	res := r.mustRun("cron")
	if res.Outcome != "held" {
		t.Fatalf("run = %+v, want held", res)
	}
	if events, _ := r.pg.IntakeEvents(context.Background(), card.ID); len(events) != 0 {
		t.Fatalf("the card's close = %+v, want it open", events)
	}
}

var followRetryBranch = regexp.MustCompile(`^factory/follow-litellm-[0-9a-f]{10}-(\d)$`)

func TestTryAgainOpensAnotherAttemptByTheCounterOnTheBranchAndClosesTheCard(t *testing.T) {
	r, _, card := followFailed(t)
	if err := r.runner.RetryFollow(context.Background(), card); err != nil {
		t.Fatal(err)
	}
	var attempts []string
	for _, b := range r.branches() {
		if m := followRetryBranch.FindStringSubmatch(b); m != nil {
			attempts = append(attempts, m[1])
		}
	}
	started := r.moves.Started()
	if len(attempts) != 1 || attempts[0] != "2" || len(started) != 2 || started[1].PR != 2 || started[1].Run != 0 || started[1].Part != "litellm" {
		t.Fatalf("attempts %v, started %+v", attempts, started)
	}
	events, _ := r.pg.IntakeEvents(context.Background(), card.ID)
	if len(events) != 1 || events[0].Kind != factoryd.IntakeFactoryClosed || !strings.Contains(events[0].Body, "attempt 2 of part litellm") {
		t.Fatalf("the card's close = %+v", events)
	}
	followClose(t, r, 2)
	if err := r.runner.RetryFollow(context.Background(), card); err != nil {
		t.Fatal(err)
	}
	if started := r.moves.Started(); len(started) != 3 || started[2].PR != 3 {
		t.Fatalf("started = %+v, want the third attempt as pull request #3", started)
	}
}

func TestTryAgainIsRefusedWhileAMoveRunsAndClosesTheCardOnceThePartIsNotBehind(t *testing.T) {
	r, _, card := followFailed(t)
	r.moves.hold(&factoryd.FollowMoveInput{Part: "cache", PR: 7})
	err := r.runner.RetryFollow(context.Background(), card)
	if err == nil || err.Error() != "the move of part cache runs, pull request #7: wait for it" {
		t.Fatalf("err = %v", err)
	}
	r.moves.hold(nil)
	r.setTree(followCurrent())
	if err := r.runner.RetryFollow(context.Background(), card); err != nil {
		t.Fatal(err)
	}
	events, _ := r.pg.IntakeEvents(context.Background(), card.ID)
	if len(events) != 1 || !strings.Contains(events[0].Body, "part litellm is not behind the lists any more: there is nothing to try") {
		t.Fatalf("the card's close = %+v", events)
	}
}
