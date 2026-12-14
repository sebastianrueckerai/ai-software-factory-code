package upkeep_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// followCacheMove is a rig whose first move, of litellm, was closed, so that
// the pass opened the move of the part cache, of the human lane, as pull
// request #2.
func followCacheMove(t *testing.T) (*followRig, factoryd.FollowMoveInput) {
	t.Helper()
	r := newFollowRig(t, followBehind())
	r.mustRun("cron")
	followClose(t, r, 1)
	r.mustRun("cron")
	started := r.moves.Started()
	if len(started) != 2 || started[1].Part != "cache" {
		t.Fatalf("started = %+v", started)
	}
	return r, started[1]
}

func (r *followRig) pull(n int64) forge.PullRequestRef {
	r.t.Helper()
	pr, err := r.f.PullRequestState(context.Background(), "sf", followProject, n)
	if err != nil {
		r.t.Fatal(err)
	}
	return pr
}

func (r *followRig) stepEvents() []string {
	r.t.Helper()
	events, err := r.pg.ProjectEvents(context.Background(), followRepo, 0, 1000)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Kind == kernel.EventFollowStep {
			out = append(out, e.Detail["step"].(string))
		}
	}
	slices.Reverse(out)
	return out
}

func TestAMoveOfTheAloneLaneChecksMergesAndJudgesAndStartsTheNextRun(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.report(in.Head, followStatus{followCheck, "success", ""})
	followMove(t, r, in)
	pr := r.pull(1)
	if !pr.Merged {
		t.Fatalf("pull request #1 = %+v, want merged", pr)
	}
	merge := textutil.ShortSHA(pr.MergeCommit)
	want := []string{
		"the checks of pull request head " + textutil.ShortSHA(in.Head) + " are green.",
		"merged as " + merge + ".",
		"the chain is green on " + merge + " or a later commit of main that holds it: CI and Flux applied it.",
		"the dependencies answer and the small model class answers.",
		"no alert of the project's namespaces fired in the 10m0s after the merge: the move is settled.",
		"done: moved: ghcr.io/berriai/litellm: 1.102.4 to 1.108.17",
	}
	if got := r.stepEvents(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("steps = %q, want %q", got, want)
	}
	comments := r.comments(1)
	if len(comments) != len(want) {
		t.Fatalf("comments = %q", comments)
	}
	for i, c := range comments {
		if c != "Follow routine: "+want[i] {
			t.Errorf("comment %d = %q", i, c)
		}
	}
	if run := r.lastRun(); run.Outcome != "done" || run.Note != "part litellm: moved: ghcr.io/berriai/litellm: 1.102.4 to 1.108.17" {
		t.Fatalf("run = %+v", run)
	}
	if runs := r.wf.Runs(); len(runs) != 1 || runs[0].Trigger != factoryd.TriggerRunNow || runs[0].Routine != "follow" || runs[0].Project != followProject {
		t.Fatalf("next runs = %+v, want one run-now of the follow routine", runs)
	}
}

func TestAMoveThatFailsItsChecksMergesNothingAndFilesTheCardWithoutAReturn(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.report(in.Head, followStatus{followCheck, "failure", ""})
	followMove(t, r, in)
	if pr := r.pull(1); pr.Merged || pr.State != "closed" {
		t.Fatalf("pull request #1 = %+v, want closed and not merged", pr)
	}
	run := r.lastRun()
	if want := "part litellm: the check “" + followCheck + "” of its head " + textutil.ShortSHA(in.Head) + " has the state failure"; run.Outcome != "failed" || run.Note != want {
		t.Fatalf("run = %+v, want %q", run, want)
	}
	if runs := r.wf.Runs(); len(runs) != 0 {
		t.Fatalf("a failed move started a run: %+v", runs)
	}
	_, text, ok := r.failureCard()
	if !ok {
		t.Fatal("no failure card")
	}
	followWant(t, text,
		"The move failed: the check “"+followCheck+"” of its head "+textutil.ShortSHA(in.Head)+" has the state failure",
		"The pull request did not merge, so nothing was returned.")
}

func TestAPushToTheBranchAfterThePassFailsTheMoveOnTheHeadItDidNotPush(t *testing.T) {
	r, in := followOpened(t, followBehind())
	pushed := r.fj.Commit(followFork, r.moveBranch("litellm"), "pushed", map[string]string{"extra.txt": "x\n"})
	r.report(pushed, followStatus{followCheck, "success", ""})
	followMove(t, r, in)
	want := "part litellm: the head of pull request #1 is " + textutil.ShortSHA(pushed) + ", and the pass pushed " + textutil.ShortSHA(in.Head) + ": a push since then is not checked"
	if run := r.lastRun(); run.Outcome != "failed" || run.Note != want {
		t.Fatalf("run = %+v, want %q", run, want)
	}
	if pr := r.pull(1); pr.Merged || pr.State != "closed" {
		t.Fatalf("pull request #1 = %+v, want closed and not merged", pr)
	}
}

