package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// toolPolicy prices the tools: Firecrawl 0.005 EUR per credit (a scrape
// held at 1 credit, a search at 2), Replicate's CPU at 0.0001 EUR/s held for
// 90 s, fal megapixel endpoints held at 4 megapixels.
func toolPolicy(scrape policy.ToolCap) policy.Version {
	v := testPolicy(7, 20)
	v.Document.Classes["coder"] = policy.Class{Models: []string{"small"}, VisionModel: "vision", Tools: map[string]policy.ToolCap{
		policy.ToolWebScrape: scrape,
		policy.ToolWebSearch: {MaxRequests: 30, MaxEUR: 0.2},
		policy.ToolReplicate: {MaxRequests: 5, MaxEUR: 0.5},
		policy.ToolFal:       {MaxRequests: 5, MaxEUR: 0.5},
	}}
	for _, tool := range policy.FreeTools {
		v.Document.Classes["coder"].Tools[tool] = policy.ToolCap{}
	}
	// the task's project runs in the cluster, so deployment_health is offered
	v.Projects = map[string]policy.ProjectConfig{"code": {Repository: "sf/code", Namespaces: []string{"factory"}}}
	v.Document.Prices = policy.ToolPrices{
		Firecrawl: policy.FirecrawlPrices{EURPerCredit: 0.005, ScrapeCredits: 1, SearchCredits: 2},
		Replicate: policy.ReplicatePrices{EURPerSecond: map[string]float64{"cpu": 0.0001}, MaxSeconds: 90,
			Models: map[string]string{"replicate/hello-world": "cpu"}},
		Fal: policy.FalPrices{MaxMegapixels: 4},
	}
	return v
}

const helloVersion = "9dcd6d78e7c6560c340d916fe32e9f24aabfa331e5cce95fe31f77fb03121426"

// Provider responses recorded from the live APIs (research, 2026-09-27),
// shortened.
var providerResponses = map[string]string{
	"POST /v2/scrape":                                        `{"success":true,"data":{"markdown":"# Example Domain\n\nThis domain is for use in documentation examples.","metadata":{"title":"Example Domain","sourceURL":"https://example.com","url":"https://example.com/","statusCode":200,"contentType":"text/html","proxyUsed":"basic","creditsUsed":1}}}`,
	"POST /v2/search":                                        `{"success":true,"data":{"web":[{"url":"https://www.iana.org/help/example-domains","title":"Example Domains","description":"# Example Domains","position":1}]},"creditsUsed":2,"id":"01a0e545"}`,
	"GET /v1/models/replicate/hello-world":                   `{"name":"hello-world","owner":"replicate","is_official":false,"latest_version":{"id":"` + helloVersion + `","cog_version":"0.13.7"}}`,
	"POST /v1/predictions":                                   `{"id":"y7rgvntm9xrmw0d0wkdb1dkeww","model":"replicate/hello-world","version":"` + helloVersion + `","input":{"text":"Stage7"},"output":"hello Stage7","error":null,"status":"succeeded","metrics":{"predict_time":0.5,"total_time":19.49}}`,
	"GET /v1/models/pricing?endpoint_id=fal-ai/any-llm":      `{"prices":[{"endpoint_id":"fal-ai/any-llm","unit_price":0.001,"unit":"requests","currency":"USD"}],"next_cursor":null,"has_more":false}`,
	"GET /v1/models/pricing?endpoint_id=fal-ai/flux/schnell": `{"prices":[{"endpoint_id":"fal-ai/flux/schnell","unit_price":0.003,"unit":"megapixels","currency":"USD"}],"next_cursor":null,"has_more":false}`,
	"GET /v1/models/pricing?endpoint_id=fal-ai/fast-sdxl":    `{"prices":[{"endpoint_id":"fal-ai/fast-sdxl","unit_price":0.00125,"unit":"compute seconds","currency":"USD"}],"next_cursor":null,"has_more":false}`,
	"POST /fal-ai/any-llm":                                   `{"output":"pong","reasoning":null,"partial":false,"error":null}`,
	"POST /fal-ai/flux/schnell":                              `{"images":[{"url":"https://v3.fal.media/a.jpg","width":1024,"height":768},{"url":"https://v3.fal.media/b.jpg","width":1024,"height":768}],"seed":1}`,
}

// fakeProviders answers every provider API from providerResponses (or a
// per-test override in bodies), or with a status set per request line, or
// with a 500 for the first fails[key] requests.
type fakeProviders struct {
	*httptest.Server
	mu      sync.Mutex
	status  map[string]int
	fails   map[string]int
	bodies  map[string]string
	calls   []string
	auths   map[string]string
	sent    map[string]string
	headers map[string]http.Header
}

func newFakeProviders(t *testing.T) *fakeProviders {
	f := &fakeProviders{status: map[string]int{}, fails: map[string]int{}, bodies: map[string]string{},
		auths: map[string]string{}, sent: map[string]string{}, headers: map[string]http.Header{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if q, _ := url.QueryUnescape(r.URL.RawQuery); q != "" {
			key += "?" + q
		}
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, key)
		f.auths[key] = r.Header.Get("Authorization")
		f.sent[key] = string(b)
		f.headers[key] = r.Header.Clone()
		status := f.status[key]
		if f.fails[key] > 0 {
			f.fails[key]--
			status = http.StatusInternalServerError
		}
		body, ok := f.bodies[key]
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			io.WriteString(w, `{"error":"stub failure"}`)
			return
		}
		if !ok {
			body, ok = providerResponses[key]
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeProviders) called(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == key {
			n++
		}
	}
	return n
}

type fakeEscalator struct {
	mu      sync.Mutex
	calls   []string
	choices [][]string
	asks    []gateway.Escalation
	err     error
	// to takes each hand-over in the place of err, when set.
	to gateway.Escalator
}

func (f *fakeEscalator) Escalate(ctx context.Context, taskID string, e gateway.Escalation) error {
	if by, ok := ctx.Deadline(); ok && time.Until(by) < 2*time.Minute {
		return fmt.Errorf("the hand-over has %s, less than the 2 minutes it waits for a restart of factoryd", time.Until(by))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join([]string{taskID, e.Kind, e.Question, e.Reason, e.Recommendation, e.Tried, e.Needs}, "|"))
	f.choices = append(f.choices, e.Choices)
	f.asks = append(f.asks, e)
	if f.to != nil {
		return f.to.Escalate(ctx, taskID, e)
	}
	return f.err
}

type fakeProofsFiler struct {
	mu    sync.Mutex
	calls []string
	in    [][]gateway.ProofIn
	res   gateway.ProofsFiled
	err   error
}

func (f *fakeProofsFiler) FileProofs(_ context.Context, taskID string, proofs []gateway.ProofIn) (gateway.ProofsFiled, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, taskID)
	f.in = append(f.in, proofs)
	return f.res, f.err
}

type fakeAnswerFiler struct {
	mu    sync.Mutex
	tools []string
	in    []string
	res   gateway.AnswerFiled
	err   error
}

func (f *fakeAnswerFiler) FileAnswer(_ context.Context, _, tool string, answer json.RawMessage) (gateway.AnswerFiled, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tools = append(f.tools, tool)
	f.in = append(f.in, string(answer))
	return f.res, f.err
}

type fakeDeploymentReader struct {
	mu    sync.Mutex
	calls []string
	text  string
	err   error
}

func (f *fakeDeploymentReader) DeploymentHealth(_ context.Context, taskID, deployment, namespace string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, taskID+"|"+deployment+"|"+namespace)
	return f.text, f.err
}

type fakeCILogReader struct {
	mu    sync.Mutex
	calls []string
	text  string
	err   error
}

func (f *fakeCILogReader) CILog(_ context.Context, taskID string, in gateway.CILogIn) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%s|%d|%T %v|%d", taskID, in.Run, in.Job, in.Job, in.FromLine))
	return f.text, f.err
}

type fakeImageLooker struct {
	mu    sync.Mutex
	calls []string
	text  string
	err   error
}

func (f *fakeImageLooker) LookAtImage(_ context.Context, taskID string, in gateway.AnalyzeImageIn) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, taskID+"|"+in.Path+"|"+in.CardImage+"|"+in.Ask)
	return f.text, f.err
}

type fakeDigester struct {
	mu    sync.Mutex
	calls []string
	text  string
	parts int
	err   error
}

func (f *fakeDigester) Digest(_ context.Context, taskID string, in gateway.DigestIn) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, taskID+"|"+in.Path+"|"+in.Ask)
	return f.text, f.parts, f.err
}

type fakeCodeStats struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeCodeStats) Stats(_ context.Context, repository, path string, detail bool, _ time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%s|%s|%v", repository, path, detail))
	return "stats of " + path, f.err
}

type toolEnv struct {
	stats       *fakeCodeStats
	deployments *fakeDeploymentReader
	cilog       *fakeCILogReader
	looker      *fakeImageLooker
	digester    *fakeDigester
	store       *memStore
	providers   *fakeProviders
	escalator   *fakeEscalator
	proofs      *fakeProofsFiler
	answers     *fakeAnswerFiler
	delegator   *fakeDelegator
	session     *mcp.ClientSession
}

func newToolEnv(t *testing.T, task gateway.Task, pv policy.Version) *toolEnv {
	t.Helper()
	return newToolEnvAs(t, task, pv, "s-1", "")
}

