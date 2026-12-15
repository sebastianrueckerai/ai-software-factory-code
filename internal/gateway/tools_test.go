package gateway

import (
	"sync/atomic"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	asks    []Escalation
	err     error
}

func (f *fakeEscalator) Escalate(_ context.Context, taskID string, e Escalation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join([]string{taskID, e.Kind, e.Question, e.Reason, e.Recommendation, e.Tried, e.Needs}, "|"))
	f.choices = append(f.choices, e.Choices)
	f.asks = append(f.asks, e)
	return f.err
}

type fakeProofsFiler struct {
	mu    sync.Mutex
	calls []string
	in    [][]ProofIn
	res   ProofsFiled
	err   error
}

func (f *fakeProofsFiler) FileProofs(_ context.Context, taskID string, proofs []ProofIn) (ProofsFiled, error) {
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
	res   AnswerFiled
	err   error
}

func (f *fakeAnswerFiler) FileAnswer(_ context.Context, _, tool string, answer json.RawMessage) (AnswerFiled, error) {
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

type fakeImageLooker struct {
	mu    sync.Mutex
	calls []string
	text  string
	err   error
}

func (f *fakeImageLooker) LookAtImage(_ context.Context, taskID string, in AnalyzeImageIn) (string, error) {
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

func (f *fakeDigester) Digest(_ context.Context, taskID string, in DigestIn) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, taskID+"|"+in.Path+"|"+in.Ask)
	return f.text, f.parts, f.err
}

