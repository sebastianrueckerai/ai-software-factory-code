//go:build intake_alerts

package intake_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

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

// alertsBody is SigNoz's webhook body of alerts.
func alertsBody(t *testing.T, alerts ...map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"version": "4", "status": "firing", "receiver": "factoryd", "alerts": alerts})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// One notification of the restart-window rule in the factory's namespace,
// posted to an intake wired without its Deployment reader, answers a plain
// 500 with a body over a real listener: no panic tears the connection down,
// the empty 500 SigNoz retried until factoryd's own 5xx share fired the rule.
func TestAnIntakeWithoutItsDeploymentReaderAnswersAPlain500(t *testing.T) {
	r := newAlertRig(t, "alerts")
	r.alerts.Kube = nil
	srv := httptest.NewServer(r.alerts)
	t.Cleanup(srv.Close)
	a, _ := alertsFiring("fp-repro-5xx", "5xx rate above 5 %", factoryNamespace, codeProject, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		"service.name", "factoryd")
	body := alertsBody(t, a)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/webhooks/signoz", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(hookUser, hookPassword)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("the delivery never got an answer: %v; the handler panicked and net/http dropped the connection", err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusInternalServerError || strings.TrimSpace(string(got)) == "" {
		t.Fatalf("status %d, body %q; want 500 with a body", res.StatusCode, got)
	}
	if rows := alertsRows(r); len(rows) != 0 {
		t.Fatalf("rows %+v, want none: the unwired intake cannot judge the rule", rows)
	}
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

// A failing comment after the row and issue exist, the fired-again one or
// the resolve's, is accepted with a 200; the next delivery or the sweep
// posts it once.
func TestAFailingCommentAfterTheRowIsAcceptedAndPostedOnce(t *testing.T) {
	t.Run("fired again", func(t *testing.T) {
		r := newAlertRig(t, "alerts")
		alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
		r.fj.FailTimes("POST /api/v1/repos/demo-app/demo-app/issues/1/comments", 8, http.StatusInternalServerError, `{"message":"blip"}`)
		for i := 1; i <= 8; i++ {
			if rr := r.postAlerts(sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", alertsNeverEnds)); rr.Code != http.StatusOK {
				t.Fatalf("redelivery %d: status %d, want 200: %s", i, rr.Code, rr.Body)
			}
		}
		if n, tasks, c := alertsAllIssues(r), len(alertsTasks(r)), alertsComments(r); n != 1 || tasks != 1 || len(c) != 0 {
			t.Fatalf("through the blip: %d issues, %d cards, comments %q; want 1, 1, none", n, tasks, c)
		}
		alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", alertsNeverEnds))
		if want := []string{"#1 The alert fired again at 2026-09-28T21:00:00Z.\n\n```\nvalue=14.29\n```"}; !slices.Equal(alertsComments(r), want) {
			t.Fatalf("comments %q, want %q once", alertsComments(r), want)
		}
		if got := alertsRow(r, "fp1").Detail["starts_at"]; got != "2026-09-28T21:00:00Z" {
			t.Fatalf("row's starts_at %v, want the new firing's", got)
		}
	})
	t.Run("resolved", func(t *testing.T) {
		r := newAlertRig(t, "alerts")
		alertsDeliver(r, sigAlert("firing", "fp2", "demo-staging", alertsFiredAt, alertsNeverEnds))
		r.fj.FailTimes("POST /api/v1/repos/demo-app/demo-app/issues/1/comments", 8, http.StatusInternalServerError, `{"message":"blip"}`)
		for i := 1; i <= 8; i++ {
			if rr := r.postAlerts(sigAlert("resolved", "fp2", "demo-staging", alertsFiredAt, alertsResolvedAt)); rr.Code != http.StatusOK {
				t.Fatalf("resolve redelivery %d: status %d, want 200: %s", i, rr.Code, rr.Body)
			}
		}
		if c := alertsComments(r); len(c) != 0 {
			t.Fatalf("through the blip: comments %q, want none", c)
		}
		alertsSweep(r, alertsResolvedAt)
		if want := []string{"#1 Resolved at " + alertsResolvedAt}; !slices.Equal(alertsComments(r), want) {
			t.Fatalf("comments %q, want %q once", alertsComments(r), want)
		}
		if alertsFires(alertsRow(r, "fp2")) {
			t.Fatal("the swept row still fires")
		}
	})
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

// The first sweep after a rollout resolves every stale row of a finished
// card, and only the issue of a card still running hears of it.
func TestTheSweepResolvesFinishedCardsQuietly(t *testing.T) {
	r := newAlertRig(t, "alerts")
	finished := map[string]string{"fp-done": "done", "fp-failed": "failed", "fp-closed": "closed"}
	for _, fp := range []string{"fp-done", "fp-failed", "fp-closed", "fp-running"} {
		alertsDeliver(r, sigAlert("firing", fp, "demo-staging", alertsFiredAt, alertsNeverEnds))
	}
	for _, row := range alertsRows(r) {
		if status, ok := finished[row.Fingerprint]; ok {
			alertsEnd(r, row.TaskID, status, alertsAt("2026-09-28T20:30:00Z"))
		}
	}
	alertsSweep(r, "2026-09-28T21:00:00Z")
	if want := []string{"#4 Resolved at 2026-09-28T21:00:00Z"}; !slices.Equal(alertsComments(r), want) {
		t.Fatalf("comments %q, want only the running card's %q", alertsComments(r), want)
	}
	for _, row := range alertsRows(r) {
		if alertsFires(row) {
			t.Errorf("row %s still fires", row.Fingerprint)
		}
	}
}
