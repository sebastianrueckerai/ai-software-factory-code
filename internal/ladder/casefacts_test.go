package ladder_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The kind's facts read the live state and ride with the case: the last
// session of the timeline, the checks on the head, the card's pull request,
// and the merge conflict on the head; a fact that cannot be read is named
// as such.
func TestTripFactsReadTheLiveState(t *testing.T) {
	w := newWorld(t)
	w.repo()
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the checks are red", "work")
	w.task("t-facts", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	head := w.fj.Commit(demoRepo, "card", "the card's work", map[string]string{"x.go": "package x\n"})
	pull := w.fj.AddPull(demoRepo, demoRepo, "card", "main", w.fj.BotUser, "the card")
	w.exec(`UPDATE tasks SET pr_number = $1 WHERE id = 't-facts'`, pull.Number)
	w.fj.AddStatus(demoRepo, head, "ci/check", "failure")
	tl := `{"step":"session_end","session":"s1","head":"` + head + `","outcome":"stopped"}` + "\n"
	if err := w.obj.Put(ctx, "sessions/t-facts/timeline.jsonl", []byte(tl)); err != nil {
		t.Fatal(err)
	}
	out := w.trip(factoryd.TripInput{TaskID: "t-facts", Reason: "the checks stopped the card", Head: head, Kind: factoryd.CaseGateStop})
	c := w.caseByID(out.CaseID)
	card, _, err := w.pg.Task(ctx, "t-facts")
	if err != nil {
		t.Fatal(err)
	}
	f, err := w.r.FactsAtCase(ctx, card, c)
	if err != nil {
		t.Fatal(err)
	}
	if f.Head != head || f.Checks != "red" {
		t.Fatalf("the facts read head %q checks %q, want the push's head and its red check", f.Head, f.Checks)
	}
	if f.PR != pull.Number || !f.PROpen {
		t.Fatalf("the facts read pull %d open %t, want #%d open", f.PR, f.PROpen, pull.Number)
	}
	if f.LastSession == nil {
		t.Fatalf("the facts read no last session, want the timeline's s1")
	}
	// the merge conflict on the head rides with the case
	w.obj.Put(ctx, "sessions/t-facts/timeline.jsonl", []byte(tl+
		`{"step":"merge_conflict","pr":`+strconv.Itoa(int(f.PR))+`,"commit":"`+head+`","refusal":"the branch conflicts with its base"}`+"\n"))
	out = w.trip(factoryd.TripInput{TaskID: "t-facts", Reason: "the cap stopped the card", Head: head, Kind: factoryd.CaseSessionCap})
	c = w.caseByID(out.CaseID)
	if got, _ := c.Facts["merge_conflict"].(string); !strings.Contains(got, "conflicts") {
		t.Fatalf("the case carries merge conflict %v, want the refusal named", c.Facts["merge_conflict"])
	}
}

// A fact that cannot be read is named as such: with the card's timeline
// unread, the facts name the read that failed, and rung 0 takes nothing.
func TestAFactThatCannotBeReadIsNamed(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	w.obj = unreadObjects{w.obj, "sessions/t-partial/timeline.jsonl"}
	w.r = w.build(w.pg, w.kube)
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the cap stopped the card", "work")
	w.task("t-partial", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	out := w.trip(factoryd.TripInput{TaskID: "t-partial", Reason: factoryd.CapReached, Kind: factoryd.CaseSessionCap})
	if out.Resolution != nil {
		t.Fatalf("the trip resolved %+v, want rung 0 to take nothing on the partial read", out.Resolution)
	}
	if c := w.caseByID(out.CaseID); c.Status != factoryd.CaseAtHuman {
		if c.Status != factoryd.CaseOpen || out.Rung != 2 {
			t.Fatalf("the case is %s at rung %d, want it handed up on the partial read", c.Status, out.Rung)
		}
		out = w.rung2Up("t-partial", out)
		if w.caseByID(out.CaseID).Status != factoryd.CaseAtHuman {
			t.Fatalf("the case is %s, want it at the human after rung 2", w.caseByID(out.CaseID).Status)
		}
	}
}