type toolEnv struct {
	deployments *fakeDeploymentReader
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

func newToolEnv(t *testing.T, task Task, pv policy.Version) *toolEnv {
	t.Helper()
	return newToolEnvAs(t, task, pv, "s-1")
}

// newToolEnvAs is newToolEnv for a token bound to session, "" for a call
// that comes from no worker pod.
func newToolEnvAs(t *testing.T, task Task, pv policy.Version, session string) *toolEnv {
	t.Helper()
	store := newMemStore(task)
	store.setPolicy(pv)
	providers := newFakeProviders(t)
	esc := &fakeEscalator{}
	proofs := &fakeProofsFiler{}
	answers := &fakeAnswerFiler{}
	delegator := &fakeDelegator{}
	deployments := &fakeDeploymentReader{text: "deployment web: 2/2 ready"}
	looker := &fakeImageLooker{text: "img1.png (Screenshot.png): a login form, the button grey"}
	digester := &fakeDigester{text: "docs/plan.md: two cards, the store first", parts: 1}
	s := NewServer(ServerOptions{
		Auth: fakeAuth{id: Identity{TaskID: task.ID, SAUID: "u", Session: session}}, Store: store, Minter: &fakeMinter{}, Prices: testPrices,
		Firecrawl: &Firecrawl{BaseURL: providers.URL, Key: "fc-key", HTTP: providers.Client()},
		Replicate: &Replicate{BaseURL: providers.URL, Key: "r8-key", HTTP: providers.Client(), CancelBackoff: time.Millisecond},
		Fal:       &Fal{RunURL: providers.URL, APIURL: providers.URL, Key: "fal-key", HTTP: providers.Client()},
		Escalator: esc, ProofsFiler: proofs, AnswerFiler: answers, Delegator: delegator,
		DeploymentReader: deployments, ImageLooker: looker, Digester: digester,
	})
	srv := httptest.NewServer(s.Routes("test"))
	t.Cleanup(srv.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	clientSession, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clientSession.Close() })
	return &toolEnv{store: store, providers: providers, escalator: esc, proofs: proofs, answers: answers, delegator: delegator, deployments: deployments, looker: looker, digester: digester, session: clientSession}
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
func (e *toolEnv) lastAudit(t *testing.T) AuditRow {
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

func running(classes ...string) Task {
	return Task{ID: "42", BudgetEUR: 1, Status: "running", Classes: classes, Repository: "sf/code"}
}

func near6(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// tools/list shows only what the task's classes may call, from the same
// check that decides a call: a hidden tool called anyway is refused and
// audited like any tool the class lacks.
func TestMCPListsOnlyTheClassTools(t *testing.T) {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Document.Classes["reader"] = policy.Class{Models: []string{"small"}, Tools: map[string]policy.ToolCap{
		policy.ToolWebSearch: {MaxRequests: 3, MaxEUR: 0.1}, policy.ToolRequestInfo: {}}}
	for _, tc := range []struct {
		classes []string
		want    string
	}{
		{[]string{"reader"}, "request_info,web_search"},
		{[]string{"odd"}, ""},
	} {
		e := newToolEnv(t, running(tc.classes...), pv)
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

func TestMCPRefusesWithoutIdentity(t *testing.T) {
	store := newMemStore(running("coder"))
	s := NewServer(ServerOptions{Auth: fakeAuth{err: errors.New("no token")}, Store: store, Minter: &fakeMinter{}, Prices: testPrices})
	srv := httptest.NewServer(s.Routes("test"))
	defer srv.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if _, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", MaxRetries: -1}, nil); err == nil {
		t.Fatal("connected without a task identity")
	}
	if rows := store.auditRows(); len(rows) == 0 || rows[0].Decision != "refused_auth" {
		t.Fatalf("audit = %+v, want refused_auth", rows)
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

// A session's paid tool call holds the gate reserve out of its card's headroom as its model
// calls do, and a call from no worker pod keeps the full headroom. With the reserve taking
// all of 0.40 EUR free, a scrape's hold no longer fits and is refused_budget.
func TestAPaidToolCallHoldsTheGateReserveOut(t *testing.T) {
	task := running("coder")
	task.SpentEUR = 0.6
	args := map[string]any{"url": "https://example.com"}
	e := newToolEnv(t, task, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolWebScrape, args)
	if !isErr || !strings.Contains(text, "refused_budget") || !strings.Contains(text, "the card spent 0.60 EUR, and 0.40 EUR is held for the review and the audit") ||
		len(e.store.reqs) != 1 || e.store.reqs[0].ReserveEUR != policy.DefaultGateReserveEUR {
		t.Fatalf("session scrape = %q (error %v) with requests %+v, want refused_budget holding the 0.40 EUR reserve", text, isErr, e.store.reqs)
	}
	e = newToolEnvAs(t, task, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}), "")
	if text, isErr := e.call(t, policy.ToolWebScrape, args); isErr || len(e.store.reqs) != 1 || e.store.reqs[0].ReserveEUR != 0 {
		t.Fatalf("scrape from no pod = %q (error %v) with requests %+v, want it served with no reserve", text, isErr, e.store.reqs)
	}
}

// Replicate: held at 90 s of CPU (0.009), booked at predict_time 0.5 s x
// 0.0001 = 0.00005.
func TestReplicateBooksPredictTime(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolReplicate, map[string]any{"model": "replicate/hello-world", "input": map[string]any{"text": "Stage7"}})
	if isErr || text != `"hello Stage7"` {
		t.Fatalf("predict = %q (error %v)", text, isErr)
	}
	if l := e.toolLedger(); len(l) != 1 || !near6(l[0].eur, 0.00005) {
		t.Fatalf("ledger = %+v, want 0.00005", l)
	}
	if a := e.lastAudit(t); !near6(*a.HoldEUR, 0.009) {
		t.Fatalf("hold = %v, want 0.009", *a.HoldEUR)
	}
}

// A model the policy names no hardware for is refused before any call.
func TestReplicateUnknownHardwareRefusedBeforeTheCall(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolReplicate, map[string]any{"model": "stability-ai/sdxl", "input": map[string]any{}})
	if !isErr || !strings.Contains(text, "refused by policy (refused_price)") || !strings.Contains(text, "no hardware in the policy") {
		t.Fatalf("result = %q", text)
	}
	if n := len(e.providers.calls); n != 0 {
		t.Fatalf("provider called %d times: %v", n, e.providers.calls)
	}
	if e.lastAudit(t).Decision != "refused_price" || len(e.toolLedger()) != 0 {
		t.Fatal("refusal not audited, or booked")
	}
}

// fal: a flat price per request, and a price per megapixel rounded up per
// image (two 1024x768 images = 2 MP x 0.003 = 0.006, held at 4 MP = 0.012).
func TestFalBooksPricedUnits(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	if text, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/any-llm", "input": map[string]any{"prompt": "ping"}}); isErr || !strings.Contains(text, "pong") {
		t.Fatalf("any-llm = %q (error %v)", text, isErr)
	}
	if got := e.providers.auths["POST /fal-ai/any-llm"]; got != "Key fal-key" {
		t.Fatalf("fal auth = %q", got)
	}
	if _, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/flux/schnell", "input": map[string]any{"prompt": "a cat"}}); isErr {
		t.Fatal("flux refused")
	}
	l := e.toolLedger()
	if len(l) != 2 || !near6(l[0].eur, 0.001) || !near6(l[1].eur, 0.006) {
		t.Fatalf("ledger = %+v, want 0.001 and 0.006", l)
	}
	if a := e.lastAudit(t); !near6(*a.HoldEUR, 0.012) {
		t.Fatalf("flux hold = %v, want 0.012", *a.HoldEUR)
	}
	// the price is cached: one pricing call per endpoint
	e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/any-llm", "input": map[string]any{"prompt": "ping"}})
	if n := e.providers.called("GET /v1/models/pricing?endpoint_id=fal-ai/any-llm"); n != 1 {
		t.Fatalf("pricing fetched %d times, want 1", n)
	}
}

