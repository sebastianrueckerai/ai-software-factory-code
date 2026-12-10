package policy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const valid = `
version: 1
limits: {sessions: 3, agent_time: 20m, supervisor_calls: 3, supervisor_timeout: 6m, stronger_after: 1}
budget:
  task_default_eur: 2
  task_max_eur: 5
  day_eur: 20
  month_eur: 50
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

func TestParseValid(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if d.Budget != (Budget{TaskDefaultEUR: 2, TaskMaxEUR: 5, DayEUR: 20, MonthEUR: 50}) {
		t.Fatalf("budget = %+v", d.Budget)
	}
	want := Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23", "cx33"}, MaxCount: 2, MaxLeaseHours: 4, VolumeMaxGB: 20}
	if !reflect.DeepEqual(d.EnvelopeDefault, want) {
		t.Fatalf("envelope_default = %+v, want %+v", d.EnvelopeDefault, want)
	}
	if !reflect.DeepEqual(d.Approvers, []string{"sebastian"}) {
		t.Fatalf("approvers = %v", d.Approvers)
	}
	if got := d.Classes["coder"].Models; len(got) != 2 || got[0] != "small" || got[1] != "big" {
		t.Fatalf("coder models = %v", got)
	}
}

func TestParseSessionFloors(t *testing.T) {
	doc := strings.Replace(valid, "month_eur: 50", "month_eur: 50\n  session_floor_cheap_eur: 0.3\n  session_floor_frontier_eur: 0.6", 1)
	d, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if d.Budget.SessionFloorCheapEUR != 0.3 || d.Budget.SessionFloorFrontierEUR != 0.6 {
		t.Fatalf("budget = %+v", d.Budget)
	}
}

func TestParseRejects(t *testing.T) {
	for name, tc := range map[string]struct{ doc, want string }{
		"empty":           {"", "empty document"},
		"unknown top key": {valid + "surprise: {}\n", "field surprise not found"},
		"unknown budget key": {strings.Replace(valid, "day_eur: 20", "day_eur: 20\n  week_eur: 1", 1),
			"field week_eur not found"},
		"negative month cap":  {strings.Replace(valid, "month_eur: 50", "month_eur: -1", 1), "budget.month_eur must not be negative (0 stops all spend)"},
		"no month cap":        {strings.Replace(valid, "  month_eur: 50\n", "", 1), "month_eur"},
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
		"no classes":          {"version: 1\nbudget: {task_default_eur: 1, task_max_eur: 1, day_eur: 1, month_eur: 1}\nlimits: {sessions: 3, agent_time: 20m, supervisor_calls: 3, supervisor_timeout: 6m, stronger_after: 1}\n", "no capability classes"},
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
		"two documents":      {valid + "---\nversion: 1\n", "more than one YAML document"},
		"empty approver":     {strings.Replace(valid, "approvers: [sebastian]", `approvers: [sebastian, ""]`, 1), "approvers must be distinct"},
		"duplicate approver": {strings.Replace(valid, "approvers: [sebastian]", "approvers: [sebastian, sebastian]", 1), "approvers must be distinct"},
		"link host a URL":    {valid + "link_hosts: [https://example.org]\n", `link_hosts: "https://example.org" is not a host name`},
		"not yaml":           {"version: [1", "policy:"},
		"zero steps":         {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, steps: 0}", 1), "minimum"},
		"negative steps":     {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, steps: -1}", 1), "limits.steps must not be negative"},
		"zero nudge_after":   {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, nudge_after: 0}", 1), "minimum"},
		"one nudge_after":    {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, nudge_after: 1}", 1), "minimum"},
		"zero nudges":        {strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, nudges: 0}", 1), "minimum"},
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
limits: {sessions: 3, agent_time: 20m, supervisor_calls: 3, supervisor_timeout: 6m, stronger_after: 1}
budget: {task_default_eur: 2, task_max_eur: 5, day_eur: 20, month_eur: 50}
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
		if got := d.Tools(tc.classes, false); !slices.Equal(got, tc.want) {
			t.Errorf("Tools(%v) = %v, want %v", tc.classes, got, tc.want)
		}
	}
	// a tool card's session never gets request_tool
	coder := d.Classes["coder"]
	coder.Tools[ToolRequestTool] = ToolCap{}
	if got := d.Tools([]string{"coder"}, false); !slices.Equal(got, []string{"replicate_predict", "request_tool", "web_scrape"}) {
		t.Errorf("a card's tools = %v", got)
	}
	if got := d.Tools([]string{"coder"}, true); !slices.Equal(got, []string{"replicate_predict", "web_scrape"}) || d.AllowsSessionTool([]string{"coder"}, true, ToolRequestTool) {
		t.Errorf("a tool card's tools = %v, want no request_tool", got)
	}
	// a card that continues a tool card carries its image and is one
	for _, tc := range []struct {
		source, image string
		want          bool
	}{{SourceToolRequest, "", true}, {SourceToolRequest, "video", true}, {"successor", "video", true}, {"successor", "", false}, {"", "", false}} {
		if got := ToolCard(tc.source, tc.image); got != tc.want {
			t.Errorf("ToolCard(%q, %q) = %v, want %v", tc.source, tc.image, got, tc.want)
		}
	}
	// task_costs is free: a class lists it with {} and gets the read
	d, err = Parse([]byte(strings.Replace(withTools, "      replicate_predict:", "      task_costs: {}\n      replicate_predict:", 1)))
	if err != nil {
		t.Fatalf("a coder class listing task_costs: %v", err)
	}
	if got := d.Tools([]string{"coder"}, false); !slices.Equal(got, []string{"replicate_predict", "task_costs", "web_scrape"}) {
		t.Errorf("a coder class listing task_costs: tools = %v", got)
	}
}

// request_cut and request_close are free tools a class lists without caps.
func TestRequestCutAndCloseAreFreeTools(t *testing.T) {
	for _, tool := range []string{ToolRequestCut, ToolRequestClose} {
		d, err := Parse([]byte(strings.Replace(withTools, "      replicate_predict:", "      "+tool+": {}\n      replicate_predict:", 1)))
		if err != nil {
			t.Fatalf("a coder class listing %s: %v", tool, err)
		}
		if got := d.Tools([]string{"coder"}, false); !slices.Equal(got, []string{"replicate_predict", tool, "web_scrape"}) {
			t.Fatalf("tools = %v, want %s among them", got, tool)
		}
	}
}

// A close's ask holds a reason and evidence of 1 to 4000 bytes each;
// anything else is refused with the bounds.
func TestCloseAskRefusal(t *testing.T) {
	const refusal = "reason and evidence (each 1 to 4000 bytes) are required"
	long := strings.Repeat("r", 4000)
	for name, tc := range map[string]struct {
		reason, evidence, want string
	}{
		"both at the bound": {long, long, ""},
		"no reason":         {"", "e", refusal},
		"no evidence":       {"r", "", refusal},
		"a long reason":     {long + "r", "e", refusal},
		"a long evidence":   {"r", long + "e", refusal},
	} {
		if got := CloseAskRefusal(tc.reason, tc.evidence); got != tc.want {
			t.Errorf("%s: refusal = %q, want %q", name, got, tc.want)
		}
	}
}

// A cut's ask holds a reason of 1 to 4000 bytes and 2 to 5 parts, each one
// line of 1 to 400 bytes without control characters; anything else is
// refused with the bounds.
func TestCutAskRefusal(t *testing.T) {
	const refusal = "reason (at most 4000 bytes) and 2 to 5 parts (each one line of at most 400 bytes without control characters) are required"
	five := []string{strings.Repeat("a", 400), strings.Repeat("b", 400), strings.Repeat("c", 400), strings.Repeat("d", 400), strings.Repeat("e", 400)}
	for name, tc := range map[string]struct {
		reason string
		parts  []string
		want   string
	}{
		"two parts":           {"a store and a UI", []string{"the store", "the UI"}, ""},
		"the bounds":          {strings.Repeat("r", 4000), five, ""},
		"a reason on lines":   {"a store\nand a UI", []string{"the store", "the UI"}, ""},
		"no reason":           {"", []string{"a", "b"}, refusal},
		"a long reason":       {strings.Repeat("r", 4001), []string{"a", "b"}, refusal},
		"one part":            {"r", []string{"a"}, refusal},
		"six parts":           {"r", []string{"a", "b", "c", "d", "e", "f"}, refusal},
		"an empty part":       {"r", []string{"a", ""}, refusal},
		"a long part":         {"r", []string{strings.Repeat("a", 401), "b"}, refusal},
		"a part on two lines": {"r", []string{"the\nstore", "b"}, refusal},
		"a part with a tab":   {"r", []string{"the\tstore", "b"}, refusal},
		"a part with a bell":  {"r", []string{"the store\u0007", "b"}, refusal},
	} {
		if got := CutAskRefusal(tc.reason, tc.parts); got != tc.want {
			t.Errorf("%s = %q, want %q", name, got, tc.want)
		}
	}
}

func TestToolCap(t *testing.T) {
	d, err := Parse([]byte(withTools))
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := d.ToolCap([]string{"coder"}, ToolWebScrape); !ok || c != (ToolCap{MaxRequests: 30, MaxEUR: 0.2}) {
		t.Fatalf("coder web_scrape = (%+v, %v)", c, ok)
	}
	// two classes: the most generous of each cap
	if c, ok := d.ToolCap([]string{"coder", "researcher"}, ToolWebScrape); !ok || c != (ToolCap{MaxRequests: 30, MaxEUR: 1}) {
		t.Fatalf("coder+researcher web_scrape = (%+v, %v)", c, ok)
	}
	if _, ok := d.ToolCap([]string{"researcher"}, ToolReplicate); ok {
		t.Fatal("researcher got replicate_predict")
	}
	if _, ok := d.ToolCap([]string{"coder"}, ToolFal); ok {
		t.Fatal("coder got fal_run, which the document does not list")
	}
	// task_costs is a free tool: the zero cap, and caps on it are refused
	free, err := Parse([]byte(strings.Replace(withTools, "      replicate_predict:", "      task_costs: {}\n      replicate_predict:", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := free.ToolCap([]string{"coder"}, ToolTaskCosts); !ok || c != (ToolCap{}) {
		t.Fatalf("coder task_costs = (%+v, %v), want the free tool's zero cap", c, ok)
	}
	if _, err := Parse([]byte(strings.Replace(withTools, "      replicate_predict:", "      task_costs: {max_requests: 3, max_eur: 1}\n      replicate_predict:", 1))); err == nil ||
		!strings.Contains(err.Error(), "tool task_costs is free") {
		t.Fatalf("caps on task_costs = %v, want the free refusal", err)
	}
}

// Hand-derived: cap 3 requests / 0.10 EUR, worst case 0.03.
func TestFitTool(t *testing.T) {
	r := HoldRequest{TaskID: "t", Kind: KindTool, Ref: ToolWebScrape, EUR: 0.03, Cap: ToolCap{MaxRequests: 3, MaxEUR: 0.1}}
	var ref *Refusal
	for name, tc := range map[string]struct {
		free     Free
		usedEUR  float64
		requests int
		want     string
	}{
		"fits":           {Free{Task: 1, Day: 1, Month: 1, Project: inf}, 0.07, 2, ""},
		"requests used":  {Free{Task: 1, Day: 1, Month: 1, Project: inf}, 0, 3, "refused_tool_requests"},
		"euros used":     {Free{Task: 1, Day: 1, Month: 1, Project: inf}, 0.071, 2, "refused_tool_eur"},
		"task headroom":  {Free{Task: 0.029, Day: 1, Month: 1, Project: inf}, 0, 0, "refused_budget"},
		"day headroom":   {Free{Task: 1, Day: 0.029, Month: 1, Project: inf}, 0, 0, "refused_day_cap"},
		"month headroom": {Free{Task: 1, Day: 1, Month: 0.029, Project: inf}, 0, 0, "refused_month_cap"},
		"exact headroom": {Free{Task: 0.03, Day: 0.03, Month: 0.03, Project: inf}, 0, 0, ""},
	} {
		h, err := FitTool(tc.free, tc.requests, tc.usedEUR, r)
		switch {
		case tc.want == "" && (err != nil || h.EUR != 0.03):
			t.Errorf("%s: (%+v, %v), want a hold of 0.03", name, h, err)
		case tc.want != "" && (!errors.As(err, &ref) || ref.Decision != tc.want):
			t.Errorf("%s: %v, want %s", name, err, tc.want)
		}
	}
}

// The refusal names the owner of the cap: the card for a session's call, the
// task for any other, and the fitting action.
func TestFitToolRefusalNamesItsOwner(t *testing.T) {
	free := Free{Task: 1, Day: 1, Month: 1, Project: inf}
	for _, tc := range []struct {
		session, requests, money string
	}{
		{"s1", "web_scrape: 3 of 3 calls used on this card: go on without it",
			"web_scrape: 0.08 EUR used and a worst case of 0.03 EUR exceed the cap of 0.10 EUR on this card by 0.01 EUR: go on without it"},
		{"", "web_scrape: 3 of 3 calls used on this task: go on without it",
			"web_scrape: 0.08 EUR used and a worst case of 0.03 EUR exceed the cap of 0.10 EUR on this task by 0.01 EUR: go on without it"},
	} {
		r := HoldRequest{TaskID: "t", Kind: KindTool, Ref: ToolWebScrape, Session: tc.session, EUR: 0.03, Cap: ToolCap{MaxRequests: 3, MaxEUR: 0.1}}
		_, err := FitTool(free, 3, 0, r)
		var ref *Refusal
		if !errors.As(err, &ref) || ref.Reason != tc.requests {
			t.Errorf("session %q requests: %v, want %q", tc.session, err, tc.requests)
		}
		_, err = FitTool(free, 2, 0.08, r)
		if !errors.As(err, &ref) || ref.Reason != tc.money {
			t.Errorf("session %q money: %v, want %q", tc.session, err, tc.money)
		}
	}
}

// A premium call under its cap also fits the premium month headroom, with its whole output or not
// at all. A call the premium headroom would clamp is refused with refused_premium_cap, which the
// gateway turns into a call on big.
func TestFitPremium(t *testing.T) {
	p := Price{In: 1e-6, Out: 4e-6, MaxOutput: 24576}
	r := HoldRequest{TaskID: "t", Kind: KindModel, Ref: "operator/premium", Bytes: 1000, Price: p}
	premium := func(eur float64) *float64 { return &eur }
	var ref *Refusal
	_, err := Fit(Free{Task: 1, Day: 1, Month: 1, Project: inf, Premium: premium(0.005)}, r)
	if !errors.As(err, &ref) || ref.Decision != RefusedPremiumCap || ref.Reason != "free headroom 0.01 EUR (task 1.00, day 1.00, month 1.00, premium 0.01) "+
		"fits 1000 output tokens after a request of 1000 bytes (at most 1000 prompt tokens), below the minimum call of 1024; "+
		"the premium cap budget.premium_month_eur in policy.yaml cannot pay for it" {
		t.Fatalf("premium headroom 0.005 = %v, want refused_premium_cap", err)
	}
	_, err = Fit(Free{Task: 1, Day: 1, Month: 1, Project: inf, Premium: premium(0.05)}, r)
	if !errors.As(err, &ref) || ref.Decision != RefusedPremiumCap || ref.Reason != "free headroom 0.05 EUR (task 1.00, day 1.00, month 1.00, premium 0.05) "+
		"fits 12250 of the call's 24576 output tokens after a request of 1000 bytes (at most 1000 prompt tokens); "+
		"the premium cap budget.premium_month_eur in policy.yaml cannot pay for it" {
		t.Fatalf("premium headroom 0.05 = %v, want refused_premium_cap for the clamped output", err)
	}
	if h, err := Fit(Free{Task: 1, Day: 1, Month: 1, Project: inf, Premium: premium(0.5)}, r); err != nil || h.MaxOut != 24576 || math.Abs(h.EUR-0.099304) > 1e-12 {
		t.Fatalf("premium headroom 0.5 = (%+v, %v), want 24576 output tokens held at 0.099304 EUR", h, err)
	}
	// a call that asks for 2000 tokens keeps them all at 0.05
	asks := r
	asks.WantOut = 2000
	if h, err := Fit(Free{Task: 1, Day: 1, Month: 1, Project: inf, Premium: premium(0.05)}, asks); err != nil || h.MaxOut != 2000 {
		t.Fatalf("premium headroom 0.05 asking 2000 = (%+v, %v), want the 2000 tokens", h, err)
	}
	// a smaller cap of another kind binds first and clamps as before
	if h, err := Fit(Free{Task: 1, Day: 0.05, Month: 1, Project: inf, Premium: premium(0.5)}, r); err != nil || h.MaxOut != 12250 {
		t.Fatalf("day headroom 0.05 under premium 0.5 = (%+v, %v), want 12250 output tokens", h, err)
	}
	// no premium figure: no premium bound
	if h, err := Fit(Free{Task: 0.05, Day: 1, Month: 1, Project: inf}, r); err != nil || h.MaxOut != 12250 {
		t.Fatalf("no premium bound = (%+v, %v), want the task's clamp to 12250", h, err)
	}
}

func TestFitResource(t *testing.T) {
	r := HoldRequest{TaskID: "t", Kind: KindResource, Ref: "server", EUR: 0.0384}
	h, err := FitResource(Free{Task: 0.05, Day: 1, Month: 1, Project: inf}, r)
	if err != nil || h.EUR != 0.0384 || h.Kind != KindResource {
		t.Fatalf("fit = %+v, %v", h, err)
	}
	var ref *Refusal
	if _, err := FitResource(Free{Task: 0.03, Day: 1, Month: 1, Project: inf}, r); !errors.As(err, &ref) || ref.Decision != "refused_budget" {
		t.Fatalf("task headroom 0.03 err = %v, want refused_budget", err)
	}
	if _, err := FitResource(Free{Task: 1, Day: 0.01, Month: 1, Project: inf}, r); !errors.As(err, &ref) || ref.Decision != "refused_day_cap" {
		t.Fatalf("day headroom 0.01 err = %v, want refused_day_cap", err)
	}
	// a reservation the month cannot fit leaves euros for smaller calls
	if _, err := FitResource(Free{Task: 1, Day: 1, Month: 0.0383, Project: inf}, r); !errors.As(err, &ref) || ref.Decision != "refused_month_cap" ||
		!strings.Contains(ref.Reason, "the reservation exceeds the month's remaining headroom (budget.month_eur)") || strings.Contains(ref.Reason, "is spent") {
		t.Fatalf("month headroom 0.0383 err = %v, want refused_month_cap: the reservation exceeds the month's remaining headroom", err)
	}
	tool := HoldRequest{Kind: KindTool, Ref: ToolWebScrape, EUR: 0.03}
	if _, err := FitResource(Free{Task: 1, Day: 1, Month: 0.029, Project: inf}, tool); !errors.As(err, &ref) ||
		!strings.Contains(ref.Reason, "the tool call's worst case exceeds the month's remaining headroom (budget.month_eur)") {
		t.Fatalf("tool call past the month = %v, want its own reason", err)
	}
	if _, err := Fit(Free{Task: 1, Day: 1, Month: 0.001, Project: inf}, HoldRequest{Price: Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}}); !errors.As(err, &ref) ||
		!strings.Contains(ref.Reason, "the month cap budget.month_eur in policy.yaml is spent") {
		t.Fatalf("model call past the month = %v, want the cap spent", err)
	}
	// the project's cap names the project's file; its figure shows only
	// under a cap
	project := HoldRequest{TaskID: "t", Kind: KindResource, Ref: "server", EUR: 0.0384, Project: "linkshort"}
	if _, err := FitResource(Free{Task: 1, Day: 1, Month: 1, Project: 0.0383}, project); !errors.As(err, &ref) || ref.Decision != RefusedProjectCap ||
		ref.Reason != "server: worst case 0.04 EUR exceeds the free headroom 0.04 EUR by less than 0.01 EUR (task 1.00, day 1.00, month 1.00, project 0.04); "+
			"the reservation exceeds the project's remaining month headroom (budget.month_eur in projects/linkshort.yaml), and only a human resets its count in the console's status panel or raises it by a commit" {
		t.Fatalf("reservation past the project's month = %v", err)
	}
	project.Kind, project.Ref = KindTool, ToolWebScrape
	if _, err := FitResource(Free{Task: 1, Day: 1, Month: 1, Project: 0.0383}, project); !errors.As(err, &ref) || ref.Decision != RefusedProjectCap ||
		!strings.HasSuffix(ref.Reason, "; the tool call's worst case exceeds the project's remaining month headroom (budget.month_eur in projects/linkshort.yaml), and only a human resets its count in the console's status panel or raises it by a commit") {
		t.Fatalf("tool call past the project's month = %v", err)
	}
	if _, err := Fit(Free{Task: 1, Day: 1, Month: 1, Project: 0.001}, HoldRequest{Price: Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}, Project: "linkshort"}); !errors.As(err, &ref) ||
		ref.Reason != "free headroom less than 0.01 EUR (task 1.00, day 1.00, month 1.00, project less than 0.01) fits 250 output tokens after a request of 0 bytes (at most 0 prompt tokens), below the minimum call of 1024; "+
			"the project cap budget.month_eur in projects/linkshort.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit" {
		t.Fatalf("model call past the project's month = %v", err)
	}
	if _, err := Fit(Free{Task: 0.001, Day: 1, Month: 1, Project: inf}, HoldRequest{Price: Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}}); !errors.As(err, &ref) ||
		ref.Reason != "free headroom less than 0.01 EUR (task less than 0.01, day 1.00, month 1.00) fits 250 output tokens after a request of 0 bytes (at most 0 prompt tokens), below the minimum call of 1024" {
		t.Fatalf("model call past the task's budget without a project cap = %v", err)
	}
}

var inf = math.Inf(1)

// An opening's hold sums its calls' holds as Fit prices them with the headroom unbounded, each at
// its own alias's rate. A call asking no limit takes the limit, and a limit lower than the ask caps
// the output tokens held.
func TestOpeningHoldSumsWhatTheHoldsTake(t *testing.T) {
	prices := map[string]Price{"big": {In: 3e-6, Out: 1.5e-5, MaxOutput: 32768}, "small": {In: 1e-6, Out: 4e-6, MaxOutput: 32768}}
	price := func(ref string) (Price, error) {
		if p, ok := prices[ref]; ok {
			return p, nil
		}
		return Price{}, fmt.Errorf("LiteLLM has no model %q", ref)
	}
	r := HoldRequest{Kind: KindModel}
	s1 := []OpeningCall{{Ref: "big", Bytes: 44342, WantOut: 24576}, {Ref: "small", Bytes: 7031, WantOut: 24576}}
	s2 := []OpeningCall{{Ref: "big", Bytes: 80000, WantOut: 24576}}
	if eur, calls, err := (Opening{Sessions: [][]OpeningCall{s1, s2}}).Hold(r, price); err != nil || !near(eur, 0.60864) || !reflect.DeepEqual(calls, s2) {
		t.Fatalf("hold = (%v, %v, %v), want s2's 0.60864", eur, calls, err)
	}
	unasked := Opening{Sessions: [][]OpeningCall{{{Ref: "big", Bytes: 1000}}}}
	if eur, _, err := unasked.Hold(r, price); err != nil || !near(eur, 0.49452) {
		t.Fatalf("hold of a call asking no limit = (%v, %v), want the limit's 0.49452", eur, err)
	}
	prices["big"] = Price{In: 3e-6, Out: 1.5e-5, MaxOutput: 8192}
	if eur, _, err := unasked.Hold(r, price); err != nil || !near(eur, 0.12588) {
		t.Fatalf("hold of a call asking no limit = (%v, %v), want 0.12588 under 8192", eur, err)
	}
	if eur, _, err := (Opening{Sessions: [][]OpeningCall{{{Ref: "big", Bytes: 1000, WantOut: 50000}}}}).Hold(r, price); err != nil || !near(eur, 0.12588) {
		t.Fatalf("hold of a call asking past the limit = (%v, %v), want 0.12588 under 8192", eur, err)
	}
	if _, _, err := (Opening{Sessions: [][]OpeningCall{s1, {{Ref: "unpriced", Bytes: 1000}}}}).Hold(r, price); err == nil || err.Error() != `LiteLLM has no model "unpriced"` {
		t.Fatalf("hold with an unpriced call = %v, want its price's error", err)
	}
	if eur, calls, err := (Opening{}).Hold(r, price); eur != 0 || calls != nil || err != nil {
		t.Fatalf("hold without a session = (%v, %v, %v), want none", eur, calls, err)
	}
}

func TestHeadroomBound(t *testing.T) {
	for _, tc := range []struct {
		task, day, month, project float64
		want                      float64
		bound                     string
	}{
		{1, 3, 2, inf, 1, "refused_budget"},
		{5, 1, 2, inf, 1, "refused_day_cap"},
		{5, 3, 2, inf, 2, "refused_month_cap"},
		{1, 1, 1, inf, 1, "refused_budget"},
		{2, 1, 1, inf, 1, "refused_day_cap"},
		{2, 2, 1, inf, 1, "refused_month_cap"},
		{2, 20, 50, 0.1, 0.1, "refused_project_cap"},
		{2, 20, 0.1, 0.1, 0.1, "refused_month_cap"},
		{0.1, 20, 50, 0.1, 0.1, "refused_budget"},
		{2, 20, 50, 0, 0, "refused_project_cap"},
	} {
		if got, bound := HeadroomBound(tc.task, tc.day, tc.month, tc.project); got != tc.want || bound != tc.bound {
			t.Errorf("HeadroomBound(%g, %g, %g, %g) = (%g, %s), want (%g, %s)", tc.task, tc.day, tc.month, tc.project, got, bound, tc.want, tc.bound)
		}
	}
}

func TestDayCapZeroStopsSpend(t *testing.T) {
	d, err := Parse([]byte(strings.Replace(valid, "day_eur: 20", "day_eur: 0", 1)))
	if err != nil || d.Budget.DayEUR != 0 {
		t.Fatalf("day_eur 0 = (%+v, %v), want a valid kill switch", d.Budget, err)
	}
	var r *Refusal
	if _, err := Fit(Free{Task: 1, Day: 0, Month: 1, Project: inf}, HoldRequest{Price: Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}}); !errors.As(err, &r) || r.Decision != "refused_day_cap" {
		t.Fatalf("Fit under a day cap of 0 = %v, want refused_day_cap", err)
	}
}

func TestMonthCapZeroStopsSpend(t *testing.T) {
	d, err := Parse([]byte(strings.Replace(valid, "month_eur: 50", "month_eur: 0", 1)))
	if err != nil || d.Budget.MonthEUR != 0 {
		t.Fatalf("month_eur 0 = (%+v, %v), want a valid kill switch", d.Budget, err)
	}
	var r *Refusal
	if _, err := Fit(Free{Task: 1, Day: 1, Month: 0, Project: inf}, HoldRequest{Price: Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}, WantOut: 1}); !errors.As(err, &r) || r.Decision != "refused_month_cap" {
		t.Fatalf("Fit under a month cap of 0 = %v, want refused_month_cap", err)
	}
	if _, err := FitResource(Free{Task: 1, Day: 1, Month: 0, Project: inf}, HoldRequest{EUR: 0.0001}); !errors.As(err, &r) || r.Decision != "refused_month_cap" {
		t.Fatalf("FitResource under a month cap of 0 = %v, want refused_month_cap", err)
	}
}

// Hand-derived: in 1e-6, out 4e-6 per token, 1000 input tokens cost 0.001.
func TestFit(t *testing.T) {
	p := Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}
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
			h, err := Fit(Free{Task: tc.task, Day: tc.day, Month: cmp.Or(tc.month, 5), Project: inf}, HoldRequest{Bytes: 1000, ImageTokens: tc.img, Price: pr, WantOut: tc.want})
			if tc.refused != "" {
				var r *Refusal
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

// An alias's output limit is the policy's, lowered by a smaller one its
// deployments publish; without the policy's, no call of it can be held,
// whatever its deployments publish.
func TestLimited(t *testing.T) {
	d, err := Parse([]byte(valid + "prices: {max_output_tokens: {big: 8192}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		alias     string
		published int
		want      int
		err       string
	}{
		{alias: "big", want: 8192},
		{alias: "big", published: 4096, want: 4096},
		{alias: "big", published: 32768, want: 8192},
		{alias: "small", published: 4096, err: "small has no output limit"},
	} {
		p, err := d.Limited(tc.alias, Price{In: 1e-6, Out: 4e-6, MaxOutput: tc.published})
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("Limited(%s, published %d) = (%+v, %v), want %q", tc.alias, tc.published, p, err, tc.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(p, Price{In: 1e-6, Out: 4e-6, MaxOutput: tc.want}) {
			t.Fatalf("Limited(%s, published %d) = (%+v, %v), want a limit of %d", tc.alias, tc.published, p, err, tc.want)
		}
	}
}

// Fit holds a request's tokens from the last call's measured ratio of prompt tokens to bytes, plus
// a margin. A cached prefix floor holds that part at the cache-read price and the rest at the input
// price. The first call of a task holds its bytes as tokens.
func TestFitCalibrated(t *testing.T) {
	p := Price{In: 0.30e-6, CacheRead: 0.03e-6, Out: 1.50e-6, MaxOutput: unbound}
	earlier := Usage{PromptTokens: 135000, CachedTokens: 131600, OutputTokens: 900, BodyBytes: 480000}
	free := Free{Task: 1, Day: 5, Month: 5, Project: inf}
	for _, tc := range []struct {
		name    string
		earlier Usage
		floor   float64
		want    float64
	}{
		{"a floor of the whole prefix keeps the cache-read price", earlier, 1, 0.02190103125},
		{"a floor above the whole prefix counts as the whole", earlier, 1.4, 0.02190103125},
		{"a floor of zero prices the prefix at the input price", earlier, 0, 0.05835103125},
		{"a floor of half prices half the prefix at the cache-read price", earlier, 0.5, 0.04012603125},
		{"the first call keeps the byte bound", Usage{}, 1, 0.154644},
		{"an earlier call without usage keeps the byte bound", Usage{BodyBytes: 480000}, 1, 0.154644},
	} {
		h, err := Fit(free, HoldRequest{Bytes: 495000, Earlier: tc.earlier, CacheFloor: tc.floor, Price: p, WantOut: 4096})
		if err != nil || h.MaxOut != 4096 || math.Abs(h.EUR-tc.want) > 1e-12 {
			t.Errorf("%s: Fit = (%+v, %v), want 4096 tokens for %v EUR", tc.name, h, err, tc.want)
		}
	}
	var r *Refusal
	free.Task = 0.015
	if _, err := Fit(free, HoldRequest{Bytes: 495000, Earlier: earlier, Price: p, WantOut: 4096}); !errors.As(err, &r) ||
		r.Reason != "free headroom 0.01 EUR (task 0.01, day 5.00, month 5.00) fits 0 output tokens after a request of 495000 bytes (about 139219 prompt tokens), below the minimum call of 1024" {
		t.Errorf("calibrated refusal = %v", err)
	}
	if _, err := Fit(free, HoldRequest{Bytes: 495000, Price: p, WantOut: 4096}); !errors.As(err, &r) ||
		r.Reason != "free headroom 0.01 EUR (task 0.01, day 5.00, month 5.00) fits 0 output tokens after a request of 495000 bytes (at most 495000 prompt tokens), below the minimum call of 1024" {
		t.Errorf("first-call refusal = %v", err)
	}
}

func TestParseModelInfo(t *testing.T) {
	body := `{"data":[
	 {"model_name":"small","model_info":{"input_cost_per_token":2.8e-7,"output_cost_per_token":4.2e-7,"cache_read_input_token_cost":2.8e-8,"cache_creation_input_token_cost":0.0,"max_output_tokens":8192,"search_context_cost_per_query":null}},
	 {"model_name":"small","model_info":{"input_cost_per_token":1.5e-7,"output_cost_per_token":4.7e-7,"cache_creation_input_token_cost":2e-7,"max_output_tokens":131072}},
	 {"model_name":"big","model_info":{"input_cost_per_token":1.4e-6,"output_cost_per_token":4.4e-6,"output_cost_per_reasoning_token":5e-6,"max_output_tokens":null}},
	 {"model_name":"long-context","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,
	   "input_cost_per_token_above_200k_tokens":3e-6,"output_cost_per_token_above_200k_tokens":6e-6,"output_cost_per_token_priority":7e-6}},
	 {"model_name":"tiered","model_info":{"input_cost_per_token":1e-7,"output_cost_per_token":1e-7,
	   "tiered_pricing":[{"range":[0,32000],"input_cost_per_token":1e-7,"output_cost_per_token":1e-7},
	                     {"range":[32000,256000],"input_cost_per_token":8e-7,"output_cost_per_token":9e-6,"cache_read_input_token_cost":1e-8}]}},
	 {"model_name":"cache-write","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"cache_creation_input_token_cost":1.25e-6}},
	 {"model_name":"per-query","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"input_cost_per_query":0.01}},
	 {"model_name":"off-peak","model_info":{"input_cost_per_token":3e-7,"output_cost_per_token":1.2e-6,"cache_read_input_token_cost":6e-9,"max_output_tokens":393216,
	   "off_peak_pricing":{"cache_read_input_token_cost":3e-9,"input_cost_per_token":1.5e-7,"output_cost_per_token":6e-7,
	     "windows":[{"hours_utc":["00:00-01:00","04:00-06:00","10:00-00:00"],"weekdays":[1,2,3,4,5]},{"hours_utc":"00:00-00:00","weekdays":[6,7]}]}}},
	 {"model_name":"off-peak-dearer","model_info":{"input_cost_per_token":1e-7,"output_cost_per_token":2e-7,
	   "off_peak_pricing":{"input_cost_per_token":4e-7,"output_cost_per_token":5e-7,"windows":[]}}},
	 {"model_name":"sonar","model_info":{"litellm_provider":"perplexity","input_cost_per_token":1e-6,"output_cost_per_token":1e-6,
	   "search_context_cost_per_query":{"search_context_size_low":0.005,"search_context_size_medium":0.008,"search_context_size_high":0.012}}},
	 {"model_name":"regional","model_info":{"litellm_provider":"vertex_ai","input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"regional_endpoint_uplift_multiplier":1.1}},
	 {"model_name":"residency","model_info":{"litellm_provider":"openai","input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"regional_processing_uplift_multiplier_eu":1.1},
	  "litellm_params":{"model":"openai/gpt-6.1-sol","data_residency":"eu"}},
	 {"model_name":"openai-tiers","model_info":{"litellm_provider":"openai","max_output_tokens":128000,
	   "input_cost_per_token":2e-6,"input_cost_per_token_above_272k_tokens":4e-6,"input_cost_per_token_priority":8e-6,"input_cost_per_token_batches":1e-6,
	   "cache_creation_input_token_cost":2.5e-6,"cache_creation_input_token_cost_above_12hr":5e-6,
	   "cache_read_input_token_cost":1e-7,"cache_read_input_token_cost_above_272k_tokens_ultrafast":1.2e-6,
	   "output_cost_per_token":1e-5,"output_cost_per_token_above_272k_tokens":1.5e-5,"output_cost_per_token_flex":5e-6,"output_cost_per_token_above_272k_tokens_ultrafast":9e-5,
	   "regional_processing_uplift_multiplier_eu":1.1,"regional_processing_uplift_multiplier_us":1.1,
	   "search_context_cost_per_query":{"search_context_size_low":0.01,"search_context_size_medium":0.01,"search_context_size_high":0.01}},
	  "litellm_params":{"model":"openai/gpt-6.1-sol"}},
	 {"model_name":"string-rates","model_info":{"litellm_provider":"openai","max_output_tokens":"128000",
		   "input_cost_per_token":2e-6,"input_cost_per_token_above_272k_tokens":"4e-6",
		   "cache_creation_input_token_cost":2.5e-6,"cache_creation_input_token_cost_above_272k_tokens":"5e-6",
		   "cache_read_input_token_cost":1e-7,"cache_read_input_token_cost_above_272k_tokens":"2e-7",
		   "output_cost_per_token":1e-5,"output_cost_per_token_above_272k_tokens":"1.5e-5"}},
		 {"model_name":"off-peak-flat","model_info":{"input_cost_per_token":3e-7,"output_cost_per_token":1.2e-6,
	   "off_peak_pricing":{"input_cost_per_token":5e-7,"output_cost_per_token":6e-7,"hours_utc":"16:30-00:30","weekday_timezone":"Asia/Shanghai"}}},
	 {"model_name":"off-peak-odd","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"off_peak_pricing":{"output_cost_per_second":1,"windows":[]}}},
	 {"model_name":"odd-tier","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"tiered_pricing":[{"output_cost_per_second":1}]}},
	 {"model_name":"own-rates","model_info":{"input_cost_per_token":3e-7,"output_cost_per_token":6e-7,"pricing_overrides":["input_cost_per_token","output_cost_per_token"]}},
	 {"model_name":"odd-overrides","model_info":{"input_cost_per_token":3e-7,"output_cost_per_token":6e-7,"pricing_overrides":{"input_cost_per_token":1e-9}}},
	 {"model_name":"half-priced","model_info":{"input_cost_per_token":1e-7,"output_cost_per_token":1e-7}},
	 {"model_name":"half-priced","model_info":{"input_cost_per_token":null,"output_cost_per_token":1e-7}},
	 {"model_name":"free","model_info":{"input_cost_per_token":0,"output_cost_per_token":0}},
	 {"model_name":"negative","model_info":{"input_cost_per_token":-1e-6,"output_cost_per_token":2e-6}},
	 {"model_name":"account","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"provider_account":"zai-coding","calls_in_flight":4}},
	 {"model_name":"account-too","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"provider_account":"zai-coding","calls_in_flight":3}},
	 {"model_name":"two-accounts","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"provider_account":"zai-coding"}},
	 {"model_name":"two-accounts","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"provider_account":"openai-main","calls_in_flight":"8"}},
	 {"model_name":"unbounded","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"provider_account":"dashscope","calls_in_flight":0}},
	 {"model_name":"odd-bound","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"provider_account":"zai-coding","calls_in_flight":2.5}},
	 {"model_name":"no-account","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"calls_in_flight":2}}]}`
	prices, unpriced, err := parseModelInfo([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Price{
		"small":           {In: 2.8e-7, CacheRead: 2e-7, Out: 4.7e-7, MaxOutput: 131072},
		"big":             {In: 1.4e-6, CacheRead: 1.4e-6, Out: 5e-6},
		"long-context":    {In: 3e-6, CacheRead: 3e-6, Out: 7e-6},
		"tiered":          {In: 8e-7, CacheRead: 1e-8, Out: 9e-6},
		"cache-write":     {In: 1.25e-6, CacheRead: 1.25e-6, Out: 2e-6},
		"off-peak":        {In: 3e-7, CacheRead: 6e-9, Out: 1.2e-6, MaxOutput: 393216},
		"off-peak-dearer": {In: 4e-7, CacheRead: 4e-7, Out: 5e-7},
		"off-peak-flat":   {In: 5e-7, CacheRead: 5e-7, Out: 1.2e-6},
		// LiteLLM from 1.108 names the rates a deployment sets itself
		"own-rates": {In: 3e-7, CacheRead: 3e-7, Out: 6e-7},
		// an OpenAI deployment without data_residency: the service tiers,
		// the batch API, the 12-hour cache, web search and the regional
		// uplifts bill no gateway call; the long-context rates do
		"openai-tiers": {In: 4e-6, CacheRead: 1e-7, Out: 1.5e-5, MaxOutput: 128000, Model: "openai/gpt-6.1-sol"},
		// LiteLLM's /model/info writes an OpenAI deployment's long-context
		// tiers and max_output_tokens as strings
		"string-rates": {In: 5e-6, CacheRead: 2e-7, Out: 1.5e-5, MaxOutput: 128000},
		// an account's bound is the smallest any deployment names for it,
		// so account takes account-too's 3
		"account":     {In: 1e-6, CacheRead: 1e-6, Out: 2e-6, InFlight: map[string]int{"zai-coding": 3}},
		"account-too": {In: 1e-6, CacheRead: 1e-6, Out: 2e-6, InFlight: map[string]int{"zai-coding": 3}},
		// the router may serve either deployment: a call takes a slot of both
		"two-accounts": {In: 1e-6, CacheRead: 1e-6, Out: 2e-6, InFlight: map[string]int{"zai-coding": 3, "openai-main": 8}},
		"unbounded":    {In: 1e-6, CacheRead: 1e-6, Out: 2e-6},
	}
	if !reflect.DeepEqual(prices, want) {
		t.Fatalf("prices = %+v, want %+v", prices, want)
	}
	for _, alias := range []string{"per-query", "odd-tier", "off-peak-odd", "odd-overrides", "sonar", "regional", "residency", "half-priced", "free", "negative", "odd-bound", "no-account"} {
		if !unpriced[alias] {
			t.Errorf("%s priced, want unpriced", alias)
		}
	}
}

func TestParseModelInfoWindow(t *testing.T) {
	body := `{"data":[
	 {"model_name":"glm","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"max_input_tokens":1000000}},
	 {"model_name":"glm","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"max_input_tokens":"991808"}},
	 {"model_name":"legacy","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"max_tokens":"1048576"}},
	 {"model_name":"sol","model_info":{"input_cost_per_token":2e-6,"output_cost_per_token":1e-5,"max_output_tokens":128000,"max_input_tokens":128000}},
	 {"model_name":"both","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"max_input_tokens":200000,"max_tokens":1048576}},
	 {"model_name":"one-knows","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"max_input_tokens":500000}},
	 {"model_name":"one-knows","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6}},
	 {"model_name":"none","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6}}]}`
	prices, _, err := parseModelInfo([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"glm":       991808, // the smallest window across the alias's deployments
		"legacy":    1048576,
		"sol":       128000,
		"both":      200000, // max_input_tokens over the legacy max_tokens
		"one-knows": 500000, // a deployment without a window does not lower it
		"none":      0,
	}
	for alias, w := range want {
		if prices[alias].Window != w {
			t.Errorf("%s window = %d, want %d", alias, prices[alias].Window, w)
		}
	}
}

// The price book reads the exact model each deployment names beside the rates. An alias whose
// deployments name different models answers them sorted and joined by " or ", and one that names
// none has no model.
func TestParseModelInfoModel(t *testing.T) {
	body := `{"data":[
	 {"model_name":"small","model_info":{"input_cost_per_token":1e-7,"output_cost_per_token":2e-7},"litellm_params":{"model":"zai/glm-5.3-flash"}},
	 {"model_name":"big","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6},"litellm_params":{"model":"zai/glm-5.3"}},
	 {"model_name":"big","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6},"litellm_params":{"model":"openai/gpt-x"}},
	 {"model_name":"big","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6},"litellm_params":{"model":"zai/glm-5.3"}},
	 {"model_name":"bare","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6}}]}`
	prices, _, err := parseModelInfo([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"small": "zai/glm-5.3-flash",
		"big":   "openai/gpt-x or zai/glm-5.3",
		"bare":  "",
	}
	for alias, model := range want {
		if prices[alias].Model != model {
			t.Errorf("%s model = %q, want %q", alias, prices[alias].Model, model)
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
	b := &PriceBook{BaseURL: srv.URL, MasterKey: "mk", TTL: time.Hour}
	ctx := context.Background()
	if p, err := b.Price(ctx, "a"); err != nil || !reflect.DeepEqual(p, Price{In: 1e-6, CacheRead: 1e-6, Out: 4e-6}) {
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
	b.at = time.Now().Add(-2 * time.Hour)
	if p, err := b.Price(ctx, "a"); err != nil || p.Out != 4e-6 || fetches != 2 {
		t.Fatalf("Price(a) after a failed refresh = (%+v, %v) after %d fetches", p, err, fetches)
	}
	b.at = time.Now().Add(-3 * time.Hour)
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
	if _, err := (&PriceBook{BaseURL: srv.URL, MasterKey: "mk"}).Price(ctx, "a"); err == nil {
		t.Fatal("a price without any table succeeded")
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
limits: {sessions: 3, agent_time: 20m, supervisor_calls: 3, supervisor_timeout: 6m, stronger_after: 1}
budget: {task_default_eur: 2, task_max_eur: 5, day_eur: 20, month_eur: 50}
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

// The card editor reads a card's case on the project's chat task, so the chat class takes the brief
// purpose with every class's supervisor alias. A card's own class takes only its own.
func TestPurposeModelsLetTheChatTaskBrief(t *testing.T) {
	d, err := Parse([]byte(withFactoryModels))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.PurposeModels([]string{ClassChat}, PurposeBrief); !reflect.DeepEqual(got, []string{Premium, "supervisor"}) {
		t.Fatalf("PurposeModels(chat, brief) = %v, want supervisor (coder) and premium", got)
	}
	if got := d.PurposeModels([]string{"researcher"}, PurposeBrief); got != nil {
		t.Fatalf("PurposeModels(researcher, brief) = %v, want none", got)
	}
}

// The rungs judge a card's case on the project's chat task, so its class takes the check-in purpose
// with every class's alias. A card's own class takes only its own.
func TestPurposeModelsLetTheChatTaskCheckin(t *testing.T) {
	d, err := Parse([]byte(withFactoryModels))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.PurposeModels([]string{ClassChat}, PurposeCheckin); !reflect.DeepEqual(got, []string{"checkin", "review-cheap"}) {
		t.Fatalf("PurposeModels(chat, checkin) = %v, want checkin (coder) and review-cheap (researcher), plain naming none", got)
	}
	if got := d.PurposeModels([]string{"coder"}, PurposeCheckin); !reflect.DeepEqual(got, []string{"checkin"}) {
		t.Fatalf("PurposeModels(coder, checkin) = %v, want checkin alone", got)
	}
	if got := d.FactoryModel([]string{ClassChat}, PurposeCheckin); got != "" {
		t.Fatalf("FactoryModel(chat, checkin) = %q, want none: the chat class has no check-in model of its own", got)
	}
}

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
		{[]string{"coder"}, PurposeReview, "big"},
		{[]string{"coder"}, PurposeSupervisor, "supervisor"},
		{[]string{"coder"}, PurposeGateSupervisor, "supervisor"},
		{[]string{"coder"}, PurposeAudit, "big"},
		{[]string{"coder"}, PurposeCheckin, "checkin"},
		{[]string{"researcher"}, PurposeCheckin, "review-cheap"},
		{[]string{"plain"}, PurposeCheckin, ""},
		{[]string{"researcher"}, PurposeAudit, ""},
		{[]string{"researcher", "coder"}, PurposeReview, "review-cheap"},
		{[]string{"researcher", "coder"}, PurposeSupervisor, "supervisor"},
		{[]string{"plain"}, PurposeReview, ""},
		{[]string{"coder"}, "session", ""},
		{nil, PurposeReview, ""},
		{[]string{"coder"}, PurposeOperator, ""},
		{[]string{ClassChat}, PurposeOperator, Big},
		{[]string{"coder"}, PurposeCompact, ""},
		{[]string{ClassChat}, PurposeCompact, Small},
		{[]string{"coder"}, PurposeDigest, Small},
		{[]string{"plain"}, PurposeDigest, Small},
		{[]string{ClassChat}, PurposeDigest, Small},
		{[]string{"coder"}, PurposeTitle, Small},
		{[]string{"planner"}, PurposeTitle, Small},
		{[]string{ClassChat}, PurposeTitle, Small},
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

// The chat's turns run on their own classes: model, mcp_model and wake_model, each absent key on
// model, and a project's chat block over the policy's. The operator purpose admits each of them on
// a chat task and none on a task that is no chat's.
func TestChatTurnModels(t *testing.T) {
	d, err := Parse([]byte(withFactoryModels + "chat: {model: premium, wake_model: small}\n"))
	if err != nil {
		t.Fatal(err)
	}
	c := d.ChatOf(ProjectConfig{})
	if got := []string{c.Model, c.MCPModel, c.WakeModel}; !reflect.DeepEqual(got, []string{Premium, Premium, Small}) {
		t.Fatalf("model, mcp_model, wake_model = %v, want premium, premium (absent: model), small", got)
	}
	if got := d.ChatOf(ProjectConfig{Chat: &ChatConfig{MCPModel: Big}}); got.MCPModel != Big || got.WakeModel != Small {
		t.Fatalf("a project's mcp_model: mcp_model %q, wake_model %q; want big over the policy's, small kept", got.MCPModel, got.WakeModel)
	}
	if got := d.PurposeModels([]string{ClassChat}, PurposeOperator); !reflect.DeepEqual(got, []string{Premium, Small}) {
		t.Fatalf("PurposeModels(chat, operator) = %v, want premium, small", got)
	}
	if got := d.FactoryModel([]string{ClassChat}, PurposeOperator); got != Premium {
		t.Fatalf("FactoryModel(chat, operator) = %q, want the member's own turn's premium", got)
	}
	if got := d.PurposeModels([]string{"coder"}, PurposeOperator); got != nil {
		t.Fatalf("PurposeModels(coder, operator) = %v, want none", got)
	}
	if got := d.PurposeModels([]string{"coder"}, PurposeReview); !reflect.DeepEqual(got, []string{"big", "premium"}) {
		t.Fatalf("PurposeModels(coder, review) = %v, want big and its ladder's premium", got)
	}
	// operator premium and small, compaction, digest and title small,
	// research big, the look the chat's vision model, and the rungs'
	// check-in aliases of the classes: coder's checkin and researcher's
	// review-cheap, and the card editor's: coder's supervisor
	if got := d.FactoryModels([]string{ClassChat}); !reflect.DeepEqual(got, []string{Big, "checkin", Premium, "review-cheap", Small, "supervisor", "vision"}) {
		t.Fatalf("FactoryModels(chat) = %v", got)
	}
	if _, err := Parse([]byte(withFactoryModels + "chat: {wake_model: vision}\n")); err == nil || !strings.Contains(err.Error(), `chat.wake_model "vision": want one of [big small premium]`) {
		t.Fatalf("a wake_model no chat class: %v", err)
	}
	if _, err := Parse([]byte(withFactoryModels + "chat: {mcp_model: vision}\n")); err == nil || !strings.Contains(err.Error(), `chat.mcp_model "vision": want one of [big small premium]`) {
		t.Fatalf("an mcp_model no chat class: %v", err)
	}
}

// A card's budget is the one its filer asked for, else its track's: the
// plan_eur for a plan card, task_default_eur for any other, and
// task_default_eur for a plan card under a policy without plan_eur; the
// project's card maximum and the policy's task maximum bound it.
func TestCardBudget(t *testing.T) {
	b := Budget{TaskDefaultEUR: 3, PlanEUR: 7, TaskMaxEUR: 15}
	for _, tc := range []struct {
		b         Budget
		p         *ProjectBudget
		track     string
		requested float64
		want      float64
	}{
		{b, nil, TrackDirect, 0, 3},
		{b, nil, TrackPlan, 0, 7},
		{b, nil, "", 0, 3},
		{b, nil, TrackDirect, 9, 9},
		{b, nil, TrackPlan, 20, 15},
		{b, &ProjectBudget{TaskMaxEUR: 6}, TrackPlan, 0, 6},
		{b, &ProjectBudget{TaskMaxEUR: 6}, TrackDirect, 0, 3},
		{b, &ProjectBudget{TaskMaxEUR: 6}, TrackDirect, 8, 6},
		{Budget{TaskDefaultEUR: 5, TaskMaxEUR: 15}, nil, TrackPlan, 0, 5},
	} {
		if got := CardBudget(tc.b, tc.p, tc.track, tc.requested); got != tc.want {
			t.Errorf("CardBudget(%+v, %+v, %q, %g) = %g, want %g", tc.b, tc.p, tc.track, tc.requested, got, tc.want)
		}
	}
}

// A tracks block names both values, each positive; without one the
// policy takes DefaultTrackValues: 600 lines for a direct card and 20
// minutes for each planner session, and a planning run's bound holds
// four such sessions, each with its 2-minute start, and a minute.
func TestTracksBlock(t *testing.T) {
	d, err := Parse([]byte(withFactoryModels + "tracks: {direct: {line_bound: 450}, plan: {session_time: 25m}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := TrackValues{Direct: DirectTrack{LineBound: 450}, Plan: PlanTrack{SessionTime: 25 * time.Minute}}
	if got := d.TrackValuesOf(); got != want {
		t.Errorf("TrackValuesOf = %+v, want %+v", got, want)
	}
	if got := d.Bound("RunPlan"); got != 109*time.Minute {
		t.Errorf("Bound(RunPlan) = %v, want 4 sessions of 25m and 2m start each, plus a minute", got)
	}
	if _, err := Parse([]byte(withFactoryModels + "tracks: {direct: {line_bound: 0}, plan: {session_time: 25m}}\n")); err == nil || !strings.Contains(err.Error(), "must be positive") {
		t.Errorf("a line bound of 0 = %v, want the positive refusal", err)
	}
	plain, err := Parse([]byte(withFactoryModels))
	if err != nil {
		t.Fatal(err)
	}
	if got := plain.TrackValuesOf(); got != DefaultTrackValues || got.Direct.LineBound != 600 || got.Plan.SessionTime != 20*time.Minute {
		t.Errorf("TrackValuesOf without a block = %+v, want 600 lines and 20m", got)
	}
	if got := plain.Bound("RunPlan"); got != 89*time.Minute {
		t.Errorf("Bound(RunPlan) = %v, want 4 sessions of 20m and 2m start each, plus a minute", got)
	}
	if _, err := Parse([]byte(strings.Replace(withFactoryModels, "task_max_eur: 5,", "task_max_eur: 5, plan_eur: 6,", 1))); err == nil || !strings.Contains(err.Error(), "budget.plan_eur 6") {
		t.Errorf("plan_eur over task_max_eur = %v, want its refusal", err)
	}
	// a block without plan, as the policy holds it before the plan track's
	// time lands, reads the default 20m; a negative time is refused
	direct, err := Parse([]byte(withFactoryModels + "tracks: {direct: {line_bound: 450}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := direct.TrackValuesOf(); got.Direct.LineBound != 450 || got.Plan.SessionTime != 20*time.Minute {
		t.Errorf("TrackValuesOf of a direct block alone = %+v, want 450 lines and 20m", got)
	}
	if _, err := Parse([]byte(withFactoryModels + "tracks: {direct: {line_bound: 450}, plan: {session_time: -1m}}\n")); err == nil || !strings.Contains(err.Error(), "must not be negative") {
		t.Errorf("a negative session time = %v, want its refusal", err)
	}
}

func TestSessionFloorByRung(t *testing.T) {
	b := Budget{SessionFloorCheapEUR: 0.3, SessionFloorFrontierEUR: 0.6}
	if b.SessionFloor(false) != 0.3 || b.SessionFloor(true) != 0.6 {
		t.Fatalf("floors = %g, %g, want 0.3 on cheap and 0.6 on frontier", b.SessionFloor(false), b.SessionFloor(true))
	}
	if (Budget{}).SessionFloor(true) != 0 {
		t.Fatal("an absent floor asks nothing")
	}
}

// Absent bounds are the defaults; a bounds section overrides per key and
// its default covers the activities without a key of their own.
func TestBounds(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]time.Duration{
		"RunSession": 21 * time.Minute, "WaitChecks": 50 * time.Minute, "GateReproduction": 15 * time.Minute,
		"ModelReview": 20 * time.Minute, "GateAudit": 20 * time.Minute, "Merge": 90 * time.Second, "GatePolicy": 2 * time.Minute,
		"Finish": 2 * time.Minute, "SuperviseGate": 8 * time.Minute,
	} {
		if got := d.Bound(name); got != want {
			t.Errorf("default Bound(%s) = %s, want %s", name, got, want)
		}
	}
	// a session outlives a large card's agent time by a minute, the gate
	// supervisor its call's timeout by two, the review its three calls' by
	// two
	d.Limits.AgentTime, d.Limits.SupervisorTimeout = 30*time.Minute, 10*time.Minute
	if got := d.Bound("RunSession"); got != 31*time.Minute {
		t.Errorf("Bound(RunSession) under agent_time 30m = %s, want 31m", got)
	}
	if got := d.Bound("SuperviseGate"); got != 12*time.Minute {
		t.Errorf("Bound(SuperviseGate) under supervisor_timeout 10m = %s, want 12m", got)
	}
	if got := d.Bound("ModelReview"); got != 32*time.Minute {
		t.Errorf("Bound(ModelReview) under supervisor_timeout 10m = %s, want 32m", got)
	}
	// the model review and the audit follow the parts their diff reads in
	// (PartsBound): at supervisor_timeout 6m one part trips at 8m, two at
	// 14m, three at Bound's 20m; parts change no other activity's
	d.Limits.SupervisorTimeout = 6 * time.Minute
	for _, tc := range []struct {
		name  string
		parts int
		want  time.Duration
	}{{"ModelReview", 1, 8 * time.Minute}, {"GateAudit", 2, 14 * time.Minute}, {"ModelReview", 3, 20 * time.Minute}, {"WaitChecks", 1, 50 * time.Minute}} {
		if got := d.PartsBound(tc.name, tc.parts); got != tc.want {
			t.Errorf("PartsBound(%s, %d) = %s, want %s", tc.name, tc.parts, got, tc.want)
		}
	}
	// a review the policy bounds itself keeps that bound, whatever its parts
	if b, err := Parse([]byte(valid + "bounds: {ModelReview: 900}\n")); err != nil || b.PartsBound("ModelReview", 1) != 15*time.Minute {
		t.Errorf("PartsBound(ModelReview, 1) under bounds.ModelReview 900 = %s (%v), want 15m", b.PartsBound("ModelReview", 1), err)
	}
	// the checks wait reads its bound from the waits row waits.checks, not
	// from the bounds defaults; an explicit bounds: WaitChecks overrides it
	if w, err := Parse([]byte(valid + "waits: {checks: 12m}\n")); err != nil || w.Bound("WaitChecks") != 12*time.Minute {
		t.Errorf("Bound(WaitChecks) under waits.checks 12m = %s (%v), want 12m", w.Bound("WaitChecks"), err)
	}
	d, err = Parse([]byte(valid + "bounds: {WaitChecks: 900, default: 60}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]time.Duration{
		"WaitChecks": 15 * time.Minute, "RunSession": 21 * time.Minute, "GatePolicy": time.Minute, "Finish": time.Minute,
	} {
		if got := d.Bound(name); got != want {
			t.Errorf("Bound(%s) = %s, want %s", name, got, want)
		}
	}
}

// A sizing is a label call and its answer ladder, bound as the gate
// supervisor's call is: its timeout plus two minutes, whatever the agent
// time.
func TestTrackStepIsBoundLikeTheGateSupervisor(t *testing.T) {
	var d Document
	d.Limits.AgentTime, d.Limits.SupervisorTimeout = 10*time.Minute, 3*time.Minute
	if got := d.Bound("SizeCard"); got != 5*time.Minute {
		t.Fatalf("Bound(SizeCard) under supervisor_timeout 3m = %s, want 5m", got)
	}
}

func TestBoundsRejects(t *testing.T) {
	for name, tc := range map[string]struct{ bounds, want string }{
		"unknown activity": {"{RunSesion: 60}", `bounds: unknown activity "RunSesion"`},
		"zero seconds":     {"{Merge: 0}", "bounds.Merge must be a positive number of seconds"},
		"negative default": {"{default: -5}", "bounds.default must be a positive number of seconds"},
		"not seconds":      {"{Merge: 5m}", "policy:"},
		"not a map":        {"[RunSession]", "policy:"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(valid + "bounds: " + tc.bounds + "\n"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestDetectors(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Detector(DetectorNoWrite); got != 5*time.Minute {
		t.Errorf("default no_write = %s, want 5m", got)
	}
	d, err = Parse([]byte(valid + "supervisor: {no_write: 60}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Detector(DetectorNoWrite); got != time.Minute {
		t.Errorf("no_write = %s, want 1m", got)
	}
}

// The stall detector and the open-call bound are policy detectors beside
// no_write: silence for no_progress trips, unless a tool call is open and
// younger than open_call.
func TestStallDetectors(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Detector(DetectorNoProgress); got != 5*time.Minute {
		t.Errorf("default no_progress = %s, want 5m", got)
	}
	if got := d.Detector(DetectorOpenCall); got != 15*time.Minute {
		t.Errorf("default open_call = %s, want 15m", got)
	}
	d, err = Parse([]byte(valid + "supervisor: {no_progress: 120, open_call: 600}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Detector(DetectorNoProgress) != 2*time.Minute || d.Detector(DetectorOpenCall) != 10*time.Minute {
		t.Errorf("no_progress = %s, open_call = %s, want 2m and 10m", d.Detector(DetectorNoProgress), d.Detector(DetectorOpenCall))
	}
}

// A policy without limits.steps, and a version pinned before the key
// existed, cap a session at DefaultSteps.
func TestStepCap(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Limits.StepCap(); got != 200 {
		t.Errorf("default step cap = %d, want 200", got)
	}
	d, err = Parse([]byte(strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, steps: 40}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Limits.StepCap(); got != 40 {
		t.Errorf("step cap = %d, want 40", got)
	}
	var pinned Limits
	if err := json.Unmarshal([]byte(`{"sessions":3,"agent_time":"20m0s","supervisor_calls":3,"supervisor_timeout":"6m0s","stronger_after":1}`), &pinned); err != nil {
		t.Fatal(err)
	}
	if got := pinned.StepCap(); got != 200 {
		t.Errorf("pinned version without steps: step cap = %d, want 200", got)
	}
}

// A policy without limits.gate_reserve_eur, and a version pinned before
// the key existed, hold DefaultGateReserveEUR out of a card's sessions.
func TestGateReserve(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Limits.GateReserve(); got != DefaultGateReserveEUR {
		t.Errorf("default gate reserve = %g, want %g", got, DefaultGateReserveEUR)
	}
	d, err = Parse([]byte(strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, gate_reserve_eur: 0.4}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Limits.GateReserve(); got != 0.4 {
		t.Errorf("gate reserve = %g, want 0.4", got)
	}
	var pinned Limits
	if err := json.Unmarshal([]byte(`{"sessions":3,"agent_time":"20m0s","supervisor_calls":3,"supervisor_timeout":"6m0s","stronger_after":1}`), &pinned); err != nil {
		t.Fatal(err)
	}
	if got := pinned.GateReserve(); got != DefaultGateReserveEUR {
		t.Errorf("pinned version without gate_reserve_eur: gate reserve = %g, want %g", got, DefaultGateReserveEUR)
	}
	negative := strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, gate_reserve_eur: -0.1}", 1)
	if err := resolvedSchema(t, "policy.schema.json").Validate(yamlInstance(t, []byte(negative))); err == nil {
		t.Error("negative gate_reserve_eur: the schema accepts it, want a minimum of 0")
	}
	d, err = Parse([]byte(negative))
	if err == nil || !strings.Contains(err.Error(), "limits.gate_reserve_eur must not be negative") {
		t.Errorf("negative gate_reserve_eur: error = %v, want refusal naming limits.gate_reserve_eur", err)
	}
}

// A policy without the nudge keys, and a version pinned before they
// existed, nudge once after three identical calls in a row.
func TestNudge(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if after, nudges := d.Limits.Nudge(); after != 3 || nudges != 1 {
		t.Errorf("default nudge = %d after, %d nudges, want 3, 1", after, nudges)
	}
	d, err = Parse([]byte(strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, nudge_after: 5, nudges: 2, same_call: 6}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if after, nudges := d.Limits.Nudge(); after != 5 || nudges != 2 {
		t.Errorf("nudge = %d after, %d nudges, want 5, 2", after, nudges)
	}
	var pinned Limits
	if err := json.Unmarshal([]byte(`{"sessions":3,"agent_time":"20m0s","supervisor_calls":3,"supervisor_timeout":"6m0s","stronger_after":1,"steps":200}`), &pinned); err != nil {
		t.Fatal(err)
	}
	if after, nudges := pinned.Nudge(); after != 3 || nudges != 1 {
		t.Errorf("pinned version without the nudge keys: %d after, %d nudges, want 3, 1", after, nudges)
	}
	if got := pinned.SameCallAfter(); got != 4 {
		t.Errorf("pinned version without same_call: %d, want 4", got)
	}
	d, err = Parse([]byte(strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, nudge_after: 5, same_call: 6}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Limits.SameCallAfter(); got != 6 {
		t.Errorf("same_call = %d, want 6", got)
	}
}

func TestDetectorsRejects(t *testing.T) {
	for name, tc := range map[string]struct{ section, want string }{
		"dropped detector": {"{no_commit: 60}", `supervisor: unknown detector "no_commit" (known: no_progress no_write open_call)`},
		"zero seconds":     {"{no_write: 0}", "supervisor.no_write must be a positive number of seconds"},
		"negative":         {"{no_write: -1}", "supervisor.no_write must be a positive number of seconds"},
		"not seconds":      {"{no_write: 15m}", "policy:"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(valid + "supervisor: " + tc.section + "\n"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// request_info is a free tool a class allows by listing it without caps.
func TestRequestInfoIsAFreeTool(t *testing.T) {
	d, err := Parse([]byte(strings.Replace(withTools, "      replicate_predict:", "      request_info: {}\n      replicate_predict:", 1)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !d.AllowsTool([]string{"coder"}, ToolRequestInfo) || d.AllowsTool([]string{"researcher"}, ToolRequestInfo) {
		t.Fatal("request_info: want allowed for coder only")
	}
}

func ptr[T any](v T) *T { return &v }

// TimeOf resolves agent_time and check_in field by field, the most
// specific level that sets a field winning: project over process over
// class over limits.
func TestTimeMostSpecificWins(t *testing.T) {
	d := Document{Limits: Limits{AgentTime: 20 * time.Minute}, Classes: map[string]Class{
		"coder": {Time: &Time{AgentTime: 2 * time.Hour, CheckIn: ptr(45 * time.Minute)}},
	}}
	process := Process{Time: &Time{AgentTime: 3 * time.Hour}}
	project := ProjectConfig{Time: &Time{AgentTime: 90 * time.Minute, CheckIn: ptr(30 * time.Minute)}}

	if agentTime, checkIn := d.TimeOf("coder", process, project); agentTime != 90*time.Minute || checkIn != 30*time.Minute {
		t.Errorf("class+process+project: TimeOf = %s, %s, want 90m, 30m", agentTime, checkIn)
	}
	if agentTime, checkIn := d.TimeOf("coder", process, ProjectConfig{}); agentTime != 3*time.Hour || checkIn != 45*time.Minute {
		t.Errorf("without project: TimeOf = %s, %s, want 3h, 45m", agentTime, checkIn)
	}
	if agentTime, checkIn := d.TimeOf("coder", Process{}, ProjectConfig{}); agentTime != 2*time.Hour || checkIn != 45*time.Minute {
		t.Errorf("without process and project: TimeOf = %s, %s, want 2h, 45m", agentTime, checkIn)
	}
	if agentTime, checkIn := d.TimeOf("researcher", Process{}, ProjectConfig{}); agentTime != 20*time.Minute || checkIn != 0 {
		t.Errorf("class without Time: TimeOf = %s, %s, want the limits, 20m, 0", agentTime, checkIn)
	}
	// The process shortens agent_time below the class's check_in without
	// overriding check_in itself: a check-in that would land at or after
	// the session's own deadline is no check-in.
	if agentTime, checkIn := d.TimeOf("coder", Process{Time: &Time{AgentTime: 30 * time.Minute}}, ProjectConfig{}); agentTime != 30*time.Minute || checkIn != 0 {
		t.Errorf("check_in past agent_time: TimeOf = %s, %s, want 30m, 0", agentTime, checkIn)
	}
}

// agent_time lies between 1m and 72h, check_in is 0 (no check-in) or
// between 10m and agent_time (when both are set).
func TestTimeValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		time Time
		ok   bool
	}{
		"unset":                     {Time{}, true},
		"agent_time 1m":             {Time{AgentTime: time.Minute}, true},
		"agent_time 72h":            {Time{AgentTime: 72 * time.Hour}, true},
		"agent_time 72h1m refused":  {Time{AgentTime: 72*time.Hour + time.Minute}, false},
		"agent_time under 1m":       {Time{AgentTime: 30 * time.Second}, false},
		"check_in 0 accepted":       {Time{CheckIn: ptr(time.Duration(0))}, true},
		"check_in 5m refused":       {Time{CheckIn: ptr(5 * time.Minute)}, false},
		"check_in 10m":              {Time{CheckIn: ptr(10 * time.Minute)}, true},
		"check_in above agent_time": {Time{AgentTime: 10 * time.Minute, CheckIn: ptr(20 * time.Minute)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.time.validate(); tc.ok != (err == nil) {
				t.Fatalf("validate() = %v, want ok=%v", err, tc.ok)
			}
		})
	}
	base := Limits{Sessions: 1, AgentTime: 20 * time.Minute, SupervisorCalls: 1, SupervisorTimeout: time.Minute}
	for name, tc := range map[string]struct {
		limits Limits
		ok     bool
	}{
		"valid":                {base, true},
		"agent_time 72h1m":     {func() Limits { l := base; l.AgentTime = 72*time.Hour + time.Minute; return l }(), false},
		"check_in 0":           {func() Limits { l := base; l.CheckIn = 0; return l }(), true},
		"check_in 5m":          {func() Limits { l := base; l.CheckIn = 5 * time.Minute; return l }(), false},
		"review_diff_kib 0":    {func() Limits { l := base; l.ReviewDiffKiB = 0; return l }(), true},
		"review_diff_kib 47":   {func() Limits { l := base; l.ReviewDiffKiB = 47; return l }(), false},
		"review_diff_kib 48":   {func() Limits { l := base; l.ReviewDiffKiB = 48; return l }(), true},
		"review_diff_kib 1024": {func() Limits { l := base; l.ReviewDiffKiB = 1024; return l }(), true},
		"review_diff_kib 1025": {func() Limits { l := base; l.ReviewDiffKiB = 1025; return l }(), false},

		"checkin_calls 0":             {func() Limits { l := base; l.CheckinCalls = 0; return l }(), true},
		"checkin_calls -1":            {func() Limits { l := base; l.CheckinCalls = -1; return l }(), false},
		"checkin_calls 1":             {func() Limits { l := base; l.CheckinCalls = 1; return l }(), true},
		"checkin_calls 48":            {func() Limits { l := base; l.CheckinCalls = 48; return l }(), true},
		"checkin_calls 49":            {func() Limits { l := base; l.CheckinCalls = 49; return l }(), false},
		"checkin_tail_kib 0":          {func() Limits { l := base; l.CheckinTailKiB = 0; return l }(), true},
		"checkin_tail_kib 3":          {func() Limits { l := base; l.CheckinTailKiB = 3; return l }(), false},
		"checkin_tail_kib 4":          {func() Limits { l := base; l.CheckinTailKiB = 4; return l }(), true},
		"checkin_tail_kib 64":         {func() Limits { l := base; l.CheckinTailKiB = 64; return l }(), true},
		"checkin_tail_kib 65":         {func() Limits { l := base; l.CheckinTailKiB = 65; return l }(), false},
		"checkin_handover_chars 0":    {func() Limits { l := base; l.CheckinHandoverChars = 0; return l }(), true},
		"checkin_handover_chars 199":  {func() Limits { l := base; l.CheckinHandoverChars = 199; return l }(), false},
		"checkin_handover_chars 200":  {func() Limits { l := base; l.CheckinHandoverChars = 200; return l }(), true},
		"checkin_handover_chars 8000": {func() Limits { l := base; l.CheckinHandoverChars = 8000; return l }(), true},
		"checkin_handover_chars 8001": {func() Limits { l := base; l.CheckinHandoverChars = 8001; return l }(), false},
		"checkin_sessions 0":          {func() Limits { l := base; l.CheckinSessions = 0; return l }(), true},
		"checkin_sessions -1":         {func() Limits { l := base; l.CheckinSessions = -1; return l }(), false},
		"checkin_sessions 1":          {func() Limits { l := base; l.CheckinSessions = 1; return l }(), true},
		"checkin_sessions 3":          {func() Limits { l := base; l.CheckinSessions = 3; return l }(), true},
		"checkin_sessions 4":          {func() Limits { l := base; l.CheckinSessions = 4; return l }(), false},
	} {
		t.Run("limits "+name, func(t *testing.T) {
			if err := tc.limits.validate(); tc.ok != (err == nil) {
				t.Fatalf("validate() = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestReviewDiffBytes(t *testing.T) {
	if got := (Limits{}).ReviewDiffBytes(); got != 48<<10 {
		t.Fatalf("absent = %d, want 49152", got)
	}
	if got := (Limits{ReviewDiffKiB: 256}).ReviewDiffBytes(); got != 256<<10 {
		t.Fatalf("256 KiB = %d, want 262144", got)
	}
}

// The check-in agent's five limits: absent keys read their defaults, of a
// policy without them and of a version pinned before they existed.
func TestCheckinLimits(t *testing.T) {
	for _, tc := range []struct {
		name         string
		limits       Limits
		wantCap      int
		wantTail     int
		wantHandover int
		wantSessions int
	}{
		{"checkin defaults", Limits{}, 20, 24576, 2000, 1},
		{"checkin set", Limits{CheckinCalls: 20, CheckinTailKiB: 32, CheckinHandoverChars: 4000, CheckinSessions: 2}, 20, 32768, 4000, 2},
	} {
		if got := tc.limits.CheckinCallCap(); got != tc.wantCap {
			t.Errorf("%s: CheckinCallCap = %d, want %d", tc.name, got, tc.wantCap)
		}
		if got := tc.limits.CheckinTailBytes(); got != tc.wantTail {
			t.Errorf("%s: CheckinTailBytes = %d, want %d", tc.name, got, tc.wantTail)
		}
		if got := tc.limits.CheckinHandoverCap(); got != tc.wantHandover {
			t.Errorf("%s: CheckinHandoverCap = %d, want %d", tc.name, got, tc.wantHandover)
		}
		if got := tc.limits.CheckinSessionCount(); got != tc.wantSessions {
			t.Errorf("%s: CheckinSessionCount = %d, want %d", tc.name, got, tc.wantSessions)
		}
	}
}

// The check-in's time cap fits the calls it allows: without limits.checkin_time each of
// limits.checkin_calls gets 90 seconds. The default 20 calls get 30 minutes, no cap passes 30
// minutes, and limits.checkin_time overrides it.
func TestCheckinTimeCapFitsTheCallCap(t *testing.T) {
	for name, tc := range map[string]struct {
		limits Limits
		want   time.Duration
	}{
		"the default calls":   {Limits{}, 30 * time.Minute},
		"6 calls":             {Limits{CheckinCalls: 6}, 9 * time.Minute},
		"48 calls":            {Limits{CheckinCalls: 48}, 30 * time.Minute},
		"checkin_time is set": {Limits{CheckinCalls: 6, CheckinTime: 5 * time.Minute}, 5 * time.Minute},
	} {
		if got := tc.limits.CheckinTimeCap(); got != tc.want {
			t.Errorf("%s: CheckinTimeCap = %s, want %s", name, got, tc.want)
		}
	}
}

func TestLimitsStopValues(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	l := d.Limits
	if l.WarnShare() != 0.80 || l.PlanWarnShare() != 0.67 || l.NoPushShare() != 0.60 {
		t.Errorf("defaults = %v %v %v, want 0.8 0.67 0.6", l.WarnShare(), l.PlanWarnShare(), l.NoPushShare())
	}
	d, err = Parse([]byte(strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, warn_at: 75, plan_warn_at: 50, no_push_spend: 40}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	l = d.Limits
	if l.WarnShare() != 0.75 || l.PlanWarnShare() != 0.50 || l.NoPushShare() != 0.40 {
		t.Errorf("set = %v %v %v, want 0.75 0.5 0.4", l.WarnShare(), l.PlanWarnShare(), l.NoPushShare())
	}
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	var back Limits
	if err := json.Unmarshal(b, &back); err != nil || back != l {
		t.Errorf("json round trip = (%+v, %v), want %+v", back, err, l)
	}
	var pinned Limits
	if err := json.Unmarshal([]byte(`{"sessions":3,"agent_time":"20m0s","supervisor_calls":3,"supervisor_timeout":"6m0s","stronger_after":1,"steps":200}`), &pinned); err != nil {
		t.Fatal(err)
	}
	if pinned.WarnShare() != 0.80 {
		t.Errorf("pinned version without the keys: %v, want the default", pinned.WarnShare())
	}
}

func TestLimitsStopValuesAreBounded(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		mutate func(*Limits)
		want   string
	}{
		"warn_at 100":       {func(l *Limits) { l.WarnAt = 100 }, "limits.warn_at must lie between 1 and 99 percent when set in policy.yaml (0 means absent, as in a version pinned before the key), is 100"},
		"plan_warn_at -1":   {func(l *Limits) { l.PlanWarnAt = -1 }, "limits.plan_warn_at must lie between 1 and 99 percent when set in policy.yaml (0 means absent, as in a version pinned before the key), is -1"},
		"no_push_spend 100": {func(l *Limits) { l.NoPushSpend = 100 }, "limits.no_push_spend must lie between 1 and 99 percent when set in policy.yaml (0 means absent, as in a version pinned before the key), is 100"},
	} {
		l := d.Limits
		tc.mutate(&l)
		if err := l.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: validate = %v, want %q", name, err, tc.want)
		}
	}
	for doc, want := range map[string]string{
		"warn_at: 0":         "properties/warn_at: minimum: 0/1 is less than 1",
		"plan_warn_at: 0":    "properties/plan_warn_at: minimum: 0/1 is less than 1",
		"no_push_spend: 0":   "properties/no_push_spend: minimum: 0/1 is less than 1",
		"no_push_spend: 100": "limits.no_push_spend must lie between 1 and 99 percent when set in policy.yaml (0 means absent, as in a version pinned before the key), is 100",
	} {
		_, err := Parse([]byte(strings.Replace(valid, "stronger_after: 1}", "stronger_after: 1, "+doc+"}", 1)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: Parse = %v, want the refusal %q", doc, err, want)
		}
	}
}

// The check-in's limits are bounded when set: calls 1 to 48, share 1 to 100
// percent, tail 4 to 64 KiB, handover 200 to 8000 characters, sessions 1 to
// 3; 0 means absent, as in a version pinned before the keys existed.
func TestCheckinLimitsAreBounded(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		mutate func(*Limits)
		want   string
	}{
		"checkin_calls -1":      {func(l *Limits) { l.CheckinCalls = -1 }, "limits.checkin_calls must be 0 or lie between 1 and 48, is -1"},
		"checkin_calls 49":      {func(l *Limits) { l.CheckinCalls = 49 }, "limits.checkin_calls must be 0 or lie between 1 and 48, is 49"},
		"checkin_tail_kib 3":    {func(l *Limits) { l.CheckinTailKiB = 3 }, "limits.checkin_tail_kib must be 0 or lie between 4 and 64, is 3"},
		"checkin_tail_kib 65":   {func(l *Limits) { l.CheckinTailKiB = 65 }, "limits.checkin_tail_kib must be 0 or lie between 4 and 64, is 65"},
		"checkin_handover 199":  {func(l *Limits) { l.CheckinHandoverChars = 199 }, "limits.checkin_handover_chars must be 0 or lie between 200 and 8000, is 199"},
		"checkin_handover 8001": {func(l *Limits) { l.CheckinHandoverChars = 8001 }, "limits.checkin_handover_chars must be 0 or lie between 200 and 8000, is 8001"},
		"checkin_sessions -1":   {func(l *Limits) { l.CheckinSessions = -1 }, "limits.checkin_sessions must be 0 or lie between 1 and 3, is -1"},
		"checkin_sessions 4":    {func(l *Limits) { l.CheckinSessions = 4 }, "limits.checkin_sessions must be 0 or lie between 1 and 3, is 4"},
	} {
		l := d.Limits
		tc.mutate(&l)
		if err := l.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: validate = %v, want %q", name, err, tc.want)
		}
	}
}

// A tool that reads where a project runs is offered only to a project that
// declares it: deployment_health reads the cluster, so a project that
// lists no namespaces (a library, an app on its own server) never sees it.
func TestOffersToolFollowsWhereTheProjectRuns(t *testing.T) {
	for _, c := range []struct {
		tool       string
		namespaces []string
		want       bool
	}{
		{ToolDeploymentHealth, []string{"factory"}, true},
		{ToolDeploymentHealth, nil, false},
		{ToolManual, nil, true},
		{ToolEscalate, []string{"factory"}, true},
	} {
		if got := OffersTool(c.tool, c.namespaces); got != c.want {
			t.Errorf("OffersTool(%s, %v) = %v, want %v", c.tool, c.namespaces, got, c.want)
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
		if got := SessionHeadroom(left, reserve); got != 0.3 {
			t.Errorf("SessionHeadroom(%v, %v) = %v, want 0.3", left, reserve, got)
		}
	}
	if got := GateHeld(noisy, reserve); got != 0.3 {
		t.Errorf("GateHeld(%v, %v) = %v, want 0.3", noisy, reserve, got)
	}
	if got := GateHeld(-noisy, reserve); got != 0 {
		t.Errorf("GateHeld of an overspent card = %v, want 0", got)
	}
	if got := CeilMicro(0.6070005); got != 0.607001 {
		t.Errorf("CeilMicro(0.6070005) = %v, want 0.607001", got)
	}
	if got := CeilMicro(0.3); got != 0.3 {
		t.Errorf("CeilMicro(0.3) = %v, want 0.3", got)
	}
}

// Left subtracts the spend and the holds together, then rounds once. Rounding budget minus spent
// first and taking the holds off after would read a different figure.
func TestLeftSubtractsTheSpendAndTheHoldsTogether(t *testing.T) {
	budget, spent, held := 1.0, 0.3000004, 0.1000004
	if got := Left(budget, spent, held); got != 0.599999 {
		t.Errorf("Left = %v, want 0.599999", got)
	}
}

// ProviderLimitOf reads the first of a task's classes that names a provider
// listed in provider_limits: a class with no provider, an unknown class and
// one whose provider has no entry are passed over.
func TestProviderLimitOfReadsTheFirstClassWithAProvider(t *testing.T) {
	doc := Document{
		Classes:        map[string]Class{"plain": {}, "big": {Provider: "zai"}, "small": {Provider: "zai"}, "orphan": {Provider: "gone"}},
		ProviderLimits: map[string]ProviderLimit{"zai": {TZ: "Asia/Singapore"}},
	}
	for _, tc := range []struct {
		classes []string
		want    string
	}{
		{[]string{"plain", "big"}, "big"},
		{[]string{"small", "big"}, "small"},
		{[]string{"orphan", "unknown", "big"}, "big"},
		{[]string{"plain", "orphan"}, ""},
		{nil, ""},
	} {
		class, entry := doc.ProviderLimitOf(tc.classes)
		if class != tc.want || (entry == nil) != (tc.want == "") || entry != nil && entry.TZ != "Asia/Singapore" {
			t.Errorf("ProviderLimitOf(%q) = %q, %+v; want %q", tc.classes, class, entry, tc.want)
		}
	}
}

// HeldClass holds a brief or a check-in on the project's chat task under the card's class that runs
// the call's alias. Every other call is held under the task's own class, and an empty model or an
// unknown alias is held under none.
func TestHeldClassHoldsTheChatTasksCallsUnderTheCard(t *testing.T) {
	doc := Document{
		Classes: map[string]Class{"big": {Provider: "zai", SupervisorModel: "big", CheckinModel: "big"},
			"analyzer": {Provider: "zai", SupervisorModel: "big"}, "small": {Provider: "zai", SupervisorModel: "small"}, "plain": {SupervisorModel: "big"}},
		ProviderLimits: map[string]ProviderLimit{"zai": {TZ: "Asia/Singapore"}},
	}
	chat := []string{ClassChat}
	for _, tc := range []struct {
		name           string
		classes        []string
		purpose, model string
		card           []string
		want           string
	}{
		{"a big card's brief", chat, PurposeBrief, "big", []string{"big"}, "big"},
		{"an analyzer card's brief on the same alias", chat, PurposeBrief, "big", []string{"analyzer"}, "analyzer"},
		{"a big card's check-in", chat, PurposeCheckin, "big", []string{"big"}, "big"},
		{"a card class with no provider before one with it", chat, PurposeBrief, "big", []string{"plain", "big"}, "big"},
		{"a human card's brief, held under every class that runs the alias", chat, PurposeBrief, "big", []string{"analyzer", "big", "plain", "small"}, "analyzer"},
		{"a card class on another alias", chat, PurposeBrief, "big", []string{"small"}, ""},
		{"a brief that names no card", chat, PurposeBrief, "big", nil, ""},
		{"an empty model", chat, PurposeBrief, "", []string{"big"}, ""},
		{"the chat's title call on small", chat, PurposeTitle, "small", []string{"small"}, ""},
		{"the chat's digest call on small", chat, PurposeDigest, "small", []string{"small"}, ""},
		{"a card's own call", []string{"big"}, PurposeReview, "big", []string{"analyzer"}, "big"},
	} {
		class, entry := doc.HeldClass(tc.classes, tc.purpose, tc.model, tc.card)
		if class != tc.want || (entry == nil) != (tc.want == "") {
			t.Errorf("%s: HeldClass = %q, %+v; want %q", tc.name, class, entry, tc.want)
		}
	}
}

func TestBriefClasses(t *testing.T) {
	doc := Document{Classes: map[string]Class{"coder": {}, "big": {}, "analyzer": {}}}
	if got := doc.BriefClasses([]string{"coder"}); !slices.Equal(got, []string{"coder"}) {
		t.Errorf("a card's own classes = %q, want [coder]", got)
	}
	want := []string{"analyzer", "big", "coder"}
	for _, own := range [][]string{nil, {}} {
		if got := doc.BriefClasses(own); !slices.Equal(got, want) {
			t.Errorf("BriefClasses(%q) = %q, want %q", own, got, want)
		}
	}
}

// A typed answer climbs its alias, the class's bigger one and premium, under the purposes whose
// answers climb. It stays on its alias under any other purpose, and the gateway admits the ladder
// for each purpose that climbs.
func TestPurposeModelsAdmitTheAnswerLadder(t *testing.T) {
	for alias, want := range map[string][]string{Small: {Small, Big, Premium}, Big: {Big, Premium, Premium}, Premium: {Premium, Premium, Premium}} {
		if got := AnswerLadder(PurposeTitle, alias); !reflect.DeepEqual(got, want) {
			t.Errorf("AnswerLadder(title, %s) = %v, want %v", alias, got, want)
		}
	}
	if got := AnswerLadder(PurposeDigest, Small); !reflect.DeepEqual(got, []string{Small}) {
		t.Errorf("AnswerLadder(digest, small) = %v, want small alone", got)
	}
	d, err := Parse([]byte(withFactoryModels))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		classes []string
		purpose string
		want    []string
	}{
		{[]string{"coder"}, PurposeReview, []string{Big, Premium}},
		{[]string{"coder"}, PurposeTitle, []string{Big, Premium, Small}},
		{[]string{"coder"}, PurposeGateSupervisor, []string{Premium, "supervisor"}},
		{[]string{ClassChat}, PurposeBrief, []string{Premium, "supervisor"}},
		{[]string{ClassChat}, PurposeCompact, []string{Small}},
		{[]string{"coder"}, PurposeDigest, []string{Small}},
		{[]string{ClassChat}, PurposeCheckin, []string{"checkin", "review-cheap"}},
	} {
		if got := d.PurposeModels(tc.classes, tc.purpose); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("PurposeModels(%v, %s) = %v, want %v", tc.classes, tc.purpose, got, tc.want)
		}
	}
}

// The label steps ask the label model first: the policy names it by its
// alias for the purposes whose answer is a label alone, each with the
// least probability a label stands at, by label or for the step.
func TestLabelBounds(t *testing.T) {
	d, err := Parse([]byte(withFactoryModels + `labels:
  track: {bound: 0.8, label_bounds: {direct: 0.9}}
  answer-screener: {label_bounds: {"true": 0.95}}
prices: {label: {eur_per_million_input_tokens: 0.042}}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		purpose, label string
		bound          float64
		ok             bool
	}{
		{PurposeTrack, "direct", 0.9, true},
		{PurposeTrack, "plan", 0.8, true},
		{PurposeAnswerScreener, "true", 0.95, true},
		{PurposeAnswerScreener, "false", 0.7, true},
		{PurposeReview, "met", 0, false},
	} {
		if bound, ok := d.LabelBound(tc.purpose, tc.label); bound != tc.bound || ok != tc.ok {
			t.Errorf("LabelBound(%s, %s) = %v, %v, want %v, %v", tc.purpose, tc.label, bound, ok, tc.bound, tc.ok)
		}
	}
	plain, err := Parse([]byte(withFactoryModels))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.LabelBound(PurposeTrack, "direct"); ok {
		t.Fatal("a policy without labels grants the label model to the track step")
	}
	if Label != "label" || !slices.Equal(LabelPurposes, []string{PurposeTrack, PurposeAnswerScreener, PurposeThinIssue, PurposeAskedQuestion, PurposeSeveralAsks}) {
		t.Fatalf("Label %q, LabelPurposes %v: want the alias label for the track step, the answer screener, the thin-issue check and the two text facts", Label, LabelPurposes)
	}
	if got := d.PurposeModels([]string{"coder"}, PurposeTrack); !reflect.DeepEqual(got, []string{Big, Premium}) {
		t.Fatalf("PurposeModels(coder, track) = %v, want the review model big and its ladder's premium", got)
	}
}

// The label model writes no text, so the policy refuses it for a purpose whose answer keeps a text
// field. A bound is a probability above 0 and at most 1, a label bound names a label of its step,
// and labels need the label model's price.
func TestLabelsRefuseATextAnswer(t *testing.T) {
	if _, err := Parse([]byte(withFactoryModels + "labels: {sizing: {bound: 0.7, label_bounds: {small: 0.9}}}\nprices: {label: {eur_per_million_input_tokens: 0.1}}\n")); err != nil {
		t.Fatalf("labels.sizing, which the policy drops after the track step lands: %v", err)
	}
	const price = "\nprices: {label: {eur_per_million_input_tokens: 0.042}}"
	for block, want := range map[string]string{
		"labels: {review: {}}" + price:                                            "labels.review",
		"labels: {gate-supervisor: {}}" + price:                                   "a text field someone reads, which the label model cannot write: name it for track, answer-screener, thin-issue, asked-question and several-asks alone",
		"labels: {track: {bound: 1.2}}" + price:                                   "labels.track: bound 1.2 is not above 0 and at most 1",
		"labels: {track: {bound: 0}}" + price:                                     "labels.track: bound 0 is not above 0 and at most 1: give such a probability, or leave bound out for 0.7",
		"labels: {track: {bound: 1}}" + price:                                     "",
		"labels: {track: {label_bounds: {direct: -0.1}}}" + price:                 "labels.track: label_bounds.direct -0.1",
		"labels: {track: {label_bounds: {direct: 0}}}" + price:                    "labels.track: label_bounds.direct 0 is not above 0",
		"labels: {track: {label_bounds: {drect: 0.9}}}" + price:                   "labels.track: label_bounds.drect names no label of track: name one of direct, plan",
		"labels: {answer-screener: {label_bounds: {maybe: 0.8}}}" + price:         "labels.answer-screener: label_bounds.maybe names no label of answer-screener: name one of true, false",
		"labels: {answer-screener: {label_bounds: {\"true\": 0.9}}}" + price:      "",
		"labels: {thin-issue: {bound: 0.7}}" + price:                              "",
		"labels: {thin-issue: {label_bounds: {thin: 0.8}}}" + price:               "labels.thin-issue: label_bounds.thin names no label of thin-issue: name one of true, false",
		"labels: {track: {}}":                                                     "labels name the label model, which prices.label.eur_per_million_input_tokens prices",
		"labels: {track: {}}\nprices: {label: {eur_per_million_input_tokens: 0}}": "prices.label.eur_per_million_input_tokens",
	} {
		_, err := Parse([]byte(withFactoryModels + block + "\n"))
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v, want it read", block, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: err = %v, want one naming %q", block, err, want)
		}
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
		if got := TakesHold(tc.status, HoldRequest{Session: tc.session, Ref: tc.ref}); got != tc.want {
			t.Errorf("TakesHold(%s, session %q, %s) = %v, want %v", tc.status, tc.session, tc.ref, got, tc.want)
		}
	}
}

// The text facts' chat-model fallback is the small alias on a chat task and
// on a card's task, and the gateway admits that alias for the purpose.
func TestTextFactsFallBackToSmallOnAnyTask(t *testing.T) {
	var d Document
	for _, purpose := range []string{PurposeAskedQuestion, PurposeSeveralAsks} {
		for _, classes := range [][]string{{ClassChat}, {ClassCoder}} {
			if got := d.FactoryModel(classes, purpose); got != Small {
				t.Errorf("FactoryModel(%v, %s) = %q, want %q", classes, purpose, got, Small)
			}
			if got := d.PurposeModels(classes, purpose); !slices.Contains(got, Small) {
				t.Errorf("PurposeModels(%v, %s) = %v, want it to hold %q", classes, purpose, got, Small)
			}
		}
	}
}
