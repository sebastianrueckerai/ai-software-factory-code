package gates_test

import (
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Met rows a delta card wrote at its own unmerged pull request's head judge no head on main. The
// card's end makes the gate run on main again, which withdraws them and keeps the gap ask open.

// A plan whose integration card closed closes once a delta card that reached main has its gate
// rows meeting every criterion. A delta card with nothing merged queues the gate on main, and a
// dropped merged card withdraws the ask.
func TestAPlanClosesOnADeltaCardTheGateMet(t *testing.T) {
	for _, c := range []struct {
		name, key, status, merge string
		closes, pending, runs    int
	}{
		{"delta done, its pull request merged", g4Delta, "done", "d1", 1, 0, 0},
		{"delta merged", g4Delta, "merged", "", 1, 0, 0},
		{"delta done with nothing merged", g4Delta, "done", "", 0, 1, 1},
		{"dropped card merged", "dropped", "merged", "", 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := g4New(t)
			g.base("closed", false)
			g.card("t-extra", c.key, c.status, g4At(11, 0))
			if c.status == "merged" || c.merge != "" {
				g.merged("t-extra", "hx", g4At(11, 0))
			}
			g.rows("t-int", "met", "met")
			g.mainChecks("failure")
			if _, err := g.pg.OpenApproval(t.Context(), factoryd.ApprovalRequest{Kind: factoryd.ApprovalCriteriaRerun, TaskID: g4Plan, Project: repoFull, Spec: json.RawMessage(`{}`), Reason: "never judged"}); err != nil {
				t.Fatal(err)
			}
			g.pass()
			approved, _ := g.pg.ApprovalRequests(t.Context(), "approved")
			if p := g.pending(); g.closed() != c.closes || len(p) != c.pending || c.closes == 1 && (len(approved) != 1 || approved[0].Kind != factoryd.ApprovalCriteriaRerun) {
				t.Fatalf("closes %d, pending %+v, approved %+v; want %d closes, %d pending and, closed, the rerun request approved", g.closed(), p, approved, c.closes, c.pending)
			}
			g.gatePass()
			if got := len(g.ran()); got != c.runs {
				t.Fatalf("gate runs %d, want %d", got, c.runs)
			}
		})
	}
}