func TestToolRefusedByClass(t *testing.T) {
	e := newToolEnv(t, running("odd"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"})
	if !isErr || !strings.Contains(text, "refused_capability") || !strings.Contains(text, "Do not retry") {
		t.Fatalf("result = %q", text)
	}
	if a := e.lastAudit(t); a.Decision != "refused_capability" || a.Tool != policy.ToolWebScrape || *a.PolicyVersion != 7 {
		t.Fatalf("audit = %+v", a)
	}
	if len(e.providers.calls) != 0 {
		t.Fatal("provider called")
	}
}

func TestToolRefusedByRequestCount(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 1, MaxEUR: 0.2}))
	if _, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); isErr {
		t.Fatal("first call refused")
	}
	text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"})
	if want := "refused by policy (refused_tool_requests): web_scrape: 1 of 1 calls used on this card: go on without it. The tool did not run. Do not retry this call."; !isErr || text != want {
		t.Fatalf("second call = %q", text)
	}
	if n := e.providers.called("POST /v2/scrape"); n != 1 {
		t.Fatalf("firecrawl called %d times, want 1", n)
	}
}

// 0.012 EUR on the tool: two calls use 0.01, a third's 0.005 does not fit.
func TestToolRefusedByEuros(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 10, MaxEUR: 0.012}))
	for range 2 {
		if _, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); isErr {
			t.Fatal("call refused")
		}
	}
	if text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); !isErr || !strings.Contains(text, "refused_tool_eur") {
		t.Fatalf("third call = %q", text)
	}
}

func TestToolRefusedByDayAndTask(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 10, MaxEUR: 0.2}))
	e.store.mu.Lock()
	e.store.day = 19.998 // 0.002 left today, the scrape's worst case is 0.005
	e.store.mu.Unlock()
	if text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); !isErr || !strings.Contains(text, "refused_day_cap") {
		t.Fatalf("under a full day = %q", text)
	}
	e2 := newToolEnv(t, Task{ID: "42", BudgetEUR: 0.004, Status: "running", Classes: []string{"coder"}}, toolPolicy(policy.ToolCap{MaxRequests: 10, MaxEUR: 0.2}))
	if text, isErr := e2.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); !isErr || !strings.Contains(text, "refused_budget") {
		t.Fatalf("over the task budget = %q", text)
	}
	if len(e.providers.calls)+len(e2.providers.calls) != 0 {
		t.Fatal("provider called")
	}
}

// The scrape's worst case is 0.005 EUR; linkshort's file caps the project
// at 0.002 a month.
func TestToolRefusedByProjectCap(t *testing.T) {
	task := running("coder")
	task.Repository = "linkshort/linkshort"
	pv := toolPolicy(policy.ToolCap{MaxRequests: 10, MaxEUR: 0.2})
	pv.Projects = map[string]policy.ProjectConfig{"linkshort": {Repository: "linkshort/linkshort", Budget: &policy.ProjectBudget{MonthEUR: 0.002}}}
	e := newToolEnv(t, task, pv)
	text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"})
	if !isErr || !strings.Contains(text, policy.RefusedProjectCap) ||
		!strings.Contains(text, "the tool call's worst case exceeds the project's remaining month headroom (budget.month_eur in projects/linkshort.yaml)") {
		t.Fatalf("under linkshort's cap = %q", text)
	}
	if len(e.providers.calls) != 0 {
		t.Fatal("provider called")
	}
	if r := e.store.reqs[0]; r.Project != "linkshort" || r.ProjectEUR != 0.002 {
		t.Fatalf("hold request = %+v, want linkshort's cap 0.002", r)
	}
}