// newToolEnvAs is newToolEnv for a token bound to session, "" for a call
// that comes from no worker pod, whose calls name step.
func newToolEnvAs(t *testing.T, task gateway.Task, pv policy.Version, session, step string) *toolEnv {
	t.Helper()
	store := newMemStore(task)
	store.setPolicy(pv)
	providers := newFakeProviders(t)
	esc := &fakeEscalator{}
	proofs := &fakeProofsFiler{}
	answers := &fakeAnswerFiler{}
	delegator := &fakeDelegator{}
	deployments := &fakeDeploymentReader{text: "deployment web: 2/2 ready"}
	cilog := &fakeCILogReader{text: "Run 7, job check (number 0), attempt 1, failure:\n1: ok\nLines 1 to 1 of 1: the end of the log."}
	looker := &fakeImageLooker{text: "img1.png (Screenshot.png): a login form, the button grey"}
	digester := &fakeDigester{text: "docs/plan.md: two cards, the store first", parts: 1}
	stats := &fakeCodeStats{}
	s := gateway.NewServer(gateway.ServerOptions{
		CodeStats: stats, StoreImages: storeList,
		Auth: fakeAuth{id: gateway.Identity{TaskID: task.ID, SAUID: "u", Session: session}}, Store: store, Minter: &fakeMinter{}, Prices: testPrices,
		Firecrawl: &gateway.Firecrawl{BaseURL: providers.URL, Key: "fc-key", HTTP: providers.Client()},
		Replicate: &gateway.Replicate{BaseURL: providers.URL, Key: "r8-key", HTTP: providers.Client(), CancelBackoff: time.Millisecond},
		Fal:       &gateway.Fal{RunURL: providers.URL, APIURL: providers.URL, Key: "fal-key", HTTP: providers.Client()},
		Escalator: esc, ProofsFiler: proofs, AnswerFiler: answers, Delegator: delegator,
		DeploymentReader: deployments, CILogReader: cilog, ImageLooker: looker, Digester: digester,
	})
	srv := httptest.NewServer(s.Routes("test"))
	t.Cleanup(srv.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	clientSession, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: stepHeader{step}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clientSession.Close() })
	return &toolEnv{stats: stats, store: store, providers: providers, escalator: esc, proofs: proofs, answers: answers, delegator: delegator, deployments: deployments, cilog: cilog, looker: looker, digester: digester, session: clientSession}
}

type stepHeader struct{ step string }

func (h stepHeader) RoundTrip(r *http.Request) (*http.Response, error) {
	if h.step != "" {
		r = r.Clone(r.Context())
		r.Header.Set("X-Factory-Step", h.step)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (e *toolEnv) call(t *testing.T, tool string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := e.session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	return text, res.IsError
}

// lastAudit is the last tool audit row.
func (e *toolEnv) lastAudit(t *testing.T) gateway.AuditRow {
	t.Helper()
	rows := e.store.auditRows()
	if len(rows) == 0 {
		t.Fatal("no audit row")
	}
	return rows[len(rows)-1]
}

func (e *toolEnv) toolLedger() []ledgerRow {
	e.store.mu.Lock()
	defer e.store.mu.Unlock()
	var out []ledgerRow
	for _, l := range e.store.ledger {
		if l.kind == policy.KindTool {
			out = append(out, l)
		}
	}
	return out
}

func running(classes ...string) gateway.Task {
	return gateway.Task{ID: "42", BudgetEUR: 1, Status: "running", Classes: classes, Repository: "sf/code"}
}

func near6(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// tools/list shows only what the task's classes may call, from the same
// check that decides a call: a hidden tool called anyway is refused and
// audited like any tool the class lacks. One gateway serves the classes one
// after the other, and each gets its own list.
func TestMCPListsOnlyTheClassTools(t *testing.T) {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Document.Classes["reader"] = policy.Class{Models: []string{"small"}, Tools: map[string]policy.ToolCap{
		policy.ToolWebSearch: {MaxRequests: 3, MaxEUR: 0.1}, policy.ToolRequestInfo: {}}}
	e := newToolEnv(t, running(), pv)
	for _, tc := range []struct {
		classes []string
		want    string
	}{
		{[]string{"reader"}, "request_info,web_search"},
		{[]string{"odd"}, ""},
		{[]string{"reader"}, "request_info,web_search"},
	} {
		e.store.mu.Lock()
		e.store.tasks["42"] = running(tc.classes...)
		e.store.mu.Unlock()
		res, err := e.session.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tl := range res.Tools {
			names = append(names, tl.Name)
		}
		if strings.Join(names, ",") != tc.want {
			t.Fatalf("%v: tools = %v, want %s", tc.classes, names, tc.want)
		}
		text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"})
		if !isErr || !strings.Contains(text, "refused_capability") {
			t.Fatalf("%v: hidden web_scrape = %q, want refused_capability", tc.classes, text)
		}
		if a := e.lastAudit(t); a.Decision != "refused_capability" || a.Tool != policy.ToolWebScrape {
			t.Fatalf("%v: audit = %+v", tc.classes, a)
		}
		if len(e.providers.calls) != 0 {
			t.Fatalf("%v: provider called", tc.classes)
		}
	}
}

// A scrape: held at 1 credit (0.005 EUR), booked at the creditsUsed its
// response reports, audited under the policy version.
func TestWebScrapeBooksCredits(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"})
	if isErr || !strings.Contains(text, "Title: Example Domain") || !strings.Contains(text, "# Example Domain") {
		t.Fatalf("scrape = %q (error %v)", text, isErr)
	}
	if got := e.providers.auths["POST /v2/scrape"]; got != "Bearer fc-key" {
		t.Fatalf("firecrawl auth = %q", got)
	}
	if l := e.toolLedger(); len(l) != 1 || l[0].ref != policy.ToolWebScrape || !near6(l[0].eur, 0.005) {
		t.Fatalf("ledger = %+v, want one web_scrape row of 0.005", l)
	}
	a := e.lastAudit(t)
	if a.Decision != "allowed" || a.Tool != policy.ToolWebScrape || *a.PolicyVersion != 7 || !near6(*a.HoldEUR, 0.005) || !near6(*a.SpendEUR, 0.005) {
		t.Fatalf("audit = %+v", a)
	}
	if e.store.openHolds() != 0 {
		t.Fatal("hold left open")
	}
}

// A paid tool call is refused before the provider runs when the class lacks the tool, the task's
// headroom cannot pay its worst case, the task is not running, or the store refuses the hold (its
// caps on the tool, the day and the project). Each refusal is named, audited, and tells the agent
// not to retry.
func TestToolRefusals(t *testing.T) {
	scrape := map[string]any{"url": "https://example.com"}
	pv := toolPolicy(policy.ToolCap{MaxRequests: 10, MaxEUR: 0.2})
	for name, tc := range map[string]struct {
		task    gateway.Task
		pv      policy.Version
		refusal *policy.Refusal // the store's
		want    string
	}{
		"class without the tool": {task: running("odd"), pv: pv, want: "refused_capability"},
		"budget spent":           {task: gateway.Task{ID: "42", BudgetEUR: 0.004, Status: "running", Classes: []string{"coder"}}, pv: pv, want: "refused_budget"},
		"task not running":       {task: gateway.Task{ID: "42", BudgetEUR: 1, Status: "waiting-human", Classes: []string{"coder"}}, pv: pv, want: "refused_task_status"},
		"the store refuses": {task: running("coder"), pv: pv, refusal: &policy.Refusal{Decision: policy.RefusedProjectCap, Reason: "the project cap is spent"},
			want: "refused by policy (refused_project_cap): the project cap is spent. The tool did not run. Do not retry this call."},
	} {
		t.Run(name, func(t *testing.T) {
			e := newToolEnv(t, tc.task, tc.pv)
			if tc.refusal != nil {
				e.store.mu.Lock()
				e.store.refuse = func(policy.HoldRequest) error { return tc.refusal }
				e.store.mu.Unlock()
			}
			text, isErr := e.call(t, policy.ToolWebScrape, scrape)
			if !isErr || !strings.Contains(text, tc.want) || !strings.Contains(text, "Do not retry") {
				t.Fatalf("call = %q, want a refusal naming %q", text, tc.want)
			}
			if n := e.providers.called("POST /v2/scrape"); n != 0 {
				t.Fatalf("firecrawl called %d times, want none", n)
			}
			if a := e.lastAudit(t); a.Tool != policy.ToolWebScrape || !strings.HasPrefix(a.Decision, "refused_") {
				t.Fatalf("audit = %+v, want the refusal", a)
			}
			if tc.refusal != nil {
				if r := e.store.reqs[0]; r.Kind != policy.KindTool || r.Ref != policy.ToolWebScrape || r.Cap != (policy.ToolCap{MaxRequests: 10, MaxEUR: 0.2}) {
					t.Fatalf("hold request = %+v, want web_scrape's hold under the class's cap", r)
				}
			}
		})
	}
}

// A failed provider call releases its hold: a 5xx may have worked and books
// the hold, a 4xx was refused before any work and books 0 (a row still:
// it was a request).
func TestToolFailureReleasesTheHold(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 10, MaxEUR: 0.2}))
	e.providers.status["POST /v2/scrape"] = http.StatusBadGateway
	if text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); !isErr || !strings.Contains(text, "web_scrape failed") {
		t.Fatalf("5xx = %q", text)
	}
	e.providers.status["POST /v2/scrape"] = http.StatusPaymentRequired
	e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"})
	l := e.toolLedger()
	if len(l) != 2 || !near6(l[0].eur, 0.005) || l[1].eur != 0 {
		t.Fatalf("ledger = %+v, want the hold 0.005 then 0", l)
	}
	if e.store.openHolds() != 0 {
		t.Fatal("hold left open")
	}
	if a := e.lastAudit(t); a.Decision != "error_tool" {
		t.Fatalf("audit = %+v", a)
	}
}

