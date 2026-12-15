package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

// TestDivideConquerMetricsContract pins the additive divide-and-conquer block: the asked window's
// dates reach the figures port, every field the JSON carried survives, the page keeps its shape,
// and the block keeps unknown, undefined and zero apart.
func TestDivideConquerMetricsContract(t *testing.T) {
	r := newRig(t)
	report := metricsFiguresReport()
	report.DivideConquer = metrics.DivideConquer{
		CoveredFrom: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC),
		// a target panel's measured zero carries has=true
		GateAboveBound:     metrics.Figure{Value: 0, Has: true, PrevHas: true},
		ReviewsNotReviewed: metrics.Figure{Value: 1, Has: true},
		// the review panel's evidence: the denominator the count above
		// stands over and the hole no usable evidence covers
		ReviewEvidence: metrics.ReviewEvidence{
			Answers: metrics.Figure{Value: 3, Has: true},
			Unknown: metrics.Figure{Value: 1, Has: true},
		},
		SessionsPerCard: metrics.Figure{Value: 1.2, Has: true},
		SessionEnds: []metrics.NamedCount{
			{Name: "pushed", Count: 18},
			{Name: "wall_clock", Count: 2},
		},
		// no merged line in the window: undefined, never zero
		EurPerMergedLine: metrics.Figure{},
		FixedEurPerCard:  metrics.Intercept{EUR: 2.1, Available: true, Cards: 3},
		Cuts:             metrics.Figure{Value: 3, Has: true},
		CutGroupsClosed:  metrics.Figure{Value: 2, Has: true},
		GroupOpenHours:   metrics.Figure{Value: 96.5, Has: true},
		HoldWaitHours:    metrics.Figure{Value: 7.25, Has: true},
		PlansByRounds:    []metrics.NamedCount{{Name: "1", Count: 6}, {Name: "2", Count: 2}},
		CardsFirstRound:  metrics.Figure{Value: 5.5, Has: true},
		CardsLaterRounds: metrics.Figure{Value: 2, Has: true},
		ReplansByOrigin:  []metrics.NamedCount{{Name: "person", Count: 1}, {Name: "round", Count: 3}},
	}
	r.figures.report = report
	ck, _ := r.loggedIn(t)
	// the window lies inside the block's coverage, so the values the
	// fixture pins are measured ones
	rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics?format=json&from=2026-10-29&to=2026-10-30", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET metrics = %d: %s", rec.Code, rec.Body)
	}
	if last := r.figures.asked[len(r.figures.asked)-1]; last != "sf/code 2026-10-29T00:00:00Z 2026-10-30T00:00:00Z" {
		t.Fatalf("asked = %q, want the covered window's dates", last)
	}
	body := rec.Body.Bytes()
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range metricsBodyKeys {
		if _, ok := raw[key]; !ok {
			t.Errorf("body lacks %s", key)
		}
	}
	dc, ok := raw["divide_conquer"].(map[string]any)
	if !ok {
		t.Fatalf("divide_conquer = %v", raw["divide_conquer"])
	}
	for _, key := range []string{"covered_from", "gate_above_bound", "sessions_per_card", "session_ends",
		"eur_per_merged_line", "fixed_eur_per_card", "cuts", "cut_groups_closed", "group_open_hours",
		"hold_wait_hours", "reviews_not_reviewed", "review_evidence", "plans_by_rounds", "cards_first_round",
		"cards_later_rounds", "replans_by_origin"} {
		if _, ok := dc[key]; !ok {
			t.Errorf("divide_conquer lacks %s", key)
		}
	}
	// covered: the block names the moment its facts start
	if got := dc["covered_from"]; got != "2026-10-29T00:00:00Z" {
		t.Errorf("covered_from = %v, want 2026-10-29T00:00:00Z", got)
	}
	// zero: a target's none is a measured zero, not a dash
	gate := dc["gate_above_bound"].(map[string]any)
	if gate["value"] != float64(0) || gate["has"] != true {
		t.Errorf("gate_above_bound = %v, want a measured zero", gate)
	}
	// evidence: the review count's denominator and its hole survive the
	// boundary apart — the answers a fact even at zero, the unknown rows
	// never an inferred success
	ev := dc["review_evidence"].(map[string]any)
	if answers := ev["answers"].(map[string]any); answers["value"] != float64(3) || answers["has"] != true {
		t.Errorf("review_evidence answers = %v, want the measured denominator 3", answers)
	}
	if holes := ev["unknown"].(map[string]any); holes["value"] != float64(1) || holes["has"] != true {
		t.Errorf("review_evidence unknown = %v, want the named hole", holes)
	}
	// undefined: no merged line and an unfit intercept read absent,
	// never zero
	eur := dc["eur_per_merged_line"].(map[string]any)
	if eur["has"] != false || eur["value"] != float64(0) {
		t.Errorf("eur_per_merged_line = %v, want undefined", eur)
	}
	fixed := dc["fixed_eur_per_card"].(map[string]any)
	if fixed["eur"] != float64(2.1) || fixed["available"] != true || fixed["cards"] != float64(3) {
		t.Errorf("fixed_eur_per_card = %v", fixed)
	}
	// hours stay hours, fraction and all, and the typed distributions
	// keep their names
	if hours := dc["group_open_hours"].(map[string]any)["value"]; hours != float64(96.5) {
		t.Errorf("group_open_hours = %v, want 96.5", hours)
	}
	if first := dc["session_ends"].([]any)[0].(map[string]any); first["name"] != "pushed" || first["count"] != float64(18) {
		t.Errorf("session_ends[0] = %v", first)
	}
	if o := dc["replans_by_origin"].([]any)[1].(map[string]any); o["name"] != "round" || o["count"] != float64(3) {
		t.Errorf("replans_by_origin[1] = %v", o)
	}
	// the block and the deck's fields survive the round trip whole
	var back metrics.MetricsReport
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if !reflect.DeepEqual(back.DivideConquer, report.DivideConquer) {
		t.Fatalf("divide block lost shape: %+v", back.DivideConquer)
	}
	if back.Repository != report.Repository || back.Deploys != report.Deploys || back.LeadTime != report.LeadTime {
		t.Errorf("existing fields changed: %+v", back)
	}
	// the page renders with the block in the report: the deck's sections
	// and rows stand, the additive block disturbs none of them (the
	// block's own panels are the console-metric-panels card's)
	page := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics", nil), ck)
	if page.Code != http.StatusOK {
		t.Fatalf("GET metrics page = %d: %s", page.Code, page.Body)
	}
	for _, want := range []string{`class="page page-metrics"`, "Delivery", "Stability", "Cost", "Autonomy",
		"deploys / week", "lead time, push to live", `class="mname" title="`} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// unknown: before coverage the block names no moment — the zero time,
	// a date no panel can mistake for coverage it has
	r.figures.report.DivideConquer = metrics.DivideConquer{}
	rec = r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics?format=json", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET metrics pre-coverage = %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode pre-coverage: %v", err)
	}
	if dc2, ok := raw["divide_conquer"].(map[string]any); !ok || dc2["covered_from"] != "0001-01-01T00:00:00Z" {
		t.Errorf("pre-coverage covered_from = %v, want the zero time", raw["divide_conquer"])
	}
}