func TestToolRefusedWhenTaskNotRunning(t *testing.T) {
	e := newToolEnv(t, Task{ID: "42", BudgetEUR: 1, Status: "waiting-human", Classes: []string{"coder"}}, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	if text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); !isErr || !strings.Contains(text, "refused_task_status") {
		t.Fatalf("result = %q", text)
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

// An escalation raised while factoryd restarts (unreachable, erring, or
// with no live session yet) is retried until the reattached session takes
// it; a refusal of the escalation itself is answered at once.
func TestFactorydEscalateClientRetriesThroughARestart(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusConflict)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client(), RetryFor: time.Second, RetryEvery: time.Millisecond}
	if err := f.Escalate(context.Background(), "t-1", Escalation{Kind: "escalation", Question: "q?"}); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("calls = %d, want the two refusals retried, then the accept", n)
	}

	calls.Store(0)
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer refusing.Close()
	f = &Factoryd{BaseURL: refusing.URL, Token: "shared", HTTP: refusing.Client(), RetryFor: time.Second, RetryEvery: time.Millisecond}
	if err := f.Escalate(context.Background(), "t-1", Escalation{Kind: "escalation"}); err == nil {
		t.Fatal("a refused escalation returned no error")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want the refusal answered at once", n)
	}

	calls.Store(0)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusConflict)
	}))
	defer down.Close()
	f = &Factoryd{BaseURL: down.URL, Token: "shared", HTTP: down.Client(), RetryFor: 250 * time.Millisecond, RetryEvery: 10 * time.Millisecond}
	if err := f.Escalate(context.Background(), "t-1", Escalation{Kind: "escalation"}); err == nil {
		t.Fatal("an escalation nobody took within the bound returned no error")
	}
	if n := calls.Load(); n < 2 {
		t.Fatalf("calls = %d, want retries until the bound", n)
	}
}

// An endpoint that returns more than the bound anyway books that real cost against the
// smaller hold, loudly audited. A fal cap then refuses the next call, where booking the hold
// would have left it inside the cap.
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
	if text, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/flux/dev", "input": map[string]any{"prompt": "x", "image_size": "square"}}); !isErr || !strings.Contains(text, "refused_tool_eur") {
		t.Fatalf("next call = %q, want refused_tool_eur (0.25 used + 0.10 > 0.3)", text)
	}
}