func TestEscalateToHuman(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolEscalate, map[string]any{"question": "Which license?", "reason": "the issue names none",
		"recommendation": "MIT, as the other repositories", "choices": []string{"MIT", "Apache-2.0"}, "choice": "MIT"})
	if isErr || !strings.HasPrefix(text, "escalated; this session will end") {
		t.Fatalf("result = %q", text)
	}
	// factoryd checks the choices where it stores them; the gateway hands them over
	if len(e.escalator.calls) != 1 || e.escalator.calls[0] != "42|escalation|Which license?|the issue names none|MIT, as the other repositories||" ||
		!slices.Equal(e.escalator.choices[0], []string{"MIT", "Apache-2.0"}) {
		t.Fatalf("escalations = %v with choices %q", e.escalator.calls, e.escalator.choices)
	}
	if a := e.lastAudit(t); a.Decision != "escalated" || a.Tool != policy.ToolEscalate || len(e.toolLedger()) != 0 {
		t.Fatalf("audit = %+v", a)
	}

	e.escalator.err = errors.New("factoryd answered 409")
	if text, isErr := e.call(t, policy.ToolEscalate, map[string]any{"question": "q", "reason": "r", "recommendation": "x", "choices": []string{"MIT", "Apache-2.0"}, "choice": "MIT"}); !isErr || !strings.Contains(text, "did not reach factoryd") {
		t.Fatalf("failed hand-over = %q", text)
	}

	other := newToolEnv(t, running("odd"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	if text, isErr := other.call(t, policy.ToolEscalate, map[string]any{"question": "q", "reason": "r", "recommendation": "x", "choices": []string{"MIT", "Apache-2.0"}, "choice": "MIT"}); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("non-coder = %q", text)
	}
	if len(other.escalator.calls) != 0 {
		t.Fatal("non-coder escalated")
	}
	if text, isErr := e.call(t, policy.ToolEscalate, map[string]any{"question": " ", "reason": "r", "recommendation": "x", "choices": []string{"MIT", "Apache-2.0"}, "choice": "MIT"}); !isErr || !strings.Contains(text, "refused_arguments") {
		t.Fatalf("empty question = %q", text)
	}
}

// An endpoint that returns more than the bound anyway books that real cost against the
// smaller hold, loudly audited: the cap's count reads the real cost, not the hold.
func TestFalOverBoundResponseBooksTheRealCost(t *testing.T) {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Document.Classes["coder"].Tools[policy.ToolFal] = policy.ToolCap{MaxRequests: 5, MaxEUR: 0.3}
	e := newToolEnv(t, running("coder"), pv)
	e.providers.bodies["GET /v1/models/pricing?endpoint_id=fal-ai/flux/dev"] = `{"prices":[{"endpoint_id":"fal-ai/flux/dev","unit_price":0.025,"unit":"megapixels","currency":"USD"}]}`
	e.providers.bodies["POST /fal-ai/flux/dev"] = `{"images":[{"url":"https://v3.fal.media/a.jpg","width":2048,"height":2048},{"url":"https://v3.fal.media/b.jpg","width":2048,"height":2048}]}`
	if _, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/flux/dev", "input": map[string]any{"prompt": "x", "image_size": "square"}}); isErr {
		t.Fatal("call failed")
	}
	if l := e.toolLedger(); len(l) != 1 || !near6(l[0].eur, 0.25) {
		t.Fatalf("ledger = %+v, want the real 0.25", l)
	}
	a := e.lastAudit(t)
	if a.Decision != "allowed" || a.OverHold != "COST OVER HOLD: tool fal_run cost 0.25 EUR against a hold of 0.10 EUR; booked in full" ||
		!near6(*a.HoldEUR, 0.1) || !near6(*a.SpendEUR, 0.25) {
		t.Fatalf("audit = %+v", a)
	}
}

// costsPolicy adds a planner class (a plan session that supervises) with
// task_costs free, and a second project beside the caller's own.
func costsPolicy() policy.Version {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Document.Classes["planner"] = policy.Class{Session: policy.SessionPlan, Models: []string{"small"},
		Tools: map[string]policy.ToolCap{policy.ToolTaskCosts: {}}}
	pv.Projects["other"] = policy.ProjectConfig{Repository: "sf/other"}
	return pv
}

// A named task of another project, and a task_id no row holds, are each
// refused with a reason, leak no figures and are audited.
func TestTaskCostsCrossProject(t *testing.T) {
	e := newToolEnv(t, gateway.Task{ID: "50", BudgetEUR: 8, Status: "running", Classes: []string{"planner"}, Repository: "sf/code"}, costsPolicy())
	e.store.addTask(gateway.Task{ID: "52", BudgetEUR: 9, SpentEUR: 9, Status: "running", Classes: []string{"coder"}, Repository: "sf/other"})
	e.store.addAudit(gateway.AuditRow{TaskID: "52", PromptTokens: 999, OutputTokens: 999})
	text, isErr := e.call(t, policy.ToolTaskCosts, map[string]any{"task_id": "52"})
	if !isErr || !strings.Contains(text, "refused_capability") || !strings.Contains(text, "task 52 is not in your project") {
		t.Fatalf("cross-project = %q, want the refusal", text)
	}
	if strings.Contains(text, "999") || strings.Contains(text, "9.0") {
		t.Fatalf("cross-project refusal leaks figures: %q", text)
	}
	text, isErr = e.call(t, policy.ToolTaskCosts, map[string]any{"task_id": "gone"})
	if !isErr || !strings.Contains(text, "refused_arguments") || !strings.Contains(text, "no such task gone") {
		t.Fatalf("unknown id = %q, want the refusal", text)
	}
	var refusals []gateway.AuditRow
	for _, r := range e.store.auditRows() {
		if r.Tool == policy.ToolTaskCosts {
			refusals = append(refusals, r)
		}
	}
	if len(refusals) != 2 || refusals[0].Decision != "refused_capability" || refusals[1].Decision != "refused_arguments" {
		t.Fatalf("audit rows = %+v, want the two refusals", refusals)
	}
}

type fakeDelegator struct {
	calls []gateway.Delegation
	err   error
}

func (f *fakeDelegator) Delegate(ctx context.Context, taskID string, d gateway.Delegation) (gateway.Delegated, error) {
	f.calls = append(f.calls, d)
	return gateway.Delegated{Issue: 77, TaskID: "t-child"}, f.err
}

// bearerAuth identifies a bearer token it maps, as the JWT check
// identifies a sandbox's token; any other bearer, factoryd's shared one
// too, is no sandbox's.
type bearerAuth map[string]gateway.Identity

func (b bearerAuth) Authenticate(r *http.Request) (gateway.Identity, error) {
	if id, ok := b[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]; ok {
		return id, nil
	}
	return gateway.Identity{}, errors.New("not a JWT")
}

// fakeBriefer answers a card's brief and records whose it read, and
// records each session's text it stored.
type fakeBriefer struct {
	read   []string
	stored []string
	err    error
}

func (f *fakeBriefer) Brief(_ context.Context, taskID string) (string, error) {
	f.read = append(f.read, taskID)
	return "the brief of " + taskID, f.err
}

func (f *fakeBriefer) HandIn(_ context.Context, taskID string) (string, error) {
	f.read = append(f.read, "hand-in "+taskID)
	return "the hand-in of " + taskID, f.err
}

func (f *fakeBriefer) StoreSessionBrief(_ context.Context, taskID, session, text string) error {
	f.stored = append(f.stored, taskID+"/"+session+": "+text)
	return f.err
}

// A session's worker stores the text it gave its first model call as the task and session its
// ServiceAccount token names. An unidentified call stores none, a text past the model call's
// bound is refused whole, and one factoryd fails to store answers 502 with its reason.
func TestWorkerSessionBriefIsTheSessionsOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		token, header, text string
		err                 error
		status              int
		body                string
		stored              []string
	}{
		"the session's token":          {token: "jwt-s1", text: "the text", status: 204, stored: []string{"t1/s1: the text"}},
		"a header naming another card": {token: "jwt-s1", header: "t2", text: "the text", status: 204, stored: []string{"t1/s1: the text"}},
		"a token of no session's pod":  {token: "jwt-t1", text: "the text", status: 403, body: "a session's worker pod"},
		"factoryd's bearer":            {token: testFactorydToken, header: "t2", text: "the text", status: 401, body: "not a JWT"},
		"no token":                     {text: "the text", status: 401, body: "not a JWT"},
		"no text":                      {token: "jwt-s1", status: 400, body: "no text"},
		"a text factoryd cannot store": {token: "jwt-s1", text: "the text", err: errors.New("factoryd answered 503"), status: 502, body: "the session's brief of t1: factoryd answered 503", stored: []string{"t1/s1: the text"}},
	} {
		t.Run(name, func(t *testing.T) {
			briefs := &fakeBriefer{err: tc.err}
			s := gateway.NewServer(gateway.ServerOptions{Auth: bearerAuth{"jwt-t1": {TaskID: "t1"}, "jwt-s1": {TaskID: "t1", Session: "s1"}}, Store: newMemStore(), Minter: &fakeMinter{},
				LiteLLMURL: "http://127.0.0.1:1", Briefs: briefs, FactorydToken: testFactorydToken})
			r := httptest.NewRequest(http.MethodPost, "/worker/session-brief", strings.NewReader(tc.text))
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.header != "" {
				r.Header.Set(gateway.HeaderFactoryTask, tc.header)
				r.Header.Set(gateway.HeaderFactoryPurpose, policy.PurposeOperator)
			}
			rr := httptest.NewRecorder()
			s.Routes("test").ServeHTTP(rr, r)
			if rr.Code != tc.status || !strings.Contains(rr.Body.String(), tc.body) {
				t.Fatalf("status %d body %q, want %d with %q", rr.Code, rr.Body.String(), tc.status, tc.body)
			}
			if !slices.Equal(briefs.stored, tc.stored) {
				t.Fatalf("stored %q, want %q", briefs.stored, tc.stored)
			}
		})
	}
}

