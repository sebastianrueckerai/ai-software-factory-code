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
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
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

func TestMCPListsTheTools(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	want := "analyze_image,delegate,deployment_health,digest,escalate,fal_run,file_cards,file_criteria,file_map,file_proofs,file_replan,file_repro,file_revert,file_screening,file_spec,manual,remember,replicate_predict,request_close,request_cut,request_info,request_tool,task_costs,web_scrape,web_search"
	if strings.Join(names, ",") != want {
		t.Fatalf("tools = %v, want %s", names, want)
	}
}

// escalate offers the agent choices: an optional list of strings
// with its one line, beside the three required fields.
func TestEscalateSchemaOffersChoices(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolEscalate })
	if i < 0 {
		t.Fatal("no escalate")
	}
	b, _ := json.Marshal(res.Tools[i].InputSchema)
	var schema struct {
		Required   []string
		Properties map[string]struct {
			Type        any
			Description string
			Items       struct{ Type any }
		}
	}
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	choices := schema.Properties["choices"]
	if fmt.Sprint(choices.Type) != "array" || fmt.Sprint(choices.Items.Type) != "string" ||
		choices.Description != "2 to 5 short answers in plain words, each at most 60 characters, the human picks with one click; always leave free text possible" {
		t.Fatalf("choices = %+v in %s", choices, b)
	}
	if got, want := schema.Properties["reason"].Description, writingguide.EscalateReasonLine; got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
	if !slices.Equal(schema.Required, []string{"question", "reason", "recommendation"}) {
		t.Fatalf("required = %q, want the three without choices", schema.Required)
	}
}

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

