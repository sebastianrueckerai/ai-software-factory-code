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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// metricsBodyKeys are the fields the metrics JSON has carried since the
// deck first shipped; the divide-and-conquer block adds to them, it
// never renames or drops one.
var metricsBodyKeys = []string{"repository", "from", "to", "deploys", "lead_time", "card_cycle", "throughput",
	"change_failure", "reverted_refiled", "time_to_restore", "spend", "per_card", "tokens_per_card", "model_spend", "served_by", "tool_spend", "tool_mix",
	"interventions", "escalations", "escalated_share", "cases_per_card", "cases_by_rung", "human_wait", "case_money", "human_blocked", "review_acceptance", "self_deploys", "diff_size",
	"chat_tool_work", "ci_duration", "session_time", "code"}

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

// The Code section lists each number's top entries, a long path by its end, and shows — where the
// project has no stored change.
func TestMetricsPageShowsTheCodeSection(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	page := func(report metrics.MetricsReport) string {
		t.Helper()
		r.c.cfg.Figures = labFigures(report)
		rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics", nil), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET metrics = %d: %s", rec.Code, rec.Body)
		}
		body := rec.Body.String()
		return body[strings.Index(body, `id="m-code"`):]
	}
	got := page(labMetricsReport(time.Now().UTC()))
	for _, want := range []string{
		`>Churn</span>`, `title="Churn in the window times the file's complexity, or its length in lines where no complexity is measured. A file that no longer exists drops out.">Hotspots</span>`,
		`<span title="internal/factoryd/workflow_activities.go">internal/factoryd/workflow_activities.go</span><span class="mshare">1840 lines</span>`,
		`<span title="internal/console/templates/partials/board_card_drawer_details.html">…/partials/board_card_drawer_details.html</span>`, `<span class="mshare">9.2 M</span>`, `…/factoryd/runner.go · …/console/board.go</span><span class="mshare">82 % · 14 commits</span>`,
		`>Alerts and reverts / 100 cards</span><span class="mval">9.7</span><span class="mmove">−2.3</span>`,
		`<span title="internal/factoryd">internal/factoryd</span><span class="mshare">5</span>`, `<span title="">(root)</span><span class="mshare">1</span>`,
		`>Refusals for each structure rule</span><span class="mval long"><span>structure/engine-importers</span><span class="mshare">3 cards · 7 refusals</span><span>structure/state-machine</span><span class="mshare">1 cards · 1 refusals</span>`,
		`<span class="mshare">4.10 EUR · 14 cards</span>`, `>Failed checks / card</span><span class="mval">0.8</span>`,
		`>Growth / week</span><span class="mval">&#43;380 lines</span><span class="mmove">&#43;260</span>`,
		`>Complexity</span><span class="mval">18.4</span><span class="mmove">−0.7</span><svg class="mspark"`,
		`>Test coverage</span><span class="mval">74.2 %</span><span class="mmove">&#43;2.4</span><svg class="mspark"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("code section lacks %s", want)
		}
	}
	unmeasured := labMetricsReport(time.Now().UTC())
	unmeasured.Code.Numbers = nil
	if body := page(unmeasured); strings.Contains(body, "Complexity") || strings.Contains(body, "Test coverage") || !strings.Contains(body, ">Growth / week</span>") {
		t.Errorf("a project with no measurement shows measured rows or lost its other rows:\n%s", body)
	}
	empty := page(metrics.MetricsReport{Repository: "sf/code"})
	if n := strings.Count(empty, `>—</span>`); n != 11 || strings.Contains(empty, `class="mmove"`) {
		t.Errorf("a project without changes shows %d dashes in 11 rows:\n%s", n, empty)
	}
}

func TestMeasuredNumberNamesAndValues(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		n                  codehealth.Series
		name, value, moved string
	}{
		{codehealth.Series{Metric: "complexity", Value: 12.5, Prev: f(10)}, "Complexity", "12.5", "+2.5"},
		{codehealth.Series{Metric: "lines_of_code", Value: 12346, Unit: "lines", Prev: f(13000)}, "Lines of code", "12350 lines", "−654 lines"},
		{codehealth.Series{Metric: "build_time", Value: 1234.56, Unit: "ms"}, "Build time", "1235 ms", ""},
		{codehealth.Series{Metric: "coverage", Value: 0.8, Unit: "share", Prev: f(0.75)}, "Coverage", "80.0 %", "+5.0"},
		{codehealth.Series{Metric: "dup", Value: 0.12345, Unit: "share"}, "Dup", "12.3 %", ""},
		{codehealth.Series{Metric: "tiny", Value: 0.00012346, Prev: f(0.00022346)}, "Tiny", "0.0001235", "−0.0001"},
		{codehealth.Series{Metric: "none", Value: 0}, "None", "0", ""},
	} {
		if got := mNumName(c.n.Metric); got != c.name {
			t.Errorf("name of %s = %q, want %q", c.n.Metric, got, c.name)
		}
		if got := mNumValue(c.n); got != c.value {
			t.Errorf("value of %s = %q, want %q", c.n.Metric, got, c.value)
		}
		if got := mNumMove(c.n); got != c.moved {
			t.Errorf("move of %s = %q, want %q", c.n.Metric, got, c.moved)
		}
	}
}

// A spark of the weeks that were measured: none where fewer than two weeks hold a value, else a trace of the
// weeks that do, the first point at the third of seven slots (x 1 + 2*238/6 = 80.3), the last at the end.
func TestMeasuredNumberSparkDrawsWhereTwoWeeksHoldAValue(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if got := mNumSpark([7]*float64{nil, nil, nil, nil, nil, nil, f(1)}); got != "" {
		t.Errorf("one value drew %s", got)
	}
	got := string(mNumSpark([7]*float64{nil, nil, f(10), f(10), f(10), f(14), f(14)}))
	if !strings.HasPrefix(got, `<svg class="mspark"`) || !strings.Contains(got, "M80.3 ") || !strings.Contains(got, `<circle cx="239.0"`) {
		t.Errorf("spark %s", got)
	}
}

// The Code section of a project with an architect links its decision log
// on main in the forge, and a project without one has no such row.
func TestMetricsPageLinksTheDecisionLogOfAProjectWithAnArchitect(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.c.cfg.Figures = labFigures(labMetricsReport(time.Now().UTC()))
	code := func() string {
		t.Helper()
		rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics", nil), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET metrics = %d: %s", rec.Code, rec.Body)
		}
		body := rec.Body.String()
		return body[strings.Index(body, `id="m-code"`):]
	}
	if body := code(); strings.Contains(body, "Architecture decisions") {
		t.Errorf("a project without an architect links a decision log:\n%s", body)
	}
	r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", Architect: &policy.Architect{Rules: []string{"structure/*"}, File: "architecture/layers.json"}}
	want := `>Architecture decisions</span><span class="mval"><a href="https://git.example/sf/code/src/branch/main/architecture/decisions">architecture/decisions</a></span></li>`
	if body := code(); !strings.Contains(body, want) {
		t.Errorf("the code section lacks %s:\n%s", want, body)
	}
}

// The Code section names each structure rule the rule file on main
// switches off and the titles of the plans that hold it, and a project
// whose rule file switches nothing off has no such row.
func TestMetricsPageNamesTheStructureRulesOff(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.c.cfg.Figures = labFigures(labMetricsReport(time.Now().UTC()))
	r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", Architect: &policy.Architect{Rules: []string{"structure/*"}, File: "architecture/layers.json"}}
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "p1", Kind: "agent", Status: "running", Track: policy.TrackPlan, Repository: "sf/code",
		IssueNumber: 41, Objective: "Split the engine."}})
	code := func() string {
		t.Helper()
		rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics", nil), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET metrics = %d: %s", rec.Code, rec.Body)
		}
		body := rec.Body.String()
		return body[strings.Index(body, `id="m-code"`):]
	}
	r.fg.rawAt = map[string]string{"main architecture/layers.json": `{"layers": []}`}
	if body := code(); strings.Contains(body, "Structure rules off") {
		t.Errorf("a rule file without off shows rules off:\n%s", body)
	}
	r.fg.rawAt["main architecture/layers.json"] = `{"layers": [], "off": {"structure/engine-importers": ["p1"], "all": ["p1", "p9"]}}`
	want := `>Structure rules off</span><span class="mval long"><span>all</span><span class="mshare">Split the engine · p9</span><span>structure/engine-importers</span><span class="mshare">Split the engine</span></span></li>`
	if body := code(); !strings.Contains(body, want) {
		t.Errorf("the code section lacks %s:\n%s", want, body)
	}
}

// The lab report holds the measured numbers complexity and test_coverage and every computed row. A project that hides
// complexity and growth loses the row Complexity and the row Growth / week, and no other row.
func TestMetricsPageHidesTheNumbersTheProjectFileNames(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.c.cfg.Figures = labFigures(labMetricsReport(time.Now().UTC()))
	code := func() string {
		t.Helper()
		rec := r.do(httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/metrics", nil), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET metrics = %d: %s", rec.Code, rec.Body)
		}
		body := rec.Body.String()
		return body[strings.Index(body, `id="m-code"`):]
	}
	rows := []string{">Complexity</span>", ">Test coverage</span>", ">Growth / week</span>", ">Churn</span>", ">Cost, median card</span>", ">Cost by directory</span>"}
	r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code"}
	body := code()
	for _, w := range rows {
		if !strings.Contains(body, w) {
			t.Errorf("a project with no code_page lacks %s", w)
		}
	}
	r.ledger.files["ai-software-factory-code"] = policy.ProjectConfig{Repository: "sf/code", CodePage: &policy.CodePage{Hide: []string{"complexity", "growth", "no_such_number"}}}
	body = code()
	for i, w := range rows {
		if got, want := strings.Contains(body, w), i != 0 && i != 2; got != want {
			t.Errorf("with complexity and growth hidden, %s shown = %v, want %v", w, got, want)
		}
	}
}

// The chat task's spend reads as the chat's own turns and the factory's judgment apart, each with its
// sum: the project agent's operator and compact calls 2.20 + 0.01 = 2.21 EUR, the check-ins and the
// card briefs the factory books on the chat task 3.00 + 0.04 = 3.04 EUR. The costs page lists each
// share above its lines, the board's judgment budget row says both under its gauge, and the costs
// tool by card says them beside the chat task's sum of 5.25 EUR.
func TestTheChatsSpendShowsItsOwnTurnsApartFromTheJudgment(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now := time.Now().UTC()
	chat, err := r.pg.EnsureChatTask(t.Context(), "ai-software-factory-code", "sf/code", 15, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct {
		ref string
		eur float64
	}{{"operator/big", 2.2}, {"compact/small", 0.01}, {"checkin/big", 3}, {"brief/big", 0.04}} {
		r.book(t, chat.ID, now, policy.KindModel, l.ref, l.eur, policy.Usage{})
	}
	get := func(path string) string {
		t.Helper()
		rec := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	costs := get("/costs")
	own := strings.Index(costs, `<td><b>the chat&#39;s own turns</b></td><td class="num"><b>2.21</b></td>`)
	judgment := strings.Index(costs, `<td><b>the factory&#39;s judgment: check-ins and card briefs</b></td><td class="num"><b>3.04</b></td>`)
	operator, checkin := strings.Index(costs, `model operator/big`), strings.Index(costs, `model checkin/big`)
	if own < 0 || judgment < 0 || !(own < operator && operator < judgment && judgment < checkin) {
		t.Errorf("the costs page's chat task, want its own turns 2.21 above operator/big, then the judgment 3.04 above checkin/big:\n%s", costs)
	}
	shares := "booked: the chat&#39;s own turns 2.21 EUR; the factory&#39;s judgment: check-ins and card briefs 3.04 EUR"
	if board := get("/"); !strings.Contains(board, `<p class="trace">`+shares+`</p>`) {
		t.Errorf("the board's judgment budget row lacks %q", shares)
	}
	text, err := r.c.costsByText(t.Context(), actor{}, "card", "", "")
	if want := "  " + chat.ID + " 5.25 (the chat's own turns 2.21 EUR; the factory's judgment: check-ins and card briefs 3.04 EUR)"; err != nil || !strings.Contains(text, want) {
		t.Errorf("the costs tool by card = %q, %v; want the line %q", text, err, want)
	}
}