// A session's worker reads the brief of the task its ServiceAccount token names, whatever
// the request's headers say. An unidentified call reads none, and a brief factoryd cannot
// give answers 502 with its reason.
func TestWorkerBriefIsTheSessionsOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		token, header string
		err           error
		status        int
		body          string
		read          []string
	}{
		"the session's token":              {token: "jwt-t1", status: 200, body: `{"text":"the brief of t1"}`, read: []string{"t1"}},
		"a header naming another card":     {token: "jwt-t1", header: "t2", status: 200, body: `{"text":"the brief of t1"}`, read: []string{"t1"}},
		"factoryd's bearer":                {token: testFactorydToken, header: "t2", status: 401, body: "not a JWT"},
		"no token":                         {status: 401, body: "not a JWT"},
		"a brief factoryd cannot give out": {token: "jwt-t1", err: errors.New("factoryd answered 503"), status: 502, body: "the card's brief of t1: factoryd answered 503", read: []string{"t1"}},
	} {
		t.Run(name, func(t *testing.T) {
			briefs := &fakeBriefer{err: tc.err}
			s := gateway.NewServer(gateway.ServerOptions{Auth: bearerAuth{"jwt-t1": {TaskID: "t1"}}, Store: newMemStore(), Minter: &fakeMinter{}, LiteLLMURL: "http://127.0.0.1:1",
				Briefs: briefs, FactorydToken: testFactorydToken})
			r := httptest.NewRequest(http.MethodGet, "/worker/brief", nil)
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.header != "" {
				r.Header.Set(gateway.HeaderFactoryTask, tc.header)
				r.Header.Set(gateway.HeaderFactoryPurpose, policy.PurposeOperator)
			}
			rr := httptest.NewRecorder()
			s.Routes("test").ServeHTTP(rr, r)
			if rr.Code != tc.status || !strings.Contains(rr.Body.String(), tc.body) {
				t.Fatalf("status %d body %q, want %d with %q", rr.Code, rr.Body.String(), tc.status, tc.body)
			}
			if !slices.Equal(briefs.read, tc.read) {
				t.Fatalf("read the briefs of %q, want %q", briefs.read, tc.read)
			}
		})
	}
}

// A session's worker reads factoryd's refusal of its hand-in for the task its
// ServiceAccount token names, never the one a header names.
func TestWorkerHandInIsTheSessionsOwn(t *testing.T) {
	briefs := &fakeBriefer{}
	s := gateway.NewServer(gateway.ServerOptions{Auth: bearerAuth{"jwt-t1": {TaskID: "t1"}}, Store: newMemStore(), Minter: &fakeMinter{}, LiteLLMURL: "http://127.0.0.1:1",
		Briefs: briefs, FactorydToken: testFactorydToken})
	r := httptest.NewRequest(http.MethodGet, "/worker/hand-in", nil)
	r.Header.Set("Authorization", "Bearer jwt-t1")
	r.Header.Set(gateway.HeaderFactoryTask, "t2")
	rr := httptest.NewRecorder()
	s.Routes("test").ServeHTTP(rr, r)
	if rr.Code != 200 || strings.TrimSpace(rr.Body.String()) != `{"text":"the hand-in of t1"}` || !slices.Equal(briefs.read, []string{"hand-in t1"}) {
		t.Fatalf("status %d body %q read %q, want t1's hand-in", rr.Code, rr.Body.String(), briefs.read)
	}
}

// code_stats reads the task's own repository, whatever the model passes; a refusal of the store is the tool's
// refusal and an error of the store is an error.
func TestCodeStatsReadsTheTasksRepository(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolCodeStats, map[string]any{"path": "internal/a", "detail": true})
	if isErr || text != "stats of internal/a" || len(e.stats.calls) != 1 || e.stats.calls[0] != "sf/code|internal/a|true" {
		t.Fatalf("call = %q, %v, %v", text, isErr, e.stats.calls)
	}
	if a := e.lastAudit(t); a.Tool != policy.ToolCodeStats || a.Decision != "stats_read" {
		t.Errorf("audit = %+v", a)
	}
	e.stats.err = codehealth.Refusal("no file or directory \"x\". Give a path relative to the repository root.")
	text, isErr = e.call(t, policy.ToolCodeStats, map[string]any{"path": "x"})
	if want := "refused by policy (refused_arguments): no file or directory \"x\". Give a path relative to the repository root. The tool did not run."; !isErr || text != want || e.lastAudit(t).Decision != "refused_arguments" {
		t.Errorf("refusal = %q, %v, %+v, want %q", text, isErr, e.lastAudit(t), want)
	}
	e.stats.err = errors.New("db down")
	text, isErr = e.call(t, policy.ToolCodeStats, map[string]any{"path": "x"})
	if !isErr || !strings.Contains(text, "db down") || e.lastAudit(t).Decision != "error_store" {
		t.Errorf("error = %q, %v, %+v", text, isErr, e.lastAudit(t))
	}
}

// The declaration carries the one text of both surfaces.
func TestCodeStatsDeclarationCarriesTheSharedTexts(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	list, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name != policy.ToolCodeStats {
			continue
		}
		b, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(b, &schema); err != nil {
			t.Fatal(err)
		}
		if tool.Description != codehealth.ToolAbout || schema.Properties["path"].Description != codehealth.PathAbout || schema.Properties["detail"].Description != codehealth.DetailAbout {
			t.Errorf("declaration = %q, %s", tool.Description, b)
		}
		return
	}
	t.Fatal("code_stats is not listed")
}

// ci_log hands the run, the job as the model gave it (a number or a name) and from_line to factoryd, for the task's own repository.
func TestCILogPassesItsArgumentsToFactoryd(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for _, args := range []map[string]any{
		{"run": 7, "job": 0},
		{"run": 7, "job": " image ", "from_line": 201},
	} {
		text, isErr := e.call(t, policy.ToolCILog, args)
		if isErr || text != e.cilog.text {
			t.Fatalf("call %v = %q, %v", args, text, isErr)
		}
	}
	if want := []string{"42|7|float64 0|0", "42|7|string image|201"}; !slices.Equal(e.cilog.calls, want) {
		t.Errorf("calls = %q, want %q", e.cilog.calls, want)
	}
	if a := e.lastAudit(t); a.Tool != policy.ToolCILog || a.Decision != "ci_log_read" {
		t.Errorf("audit = %+v", a)
	}
}

func TestCILogRefusesACallThatNamesNoRunOrJob(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	const run = "refused by policy (refused_arguments): pass run: the run's number, the N of its link /actions/runs/N. The tool did not run."
	const job = "refused by policy (refused_arguments): pass job: the job's number as in its link /jobs/<n>, counting from 0, or the job's name. The tool did not run."
	const from = "refused by policy (refused_arguments): `from_line` must be 1 or more, or be left out to read from the start. The tool did not run."
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"run": 0, "job": 0}, run},
		{map[string]any{"run": -3, "job": "check"}, run},
		{map[string]any{"run": 7, "job": -1}, job},
		{map[string]any{"run": 7, "job": 1.5}, job},
		{map[string]any{"run": 7, "job": "  "}, job},
		{map[string]any{"run": 7, "job": true}, job},
		{map[string]any{"run": 7, "job": 0, "from_line": -1}, from},
	} {
		if text, isErr := e.call(t, policy.ToolCILog, c.args); !isErr || text != c.want || e.lastAudit(t).Decision != "refused_arguments" {
			t.Errorf("%v = %q, %v, want %q", c.args, text, isErr, c.want)
		}
	}
	if len(e.cilog.calls) != 0 {
		t.Errorf("factoryd was called: %q", e.cilog.calls)
	}
	e.cilog.err = errors.New("no run 99 of sf/code: the run's number is the N of its link /actions/runs/N")
	if text, isErr := e.call(t, policy.ToolCILog, map[string]any{"run": 99, "job": 0}); !isErr || text != e.cilog.err.Error() || e.lastAudit(t).Decision != "error_ci_log" {
		t.Errorf("factoryd's refusal = %q, %v, %+v", text, isErr, e.lastAudit(t))
	}
}

// The declaration is the one text, and job's schema names no list of types.
func TestCILogDeclaration(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	list, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name != policy.ToolCILog {
			continue
		}
		const about = "Read the log of one CI job of this repository: run is the run's number, job the job's number or name. Long logs come in parts: from_line reads on."
		b, _ := json.Marshal(tool.InputSchema)
		if tool.Description != about || strings.Contains(string(b), `"null"`) || strings.Contains(string(b), `"type":[`) {
			t.Errorf("declaration = %q, %s", tool.Description, b)
		}
		t.Logf("%s", b)
		return
	}
	t.Fatal("ci_log is not listed")
}

