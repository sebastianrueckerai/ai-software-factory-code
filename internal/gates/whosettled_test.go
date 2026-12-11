package gates_test

import (
	"testing"
)

// The close check resolves the plan's criteria request by the person whose
// waiver settled the criteria; with the plan card closed it denies the ask
// instead and closes the plan as the card's.

// A plan card closed with promises still open holds production: the close
// check opens its hold case and tells the plan's issue once.
func TestTheCloseCheckHoldsAClosedCardWithOpenPromises(t *testing.T) {
	g := g4New(t)
	g.base("done", true)
	g.checks("failure")
	is := g.fj.AddIssue(repoFull, "sebastian", "the plan", "")
	exec(g.t, g.pg, `UPDATE tasks SET issue_number = $2 WHERE id = $1`, g4Plan, is.Number)
	g.settle(1)
	g.closePlan()
	g.pass()
	var holds int
	if err := queryRow(g.t, g.pg.DB(), `SELECT count(*) FROM cases WHERE task_id = $1 AND kind = 'plan_held'`, g4Plan).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	said := g.fj.Issue(repoFull, is.Number).Comments
	if holds != 1 || len(said) != 1 || said[0].Body == "" {
		t.Errorf("%d hold cases, %d comments; want the hold case and the issue told once", holds, len(said))
	}
	g.pass()
	if n := len(g.fj.Issue(repoFull, is.Number).Comments); n != 1 {
		t.Errorf("%d comments after the second pass, want the hold's alone", n)
	}
}
