package roll_test

import (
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
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-mfBound-time.Minute), fix.ID, "")
	w.Polls(1)
	p, _ := w.Pause()
	if p.RevertTask == "" {
		t.Fatalf("pause %+v, want its revert card", p)
	}
	rev := w.Task(p.RevertTask)
	if rev.Source != kernel.SourceRevert || rev.Track != "direct" || rev.Process != "" || rev.PRNumber == 0 || rev.Status != "queued" {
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
		{"a human card of a re-run", kernel.Task{Source: kernel.SourceRerun, Kind: "human", Track: "", Status: "waiting-human"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := mfNewWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
			if c.fix.Source == "" {
				c.fix.Source = kernel.SourceMainFix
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

func TestARevertThatConflictsFilesNothing(t *testing.T) {
	w := mfNewWorld(t)
	w.Write("x.txt", "1\n")
	bad := w.Write("x.txt", "2\n")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	w.Write("x.txt", "3\n")
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "running"})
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