// put_card's schema requires the key alone, and the call hands factoryd
// the fields the model gave, no more: a field left out keeps the stored
// one. A stored call answers factoryd's text, a refused one is an error
// that lists the findings.
func TestPutCardHandsOverTheGivenFieldsAndAnswersFactorydsText(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	list, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == policy.ToolPutCard })
	if i < 0 {
		t.Fatal("put_card is not listed")
	}
	b, _ := json.Marshal(list.Tools[i].InputSchema)
	var schema struct {
		Required   []string       `json:"required"`
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(schema.Required, []string{"key"}) || schema.Properties["depends_on"] == nil || schema.Properties["brief"] != nil {
		t.Fatalf("schema %s: want key required alone beside the row's fields, and no brief", b)
	}
	for tool, want := range map[string][]string{policy.ToolWriteBrief: {"key", "text"}, policy.ToolEditBrief: {"key", "old", "new"}} {
		i := slices.IndexFunc(list.Tools, func(t *mcp.Tool) bool { return t.Name == tool })
		if i < 0 {
			t.Fatalf("%s is not listed", tool)
		}
		b, _ := json.Marshal(list.Tools[i].InputSchema)
		var brief struct {
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(b, &brief); err != nil || !slices.Equal(brief.Required, want) {
			t.Fatalf("%s's schema %s: want %q required", tool, b, want)
		}
	}
	e.answers.res = gateway.AnswerFiled{Text: "stored card links-api (changed: depends_on). No findings on this card."}
	text, isErr := e.call(t, policy.ToolPutCard, map[string]any{"key": "links-api", "depends_on": []string{"foundation"}})
	if isErr || text != e.answers.res.Text {
		t.Fatalf("stored = %q, %v", text, isErr)
	}
	if got := e.answers.in[0]; e.answers.tools[0] != policy.ToolPutCard || got != `{"depends_on":["foundation"],"key":"links-api"}` {
		t.Fatalf("factoryd got %s %s, want the two given fields alone", e.answers.tools[0], got)
	}
	e.answers.res = gateway.AnswerFiled{Findings: []string{`put_card: key "Links": lowercase letters, digits and dashes, 2 to 32. Choose another key`}}
	text, isErr = e.call(t, policy.ToolPutCard, map[string]any{"key": "Links"})
	if want := "put_card refused:\n- key \"Links\": lowercase letters, digits and dashes, 2 to 32. Choose another key"; !isErr || text != want {
		t.Fatalf("refused = %q, %v, want %q", text, isErr, want)
	}
}

// file_replan hands factoryd the fields the model gave, no more: the
// least hand-in names what it leaves undone, nothing. The spec, the
// stages, the criteria and the cards are the draft's, so the schema
// refuses a hand-in that carries them, an outline, which no plan holds,
// and one that does not say what it leaves undone.
func TestFileReplanHandsOverTheGivenFieldsAlone(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	e.answers.res = gateway.AnswerFiled{}
	if text, isErr := e.call(t, policy.ToolFileReplan, map[string]any{"not_done": ""}); isErr {
		t.Fatalf("hand-in: %q", text)
	}
	if want := []string{`{"not_done":""}`}; !slices.Equal(e.answers.in, want) || e.answers.tools[0] != policy.ToolFileReplan {
		t.Fatalf("factoryd got %s %q, want %q", e.answers.tools, e.answers.in, want)
	}
	for _, args := range []map[string]any{{}, {"not_done": "", "criteria": []any{}}, {"not_done": "", "summary": "The links first."}, {"not_done": "", "outline": []string{}}} {
		text, isErr := e.call(t, policy.ToolFileReplan, args)
		if !isErr || !strings.HasPrefix(text, "file_replan refused:\n- the arguments break file_replan's schema: ") || !strings.HasSuffix(text, ". Give the replan's fields within the schema") || len(e.answers.in) != 1 {
			t.Fatalf("%v: %q, %v, factoryd got %q; want the schema's refusal", args, text, isErr, e.answers.in)
		}
	}
	e.answers.res = gateway.AnswerFiled{Findings: []string{"file_replan: a card summary is empty"}}
	if text, _ := e.call(t, policy.ToolFileReplan, map[string]any{"not_done": ""}); text != "file_replan refused:\n- a card summary is empty\nFix each finding and call file_replan again." {
		t.Fatalf("a refused hand-in: %q, want the call again", text)
	}
	e.answers.res = gateway.AnswerFiled{Findings: []string{"file_replan: the plan is filed as revision 2, this session's answer: a change to it is a replan. End the session"}, Gated: true}
	if text, _ := e.call(t, policy.ToolFileReplan, map[string]any{"not_done": ""}); text != "file_replan refused:\n- the plan is filed as revision 2, this session's answer: a change to it is a replan. End the session" {
		t.Fatalf("a gated hand-in: %q, want its own way on alone", text)
	}
}

// put_spec's schema requires no field, put_stage's and put_criterion's the
// id alone, and each hands factoryd the fields the model gave: a field
// left out keeps the stored one. A criterion off its kinds, a glossary
// that is no list, a stage position that is no number and an of off
// plan_list's or plan_read's enum are refused in the gateway, and
// factoryd gets none. An id out of its pattern reaches factoryd, whose
// refusal names the rule.
func TestThePutsHandOverTheGivenFieldsAlone(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	list, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for tool, want := range map[string][]string{policy.ToolPutSpec: nil, policy.ToolPutStage: {"id"}, policy.ToolPutCriterion: {"id"}} {
		i := slices.IndexFunc(list.Tools, func(t *mcp.Tool) bool { return t.Name == tool })
		if i < 0 {
			t.Fatalf("%s is not listed", tool)
		}
		b, _ := json.Marshal(list.Tools[i].InputSchema)
		var schema struct {
			Required   []string       `json:"required"`
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(b, &schema); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(schema.Required, want) {
			t.Fatalf("%s schema %s: want required %q", tool, b, want)
		}
	}
	e.answers.res = gateway.AnswerFiled{Text: "stored spec (changed: outcome, summary). No findings on this spec."}
	for _, c := range []struct {
		tool string
		args map[string]any
		in   string
	}{
		{policy.ToolPutSpec, map[string]any{"outcome": "A link shortener.", "summary": "Links first."}, `{"outcome":"A link shortener.","summary":"Links first."}`},
		{policy.ToolPutStage, map[string]any{"id": "stats", "position": 2}, `{"id":"stats","position":2}`},
		{policy.ToolPutCriterion, map[string]any{"id": "all_green", "suite": "./..."}, `{"id":"all_green","suite":"./..."}`},
	} {
		if text, isErr := e.call(t, c.tool, c.args); isErr || text != e.answers.res.Text {
			t.Fatalf("%s: %q, %v", c.tool, text, isErr)
		}
		if got := e.answers.in[len(e.answers.in)-1]; got != c.in {
			t.Fatalf("%s: factoryd got %s, want %s", c.tool, got, c.in)
		}
	}
	for tool, args := range map[string]map[string]any{
		policy.ToolPutSpec:      {"glossary": "slug: the short key"},
		policy.ToolPutCriterion: {"id": "all_green", "kind": "metric"},
		policy.ToolPutStage:     {"id": "stats", "position": "2"},
	} {
		text, isErr := e.call(t, tool, args)
		if !isErr || !strings.HasPrefix(text, tool+" refused:\n- the arguments break "+tool+"'s schema: ") || len(e.answers.in) != 3 {
			t.Fatalf("%s %v: %q, %v; want the schema's refusal", tool, args, text, isErr)
		}
	}
	for name, args := range map[string]map[string]any{
		"a long title":   {"id": "stats", "title": strings.Repeat("a", answers.MaxStageTitle+1)},
		"a long summary": {"id": "stats", "summary": strings.Repeat("a", answers.MaxStageSummary+1)},
	} {
		if text, isErr := e.call(t, policy.ToolPutStage, args); !isErr || !strings.HasPrefix(text, "put_stage refused:\n- the arguments break put_stage's schema: ") || len(e.answers.in) != 3 {
			t.Fatalf("%s: %q, %v, factoryd got %d calls; want the schema's refusal before factoryd", name, text, isErr, len(e.answers.in))
		}
	}
	for tool, args := range map[string]map[string]any{
		policy.ToolPlanList: {"of": "outline"},
		policy.ToolPlanRead: {"of": "outline"},
	} {
		if text, isErr := e.call(t, tool, args); !isErr || len(e.answers.in) != 3 {
			t.Fatalf("%s %v: %q, %v, factoryd got %d calls; want the enum's refusal before factoryd", tool, args, text, isErr, len(e.answers.in))
		}
	}
	for tool, args := range map[string]map[string]any{
		policy.ToolPutStage:     {"id": "Stats"},
		policy.ToolPutCriterion: {"id": "All-green"},
	} {
		if _, isErr := e.call(t, tool, args); isErr || e.answers.in[len(e.answers.in)-1] != fmt.Sprintf(`{"id":%q}`, args["id"]) {
			t.Fatalf("%s %v: %v, factoryd got %q; want the id handed to factoryd, whose refusal names the id's rule", tool, args, isErr, e.answers.in)
		}
	}
}

// put_card's raw arguments pass its schema before factoryd reads them, as
// a typed tool's do: a summary past its 600 characters, a role off the
// enum or no key is refused in the gateway, and factoryd gets none.
func TestPutCardRefusesArgumentsTheSchemaRefuses(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for name, args := range map[string]map[string]any{
		"a long summary":  {"key": "links-api", "summary": strings.Repeat("a", answers.MaxCardSummary+1)},
		"an unknown role": {"key": "links-api", "role": "helper"},
		"no key":          {"title": "Links"},
	} {
		text, isErr := e.call(t, policy.ToolPutCard, args)
		if !isErr || !strings.HasPrefix(text, "put_card refused:\n- the arguments break put_card's schema: ") || !strings.HasSuffix(text, ". Give the card's fields within the schema") {
			t.Fatalf("%s: %q, %v; want the schema's refusal", name, text, isErr)
		}
	}
	if len(e.answers.in) != 0 {
		t.Fatalf("factoryd got %q; want nothing", e.answers.in)
	}
	e.answers.res = gateway.AnswerFiled{Text: "stored card links-api (changed: summary). No findings on this card."}
	if text, isErr := e.call(t, policy.ToolPutCard, map[string]any{"key": "links-api", "summary": strings.Repeat("a", answers.MaxCardSummary)}); isErr || text != e.answers.res.Text {
		t.Fatalf("a summary at its bound: %q, %v", text, isErr)
	}
}

// file_proofs shows the model each proof without its code, which the
// sandbox's proxy adds from the file at the proof's path: the call hands
// factoryd the code each proof carries, none where none came, and the
// schema still refuses a field no proof has.
func TestFileProofsAsksForPathsAndHandsOverTheCodeTheSandboxAdded(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	list, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == policy.ToolFileProofs })
	if i < 0 {
		t.Fatal("file_proofs is not listed")
	}
	b, _ := json.Marshal(list.Tools[i].InputSchema)
	var schema struct {
		Properties struct {
			Proofs struct {
				Items struct {
					Required   []string       `json:"required"`
					Properties map[string]any `json:"properties"`
				} `json:"items"`
			} `json:"proofs"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	if proof := schema.Properties.Proofs.Items; proof.Properties["code"] != nil || proof.Properties["path"] == nil || !slices.Equal(proof.Required, []string{"criterion", "path", "suite", "name"}) {
		t.Fatalf("schema %s: want each proof's fields but code, criterion, path, suite and name required", b)
	}
	e.proofs.res = gateway.ProofsFiled{Filing: 1, Filed: []string{"c1", "c2"}, Stored: 29}
	text, isErr := e.call(t, policy.ToolFileProofs, map[string]any{"proofs": []map[string]any{
		{"criterion": "c1", "path": "a_test.go", "suite": "./x", "name": "TestA", "code": "package x\n"},
		{"criterion": "c2", "path": "b_test.go", "suite": "./x", "name": "TestB"},
	}})
	if want := "filing 1 filed c1 and c2 for the run at main. The plan's store holds 29 proofs. It owes nothing more: the session ends here. " +
		"The factory runs each filed test at main once and stores it with its result."; isErr || text != want {
		t.Fatalf("the filing: %q, %v; want %q", text, isErr, want)
	}
	want := []gateway.ProofIn{{Criterion: "c1", Path: "a_test.go", Suite: "./x", Name: "TestA", Code: "package x\n"}, {Criterion: "c2", Path: "b_test.go", Suite: "./x", Name: "TestB"}}
	if len(e.proofs.in) != 1 || !slices.Equal(e.proofs.in[0], want) {
		t.Fatalf("factoryd got %+v, want %+v", e.proofs.in, want)
	}
	text, isErr = e.call(t, policy.ToolFileProofs, map[string]any{"proofs": []map[string]any{{"criterion": "c1", "path": "a_test.go", "suite": "./x", "name": "TestA", "body": "x"}}})
	if !isErr || !strings.HasPrefix(text, "file_proofs refused:\n- the arguments break file_proofs's schema: ") || len(e.proofs.in) != 1 {
		t.Fatalf("an unknown field: %q, %v, factoryd got %d calls; want the schema's refusal", text, isErr, len(e.proofs.in))
	}
	e.proofs.res = gateway.ProofsFiled{Filing: 2, Findings: []string{"file_proofs: c3: name is empty"}, Filed: []string{"c1"}, Owed: []string{"c3", "c4"}, Stored: 1}
	text, isErr = e.call(t, policy.ToolFileProofs, map[string]any{"proofs": []map[string]any{{"criterion": "c1", "path": "a_test.go", "suite": "./x", "name": "TestA"}}})
	if want := "filing 2 filed c1 for the run at main. Refused:\n- c3: name is empty\nThe plan's store holds 1 proof. It still owes c3 and c4: file each once its test is written."; !isErr || text != want {
		t.Fatalf("a filing with a refused entry: %q, %v; want %q", text, isErr, want)
	}
	e.proofs.res = gateway.ProofsFiled{Findings: []string{"file_proofs: the task is done, not running: end the session"}, Gated: true}
	text, isErr = e.call(t, policy.ToolFileProofs, map[string]any{"proofs": []map[string]any{{"criterion": "c1", "path": "a_test.go", "suite": "./x", "name": "TestA"}}})
	if want := "file_proofs refused:\n- the task is done, not running: end the session"; !isErr || text != want {
		t.Fatalf("a gated filing: %q, %v; want %q, which asks for no call again", text, isErr, want)
	}
}

// A digest's budget ends before the gateway's one bound on a hand-over to
// factoryd, and that bound before the harness gives up on a tool's answer.
func TestEveryHandOverEndsBeforeTheHarnessGivesUp(t *testing.T) {
	if policy.DigestBudget >= gateway.FactorydTimeout || gateway.FactorydTimeout >= policy.ToolCallLimit {
		t.Errorf("digest budget %s, hand-over bound %s, harness limit %s: want each under the next", policy.DigestBudget, gateway.FactorydTimeout, policy.ToolCallLimit)
	}
}

// away is factoryd's side of a client while it restarts: until up it
// answers by down, then 200 with body.
type away struct {
	up    time.Time
	down  func(*http.Request) (*http.Response, error)
	body  string
	tries []time.Duration
	began time.Time
}

func (a *away) RoundTrip(r *http.Request) (*http.Response, error) {
	a.tries = append(a.tries, time.Since(a.began))
	if time.Now().Before(a.up) {
		return a.down(r)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
}

func refusedDial(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

// revertEnv is a toolEnv of running task 42, a card of source, whose class coder
// lists revert_card and whose class odd does not, before a factoryd that answers
// each ask with status and text. asked are the bodies it got.
func revertEnv(t *testing.T, source string, status int, text string) (e *toolEnv, asked func() []string) {
	t.Helper()
	task := running("coder")
	task.Source = source
	e = newToolEnv(t, task, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	var mu sync.Mutex
	var got []string
	factoryd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.URL.Path+" "+string(b))
		mu.Unlock()
		if status != http.StatusAccepted {
			http.Error(w, text, status)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(factoryd.Close)
	e.escalator.to = &gateway.Factoryd{BaseURL: factoryd.URL, Token: "shared", HTTP: factoryd.Client()}
	return e, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func (e *toolEnv) lists(t *testing.T, tool string) bool {
	t.Helper()
	list, err := e.session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(list.Tools, func(tl *mcp.Tool) bool { return tl.Name == tool })
}

// A clean revert_card reaches factoryd as an ask with the card and the trimmed
// reason, costs nothing, and its answer ends the session.
func TestRevertCardHandsTheCardToFactoryd(t *testing.T) {
	e, asked := revertEnv(t, "mainfix", http.StatusAccepted, "")
	if !e.lists(t, policy.ToolRevertCard) {
		t.Fatal("the repair card of a red main is not offered revert_card")
	}
	text, isErr := e.call(t, policy.ToolRevertCard, map[string]any{"card": 12, "reason": " it broke the build\n"})
	if want := "the merge of card #12 reverts cleanly; this session will end. The factory puts the revert on this card's branch in place of what it holds, and opens the pull request. Stop working now."; isErr || text != want {
		t.Fatalf("answer = %q (error %v), want %q", text, isErr, want)
	}
	got := asked()
	if len(got) != 1 {
		t.Fatalf("factoryd got %q, want one ask", got)
	}
	path, body, _ := strings.Cut(got[0], " ")
	var ask struct {
		TaskID string `json:"task_id"`
		Kind   string `json:"kind"`
		Card   int64  `json:"card"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(body), &ask); err != nil || path != "/internal/escalations" || ask.TaskID != "42" || ask.Kind != "revert" || ask.Card != 12 || ask.Reason != "it broke the build" {
		t.Fatalf("factoryd got %q (%v), want the revert of card 12 with its reason", got[0], err)
	}
	if a := e.lastAudit(t); a.Decision != "revert_requested" || a.Tool != policy.ToolRevertCard || a.Reason != "#12: it broke the build" || len(e.toolLedger()) != 0 {
		t.Fatalf("audit = %+v, ledger %v; want a free revert_requested", a, e.toolLedger())
	}
}

// revert_card is refused at the gateway, and factoryd hears nothing of it: for a
// class that does not list it and a card that repairs no main, which are not
// offered it either, for a task that does not run, and for arguments out of bounds.
func TestRevertCardIsRefusedAtTheGateway(t *testing.T) {
	const noArgs = "refused by policy (refused_arguments): card (the number of the merged card) and reason (1 to 4000 bytes) are required. The tool did not run."
	clean := map[string]any{"card": 12, "reason": "it broke the build"}
	for name, tc := range map[string]struct {
		source string
		change func(*gateway.Task)
		args   map[string]any
		listed bool
		want   string
	}{
		"a class without it": {source: "mainfix", change: func(k *gateway.Task) { k.Classes = []string{"odd"} }, args: clean,
			want: `refused by policy (refused_capability): revert_card is not allowed for capability classes ["odd"] under policy version 7. The tool did not run. Do not retry this call.`},
		"a card of another source": {source: "webhook", args: clean,
			want: "refused by policy (refused_capability): only the repair card of a red main takes a card's work off main. Do what your card asks for. If main needs the revert, ask a human with `escalate`. The tool did not run. Do not retry this call."},
		"a task that does not run": {source: "mainfix", change: func(k *gateway.Task) { k.Status = "in-review" }, args: clean, listed: true,
			want: "refused by policy (refused_task_status): the task is in-review. The tool did not run. Do not retry this call."},
		"no card":            {source: "mainfix", args: map[string]any{"card": 0, "reason": "r"}, listed: true, want: noArgs},
		"a negative card":    {source: "mainfix", args: map[string]any{"card": -1, "reason": "r"}, listed: true, want: noArgs},
		"a blank reason":     {source: "mainfix", args: map[string]any{"card": 12, "reason": " \n"}, listed: true, want: noArgs},
		"a reason of 4001 B": {source: "mainfix", args: map[string]any{"card": 12, "reason": strings.Repeat("r", 4001)}, listed: true, want: noArgs},
	} {
		t.Run(name, func(t *testing.T) {
			e, asked := revertEnv(t, tc.source, http.StatusAccepted, "")
			if tc.change != nil {
				e.store.mu.Lock()
				task := e.store.tasks["42"]
				tc.change(&task)
				e.store.tasks["42"] = task
				e.store.mu.Unlock()
			}
			if got := e.lists(t, policy.ToolRevertCard); got != tc.listed {
				t.Errorf("tools/list offers it: %v, want %v", got, tc.listed)
			}
			if text, isErr := e.call(t, policy.ToolRevertCard, tc.args); !isErr || text != tc.want {
				t.Errorf("answer = %q (error %v), want %q", text, isErr, tc.want)
			}
			if got := asked(); len(got) != 0 {
				t.Errorf("factoryd got %q, want nothing", got)
			}
		})
	}
	t.Run("a reason of 4000 B is taken", func(t *testing.T) {
		e, asked := revertEnv(t, "mainfix", http.StatusAccepted, "")
		if text, isErr := e.call(t, policy.ToolRevertCard, map[string]any{"card": 12, "reason": strings.Repeat("r", 4000)}); isErr || len(asked()) != 1 {
			t.Fatalf("answer = %q (error %v), %d asks; want it handed over", text, isErr, len(asked()))
		}
	})
	t.Run("an argument left out", func(t *testing.T) {
		e, asked := revertEnv(t, "mainfix", http.StatusAccepted, "")
		for _, args := range []map[string]any{{"card": 12}, {"reason": "r"}} {
			if text, isErr := e.call(t, policy.ToolRevertCard, args); !isErr || len(asked()) != 0 {
				t.Errorf("%v: answer = %q (error %v), %d asks; want a refusal", args, text, isErr, len(asked()))
			}
		}
	})
}

// What factoryd refuses reaches the agent word for word, asked once.
func TestRevertCardHandsBackFactorydsRefusal(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	for name, refusal := range map[string]string{
		"no such merged card": "no card of this project merged as #12. Name the card or the pull request whose merge broke main: `git log --first-parent` names both. A commit that no card merged needs no tool: revert it on your branch with `git revert`",
		"off main already":    "the work of card #12 is off main already, so something else keeps main red. Name another card, or fix main on your branch",
		"a conflict": "the revert of card #12 stops at a conflict in commit " + sha + ", so your session goes on. Run `git revert -m 1 " + sha + "` on your branch, resolve each conflict so that the later changes stay, and finish the card. " +
			"Keep the line `This reverts commit` in the commit's message: by it the factory files the work of card #12 again",
	} {
		t.Run(name, func(t *testing.T) {
			e, asked := revertEnv(t, "mainfix", http.StatusUnprocessableEntity, refusal)
			text, isErr := e.call(t, policy.ToolRevertCard, map[string]any{"card": 12, "reason": "it broke the build"})
			if want := "refused by policy (refused_session): " + refusal + ". The tool did not run. Do not retry this call."; !isErr || text != want {
				t.Fatalf("answer = %q (error %v), want %q", text, isErr, want)
			}
			if a := e.lastAudit(t); a.Decision != "refused_session" || a.Reason != refusal || len(asked()) != 1 {
				t.Fatalf("audit = %+v after %d asks, want the refusal of one", a, len(asked()))
			}
		})
	}
}

// An escalation reaches a factoryd that comes back after 4 minutes. On one
// that stays away it gives up after 260 s: the 290 s of a hand-over less the
// 30 s of its last try.
func TestAnEscalationWaitsForARestartOfFactoryd(t *testing.T) {
	for gone, wantErr := range map[time.Duration]bool{4 * time.Minute: false, time.Hour: true} {
		synctest.Test(t, func(t *testing.T) {
			fd := &away{began: time.Now(), up: time.Now().Add(gone), down: refusedDial}
			f := &gateway.Factoryd{BaseURL: "http://factoryd", Token: "shared", HTTP: &http.Client{Transport: fd}}
			err := f.Escalate(t.Context(), "42", gateway.Escalation{Kind: gateway.KindEscalation})
			took := time.Since(fd.began)
			if wantErr && (err == nil || took != 260*time.Second) || !wantErr && (err != nil || took < gone || took > gone+5*time.Second) {
				t.Errorf("gone %s: Escalate = %v after %s", gone, err, took)
			}
		})
	}
}

// The gateway's wait counts what the sandbox's proxy waited: after 270 s
// there, a call has one try with the 20 s left of its 290. A caller that
// leaves ends the wait.
func TestAToolCallsWaitCountsTheProxysAndEndsWithItsCaller(t *testing.T) {
	var began time.Time
	var tries atomic.Int32
	var gaveUp atomic.Int64
	fd := roundTrip(func(r *http.Request) (*http.Response, error) {
		tries.Add(1)
		if by, ok := r.Context().Deadline(); ok {
			gaveUp.Store(int64(by.Sub(began)))
		}
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	})
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "u"}}, Store: e.store, Minter: &fakeMinter{},
		Briefs: &gateway.Factoryd{BaseURL: "http://factoryd", HTTP: &http.Client{Transport: fd}, RetryEvery: 5 * time.Millisecond}})
	ctx, leave := context.WithCancel(t.Context())
	req := httptest.NewRequest(http.MethodGet, "/worker/hand-in", nil).WithContext(ctx)
	req.Header.Set(policy.HeaderWaited, "270s")
	began = time.Now()
	s.Routes("test").ServeHTTP(httptest.NewRecorder(), req)
	if n := tries.Load(); n != 1 || time.Duration(gaveUp.Load()).Round(time.Second) != 20*time.Second {
		t.Fatalf("%d tries, the last with %s left, want one with the 20 s left of 290 after a wait of 270", n, time.Duration(gaveUp.Load()))
	}
	req = httptest.NewRequest(http.MethodGet, "/worker/hand-in", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Routes("test").ServeHTTP(httptest.NewRecorder(), req)
	}()
	for tries.Load() < 4 {
		runtime.Gosched()
	}
	leave()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the wait went on without its caller")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// held is factoryd's 503 before any handler while its work does not run.
