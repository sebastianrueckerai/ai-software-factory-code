package intake_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

// alertsFires reports whether row still fires: no resolve recorded at or
// after its start.
func alertsFires(row factoryd.Alert) bool {
	start, _ := row.Detail["starts_at"].(string)
	resolved, _ := row.Detail["resolved_at"].(string)
	return start != "" && resolved < start
}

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

// The sweep resolves a firing row whose fingerprint SigNoz no longer lists
// active, once and with the comment on its issue. Listed, resolved and Flux
// rows stay, and a list without fingerprints resolves nothing.
func TestTheSweepResolvesWhatSigNozNoLongerLists(t *testing.T) {
	r := newAlertRig(t, "alerts")
	ctx := context.Background()
	for _, fp := range []string{"fp-live", "fp-lost", "fp-silenced", "fp-done"} {
		alertsDeliver(r, sigAlert("firing", fp, "demo-staging", alertsFiredAt, alertsNeverEnds))
	}
	alertsDeliver(r, sigAlert("resolved", "fp-done", "demo-staging", alertsFiredAt, alertsResolvedAt))
	for _, row := range []factoryd.Alert{
		{Kind: factoryd.AlertSigNoz, Source: "Kustomization not Ready", Fingerprint: "flux/demo-staging/demo-app",
			Detail: map[string]any{"namespace": "demo-staging", "starts_at": alertsFiredAt}},
		{Kind: factoryd.AlertSigNoz, Source: "5xx rate above 5 %", TaskID: "t-gone", Fingerprint: "fp-gone",
			Detail: map[string]any{"namespace": "stray", "starts_at": alertsFiredAt}},
	} {
		if _, err := r.pg.InsertAlert(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	sweptAt := alertsAt("2026-09-28T21:00:00Z")

	r.signoz.SetAlerts(signoztest.Alert{Labels: map[string]string{"alertname": "5xx rate above 5 %"}, StartsAt: alertsAt(alertsFiredAt)})
	if err := r.alerts.SweepSigNoz(ctx, sweptAt); err == nil || !strings.Contains(err.Error(), "without a fingerprint") {
		t.Fatalf("a list without fingerprints: %v, want its refusal", err)
	}
	if want := []string{"#4 Resolved at " + alertsResolvedAt}; !slices.Equal(alertsComments(r), want) {
		t.Fatalf("a list without fingerprints resolved rows: comments %q", alertsComments(r))
	}

	r.signoz.SetAlerts(
		signoztest.Alert{Labels: map[string]string{"alertname": "5xx rate above 5 %"}, StartsAt: alertsAt(alertsFiredAt), Fingerprint: "fp-live"},
		signoztest.Alert{Labels: map[string]string{"alertname": "5xx rate above 5 %"}, StartsAt: alertsAt(alertsFiredAt), Fingerprint: "fp-silenced", State: "suppressed"})
	for range 2 {
		if err := r.alerts.SweepSigNoz(ctx, sweptAt); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"#4 Resolved at " + alertsResolvedAt, "#2 Resolved at 2026-09-28T21:00:00Z", "#3 Resolved at 2026-09-28T21:00:00Z"}
	if !slices.Equal(alertsComments(r), want) {
		t.Fatalf("comments %q, want %q", alertsComments(r), want)
	}
	for _, row := range alertsRows(r) {
		if wantFiring := row.Fingerprint == "fp-live" || row.Fingerprint == "flux/demo-staging/demo-app"; alertsFires(row) != wantFiring {
			t.Errorf("row %s firing %v, want %v", row.Fingerprint, alertsFires(row), wantFiring)
		}
	}
}
