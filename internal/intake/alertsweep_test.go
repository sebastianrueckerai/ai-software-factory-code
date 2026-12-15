package intake_test

import (
	"net/http"
	"slices"
	"testing"
)

// A filing that fails after its alerts row was written is accepted with a
// 200 through every redelivery, since a 5xx makes SigNoz redeliver and
// storm; the sweep finishes the filing under the row's card id.
func TestAFilingThatFailsAfterItsRowIsAcceptedAndTheSweepFinishesIt(t *testing.T) {
	r := newAlertRig(t, "alerts")
	heal := alertsFailCards(r, 8)
	for i := 1; i <= 8; i++ {
		if rr := r.postAlerts(sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds)); rr.Code != http.StatusOK {
			t.Fatalf("redelivery %d: status %d, want 200: %s", i, rr.Code, rr.Body)
		}
	}
	rows := alertsRows(r)
	if len(rows) != 1 || rows[0].TaskID == "" || rows[0].Detail["issue"] != nil || len(alertsTasks(r)) != 0 {
		t.Fatalf("after the failing redeliveries: rows %+v, %d cards; want one row holding its card id, unfiled, no card", rows, len(alertsTasks(r)))
	}
	heal()
	_, listed := alertsFiring("fp1", "5xx rate above 5 %", "demo-staging", "demo-app", alertsFiredAt)
	r.signoz.SetAlerts(listed)
	alertsSweep(r, "2026-10-16T16:06:00Z")
	rows = alertsRows(r)
	tasks := alertsTasks(r)
	if len(rows) != 1 || len(tasks) != 1 || tasks[0].ID != rows[0].TaskID {
		t.Fatalf("after the sweep: rows %+v, cards %+v; want the one row's card", rows, tasks)
	}
	if tasks[0].IssueNumber != 9 || rows[0].Detail["issue"] != float64(9) {
		t.Fatalf("card's issue %d, row's %v; want 9 (issues 1-8 are the failed deliveries')", tasks[0].IssueNumber, rows[0].Detail["issue"])
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{tasks[0].ID}) {
		t.Fatalf("started %v, want [%s]", got, tasks[0].ID)
	}
}