// A figures read that fails answers 500: the page and the JSON share
// the one refusal.
func TestProjectMetricsAnswers500WhenTheFiguresRefuse(t *testing.T) {
	r := newRig(t)
	r.figures.fail = errors.New("figures down")
	ck, _ := r.loggedIn(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics", nil), ck)
	if rec.Code != http.StatusInternalServerError || strings.TrimSpace(rec.Body.String()) != "cannot read the figures" {
		t.Fatalf("metrics = %d: %s", rec.Code, rec.Body)
	}
}

func TestProjectMetricsAnswers403ForNonWriter(t *testing.T) {
	r := newRig(t)
	r.repoWriters["sf/code"] = []string{"someone-else"}
	r.forgetWriters()
	ck, _ := r.loggedIn(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics?format=json", nil), ck)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-writer = %d, want 403", rec.Code)
	}
}

// TestProjectMetricsPage pins the page's structure: the deck's five
// sections and 22 row names, the window control, the measure, the open
// page's word, and one figure rendered from the report.
func TestProjectMetricsPage(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET metrics page = %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	// every row's name carries its one-sentence explanation as a tooltip:
	// the deck's 22 rows and the divide section's twelve panel rows (the
	// panels' named detail rows carry no tooltip of their own)
	if n := strings.Count(body, `class="mname" title="`); n != 37 {
		t.Fatalf("%d row names carry a title, want 37", n)
	}
	wants := []string{
		`class="page page-metrics"`,
		"Delivery", "Stability", "Cost", "Autonomy", "The factory itself",
		"deploys / week", "lead time, push to live", "card cycle", "throughput",
		"change failure", "reverted · refiled", "time to restore",
		"spend / week", "per card, median", "tokens / card", "spend by model", "served by", "tools / week", "tool mix",
		"interventions / card", "escalations", "cases", "human-blocked", "review acceptance",
		"self-deploys / week", "diff size, median", "chat tool work", "check share", "command share", "session time",
		"How the project runs its work, over the window and against the one before.",
		`aria-pressed="true">28 days`,
		`>Metrics</a>`,
		`<span class="mval">2</span>`, // the report's deploys value renders
		`class="mval">—`,              // an absent median reads as a dash
		`viewBox="0 0 240 30"`,
	}
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, word := range []string{"7 days", "28 days", "90 days"} {
		if !strings.Contains(body, ">"+word) {
			t.Errorf("page lacks window word %q", word)
		}
	}
	// a figure with a previous window carries its move; one without shows
	// none — there is nothing to move against
	for _, line := range strings.Split(body, "\n") {
		switch {
		case strings.Contains(line, ">deploys / week<"):
			if !strings.Contains(line, "mmove") {
				t.Errorf("deploys row lacks its move: %s", line)
			}
		case strings.Contains(line, ">lead time, push to live<"):
			if strings.Contains(line, "mmove") {
				t.Errorf("lead time row shows a move without a previous window: %s", line)
			}
		}
	}
	if strings.Contains(body, `aria-pressed="true">7 days`) || strings.Contains(body, `aria-pressed="true">90 days`) {
		t.Error("an inactive window word carries aria-pressed=true")
	}
	today := time.Now().UTC()
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	want7 := fmt.Sprintf(`href="/projects/ai-software-factory-code/metrics?from=%s&amp;to=%s"`,
		today.AddDate(0, 0, -6).Format("2006-01-02"), today.Format("2006-01-02"))
	if !strings.Contains(body, want7) {
		t.Errorf("page lacks the 7-day link %q", want7)
	}
}