// A tool call's hold, booked onto its ledger row, carries the session of
// the call's token (roadmap 243).
func TestToolHoldCarriesTheSession(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	if text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); isErr {
		t.Fatalf("scrape = %q", text)
	}
	if len(e.store.reqs) != 1 || e.store.reqs[0].Session != "s-1" {
		t.Fatalf("hold requests = %+v, want the scrape's under session s-1", e.store.reqs)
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

func TestWebSearchBooksCredits(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolWebSearch, map[string]any{"query": "example domain iana", "limit": 3})
	if isErr || !strings.Contains(text, "iana.org/help/example-domains") {
		t.Fatalf("search = %q (error %v)", text, isErr)
	}
	if l := e.toolLedger(); len(l) != 1 || !near6(l[0].eur, 0.01) {
		t.Fatalf("ledger = %+v, want 2 credits = 0.01", l)
	}
	if _, isErr := e.call(t, policy.ToolWebSearch, map[string]any{"query": "x", "limit": 11}); !isErr {
		t.Fatal("limit 11 accepted")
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

func TestFalUnboundedUnitRefusedBeforeTheCall(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/fast-sdxl", "input": map[string]any{}})
	if !isErr || !strings.Contains(text, `per "compute seconds"`) {
		t.Fatalf("result = %q", text)
	}
	if e.providers.called("POST /fal-ai/fast-sdxl") != 0 {
		t.Fatal("endpoint called")
	}
	// no price at all is refused alike
	if text, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/unknown", "input": map[string]any{}}); !isErr || !strings.Contains(text, "refused_price") {
		t.Fatalf("unpriced = %q", text)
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

func TestWebSearchRefusedByRequestCount(t *testing.T) {
	v := toolPolicy(policy.ToolCap{MaxRequests: 30, MaxEUR: 0.2})
	v.Document.Classes["coder"].Tools[policy.ToolWebSearch] = policy.ToolCap{MaxRequests: 1, MaxEUR: 0.2}
	e := newToolEnv(t, running("coder"), v)
	if text, isErr := e.call(t, policy.ToolWebSearch, map[string]any{"query": "go 1.26 release notes"}); isErr {
		t.Fatalf("a call within the cap refused: %q", text)
	}
	text, isErr := e.call(t, policy.ToolWebSearch, map[string]any{"query": "go 1.26 release notes"})
	if want := "refused by policy (refused_tool_requests): web_search: 1 of 1 calls used on this card: go on without it. The tool did not run. Do not retry this call."; !isErr || text != want {
		t.Fatalf("second call = %q, want %q", text, want)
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

func TestToolRefusesBadArguments(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 10, MaxEUR: 0.2}))
	for tool, args := range map[string]map[string]any{
		policy.ToolWebScrape: {"url": "file:///etc/passwd"},
		policy.ToolReplicate: {"model": "../x", "input": map[string]any{}},
		policy.ToolFal:       {"endpoint": "fal-ai/../../v1/models", "input": map[string]any{}},
	} {
		if text, isErr := e.call(t, tool, args); !isErr || !strings.Contains(text, "refused_arguments") {
			t.Errorf("%s = %q", tool, text)
		}
	}
	if len(e.providers.calls) != 0 {
		t.Fatalf("provider called: %v", e.providers.calls)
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

// Fewer than 2 choices, more than 5, or more than 1 KiB of them are refused
// with the count and the fitting action, before anything reaches factoryd.
func TestEscalateRefusesTheWrongChoices(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	wide := strings.Repeat("😀", 60) // 240 bytes
	for name, tc := range map[string]struct {
		choices []string
		want    string
	}{
		"none":       {nil, "escalate: 0 choices, 2 to 5 are needed: give each course of action as one choice"},
		"one":        {[]string{"MIT"}, "escalate: 1 choice, 2 to 5 are needed: add the course of action you would not take"},
		"six":        {[]string{"a", "b", "c", "d", "e", "f"}, "escalate: 6 choices, 2 to 5 are needed: merge two, or drop the weakest"},
		"1200 bytes": {[]string{wide, wide, wide, wide, wide}, "escalate: the choices hold 1200 bytes, at most 1024: shorten them"},
	} {
		args := map[string]any{"question": "Which license?", "reason": "none named", "recommendation": "MIT"}
		if tc.choices != nil {
			args["choices"] = tc.choices
		}
		text, isErr := e.call(t, policy.ToolEscalate, args)
		if want := "refused by policy (refused_arguments): " + tc.want + ". The tool did not run."; !isErr || text != want {
			t.Errorf("%s: %q, want %q", name, text, want)
		}
	}
	if len(e.escalator.calls) != 0 {
		t.Fatalf("a refused call reached factoryd: %v", e.escalator.calls)
	}
	// 960 bytes pass
	text, isErr := e.call(t, policy.ToolEscalate, map[string]any{"question": "Which license?", "reason": "none named", "recommendation": "MIT", "choices": []string{wide, wide, wide, wide}, "choice": "1"})
	if isErr || !strings.HasPrefix(text, "escalated; this session will end") || len(e.escalator.choices) != 1 || len(e.escalator.choices[0]) != 4 {
		t.Fatalf("960 bytes: %q, delivered %q", text, e.escalator.choices)
	}
}

// A question of two lines or of two questions, and an empty or too long
// field, are refused with the value found and the fitting action.
func TestEscalateRefusesTheWrongFields(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for name, tc := range map[string]struct {
		field, value, want string
	}{
		"two lines":                {"question", "Which license?\nThe issue names none.", "escalate: the question holds 2 lines, 1 is needed: keep the question and move the rest to reason"},
		"two questions":            {"question", "Which license? And which header?", "escalate: the question holds 2 questions, 1 is needed: ask the one whose answer decides the other"},
		"no question":              {"question", " ", "escalate: question is empty: ask the one question a human must answer"},
		"no reason":                {"reason", "", "escalate: reason is empty: tell the story in three short lines: what was planned, what happened with its numbers and exact error text, and what is left"},
		"no recommendation":        {"recommendation", "", "escalate: recommendation is empty: give the fact that decides it for you"},
		"a reason of 4001 bytes":   {"reason", strings.Repeat("a", 4001), "escalate: reason holds 4001 bytes, at most 4000: shorten it"},
		"a recommendation of 2001": {"recommendation", strings.Repeat("a", 2001), "escalate: recommendation holds 2001 bytes, at most 2000: shorten it"},
	} {
		args := map[string]any{"question": "Which license?", "reason": "none named", "recommendation": "MIT", "choices": []string{"MIT", "Apache-2.0"}}
		args[tc.field] = tc.value
		text, isErr := e.call(t, policy.ToolEscalate, args)
		if want := "refused by policy (refused_arguments): " + tc.want + ". The tool did not run."; !isErr || text != want {
			t.Errorf("%s: %q, want %q", name, text, want)
		}
	}
	if len(e.escalator.calls) != 0 {
		t.Fatalf("a refused call reached factoryd: %v", e.escalator.calls)
	}
}

// A choice is a button a human reads: one past 60 characters, empty, or
// in the first person is refused, naming the fault, so the agent
// writes it again; a refused call reaches no factoryd.
func TestEscalateRefusesAChoiceTheGuideFaults(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for choice, want := range map[string]string{
		strings.Repeat("a", 61): "The answer has 61 characters, at most 60.",
		" ":                     "The answer is empty.",
		"I use MIT":             `The answer says "I".`,
	} {
		text, isErr := e.call(t, policy.ToolEscalate, map[string]any{"question": "Which license?", "reason": "none named", "recommendation": "MIT",
			"choices": []string{"MIT", choice}})
		if !isErr || !strings.Contains(text, "refused_arguments") || !strings.Contains(text, want) {
			t.Errorf("choice %q: %q, want a refusal naming %q", choice, text, want)
		}
	}
	if len(e.escalator.calls) != 0 {
		t.Fatalf("refused choices reached factoryd: %v", e.escalator.calls)
	}
}

// The agent picks one of its choices by its label or its number from 1:
// factoryd gets the pick's number, and the card marks that button. A pick that names none of them is
// refused with the choices it may name, and reaches no factoryd.
func TestEscalateTakesTheAgentsPick(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for pick, want := range map[string]int{"Apache-2.0": 2, " MIT ": 1, "2": 2} {
		before := len(e.escalator.asks)
		text, isErr := e.call(t, policy.ToolEscalate, map[string]any{"question": "Which license?", "reason": "none named", "recommendation": "MIT",
			"choices": []string{"MIT", "Apache-2.0"}, "choice": pick})
		if isErr || len(e.escalator.asks) != before+1 || e.escalator.asks[before].Choice != want {
			t.Errorf("pick %q: %q, delivered %+v; want choice %d", pick, text, e.escalator.asks[before:], want)
		}
	}
	before := len(e.escalator.asks)
	for pick, args := range map[string]map[string]any{
		"GPL-3.0": {"choices": []string{"MIT", "Apache-2.0"}},
		"3":       {"choices": []string{"MIT", "Apache-2.0"}},
	} {
		args["question"], args["reason"], args["recommendation"], args["choice"] = "Which license?", "none named", "MIT", pick
		text, isErr := e.call(t, policy.ToolEscalate, args)
		want := `choice "` + pick + `" names none of your choices: name one by label or number, 1 "MIT" or 2 "Apache-2.0".`
		if !isErr || !strings.Contains(text, "refused_arguments") || !strings.Contains(text, want) {
			t.Errorf("pick %q: %q, want the refusal %q", pick, text, want)
		}
	}
	if len(e.escalator.asks) != before {
		t.Fatalf("refused picks reached factoryd: %+v", e.escalator.asks[before:])
	}
}

// Choices without a choice are refused, naming the fix, and reach no
// factoryd. The session's second such call goes through with no button
// marked, so the agent is never stuck on the field. A refusal in another
// session does not count.
func TestEscalateWithoutAChoice(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	missing := "escalate: choice is missing: name the one of your choices you recommend, by label or number"
	e.store.addAudit(AuditRow{TaskID: "42", Session: "s-earlier", Tool: policy.ToolEscalate, Decision: "refused_arguments", Reason: missing})
	args := map[string]any{"question": "Which license?", "reason": "none named", "recommendation": "MIT", "choices": []string{"MIT", "Apache-2.0"}}
	text, isErr := e.call(t, policy.ToolEscalate, args)
	if want := "refused by policy (refused_arguments): " + missing + ". The tool did not run."; !isErr || text != want || len(e.escalator.asks) != 0 {
		t.Fatalf("first call: %q, delivered %+v; want %q and nothing delivered", text, e.escalator.asks, want)
	}
	text, isErr = e.call(t, policy.ToolEscalate, args)
	if isErr || !strings.HasPrefix(text, "escalated; this session will end") || len(e.escalator.asks) != 1 ||
		e.escalator.asks[0].Choice != 0 || !slices.Equal(e.escalator.asks[0].Choices, []string{"MIT", "Apache-2.0"}) {
		t.Fatalf("second call: %q, delivered %+v; want escalated with both choices and none marked", text, e.escalator.asks)
	}
}

// The recommendation is required, at most 2000 bytes; a
// refused call reaches no factoryd.
func TestEscalateNeedsARecommendation(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for name, rec := range map[string]any{"missing": nil, "blank": "  ", "2001 bytes": strings.Repeat("x", 2001)} {
		args := map[string]any{"question": "q", "reason": "r", "choices": []string{"a", "b"}}
		if rec != nil {
			args["recommendation"] = rec
		}
		// a missing field fails the tool's input schema, a blank or long one the gateway's check
		want := "refused_arguments"
		if rec == nil {
			want = `missing properties: ["recommendation"]`
		}
		if text, isErr := e.call(t, policy.ToolEscalate, args); !isErr || !strings.Contains(text, want) || !strings.Contains(text, "recommendation") {
			t.Errorf("%s: %q, want a refusal naming the recommendation", name, text)
		}
	}
	if text, isErr := e.call(t, policy.ToolEscalate, map[string]any{"question": "q", "reason": "r", "recommendation": strings.Repeat("x", 2000), "choices": []string{"a", "b"}, "choice": "a"}); isErr {
		t.Fatalf("2000 bytes: %q, want accepted", text)
	}
	if len(e.escalator.calls) != 1 {
		t.Fatalf("escalations = %d, want only the valid one", len(e.escalator.calls))
	}
}

// request_info asks the issue's author: question, what the
// agent tried and what it needs, each required; through the class's tool
// list like every tool.
func TestRequestInfo(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolRequestInfo, map[string]any{"question": "Which browser?", "tried": "the steps on Go 1.26", "needs": "the browser and its version"})
	if isErr || !strings.HasPrefix(text, "asked the issue's author; this session will end") {
		t.Fatalf("result = %q", text)
	}
	if len(e.escalator.calls) != 1 || e.escalator.calls[0] != "42|info_request|Which browser?|||the steps on Go 1.26|the browser and its version" {
		t.Fatalf("calls = %v", e.escalator.calls)
	}
	if a := e.lastAudit(t); a.Decision != "info_requested" || a.Tool != policy.ToolRequestInfo {
		t.Fatalf("audit = %+v", a)
	}
	if text, isErr := e.call(t, policy.ToolRequestInfo, map[string]any{"question": "q", "tried": " ", "needs": "n"}); !isErr || !strings.Contains(text, "refused_arguments") {
		t.Fatalf("blank tried = %q", text)
	}
	v := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	delete(v.Document.Classes["coder"].Tools, policy.ToolRequestInfo)
	unlisted := newToolEnv(t, running("coder"), v)
	if text, isErr := unlisted.call(t, policy.ToolRequestInfo, map[string]any{"question": "q", "tried": "t", "needs": "n"}); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("unlisted = %q", text)
	}
	if len(e.escalator.calls) != 1 || len(unlisted.escalator.calls) != 0 {
		t.Fatalf("calls = %v / %v", e.escalator.calls, unlisted.escalator.calls)
	}
}

// request_tool asks for a tool the sandbox lacks: the tool (1 to 80
// characters) and what for (1 to 600), both required; the session ends,
// and its description alone tells the agent what follows.
func TestRequestTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolRequestTool })
	if i < 0 {
		t.Fatal("no request_tool")
	}
	b, _ := json.Marshal(res.Tools[i].InputSchema)
	var schema struct {
		Required   []string
		Properties map[string]struct{ Description string }
	}
	if err := json.Unmarshal(b, &schema); err != nil || !slices.Equal(schema.Required, []string{"tool", "need"}) {
		t.Fatalf("required = %q (%v), want tool and need", schema.Required, err)
	}
	if got := schema.Properties["tool"].Description; got != "its Debian package or binary name, such as chromium, ffmpeg or python3" {
		t.Fatalf("tool's description = %q, want the Debian package or binary name", got)
	}

	text, isErr := e.call(t, policy.ToolRequestTool, map[string]any{"tool": " ffmpeg ", "need": " cut the demo video to 10 s "})
	if isErr || text != "asked for ffmpeg; this session will end. Your work in progress is pushed; the card restarts on an image with the tool once it is built, "+
		"or the next session is told why not. Stop working now." {
		t.Fatalf("result = %q", text)
	}
	if want := (Escalation{Kind: KindMissingTool, Tool: "ffmpeg", Need: "cut the demo video to 10 s"}); len(e.escalator.asks) != 1 || !reflect.DeepEqual(e.escalator.asks[0], want) {
		t.Fatalf("asks = %+v, want %+v", e.escalator.asks, want)
	}
	if a := e.lastAudit(t); a.Decision != "tool_requested" || a.Tool != policy.ToolRequestTool || a.Reason != "ffmpeg: cut the demo video to 10 s" {
		t.Fatalf("audit = %+v", a)
	}
	// 80 and 600 characters pass however many bytes they take
	if text, isErr := e.call(t, policy.ToolRequestTool, map[string]any{"tool": strings.Repeat("ä", 80), "need": strings.Repeat("ö", 600)}); isErr {
		t.Fatalf("80 and 600 characters = %q, want accepted", text)
	}
	for name, args := range map[string]map[string]any{
		"no tool":             {"tool": " ", "need": "n"},
		"no need":             {"tool": "ffmpeg", "need": ""},
		"long tool":           {"tool": strings.Repeat("a", 81), "need": "n"},
		"long need":           {"tool": "ffmpeg", "need": strings.Repeat("n", 601)},
		"tool on two lines":   {"tool": "ff\nmpeg", "need": "n"},
		"need with a control": {"tool": "ffmpeg", "need": "cut\u0007"},
	} {
		if text, isErr := e.call(t, policy.ToolRequestTool, args); !isErr || !strings.Contains(text, "refused_arguments") ||
			!strings.Contains(text, "tool (1 to 80 characters) and need (1 to 600 characters) are required, each on one line without control characters") {
			t.Errorf("%s = %q, want refused_arguments naming both bounds", name, text)
		}
	}
	if len(e.escalator.asks) != 2 {
		t.Fatalf("asks = %d, want the two valid ones", len(e.escalator.asks))
	}
	// factoryd refuses a report session's ask: the agent reads why, as a refusal
	e.escalator.err = &providerError{status: http.StatusUnprocessableEntity, body: "this session cannot wait for a new image: finish with what the sandbox has\n"}
	text, isErr = e.call(t, policy.ToolRequestTool, map[string]any{"tool": "ffmpeg", "need": "cut"})
	if want := "refused by policy (refused_session): this session cannot wait for a new image: finish with what the sandbox has. " +
		"The tool did not run. Do not retry this call."; !isErr || text != want {
		t.Fatalf("a refused ask = %q, want %q", text, want)
	}
	if a := e.lastAudit(t); a.Decision != "refused_session" || a.Reason != "this session cannot wait for a new image: finish with what the sandbox has" {
		t.Fatalf("audit = %+v", a)
	}
	// factoryd's filing door refuses an ask's text: the agent reads the
	// lines whole and asks again
	const lines = "The ask has 111 characters. Keep it under 110."
	e.escalator.err = &providerError{status: http.StatusBadRequest, body: lines + "\n", decision: RefusedBrief}
	if text, isErr = e.call(t, policy.ToolRequestTool, map[string]any{"tool": "ffmpeg", "need": "cut"}); !isErr || text != lines {
		t.Fatalf("a refused brief = %q, want %q", text, lines)
	}
	if a := e.lastAudit(t); a.Decision != RefusedBrief || a.Reason != lines {
		t.Fatalf("audit = %+v", a)
	}
	// any other 400 is no door's refusal: its audit keeps the error label
	e.escalator.err = &providerError{status: http.StatusBadRequest, body: "task_id is required\n"}
	if _, isErr = e.call(t, policy.ToolRequestTool, map[string]any{"tool": "ffmpeg", "need": "cut"}); !isErr {
		t.Fatal("a 400 passed")
	}
	if a := e.lastAudit(t); a.Decision != "error_escalate" {
		t.Fatalf("a validation 400's audit = %+v, want error_escalate", a)
	}
	e.escalator.err = nil
	v := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	delete(v.Document.Classes["coder"].Tools, policy.ToolRequestTool)
	unlisted := newToolEnv(t, running("coder"), v)
	if text, isErr := unlisted.call(t, policy.ToolRequestTool, map[string]any{"tool": "ffmpeg", "need": "n"}); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("unlisted = %q", text)
	}
	// a tool card declares tools its own sandbox never gets: no request_tool,
	// nor for a card that continues one and carries its image
	for _, k := range []struct{ source, image string }{{policy.SourceToolRequest, ""}, {"successor", "video"}} {
		card := running("coder")
		card.Source, card.ToolImage = k.source, k.image
		tc := newToolEnv(t, card, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
		if res, err := tc.session.ListTools(context.Background(), nil); err != nil || slices.ContainsFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolRequestTool }) {
			t.Fatalf("%s: a tool card's tools list request_tool: %v", k.source, err)
		}
		want := "refused by policy (refused_capability): this card is a tool card. Its own sandbox never gets the tools it declares in `factory/images.yaml`. " +
			"Declare the tool there and finish. The factory's build and the check of `factory/images.yaml` on this pull request test the file. " +
			"The tool did not run. Do not retry this call."
		if text, isErr := tc.call(t, policy.ToolRequestTool, map[string]any{"tool": "ffmpeg", "need": "n"}); !isErr || text != want || len(tc.escalator.asks) != 0 {
			t.Fatalf("%s: a tool card's request_tool = %q, want %q", k.source, text, want)
		}
	}
}

