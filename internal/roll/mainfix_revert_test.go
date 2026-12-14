package roll_test

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const mfBound = 2 * time.Hour

func TestAFixCardPastTheBoundGivesWayToTheRevert(t *testing.T) {
	w := mfNewWorld(t)
	w.Commit("base")
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Polls(1)
	p, _ := w.Pause()
	if p.RevertTask == "" {
		t.Fatalf("pause %+v, want its revert card", p)
	}
	rev := w.Task(p.RevertTask)
	if rev.Source != factoryd.SourceRevert || rev.Track != "direct" || rev.Process != "" || rev.PRNumber == 0 || rev.Status != "queued" {
		t.Fatalf("revert card %+v, want a factory-PR card linked to its pull request", rev)
	}
	if content, ok := w.F.File(w.Fork(), "factory/"+rev.ID, "bad.txt"); ok {
		t.Fatalf("the revert's branch still holds the reverted file: %q", content)
	}
	fixIssue := w.Issue(fix.IssueNumber)
	if fixIssue.State != "closed" || len(fixIssue.Comments) != 1 || !strings.Contains(fixIssue.Comments[0].Body, "No fix landed by ") ||
		!strings.Contains(fixIssue.Comments[0].Body, "replaces this card. Closing this issue.") {
		t.Fatalf("fix issue %q, comments %+v", fixIssue.State, fixIssue.Comments)
	}
	before := len(w.Pulls())
	w.Polls(1)
	if got := len(w.Pulls()); got != before {
		t.Fatalf("a second poll opened pull requests: %d, then %d", before, got)
	}
}

func TestACardInItsMergeOrMergedFilesNoRevert(t *testing.T) {
	for _, c := range []struct {
		name string
		fix  kernel.Task
	}{
		{"in its merge gate", kernel.Task{Status: "in-review", Gate: factoryd.GateMerge}},
		{"merged", kernel.Task{Status: "merged", MergeCommit: mfC3}},
		{"a human card of a re-run", kernel.Task{Source: factoryd.SourceRerun, Kind: "human", Track: "", Status: "waiting-human"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := mfNewWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
			if c.fix.Source == "" {
				c.fix.Source = factoryd.SourceMainFix
			}
			fix := w.Card(c.fix)
			w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
			w.Polls(1)
			if p, _ := w.Pause(); p.RevertTask != "" || len(w.Pulls()) != 0 {
				t.Fatalf("pause %+v, %d pull requests; want no revert", p, len(w.Pulls()))
			}
		})
	}
}

func TestAFixCardMergedOnTheForgeAloneFilesNoRevert(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "in-review"})
	w.FixPull(fix, true)
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Polls(1)
	if p, _ := w.Pause(); p.RevertTask != "" || len(w.Pulls()) != 1 {
		t.Fatalf("pause %+v, %d pull requests; want the fix's merge on the forge to stand alone", p, len(w.Pulls()))
	}
}

func TestAFixCardThatFailedIsLeftAsItIsByTheRevert(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "failed"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Polls(1)
	if p, _ := w.Pause(); p.RevertTask == "" {
		t.Fatalf("pause %+v, want a revert after a failed fix card", p)
	}
	if is := w.Issue(fix.IssueNumber); is.State != "open" || len(is.Comments) != 0 {
		t.Fatalf("the failed card's issue is %q with %d comments, want it left as it is", is.State, len(is.Comments))
	}
}

func TestAFixCardThatEntersItsMergeWhileTheRevertFilesKeepsItsIssue(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "in-review"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Hook().onCreateTask = func(kernel.Task) error {
		return w.S.SetGate(context.Background(), fix.ID, factoryd.GateMerge, time.Now())
	}
	w.Polls(1)
	if is := w.Issue(fix.IssueNumber); is.State != "open" || len(is.Comments) != 0 {
		t.Fatalf("the fix's issue is %q with %d comments, want it kept: its merge runs", is.State, len(is.Comments))
	}
}

func TestARevertThatConflictsFilesNothing(t *testing.T) {
	w := mfNewWorld(t)
	w.Write("x.txt", "1\n")
	bad := w.Write("x.txt", "2\n")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	w.Write("x.txt", "3\n")
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Polls(2)
	if len(w.Pulls()) != 0 {
		t.Fatalf("%d pull requests, want none for a revert that conflicts with main", len(w.Pulls()))
	}
	if is := w.Issue(fix.IssueNumber); is.State != "open" {
		t.Fatalf("the fix's issue is %q, want it kept while no revert files", is.State)
	}
	w.Write("y.txt", "moved")
	w.Polls(1)
	if len(w.Pulls()) != 0 {
		t.Fatalf("%d pull requests after main moved, want none: the revert still conflicts", len(w.Pulls()))
	}
}

