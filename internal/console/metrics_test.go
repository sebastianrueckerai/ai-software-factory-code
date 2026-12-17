package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// metricsBodyKeys are the fields the metrics JSON has carried since the
// deck first shipped; the divide-and-conquer block adds to them, it
// never renames or drops one.
var metricsBodyKeys = []string{"repository", "from", "to", "deploys", "lead_time", "card_cycle", "throughput",
	"change_failure", "reverted_refiled", "time_to_restore", "spend", "per_card", "tokens_per_card", "model_spend", "served_by", "tool_spend", "tool_mix",
	"interventions", "escalations", "escalated_share", "cases_per_card", "cases_by_rung", "human_wait", "case_money", "human_blocked", "review_acceptance", "self_deploys", "diff_size",
	"chat_tool_work", "ci_duration", "session_time"}

// metricsWorld gives the code project one card done today, k1, with its
// ledger rows of today: big 1.20 and the tool web_search 0.30, the
// factory's only spend. It answers today, midnight UTC.
func metricsWorld(t *testing.T, r *rig) time.Time {
	now := time.Now().UTC()
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "k1", Kind: "agent", Status: "done", Track: policy.TrackDirect, Repository: "sf/code",
		IssueNumber: 31, Objective: "Ship k1.", CreatedAt: now.Add(-26 * time.Hour), FinishedAt: &now}})
	r.book(t, "k1", now, policy.KindModel, "big", 1.2, policy.Usage{PromptTokens: 1000, OutputTokens: 200})
	r.book(t, "k1", now, policy.KindTool, "web_search", 0.3, policy.Usage{})
	return now.Truncate(24 * time.Hour)
}

// The metrics JSON is the store's report of the project over the default
// window, the last 28 UTC days to today, every key carried.
func TestProjectMetricsJSON(t *testing.T) {
	r := newRig(t)
	today := metricsWorld(t, r)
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
	equal(t, "the window", []any{body["repository"], body["from"], body["to"]},
		[]any{"sf/code", today.AddDate(0, 0, -27).Format(time.RFC3339), today.Format(time.RFC3339)})
	report, err := r.pg.ProjectMetrics(context.Background(), "sf/code", today.AddDate(0, 0, -27), today)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	figure := func(key string) any { m, _ := body[key].(map[string]any); return m["value"] }
	equal(t, "spend and tools this week", []any{figure("spend"), figure("tool_spend")}, []any{1.5, 0.3})
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body\n%v\nwant the store's report\n%v", body, want)
	}
}

// The metrics and costs pages read the same ledger as the board: k1's
// 1.50 EUR of today is the board's month spend, the metrics page's spend
// this week (its 0.30 the tools'), and the costs page's today.
func TestMetricsAndCostsPagesReadTheBoardsLedger(t *testing.T) {
	r := newRig(t)
	metricsWorld(t, r)
	ck, _ := r.loggedIn(t)
	get := func(path string) string {
		t.Helper()
		rec := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	for path, want := range map[string][]string{
		"/": {`<a href="/costs"><span><b class="n">1.50</b> <span class="of">/ 50.00 EUR</span>`},
		"/projects/ai-software-factory-code/metrics": {`>spend / week</span><span class="mval">1.50 EUR</span>`,
			`>tools / week</span><span class="mval">0.30 EUR</span>`},
		"/costs": {`Today (UTC): <strong>1.50 EUR</strong>`},
	} {
		body := get(path)
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %s", path, w)
			}
		}
	}
}