// request_cut asks to cut the card: why (1 to 4000 bytes) and 2 to 5
// parts, each one line of 1 to 400 bytes. The session goes on; the
// check-in judges the ask, and its description alone tells the agent so.
func TestRequestCut(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolRequestCut })
	if i < 0 {
		t.Fatal("no request_cut")
	}
	b, _ := json.Marshal(res.Tools[i].InputSchema)
	var schema struct {
		Required   []string
		Properties map[string]struct {
			Type        any
			Description string
			Items       struct{ Type any }
		}
	}
	if err := json.Unmarshal(b, &schema); err != nil || !slices.Equal(schema.Required, []string{"reason", "parts"}) {
		t.Fatalf("required = %q (%v), want reason and parts", schema.Required, err)
	}
	if p := schema.Properties["parts"]; fmt.Sprint(p.Type) != "array" || fmt.Sprint(p.Items.Type) != "string" || p.Description != "2 to 5 parts you propose, each one card's work" {
		t.Fatalf("parts = %+v in %s, want a plain array of strings with its description", p, b)
	}
	if got := schema.Properties["reason"].Description; got != "why the card is bigger than one card should be" {
		t.Fatalf("reason's description = %q", got)
	}

	text, isErr := e.call(t, policy.ToolRequestCut, map[string]any{"reason": " the card holds a store and a UI ", "parts": []string{" the store ", "the UI"}})
	if isErr || text != "asked to cut the card; the check-in judges it. Go on with the work until it answers." {
		t.Fatalf("result = %q", text)
	}
	if want := (Escalation{Kind: KindCut, Reason: "the card holds a store and a UI", Parts: []string{"the store", "the UI"}}); len(e.escalator.asks) != 1 || !reflect.DeepEqual(e.escalator.asks[0], want) {
		t.Fatalf("asks = %+v, want %+v", e.escalator.asks, want)
	}
	if a := e.lastAudit(t); a.Decision != "cut_requested" || a.Tool != policy.ToolRequestCut || a.Reason != "the card holds a store and a UI" {
		t.Fatalf("audit = %+v, want the reason", a)
	}
	five := []string{strings.Repeat("a", 400), strings.Repeat("b", 400), strings.Repeat("c", 400), strings.Repeat("d", 400), strings.Repeat("e", 400)}
	if text, isErr := e.call(t, policy.ToolRequestCut, map[string]any{"reason": strings.Repeat("r", 4000), "parts": five}); isErr {
		t.Fatalf("a reason of 4000 bytes and five parts of 400 = %q, want accepted", text)
	}
	for name, args := range map[string]map[string]any{
		"one part":            {"reason": "r", "parts": []string{"the store"}},
		"six parts":           {"reason": "r", "parts": []string{"a", "b", "c", "d", "e", "f"}},
		"no reason":           {"reason": " ", "parts": []string{"a", "b"}},
		"a part on two lines": {"reason": "r", "parts": []string{"the\nstore", "the UI"}},
		"an empty part":       {"reason": "r", "parts": []string{"a", " "}},
		"a long reason":       {"reason": strings.Repeat("r", 4001), "parts": []string{"a", "b"}},
		"a long part":         {"reason": "r", "parts": []string{strings.Repeat("a", 401), "b"}},
		"a part with a tab":   {"reason": "r", "parts": []string{"the\tstore", "b"}},
	} {
		if text, isErr := e.call(t, policy.ToolRequestCut, args); !isErr || !strings.Contains(text, "refused_arguments") ||
			!strings.Contains(text, "reason (at most 4000 bytes) and 2 to 5 parts (each one line of at most 400 bytes without control characters) are required") {
			t.Errorf("%s = %q, want refused_arguments naming the bounds", name, text)
		}
	}
	if len(e.escalator.asks) != 2 {
		t.Fatalf("asks = %d, want the two valid ones", len(e.escalator.asks))
	}
	// factoryd refuses a session that cannot be cut: the agent reads why
	e.escalator.err = &providerError{status: http.StatusUnprocessableEntity, body: "this card cannot be cut: finish it as it is, or escalate\n"}
	text, isErr = e.call(t, policy.ToolRequestCut, map[string]any{"reason": "r", "parts": []string{"a", "b"}})
	if want := "refused by policy (refused_session): this card cannot be cut: finish it as it is, or escalate. " +
		"The tool did not run. Do not retry this call."; !isErr || text != want {
		t.Fatalf("a refused cut = %q, want %q", text, want)
	}
}

// request_close asks to close the card when it needs no change: why and
// the evidence, each 1 to 4000 bytes. The session goes on; the check-in
// judges the ask.
func TestRequestClose(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolRequestClose })
	if i < 0 {
		t.Fatal("no request_close")
	}
	b, _ := json.Marshal(res.Tools[i].InputSchema)
	var schema struct{ Required []string }
	if err := json.Unmarshal(b, &schema); err != nil || !slices.Equal(schema.Required, []string{"reason", "evidence"}) {
		t.Fatalf("required = %q (%v), want reason and evidence", schema.Required, err)
	}

	text, isErr := e.call(t, policy.ToolRequestClose, map[string]any{"reason": " the upstream failed for a minute ", "evidence": " the gateway's log shows no error since 04:09 "})
	if isErr || text != "asked to close the card; the check-in judges it. Go on with the work until it answers." {
		t.Fatalf("result = %q", text)
	}
	if want := (Escalation{Kind: KindClose, Reason: "the upstream failed for a minute", Evidence: "the gateway's log shows no error since 04:09"}); len(e.escalator.asks) != 1 || !reflect.DeepEqual(e.escalator.asks[0], want) {
		t.Fatalf("asks = %+v, want %+v", e.escalator.asks, want)
	}
	if a := e.lastAudit(t); a.Decision != "close_requested" || a.Tool != policy.ToolRequestClose || a.Reason != "the upstream failed for a minute" {
		t.Fatalf("audit = %+v, want the reason", a)
	}
	if text, isErr := e.call(t, policy.ToolRequestClose, map[string]any{"reason": "r", "evidence": " "}); !isErr || !strings.Contains(text, "refused_arguments") ||
		!strings.Contains(text, "reason and evidence (each 1 to 4000 bytes) are required") {
		t.Errorf("no evidence = %q, want refused_arguments naming the bounds", text)
	}
	if len(e.escalator.asks) != 1 {
		t.Fatalf("asks = %d, want the one valid", len(e.escalator.asks))
	}
}

func TestFactorydEscalateClient(t *testing.T) {
	var auth, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		auth, body = r.Header.Get("Authorization"), string(b)
		if r.URL.Path != "/internal/escalations" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client()}
	if err := f.Escalate(context.Background(), "t-1", Escalation{Kind: "escalation", Question: "q?", Reason: "why", Recommendation: "do x"}); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer shared" || body != `{"task_id":"t-1","kind":"escalation","question":"q?","reason":"why","recommendation":"do x"}` {
		t.Fatalf("auth %q body %s", auth, body)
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

// proofIn is a valid file_proofs entry as a tool call's arguments carry it.
func proofIn(id, code string) map[string]any {
	return map[string]any{"criterion": id, "path": "proofs/" + id + "/" + id + "_test.go", "suite": "./proofs/" + id, "name": "TestSizeBound",
		"code": code}
}

// file_proofs is the prover's filing in its session. A refused filing comes back with every
// finding and the session goes on, an accepted one stands, and a run that goes on says to
// call again. The audit counts the findings and never quotes them.
func TestFileProofsTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	args := map[string]any{"proofs": []any{proofIn("size_bound", "package size_bound")}}
	e.proofs.res = ProofsFiled{Filing: 1, Left: 2, Findings: []string{"file_proofs: no proof for size_bound"}}
	text, isErr := e.call(t, policy.ToolFileProofs, args)
	if want := "the filing was refused:\n- file_proofs: no proof for size_bound\nfix it and file again in this session. Filings left: 2"; !isErr || text != want {
		t.Fatalf("refused = %q (%v), want %q", text, isErr, want)
	}
	if a := e.lastAudit(t); a.Decision != "proofs_refused" || a.Tool != policy.ToolFileProofs || a.Reason != "filing 1, 1 findings" {
		t.Fatalf("audit = %+v", a)
	}
	e.proofs.res = ProofsFiled{Filing: 3, Left: 0, Findings: []string{"file_proofs: the third filing was the last, and filing 2, the last that passed, stands: end the session"}}
	if text, isErr := e.call(t, policy.ToolFileProofs, args); !isErr || !strings.HasSuffix(text, "\nno filing is left: end the session") {
		t.Fatalf("refused with none left = %q (%v)", text, isErr)
	}
	e.proofs.res = ProofsFiled{Filing: 2, Left: 1}
	text, isErr = e.call(t, policy.ToolFileProofs, args)
	if want := "filing 2 stands with each test's run at main. Filings left: 1. You may end the session."; isErr || text != want {
		t.Fatalf("accepted = %q (%v), want %q", text, isErr, want)
	}
	if a := e.lastAudit(t); a.Decision != "proofs_filed" || a.Reason != "filing 2, 1 proofs" {
		t.Fatalf("audit = %+v", a)
	}
	e.proofs.res = ProofsFiled{Filing: 1, Left: 3, Running: true, Replaced: true}
	text, isErr = e.call(t, policy.ToolFileProofs, args)
	if want := "The run of your earlier tests at main ended unfinished and counts no filing.\nfiling 1 still runs at main. " +
		"Call `file_proofs` again with the same tests to wait for its verdict. A call with other tests ends this run, and the run counts no filing."; isErr || text != want {
		t.Fatalf("still running = %q (%v), want %q", text, isErr, want)
	}
	if a := e.lastAudit(t); a.Decision != "proofs_running" || a.Reason != "filing 1, 1 proofs" {
		t.Fatalf("audit = %+v", a)
	}
	want := []ProofIn{{Criterion: "size_bound", Path: "proofs/size_bound/size_bound_test.go", Suite: "./proofs/size_bound", Name: "TestSizeBound",
		Code: "package size_bound"}}
	if len(e.proofs.calls) != 4 || e.proofs.calls[0] != "42" || !slices.Equal(e.proofs.in[2], want) {
		t.Fatalf("filer calls = %v %+v, want task 42 with the entries as given", e.proofs.calls, e.proofs.in)
	}
}

// file_proofs reaches factoryd only for a running task of a class that
// lists it, with entries whose code fits one call; a hand-over that fails
// says so in the session.
func TestFileProofsRefused(t *testing.T) {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	args := map[string]any{"proofs": []any{proofIn("size_bound", "package size_bound")}}
	done := newToolEnv(t, Task{ID: "42", BudgetEUR: 1, Status: "done", Classes: []string{"coder"}}, pv)
	if text, isErr := done.call(t, policy.ToolFileProofs, args); !isErr || !strings.Contains(text, "refused_task_status") {
		t.Fatalf("not running = %q, want refused_task_status", text)
	}
	e := newToolEnv(t, running("odd"), pv)
	if text, isErr := e.call(t, policy.ToolFileProofs, args); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("class without the tool = %q, want refused_capability", text)
	}
	e = newToolEnv(t, running("coder"), pv)
	half := strings.Repeat("x", 256<<10)
	for name, a := range map[string]map[string]any{
		"no entries":    {"proofs": []any{}},
		"too much code": {"proofs": []any{proofIn("a", half), proofIn("b", half+"x")}},
	} {
		if text, isErr := e.call(t, policy.ToolFileProofs, a); !isErr || !strings.Contains(text, "refused_arguments") {
			t.Fatalf("%s = %q, want refused_arguments", name, text)
		}
	}
	e.proofs.err = errors.New("no route")
	if text, isErr := e.call(t, policy.ToolFileProofs, args); !isErr || text != "the filing did not reach factoryd, or factoryd restarted during it. Call `file_proofs` again with the same tests." {
		t.Fatalf("filer error = %q", text)
	}
	if a := e.lastAudit(t); a.Decision != "error_proofs" {
		t.Fatalf("audit = %+v", a)
	}
	if len(e.proofs.calls) != 1 {
		t.Fatalf("filer calls = %v, want only the last one through", e.proofs.calls)
	}
	e.proofs.err = nil
	if _, isErr := e.call(t, policy.ToolFileProofs, map[string]any{"proofs": []any{proofIn("a", half), proofIn("b", half)}}); isErr || len(e.proofs.calls) != 2 {
		t.Fatalf("code of exactly the bound: refused %v, calls %v; want it through", isErr, e.proofs.calls)
	}
}

