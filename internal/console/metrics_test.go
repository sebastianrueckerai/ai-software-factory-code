package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// fakeFigures is the metrics seam: it answers the report it was seeded
// with and records the windows it was asked for.
type fakeFigures struct {
	report metrics.MetricsReport
	asked  []string // "repository from to" per ProjectMetrics
	fail   error
}

func (f *fakeFigures) ProjectMetrics(_ context.Context, repository string, from, to time.Time) (metrics.MetricsReport, error) {
	f.asked = append(f.asked, repository+" "+from.Format(time.RFC3339)+" "+to.Format(time.RFC3339))
	if f.fail != nil {
		return metrics.MetricsReport{}, f.fail
	}
	return f.report, nil
}

// SetMetrics answers the figures the lab's scene seeds.
func (f *fakeFigures) SetMetrics(m metrics.MetricsReport) { f.report = m }

// metricsFiguresReport is one report the seam answers whole: every figure
// carries a value that survives the JSON round trip.
func metricsFiguresReport() metrics.MetricsReport {
	return metrics.MetricsReport{
		Repository: "sf/code",
		From:       time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC),
		To:         time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC),
		Deploys:    metrics.Figure{Value: 2, Prev: 2, Has: true, PrevHas: true, Weeks: [7]float64{1, 0, 0, 1, 1, 0, 2}},
		LeadTime:   metrics.Figure{Value: 3570000, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 3570000}},
	}
}

// metricsBodyKeys are the fields the metrics JSON has carried since the
// deck first shipped; the divide-and-conquer block adds to them, it
// never renames or drops one.
var metricsBodyKeys = []string{"repository", "from", "to", "deploys", "lead_time", "card_cycle", "throughput",
	"change_failure", "reverted_refiled", "time_to_restore", "spend", "per_card", "tokens_per_card", "model_spend", "served_by", "tool_spend", "tool_mix",
	"interventions", "escalations", "escalated_share", "cases_per_card", "cases_by_rung", "human_wait", "case_money", "human_blocked", "review_acceptance", "self_deploys", "diff_size",
	"chat_tool_work", "ci_duration", "session_time"}

func TestProjectMetricsJSON(t *testing.T) {
	r := newRig(t)
	r.figures.report = metricsFiguresReport()
	ck, _ := r.loggedIn(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics?format=json", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET metrics = %d: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range metricsBodyKeys {
		if _, ok := body[key]; !ok {
			t.Errorf("body lacks %s", key)
		}
	}
	if body["repository"] != "sf/code" {
		t.Errorf("repository = %v", body["repository"])
	}
	deploys, ok := body["deploys"].(map[string]any)
	if !ok {
		t.Fatalf("deploys = %v", body["deploys"])
	}
	if v, ok := deploys["value"].(float64); !ok || v != 2 {
		t.Errorf("deploys.value = %v", deploys["value"])
	}
	weeks, ok := deploys["weeks"].([]any)
	if !ok || len(weeks) != 7 || weeks[6] != float64(2) {
		t.Errorf("deploys.weeks = %v", deploys["weeks"])
	}
	today := time.Now().UTC()
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	wantAsk := "sf/code " + today.AddDate(0, 0, -27).Format(time.RFC3339) + " " + today.Format(time.RFC3339)
	if len(r.figures.asked) != 1 || r.figures.asked[0] != wantAsk {
		t.Fatalf("asked = %v, want %q", r.figures.asked, wantAsk)
	}
}