func held(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"5"}}, Body: io.NopCloser(strings.NewReader("no work now")), Request: r}, nil
}

// Every call waits out a restart of factoryd of 4 minutes, since no handler saw the refused tries. A failure after factoryd
// took the call is final: a write may have happened.
func TestEveryCallWaitsOutARestartOfFactoryd(t *testing.T) {
	calls := map[string]func(context.Context, *gateway.Factoryd) error{
		"brief":   func(ctx context.Context, f *gateway.Factoryd) error { _, err := f.Brief(ctx, "42"); return err },
		"hand-in": func(ctx context.Context, f *gateway.Factoryd) error { _, err := f.HandIn(ctx, "42"); return err },
		"text": func(ctx context.Context, f *gateway.Factoryd) error {
			return f.StoreSessionBrief(ctx, "42", "s", "text")
		},
		"delegate": func(ctx context.Context, f *gateway.Factoryd) error {
			_, err := f.Delegate(ctx, "42", gateway.Delegation{})
			return err
		},
		"proofs": func(ctx context.Context, f *gateway.Factoryd) error {
			_, err := f.FileProofs(ctx, "42", nil)
			return err
		},
		"answer": func(ctx context.Context, f *gateway.Factoryd) error {
			_, err := f.FileAnswer(ctx, "42", "file_repro", nil)
			return err
		},
		"health": func(ctx context.Context, f *gateway.Factoryd) error {
			_, err := f.DeploymentHealth(ctx, "42", "d", "")
			return err
		},
		"ci log": func(ctx context.Context, f *gateway.Factoryd) error {
			_, err := f.CILog(ctx, "42", gateway.CILogIn{})
			return err
		},
		"image": func(ctx context.Context, f *gateway.Factoryd) error {
			_, err := f.LookAtImage(ctx, "42", gateway.AnalyzeImageIn{})
			return err
		},
		"digest": func(ctx context.Context, f *gateway.Factoryd) error {
			_, _, err := f.Digest(ctx, "42", gateway.DigestIn{})
			return err
		},
	}
	broken := func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	cut := func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }
	for name, ask := range calls {
		const gone = 4 * time.Minute
		for how, tc := range map[string]struct {
			down func(*http.Request) (*http.Response, error)
			ok   bool
		}{"refused": {refusedDial, true}, "held": {held, true}, "a 500": {broken, false}, "cut": {cut, false}} {
			synctest.Test(t, func(t *testing.T) {
				fd := &away{began: time.Now(), up: time.Now().Add(gone), down: tc.down, body: "{}"}
				err := ask(t.Context(), &gateway.Factoryd{BaseURL: "http://factoryd", Token: "shared", HTTP: &http.Client{Transport: fd}})
				if tc.ok && err != nil || !tc.ok && (err == nil || len(fd.tries) != 1) {
					t.Errorf("%s, factoryd %s: %v after tries at %v", name, how, err, fd.tries)
				}
			})
		}
	}
	// a factoryd that stays away ends the ask inside the harness's limit
	synctest.Test(t, func(t *testing.T) {
		fd := &away{began: time.Now(), up: time.Now().Add(time.Hour), down: refusedDial}
		_, err := (&gateway.Factoryd{BaseURL: "http://factoryd", HTTP: &http.Client{Transport: fd}}).CILog(t.Context(), "42", gateway.CILogIn{})
		if took := time.Since(fd.began); err == nil || took != 260*time.Second {
			t.Errorf("CILog = %v after %s, want its error after 260 s: 30 s are left for a last try", err, took)
		}
	})
}