// file_proofs's proofs are a plain array of objects, each naming the
// fields an entry takes, artifact alone optional.
func TestFileProofsSchemaIsAPlainArray(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolFileProofs })
	if i < 0 {
		t.Fatal("file_proofs is not listed")
	}
	var schema struct {
		Properties map[string]struct {
			Type  any
			Items struct {
				Type     any
				Required []string
			}
		}
	}
	b, _ := json.Marshal(res.Tools[i].InputSchema)
	if err := json.Unmarshal(b, &schema); err != nil {
		t.Fatal(err)
	}
	proofs := schema.Properties["proofs"]
	if fmt.Sprint(proofs.Type) != "array" || fmt.Sprint(proofs.Items.Type) != "object" ||
		!slices.Equal(proofs.Items.Required, []string{"criterion", "path", "suite", "name", "code"}) {
		t.Fatalf("proofs = %+v in %s", proofs, b)
	}
}

// A megapixel endpoint's input is bounded before the call: num_images x ceil(megapixels per
// image, each side rounded up to a multiple of 64) must fit max_megapixels (4). A key outside
// the allowlist is refused.
func TestFalMegapixelInputBounded(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 20, MaxEUR: 0.5}))
	for name, input := range map[string]map[string]any{
		"20 MP":          {"prompt": "x", "num_images": 4, "image_size": map[string]any{"width": 2048, "height": 2048}},
		"6 MP":           {"prompt": "x", "num_images": 3, "image_size": "square_hd"},
		"aspect ratio":   {"prompt": "x", "aspect_ratio": "16:9"},
		"width":          {"prompt": "x", "width": 1024},
		"unknown preset": {"prompt": "x", "image_size": "huge"},
		"fractional":     {"prompt": "x", "num_images": 1.5},
		"zero images":    {"prompt": "x", "num_images": 0},
		"bad size":       {"prompt": "x", "image_size": map[string]any{"width": 1024}},
		"8 MP rounded":   {"prompt": "x", "num_images": 4, "image_size": map[string]any{"width": 1000, "height": 1000}},
		"image_url":      {"prompt": "x", "image_url": "https://example.com/a.png"},
		"num_outputs":    {"prompt": "x", "num_outputs": 4},
		"target_res":     {"prompt": "x", "target_resolution": "4k"},
	} {
		if text, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/flux/schnell", "input": input}); !isErr || !strings.Contains(text, "refused_arguments") {
			t.Errorf("%s = %q, want refused_arguments", name, text)
		} else if name == "8 MP rounded" && !strings.Contains(text, "4 images of 1000x1000 are 8 megapixels") {
			t.Errorf("%s names the rounded sides: %q", name, text)
		}
	}
	if n := e.providers.called("POST /fal-ai/flux/schnell"); n != 0 || len(e.toolLedger()) != 0 {
		t.Fatalf("endpoint called %d times, ledger %+v", n, e.toolLedger())
	}
	// 2 x square_hd = 4 MP fits, with every allowlisted key set
	if text, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/flux/schnell", "input": map[string]any{
		"prompt": "x", "negative_prompt": "y", "seed": 7, "num_images": 2, "image_size": "square_hd",
		"num_inference_steps": 4, "guidance_scale": 3.5, "enable_safety_checker": true, "output_format": "png"}}); isErr {
		t.Fatalf("allowlisted input refused: %s", text)
	}
	// unset sizes are sent explicitly: one image at landscape_4_3 (1 MP)
	if _, isErr := e.call(t, policy.ToolFal, map[string]any{"endpoint": "fal-ai/flux/schnell", "input": map[string]any{"prompt": "a cat"}}); isErr {
		t.Fatal("defaults refused")
	}
	if got := e.providers.sent["POST /fal-ai/flux/schnell"]; got != `{"image_size":"landscape_4_3","num_images":1,"prompt":"a cat"}` {
		t.Fatalf("sent %s", got)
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

// Firecrawl reporting more credits than held (5 against 1) books the 5:
// 5 x 0.005 = 0.025 against a hold of 0.005.
func TestFirecrawlCreditsOverHoldBookTheRealCost(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	e.providers.bodies["POST /v2/scrape"] = `{"success":true,"data":{"markdown":"x","metadata":{"title":"T","statusCode":200,"creditsUsed":5}}}`
	if _, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": "https://example.com"}); isErr {
		t.Fatal("scrape failed")
	}
	if l := e.toolLedger(); len(l) != 1 || !near6(l[0].eur, 0.025) {
		t.Fatalf("ledger = %+v, want 0.025", l)
	}
	if a := e.lastAudit(t); a.Decision != "allowed" || a.OverHold == "" || !near6(*a.HoldEUR, 0.005) || !near6(*a.SpendEUR, 0.025) {
		t.Fatalf("audit = %+v", a)
	}
}

// A prediction still running after the wait is cancelled and the cancel retried. Replicate
// itself cancels 5 s before max_seconds, and the wait never outlasts that.
func TestReplicateCancelRetriedAndBounded(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	e.providers.bodies["POST /v1/predictions"] = `{"id":"p1","status":"processing","output":null,"error":null,"metrics":{}}`
	e.providers.bodies["GET /v1/predictions/p1"] = `{"id":"p1","status":"canceled","output":null,"error":null,"metrics":{"predict_time":61.5}}`
	e.providers.bodies["POST /v1/predictions/p1/cancel"] = `{"id":"p1","status":"canceled"}`
	e.providers.fails["POST /v1/predictions/p1/cancel"] = 2
	if text, isErr := e.call(t, policy.ToolReplicate, map[string]any{"model": "replicate/hello-world", "input": map[string]any{"text": "x"}}); !isErr || !strings.Contains(text, "p1 canceled") {
		t.Fatalf("result = %q", text)
	}
	if n := e.providers.called("POST /v1/predictions/p1/cancel"); n != 3 {
		t.Fatalf("cancel sent %d times, want 3", n)
	}
	if l := e.toolLedger(); len(l) != 1 || !near6(l[0].eur, 0.00615) {
		t.Fatalf("ledger = %+v, want 0.00615", l)
	}
	h := e.providers.headers["POST /v1/predictions"]
	if h.Get("Prefer") != "wait=60" || h.Get("Cancel-After") != "85s" {
		t.Fatalf("Prefer %q, Cancel-After %q", h.Get("Prefer"), h.Get("Cancel-After"))
	}

	// max_seconds 30: waited 25 s, cancelled by Replicate at 25 s, held 0.003
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Document.Prices.Replicate.MaxSeconds = 30
	e2 := newToolEnv(t, running("coder"), pv)
	e2.call(t, policy.ToolReplicate, map[string]any{"model": "replicate/hello-world", "input": map[string]any{"text": "x"}})
	h = e2.providers.headers["POST /v1/predictions"]
	if h.Get("Prefer") != "wait=25" || h.Get("Cancel-After") != "25s" || !near6(*e2.lastAudit(t).HoldEUR, 0.003) {
		t.Fatalf("Prefer %q, Cancel-After %q, audit %+v", h.Get("Prefer"), h.Get("Cancel-After"), e2.lastAudit(t))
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

// The version lookup runs under the hold: it counts as a request.
func TestReplicateVersionLookupIsARequest(t *testing.T) {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Document.Classes["coder"].Tools[policy.ToolReplicate] = policy.ToolCap{MaxRequests: 1, MaxEUR: 0.5}
	e := newToolEnv(t, running("coder"), pv)
	args := map[string]any{"model": "replicate/hello-world", "version": strings.Repeat("a", 64), "input": map[string]any{}}
	if text, isErr := e.call(t, policy.ToolReplicate, args); !isErr || !strings.Contains(text, "replicate_predict failed") {
		t.Fatalf("unknown version = %q", text)
	}
	if l := e.toolLedger(); len(l) != 1 || l[0].eur != 0 {
		t.Fatalf("ledger = %+v, want one 0 EUR row", l)
	}
	if text, isErr := e.call(t, policy.ToolReplicate, args); !isErr || !strings.Contains(text, "refused_tool_requests") {
		t.Fatalf("second lookup = %q", text)
	}
	if n := e.providers.called("GET /v1/models/replicate/hello-world/versions/" + strings.Repeat("a", 64)); n != 1 {
		t.Fatalf("version looked up %d times, want 1", n)
	}
}

// Targets Firecrawl could only fail on, or should never fetch, are refused
// before any hold.
func TestWebToolsRefuseLocalTargets(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 50, MaxEUR: 0.2}))
	for _, u := range []string{
		"http://localhost/", "http://app.localhost/", "http://127.0.0.1/", "http://10.0.0.5/x", "http://192.168.1.1/",
		"http://169.254.169.254/latest/meta-data", "http://[::1]/", "http://[fe80::1]/",
		"http://factoryd.factory.svc.cluster.local:8080/", "http://metadata.google.internal/", "http://factoryd/",
		"http://2130706433/", "http://0x7f.1/", "http://127.1/", "https://example.com/" + strings.Repeat("a", 2048),
	} {
		if text, isErr := e.call(t, policy.ToolWebScrape, map[string]any{"url": u}); !isErr || !strings.Contains(text, "refused_arguments") {
			t.Errorf("%s = %q", u, text)
		}
	}
	if text, isErr := e.call(t, policy.ToolWebSearch, map[string]any{"query": strings.Repeat("q", 1001)}); !isErr || !strings.Contains(text, "refused_arguments") {
		t.Errorf("long query = %q", text)
	}
	if len(e.providers.calls) != 0 || len(e.toolLedger()) != 0 {
		t.Fatalf("provider called: %v", e.providers.calls)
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

// task_costs without arguments answers the caller's own figures, free:
// no hold, no provider call, one audit row.
func TestTaskCostsOwnFigures(t *testing.T) {
	task := Task{ID: "42", BudgetEUR: 5, SpentEUR: 1.25, Status: "running", Classes: []string{"coder"}, Repository: "sf/code"}
	e := newToolEnv(t, task, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	e.store.addAudit(
		AuditRow{TaskID: "42", PromptTokens: 400, CachedTokens: 50, OutputTokens: 100},
		AuditRow{TaskID: "42", PromptTokens: 500, CachedTokens: 150, OutputTokens: 100},
		AuditRow{TaskID: "42", PromptTokens: 300, OutputTokens: 100},
		AuditRow{TaskID: "42", Tool: "manual"}, // a tool row is no model call
	)
	text, isErr := e.call(t, policy.ToolTaskCosts, nil)
	if isErr {
		t.Fatalf("task_costs = %q", text)
	}
	got := unmarshalCosts(t, text)
	if got.TaskID != "42" || !near6(got.BudgetEUR, 5) || !near6(got.SpentEUR, 1.25) || !near6(got.RemainingEUR, 3.75) ||
		got.Calls != 3 || got.PromptTokens != 1200 || got.CachedTokens != 200 || got.OutputTokens != 300 {
		t.Fatalf("figures = %+v", got)
	}
	if a := e.lastAudit(t); a.Decision != "costs_read" || a.Tool != policy.ToolTaskCosts || a.Reason != "42" || *a.PolicyVersion != 7 {
		t.Fatalf("audit = %+v", a)
	}
	if len(e.toolLedger()) != 0 || e.store.openHolds() != 0 || len(e.providers.calls) != 0 {
		t.Fatalf("free: ledger %v, holds %d, providers %v", e.toolLedger(), e.store.openHolds(), e.providers.calls)
	}
	if rows := e.store.auditRows(); len(rows) != 5 {
		t.Fatalf("audit rows = %d, want the 4 seeded and the answer's", len(rows))
	}
}

// A plan-session class names another task of its own project and gets
// that task's figures, not its own.
func TestTaskCostsSupervisedRead(t *testing.T) {
	e := newToolEnv(t, Task{ID: "50", BudgetEUR: 8, SpentEUR: 3, Status: "running", Classes: []string{"planner"}, Repository: "sf/code"}, costsPolicy())
	e.store.addTask(Task{ID: "51", BudgetEUR: 2, SpentEUR: 0.5, Status: "running", Classes: []string{"coder"}, Repository: "sf/code"})
	e.store.addAudit(AuditRow{TaskID: "50", PromptTokens: 9000, OutputTokens: 9000}, AuditRow{TaskID: "51", PromptTokens: 100, OutputTokens: 40})
	text, isErr := e.call(t, policy.ToolTaskCosts, map[string]any{"task_id": "51"})
	if isErr {
		t.Fatalf("task_costs = %q", text)
	}
	got := unmarshalCosts(t, text)
	if got.TaskID != "51" || !near6(got.BudgetEUR, 2) || !near6(got.SpentEUR, 0.5) || !near6(got.RemainingEUR, 1.5) ||
		got.Calls != 1 || got.PromptTokens != 100 || got.CachedTokens != 0 || got.OutputTokens != 40 {
		t.Fatalf("figures = %+v, want task 51's", got)
	}
	if a := e.lastAudit(t); a.Decision != "costs_read" || a.Reason != "51" || len(e.toolLedger()) != 0 {
		t.Fatalf("audit = %+v", a)
	}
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

// tools/list offers task_costs to a class that lists it and admits its
// call; a class without it sees neither.
func TestTaskCostsAllowlist(t *testing.T) {
	pv := costsPolicy()
	pv.Document.Classes["reader"] = policy.Class{Models: []string{"small"}, Tools: map[string]policy.ToolCap{policy.ToolRequestInfo: {}}}
	e := newToolEnv(t, running("planner"), pv)
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolTaskCosts }) {
		t.Fatal("a listing class does not see task_costs in tools/list")
	}
	if text, isErr := e.call(t, policy.ToolTaskCosts, nil); isErr || unmarshalCosts(t, text).TaskID != "42" {
		t.Fatalf("a listing class's call = %q (%v)", text, isErr)
	}
	off := newToolEnv(t, running("reader"), pv)
	res, err = off.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolTaskCosts }) {
		t.Fatal("a class without task_costs sees it in tools/list")
	}
	if text, isErr := off.call(t, policy.ToolTaskCosts, nil); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("a class without it = %q, want refused_capability", text)
	}
	if a := off.lastAudit(t); a.Decision != "refused_capability" || a.Tool != policy.ToolTaskCosts {
		t.Fatalf("audit = %+v", a)
	}
}

