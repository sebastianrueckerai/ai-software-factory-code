package gates_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const g4Note = "the cards moved to the rebuild"

// A person's close of a done plan waives every open criterion with the note,
// leaves the criteria that stand met alone, and is an approver's act that
// needs a note of at most MaxWaiverNote bytes.

// The words of a close read plainly whatever the note ends with.

// The close of a done plan waives its open criteria and records plan_closed
// in one write, so a later pass changes nothing. The plan's pending criteria
// ask ends with it.
func TestACloseRecordsThePlanClosedRowWithItsWaivers(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("failure")
	g.settle(1)
	p := g.pending()
	if len(p) != 1 {
		t.Fatalf("pending %+v, want the gap ask before the close", p)
	}
	n, _, _, err := g.runner.CloseHeldPlan(t.Context(), g4Plan, "sebastian", g4Note, true)
	if err != nil || n != 2 {
		t.Fatalf("CloseHeldPlan = %d, %v; want 2", n, err)
	}
	if p := g.pending(); len(p) != 0 {
		t.Errorf("pending asks after the close: %+v, want none", p)
	}
	rows, _ := g.pg.CriteriaVerdicts(t.Context(), "t-int")
	waived := 0
	for _, row := range rows {
		if row.Verdict == "waived" && row.Evidence == g4Note {
			waived++
		}
	}
	if waived != 2 {
		t.Errorf("%d waived rows, want 2 carrying the note", waived)
	}
	closes, err := g.pg.DB().QueryContext(t.Context(), `SELECT actor, detail->>'criteria', detail->>'waived', detail->>'words' FROM events
		WHERE task_id = $1 AND kind = $2`, g4Plan, factoryd.EventPlanClosed)
	if err != nil {
		t.Fatal(err)
	}
	defer closes.Close()
	var actor string
	var criteria, waivedOnRow string
	var words string
	for closes.Next() {
		if err := closes.Scan(&actor, &criteria, &waivedOnRow, &words); err != nil {
			t.Fatal(err)
		}
	}
	if actor != "sebastian" || criteria != "2" || waivedOnRow != "2" || words != "closed by sebastian: "+g4Note+"; its merged cards stay on main" {
		t.Errorf("plan_closed row %s %s %s %q; want sebastian, 2, 2 and the words", actor, criteria, waivedOnRow, words)
	}
	g.settle(2)
	if g.closed() != 1 || len(g.pending()) != 0 {
		t.Errorf("after the passes: closes %d, pending %+v; want the one close and no ask", g.closed(), g.pending())
	}
}

// A plan between rounds with criteria that has filed no integration card has
// no rows to waive: its close needs neither approver nor note.
func TestAPlanBetweenRoundsClosesWithoutAnApproverOrANote(t *testing.T) {
	g := g4New(t)
	g.card("card-foundation", "foundation", "done", g4At(9, 0))
	g.merged("card-foundation", "h1", g4At(9, 0))
	p := g4Criteria()
	p.Outline = []string{"the rest"}
	g.filePlan(p)
	n, words, _, err := g.runner.CloseHeldPlan(t.Context(), g4Plan, "mallory", "", false)
	if err != nil || n != 0 || words != "closed by mallory; its merged cards stay on main" || g.closed() != 1 {
		t.Fatalf("CloseHeldPlan = %d, %q, %v, closes %d; want 0, the words, no error, 1", n, words, err, g.closed())
	}
}

// A close whose issue could not close is finished by the pass: the issue
// hears the recorded words once, closes, and the card ends closed.
func TestThePassFinishesAPlanClose(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("failure")
	is := g.fj.AddIssue(repoFull, "sebastian", "the plan", "")
	exec(g.t, g.pg, `UPDATE tasks SET issue_number = $2 WHERE id = $1`, g4Plan, is.Number)
	g.settle(1)
	if _, _, _, err := g.runner.CloseHeldPlan(t.Context(), g4Plan, "sebastian", g4Note, true); err != nil {
		t.Fatal(err)
	}
	words := "closed by sebastian: " + g4Note + "; its merged cards stay on main"
	exec(g.t, g.pg, `UPDATE events SET at = now() - interval '2 minutes' WHERE task_id = $1 AND kind = $2`, g4Plan, factoryd.EventPlanClosed)
	for pass := 1; pass <= 2; pass++ {
		g.pass()
		var said []string
		for _, c := range g.fj.Issue(repoFull, is.Number).Comments {
			said = append(said, c.Body)
		}
		task, _, err := g.pg.Task(t.Context(), g4Plan)
		if err != nil {
			t.Fatal(err)
		}
		state := g.fj.Issue(repoFull, is.Number).State
		if !slices.Equal(said, []string{words}) || task.Status != "closed" || state != "closed" {
			t.Fatalf("pass %d: comments %q, status %q, issue %q; want the words once, closed, closed", pass, said, task.Status, state)
		}
	}
}
