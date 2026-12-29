package policy_test

import (
	"cmp"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const valid = `
version: 1
limits: {sessions: 3, agent_time: 20m, supervisor_timeout: 6m, stronger_after: 1}
budget:
  task_default_eur: 2
  plan_eur: 2
  task_max_eur: 5
  day_eur: 20
  month_eur: 50
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
classes:
  coder:
    session: code
    models: [small, big]
    tools: {}
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: requires_approval}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: migration, paths: ["internal/*/migrations/**", "internal/policy/schema.sql"]}
    - {class: high, paths: ["k8s/**", "**/Dockerfile*", "go.mod", "go.sum"]}
  default: normal
envelope_default:
  monthly_eur: 10
  server_types: [cx23, cx33]
  max_count: 2
  max_lease_hours: 4
  volume_max_gb: 20
approvers: [sebastian]
`

func TestParseRejects(t *testing.T) {
	for name, tc := range map[string]struct{ doc, want string }{
		"unknown top key": {valid + "surprise: {}\n", "field surprise not found"},
		"unknown budget key": {strings.Replace(valid, "day_eur: 20", "day_eur: 20\n  week_eur: 1", 1),
			"field week_eur not found"},
		"negative month cap":  {strings.Replace(valid, "month_eur: 50", "month_eur: -1", 1), "budget.month_eur must not be negative (0 stops all spend)"},
		"no envelope":         {valid[:strings.Index(valid, "envelope_default")], "envelope_default.server_types"},
		"envelope zero cap":   {strings.Replace(valid, "monthly_eur: 10", "monthly_eur: 0", 1), "envelope_default.monthly_eur"},
		"envelope no count":   {strings.Replace(valid, "max_count: 2", "max_count: 0", 1), "envelope_default.max_count"},
		"envelope no lease":   {strings.Replace(valid, "max_lease_hours: 4", "max_lease_hours: 0", 1), "envelope_default.max_lease_hours"},
		"envelope empty type": {strings.Replace(valid, "[cx23, cx33]", `[cx23, ""]`, 1), "envelope_default.server_types"},
		"envelope volume":     {strings.Replace(valid, "volume_max_gb: 20", "volume_max_gb: 5", 1), "envelope_default.volume_max_gb"},
		"version":             {strings.Replace(valid, "version: 1", "version: 2", 1), "version 2"},
		"negative day cap":    {strings.Replace(valid, "day_eur: 20", "day_eur: -1", 1), "must not be negative"},
		"zero task max":       {strings.Replace(valid, "task_max_eur: 5", "task_max_eur: 0", 1), "must be positive"},
		"default above max":   {strings.Replace(valid, "task_default_eur: 2", "task_default_eur: 6", 1), "exceeds task_max_eur"},
		"negative session floor": {strings.Replace(valid, "month_eur: 50", "month_eur: 50\n  session_floor_cheap_eur: -1", 1),
			"session_floor_cheap_eur and session_floor_frontier_eur must not be negative"},
		"session floor above the card maximum": {strings.Replace(valid, "month_eur: 50", "month_eur: 50\n  session_floor_frontier_eur: 6", 1),
			"exceeds budget.task_max_eur"},
		"no classes":          {"version: 1\nbudget: {task_default_eur: 1, plan_eur: 1, task_max_eur: 1, day_eur: 1, month_eur: 1}\ntracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}\nlimits: {sessions: 3, agent_time: 20m, supervisor_timeout: 6m, stronger_after: 1}\n", "no capability classes"},
		"class no models":     {strings.Replace(valid, "[small, big]", "[]", 1), "allows no models"},
		"empty model":         {strings.Replace(valid, "[small, big]", `[small, ""]`, 1), "empty model"},
		"tool without caps":   {strings.Replace(valid, "tools: {}", "tools: {web_scrape: {max_requests: 5}}", 1), "positive max_requests and max_eur"},
		"unknown tool":        {strings.Replace(valid, "tools: {}", "tools: {firecrawl: {max_requests: 5, max_eur: 1}}", 1), `unknown tool "firecrawl"`},
		"free tool with caps": {strings.Replace(valid, "tools: {}", "tools: {escalate: {max_requests: 5, max_eur: 1}}", 1), "tool escalate is free: list it as {}"},
		"scrape unpriced":     {strings.Replace(valid, "tools: {}", "tools: {web_scrape: {max_requests: 5, max_eur: 1}}", 1), "prices.firecrawl needs"},
		"image look without a vision model": {strings.Replace(valid, "tools: {}", "tools: {analyze_image: {}}", 1),
			"class coder lists analyze_image but names no vision_model, which its looks call"},
		"unknown vision model": {strings.Replace(valid, "tools: {}", "vision_model: big\n    tools: {}", 1), "vision_model"},
		"replicate sku without rate": {strings.Replace(valid, "tools: {}", "tools: {replicate_predict: {max_requests: 5, max_eur: 1}}", 1) +
			"prices: {replicate: {max_seconds: 90, models: {a/b: gpu-t4}, eur_per_second: {cpu: 0.0001}}}\n", `runs on "gpu-t4", which has no positive eur_per_second`},
		"replicate max_seconds below the cancel floor": {strings.Replace(valid, "tools: {}", "tools: {replicate_predict: {max_requests: 5, max_eur: 1}}", 1) +
			"prices: {replicate: {max_seconds: 9, models: {a/b: cpu}, eur_per_second: {cpu: 0.0001}}}\n", "max_seconds must be whole seconds, at least 10"},
		"replicate fractional max_seconds": {strings.Replace(valid, "tools: {}", "tools: {replicate_predict: {max_requests: 5, max_eur: 1}}", 1) +
			"prices: {replicate: {max_seconds: 30.5, models: {a/b: cpu}, eur_per_second: {cpu: 0.0001}}}\n", "max_seconds must be whole seconds, at least 10"},
		"zero output limit":  {valid + "prices: {max_output_tokens: {big: 0}}\n", "prices.max_output_tokens of big must be positive"},
		"fal unbounded":      {strings.Replace(valid, "tools: {}", "tools: {fal_run: {max_requests: 5, max_eur: 1}}", 1), "prices.fal needs"},
		"empty approver":     {strings.Replace(valid, "approvers: [sebastian]", `approvers: [sebastian, ""]`, 1), "approvers must be distinct"},
		"duplicate approver": {strings.Replace(valid, "approvers: [sebastian]", "approvers: [sebastian, sebastian]", 1), "approvers must be distinct"},
		"link host a URL":    {valid + "link_hosts: [https://example.org]\n", `link_hosts: "https://example.org" is not a host name`},
		"not yaml":           {"version: [1", "policy:"},
		"negative steps":     {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, steps: -1}", 1), "limits.steps must not be negative"},
		"negative nudges":    {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, nudges: -2}", 1), "limits.nudges must not be negative"},
		"one same_call":      {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, same_call: 1}", 1), "limits.nudge_after (3) must be below limits.same_call (1)"},
		"nudge at same_call": {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, nudge_after: 4}", 1), "limits.nudge_after (4) must be below limits.same_call (4)"},
		"same_call at nudge": {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, same_call: 3}", 1), "limits.nudge_after (3) must be below limits.same_call (3)"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.doc))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

const withTools = `
version: 1
limits: {sessions: 3, agent_time: 20m, supervisor_timeout: 6m, stronger_after: 1}
budget: {task_default_eur: 2, plan_eur: 2, task_max_eur: 5, day_eur: 20, month_eur: 50}
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
classes:
  coder:
    session: code
    models: [small]
    tools:
      web_scrape: {max_requests: 30, max_eur: 0.2}
      replicate_predict: {max_requests: 5, max_eur: 0.5}
  researcher:
    session: code
    models: [small]
    tools:
      web_scrape: {max_requests: 10, max_eur: 1}
prices:
  firecrawl: {eur_per_credit: 0.005, scrape_credits: 1, search_credits: 2}
  replicate:
    max_seconds: 90
    models: {replicate/hello-world: cpu}
    eur_per_second: {cpu: 0.0001}
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: requires_approval}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: migration, paths: ["internal/*/migrations/**", "internal/policy/schema.sql"]}
    - {class: high, paths: ["k8s/**", "**/Dockerfile*", "go.mod", "go.sum"]}
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`

// Tools are the tools the classes may call together, sorted: coder's
// two, researcher's one, and nothing for a class the policy lacks.
// A session's hard cut lies far out: a card's eight hours of agent time
// and a planner session's four load, each with the 45-minute check-in, and
// a cut past MaxAgentTime is refused for either.
func TestLongSessionCutsLoadAndAnOutOfRangeCutIsRefused(t *testing.T) {
	long := strings.NewReplacer("agent_time: 20m, supervisor_timeout", "agent_time: 8h, check_in: 45m, supervisor_timeout",
		"plan: {session_time: 20m}", "plan: {session_time: 4h}",
		"    tools: {}\n", "    tools: {}\n  planner:\n    session: plan\n    models: [small, big]\n    tools: {}\n    time: {agent_time: 4h}\n").Replace(valid)
	d, err := Parse([]byte(long))
	if err != nil {
		t.Fatal(err)
	}
	if d.Tracks.Plan.SessionTime != 4*time.Hour {
		t.Fatalf("session_time = %s, want 4h", d.Tracks.Plan.SessionTime)
	}
	for class, want := range map[string][2]time.Duration{"coder": {8 * time.Hour, 45 * time.Minute}, "planner": {4 * time.Hour, 45 * time.Minute}} {
		if agentTime, checkIn := d.TimeOf(class, policy.Process{}, policy.ProjectConfig{}); agentTime != want[0] || checkIn != want[1] {
			t.Fatalf("%s: agent time %s, check-in %s; want %s and %s", class, agentTime, checkIn, want[0], want[1])
		}
	}
	for name, tc := range map[string]struct{ old, new, want string }{
		"agent_time past 72h":   {"agent_time: 8h,", "agent_time: 73h,", "policy: limits.agent_time must lie between 1m and 72h0m0s, is 73h0m0s"},
		"session_time past 72h": {"session_time: 4h", "session_time: 73h", "policy: tracks.plan.session_time must lie between 1m and 72h0m0s, is 73h0m0s"},
		"session_time under 1m": {"session_time: 4h", "session_time: 30s", "policy: tracks.plan.session_time must lie between 1m and 72h0m0s, is 30s"},
		"check_in past the cut": {"check_in: 45m", "check_in: 9h", "policy: limits.check_in must be 0 or lie between 10m0s and agent_time (8h0m0s), is 9h0m0s"},
	} {
		if _, err := Parse([]byte(strings.Replace(long, tc.old, tc.new, 1))); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Parse error = %v, want it to contain %q", name, err, tc.want)
		}
	}
}

func TestTools(t *testing.T) {
	d, err := Parse([]byte(withTools))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		classes []string
		want    []string
	}{
		{[]string{"researcher"}, []string{"web_scrape"}},
		{[]string{"coder", "researcher"}, []string{"replicate_predict", "web_scrape"}},
		{[]string{"nobody"}, nil},
	} {
		if got := d.Tools(tc.classes, "", ""); !slices.Equal(got, tc.want) {
			t.Errorf("Tools(%v) = %v, want %v", tc.classes, got, tc.want)
		}
	}
	// a card that may ask for no tool never gets request_tool
	coder := d.Classes["coder"]
	coder.Tools[policy.ToolRequestTool] = policy.ToolCap{}
	if got := d.Tools([]string{"coder"}, "", ""); !slices.Equal(got, []string{"replicate_predict", "request_tool", "web_scrape"}) {
		t.Errorf("a card's tools = %v", got)
	}
	if got := d.Tools([]string{"coder"}, policy.SourceToolRequest, ""); !slices.Equal(got, []string{"replicate_predict", "web_scrape"}) {
		t.Errorf("the tools of a card that may ask for none = %v, want no request_tool", got)
	}
	// only the repair card of a red main is offered revert_card, and no request_tool
	coder.Tools[policy.ToolRevertCard] = policy.ToolCap{}
	if got := d.Tools([]string{"coder"}, policy.SourceMainFix, ""); !slices.Equal(got, []string{"replicate_predict", "revert_card", "web_scrape"}) {
		t.Errorf("the tools of a red main's repair card = %v", got)
	}
	if got := d.Tools([]string{"coder"}, "webhook", ""); !slices.Equal(got, []string{"replicate_predict", "request_tool", "web_scrape"}) {
		t.Errorf("the tools of another card = %v, want no revert_card", got)
	}
	// a card that continues a tool card carries its image and is one
	for _, tc := range []struct{ source, image, tool, want string }{
		{policy.SourceToolRequest, "", policy.ToolRequestTool, "this card is a tool card."}, {policy.SourceToolRequest, "video", policy.ToolRequestTool, "this card is a tool card."},
		{"successor", "video", policy.ToolRequestTool, "this card is a tool card."}, {policy.SourceMainFix, "", policy.ToolRequestTool, "this card repairs a red main,"},
		{"successor", "", policy.ToolRequestTool, ""}, {policy.SourceToolRequest, "", policy.ToolEscalate, ""},
		{"webhook", "", policy.ToolRevertCard, "only the repair card of a red main "}, {policy.SourceMainFix, "", policy.ToolRevertCard, ""},
	} {
		if got := policy.CardToolRefusal(tc.source, tc.image, tc.tool); (got == "") != (tc.want == "") || !strings.HasPrefix(got, tc.want) {
			t.Errorf("CardToolRefusal(%q, %q, %s) = %q, want one that starts with %q", tc.source, tc.image, tc.tool, got, tc.want)
		}
	}
	// task_costs is free: a class lists it with {} and gets the read
	d, err = Parse([]byte(strings.Replace(withTools, "      replicate_predict:", "      task_costs: {}\n      replicate_predict:", 1)))
	if err != nil {
		t.Fatalf("a coder class listing task_costs: %v", err)
	}
	if got := d.Tools([]string{"coder"}, "", ""); !slices.Equal(got, []string{"replicate_predict", "task_costs", "web_scrape"}) {
		t.Errorf("a coder class listing task_costs: tools = %v", got)
	}
}

// A premium call under its cap also fits the premium month headroom, with its whole output or not
// at all. A call the premium headroom would clamp is refused with refused_premium_cap, which the
// gateway turns into a call on big.
func TestFitPremium(t *testing.T) {
	p := policy.Price{In: 1e-6, Out: 4e-6, MaxOutput: 24576}
	r := policy.HoldRequest{TaskID: "t", Kind: policy.KindModel, Ref: "operator/premium", Bytes: 1000, Price: p}
	premium := func(eur float64) *float64 { return &eur }
	var ref *policy.Refusal
	for _, headroom := range []float64{0.005, 0.05} {
		_, err := policy.Fit(policy.Free{Task: 1, Day: 1, Month: 1, Project: inf, Premium: premium(headroom)}, r)
		if !errors.As(err, &ref) || ref.Decision != policy.RefusedPremiumCap || !strings.Contains(ref.Reason, "budget.premium_month_eur in policy.yaml") {
			t.Fatalf("premium headroom %v = %v, want refused_premium_cap naming its cap", headroom, err)
		}
	}
	if h, err := policy.Fit(policy.Free{Task: 1, Day: 1, Month: 1, Project: inf, Premium: premium(0.5)}, r); err != nil || h.MaxOut != 24576 || math.Abs(h.EUR-0.099304) > 1e-12 {
		t.Fatalf("premium headroom 0.5 = (%+v, %v), want 24576 output tokens held at 0.099304 EUR", h, err)
	}
	// a call that asks for 2000 tokens keeps them all at 0.05
	asks := r
	asks.WantOut = 2000
	if h, err := policy.Fit(policy.Free{Task: 1, Day: 1, Month: 1, Project: inf, Premium: premium(0.05)}, asks); err != nil || h.MaxOut != 2000 {
		t.Fatalf("premium headroom 0.05 asking 2000 = (%+v, %v), want the 2000 tokens", h, err)
	}
	// a smaller cap of another kind binds first and clamps as before
	if h, err := policy.Fit(policy.Free{Task: 1, Day: 0.05, Month: 1, Project: inf, Premium: premium(0.5)}, r); err != nil || h.MaxOut != 12250 {
		t.Fatalf("day headroom 0.05 under premium 0.5 = (%+v, %v), want 12250 output tokens", h, err)
	}
	// no premium figure: no premium bound
	if h, err := policy.Fit(policy.Free{Task: 0.05, Day: 1, Month: 1, Project: inf}, r); err != nil || h.MaxOut != 12250 {
		t.Fatalf("no premium bound = (%+v, %v), want the task's clamp to 12250", h, err)
	}
}

// Hand-derived: in 1e-6, out 4e-6 per token, 1000 input tokens cost 0.001.
var inf = math.Inf(1)

func TestFit(t *testing.T) {
	p := policy.Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}
	for _, tc := range []struct {
		name            string
		task, day       float64
		month           float64 // 0: 5
		want, maxOutput int
		wantOut         int
		wantEUR         float64
		img             int // ImageTokens beside Bytes
		refused         string
	}{
		{name: "headroom 0.01 buys 2250 output tokens", task: 0.01, day: 5, wantOut: 2250, wantEUR: 0.01},
		{name: "the day binds", task: 5, day: 0.01, wantOut: 2250, wantEUR: 0.01},
		{name: "the month binds", task: 5, day: 5, month: 0.01, wantOut: 2250, wantEUR: 0.01},
		{name: "the caller's smaller limit stands", task: 0.01, day: 5, want: 2000, wantOut: 2000, wantEUR: 0.009},
		{name: "the alias's output limit binds", task: 0.01, day: 5, maxOutput: 1500, wantOut: 1500, wantEUR: 0.007},
		{name: "750 tokens is below the minimum call", task: 0.004, day: 5, refused: "refused_budget"},
		{name: "750 tokens under the day cap", task: 5, day: 0.004, refused: "refused_day_cap"},
		{name: "750 tokens under the month cap", task: 5, day: 5, month: 0.004, refused: "refused_month_cap"},
		{name: "a small call that fits whole", task: 0.004, day: 5, want: 16, wantOut: 16, wantEUR: 0.001064},
		{name: "a small call that does not fit", task: 0.00105, day: 5, want: 16, refused: "refused_budget"},
		{name: "the input alone exceeds the headroom", task: 0.0005, day: 5, refused: "refused_budget"},
		{name: "an image's tokens price with the body", task: 0.01, day: 5, img: 2000, wantOut: 1750, wantEUR: 0.01},
		{name: "an image alone past the headroom", task: 0.002, day: 5, img: 3000, refused: "refused_budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := p
			pr.MaxOutput = cmp.Or(tc.maxOutput, p.MaxOutput)
			h, err := policy.Fit(policy.Free{Task: tc.task, Day: tc.day, Month: cmp.Or(tc.month, 5), Project: inf}, policy.HoldRequest{Bytes: 1000, ImageTokens: tc.img, Price: pr, WantOut: tc.want})
			if tc.refused != "" {
				var r *policy.Refusal
				if !errors.As(err, &r) || r.Decision != tc.refused {
					t.Fatalf("Fit = (%+v, %v), want %s", h, err, tc.refused)
				}
				return
			}
			if err != nil || h.MaxOut != tc.wantOut || math.Abs(h.EUR-tc.wantEUR) > 1e-12 {
				t.Fatalf("Fit = (%+v, %v), want %d tokens for %g EUR", h, err, tc.wantOut, tc.wantEUR)
			}
		})
	}
}