func hex64(c string) string { return strings.Repeat(c, 64) }

// storeList is the store's list of the tool tests: two golang lines, a node
// and a debian line, a chart archive and a bootstrap line.
var storeList, _ = pins.ParseImages("# the builds\n" +
	"docker.io/library/golang:1.26.12@sha256:" + hex64("a") + " patch group go\n" +
	"docker.io/library/golang:1.26.11-alpine@sha256:" + hex64("b") + "\n" +
	"docker.io/library/node:24-bookworm-slim@sha256:" + hex64("c") + "\n" +
	"docker.io/library/debian:bookworm-slim@sha256:" + hex64("d") + "\n" +
	"https://example.com/golang-chart-1.0.0.tgz@sha256:" + hex64("e") + " helm\n" +
	"registry.k8s.io/pause:3.10.2@sha256:" + hex64("f") + " bootstrap hold\n")

// storePolicy is toolPolicy with the task's project on template ts-go, whose
// Dockerfile pins golang and node with markers, and a second project whose
// template pins golang its own way.
func storePolicy() policy.Version {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Projects = map[string]policy.ProjectConfig{
		"code":  {Repository: "sf/code", Template: "ts-go"},
		"other": {Repository: "sf/other", Template: "other"},
	}
	pv.Templates = map[string]map[string]string{
		"ts-go": {
			"AGENTS.md": "# pin docker.io/library/golang:*.*.*\n",
			"Dockerfile": "ARG UPSTREAM=git.aisoftwarefactory.world/upstream/\n" +
				"# pin docker.io/library/node:24-bookworm-slim\n" +
				"FROM ${UPSTREAM}docker.io/library/node:24-bookworm-slim@sha256:" + hex64("c") + " AS web\n" +
				"\n" +
				"# pin docker.io/library/golang:*.*.*\n" +
				"FROM ${UPSTREAM}docker.io/library/golang:1.26.12@sha256:" + hex64("a") + " AS build\n",
		},
		"other": {"Dockerfile": "# pin docker.io/library/golang:*.*.*\nFROM golang:other-project\n"},
	}
	return pv
}