// A cancel that never lands books the hold (90 s x 0.0001 = 0.009) and says
// so loudly, with the prediction id.
func TestReplicateCancelFailureIsLoud(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	e.providers.bodies["POST /v1/predictions"] = `{"id":"p1","status":"processing","output":null,"error":null,"metrics":{}}`
	e.providers.fails["POST /v1/predictions/p1/cancel"] = 100
	if text, isErr := e.call(t, policy.ToolReplicate, map[string]any{"model": "replicate/hello-world", "input": map[string]any{"text": "x"}}); !isErr || !strings.Contains(text, "REPLICATE CANCEL FAILED") {
		t.Fatalf("result = %q", text)
	}
	if n := e.providers.called("POST /v1/predictions/p1/cancel"); n != 4 {
		t.Fatalf("cancel sent %d times, want 4", n)
	}
	if l := e.toolLedger(); len(l) != 1 || !near6(l[0].eur, 0.009) {
		t.Fatalf("ledger = %+v, want the hold 0.009", l)
	}
	if a := e.lastAudit(t); a.Decision != "error_tool" || !strings.Contains(a.Reason, "REPLICATE CANCEL FAILED: prediction p1") {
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

// unmarshalCosts reads the task_costs answer's figures.
func unmarshalCosts(t *testing.T, text string) taskCostsAnswer {
	t.Helper()
	var got taskCostsAnswer
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("task_costs = %q: %v", text, err)
	}
	return got
}

// A named task of another project, and a task_id no row holds, are each
// refused with a reason, leak no figures and are audited.
func TestTaskCostsCrossProject(t *testing.T) {
	e := newToolEnv(t, Task{ID: "50", BudgetEUR: 8, Status: "running", Classes: []string{"planner"}, Repository: "sf/code"}, costsPolicy())
	e.store.addTask(Task{ID: "52", BudgetEUR: 9, SpentEUR: 9, Status: "running", Classes: []string{"coder"}, Repository: "sf/other"})
	e.store.addAudit(AuditRow{TaskID: "52", PromptTokens: 999, OutputTokens: 999})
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
	var refusals []AuditRow
	for _, r := range e.store.auditRows() {
		if r.Tool == policy.ToolTaskCosts {
			refusals = append(refusals, r)
		}
	}
	if len(refusals) != 2 || refusals[0].Decision != "refused_capability" || refusals[1].Decision != "refused_arguments" {
		t.Fatalf("audit rows = %+v, want the two refusals", refusals)
	}
}

// A code-session class passing task_id is refused with a reason naming
// the parameter as the supervising classes' read; its own figures stay
// readable without the parameter.
func TestTaskCostsTaskIDClass(t *testing.T) {
	task := Task{ID: "42", BudgetEUR: 1, Status: "running", Classes: []string{"coder"}, Repository: "sf/code"}
	e := newToolEnv(t, task, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	e.store.addTask(Task{ID: "43", BudgetEUR: 2, Status: "running", Classes: []string{"coder"}, Repository: "sf/code"})
	text, isErr := e.call(t, policy.ToolTaskCosts, map[string]any{"task_id": "43"})
	if !isErr || !strings.Contains(text, "refused_capability") ||
		!strings.Contains(text, "`task_id` is a read for supervising classes (a plan session)") {
		t.Fatalf("coder with task_id = %q, want the refusal naming the parameter", text)
	}
	text, isErr = e.call(t, policy.ToolTaskCosts, nil)
	if isErr {
		t.Fatalf("coder without task_id = %q", text)
	}
	if got := unmarshalCosts(t, text); got.TaskID != "42" || !near6(got.BudgetEUR, 1) || got.Calls != 0 {
		t.Fatalf("own figures = %+v", got)
	}
}

type fakeDelegator struct {
	calls []Delegation
	err   error
}

func (f *fakeDelegator) Delegate(ctx context.Context, taskID string, d Delegation) (Delegated, error) {
	f.calls = append(f.calls, d)
	return Delegated{Issue: 77, TaskID: "t-child"}, f.err
}

func TestDelegateTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 3, MaxEUR: 0.2}))
	for field, line := range map[string]string{"title": "the work, verb first, plain words, under 70 characters",
		"why": "one sentence: why this work exists", "summary": "what gets built, what it changes, how it is checked, under 600 characters"} {
		if got := delegateSchema.Properties[field].Description; got != line {
			t.Errorf("the schema's %s = %q, want %q", field, got, line)
		}
	}
	in := map[string]any{"title": "Add the rung index", "why": "So the board reads cards by rung at once.",
		"summary": "An index on tasks.rung. A test reads the plan.", "brief": "In store.go add an index on tasks.rung; a test reads it.",
		"acceptance": []string{"TestRungIndex passes"}}
	text, isErr := e.call(t, policy.ToolDelegate, in)
	if isErr || !strings.Contains(text, "issue #77 (card t-child) on the cheap rung") {
		t.Fatalf("delegate = %q (%v)", text, isErr)
	}
	d := e.delegator
	if len(d.calls) != 1 || !reflect.DeepEqual(d.calls[0], Delegation{Title: "Add the rung index", Why: "So the board reads cards by rung at once.",
		Summary: "An index on tasks.rung. A test reads the plan.", Brief: "In store.go add an index on tasks.rung; a test reads it.", Acceptance: []string{"TestRungIndex passes"}}) {
		t.Fatalf("hand-over = %+v", d.calls)
	}
	if a := e.lastAudit(t); a.Decision != "delegated" || a.Tool != policy.ToolDelegate {
		t.Fatalf("audit = %+v", a)
	}
	if text, isErr := e.call(t, policy.ToolDelegate, map[string]any{"title": "Add the index", "why": "w", "summary": "s"}); !isErr || len(d.calls) != 1 {
		t.Fatalf("a delegate without a brief = %q (%v), calls %d; want refused", text, isErr, len(d.calls))
	}
	const noAcceptance = "refused by policy (refused_arguments): delegate: the acceptance list is empty: add one item for each test or check that shows the work is done. The tool did not run."
	for _, list := range [][]string{nil, {}, {" ", ""}} {
		bad := map[string]any{"title": "Add the index", "why": "w", "summary": "s", "brief": "In store.go add an index.", "acceptance": list}
		if list == nil {
			delete(bad, "acceptance")
		}
		if text, isErr := e.call(t, policy.ToolDelegate, bad); !isErr || text != noAcceptance || len(d.calls) != 1 {
			t.Fatalf("a delegate with acceptance %q = %q (%v), calls %d; want the refusal", list, text, isErr, len(d.calls))
		}
	}
	many := make([]string, 11)
	for i := range many {
		many[i] = fmt.Sprintf("TestCase%d passes", i)
	}
	const tooMany = "refused by policy (refused_arguments): delegate: the acceptance list holds 11 items, at most 10: keep the 10 checks that show the work is done. The tool did not run."
	if text, isErr := e.call(t, policy.ToolDelegate, map[string]any{"title": "Add the index", "why": "w", "summary": "s", "brief": "In store.go add an index.", "acceptance": many}); !isErr || text != tooMany || len(d.calls) != 1 {
		t.Fatalf("eleven acceptance items = %q (%v), calls %d; want the refusal", text, isErr, len(d.calls))
	}
	const lines = "The title has 103 characters. Keep it under 70."
	d.err = &providerError{status: http.StatusBadRequest, body: lines + "\n", decision: RefusedBrief}
	if text, isErr := e.call(t, policy.ToolDelegate, in); !isErr || text != lines {
		t.Fatalf("factoryd's refusal of the brief = %q (%v), want %q", text, isErr, lines)
	}
	if a := e.lastAudit(t); a.Decision != RefusedBrief {
		t.Fatalf("audit = %+v, want refused_brief", a)
	}
	d.err = &providerError{status: http.StatusBadRequest, body: "task_id, a title of 1 to 255 characters and a brief are required\n"}
	if _, isErr := e.call(t, policy.ToolDelegate, in); !isErr {
		t.Fatal("a 400 filed")
	}
	if a := e.lastAudit(t); a.Decision != "error_delegate" {
		t.Fatalf("a validation 400's audit = %+v, want error_delegate", a)
	}
}