// Fit holds a request's tokens from the last call's measured ratio of prompt tokens to bytes, plus
// a margin. A cached prefix floor holds that part at the cache-read price and the rest at the input
// price. The first call of a task holds its bytes as tokens.
func TestFitCalibrated(t *testing.T) {
	p := policy.Price{In: 0.30e-6, CacheRead: 0.03e-6, Out: 1.50e-6, MaxOutput: unbound}
	earlier := policy.Usage{PromptTokens: 135000, CachedTokens: 131600, OutputTokens: 900, BodyBytes: 480000}
	free := policy.Free{Task: 1, Day: 5, Month: 5, Project: inf}
	for _, tc := range []struct {
		name    string
		earlier policy.Usage
		floor   float64
		want    float64
	}{
		{"a floor of the whole prefix keeps the cache-read price", earlier, 1, 0.02190103125},
		{"a floor above the whole prefix counts as the whole", earlier, 1.4, 0.02190103125},
		{"a floor of zero prices the prefix at the input price", earlier, 0, 0.05835103125},
		{"a floor of half prices half the prefix at the cache-read price", earlier, 0.5, 0.04012603125},
		{"the first call keeps the byte bound", policy.Usage{}, 1, 0.154644},
		{"an earlier call without usage keeps the byte bound", policy.Usage{BodyBytes: 480000}, 1, 0.154644},
	} {
		h, err := policy.Fit(free, policy.HoldRequest{Bytes: 495000, Earlier: tc.earlier, CacheFloor: tc.floor, Price: p, WantOut: 4096})
		if err != nil || h.MaxOut != 4096 || math.Abs(h.EUR-tc.want) > 1e-12 {
			t.Errorf("%s: Fit = (%+v, %v), want 4096 tokens for %v EUR", tc.name, h, err, tc.want)
		}
	}
}