// store_images answers the list's lines that match the name and, for each
// image of them, the lines that the task's own project's template writes
// for it under its marker.
func TestStoreImagesAnswersTheMatchingLinesAndTheTemplatesLines(t *testing.T) {
	e := newToolEnv(t, running("coder"), storePolicy())
	golang := "Your project's template ts-go names docker.io/library/golang in Dockerfile at line 5. Write it the same way:\n" +
		"# pin docker.io/library/golang:*.*.*\n" +
		"FROM ${UPSTREAM}docker.io/library/golang:1.26.12@sha256:" + hex64("a") + " AS build"
	for _, c := range []struct{ name, want string }{
		{" golang ", "The image store's lines that match \"golang\":\n" +
			"docker.io/library/golang:1.26.12@sha256:" + hex64("a") + "\n" +
			"docker.io/library/golang:1.26.11-alpine@sha256:" + hex64("b") + "\n" + golang},
		{"${UPSTREAM}docker.io/library/node:24", "The image store's lines that match \"docker.io/library/node:24\":\n" +
			"docker.io/library/node:24-bookworm-slim@sha256:" + hex64("c") + "\n" +
			"Your project's template ts-go names docker.io/library/node in Dockerfile at line 2. Write it the same way:\n" +
			"# pin docker.io/library/node:24-bookworm-slim\n" +
			"FROM ${UPSTREAM}docker.io/library/node:24-bookworm-slim@sha256:" + hex64("c") + " AS web"},
		{"pause", "The image store's lines that match \"pause\":\n" +
			"registry.k8s.io/pause:3.10.2@sha256:" + hex64("f")},
	} {
		text, isErr := e.call(t, policy.ToolStoreImages, map[string]any{"name": c.name})
		if isErr || text != c.want {
			t.Errorf("%q = %v\n%s\nwant\n%s", c.name, isErr, text, c.want)
		}
	}
	if a := e.lastAudit(t); a.Tool != policy.ToolStoreImages || a.Decision != "store_images_read" || a.Reason != "pause" {
		t.Errorf("audit = %+v", a)
	}
}

// A reference the list does not name answers that fact and the lines of the
// same image name, so the session can choose; a name the list does not hold
// at all answers the names it does hold.
func TestStoreImagesAnswersTheNearestLinesOfAReferenceItLacks(t *testing.T) {
	e := newToolEnv(t, running("coder"), storePolicy())
	for _, c := range []struct{ name, want string }{
		{"git.aisoftwarefactory.world/upstream/docker.io/library/golang:1.26-bookworm@sha256:" + hex64("9"),
			"No line of the image store matches \"docker.io/library/golang:1.26-bookworm@sha256:" + hex64("9") + "\". Its lines of the name golang:\n" +
				"docker.io/library/golang:1.26.12@sha256:" + hex64("a") + "\n" +
				"docker.io/library/golang:1.26.11-alpine@sha256:" + hex64("b") + "\n" +
				"Your project's template ts-go names docker.io/library/golang in Dockerfile at line 5. Write it the same way:\n" +
				"# pin docker.io/library/golang:*.*.*\n" +
				"FROM ${UPSTREAM}docker.io/library/golang:1.26.12@sha256:" + hex64("a") + " AS build"},
		{"python:3.13", "No line of the image store matches \"python:3.13\", and none is of the name python. " +
			"Its images are of these names: debian, golang, node, pause."},
	} {
		text, isErr := e.call(t, policy.ToolStoreImages, map[string]any{"name": c.name})
		if isErr || text != c.want {
			t.Errorf("%q = %v\n%s\nwant\n%s", c.name, isErr, text, c.want)
		}
	}
	const empty = "refused by policy (refused_arguments): pass name: an image's name or a part of its reference, such as golang or node:24. The tool did not run."
	if text, isErr := e.call(t, policy.ToolStoreImages, map[string]any{"name": "  "}); !isErr || text != empty {
		t.Errorf("an empty name = %q, %v, want %q", text, isErr, empty)
	}
}

// The answer holds at most 10 lines of the list and counts the rest.
func TestStoreImagesCutsALongAnswer(t *testing.T) {
	list := ""
	for i := range 12 {
		list += fmt.Sprintf("docker.io/library/x%02d:1@sha256:%s\n", i, hex64("a"))
	}
	images, err := pins.ParseImages(list)
	if err != nil {
		t.Fatal(err)
	}
	keep := storeList
	storeList = images
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	storeList = keep
	text, isErr := e.call(t, policy.ToolStoreImages, map[string]any{"name": "library/x"})
	lines := strings.Split(text, "\n")
	if isErr || len(lines) != 12 || lines[0] != "The image store's lines that match \"library/x\":" ||
		lines[10] != "docker.io/library/x09:1@sha256:"+hex64("a") || lines[11] != "And 2 more: name the image closer." {
		t.Errorf("a long answer = %v\n%s", isErr, text)
	}
}

// The tool reads the template of the task's own project alone, and a
// project without a template gets the list's lines alone.
func TestStoreImagesReadsOnlyTheTasksOwnProject(t *testing.T) {
	pv := storePolicy()
	task := running("coder")
	task.Repository = "sf/plain"
	pv.Projects["plain"] = policy.ProjectConfig{Repository: "sf/plain"}
	e := newToolEnv(t, task, pv)
	text, isErr := e.call(t, policy.ToolStoreImages, map[string]any{"name": "golang:1.26.12"})
	want := "The image store's lines that match \"golang:1.26.12\":\n" +
		"docker.io/library/golang:1.26.12@sha256:" + hex64("a")
	if isErr || text != want {
		t.Errorf("a project without a template = %v\n%s\nwant\n%s", isErr, text, want)
	}
}

// Until a class lists store_images, a session of it neither sees the tool nor calls it: the
// gateway that holds the tool changes nothing for a policy that does not name it.
func TestStoreImagesIsOfferedToNoClassThatDoesNotListIt(t *testing.T) {
	pv := storePolicy()
	delete(pv.Document.Classes["coder"].Tools, policy.ToolStoreImages)
	e := newToolEnv(t, running("coder"), pv)
	list, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == policy.ToolStoreImages }) {
		t.Fatal("tools/list offers store_images to a class that does not list it")
	}
	if text, isErr := e.call(t, policy.ToolStoreImages, map[string]any{"name": "golang"}); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("a call = %q, %v, want refused_capability", text, isErr)
	}
}