func TestAMergeIsRefusedWhenTheBranchWasPushedAfterTheChecks(t *testing.T) {
	r, in := followOpened(t, followBehind())
	pushed := r.fj.Commit(followFork, r.moveBranch("litellm"), "pushed", map[string]string{"extra.txt": "x\n"})
	r.report(pushed, followStatus{followCheck, "success", ""})
	landed, err := r.runner.FollowLand(context.Background(), in)
	want := "the head of pull request #1 is " + textutil.ShortSHA(pushed) + ", and the pass pushed " + textutil.ShortSHA(in.Head) + ": a push since then is not checked"
	if err != nil || landed.Why != want || r.pull(1).Merged {
		t.Fatalf("landed = %+v, %v, merged %v; want %q", landed, err, r.pull(1).Merged, want)
	}
}

func TestAHumanCardOfAHeadThePassDidNotPushIsRefused(t *testing.T) {
	r, in := followCacheMove(t)
	r.fj.Commit(followFork, r.moveBranch("cache"), "pushed", map[string]string{"extra.txt": "x\n"})
	err := r.runner.FollowAsk(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), "a push since then is not checked") {
		t.Fatalf("FollowAsk = %v, want the refusal of the pushed head", err)
	}
	cards, err := r.pg.TasksByPR(context.Background(), followRepo, in.PR)
	if err != nil || len(cards) != 0 {
		t.Fatalf("cards = %+v, %v, want none: no card asks for a head the pass did not push", cards, err)
	}
}

func TestAMoveOfTheHumanLaneAsksForTheMergeAndGoesOnOnceAHumanMerges(t *testing.T) {
	r, in := followCacheMove(t)
	merge := func() {
		if err := r.f.MergePullRequestAsBot(context.Background(), "sf", followProject, 2, in.Head, forge.Attribution{Role: "human"}, "merged by a human"); err != nil {
			t.Error(err)
			return
		}
		r.report(r.pull(2).MergeCommit, followFluxGreen...)
	}
	followMove(t, r, in, merge)
	cards, err := r.pg.TasksByPR(context.Background(), followRepo, 2)
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards = %+v, %v, want the one that asks for the merge", cards, err)
	}
	card := cards[0]
	if card.SHA != in.Head {
		t.Fatalf("the card judged head %q, want %q: the console merges only that", card.SHA, in.Head)
	}
	if card.Source != kernel.SourceFollow || card.PRNumber != 2 || card.Kind != "human" || card.Repository != followRepo {
		t.Fatalf("card = %+v", card)
	}
	text := r.askOf(card.ID)
	followWant(t, text,
		"Merge the follow routine's move of part cache?",
		"part cache is of the human lane, and moves docker.io/library/registry: 3@000000000000 to 3@888888888888",
		"The maker's release notes: https://example.org/registry/releases",
		"Reject closes the pull request and leaves the part as it is until the lists carry its next version")
	if run := r.lastRun(); run.Outcome != "done" {
		t.Fatalf("run = %+v, want the move judged and done", run)
	}
	if runs := r.wf.Runs(); len(runs) != 1 {
		t.Fatalf("next runs = %+v", runs)
	}
	if got := r.comments(2)[1]; got != "Follow routine: asked a human: card “Merge the follow routine's move of part cache?”." {
		t.Fatalf("second step = %q", got)
	}
}

func TestAHumansRejectEndsTheMoveClosedWithNothingJudged(t *testing.T) {
	r, in := followCacheMove(t)
	followMove(t, r, in, func() { followClose(t, r, 2) })
	run := r.lastRun()
	if run.Outcome != "closed" || run.Note != "part cache: the pull request was closed without a merge: the part stays as it is until the lists carry its next version" {
		t.Fatalf("run = %+v", run)
	}
	if runs := r.wf.Runs(); len(runs) != 0 || r.pull(2).Merged {
		t.Fatalf("a rejected move went on: %+v", runs)
	}
}

func TestAHumanWhoNeverAnswersHasThePullRequestClosedByTheFactoryAfterTwoWeeks(t *testing.T) {
	r, in := followCacheMove(t)
	followMove(t, r, in)
	if pr := r.pull(2); pr.State != "closed" || pr.Merged {
		t.Fatalf("pull request #2 = %+v, want closed by the factory", pr)
	}
	run := r.lastRun()
	want := "part cache: no human decided in 336h0m0s, so the factory closed the pull request: the part stays as it is until the lists carry its next version"
	if run.Outcome != "closed" || run.Note != want {
		t.Fatalf("run = %+v, want %q", run, want)
	}
}
