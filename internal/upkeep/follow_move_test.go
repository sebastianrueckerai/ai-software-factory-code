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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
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
	if runs := r.wf.Runs(); len(runs) != 1 || runs[0].Trigger != upkeep.TriggerRunNow || runs[0].Routine != "follow" || runs[0].Project != followProject {
		t.Fatalf("next runs = %+v, want one run-now of the follow routine", runs)
	}
	if left := r.partBranches("litellm"); len(left) != 0 {
		t.Fatalf("the merged move left its branches %v on the fork", left)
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
	if runs := r.wf.Runs(); len(runs) != 2 {
		t.Fatalf("next runs = %+v, want the ask's and the good move's", runs)
	}
	if got := r.comments(2)[1]; got != "Follow routine: asked a human: card “Merge the follow routine's move of part cache?”." {
		t.Fatalf("second step = %q", got)
	}
	if left := r.partBranches("cache"); len(left) != 0 {
		t.Fatalf("the move a human merged left its branches %v on the fork", left)
	}
}