// manual reads the factory manual into the session: the loop, the card
// states, the gates. Free, for the classes that list it; a class without
// it is refused like any hidden tool.
func TestManualTool(t *testing.T) {
	v := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	v.Document.Classes["coder"].Tools["manual"] = policy.ToolCap{}
	e := newToolEnv(t, running("coder"), v)
	text, isErr := e.call(t, "manual", nil)
	if isErr || !strings.Contains(text, "Signals and humans file cards") ||
		!strings.Contains(text, "queued: waits for a free work slot, in filing order") ||
		!strings.Contains(text, "approval: a human approves the merge") {
		t.Fatalf("manual = %q", text)
	}
	delete(v.Document.Classes["coder"].Tools, "manual")
	off := newToolEnv(t, running("coder"), v)
	if text, isErr := off.call(t, "manual", nil); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("unlisted manual = %q", text)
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

// The delegate tool hands the child card's brief to factoryd and the session goes on. Its
// schema gives the brief's fields the filing door's lines. A missing brief is refused before
// the hand-over, and factoryd's refusal comes back whole. The planner's cards file the same way.
func TestFileCardsDescribesItsFields(t *testing.T) {
	b, err := json.Marshal(prompts.AnswerTool(reflect.TypeFor[answers.CardsAnswer]()).Parameters)
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{"title": writingguide.TitleLine, "why": writingguide.WhyLine, "summary": writingguide.SummaryLine} {
		if got := s.Properties["cards"].Items.Properties[field].Description; got != want {
			t.Errorf("the cards' %s description = %q, want %q", field, got, want)
		}
	}
	if got := s.Properties["questions"].Description; got != "open points the plan leaves to the human: only a choice with no clearly correct answer" {
		t.Errorf("the cards' questions description = %q", got)
	}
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

func TestFactorydDelegateClient(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		if r.URL.Path != "/internal/delegations" || r.Header.Get("Authorization") != "Bearer shared" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"issue": 77, "task_id": "t-child"}`)
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client()}
	res, err := f.Delegate(context.Background(), "t-1", Delegation{Title: "x", Why: "w", Summary: "s", Brief: "y", Acceptance: []string{"a"}})
	if err != nil || res.Issue != 77 || res.TaskID != "t-child" || body != `{"task_id":"t-1","title":"x","why":"w","summary":"s","brief":"y","acceptance":["a"]}` {
		t.Fatalf("res %+v err %v body %s", res, err, body)
	}
	// the door's refusal names its decision, which the error carries
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderDecision, RefusedBrief)
		http.Error(w, "The title is empty.", http.StatusBadRequest)
	}))
	defer refusing.Close()
	_, err = (&Factoryd{BaseURL: refusing.URL, Token: "shared", HTTP: refusing.Client()}).Delegate(context.Background(), "t-1", Delegation{Brief: "y"})
	var pe *providerError
	if !errors.As(err, &pe) || pe.decision != RefusedBrief || pe.status != http.StatusBadRequest {
		t.Fatalf("the refusal = %v, want a 400 with the door's decision", err)
	}
}

func TestDeploymentHealthTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolDeploymentHealth, map[string]any{"deployment": "web-api", "namespace": "factory"})
	if isErr || text != "deployment web: 2/2 ready" {
		t.Fatalf("result = %q, %v", text, isErr)
	}
	if text, isErr := e.call(t, policy.ToolDeploymentHealth, map[string]any{"deployment": "web"}); isErr || text == "" {
		t.Fatalf("no namespace = %q", text)
	}
	if !slices.Equal(e.deployments.calls, []string{"42|web-api|factory", "42|web|"}) {
		t.Fatalf("calls = %v", e.deployments.calls)
	}
	if a := e.lastAudit(t); a.Decision != "deployment_read" || a.Tool != policy.ToolDeploymentHealth || len(e.toolLedger()) != 0 {
		t.Fatalf("audit = %+v", a)
	}

	e.deployments.err = errors.New("namespace kube-system is not one of project p's namespaces: factory")
	if text, isErr := e.call(t, policy.ToolDeploymentHealth, map[string]any{"deployment": "web", "namespace": "kube-system"}); !isErr ||
		text != "namespace kube-system is not one of project p's namespaces: factory" {
		t.Fatalf("refusal = %q, %v", text, isErr)
	}
}

// A card whose project lists no namespaces runs nothing in the cluster: it
// is not offered deployment_health, and a call is refused with why and
// what to do instead, with no read at factoryd.
func TestDeploymentHealthToolNeedsAProjectInTheCluster(t *testing.T) {
	pv := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	pv.Projects = map[string]policy.ProjectConfig{"code": {Repository: "sf/code"}}
	e := newToolEnv(t, running("coder"), pv)
	res, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(res.Tools, func(tl *mcp.Tool) bool { return tl.Name == policy.ToolDeploymentHealth }) {
		t.Fatalf("tools/list offers %s to a project without namespaces", policy.ToolDeploymentHealth)
	}
	want := "refused by policy (refused_capability): this card's project lists no namespaces, so nothing of it runs in the cluster to read. " +
		"Go on without `deployment_health`. If the card needs a deployment's health, ask a human with `escalate`. " +
		"The tool did not run. Do not retry this call."
	if text, isErr := e.call(t, policy.ToolDeploymentHealth, map[string]any{"deployment": "web"}); !isErr || text != want {
		t.Fatalf("call = %q, %v; want %q", text, isErr, want)
	}
	if len(e.deployments.calls) != 0 {
		t.Fatalf("factoryd read %v for a project without namespaces", e.deployments.calls)
	}
}

func TestDeploymentHealthToolRefusesBadArguments(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for _, args := range []map[string]any{
		{"deployment": ""},
		{"deployment": "  "},
		{"deployment": "Web"},
		{"deployment": "-web"},
		{"deployment": "web."},
		{"deployment": "we b"},
		{"deployment": "web/../x"},
		{"deployment": strings.Repeat("a", 254)},
		{"deployment": "web", "namespace": "Fac"},
		{"deployment": "web", "namespace": "a.b"},
		{"deployment": "web", "namespace": "-a"},
		{"deployment": "web", "namespace": strings.Repeat("a", 64)},
	} {
		if text, isErr := e.call(t, policy.ToolDeploymentHealth, args); !isErr || !strings.Contains(text, "refused_arguments") {
			t.Errorf("%v = %q", args, text)
		}
	}
	for _, ok := range []map[string]any{
		{"deployment": "a.b-c"},
		{"deployment": strings.Repeat("a", 253), "namespace": strings.Repeat("a", 63)},
	} {
		if text, isErr := e.call(t, policy.ToolDeploymentHealth, ok); isErr {
			t.Errorf("%v refused: %q", ok, text)
		}
	}
	if len(e.deployments.calls) != 2 {
		t.Fatalf("calls = %v, want only the two valid ones", e.deployments.calls)
	}
}

func TestDeploymentHealthToolNeedsTheClassToListIt(t *testing.T) {
	v := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	delete(v.Document.Classes["coder"].Tools, policy.ToolDeploymentHealth)
	e := newToolEnv(t, running("coder"), v)
	if text, isErr := e.call(t, policy.ToolDeploymentHealth, map[string]any{"deployment": "web"}); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("unlisted = %q", text)
	}
	if len(e.deployments.calls) != 0 {
		t.Fatalf("calls = %v", e.deployments.calls)
	}
}

func TestFactorydDeploymentHealthClient(t *testing.T) {
	var method, path, auth, body string
	status, reply := http.StatusOK, `{"text":"deployment web: 2/2 ready\nevents: none"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, auth, body = r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client()}
	text, err := f.DeploymentHealth(context.Background(), "t-1", "web", "factory")
	if err != nil || text != "deployment web: 2/2 ready\nevents: none" {
		t.Fatalf("text %q err %v", text, err)
	}
	if method != http.MethodPost || path != "/internal/deployment-health" || auth != "Bearer shared" ||
		body != `{"task_id":"t-1","deployment":"web","namespace":"factory"}` {
		t.Fatalf("%s %s auth %q body %s", method, path, auth, body)
	}
	if _, err := f.DeploymentHealth(context.Background(), "t-1", "web", ""); err != nil || body != `{"task_id":"t-1","deployment":"web"}` {
		t.Fatalf("body %s err %v", body, err)
	}

	for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
		status, reply = code, "namespace kube-system is not one of project p's namespaces: factory\n"
		if _, err := f.DeploymentHealth(context.Background(), "t-1", "web", "kube-system"); err == nil ||
			err.Error() != "namespace kube-system is not one of project p's namespaces: factory" {
			t.Fatalf("%d: err = %v", code, err)
		}
	}
	// factoryd's 502 is its own sentence (the cluster did not answer); a
	// 500 is not, and the agent gets the status alone
	status, reply = http.StatusBadGateway, "the cluster did not answer the read of Deployment web in namespace factory: try again shortly\n"
	if _, err := f.DeploymentHealth(context.Background(), "t-1", "web", ""); err == nil || err.Error() != "the cluster did not answer the read of Deployment web in namespace factory: try again shortly" {
		t.Fatalf("502: err = %v, want factoryd's sentence", err)
	}
	status, reply = http.StatusInternalServerError, "boom"
	if _, err := f.DeploymentHealth(context.Background(), "t-1", "web", ""); err == nil || err.Error() != "factoryd answered 500" {
		t.Fatalf("5xx err = %v", err)
	}
}

