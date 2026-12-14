package gates_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g3Mark is the mark the criteria gate files its runs under: the plan's revision and the
// states of its cards.
func g3Mark(r *rig) string {
	r.t.Helper()
	var marks []string
	for _, id := range []string{"card-foundation", "t-int"} {
		c, ok, err := r.pg.Task(r.t.Context(), id)
		if err != nil || !ok {
			r.t.Fatalf("card %s: %v %v", id, ok, err)
		}
		m := c.ID + ":" + c.Status
		if c.FinishedAt != nil {
			m += "@" + c.FinishedAt.UTC().Format(time.RFC3339Nano)
		}
		marks = append(marks, m)
	}
	slices.Sort(marks)
	return "rev 1 " + strings.Join(marks, " ")
}

// g3GateRan records a run of the criteria gate on integration card t-int that ended, as the
// plan's cards stand, so no pass runs the gate again.
func g3GateRan(r *rig) {
	r.t.Helper()
	g3Event(r, g3Plan, kernel.EventCriteriaGateRun, r.nowish(), map[string]any{"task": "t-int", "outcome": "ran", "attempt": 1, "commit": "h", "pr": 0, "cards": g3Mark(r)})
}

// g3Deny opens an approval of kind on the plan for spec and denies it.
func g3Deny(r *rig, kind, reason, spec string) {
	r.t.Helper()
	id, err := r.pg.OpenApproval(r.t.Context(), factoryd.ApprovalRequest{Kind: kind, TaskID: g3Plan, Project: repoFull, Spec: json.RawMessage(spec), Reason: reason})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.pg.DecideApproval(r.t.Context(), id, kind, "denied", "sebastian", "no"); err != nil {
		r.t.Fatal(err)
	}
}

func TestADeniedGapDoesNotAskAgainWhateverWordsItsReasonUsed(t *testing.T) {
	r := g3Setup(t, "done")
	g3Put(r, "t-int", "review", kernel.FactoryDecider,
		g3Verdict("c1", "review", "met", factoryd.CriterionTest),
		factoryd.CriterionVerdict{Criterion: "c2", Evidence: "read it", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "unmet", Evidence: "times out", Kind: factoryd.CriterionInvariant})
	g3Deny(r, factoryd.ApprovalCriteria, "criteria not met with the plan's cards done: c2, c3", `{"revision":0,"task":"t-int","criteria":["c2","c3"]}`)
	r.runner.CriteriaPass(t.Context())
	if pending := g3Pending(r); len(pending) != 0 {
		t.Fatalf("the denied gap asked again: %+v", pending)
	}
}

func TestADeniedRerunAskForCriteriaNeverJudgedDoesNotAskAgain(t *testing.T) {
	r := g3Setup(t, "done")
	g3GateRan(r)
	g3Put(r, "t-int", "gate", kernel.FactoryDecider, g3Verdict("c1", "gate", "met", factoryd.CriterionTest))
	g3Put(r, "t-int", "review", kernel.FactoryDecider, factoryd.CriterionVerdict{Criterion: "c2", Evidence: "read it", Kind: factoryd.CriterionHuman})
	g3Deny(r, factoryd.ApprovalCriteriaRerun, "criteria never judged: the criteria gate has not settled c3. The card's ceiling left no room for the gate", `{"task":"t-int","criteria":["c3","c2"]}`)
	r.runner.CriteriaPass(t.Context())
	if pending := g3Pending(r); len(pending) != 0 {
		t.Fatalf("the denied ask asked again: %+v", pending)
	}
}

func TestARerunAskWhoseCriteriaAllHaveRowsGivesWayToTheGapAskAndTheClosePlanClosesItAll(t *testing.T) {
	r := g3Setup(t, "done")
	g3GateRan(r)
	g3Put(r, "t-int", "review", kernel.FactoryDecider, factoryd.CriterionVerdict{Criterion: "c1", Verdict: "unmet", Evidence: "times out", Kind: factoryd.CriterionTest})
	r.runner.CriteriaPass(t.Context())
	first := g3Pending(r)
	if len(first) != 1 || first[0].Kind != factoryd.ApprovalCriteriaRerun {
		t.Fatalf("pending %+v, want the rerun ask", first)
	}
	g3Put(r, "t-int", "review", kernel.FactoryDecider,
		factoryd.CriterionVerdict{Criterion: "c2", Evidence: "read it", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "unmet", Evidence: "times out", Kind: factoryd.CriterionInvariant})
	r.runner.CriteriaPass(t.Context())
	again := g3Pending(r)
	if len(again) != 1 || again[0].Kind != factoryd.ApprovalCriteria || again[0].Reason != g3GapPrefix+"c1, c2, c3" {
		t.Fatalf("pending %+v, want the gap ask alone", again)
	}
	resolved, err := r.pg.ApprovalRequests(t.Context(), "approved")
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 || resolved[0].ID != first[0].ID || resolved[0].DecidedBy != kernel.FactoryDecider {
		t.Fatalf("approved %+v, want the rerun ask resolved by factoryd", resolved)
	}
	g3Put(r, "t-int", "approver", "sebastian",
		factoryd.CriterionVerdict{Criterion: "c1", Verdict: "waived", Kind: factoryd.CriterionTest},
		factoryd.CriterionVerdict{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "waived", Kind: factoryd.CriterionInvariant})
	r.runner.CriteriaPass(t.Context())
	if p := g3Pending(r); len(p) != 0 || g3Count(r, g3Plan, kernel.EventPlanClosed) != 1 {
		t.Fatalf("pending %+v, closes %d: want the plan closed and every ask resolved", p, g3Count(r, g3Plan, kernel.EventPlanClosed))
	}
	if !strings.Contains(g3Timeline(r, g3Plan), kernel.EventPlanClosed) {
		t.Error("the plan's timeline lacks plan_closed")
	}
}