func TestPriceBook(t *testing.T) {
	fetches, fail := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches++
		if r.URL.Path != "/model/info" || r.Header.Get("Authorization") != "Bearer mk" {
			t.Errorf("request %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		io.WriteString(w, `{"data":[{"model_name":"a","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6}},
		                            {"model_name":"b","model_info":{"input_cost_per_token":1e-6}}]}`)
	}))
	defer srv.Close()
	b := &policy.PriceBook{BaseURL: srv.URL, MasterKey: "mk", TTL: 100 * time.Millisecond}
	ctx := context.Background()
	if p, err := b.Price(ctx, "a"); err != nil || !reflect.DeepEqual(p, policy.Price{In: 1e-6, CacheRead: 1e-6, Out: 4e-6}) {
		t.Fatalf("Price(a) = (%+v, %v)", p, err)
	}
	if _, err := b.Price(ctx, "b"); err == nil || !strings.Contains(err.Error(), "cannot price") {
		t.Fatalf("Price(b) = %v, want unpriced", err)
	}
	if _, err := b.Price(ctx, "c"); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Fatalf("Price(c) = %v, want unknown", err)
	}
	if fetches != 1 {
		t.Fatalf("fetches = %d within the TTL, want 1", fetches)
	}
	// past the TTL a failed fetch keeps the old table, up to 3 TTLs old
	fail = true
	time.Sleep(120 * time.Millisecond)
	if p, err := b.Price(ctx, "a"); err != nil || p.Out != 4e-6 || fetches != 2 {
		t.Fatalf("Price(a) after a failed refresh = (%+v, %v) after %d fetches", p, err, fetches)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := b.Price(ctx, "a"); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Fatalf("Price(a) with a 3-TTL-old table and a failed refresh = %v, want a refusal", err)
	}
	// a later successful fetch serves again
	fail = false
	if p, err := b.Price(ctx, "a"); err != nil || p.Out != 4e-6 {
		t.Fatalf("Price(a) after a good refresh = (%+v, %v)", p, err)
	}
	// without any table a failed fetch is an error
	fail = true
	if _, err := (&policy.PriceBook{BaseURL: srv.URL, MasterKey: "mk"}).Price(ctx, "a"); err == nil {
		t.Fatal("a price without any table succeeded")
	}
}

// The vision deployment as litellm 1.108.27's /model/info answers it, its
// pinned rates beside the bundled map's three tiers, is priced at its worst
// case: the input bound by the top tier's cache write, 7.5e-7, the cache
// read by the top tier's 1.2e-7 above its explicit cache read, the output
// by the top tier's 4.8e-6.
func TestPriceBookPricesATierWithAnExplicitCacheRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"model_name":"vision","litellm_params":{"model":"dashscope/qwen3-vl-plus"},"model_info":{
			"input_cost_per_token":2e-7,"output_cost_per_token":1.6e-6,"max_input_tokens":260096,"max_output_tokens":32768,"tiered_pricing":[
			{"cache_creation_input_token_cost":2.5e-7,"cache_read_input_token_cost":4e-8,"explicit_cache_read_input_token_cost":2e-8,"input_cost_per_token":2e-7,"output_cost_per_token":1.6e-6,"range":[0,32000.0]},
			{"cache_creation_input_token_cost":3.75e-7,"cache_read_input_token_cost":6e-8,"explicit_cache_read_input_token_cost":3e-8,"input_cost_per_token":3e-7,"output_cost_per_token":2.4e-6,"range":[32000.0,128000.0]},
			{"cache_creation_input_token_cost":7.5e-7,"cache_read_input_token_cost":1.2e-7,"explicit_cache_read_input_token_cost":6e-8,"input_cost_per_token":6e-7,"output_cost_per_token":4.8e-6,"range":[128000.0,256000.0]}]}}]}`)
	}))
	defer srv.Close()
	p, err := (&policy.PriceBook{BaseURL: srv.URL, MasterKey: "mk"}).Price(context.Background(), "vision")
	want := policy.Price{In: 7.5e-7, CacheRead: 1.2e-7, Out: 4.8e-6, MaxOutput: 32768, Window: 260096, Model: "dashscope/qwen3-vl-plus"}
	if err != nil || !reflect.DeepEqual(p, want) {
		t.Fatalf("Price(vision) = (%+v, %v), want %+v", p, err, want)
	}
}