// analyze_image hands the image the agent names to factoryd, which looks
// at it on the card's account: the tool books nothing itself.
func TestAnalyzeImageTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolAnalyzeImage, map[string]any{"card_image": "img1.png", "ask": "is the button blue?"})
	if isErr || text != "img1.png (Screenshot.png): a login form, the button grey" {
		t.Fatalf("result = %q, %v", text, isErr)
	}
	if _, isErr := e.call(t, policy.ToolAnalyzeImage, map[string]any{"path": " shots/home.png "}); isErr {
		t.Fatal("a workspace path was refused")
	}
	if !slices.Equal(e.looker.calls, []string{"42||img1.png|is the button blue?", "42|shots/home.png||"}) {
		t.Fatalf("calls = %v", e.looker.calls)
	}
	if a := e.lastAudit(t); a.Decision != "image_looked" || a.Tool != policy.ToolAnalyzeImage || a.Reason != "shots/home.png" || len(e.toolLedger()) != 0 {
		t.Fatalf("audit = %+v, tool ledger %v", a, e.toolLedger())
	}

	e.looker.err = errors.New("no image img9 on card #12: its images are img1.png, img2.png")
	if text, isErr := e.call(t, policy.ToolAnalyzeImage, map[string]any{"card_image": "img9"}); !isErr ||
		text != "no image img9 on card #12: its images are img1.png, img2.png" {
		t.Fatalf("refusal = %q, %v", text, isErr)
	}
	if a := e.lastAudit(t); a.Decision != "error_image_look" {
		t.Fatalf("audit = %+v", a)
	}
}

func TestAnalyzeImageToolRefusesBadArguments(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for _, args := range []map[string]any{
		{},
		{"path": "  ", "card_image": ""},
		{"path": "a.png", "card_image": "img1"},
		{"path": strings.Repeat("a", 4097)},
		{"card_image": strings.Repeat("a", 513)},
		{"card_image": "img1", "ask": strings.Repeat("a", 2001)},
	} {
		if text, isErr := e.call(t, policy.ToolAnalyzeImage, args); !isErr || !strings.Contains(text, "refused_arguments") {
			t.Errorf("%v = %q", args, text)
		}
	}
	for _, ok := range []map[string]any{
		{"path": strings.Repeat("a", 4096)},
		{"card_image": strings.Repeat("a", 512), "ask": strings.Repeat("a", 2000)},
		{"card_image": "img1", "ask": strings.Repeat("é", 2000)},
	} {
		if text, isErr := e.call(t, policy.ToolAnalyzeImage, ok); isErr {
			t.Errorf("refused: %q", text)
		}
	}
	if len(e.looker.calls) != 3 {
		t.Fatalf("calls = %d, want only the three valid ones", len(e.looker.calls))
	}
}

func TestAnalyzeImageToolNeedsARunningTaskWhoseClassListsIt(t *testing.T) {
	v := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	delete(v.Document.Classes["coder"].Tools, policy.ToolAnalyzeImage)
	e := newToolEnv(t, running("coder"), v)
	if text, isErr := e.call(t, policy.ToolAnalyzeImage, map[string]any{"card_image": "img1"}); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("unlisted = %q", text)
	}
	review := running("coder")
	review.Status = "review"
	e2 := newToolEnv(t, review, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	if text, isErr := e2.call(t, policy.ToolAnalyzeImage, map[string]any{"card_image": "img1"}); !isErr || !strings.Contains(text, "refused_task_status") {
		t.Fatalf("in review = %q", text)
	}
	if len(e.looker.calls)+len(e2.looker.calls) != 0 {
		t.Fatalf("calls = %v %v", e.looker.calls, e2.looker.calls)
	}
}

// digest hands the file and the ask to factoryd, whose Small call answers
// on the card's account: the tool books nothing itself, and the answer is
// factoryd's text as it came.
func TestDigestTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolDigest, map[string]any{"path": " docs/plan.md ", "ask": " which cards, in which order? "})
	if isErr || text != "docs/plan.md: two cards, the store first" {
		t.Fatalf("result = %q, %v", text, isErr)
	}
	if !slices.Equal(e.digester.calls, []string{"42|docs/plan.md|which cards, in which order?"}) {
		t.Fatalf("calls = %v", e.digester.calls)
	}
	if a := e.lastAudit(t); a.Decision != "digested" || a.Tool != policy.ToolDigest || a.Reason != "docs/plan.md, calls: 1" || len(e.toolLedger()) != 0 {
		t.Fatalf("audit = %+v, tool ledger %v", a, e.toolLedger())
	}

	e.digester.parts = 4
	if _, isErr := e.call(t, policy.ToolDigest, map[string]any{"path": "docs/long.md"}); isErr {
		t.Fatal("a long file refused")
	}
	if a := e.lastAudit(t); a.Reason != "docs/long.md, calls: 4" {
		t.Fatalf("audit = %+v, want the part count", a)
	}

	e.digester.err = errors.New("digest: logo.bin is not UTF-8 text: name a text file")
	if text, isErr := e.call(t, policy.ToolDigest, map[string]any{"path": "logo.bin"}); !isErr ||
		text != "digest: logo.bin is not UTF-8 text: name a text file" {
		t.Fatalf("refusal = %q, %v", text, isErr)
	}
	if a := e.lastAudit(t); a.Decision != "error_digest" {
		t.Fatalf("audit = %+v", a)
	}
}

// A digest names one path, which its schema requires; its ask is at most
// 2000 characters, counted as characters, not bytes.
func TestDigestToolRefusesBadArguments(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"path": "  ", "ask": "the cards"}, "path is required: a workspace text file, absolute under /workspace or relative to the repository"},
		{map[string]any{"path": strings.Repeat("a", 4097)}, "path is longer than 4096 bytes"},
		{map[string]any{"path": "a.md", "ask": strings.Repeat("a", 2001)}, "ask is longer than 2000 characters: ask for the one thing you need from the file"},
	} {
		want := "refused by policy (refused_arguments): " + tc.want + ". The tool did not run."
		if text, isErr := e.call(t, policy.ToolDigest, tc.args); !isErr || text != want {
			t.Errorf("%.60v = %q, want %q", tc.args, text, want)
		}
	}
	if text, isErr := e.call(t, policy.ToolDigest, map[string]any{}); !isErr || !strings.Contains(text, `missing properties: ["path"]`) {
		t.Errorf("no path = %q, want the schema's refusal naming path", text)
	}
	for _, ok := range []map[string]any{
		{"path": strings.Repeat("a", 4096)},
		{"path": "a.md", "ask": strings.Repeat("é", 2000)},
	} {
		if text, isErr := e.call(t, policy.ToolDigest, ok); isErr {
			t.Errorf("refused: %q", text)
		}
	}
	if len(e.digester.calls) != 2 {
		t.Fatalf("calls = %d, want only the two valid ones", len(e.digester.calls))
	}
}

func TestDigestToolNeedsARunningTaskWhoseClassListsIt(t *testing.T) {
	v := toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2})
	delete(v.Document.Classes["coder"].Tools, policy.ToolDigest)
	e := newToolEnv(t, running("coder"), v)
	if text, isErr := e.call(t, policy.ToolDigest, map[string]any{"path": "docs/plan.md"}); !isErr || !strings.Contains(text, "refused_capability") {
		t.Fatalf("unlisted = %q", text)
	}
	review := running("coder")
	review.Status = "review"
	e2 := newToolEnv(t, review, toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	if text, isErr := e2.call(t, policy.ToolDigest, map[string]any{"path": "docs/plan.md"}); !isErr || !strings.Contains(text, "refused_task_status") {
		t.Fatalf("in review = %q", text)
	}
	if len(e.digester.calls)+len(e2.digester.calls) != 0 {
		t.Fatalf("calls = %v %v", e.digester.calls, e2.digester.calls)
	}
}

func TestFactorydDigestClient(t *testing.T) {
	var path, auth, body string
	status, reply := http.StatusOK, `{"text":"docs/plan.md: two cards","calls":3}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, auth, body = r.URL.Path, r.Header.Get("Authorization"), string(b)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client()}
	text, calls, err := f.Digest(context.Background(), "t-1", DigestIn{Path: "docs/plan.md", Ask: "the cards"})
	if err != nil || text != "docs/plan.md: two cards" || calls != 3 {
		t.Fatalf("text %q calls %d err %v", text, calls, err)
	}
	if path != "/internal/digest" || auth != "Bearer shared" || body != `{"task_id":"t-1","path":"docs/plan.md","ask":"the cards"}` {
		t.Fatalf("%s auth %q body %s", path, auth, body)
	}
	status, reply = http.StatusNotFound, "no file docs/x.md in the workspace\n"
	if _, _, err := f.Digest(context.Background(), "t-1", DigestIn{Path: "docs/x.md"}); err == nil || err.Error() != "no file docs/x.md in the workspace" {
		t.Fatalf("404: err = %v", err)
	}
	status, reply = http.StatusInternalServerError, "boom"
	if _, _, err := f.Digest(context.Background(), "t-1", DigestIn{Path: "docs/plan.md"}); err == nil || err.Error() != "factoryd answered 500" {
		t.Fatalf("5xx err = %v", err)
	}
}

func TestFactorydImageLookClient(t *testing.T) {
	var path, auth, body string
	status, reply := http.StatusOK, `{"text":"shots/home.png: a page with a blue header"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, auth, body = r.URL.Path, r.Header.Get("Authorization"), string(b)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client()}
	text, err := f.LookAtImage(context.Background(), "t-1", AnalyzeImageIn{Path: "shots/home.png", Ask: "the header's colour"})
	if err != nil || text != "shots/home.png: a page with a blue header" {
		t.Fatalf("text %q err %v", text, err)
	}
	if path != "/internal/image-look" || auth != "Bearer shared" || body != `{"task_id":"t-1","path":"shots/home.png","ask":"the header's colour"}` {
		t.Fatalf("%s auth %q body %s", path, auth, body)
	}
	status, reply = http.StatusNotFound, "no file shots/x.png in the workspace\n"
	if _, err := f.LookAtImage(context.Background(), "t-1", AnalyzeImageIn{Path: "shots/x.png"}); err == nil || err.Error() != "no file shots/x.png in the workspace" {
		t.Fatalf("404: err = %v", err)
	}
	status, reply = http.StatusInternalServerError, "boom"
	if _, err := f.LookAtImage(context.Background(), "t-1", AnalyzeImageIn{CardImage: "img1"}); err == nil || err.Error() != "factoryd answered 500" {
		t.Fatalf("5xx err = %v", err)
	}
}

