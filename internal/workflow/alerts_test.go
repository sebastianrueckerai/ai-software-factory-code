package workflow_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The card's end judges its alerts: an unjudged alert closes with the card
// as factoryd's, a human-judged one stays, a Signoz alert is judged noise,
// another card's alert is not touched, and the end is idempotent.
func TestFinishClosesEveryOpenAlertOfTheCardAndKeepsTheJudgedOnes(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) {
		task.Status = "in-review"
		task.Source = factoryd.SourceAlert
	})
	ctx := context.Background()
	if _, err := g.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertInfoRequest, Source: "agent", TaskID: cardID}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertInfoRequest, Source: "agent", TaskID: cardID, Verdict: factoryd.VerdictReal, ResolvedBy: "sebastian"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertGateBound, Source: "WaitChecks", TaskID: cardID, BoundS: 600}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "5xx", TaskID: cardID, Fingerprint: "fp1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertGateBound, Source: "WaitChecks", TaskID: "t2", BoundS: 600}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.runActErr(factoryd.ActivityFinish, cardID, "failed", factoryd.ReasonIssueClosed+" by a human"); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if _, err := g.runActErr(factoryd.ActivityFinish, cardID, "failed", factoryd.ReasonIssueClosed+" by a human"); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	rows, err := g.pg.DB().QueryContext(ctx, `SELECT task_id, kind, COALESCE(verdict, ''), COALESCE(resolved_by, '') FROM alerts WHERE task_id = $1 OR task_id = 't2' ORDER BY task_id, kind, verdict`, cardID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var taskID, kind, verdict, by string
		if err := rows.Scan(&taskID, &kind, &verdict, &by); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %q %q", taskID, kind, verdict, by))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`t1900 alert "noise" "factoryd"`,
		`t1900 gate_bound "unjudged" "factoryd"`,
		`t1900 info_request "real" "sebastian"`,
		`t1900 info_request "unjudged" "factoryd"`,
		`t2 gate_bound "" ""`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("alerts =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
