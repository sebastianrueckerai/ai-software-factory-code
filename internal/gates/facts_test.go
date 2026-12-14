package gates_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The merge decision records its fact: one gate_head row per card and head
// with the reading it judged, keeping the first on a retry, so the panel
// that answers "how many cards crossed their bound" reads what the gates
// really read.
func TestTheMergeDecisionRecordsItsFactOncePerHead(t *testing.T) {
	r := newRig(t, nil)
	ctx := r.t.Context()
	gates := func(bound int, version int64) factoryd.GateResults {
		return factoryd.GateResults{Policy: factoryd.PolicyGate{Bound: bound, PolicyVersion: version, Files: 3, Insertions: 40, Deletions: 10}}
	}
	in := factoryd.ApprovalInput{PR: factoryd.PullRequest{Number: r.pr}, Commit: r.head}
	facts := func() []kernel.Event {
		t.Helper()
		rows, err := r.pg.TaskEventsOfKind(ctx, r.task, factoryd.EventGateHead, 10)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	if _, err := r.activity(ctx, factoryd.ActivityAutoMergeNote, r.task, int64(r.pr), r.head, gates(300, 7), factoryd.Review{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.activity(ctx, factoryd.ActivityRequestApproval, r.task, in); err != nil {
		t.Fatal(err)
	}
	if _, err := r.activity(ctx, factoryd.ActivityAutoMergeNote, r.task, int64(r.pr), r.head, gates(2000, 8), factoryd.Review{}); err != nil {
		t.Fatal(err)
	}
	rows := facts()
	if len(rows) != 1 {
		t.Fatalf("%d gate_head rows, want one: the retried head keeps its first reading", len(rows))
	}
	d := rows[0].Detail
	if d["head"] != r.head || intOf(d["bound"]) != 300 || intOf(d["policy_version"]) != 7 || intOf(d["insertions"]) != 40 || intOf(d["deletions"]) != 10 || intOf(d["files"]) != 3 {
		t.Fatalf("fact = %v, want the reading the gates judged: bound 300, policy 7, 3 files, 40 added, 10 removed", d)
	}

	// a new head reads again, under the policy version that judged it
	if _, err := r.activity(ctx, factoryd.ActivityAutoMergeNote, r.task, int64(r.pr), "h2", gates(2000, 8), factoryd.Review{}); err != nil {
		t.Fatal(err)
	}
	rows = facts()
	if len(rows) != 2 {
		t.Fatalf("%d gate_head rows, want two: the head again is a new reading", len(rows))
	}
}

// intOf reads a detail field as the whole number the JSON carries.
func intOf(v any) int {
	n, _ := v.(float64)
	return int(n)
}