func TestAllowsModel(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		classes []string
		model   string
		want    bool
	}{
		{[]string{"coder"}, "small", true},
		{[]string{"coder"}, "big", true},
		{[]string{"coder"}, "vision", false},
		{[]string{"reviewer", "coder"}, "small", true},
		{[]string{"reviewer"}, "small", false},
		{nil, "small", false},
	} {
		if got := d.AllowsModel(tc.classes, tc.model); got != tc.want {
			t.Errorf("AllowsModel(%v, %s) = %v, want %v", tc.classes, tc.model, got, tc.want)
		}
	}
}

const withFactoryModels = `
version: 1
limits: {sessions: 3, agent_time: 20m, supervisor_timeout: 6m, stronger_after: 1}
budget: {task_default_eur: 2, plan_eur: 4, task_max_eur: 5, day_eur: 20, month_eur: 50}
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
classes:
  coder:
    session: code
    models: [small]
    review_model: big
    supervisor_model: supervisor
    audit_model: big
    checkin_model: checkin
  researcher:
    session: code
    models: [small]
    review_model: review-cheap
  plain:
    session: code
    models: [small]
risk:
  classes: [{name: normal, outcome: requires_approval}]
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`

func TestFactoryModel(t *testing.T) {
	d, err := Parse([]byte(withFactoryModels))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		classes []string
		purpose string
		want    string
	}{
		{[]string{"coder"}, policy.PurposeReview, "big"},
		{[]string{"coder"}, policy.PurposeSupervisor, "supervisor"},
		{[]string{"coder"}, policy.PurposeGateSupervisor, "supervisor"},
		{[]string{"coder"}, policy.PurposeAudit, "big"},
		{[]string{"coder"}, policy.PurposeCheckin, "checkin"},
		{[]string{"researcher"}, policy.PurposeCheckin, "review-cheap"},
		{[]string{"plain"}, policy.PurposeCheckin, ""},
		{[]string{"researcher"}, policy.PurposeAudit, ""},
		{[]string{"researcher", "coder"}, policy.PurposeReview, "review-cheap"},
		{[]string{"researcher", "coder"}, policy.PurposeSupervisor, "supervisor"},
		{[]string{"plain"}, policy.PurposeReview, ""},
		{[]string{"coder"}, "session", ""},
		{nil, policy.PurposeReview, ""},
		{[]string{"coder"}, policy.PurposeOperator, ""},
		{[]string{policy.ClassChat}, policy.PurposeOperator, policy.Big},
		{[]string{"coder"}, policy.PurposeCompact, ""},
		{[]string{policy.ClassChat}, policy.PurposeCompact, policy.Small},
		{[]string{"plain"}, policy.PurposeDigest, policy.Small},
		{[]string{"planner"}, policy.PurposeTitle, policy.Small},
	} {
		if got := d.FactoryModel(tc.classes, tc.purpose); got != tc.want {
			t.Errorf("FactoryModel(%v, %s) = %q, want %q", tc.classes, tc.purpose, got, tc.want)
		}
	}
	if d.AllowsModel([]string{"coder"}, "checkin") || d.AllowsModel([]string{"coder"}, "supervisor") {
		t.Fatal("a factory model is not an agent model")
	}
	if got := d.FactoryModels([]string{"researcher", "coder"}); !reflect.DeepEqual(got, []string{"big", "premium", "review-cheap", "small", "supervisor"}) {
		t.Fatalf("FactoryModels = %v", got)
	}
	if got := d.FactoryModels([]string{"coder"}); !reflect.DeepEqual(got, []string{"big", "checkin", "premium", "small", "supervisor"}) {
		t.Fatalf("FactoryModels(coder) = %v, want the check-in alias once", got)
	}
}