func TestARevertLinksThePauseToItsCardBeforeFilingIt(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Hook().onSetQueuePauseRev = func() error { return errors.New("link refused") }
	w.Polls(1)
	if p, _ := w.Pause(); p.RevertTask != "" || len(w.Pulls()) != 0 {
		t.Fatalf("pause %+v, %d pull requests; want nothing filed while the pause cannot name its card", p, len(w.Pulls()))
	}
}

func TestARevertWhoseCardFailsToFileClosesItsPullRequest(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Hook().onCreateTask = func(kernel.Task) error { return errors.New("store down") }
	w.Polls(1)
	pulls := w.Pulls()
	if len(pulls) != 1 || pulls[0].State != "closed" {
		t.Fatalf("pull requests %+v, want the revert's pull request closed", pulls)
	}
	if is := w.Issue(fix.IssueNumber); is.State != "open" {
		t.Fatalf("the fix's issue is %q, want it kept: no revert filed", is.State)
	}
	if p, _ := w.Pause(); p.RevertTask == "" {
		t.Fatalf("the pause lost its revert id %+v: the next poll names the same card", p)
	}
}

func TestARevertAlreadyFiledOnlyEndsTheFixCard(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "running"})
	rev := w.Card(kernel.Task{Source: factoryd.SourceRevert, Status: "queued"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, rev.ID)
	w.Polls(1)
	if is := w.Issue(fix.IssueNumber); is.State != "closed" || len(w.Pulls()) != 0 {
		t.Fatalf("the fix's issue is %q, %d pull requests; want it closed with no second revert", is.State, len(w.Pulls()))
	}
	before := len(w.Issue(fix.IssueNumber).Comments)
	w.Polls(1)
	if got := len(w.Issue(fix.IssueNumber).Comments); got != before {
		t.Fatalf("a second poll commented again: %d, then %d", before, got)
	}
}

// A revert of a red main gives way to the fix-forward card whose merge runs or
// ran, and its refusal names that card.
func TestARevertDoesNotMergeWhileTheFixForwardCardLanded(t *testing.T) {
	for _, c := range []struct {
		name    string
		fix     kernel.Task
		pause   bool
		refused bool
		source  string
	}{
		{"the fix merged", kernel.Task{Status: "merged", MergeCommit: mfC1}, true, true, ""},
		{"the fix is in its merge", kernel.Task{Status: "in-review", Gate: factoryd.GateMerge}, true, true, ""},
		{"the fix is still at work", kernel.Task{Status: "running"}, true, false, ""},
		{"the fix failed", kernel.Task{Status: "failed"}, true, false, ""},
		{"no pause names the revert", kernel.Task{Status: "merged", MergeCommit: mfC1}, false, false, ""},
		{"the card is no revert", kernel.Task{Status: "merged", MergeCommit: mfC1}, true, false, factoryd.SourceRoll},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := mfNewWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
			c.fix.Source = factoryd.SourceMainFix
			fix := w.Card(c.fix)
			revSource := cmp.Or(c.source, factoryd.SourceRevert)
			rev := w.Card(kernel.Task{Source: revSource, Status: "in-review", Gate: factoryd.GateMerge})
			head := w.F.Commit(mfRepo, "rev", "revert", map[string]string{"r.txt": "r"})
			pr := w.F.AddPull(mfRepo, mfRepo, "rev", "main", w.F.BotUser, "Revert")
			if _, err := w.S.DB().ExecContext(context.Background(), `UPDATE tasks SET pr_number = $2 WHERE id = $1`, rev.ID, pr.Number); err != nil {
				t.Fatal(err)
			}
			if c.pause {
				w.PauseOf(red, bad, time.Now().Add(-3*time.Hour), fix.ID, rev.ID)
			}
			var res factoryd.MergeResult
			err := w.Activity(w.Runner(), factoryd.ActivityMerge, &res, rev.ID, pr.Number, head, factoryd.AutoApprover, "", []string(nil))
			refused := err == nil && strings.Contains(res.Refusal, "fix-forward card #"+itoa(fix.IssueNumber)+" ("+fix.ID+") of main's red merged or merges: a red main gets one remedy at a time")
			if c.refused && !refused {
				t.Fatalf("merge %+v (%v), want the refusal naming the fix card", res, err)
			}
			if !c.refused && strings.Contains(res.Refusal, "remedy at a time") {
				t.Fatalf("merge %+v refused for the fix card", res)
			}
		})
	}
}