// bearerAuth identifies a bearer token it maps, as the JWT check
// identifies a sandbox's token; any other bearer, factoryd's shared one
// too, is no sandbox's.
type bearerAuth map[string]Identity

func (b bearerAuth) Authenticate(r *http.Request) (Identity, error) {
	if id, ok := b[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]; ok {
		return id, nil
	}
	return Identity{}, errors.New("not a JWT")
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

func (f *fakeBriefer) StoreSessionBrief(_ context.Context, taskID, session, text string) error {
	f.stored = append(f.stored, taskID+"/"+session+": "+text)
	return f.err
}

// A session's worker stores the text it gave its first model call as the task and session its
// ServiceAccount token names. An unidentified call stores none, a text past the model call's
// bound is refused whole, and one factoryd fails to store answers 502 with its reason.
func TestWorkerSessionBriefIsTheSessionsOwn(t *testing.T) {
	old := maxBodyBytes
	maxBodyBytes = 16
	t.Cleanup(func() { maxBodyBytes = old })
	for name, tc := range map[string]struct {
		token, header, text string
		err                 error
		status              int
		body                string
		stored              []string
	}{
		"the session's token":           {token: "jwt-s1", text: "the text", status: 204, stored: []string{"t1/s1: the text"}},
		"a header naming another card":  {token: "jwt-s1", header: "t2", text: "the text", status: 204, stored: []string{"t1/s1: the text"}},
		"a token of no session's pod":   {token: "jwt-t1", text: "the text", status: 403, body: "a session's worker pod"},
		"factoryd's bearer":             {token: testFactorydToken, header: "t2", text: "the text", status: 401, body: "not a JWT"},
		"no token":                      {text: "the text", status: 401, body: "not a JWT"},
		"no text":                       {token: "jwt-s1", status: 400, body: "no text"},
		"a text past the bound":         {token: "jwt-s1", text: "seventeen bytes!!", status: 413, body: "over 16 bytes"},
		"a text factoryd cannot store":  {token: "jwt-s1", text: "the text", err: errors.New("factoryd answered 503"), status: 502, body: "the session's brief of t1: factoryd answered 503", stored: []string{"t1/s1: the text"}},
		"a text at the bound, verbatim": {token: "jwt-s1", text: "sixteen bytes!!!", status: 204, stored: []string{"t1/s1: sixteen bytes!!!"}},
	} {
		t.Run(name, func(t *testing.T) {
			briefs := &fakeBriefer{err: tc.err}
			s := NewServer(ServerOptions{Auth: bearerAuth{"jwt-t1": {TaskID: "t1"}, "jwt-s1": {TaskID: "t1", Session: "s1"}}, Store: newMemStore(), Minter: &fakeMinter{},
				LiteLLMURL: "http://127.0.0.1:1", Briefs: briefs, FactorydToken: testFactorydToken})
			r := httptest.NewRequest(http.MethodPost, "/worker/session-brief", strings.NewReader(tc.text))
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.header != "" {
				r.Header.Set(HeaderFactoryTask, tc.header)
				r.Header.Set(HeaderFactoryPurpose, policy.PurposeOperator)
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
			s := NewServer(ServerOptions{Auth: bearerAuth{"jwt-t1": {TaskID: "t1"}}, Store: newMemStore(), Minter: &fakeMinter{}, LiteLLMURL: "http://127.0.0.1:1",
				Briefs: briefs, FactorydToken: testFactorydToken})
			r := httptest.NewRequest(http.MethodGet, "/worker/brief", nil)
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.header != "" {
				r.Header.Set(HeaderFactoryTask, tc.header)
				r.Header.Set(HeaderFactoryPurpose, policy.PurposeOperator)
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

// The planner's five filing tools hand their answer over as filed, each with the schema of
// its answer type. A refusal of a field's own rule never reaches factoryd, and factoryd's
// findings come back into the session.
func TestPlannerFilingTools(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	card := map[string]any{"key": "links-api", "role": "feature", "title": "t", "why": "w", "summary": "s", "brief": "b", "acceptance": []any{map[string]any{"text": "x"}}}
	green := map[string]any{"id": "all_green", "kind": "invariant", "suite": "./...", "promise": "the tests stay green"}
	for tool, args := range map[string]map[string]any{
		policy.ToolFileSpec:     {"spec": map[string]any{"outcome": "o", "deploy": false}, "summary": "s"},
		policy.ToolFileCriteria: {"criteria": []any{green}},
		policy.ToolFileCards:    {"cards": []any{card}},
		policy.ToolFileReplan:   {"spec": map[string]any{"outcome": "o", "deploy": true}, "summary": "s", "cards": []any{card}, "criteria": []any{green}},
		policy.ToolFileRevert:   {"cards": []any{map[string]any{"key": "links-api", "reason": "the redirects break"}}},
	} {
		before := len(e.answers.in)
		text, isErr := e.call(t, tool, args)
		if want := "stored as this session's answer. You may end the session."; isErr || text != want {
			t.Fatalf("%s: %q (%v), want %q", tool, text, isErr, want)
		}
		if len(e.answers.in) != before+1 || e.answers.tools[before] != tool {
			t.Fatalf("%s: hand-over %v", tool, e.answers.tools)
		}
	}
	bad := map[string]any{}
	for k, v := range card {
		bad[k] = v
	}
	bad["rung"] = "huge"
	before := len(e.answers.in)
	if text, isErr := e.call(t, policy.ToolFileCards, map[string]any{"cards": []any{bad}}); !isErr || !strings.Contains(text, "frontier") {
		t.Fatalf("an unknown rung = %q (%v), want a refusal naming the rungs", text, isErr)
	}
	if len(e.answers.in) != before {
		t.Fatalf("a refused card was handed over: %v", e.answers.in[before:])
	}
	if text, isErr := e.call(t, policy.ToolFileSpec, map[string]any{"spec": map[string]any{"outcome": "o"}, "summary": "s"}); !isErr || !strings.Contains(text, "deploy") {
		t.Fatalf("a spec without deploy = %q (%v), want a refusal naming deploy", text, isErr)
	}
	if len(e.answers.in) != before {
		t.Fatalf("a spec without deploy was handed over: %v", e.answers.in[before:])
	}
	with := func(m map[string]any, k string, v any) map[string]any {
		out := maps.Clone(m)
		out[k] = v
		return out
	}
	question := map[string]any{"text": "Which order?", "choices": []any{"Oldest first", "Newest first"}, "changes": []any{"weeks[0] is the oldest", "weeks[0] is this week"},
		"recommended": "Oldest first", "grounds": "A series reads in calendar order."}
	spec := func(q map[string]any) map[string]any {
		return map[string]any{"spec": map[string]any{"outcome": "o", "deploy": false}, "summary": "s", "questions": []any{q}}
	}
	for _, tt := range []struct {
		name, tool string
		args       map[string]any
		names      string
	}{
		{"a criterion with no promise", policy.ToolFileCriteria, map[string]any{"criteria": []any{map[string]any{"id": "all_green", "kind": "invariant", "suite": "./..."}}}, `required: missing properties: ["promise"]`},
		{"an id of 33 characters", policy.ToolFileCriteria, map[string]any{"criteria": []any{with(green, "id", "a"+strings.Repeat("b", 32))}}, "/properties/id: pattern"},
		{"an id with a capital", policy.ToolFileCriteria, map[string]any{"criteria": []any{with(green, "id", "Links_api")}}, "/properties/id: pattern"},
		{"11 criteria", policy.ToolFileCriteria, map[string]any{"criteria": slices.Repeat([]any{green}, 11)}, "/properties/criteria: maxItems"},
		{"11 criteria in a replan", policy.ToolFileReplan, map[string]any{"spec": map[string]any{"outcome": "o", "deploy": true}, "summary": "s", "cards": []any{card},
			"criteria": slices.Repeat([]any{green}, 11)}, "/properties/criteria: maxItems"},
		{"a choice over 60 characters", policy.ToolFileSpec, spec(with(question, "choices", []any{strings.Repeat("o", 61), "Newest first"})), "/properties/choices/items: maxLength"},
		{"a question over 300 characters", policy.ToolFileSpec, spec(with(question, "text", strings.Repeat("q", 301))), "/properties/text: maxLength"},
		{"a card summary over 600 characters", policy.ToolFileCards, map[string]any{"cards": []any{with(card, "summary", strings.Repeat("s", 601))}}, "/properties/summary: maxLength"},
		{"a why line over 160 characters", policy.ToolFileCards, map[string]any{"cards": []any{with(card, "why", strings.Repeat("w", 161))}}, "/properties/why: maxLength"},
	} {
		if text, isErr := e.call(t, tt.tool, tt.args); !isErr || !strings.Contains(text, tt.names) {
			t.Errorf("%s: %q (%v), want a refusal naming %q", tt.name, text, isErr, tt.names)
		}
		if len(e.answers.in) != before {
			t.Fatalf("%s was handed over: %v", tt.name, e.answers.in[before:])
		}
	}
	// the face shortens a long promise and a long change line, so the schema takes them whole
	for _, tt := range []struct {
		name, tool string
		args       map[string]any
	}{
		{"a promise of 200 characters", policy.ToolFileCriteria, map[string]any{"criteria": []any{with(green, "promise", strings.Repeat("p", 200))}}},
		{"a change line of 200 characters", policy.ToolFileSpec, spec(with(question, "changes", []any{strings.Repeat("c", 200), "weeks[0] is this week"}))},
	} {
		if text, isErr := e.call(t, tt.tool, tt.args); isErr {
			t.Errorf("%s: refused %q, want it stored", tt.name, text)
		}
	}
	e.answers.res = AnswerFiled{Findings: []string{"plan: card links-api: brief empty"}}
	text, isErr := e.call(t, policy.ToolFileCards, map[string]any{"cards": []any{card}})
	if want := "the answer was refused:\n- plan: card links-api: brief empty\nfix it and file again in this session"; !isErr || text != want {
		t.Fatalf("factoryd's finding = %q (%v), want %q", text, isErr, want)
	}
}