// A card's budget is the one its filer asked for, else its track's: the
// plan_eur for a plan card, task_default_eur for any other; the project's
// card maximum and the policy's task maximum bound it.
func TestCardBudget(t *testing.T) {
	b := policy.Budget{TaskDefaultEUR: 3, PlanEUR: 7, TaskMaxEUR: 15}
	for _, tc := range []struct {
		b         policy.Budget
		p         *policy.ProjectBudget
		track     string
		requested float64
		want      float64
	}{
		{b, nil, policy.TrackDirect, 0, 3},
		{b, nil, policy.TrackPlan, 0, 7},
		{b, nil, "", 0, 3},
		{b, nil, policy.TrackDirect, 9, 9},
		{b, nil, policy.TrackPlan, 20, 15},
		{b, &policy.ProjectBudget{TaskMaxEUR: 6}, policy.TrackPlan, 0, 6},
		{b, &policy.ProjectBudget{TaskMaxEUR: 6}, policy.TrackDirect, 0, 3},
		{b, &policy.ProjectBudget{TaskMaxEUR: 6}, policy.TrackDirect, 8, 6},
	} {
		if got := policy.CardBudget(tc.b, tc.p, tc.track, tc.requested); got != tc.want {
			t.Errorf("CardBudget(%+v, %+v, %q, %g) = %g, want %g", tc.b, tc.p, tc.track, tc.requested, got, tc.want)
		}
	}
}