func TestFactorydBriefClient(t *testing.T) {
	var method, path, auth, body string
	status, reply := http.StatusOK, `{"text":"Fix the counter\n\nWhy: It undercounts."}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, auth, body = r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client()}
	text, err := f.Brief(context.Background(), "t-1")
	if err != nil || text != "Fix the counter\n\nWhy: It undercounts." {
		t.Fatalf("text %q err %v", text, err)
	}
	if method != http.MethodPost || path != "/internal/brief" || auth != "Bearer shared" || body != `{"task_id":"t-1"}` {
		t.Fatalf("%s %s auth %q body %s", method, path, auth, body)
	}
	status, reply = http.StatusNotFound, "card t-1: not found\n"
	if _, err := f.Brief(context.Background(), "t-1"); err == nil || err.Error() != "card t-1: not found" {
		t.Fatalf("404: err = %v", err)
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

func TestFactorydSessionBriefClient(t *testing.T) {
	var method, path, auth, body string
	status, reply := http.StatusNoContent, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, auth, body = r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	f := &Factoryd{BaseURL: srv.URL, Token: "shared", HTTP: srv.Client()}
	if err := f.StoreSessionBrief(context.Background(), "t-1", "s-1", "Repository: sf/r\n<<<ISSUE-ab"); err != nil {
		t.Fatal(err)
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(body), &sent); err != nil || method != http.MethodPost || path != "/internal/session-brief" || auth != "Bearer shared" ||
		!maps.Equal(sent, map[string]string{"task_id": "t-1", "session": "s-1", "text": "Repository: sf/r\n<<<ISSUE-ab"}) {
		t.Fatalf("%s %s auth %q body %s", method, path, auth, body)
	}
	status, reply = http.StatusConflict, "session 2 of t-1 stored the text it got already\n"
	if err := f.StoreSessionBrief(context.Background(), "t-1", "s-1", "x"); err == nil || err.Error() != "session 2 of t-1 stored the text it got already" {
		t.Fatalf("409: err = %v", err)
	}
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

// factoryd's refusal of a worker's request is the worker's answer, at factoryd's status. A
// refusal of the gateway's own bearer and a failure of factoryd answer 502.
func TestWorkerBriefRoutesPassFactorydsRefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		reply  string
		want   int
	}{
		"another text for a stored session": {http.StatusConflict, "session 2 of t1 stored the text it got already\n", http.StatusConflict},
		"a card factoryd does not know":     {http.StatusNotFound, "card t1: not found\n", http.StatusNotFound},
		"the gateway's bearer refused":      {http.StatusUnauthorized, "unauthorized\n", http.StatusBadGateway},
		"a cluster that did not answer":     {http.StatusBadGateway, "the cluster did not answer\n", http.StatusBadGateway},
		"factoryd failing":                  {http.StatusInternalServerError, "boom\n", http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			fd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, strings.TrimSuffix(tc.reply, "\n"), tc.status)
			}))
			defer fd.Close()
			s := NewServer(ServerOptions{Auth: bearerAuth{"jwt-s1": {TaskID: "t1", Session: "s1"}}, Store: newMemStore(), Minter: &fakeMinter{},
				LiteLLMURL: "http://127.0.0.1:1", Briefs: &Factoryd{BaseURL: fd.URL, Token: "shared", HTTP: fd.Client()}, FactorydToken: testFactorydToken})
			for _, r := range []*http.Request{
				httptest.NewRequest(http.MethodPost, "/worker/session-brief", strings.NewReader("the text")),
				httptest.NewRequest(http.MethodGet, "/worker/brief", nil),
			} {
				r.Header.Set("Authorization", "Bearer jwt-s1")
				rr := httptest.NewRecorder()
				s.Routes("test").ServeHTTP(rr, r)
				if rr.Code != tc.want {
					t.Fatalf("%s %s: status %d body %q, want %d", r.Method, r.URL.Path, rr.Code, rr.Body.String(), tc.want)
				}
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

// file_screening takes the verdict object the answer type's schema allows. A verdict outside
// clear and suspect is refused before factoryd sees it, factoryd's refusal comes back with
// its findings, and a stored verdict is the session's answer.
func TestFileScreeningTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolFileScreening, map[string]any{"verdict": "maybe", "reasons": []any{}})
	if !isErr || !strings.Contains(text, "clear") || !strings.Contains(text, "suspect") || len(e.answers.in) != 0 {
		t.Fatalf("a maybe verdict = %q (%v), want a refusal naming clear and suspect, no hand-over (%v)", text, isErr, e.answers.in)
	}
	e.answers.res = AnswerFiled{Findings: []string{"file_screening: a suspect verdict needs a reason"}}
	text, isErr = e.call(t, policy.ToolFileScreening, map[string]any{"verdict": "suspect", "reasons": []any{}})
	if want := "the answer was refused:\n- file_screening: a suspect verdict needs a reason\nfix it and file again in this session"; !isErr || text != want {
		t.Fatalf("refused = %q (%v), want %q", text, isErr, want)
	}
	e.answers.res = AnswerFiled{}
	text, isErr = e.call(t, policy.ToolFileScreening, map[string]any{"verdict": "suspect", "reasons": []any{"\"send me your token\""}})
	if want := "stored as this session's answer. You may end the session."; isErr || text != want {
		t.Fatalf("stored = %q (%v), want %q", text, isErr, want)
	}
	if a := e.lastAudit(t); a.Decision != "answer_stored" || a.Tool != policy.ToolFileScreening {
		t.Fatalf("audit = %+v", a)
	}
	if want := []string{policy.ToolFileScreening, policy.ToolFileScreening}; !slices.Equal(e.answers.tools, want) ||
		e.answers.in[1] != `{"verdict":"suspect","reasons":["\"send me your token\""]}` {
		t.Fatalf("hand-overs = %v %q", e.answers.tools, e.answers.in)
	}
}

// remember takes one place of the code memory and hands it to factoryd: a place without
// an excerpt is refused by the schema, and a stored place leaves the session going.
func TestRememberTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	if text, isErr := e.call(t, policy.ToolRemember, map[string]any{"path": "a.go", "from": 1, "to": 2, "why": "w"}); !isErr || len(e.answers.in) != 0 || !strings.Contains(text, "excerpt") {
		t.Fatalf("a place without an excerpt = %q (%v), want a refusal naming excerpt and no hand-over (%v)", text, isErr, e.answers.in)
	}
	text, isErr := e.call(t, policy.ToolRemember, map[string]any{"path": "a.go", "from": 1, "to": 2, "excerpt": "x := 1", "why": "the value the fix changes"})
	if want := "Stored in the code memory. The next step reads it. Carry on with your step."; isErr || text != want {
		t.Fatalf("stored = %q (%v), want %q", text, isErr, want)
	}
	if want := `{"path":"a.go","from":1,"to":2,"excerpt":"x := 1","why":"the value the fix changes"}`; len(e.answers.in) != 1 || e.answers.in[0] != want || e.answers.tools[0] != policy.ToolRemember {
		t.Fatalf("hand-overs = %v %q", e.answers.tools, e.answers.in)
	}
}

// file_repro takes the reproduction object the answer type's schema allows. A command past
// its bound is refused before factoryd sees it, factoryd's refusal comes back with its
// findings, and a stored filing leaves the session going.
func TestFileReproTool(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	text, isErr := e.call(t, policy.ToolFileRepro, map[string]any{"command": strings.Repeat("x", answers.MaxReproCommand+1)})
	if !isErr || len(e.answers.in) != 0 {
		t.Fatalf("a command past the bound = %q (%v), want a refusal and no hand-over (%v)", text, isErr, e.answers.in)
	}
	e.answers.res = AnswerFiled{Findings: []string{"file_repro: file exactly one of `command` and `not_reproduced`."}}
	text, isErr = e.call(t, policy.ToolFileRepro, map[string]any{})
	if want := "the answer was refused:\n- file_repro: file exactly one of `command` and `not_reproduced`.\nfix it and file again in this session"; !isErr || text != want {
		t.Fatalf("refused = %q (%v), want %q", text, isErr, want)
	}
	e.answers.res = AnswerFiled{}
	text, isErr = e.call(t, policy.ToolFileRepro, map[string]any{"command": "go test ./x -run TestY", "in_test": true})
	if want := "Stored. The reproduction gate reads it after your session ends. A new filing replaces it. Carry on with the card."; isErr || text != want {
		t.Fatalf("stored = %q (%v), want %q", text, isErr, want)
	}
	if a := e.lastAudit(t); a.Decision != "answer_stored" || a.Tool != policy.ToolFileRepro {
		t.Fatalf("audit = %+v", a)
	}
	if want := []string{policy.ToolFileRepro, policy.ToolFileRepro}; !slices.Equal(e.answers.tools, want) ||
		e.answers.in[0] != `{}` || e.answers.in[1] != `{"command":"go test ./x -run TestY","in_test":true}` {
		t.Fatalf("hand-overs = %v %q", e.answers.tools, e.answers.in)
	}
}

// file_map takes the map object the answer type's schema allows: a list past
// 40 directories is refused with the bound before factoryd sees it; a map
// inside is handed over as filed, a role, a convention and a check of 300
// characters among it, which factoryd cuts.
func TestFileMapRefusesMoreDirectoriesThanTheBound(t *testing.T) {
	e := newToolEnv(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 2, MaxEUR: 0.2}))
	dirs := make([]any, 41)
	for i := range dirs {
		dirs[i] = map[string]any{"path": fmt.Sprintf("d%d", i), "role": "r"}
	}
	if text, isErr := e.call(t, policy.ToolFileMap, map[string]any{"directories": dirs, "conventions": []any{}, "check": "go test ./..."}); !isErr || !strings.Contains(text, "40") {
		t.Fatalf("41 directories = %q (%v), want a refusal naming 40", text, isErr)
	}
	if len(e.answers.in) != 0 {
		t.Fatalf("handed over %v, want nothing", e.answers.in)
	}
	place := map[string]any{"path": "a.go", "from": 1, "to": 2, "excerpt": "x", "why": "w"}
	text, isErr := e.call(t, policy.ToolFileMap, map[string]any{"directories": dirs[:1], "conventions": []any{"tests beside the code"}, "check": "bash check changed", "memory": []any{place}})
	if want := "stored as this session's answer. You may end the session."; isErr || text != want {
		t.Fatalf("stored = %q (%v), want %q", text, isErr, want)
	}
	if want := `{"directories":[{"path":"d0","role":"r"}],"conventions":["tests beside the code"],"check":"bash check changed","memory":[{"path":"a.go","from":1,"to":2,"excerpt":"x","why":"w"}]}`; len(e.answers.in) != 1 || e.answers.in[0] != want || e.answers.tools[0] != policy.ToolFileMap {
		t.Fatalf("hand-over = %v %q, want %s", e.answers.tools, e.answers.in, want)
	}
	long := strings.Repeat("l", 300)
	if text, isErr := e.call(t, policy.ToolFileMap, map[string]any{"directories": []any{map[string]any{"path": "d0", "role": long}}, "conventions": []any{long}, "check": long, "memory": []any{place}}); isErr || len(e.answers.in) != 2 {
		t.Fatalf("a map with lines of 300 characters = %q (%v), want it handed over", text, isErr)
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

// manualSession is an MCP session of a caller whose task runs and whose
// class allows manual, with the worker's X-Factory-Step in its caller's step
// and steps the task's project file's steps.
func manualSession(t *testing.T, step string, steps map[string]policy.StepChange, lacks ...string) (*mcp.ClientSession, *memStore) {
	t.Helper()
	pv := testPolicy(7, 20)
	tools := map[string]policy.ToolCap{policy.ToolManual: {}, policy.ToolDelegate: {}, policy.ToolEscalate: {}, policy.ToolRequestInfo: {}, policy.ToolRequestTool: {}}
	for _, tool := range lacks {
		delete(tools, tool)
	}
	pv.Document.Classes["all"] = policy.Class{Tools: tools}
	pv.Projects = map[string]policy.ProjectConfig{"code": {Repository: "sf/code", Namespaces: []string{"factory"}, Steps: steps}}
	task := Task{ID: "t-1", BudgetEUR: 1, Status: "running", Classes: []string{"all"}, Repository: "sf/code"}
	c := &toolCaller{pv: &pv, task: task, session: "s-1", step: step}
	server, client := mcp.NewInMemoryTransports()
	ctx := context.Background()
	store := newMemStore(task)
	if _, err := NewServer(ServerOptions{Store: store, Prices: testPrices}).toolServer(c).Connect(ctx, server, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session, store
}

type manualSchema struct {
	Type       string
	Properties map[string]struct {
		Type string
		Enum []string
	}
	Required []string
}

// listedManual is the manual tool as tools/list shows it, and its schema.
func listedManual(t *testing.T, session *mcp.ClientSession) (*mcp.Tool, manualSchema) {
	t.Helper()
	list, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == policy.ToolManual })
	if i < 0 {
		t.Fatal("tools/list holds no manual")
	}
	raw, err := json.Marshal(list.Tools[i].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema manualSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	return list.Tools[i], schema
}

func callManual(t *testing.T, session *mcp.ClientSession, args map[string]any) (string, bool) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: policy.ToolManual, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

// The coding step's manual takes a topic: none lists the topics, a known one returns its
// text, audited as the session's read, and a topic of another job is refused with the topics
// it may read.
func TestManualAnswersItsTopics(t *testing.T) {
	session, store := manualSession(t, "coding", nil)
	tool, schema := listedManual(t, session)
	if want := "Learn about your tools, your skills and the factory you work in. Call with no topic for the list of topics, with topic \"factory\" for the process, or with another, such as \"debugging\", for that part of your job."; tool.Description != want {
		t.Errorf("the description = %q, want %q", tool.Description, want)
	}
	if topic := schema.Properties["topic"]; schema.Type != "object" || len(schema.Properties) != 1 || schema.Required != nil || topic.Type != "string" ||
		!slices.Equal(topic.Enum, []string{"factory", "debugging", "delegate", "escalate", "request_info", "request_tool"}) {
		t.Errorf("the schema = %+v, want an object of the optional string topic, its enum factory, debugging and the four tools", schema)
	}
	const index = "Call manual with one of these topics:\n" +
		"factory: Card flow, gates and how a plan becomes a feature. Read when a state, a gate or a refusal is unclear.\n" +
		"debugging: Steps to find the cause of a fault. Read when an error does not show its cause, or a reported fault does not happen.\n" +
		"Instructions of a tool, which the tool also gives at its first call:\n" +
		"delegate: Which work may go to a new card, and what its text must hold.\n" +
		"escalate: When to ask for a decision, and how to word the question and its choices.\n" +
		"request_info: The same text as escalate.\n" +
		"request_tool: What to try when the sandbox lacks a program, and how to request it."
	if got, isErr := callManual(t, session, nil); isErr || got != index {
		t.Errorf("manual with no topic = %q (error %v), want %q", got, isErr, index)
	}
	if got, isErr := callManual(t, session, map[string]any{"topic": "factory"}); isErr || got != manual.Text() {
		t.Errorf("manual factory = %q (error %v), want the factory manual", got, isErr)
	}
	if rows := store.auditRows(); len(rows) != 0 {
		t.Errorf("the index and the factory manual wrote audit rows %+v, want none", rows)
	}
	full, err := os.ReadFile("../prompts/skills/coding/request_tool.md")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	if got, isErr := callManual(t, session, map[string]any{"topic": "request_tool"}); isErr || got != body {
		t.Errorf("manual request_tool = %q (error %v), want the file without its first two lines", got, isErr)
	}
	if rows := store.auditRows(); len(rows) != 1 || rows[0].Decision != DecisionSkillRead || rows[0].Tool != policy.ToolManual || rows[0].Reason != "request_tool" || rows[0].Session != "s-1" {
		t.Errorf("audit rows = %+v, want the one skill_read of request_tool on manual in s-1", rows)
	}
	got, isErr := callManual(t, session, map[string]any{"topic": "tables"})
	if !isErr {
		t.Fatal("a topic of another job is answered")
	}
	const want = "manual: tables is no topic of this job: read one of factory, debugging, delegate, escalate, request_info, request_tool"
	if !strings.Contains(got, "refused_arguments") || !strings.Contains(got, want) {
		t.Errorf("the refusal = %q, want refused_arguments holding %q", got, want)
	}
}

// A task whose class lacks delegate and escalate has no topic for either:
// the instructions they share with request_info stand under request_info,
// and delegate is refused.
func TestManualListsOnlyWhatTheSessionHas(t *testing.T) {
	session, _ := manualSession(t, "coding", nil, policy.ToolDelegate, policy.ToolEscalate)
	_, schema := listedManual(t, session)
	if enum := schema.Properties["topic"].Enum; !slices.Equal(enum, []string{"factory", "debugging", "request_info", "request_tool"}) {
		t.Errorf("the topics = %q, want them without delegate", enum)
	}
	const index = "Call manual with one of these topics:\n" +
		"factory: Card flow, gates and how a plan becomes a feature. Read when a state, a gate or a refusal is unclear.\n" +
		"debugging: Steps to find the cause of a fault. Read when an error does not show its cause, or a reported fault does not happen.\n" +
		"Instructions of a tool, which the tool also gives at its first call:\n" +
		"request_info: When to ask for a decision, and how to word the question and its choices.\n" +
		"request_tool: What to try when the sandbox lacks a program, and how to request it."
	if got, isErr := callManual(t, session, nil); isErr || got != index {
		t.Errorf("manual with no topic = %q (error %v), want %q", got, isErr, index)
	}
	const want = "manual: delegate is no topic of this job: read one of factory, debugging, request_info, request_tool"
	if got, isErr := callManual(t, session, map[string]any{"topic": "delegate"}); !isErr || !strings.Contains(got, want) {
		t.Errorf("manual delegate = %q (error %v), want the refusal %q", got, isErr, want)
	}
}

// A task with none of the tools a skill is about, and the debugging skill
// removed by its project, has the one topic: its manual takes no field.
func TestManualWithNoToolOfASkill(t *testing.T) {
	steps := map[string]policy.StepChange{"coding": {RemoveSkills: []string{"coding/debugging"}}}
	session, _ := manualSession(t, "coding", steps, policy.ToolDelegate, policy.ToolEscalate, policy.ToolRequestInfo, policy.ToolRequestTool)
	_, schema := listedManual(t, session)
	if len(schema.Properties) != 0 {
		t.Errorf("the schema = %+v, want no field", schema)
	}
	if got, isErr := callManual(t, session, nil); isErr || got != manual.Text() {
		t.Errorf("manual = %q (error %v), want the factory manual", got, isErr)
	}
}

// screening has no skills: its manual takes no topic and answers with the
// factory manual, and a skill's name is refused with the one topic.
func TestManualOfAStepWithNoSkills(t *testing.T) {
	session, _ := manualSession(t, "screening", nil)
	tool, schema := listedManual(t, session)
	if want := "Learn about the factory you work in: the card flow, the card states, the gates and how a plan becomes a feature."; tool.Description != want {
		t.Errorf("the description = %q, want %q", tool.Description, want)
	}
	if schema.Type != "object" || len(schema.Properties) != 0 {
		t.Errorf("the schema = %+v, want an object with no field", schema)
	}
	if got, isErr := callManual(t, session, nil); isErr || got != manual.Text() {
		t.Errorf("manual = %q (error %v), want the factory manual", got, isErr)
	}
	if got, isErr := callManual(t, session, map[string]any{"topic": "factory"}); isErr || got != manual.Text() {
		t.Errorf("manual factory = %q (error %v), want the factory manual", got, isErr)
	}
	if got, isErr := callManual(t, session, map[string]any{"topic": "debugging"}); !isErr ||
		got != "refused by policy (refused_arguments): manual: debugging is no topic of this job: read one of factory. The tool did not run." {
		t.Errorf("manual debugging = %q (error %v), want the refusal naming factory", got, isErr)
	}
}

// The manual follows the project's change to the step: coding-card given
// coding/code-reading lists it after debugging and answers it; a project with no
// steps keeps the profile's four and refuses it.
func TestManualFollowsTheProjectsStepChange(t *testing.T) {
	full, err := os.ReadFile("../prompts/skills/coding/code-reading.md")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	for name, tc := range map[string]struct {
		steps map[string]policy.StepChange
		enum  []string
		read  bool
	}{
		"code-reading added": {map[string]policy.StepChange{"coding-card": {AddSkills: []string{"coding/code-reading"}}},
			[]string{"factory", "debugging", "code-reading", "delegate", "escalate", "request_info", "request_tool"}, true},
		"no steps": {nil, []string{"factory", "debugging", "delegate", "escalate", "request_info", "request_tool"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			session, _ := manualSession(t, "coding-card", tc.steps)
			if _, schema := listedManual(t, session); !slices.Equal(schema.Properties["topic"].Enum, tc.enum) {
				t.Errorf("the topics = %q, want %q", schema.Properties["topic"].Enum, tc.enum)
			}
			got, isErr := callManual(t, session, map[string]any{"topic": "code-reading"})
			if tc.read && (isErr || got != body) {
				t.Errorf("manual code-reading = %q (error %v), want the file without its first two lines", got, isErr)
			}
			if !tc.read && !isErr {
				t.Error("manual code-reading is answered for a project that adds no skill")
			}
		})
	}
}