// Money compares at the micro-euro, so float noise in a subtraction does not move a headroom across
// the floor. Both inputs here read the same headroom after the reserve.
func TestSessionHeadroomRoundsToTheMicroEuro(t *testing.T) {
	a, b, c, reserve := 1.1, 0.4, 0.7, 0.4
	if a-b == c {
		t.Fatal("1.1 - 0.4 carries no float noise: the check proves nothing")
	}
	noisy := c - reserve
	if noisy == 0.3 {
		t.Fatal("the input carries no float noise: the check proves nothing")
	}
	for _, left := range []float64{a - b, c} {
		if got := policy.SessionHeadroom(left, reserve); got != 0.3 {
			t.Errorf("SessionHeadroom(%v, %v) = %v, want 0.3", left, reserve, got)
		}
	}
	if got := policy.GateHeld(noisy, reserve); got != 0.3 {
		t.Errorf("GateHeld(%v, %v) = %v, want 0.3", noisy, reserve, got)
	}
	if got := policy.GateHeld(-noisy, reserve); got != 0 {
		t.Errorf("GateHeld of an overspent card = %v, want 0", got)
	}
	if got := policy.CeilMicro(0.6070005); got != 0.607001 {
		t.Errorf("CeilMicro(0.6070005) = %v, want 0.607001", got)
	}
	if got := policy.CeilMicro(0.3); got != 0.3 {
		t.Errorf("CeilMicro(0.3) = %v, want 0.3", got)
	}
}

// factoryd's label steps run for a card before its session, and a running or in-review task takes
// any hold. A done task takes factoryd's review alone, and no sandbox call takes a hold outside
// running and in-review.
func TestTakesHold(t *testing.T) {
	for _, tc := range []struct {
		status, session, ref string
		want                 bool
	}{
		{"running", "s-1", "small", true},
		{"in-review", "", "review/big", true},
		{"queued", "", "track/label", true},
		{"queued", "", "track/big", true},
		{"waiting-human", "", "track/premium", true},
		{"waiting-poster", "", "answer-screener/label", true},
		{"queued", "", "vision/vision", true},
		{"queued", "s-1", "vision/vision", false},
		{"done", "", "vision/vision", false},
		{"queued", "s-1", "track/label", false},
		{"queued", "", "review/big", false},
		{"waiting-poster", "", "screening/big", false},
		{"done", "", "review/big", true},
		{"done", "", "track/label", false},
		{"closed", "", "answer-screener/label", false},
	} {
		if got := policy.TakesHold(tc.status, policy.HoldRequest{Session: tc.session, Ref: tc.ref}); got != tc.want {
			t.Errorf("TakesHold(%s, session %q, %s) = %v, want %v", tc.status, tc.session, tc.ref, got, tc.want)
		}
	}
}

// A cap of 0 is a valid kill switch: every call is refused on the day or the month.
func TestDayCapZeroStopsSpend(t *testing.T) {
	d, err := Parse([]byte(strings.Replace(valid, "day_eur: 20", "day_eur: 0", 1)))
	if err != nil || d.Budget.DayEUR != 0 {
		t.Fatalf("day_eur 0 = (%+v, %v), want a valid kill switch", d.Budget, err)
	}
	price := policy.HoldRequest{Price: policy.Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}}
	for want, free := range map[string]policy.Free{
		policy.RefusedDayCap:   {Task: 1, Day: 0, Month: 1, Project: inf},
		policy.RefusedMonthCap: {Task: 1, Day: 1, Month: 0, Project: inf},
	} {
		var r *policy.Refusal
		if _, err := policy.Fit(free, price); !errors.As(err, &r) || r.Decision != want {
			t.Fatalf("Fit under %+v = %v, want %s", free, err, want)
		}
	}
}
