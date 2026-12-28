package gateway_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

var coder = []string{"coder"}

// testPolicy is the shape of the deployed v1 policy.
func testPolicy(id int64, dayEUR float64) policy.Version {
	return policy.Version{ID: id, Commit: fmt.Sprintf("c-%d", id), Tree: policy.Tree{Document: policy.Document{
		Version: 1,
		Budget:  policy.Budget{TaskDefaultEUR: 2, PlanEUR: 2, TaskMaxEUR: 5, DayEUR: dayEUR, MonthEUR: 50},
		Tracks:  policy.TrackValues{Direct: policy.DirectTrack{LineBound: 600}, Plan: policy.PlanTrack{SessionTime: 20 * time.Minute}},
		Limits: policy.Limits{Sessions: 3, AgentTime: 20 * time.Minute, SupervisorTimeout: 6 * time.Minute,
			StrongerAfter: 1},
		Risk:            policy.Risk{Classes: []policy.RiskClass{{Name: "normal", Outcome: policy.OutcomeRequiresApproval}}, Default: "normal"},
		EnvelopeDefault: policy.Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23"}, MaxCount: 2, MaxLeaseHours: 4},
		Classes: map[string]policy.Class{
			"coder": {Models: []string{"small", "big"}},
			"odd":   {Models: []string{"unpriced"}},
		},
		Prices: policy.ToolPrices{MaxOutputTokens: testLimits()},
	}}}
}

type ledgerRow struct {
	taskID, ref string
	eur         float64
	kind        string
}

// testPrice prices every test alias: 1e-6 in, 4e-6 out per token, at most
// 32768 output tokens, the limit testPolicy configures for each.
var testPrice = policy.Price{In: 1e-6, Out: 4e-6, MaxOutput: 32768}

// testLimits are testPolicy's prices.max_output_tokens.
func testLimits() map[string]int {
	return map[string]int{"small": 32768, "big": 32768, "supervisor": 32768, "operator": 32768, "pulse": 32768, "vision": 32768}
}

type fakePrices map[string]policy.Price

func (f fakePrices) Price(_ context.Context, alias string) (policy.Price, error) {
	if p, ok := f[alias]; ok {
		return p, nil
	}
	return policy.Price{}, fmt.Errorf("LiteLLM has no model %q", alias)
}

var testPrices = fakePrices{"small": testPrice, "big": testPrice, "vision": testPrice}

// memStore is the in-memory Store fake for tests only: tasks, holds and the
// ledger. A hold fits the task's own headroom (policy.Fit), or gets the
// refusal the test set.
type memStore struct {
	mu     sync.Mutex
	tasks  map[string]gateway.Task
	audits []gateway.AuditRow
	events []gateway.EventRow
	// failEvents refuses every event row, failAudits every audit row
	failEvents, failAudits bool
	// unbounded counts the event rows written with no deadline within
	// five seconds
	unbounded int
	// onEvent is called with the kind of each event row before it lands
	onEvent func(kind string)
	spends  map[string]float64
	ledger  []ledgerRow
	holds   map[int64]policy.Hold
	nextID  int64
	// reqs are the hold requests in order
	reqs []policy.HoldRequest
	// refuse, when set, is the store's answer to a hold request in place
	// of the policy's count of the caps, which the policy's own tests prove
	refuse   func(policy.HoldRequest) error
	pol      *policy.Version // nil = none loaded
	polReads int
}

func newMemStore(tasks ...gateway.Task) *memStore {
	pol := testPolicy(1, 20)
	m := &memStore{tasks: map[string]gateway.Task{}, spends: map[string]float64{}, holds: map[int64]policy.Hold{}, pol: &pol}
	for _, t := range tasks {
		m.tasks[t.ID] = t
	}
	return m
}

func (m *memStore) Task(_ context.Context, id string) (gateway.Task, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	return t, ok, nil
}

func (m *memStore) TakeHold(_ context.Context, r policy.HoldRequest, _ time.Time) (policy.Hold, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[r.TaskID]
	if !ok {
		return policy.Hold{}, fmt.Errorf("hold: no task row for %s", r.TaskID)
	}
	m.reqs = append(m.reqs, r)
	if m.refuse != nil {
		if err := m.refuse(r); err != nil {
			return policy.Hold{}, err
		}
	}
	taskHeld := 0.0
	for _, h := range m.holds {
		if h.TaskID == r.TaskID {
			taskHeld += h.EUR
		}
	}
	inf := math.Inf(1)
	free := policy.Free{Task: policy.SessionHeadroom(policy.Left(t.BudgetEUR, t.SpentEUR, taskHeld), r.ReserveEUR), Day: inf, Month: inf, Project: inf,
		Reserve: r.ReserveEUR, Spent: t.SpentEUR}
	h, err := policy.Fit(free, r)
	if r.Kind == policy.KindTool {
		h, err = policy.FitTool(free, 0, 0, r)
	}
	if err != nil {
		return h, err
	}
	m.nextID++
	h.ID = m.nextID
	m.holds[h.ID] = h
	return h, nil
}

func (m *memStore) ReleaseHold(_ context.Context, h policy.Hold, cost *float64, _ policy.Usage) (policy.Booking, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cost = policy.KnownCost(cost)
	held, ok := m.holds[h.ID]
	delete(m.holds, h.ID)
	amount := held.EUR
	if cost != nil {
		amount = *cost
	}
	if !ok {
		amount = 0
		if cost != nil {
			amount = max(0, *cost-h.EUR)
		}
	}
	t := m.tasks[h.TaskID]
	if amount > 0 || ok && h.Kind == policy.KindTool {
		t.SpentEUR += amount
		m.tasks[h.TaskID] = t
		m.spends[h.TaskID] = t.SpentEUR
		m.ledger = append(m.ledger, ledgerRow{h.TaskID, h.Ref, amount, h.Kind})
	}
	b := policy.Booking{Spent: t.SpentEUR, Booked: amount}
	if cost != nil {
		b.OverHold = policy.OverHold(h.TaskID, h.Kind+" "+h.Ref, *cost, h.EUR)
	}
	return b, nil
}

func (m *memStore) openHolds() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.holds)
}

// TaskCosts aggregates the audits as PGStore does: the rows with no tool.
func (m *memStore) TaskCosts(_ context.Context, id string) (gateway.TaskCosts, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tasks[id]; !ok {
		return gateway.TaskCosts{}, false, nil
	}
	var tc gateway.TaskCosts
	for _, r := range m.audits {
		if r.TaskID != id || r.Tool != "" {
			continue
		}
		tc.Calls++
		tc.PromptTokens += r.PromptTokens
		tc.CachedTokens += r.CachedTokens
		tc.OutputTokens += r.OutputTokens
	}
	return tc, true, nil
}

// addTask seeds a second task row; addAudit seeds audit rows.
func (m *memStore) addTask(t gateway.Task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks[t.ID] = t
}

func (m *memStore) addAudit(rows ...gateway.AuditRow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audits = append(m.audits, rows...)
}

func (m *memStore) CurrentPolicy(context.Context) (policy.Version, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.polReads++
	if m.pol == nil {
		return policy.Version{}, false, nil
	}
	return *m.pol, true, nil
}

func (m *memStore) setPolicy(v policy.Version) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pol = &v
}

func (m *memStore) InsertAudit(_ context.Context, row gateway.AuditRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAudits {
		return errors.New("audit insert refused")
	}
	m.audits = append(m.audits, row)
	return nil
}

func (m *memStore) HasAudit(_ context.Context, task, session, reason string, decisions ...string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.audits, func(r gateway.AuditRow) bool {
		return r.TaskID == task && r.Session == session && r.Reason == reason && slices.Contains(decisions, r.Decision)
	}), nil
}

func (m *memStore) auditRows() []gateway.AuditRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]gateway.AuditRow(nil), m.audits...)
}

func (m *memStore) InsertEvent(ctx context.Context, row gateway.EventRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if by, ok := ctx.Deadline(); !ok || time.Until(by) > 5*time.Second {
		m.unbounded++
	}
	if m.onEvent != nil {
		m.onEvent(row.Kind)
	}
	if m.failEvents {
		return errors.New("the store is away")
	}
	m.events = append(m.events, row)
	return nil
}

// FreezeStands reads the newest freeze row of class among the fake's events.
func (m *memStore) FreezeStands(_ context.Context, class string) (reset, words string, stands bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.events) - 1; i >= 0; i-- {
		e := m.events[i]
		if (e.Kind == "class_frozen" || e.Kind == "class_resumed") && e.Detail["class"] == class {
			reset, _ = e.Detail["reset"].(string)
			words, _ = e.Detail["words"].(string)
			return reset, words, e.Kind == "class_frozen", nil
		}
	}
	return "", "", false, nil
}

func (m *memStore) eventRows() []gateway.EventRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]gateway.EventRow(nil), m.events...)
}

func (m *memStore) spentOf(id string) (float64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.spends[id]
	return v, ok
}

var _ gateway.Store = (*memStore)(nil)

// taskServer is a gateway that knows a caller by auth, on the price book
// testPrices and LiteLLM at url.
func taskServer(auth gateway.Authenticator, store gateway.Store, minter gateway.KeyMinter, url string) *gateway.Server {
	return gateway.NewServer(gateway.ServerOptions{Auth: auth, Store: store, Minter: minter, LiteLLMURL: url, Prices: testPrices,
		UnreachedWait: 200 * time.Millisecond, UnreachedEvery: 10 * time.Millisecond})
}

type fakeAuth struct {
	id  gateway.Identity
	err error
}

func (f fakeAuth) Authenticate(*http.Request) (gateway.Identity, error) { return f.id, f.err }

type mintCall struct {
	taskID  string
	models  string // comma-joined
	aliases map[string]string
}

type fakeMinter struct {
	mu      sync.Mutex
	calls   []mintCall
	blocked []string
	err     error
	hold    map[string]chan struct{} // a task's mint waits until its channel closes
}

func (f *fakeMinter) Block(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocked = append(f.blocked, key)
	return nil
}

func (f *fakeMinter) blockedKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.blocked...)
}

func (f *fakeMinter) Mint(_ context.Context, slot, taskID string, models []string, aliases map[string]string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, mintCall{taskID, strings.Join(models, ","), aliases})
	hold := f.hold[taskID]
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	return fmt.Sprintf("sk-task-key-%d", len(f.calls)), nil
}

func (f *fakeMinter) mintCalls() []mintCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mintCall(nil), f.calls...)
}

type stubResp struct {
	status  int
	body    string
	headers map[string]string
}

type stubUpstream struct {
	*httptest.Server
	mu     sync.Mutex
	auths  []string
	bodies []string
	paths  []string
	resp   stubResp
}

func newStubUpstream(t *testing.T) *stubUpstream {
	s := &stubUpstream{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.auths = append(s.auths, r.Header.Get("Authorization"))
		s.paths = append(s.paths, r.URL.Path)
		s.bodies = append(s.bodies, string(body))
		resp := s.resp
		s.mu.Unlock()
		for k, v := range resp.headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(resp.status)
		w.Write([]byte(resp.body))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *stubUpstream) setResp(resp stubResp) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resp = resp
}

func (s *stubUpstream) seen() (auths, bodies, paths []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auths...),
		append([]string(nil), s.bodies...),
		append([]string(nil), s.paths...)
}

func chatBody(model string) string {
	// keys in encoding/json order, so the forwarded re-encoding is byte-identical
	return fmt.Sprintf(`{"messages":[{"role":"user","content":"hi"}],"model":%q}`, model)
}

func doChat(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer forged-but-fakeAuth-ignores")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

func TestChatCompletions(t *testing.T) {
	runningTask := gateway.Task{Classes: coder, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"}
	testIdentity := gateway.Identity{
		Subject:   "system:serviceaccount:factory:task-42",
		Namespace: "factory",
		TaskID:    "42",
		SAUID:     "sa-uid-1",
	}

	tests := []struct {
		name string

		authErr   error
		task      *gateway.Task
		reqBody   string
		mintErr   error
		resp      stubResp
		noPolicy  bool            // no policy version loaded yet
		oldPolicy bool            // the version in force is a row from before the tree
		refusal   *policy.Refusal // the store's refusal of the hold

		wantStatus      int
		wantDecision    string
		wantReason      string // "" = don't check
		wantOverHold    string // the last audit row's over-hold flag
		wantDeployment  string // the last audit row's deployment
		wantCost        string // the answer's HeaderCost, the booked cost of an unstreamed answer
		wantErrType     string // "" = no error body expected
		wantBody        string // "" = don't check
		wantUpstreamReq string // "" = the client body forwarded verbatim
		wantSpent       *float64
		wantMint        bool
		wantNoMint      bool
		wantUpstreamHit int
		wantAlias       string // "" = don't check
	}{
		{
			name:         "a model outside the task's classes refuses 403",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      chatBody("vision"),
			wantStatus:   http.StatusForbidden,
			wantDecision: "refused_capability",
			wantErrType:  "permission_error",
			wantAlias:    "vision",
		},
		{
			name:         "a task without capability classes refuses 403",
			wantNoMint:   true,
			task:         &gateway.Task{ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"},
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusForbidden,
			wantDecision: "refused_capability",
			wantErrType:  "permission_error",
		},
		{
			name:         "no policy version loaded refuses 503",
			wantNoMint:   true,
			noPolicy:     true,
			task:         &runningTask,
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusServiceUnavailable,
			wantDecision: "error_policy",
			wantErrType:  "server_error",
		},
		{
			name:         "the day cap reached refuses 402",
			wantNoMint:   true,
			refusal:      &policy.Refusal{Decision: policy.RefusedDayCap, Reason: "the day cap is spent"},
			task:         &runningTask,
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusPaymentRequired,
			wantReason:   "the day cap is spent",
			wantBody:     `{"error":{"code":"402","message":"the day cap is spent","param":null,"type":"budget_exceeded"}}` + "\n",
			wantDecision: "refused_day_cap",
			wantErrType:  "budget_exceeded",
		},
		{
			name:         "the month cap reached refuses 402",
			wantNoMint:   true,
			refusal:      &policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "the month cap is spent"},
			task:         &runningTask,
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusPaymentRequired,
			wantReason:   "the month cap is spent",
			wantBody:     `{"error":{"code":"402","message":"the month cap is spent","param":null,"type":"budget_exceeded"}}` + "\n",
			wantDecision: "refused_month_cap",
			wantErrType:  "budget_exceeded",
		},
		{
			name:         "no or invalid jwt refuses 401",
			wantNoMint:   true,
			authErr:      errors.New("missing bearer token"),
			task:         &runningTask,
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusUnauthorized,
			wantDecision: "refused_auth",
			wantErrType:  "authentication_error",
		},
		{
			name:         "unknown task refuses 404",
			wantNoMint:   true,
			task:         nil,
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusNotFound,
			wantDecision: "refused_task_unknown",
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "non-running task refuses 409",
			wantNoMint:   true,
			task:         &gateway.Task{Classes: coder, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "completed"},
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusConflict,
			wantDecision: "refused_task_status",
			wantReason:   "task status is completed, not running: the card ended or paused, so the session ends. The session's work did not cause it",
			wantErrType:  "invalid_request_error",
		},
		{
			// LiteLLM maps a provider's refusal of a prompt past the
			// model's window to ContextWindowExceededError, a 400
			name:    "a provider's refusal of a prompt past the window is refused_context",
			task:    &runningTask,
			reqBody: chatBody("small"),
			resp: stubResp{
				status: http.StatusBadRequest,
				body:   `{"error":{"message":"litellm.ContextWindowExceededError: maximum context length is 131072 tokens, the messages resulted in 140213","type":"invalid_request_error","param":null,"code":"400"}}`,
			},
			wantStatus:      http.StatusBadRequest,
			wantDecision:    "refused_context",
			wantReason:      "the prompt is past the model's context window: litellm.ContextWindowExceededError: maximum context length is 131072 tokens, the messages resulted in 140213",
			wantErrType:     "context_length_exceeded",
			wantUpstreamHit: 1,
		},
		{
			name:    "a failure LiteLLM priced is booked",
			task:    &runningTask,
			reqBody: chatBody("small"),
			resp: stubResp{status: http.StatusInternalServerError, body: `{"error":{"message":"provider broke mid-way"}}`,
				headers: map[string]string{"x-litellm-response-cost": "0.25"}},
			wantStatus:      http.StatusInternalServerError,
			wantDecision:    "error_upstream",
			wantOverHold:    "COST OVER HOLD: model small cost 0.25 EUR against a hold of 0.13 EUR; booked in full",
			wantSpent:       ptr(2.25),
			wantUpstreamHit: 1,
		},
		{
			name:    "a non-finite cost books the hold and audits the missing-cost reason",
			task:    &runningTask,
			reqBody: chatBody("small"),
			resp:    stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "NaN"}},
			// 199 input tokens at 1e-6 and 32768 output tokens at 4e-6
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantReason:      "cost not reported, booked the hold 0.13 EUR",
			wantSpent:       ptr(2.131271),
			wantUpstreamHit: 1,
		},
		{
			name:    "a provider's message keeps no key in the audit row",
			task:    &runningTask,
			reqBody: chatBody("small"),
			resp: stubResp{status: http.StatusTooManyRequests,
				body: `{"error":{"message":"key sk-live0123456789 is over its limit, Authorization: Bearer abcd1234efgh5678"}}`},
			wantStatus:      http.StatusTooManyRequests,
			wantDecision:    "error_upstream",
			wantReason:      "upstream 429: key [redacted] is over its limit, Authorization: Bearer [redacted]",
			wantBody:        `{"error":{"message":"key sk-live0123456789 is over its limit, Authorization: Bearer abcd1234efgh5678"}}`,
			wantUpstreamHit: 1,
		},
		{
			name:    "under budget proxies and books the call cost",
			task:    &runningTask,
			reqBody: chatBody("small"),
			resp: stubResp{status: http.StatusOK, body: `{"choices":[{"message":{"role":"assistant"}}]}`, headers: map[string]string{
				"x-litellm-response-cost": "0.1",
				"x-litellm-key-spend":     "7", // stale cache read: never booked
				"x-litellm-model-name":    "deepseek/deepseek-flash",
			}},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantDeployment:  "deepseek/deepseek-flash",
			wantBody:        `{"choices":[{"message":{"role":"assistant"}}]}`,
			wantSpent:       ptr(2.1),
			wantMint:        true,
			wantCost:        "0.1",
			wantUpstreamHit: 1,
		},
		{
			// 199 input bytes and 32768 output tokens at 1e-6 and 4e-6 EUR
			// hold 0.131271 EUR
			name:            "a cost above the hold is booked in full and flagged",
			task:            &runningTask,
			reqBody:         chatBody("small"),
			resp:            stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.5"}},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantOverHold:    "COST OVER HOLD: model small cost 0.50 EUR against a hold of 0.13 EUR; booked in full",
			wantSpent:       ptr(2.5),
			wantCost:        "0.5",
			wantUpstreamHit: 1,
		},
		{
			name:    "stream books the usage cost of the final chunk",
			task:    &runningTask,
			reqBody: `{"model":"big","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			resp: stubResp{status: http.StatusOK, body: sseBody, headers: map[string]string{
				"Content-Type":            "text/event-stream",
				"x-litellm-response-cost": "0.0",
				"x-litellm-key-spend":     "0.0",
				"x-litellm-model-name":    "zai/glm-5.3",
			}},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantDeployment:  "zai/glm-5.3",
			wantBody:        sseBody,
			wantUpstreamReq: `{"messages":[{"role":"user","content":"hi"}],"model":"big","stream":true,"stream_options":{"include_usage":true}}`,
			wantSpent:       ptr(2.125),
			wantUpstreamHit: 1,
		},
		{
			name:            "stream without a usage chunk books the hold",
			task:            &runningTask,
			reqBody:         `{"model":"big","stream":true,"messages":[]}`,
			wantUpstreamReq: `{"messages":[],"model":"big","stream":true,"stream_options":{"include_usage":true}}`,
			resp:            stubResp{status: http.StatusOK, body: "data: {\"choices\":[]}\n\ndata: [DONE]\n\n", headers: map[string]string{"Content-Type": "text/event-stream"}},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantSpent:       ptr(2.131219), // 159 input and 32768 output tokens
			wantUpstreamHit: 1,
		},
		{
			name:         "a case variant of a field is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"model":"big","stream":true,"STREAM":false,"messages":[]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "a case variant of model is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"Model":"big","model":"small","messages":[]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "LiteLLM fallbacks are refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"model":"small","fallbacks":["big"],"mock_testing_fallbacks":true,"messages":[]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
			wantBody:     `{"error":{"code":"400","message":"fields [\"fallbacks\" \"mock_testing_fallbacks\"] are not accepted","param":null,"type":"invalid_request_error"}}` + "\n",
		},
		{
			name:         "a router settings override is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"model":"small","router_settings_override":{"fallbacks":[{"small":["supervisor"]}]},"messages":[]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "a provider built-in tool is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"model":"small","tools":[{"type":"function","function":{"name":"bash"}},{"type":"web_search","web_search":{"enable":true}}],"messages":[]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "an image part is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"model":"small","messages":[{"role":"user","content":[{"type":"text","text":"see"},{"type":"image_url","image_url":{"url":"http://10.0.0.1/x.png","detail":"high"}}]}]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "thinking is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"model":"small","thinking":{"type":"enabled","budget_tokens":100000},"messages":[]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
		},
		{
			name:            "text parts, function tools, tool calls and tool results pass",
			task:            &runningTask,
			reqBody:         `{"max_tokens":100,"messages":[{"content":"sys","role":"system"},{"content":[{"text":"hi","type":"text"}],"role":"user"},{"content":null,"role":"assistant","tool_calls":[{"function":{"arguments":"{}","name":"bash"},"id":"c1","type":"function"}]},{"content":"ok","role":"tool","tool_call_id":"c1"}],"model":"small","tool_choice":"auto","tools":[{"function":{"name":"bash"},"type":"function"}]}`,
			resp:            stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.0005"}},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantSpent:       ptr(2.0005),
			wantCost:        "0.0005",
			wantUpstreamHit: 1,
		},
		{
			name:         "a caller's allowed_openai_params is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"allowed_openai_params":["reasoning_effort"],"messages":[],"model":"small","reasoning_effort":"low"}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantReason:   `fields ["allowed_openai_params"] are not accepted`,
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "n above 1 is refused",
			wantNoMint:   true,
			task:         &runningTask,
			reqBody:      `{"model":"small","n":2,"messages":[]}`,
			wantStatus:   http.StatusBadRequest,
			wantDecision: "refused_body",
			wantErrType:  "invalid_request_error",
		},
		{
			name:         "the caller's max_completion_tokens is clamped to the headroom",
			task:         &gateway.Task{Classes: coder, ID: "42", BudgetEUR: 0.01, Status: "running"},
			reqBody:      `{"model":"small","max_completion_tokens":50000,"messages":[]}`,
			resp:         stubResp{status: http.StatusOK, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.001"}},
			wantStatus:   http.StatusOK,
			wantDecision: "allowed",
			// 0.01 free: 135 body bytes (the depth small thinks at included)
			// + 64 = 199 input tokens at 1e-6 leave 0.009801, 2450 output
			// tokens at 4e-6
			wantUpstreamReq: `{"allowed_openai_params":["reasoning_effort"],"max_completion_tokens":2450,"messages":[],"model":"small","reasoning_effort":"minimal"}`,
			wantSpent:       ptr(0.001),
			wantCost:        "0.001",
			wantUpstreamHit: 1,
		},
		{
			name:       "a headroom below the minimum call refuses 402",
			wantNoMint: true,
			// 0.004 free: 199 input tokens leave room for 950 output tokens
			task:         &gateway.Task{Classes: coder, ID: "42", BudgetEUR: 0.004, Status: "running"},
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusPaymentRequired,
			wantDecision: "refused_budget",
			wantErrType:  "budget_exceeded",
		},
		{
			name:         "an alias LiteLLM cannot price refuses 503",
			wantNoMint:   true,
			task:         &gateway.Task{Classes: []string{"odd"}, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"},
			reqBody:      chatBody("unpriced"),
			wantStatus:   http.StatusServiceUnavailable,
			wantDecision: "error_price",
			wantErrType:  "server_error",
		},
		{
			name:            "a repeated model key counts by its last value and is forwarded once",
			task:            &runningTask,
			reqBody:         `{"model":"big","messages":[],"model":"small"}`,
			resp:            stubResp{status: http.StatusOK, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.1"}},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantUpstreamReq: `{"allowed_openai_params":["reasoning_effort"],"messages":[],"model":"small","reasoning_effort":"minimal"}`,
			wantSpent:       ptr(2.1),
			wantCost:        "0.1",
			wantUpstreamHit: 1,
			wantAlias:       "small",
		},
		{
			name:            "missing cost header books the hold",
			task:            &runningTask,
			reqBody:         chatBody("big"),
			resp:            stubResp{status: http.StatusOK, body: `{"choices":[]}`},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantSpent:       ptr(2.131195), // 135 input and 32768 output tokens
			wantBody:        `{"choices":[]}`,
			wantUpstreamHit: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(tt.resp)

			task := gateway.Task{Classes: coder, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"}
			if tt.task != nil {
				task = *tt.task
			}
			store := newMemStore()
			if tt.task != nil {
				// the task's session runs on the alias the case calls;
				// TestAgentCallsOnlyItsSessionAlias refuses any other
				var req struct{ Model string }
				json.Unmarshal([]byte(tt.reqBody), &req)
				task.ModelAlias = req.Model
				store.tasks[task.ID] = task
			}
			if tt.noPolicy {
				store.pol = nil
			}
			if tt.oldPolicy {
				store.pol = &policy.Version{ID: 1, Commit: "e3b0c442"}
			}
			if tt.refusal != nil {
				store.refuse = func(policy.HoldRequest) error { return tt.refusal }
			}
			minter := &fakeMinter{err: tt.mintErr}

			s := taskServer(fakeAuth{id: testIdentity, err: tt.authErr}, store, minter, stub.URL)

			rr := doChat(t, s.Routes("test"), tt.reqBody)
			if rr.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rr.Code, tt.wantStatus, rr.Body.String())
			}

			audits := store.auditRows()
			if len(audits) == 0 {
				t.Fatal("no audit row written")
			}
			for _, a := range audits {
				unset := tt.noPolicy || tt.oldPolicy
				if unset && a.PolicyVersion != nil || !unset && (a.PolicyVersion == nil || *a.PolicyVersion != 1) {
					t.Fatalf("audit row %+v names policy version %v, want 1 (nil without a policy)", a, a.PolicyVersion)
				}
			}
			last := audits[len(audits)-1]
			if last.Decision != tt.wantDecision {
				t.Fatalf("decision = %q, want %q (all rows %+v)", last.Decision, tt.wantDecision, audits)
			}
			if tt.wantReason != "" && last.Reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", last.Reason, tt.wantReason)
			}
			if last.OverHold != tt.wantOverHold {
				t.Fatalf("over hold = %q, want %q", last.OverHold, tt.wantOverHold)
			}
			if last.Deployment != tt.wantDeployment {
				t.Fatalf("deployment = %q, want %q", last.Deployment, tt.wantDeployment)
			}
			if c := rr.Header().Get(gateway.HeaderCost); c != tt.wantCost {
				t.Fatalf("the answer's cost header = %q, want %q", c, tt.wantCost)
			}
			// an agent never learns the deployment behind its alias
			if d := rr.Header().Get(gateway.HeaderDeployment); d != "" {
				t.Fatalf("an agent's answer names deployment %q", d)
			}

			if tt.wantErrType != "" {
				var eb struct {
					Error struct {
						Message string `json:"message"`
						Type    string `json:"type"`
						Code    string `json:"code"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rr.Body.Bytes(), &eb); err != nil {
					t.Fatalf("error body not json: %v (%s)", err, rr.Body.String())
				}
				if eb.Error.Type != tt.wantErrType {
					t.Fatalf("error.type = %q, want %q", eb.Error.Type, tt.wantErrType)
				}
				wantCode := fmt.Sprint(rr.Code)
				if eb.Error.Code != wantCode {
					t.Fatalf("error.code = %q, want %q", eb.Error.Code, wantCode)
				}
			}
			if tt.wantBody != "" && rr.Body.String() != tt.wantBody {
				t.Fatalf("body = %q, want %q", rr.Body.String(), tt.wantBody)
			}

			if tt.wantSpent != nil {
				got, ok := store.spentOf("42")
				if !ok {
					t.Fatal("spent never updated")
				}
				if got != *tt.wantSpent {
					t.Fatalf("spent = %v, want %v", got, *tt.wantSpent)
				}
			} else if _, ok := store.spentOf("42"); ok {
				t.Fatal("spent updated, want untouched")
			}

			calls := minter.mintCalls()
			if tt.wantMint {
				if len(calls) != 1 || calls[0].taskID != "42" {
					t.Fatalf("mint calls = %+v, want one for task 42", calls)
				}
			} else if tt.wantNoMint && len(calls) != 0 {
				t.Fatalf("mint calls = %+v, want none", calls)
			}

			auths, bodies, paths := stub.seen()
			if len(auths) != tt.wantUpstreamHit {
				t.Fatalf("upstream hits = %d, want %d", len(auths), tt.wantUpstreamHit)
			}
			for i, a := range auths {
				if a != "Bearer sk-task-key-1" {
					t.Fatalf("upstream auth[%d] = %q, want the minted virtual key", i, a)
				}
				if paths[i] != "/v1/chat/completions" {
					t.Fatalf("upstream path[%d] = %q, want /v1/chat/completions", i, paths[i])
				}
				want := tt.wantUpstreamReq
				if want == "" && strings.Contains(tt.reqBody, `"model":"small"`) {
					// a sandbox call on small thinks high with tools, and
					// minimal without, as a compaction calls
					effort := "minimal"
					if strings.Contains(tt.reqBody, `"tools":[{`) {
						effort = "high"
					}
					want = withThinking(t, tt.reqBody, effort)
				} else if want == "" {
					want = tt.reqBody
				}
				if !strings.Contains(want, `"max_`) {
					want = withMaxTokens(t, want, 32768)
				}
				if bodies[i] != want {
					t.Fatalf("upstream body[%d] = %q, want %q", i, bodies[i], want)
				}
			}

			if n := store.openHolds(); n != 0 {
				t.Fatalf("%d holds left open, want every hold released", n)
			}
			if last.Decision == "allowed" && (last.OutputLimit == nil || last.HoldEUR == nil) {
				t.Fatalf("allowed audit row lacks its output limit and hold: %+v", last)
			}
			if tt.wantAlias != "" && last.ModelAlias != tt.wantAlias {
				t.Fatalf("audited model = %q, want %q", last.ModelAlias, tt.wantAlias)
			}
			if tt.wantUpstreamHit > 0 && last.Decision == "allowed" {
				if last.ModelAlias == "" {
					t.Fatalf("allowed audit row missing model alias: %+v", last)
				}
			}
		})
	}
}

// factoryd blocks the task's keys at every reconcile, so a cached key can die between two
// calls on one run. On LiteLLM's "Key is blocked" the gateway drops the slot's key,
// mints a new one and retries the call once.
func TestBlockedKeyIsReMinted(t *testing.T) {
	const blockedBody = `{"error":{"message":"Authentication Error, Key is blocked. Update via ` + "`/key/unblock`" + ` if you are an admin.","code":"401"}}`
	var mu sync.Mutex
	hits := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		hits[auth]++
		n := hits[auth]
		mu.Unlock()
		// the first call succeeds on key 1; the reconcile that follows
		// blocks it, so the second attempt with it answers 401
		if auth == "sk-task-key-1" && n > 1 {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, blockedBody)
			return
		}
		w.Header().Set("x-litellm-response-cost", "0.1")
		io.WriteString(w, `{}`)
	}))
	defer up.Close()

	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
	minter := &fakeMinter{}
	s := taskServer(fakeAuth{id: gateway.Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}}, store, minter, up.URL)
	h := s.Routes("test")

	if rr := doChat(t, h, chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("first call = %d: %s", rr.Code, rr.Body)
	}
	if rr := doChat(t, h, chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("call after the block = %d: %s, want the gateway to re-mint and retry", rr.Code, rr.Body)
	}

	if calls := minter.mintCalls(); len(calls) != 2 {
		t.Fatalf("mint calls = %+v, want a second key after the block", calls)
	}
	mu.Lock()
	got := map[string]int{}
	for k, v := range hits {
		got[k] = v
	}
	mu.Unlock()
	if got["sk-task-key-1"] != 2 || got["sk-task-key-2"] != 1 {
		t.Fatalf("upstream hits = %v, want key 1 twice (the blocked answer) then the re-minted key 2 once", got)
	}
	if spent, ok := store.spentOf("42"); !ok || spent != 0.2 {
		t.Fatalf("spent = (%v, %v), want 0.2: the blocked answer booked nothing", spent, ok)
	}
	audits := store.auditRows()
	if len(audits) != 2 || audits[0].Decision != "allowed" || audits[1].Decision != "allowed" {
		t.Fatalf("audits = %+v, want two allowed rows", audits)
	}
}

// authByTask maps the X-Task header to a task identity with a fixed SA UID.
type authByTask struct{}

func (authByTask) Authenticate(r *http.Request) (gateway.Identity, error) {
	id := r.Header.Get("X-Task")
	return gateway.Identity{Subject: "system:serviceaccount:factory:task-" + id, Namespace: "factory", TaskID: id, SAUID: "uid-" + id}, nil
}

func ptr(f float64) *float64 { return &f }

// An agent calls only its session's alias (tasks.model_alias): another alias of its
// class is refused 403 naming both before any hold or upstream call, and its own goes
// through. A factoryd call keeps its purpose's alias.
func TestAgentCallsOnlyItsSessionAlias(t *testing.T) {
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.125"}})
	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
	s := taskServer(fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, store, &fakeMinter{}, stub.URL)
	rr := doChat(t, s.Routes("test"), chatBody("big"))
	_, bodies, _ := stub.seen()
	want := "model \"big\" is not the model \"small\" of the task's session (`tasks.model_alias`). A stronger model comes only by the climb"
	if a := store.auditRows(); rr.Code != http.StatusForbidden || len(a) != 1 || a[0].Decision != "refused_capability" || a[0].Reason != want ||
		len(store.reqs) != 0 || len(bodies) != 0 {
		t.Fatalf("big = %d %s, audit %+v, %d holds, %d upstream calls; want 403 refused_capability: %s", rr.Code, rr.Body.String(), a, len(store.reqs), len(bodies), want)
	}
	if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("small = %d %s, want 200 through LiteLLM", rr.Code, rr.Body.String())
	}
}

const sseBody = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
	"data: {\"choices\":[{\"index\":0,\"delta\":{}}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"cost\":0.125}}\n\n" +
	"data: [DONE]\n\n"

// A call holds against the day's and the month's caps and its own project's cap from the
// project's file, or none for a project without one, and the project cap's refusal reaches
// the caller as a 402 naming it.
func TestProjectCapAcrossTasks(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore(
		gateway.Task{Classes: coder, ModelAlias: "small", ID: "a", BudgetEUR: 5, Status: "running", Repository: "linkshort/linkshort"},
		gateway.Task{Classes: coder, ModelAlias: "small", ID: "c", BudgetEUR: 5, Status: "running", Repository: "notes/notes"},
	)
	pv := testPolicy(3, 20)
	pv.Projects = map[string]policy.ProjectConfig{
		"linkshort": {Repository: "linkshort/linkshort", Budget: &policy.ProjectBudget{MonthEUR: 1}},
		"notes":     {Repository: "notes/notes"},
	}
	store.setPolicy(pv)
	s := taskServer(authByTask{}, store, &fakeMinter{}, stub.URL)
	call := func(task string) *httptest.ResponseRecorder {
		stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.1"}})
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("small")))
		r.Header.Set("X-Task", task)
		rr := httptest.NewRecorder()
		s.Routes("test").ServeHTTP(rr, r)
		return rr
	}
	for _, task := range []string{"a", "c"} {
		if rr := call(task); rr.Code != http.StatusOK {
			t.Fatalf("%s's call = %d %s, want 200", task, rr.Code, rr.Body.String())
		}
	}
	if r := store.reqs[0]; r.TaskID != "a" || r.Project != "linkshort" || r.ProjectEUR != 1 || r.DayEUR != 20 || r.MonthEUR != 50 {
		t.Fatalf("a's hold request = %+v, want linkshort's cap 1 beside the day's 20 and the month's 50", r)
	}
	if r := store.reqs[1]; r.TaskID != "c" || r.Project != "notes" || !math.IsInf(r.ProjectEUR, 1) {
		t.Fatalf("c's hold request = %+v, want notes without a cap", r)
	}
	store.refuse = func(policy.HoldRequest) error {
		return &policy.Refusal{Decision: policy.RefusedProjectCap, Reason: "the project cap budget.month_eur in projects/linkshort.yaml is spent"}
	}
	if rr := call("a"); rr.Code != http.StatusPaymentRequired || rr.Header().Get(gateway.HeaderDecision) != policy.RefusedProjectCap ||
		!strings.Contains(rr.Body.String(), "projects/linkshort.yaml is spent") {
		t.Fatalf("a's call past the cap = %d %s %s, want 402 refused_project_cap naming projects/linkshort.yaml", rr.Code, rr.Header().Get(gateway.HeaderDecision), rr.Body.String())
	}
	if audits := store.auditRows(); audits[len(audits)-1].Decision != policy.RefusedProjectCap {
		t.Fatalf("the last audit = %+v, want refused_project_cap", audits[len(audits)-1])
	}
}

// withMaxTokens is body as the gateway forwards it when the caller set no
// output limit and the headroom allows limit tokens.
// withThinking is body with the depth the gateway sets on a small call and
// the allowed_openai_params that pass it.
func withThinking(t *testing.T, body, effort string) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	m["reasoning_effort"], _ = json.Marshal(effort)
	m["allowed_openai_params"] = json.RawMessage(`["reasoning_effort"]`)
	b, _ := json.Marshal(m)
	return string(b)
}

func withMaxTokens(t *testing.T, body string, limit int) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	m["max_tokens"] = json.RawMessage(fmt.Sprint(limit))
	b, _ := json.Marshal(m)
	return string(b)
}

// A key is minted for one run and policy version, limited to the classes'
// aliases; a new version mints a new key and blocks the old, a new UTC day
// keeps it: the key has no budget for the day to change.
func TestKeyRemintedOnPolicyVersion(t *testing.T) {
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.5"}})
	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	minter := &fakeMinter{}
	now := time.Date(2026, 9, 27, 23, 59, 0, 0, time.UTC)
	s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "u"}}, Store: store, Minter: minter, LiteLLMURL: stub.URL, Prices: testPrices,
		Now: func() time.Time { return now }})
	call := func() {
		t.Helper()
		if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
			t.Fatalf("status = %d %s", rr.Code, rr.Body.String())
		}
	}

	call()                         // version 1, 2026-09-27
	call()                         // cached
	now = now.Add(2 * time.Minute) // UTC midnight passed
	call()                         // cached
	next := testPolicy(2, 20)
	next.Document.Classes["coder"] = policy.Class{Models: []string{"small"}}
	store.setPolicy(next)
	now = now.Add(gateway.PolicyTTL)
	call() // version 2: only small

	want := []mintCall{
		{"42", "big,small", nil},
		{"42", "small", nil},
	}
	if calls := minter.mintCalls(); !reflect.DeepEqual(calls, want) {
		t.Fatalf("mints = %+v, want %+v", calls, want)
	}
	if blocked := minter.blockedKeys(); !reflect.DeepEqual(blocked, []string{"sk-task-key-1"}) {
		t.Fatalf("blocked = %v, want the superseded key", blocked)
	}
}

// Two concurrent calls, headroom for one: the first call's worst case is held before the
// provider runs and stays held while it runs, so the second is refused; the real cost is booked
// after. The store's lock that makes the take atomic is TestHoldsConcurrent's in policy.
func TestConcurrentCallsCannotShareTheLastHeadroom(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		w.Header().Set("x-litellm-response-cost", "0.1")
		w.Write([]byte(`{}`))
	}))
	defer up.Close()
	// 0.135 free: the first call holds 199e-6 + 32768 * 4e-6 = 0.131271,
	// leaving 0.003729, below 1024 output tokens
	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 0.135, Status: "running"})
	s := taskServer(fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "u"}}, store, &fakeMinter{}, up.URL)

	codes := make(chan int, 2)
	go func() { codes <- doChat(t, s.Routes("test"), chatBody("small")).Code }()
	<-started
	codes <- doChat(t, s.Routes("test"), chatBody("small")).Code
	close(release)
	got := []int{<-codes, <-codes}
	if got[0] != http.StatusPaymentRequired || got[1] != http.StatusOK {
		t.Fatalf("codes = %v, want the second call refused 402 while the first holds, then the first 200", got)
	}
	if spent, _ := store.spentOf("42"); spent != 0.1 {
		t.Fatalf("spent = %v, want the first call's 0.1", spent)
	}
	audits := store.auditRows()
	last := audits[len(audits)-1]
	if last.Decision != "allowed" || *last.OutputLimit != 32768 || math.Abs(*last.HoldEUR-0.131271) > 1e-12 {
		t.Fatalf("allowed audit = %+v, want output limit 32768 and hold 0.131271", last)
	}
}

const testFactorydToken = "factoryd-shared-token"

func doFactorydChat(t *testing.T, h http.Handler, token, task, purpose, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(gateway.HeaderFactoryTask, task)
	r.Header.Set(gateway.HeaderFactoryPurpose, purpose)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

func factoryPolicy() policy.Version {
	v := testPolicy(1, 20)
	v.Document.Classes["coder"] = policy.Class{Models: []string{"small", "big"},
		ReviewModel: "big", SupervisorModel: "supervisor", AuditModel: "big"}
	return v
}

// The factoryd token is no agent's: a sandbox's JWT never reaches the review alias, and a
// review or supervisor call neither retires nor shares the session's key. A project
// file's model_alias_target maps both keys' aliases, each call booked under its own alias.
func TestFactorydKeyIsNotTheSessionKey(t *testing.T) {
	tests := []struct {
		name   string
		target string
		want   []mintCall
	}{
		{"a project without model_alias_target", "", []mintCall{
			{"42", "big,small", nil},
			{"42", "big,premium,small,supervisor", nil},
		}},
		{"a project with model_alias_target", policy.AliasTargetScripted, []mintCall{
			{"42", "big,small", map[string]string{"big": "scripted", "small": "scripted"}},
			{"42", "big,premium,small,supervisor", map[string]string{"big": "scripted", "premium": "scripted", "small": "scripted", "supervisor": "scripted"}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(stubResp{status: 200, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}})
			pv := factoryPolicy()
			pv.Projects = map[string]policy.ProjectConfig{"code": {Repository: "sf/code", ModelAliasTarget: tt.target}}
			store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", Repository: "sf/code", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
			store.setPolicy(pv)
			minter := &fakeMinter{}
			s := gateway.NewServer(gateway.ServerOptions{
				Auth:  fakeAuth{id: gateway.Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
				Store: store, Minter: minter, LiteLLMURL: stub.URL, FactorydToken: testFactorydToken,
				Prices: fakePrices{"small": testPrice, "big": testPrice, "supervisor": testPrice},
			})
			h := s.Routes("test")
			if rr := doChat(t, h, chatBody("big")); rr.Code != http.StatusForbidden {
				t.Fatalf("agent call of the review alias = %d, want 403", rr.Code)
			}
			// the agent's credential with factoryd's headers is still the agent's call
			if rr := doFactorydChat(t, h, "the-agents-jwt", "42", "review", chatBody("big")); rr.Code != http.StatusForbidden {
				t.Fatalf("agent call with the factoryd headers = %d, want 403", rr.Code)
			}
			if rr := doChat(t, h, chatBody("small")); rr.Code != http.StatusOK {
				t.Fatalf("agent call = %d", rr.Code)
			}
			if rr := doFactorydChat(t, h, testFactorydToken, "42", "supervisor", chatBody("supervisor")); rr.Code != http.StatusOK {
				t.Fatalf("supervisor call = %d: %s", rr.Code, rr.Body)
			}
			if rr := doChat(t, h, chatBody("small")); rr.Code != http.StatusOK {
				t.Fatalf("agent call = %d", rr.Code)
			}
			if calls := minter.mintCalls(); !reflect.DeepEqual(calls, tt.want) {
				t.Fatalf("mints = %+v, want the session's key and factoryd's: %+v", calls, tt.want)
			}
			if b := minter.blockedKeys(); len(b) != 0 {
				t.Fatalf("blocked = %v, want none", b)
			}
			auths, _, _ := stub.seen()
			if !reflect.DeepEqual(auths, []string{"Bearer sk-task-key-1", "Bearer sk-task-key-2", "Bearer sk-task-key-1"}) {
				t.Fatalf("upstream auths = %v", auths)
			}
			var kinds, aliases []string
			for _, a := range store.auditRows() {
				kinds = append(kinds, a.Kind+" "+a.Decision)
				aliases = append(aliases, a.ModelAlias)
			}
			if !reflect.DeepEqual(kinds, []string{" refused_capability", " refused_capability", " allowed", "supervisor allowed", " allowed"}) {
				t.Fatalf("audit kinds = %q", kinds)
			}
			if !reflect.DeepEqual(aliases, []string{"big", "big", "small", "supervisor", "small"}) {
				t.Fatalf("audit model aliases = %q, want the alias each call asked for", aliases)
			}
			if ledger := store.ledger; !reflect.DeepEqual(ledger, []ledgerRow{{"42", "small", 0.01, "model"}, {"42", "supervisor/supervisor", 0.01, "model"}, {"42", "small", 0.01, "model"}}) {
				t.Fatalf("ledger = %+v, want each call under the alias it asked for", ledger)
			}
		})
	}
}

// A caller that disconnects mid-call is not an upstream fault: the gateway
// must answer 499 (not 502) — so an alert on 5xx never counts a client's
// own cancellation — and price the call from LiteLLM's spend log, whose
// rows carry the hold id the gateway tags its upstream calls with
// (debug-gateway-5xx.md).

type fakeSpend struct {
	mu      sync.Mutex
	cost    float64
	foundAt int // the Nth read finds the row; 0: never
	err     error
	holds   []int64
}

func (f *fakeSpend) CallSpend(_ context.Context, _ string, holdID int64, _ time.Time) (float64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds = append(f.holds, holdID)
	if f.err != nil {
		return 0, false, f.err
	}
	return f.cost, f.foundAt > 0 && len(f.holds) >= f.foundAt, nil
}

// canceledCall sends a call whose caller leaves while the provider works
// on it, settled through spend; a nil spend is a server with no spend log
// at all. settleWait is the server's SettleWait (0: the 45s default);
// stream sends it as a stream whose first chunk arrived. It returns the
// store, the answer and the metadata header the upstream saw.
func canceledCall(t *testing.T, spend gateway.SpendLog, settleWait time.Duration, stream bool) (*memStore, *httptest.ResponseRecorder, string) {
	t.Helper()
	started := make(chan struct{})
	var tag atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) // #nosec G104 -- a real upstream reads the body too; net/http only notices a dropped connection once it does
		tag.Store(r.Header.Get("X-Litellm-Spend-Logs-Metadata"))
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")
			w.(http.Flusher).Flush()
		}
		close(started)
		<-r.Context().Done() // the gateway drops the connection once its caller cancels
	}))
	t.Cleanup(up.Close)
	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	s := gateway.NewServer(gateway.ServerOptions{
		Auth:       fakeAuth{id: gateway.Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
		Store:      store,
		Minter:     &fakeMinter{},
		LiteLLMURL: up.URL,
		Prices:     testPrices,
		Spend:      spend,
		SettleWait: settleWait, SettleEvery: time.Millisecond,
	})
	body := chatBody("small")
	if stream {
		body = strings.Replace(body, `"model"`, `"stream":true,"model"`, 1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer forged-but-fakeAuth-ignores")
	rr := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		s.Routes("test").ServeHTTP(rr, r)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the fake litellm never received the call")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler never returned after the client cancelled")
	}
	got, _ := tag.Load().(string)
	return store, rr, got
}

// LiteLLM wrote a row for the cancelled call, a little late: the call is
// booked at that spend, not at its hold, and the upstream saw the hold id.
func TestCanceledCallIsPricedFromTheSpendLog(t *testing.T) {
	for name, stream := range map[string]bool{"before any answer": false, "mid-stream": true} {
		t.Run(name, func(t *testing.T) {
			spend := &fakeSpend{cost: 0.05, foundAt: 3}
			store, rr, tag := canceledCall(t, spend, 200*time.Millisecond, stream)
			if rr.Code != 499 && !stream {
				t.Fatalf("status = %d, want 499", rr.Code)
			}
			if got, ok := store.spentOf("42"); !ok || got != 2.05 {
				t.Fatalf("spent = (%v, %v), want (2.05, true)", got, ok)
			}
			if len(spend.holds) != 3 || tag != fmt.Sprintf(`{"hold_id":%d}`, spend.holds[0]) {
				t.Fatalf("reads %v, upstream tag %q; want 3 reads of the tagged hold", spend.holds, tag)
			}
			audits := store.auditRows()
			last := audits[len(audits)-1]
			if last.Decision != "client_canceled" || last.Reason != "caller left; priced from LiteLLM's spend log: 0.05 EUR" {
				t.Fatalf("audit = %+v", last)
			}
			if n := store.openHolds(); n != 0 {
				t.Fatalf("%d holds left open", n)
			}
		})
	}
}

// An upstream that ends before its answer does (a LiteLLM pod that stops
// mid-call) must not reach the client as a finished answer: the gateway
// aborts the client's connection after the bytes it passed, so the client
// reads an error, and books the call as cut at what LiteLLM logged for it
// (or the cost the answer's header named), not at its hold.
func TestCutUpstreamAbortsTheClientAndBooksWhatWasUsed(t *testing.T) {
	const chunk = "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n"
	for name, tt := range map[string]struct {
		stream     bool
		upstream   func(w http.ResponseWriter)
		spend      *fakeSpend
		wantBody   string
		wantReason string
		wantSpent  float64
	}{
		"a stream whose connection drops": {
			stream: true,
			upstream: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, chunk)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			},
			spend:      &fakeSpend{cost: 0.07, foundAt: 1},
			wantBody:   chunk,
			wantReason: "upstream stream cut: unexpected EOF; priced from LiteLLM's spend log: 0.07 EUR",
			wantSpent:  2.07,
		},
		"a stream that ends before [DONE]": {
			stream: true,
			upstream: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, chunk)
			},
			spend:      &fakeSpend{},
			wantBody:   chunk,
			wantReason: "upstream stream cut before [DONE]; no spend record for the call: booked 0 EUR",
			wantSpent:  2,
		},
		"an answer cut short of its length": {
			upstream: func(w http.ResponseWriter) {
				w.Header().Set("Content-Length", "100")
				w.Header().Set("x-litellm-response-cost", "0.04")
				io.WriteString(w, `{"choices":[`)
			},
			spend:      &fakeSpend{},
			wantBody:   `{"choices":[`,
			wantReason: "upstream stream cut: unexpected EOF",
			wantSpent:  2.04,
		},
	} {
		t.Run(name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.ReadAll(r.Body) // #nosec G104 -- the stub reads the call as LiteLLM does
				tt.upstream(w)
			}))
			t.Cleanup(up.Close)
			store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
			gw := httptest.NewServer(gateway.NewServer(gateway.ServerOptions{
				Auth:  fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}},
				Store: store, Minter: &fakeMinter{}, LiteLLMURL: up.URL, Prices: testPrices,
				Spend: tt.spend, SettleWait: 50 * time.Millisecond, SettleEvery: time.Millisecond,
			}).Routes("test"))
			t.Cleanup(gw.Close)
			body := chatBody("small")
			if tt.stream {
				body = strings.Replace(body, `"model"`, `"stream":true,"model"`, 1)
			}
			res, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusOK || string(got) != tt.wantBody || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("client read %d %q, %v; want 200 %q, then unexpected EOF", res.StatusCode, got, err, tt.wantBody)
			}
			audits := store.auditRows()
			if last := audits[len(audits)-1]; last.Decision != "upstream_stream_cut" || last.Reason != tt.wantReason {
				t.Fatalf("audit = %q %q; want upstream_stream_cut %q", last.Decision, last.Reason, tt.wantReason)
			}
			if task, _, _ := store.Task(context.Background(), "42"); task.SpentEUR != tt.wantSpent || store.openHolds() != 0 {
				t.Fatalf("spent %v, %d holds open; want %v, none", task.SpentEUR, store.openHolds(), tt.wantSpent)
			}
		})
	}
}

// brokenClient is a client connection that breaks at its first byte while the request's context stands, as
// a caller that went away looks before the server notices it.
type brokenClient struct{ header http.Header }

func (b *brokenClient) Header() http.Header       { return b.header }
func (b *brokenClient) WriteHeader(int)           {}
func (b *brokenClient) Write([]byte) (int, error) { return 0, errors.New("write: broken pipe") }

// A caller whose connection breaks is a caller that left, not a cut upstream: the call is audited
// client_canceled and booked at what LiteLLM logged, 2 + 0.07 = 2.07 EUR, and the handler ends without
// aborting a connection that is gone.
func TestABrokenClientIsACallerThatLeft(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) // #nosec G104 -- the stub reads the call as LiteLLM does
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(up.Close)
	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	h := gateway.NewServer(gateway.ServerOptions{
		Auth:  fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}},
		Store: store, Minter: &fakeMinter{}, LiteLLMURL: up.URL, Prices: testPrices,
		Spend: &fakeSpend{cost: 0.07, foundAt: 1}, SettleWait: 50 * time.Millisecond, SettleEvery: time.Millisecond,
	}).Routes("test")
	body := strings.Replace(chatBody("small"), `"model"`, `"stream":true,"model"`, 1)
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("the handler panicked with %v on a client that is gone", p)
			}
		}()
		h.ServeHTTP(&brokenClient{header: http.Header{}}, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	}()
	audits := store.auditRows()
	if last := audits[len(audits)-1]; last.Decision != "client_canceled" || last.Reason != "caller left; priced from LiteLLM's spend log: 0.07 EUR" {
		t.Fatalf("audit = %q %q; want client_canceled, priced from the spend log", last.Decision, last.Reason)
	}
	if task, _, _ := store.Task(context.Background(), "42"); task.SpentEUR != 2.07 || store.openHolds() != 0 {
		t.Fatalf("spent %v, %d holds open; want 2.07, none", task.SpentEUR, store.openHolds())
	}
}

// A provider's 5xx without a price may be asked again, but for the 504: the
// provider may have run that call past LiteLLM's wait.
func TestAnUnpricedErrorOfTheProviderIsMarkedButForItsTimeout(t *testing.T) {
	for code, want := range map[int]string{http.StatusInternalServerError: "1", http.StatusBadGateway: "1", http.StatusServiceUnavailable: "1", http.StatusGatewayTimeout: ""} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "{}", code) }))
		store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
		rr := doChat(t, taskServer(fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, store, &fakeMinter{}, up.URL).Routes("test"), chatBody("small"))
		up.Close()
		if got := rr.Header().Get(gateway.HeaderUnsent); rr.Code != code || got != want {
			t.Errorf("a %d is answered as %d with %s = %q, want %q", code, rr.Code, gateway.HeaderUnsent, got, want)
		}
	}
}

// A LiteLLM that refuses the connection ran nothing, so the call books 0.
// One that took the request and answered nothing may have run it: the hold
// is booked, 199 input tokens at 1e-6 and 32768 output tokens at 4e-6, and
// the request goes no second time. The answer says which of the two it was.
func TestACallThatNeverReachedLiteLLMBooksNothing(t *testing.T) {
	var asked atomic.Int32
	aborts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked.Add(1)
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(aborts.Close)
	closed := httptest.NewServer(nil)
	closed.Close()
	for name, tc := range map[string]struct {
		url       string
		wantSpent float64
		unsent    string
		asked     int32
	}{
		"refused":        {closed.URL, 2, "1", 0},
		"sent, then cut": {aborts.URL, 2.131271, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			asked.Store(0)
			store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
			s := taskServer(fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, store, &fakeMinter{}, tc.url)
			rr := doChat(t, s.Routes("test"), chatBody("small"))
			if got := rr.Header().Get(gateway.HeaderUnsent); got != tc.unsent || asked.Load() != tc.asked {
				t.Fatalf("%s = %q after %d requests to LiteLLM, want %q after %d", gateway.HeaderUnsent, got, asked.Load(), tc.unsent, tc.asked)
			}
			audits := store.auditRows()
			if rr.Code != http.StatusBadGateway || audits[len(audits)-1].Decision != "error_upstream" {
				t.Fatalf("answered %d %s, audited %q, want 502 error_upstream", rr.Code, rr.Body, audits[len(audits)-1].Decision)
			}
			if task, _, _ := store.Task(context.Background(), "42"); task.SpentEUR != tc.wantSpent || store.openHolds() != 0 {
				t.Fatalf("spent %v, %d holds open; want %v, none", task.SpentEUR, store.openHolds(), tc.wantSpent)
			}
		})
	}
}

// LiteLLM restarts: its port refuses while the call reads the price, mints
// its key and asks the model, and comes back 100 ms later. The caller sees
// one answer, the model one request, and the ledger the answer's cost.
func TestAModelCallWaitsOutARestartOfLiteLLM(t *testing.T) {
	for _, warm := range []bool{false, true} {
		t.Run(fmt.Sprintf("key cached %v", warm), func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := ln.Addr().String()
			var asked atomic.Int32
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/model/info":
					io.WriteString(w, `{"data":[{"model_name":"small","model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6}}]}`)
				case "/key/generate":
					io.WriteString(w, `{"key":"sk-1"}`)
				default:
					asked.Add(1)
					w.Header().Set("x-litellm-response-cost", "0.1")
					io.WriteString(w, `{"choices":[]}`)
				}
			})
			up := &http.Server{Handler: handler}
			// a kept connection that the stop closes can be taken by the next call
			// before the client sees the close: that call is sent, and no wait
			// covers it
			up.SetKeepAlivesEnabled(false)
			go up.Serve(ln)
			store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
			lite := &gateway.LiteLLM{BaseURL: "http://" + addr, MasterKey: "mk"}
			h := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, Store: store, Minter: lite,
				Prices: &policy.PriceBook{BaseURL: lite.BaseURL, MasterKey: "mk"}, LiteLLMURL: lite.BaseURL,
				UnreachedWait: 10 * time.Second, UnreachedEvery: 10 * time.Millisecond}).Routes("test")
			wantAsked, wantSpent := int32(1), 2.1
			if warm {
				if rr := doChat(t, h, chatBody("small")); rr.Code != http.StatusOK {
					t.Fatalf("the call before the restart answered %d %s", rr.Code, rr.Body)
				}
				wantAsked, wantSpent = 2, 2.2
			}
			up.Close()
			back := &http.Server{Handler: handler}
			defer back.Close()
			time.AfterFunc(100*time.Millisecond, func() {
				ln, err := net.Listen("tcp", addr)
				if err != nil {
					t.Error(err)
					return
				}
				back.Serve(ln)
			})
			rr := doChat(t, h, chatBody("small"))
			if rr.Code != http.StatusOK || rr.Body.String() != `{"choices":[]}` || asked.Load() != wantAsked {
				t.Fatalf("answered %d %s after %d model requests, want the model's one answer", rr.Code, rr.Body, asked.Load())
			}
			if task, _, _ := store.Task(context.Background(), "42"); math.Abs(task.SpentEUR-wantSpent) > 1e-9 || store.openHolds() != 0 {
				t.Fatalf("spent %v, %d holds open; want %v, none", task.SpentEUR, store.openHolds(), wantSpent)
			}
		})
	}
}

// awayStore is a database that is away for the first n calls of each kind.
type awayStore struct {
	*memStore
	mu   sync.Mutex
	left map[string]int
}

func (s *awayStore) away(call string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.left[call] == 0 {
		return nil
	}
	s.left[call]--
	return &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
}

func (s *awayStore) CurrentPolicy(ctx context.Context) (policy.Version, bool, error) {
	if err := s.away("policy"); err != nil {
		return policy.Version{}, false, err
	}
	return s.memStore.CurrentPolicy(ctx)
}

func (s *awayStore) Task(ctx context.Context, id string) (gateway.Task, bool, error) {
	if err := s.away("task"); err != nil {
		return gateway.Task{}, false, err
	}
	return s.memStore.Task(ctx, id)
}

// TakeHold's failed tries stored their hold: only the commit's answer is
// lost.
func (s *awayStore) TakeHold(ctx context.Context, r policy.HoldRequest, at time.Time) (policy.Hold, error) {
	h, err := s.memStore.TakeHold(ctx, r, at)
	if lost := s.away("hold"); err == nil && lost != nil {
		return h, lost
	}
	return h, err
}

func (s *awayStore) ReleaseHold(ctx context.Context, h policy.Hold, cost *float64, u policy.Usage) (policy.Booking, error) {
	if err := s.away("release"); err != nil {
		return policy.Booking{}, err
	}
	return s.memStore.ReleaseHold(ctx, h, cost, u)
}

// Postgres moves to another node under a model call. The call waits before
// LiteLLM sees it, the hold of the unanswered commit goes at 0 EUR, and the
// release after the answer books the answer's cost in the background: 2 +
// 0.1 = 2.1 EUR and no hold left.
func TestAModelCallWaitsOutASwitchoverOfTheDatabase(t *testing.T) {
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: http.StatusOK, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.1"}})
	mem := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	store := &awayStore{memStore: mem, left: map[string]int{"policy": 2, "task": 2, "hold": 1, "release": 2}}
	s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, Store: store, Minter: &fakeMinter{},
		LiteLLMURL: stub.URL, Prices: testPrices, UnreachedWait: 10 * time.Second, UnreachedEvery: time.Millisecond})
	rr := doChat(t, s.Routes("test"), chatBody("small"))
	if _, bodies, _ := stub.seen(); rr.Code != http.StatusOK || rr.Body.String() != `{"choices":[]}` || len(bodies) != 1 {
		t.Fatalf("answered %d %s after %d model requests, want the model's one answer", rr.Code, rr.Body, len(bodies))
	}
	for end := time.Now().Add(10 * time.Second); mem.openHolds() > 0 || len(mem.auditRows()) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d holds open and %d audit rows 10 s after the answer", mem.openHolds(), len(mem.auditRows()))
		}
	}
	if task, _, _ := mem.Task(context.Background(), "42"); task.SpentEUR != 2.1 {
		t.Fatalf("spent %v, want 2.1", task.SpentEUR)
	}
}

// A call's hold takes all of a card's 0.05 EUR, and the answer to its commit
// is lost. The next try finds the headroom free again: the call runs and
// books its 0.01 EUR.
func TestALostCommitCostsNoHeadroom(t *testing.T) {
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: http.StatusOK, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}})
	mem := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 0.05, Status: "running"})
	store := &awayStore{memStore: mem, left: map[string]int{"hold": 1, "release": 1}}
	s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, Store: store, Minter: &fakeMinter{},
		LiteLLMURL: stub.URL, Prices: testPrices, UnreachedWait: 10 * time.Second, UnreachedEvery: time.Millisecond})
	if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("answered %d %s, want the model's answer", rr.Code, rr.Body)
	}
	if task, _, _ := mem.Task(context.Background(), "42"); !near6(task.SpentEUR, 0.01) || mem.openHolds() != 0 {
		t.Fatalf("spent %v, %d holds open; want 0.01, none", task.SpentEUR, mem.openHolds())
	}
}

// An option the price book leaves out of its rates is refused before LiteLLM sees it: it
// would bill what the hold never priced.
func TestUnbilledOptionsAreRefused(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
	s := taskServer(fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "u"}}, store, &fakeMinter{}, stub.URL)
	body := `{"model":"small","messages":[{"role":"user","content":"hi"}],"service_tier":"priority","prompt_cache_retention":"24h","web_search_options":{}}`
	rr := doChat(t, s.Routes("test"), body)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), `fields [\"prompt_cache_retention\" \"service_tier\" \"web_search_options\"] are not accepted`) {
		t.Fatalf("status = %d %s, want 400 naming the three fields", rr.Code, rr.Body)
	}
	if _, bodies, _ := stub.seen(); len(bodies) != 0 {
		t.Fatalf("LiteLLM received %q, want nothing", bodies)
	}
}

// A premium call under its cap goes to premium. Past it the gateway serves it on big,
// and the forwarded body, the ledger ref and the audit row name big with the reason.
// With no cap, premium is an alias like any other.
func TestPremiumCapServesOnBig(t *testing.T) {
	for name, tc := range map[string]struct {
		capEUR                float64
		wantModel, wantLedger string
		wantReason            string
	}{
		"under the cap": {capEUR: 50, wantModel: policy.Premium, wantLedger: "operator/premium"},
		"past the cap": {capEUR: 0.001, wantModel: policy.Big, wantLedger: "operator/big",
			wantReason: "the premium cap is spent; served on big"},
		"no cap": {wantModel: policy.Premium, wantLedger: "operator/premium"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(stubResp{status: 200, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.0001"}})
			task := gateway.Task{Classes: []string{policy.ClassChat}, ID: "t-chat-x-2026-10", BudgetEUR: 5, Status: "running"}
			store := newMemStore(task)
			pol := factoryPolicy()
			pol.Document.Chat = &policy.ChatConfig{Model: policy.Premium}
			pol.Document.Budget.PremiumMonthEUR = tc.capEUR
			pol.Document.Prices.MaxOutputTokens[policy.Premium] = 32768
			store.setPolicy(pol)
			if tc.wantModel == policy.Big {
				store.refuse = func(r policy.HoldRequest) error {
					if r.PremiumEUR > 0 {
						return &policy.Refusal{Decision: policy.RefusedPremiumCap, Reason: "the premium cap is spent"}
					}
					return nil
				}
			}
			s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: &fakeMinter{},
				LiteLLMURL: stub.URL, Prices: fakePrices{"big": testPrice, "small": testPrice, "premium": testPrice}, FactorydToken: testFactorydToken})
			rr := doFactorydChat(t, s.Routes("test"), testFactorydToken, task.ID, policy.PurposeOperator, chatBody(policy.Premium))
			if rr.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rr.Code, rr.Body)
			}
			if r := store.reqs[0]; r.PremiumEUR != tc.capEUR {
				t.Errorf("the first hold request's premium cap = %v, want %v", r.PremiumEUR, tc.capEUR)
			}
			if len(stub.bodies) != 1 || !strings.Contains(stub.bodies[0], `"model":"`+tc.wantModel+`"`) {
				t.Errorf("forwarded %q, want model %s", stub.bodies, tc.wantModel)
			}
			if len(store.ledger) != 1 || store.ledger[0].ref != tc.wantLedger {
				t.Errorf("ledger = %+v, want one row under %s", store.ledger, tc.wantLedger)
			}
			audits := store.auditRows()
			last := audits[len(audits)-1]
			if last.ModelAlias != tc.wantModel || !strings.HasSuffix(last.Reason, tc.wantReason) || tc.wantReason == "" && last.Reason != "" {
				t.Errorf("audit row alias %q reason %q, want %q ending %q", last.ModelAlias, last.Reason, tc.wantModel, tc.wantReason)
			}
		})
	}
}

// The image builders the vision tests sniff dimensions from: a PNG's
// IHDR, a JPEG's SOF, a WebP's VP8, VP8L and VP8X, a GIF's logical
// screen — the header each format carries before its pixel data.
func pngHeader(w, h int) []byte {
	b := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	b = binary.BigEndian.AppendUint32(b, uint32(w))
	b = binary.BigEndian.AppendUint32(b, uint32(h))
	return append(b, 0x08, 0x06, 0, 0, 0)
}

func imageDataURL(t *testing.T, data []byte) string {
	t.Helper()
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
}

// Only the vision purpose carries an image, one per call, as a data URL of a format whose
// header sizes it. The hold prices the image's tokens beside the text and leaves its
// payload out of the request's bytes.
func TestOneImageRidesAVisionCall(t *testing.T) {
	data := append(pngHeader(1, 1), make([]byte, 64<<10)...)
	png := imageDataURL(t, data)
	part := func(url string) string {
		return `[{"role":"user","content":[{"type":"text","text":"see"},{"type":"image_url","image_url":{"url":"` + url + `"}}]}]`
	}
	for name, tc := range map[string]struct {
		purpose string
		msgs    string
		refused string
	}{
		"vision carries one image":          {purpose: policy.PurposeVision, msgs: part(png)},
		"another purpose refuses the image": {purpose: policy.PurposeOperator, msgs: part(png), refused: "only text parts are accepted"},
		"a second image refuses":            {purpose: policy.PurposeVision, msgs: `[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + png + `"}},{"type":"image_url","image_url":{"url":"` + png + `"}}]}]`, refused: "one image rides a call"},
		"a fetched URL refuses":             {purpose: policy.PurposeVision, msgs: part("https://pics.example/i.png"), refused: "data URL of PNG, JPEG, WebP or GIF"},
		"an unaccepted type refuses":        {purpose: policy.PurposeVision, msgs: part("data:image/svg+xml;base64,PHN2Zy8="), refused: "data URL of PNG, JPEG, WebP or GIF"},
		"an unsizable header refuses":       {purpose: policy.PurposeVision, msgs: part(imageDataURL(t, []byte("not a png at all"))), refused: "cannot size the image"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}})
			store := newMemStore(gateway.Task{Classes: []string{"chat"}, ModelAlias: "operator", ID: "42", BudgetEUR: 2, Status: "running"})
			store.setPolicy(factoryPolicy())
			s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: &fakeMinter{},
				LiteLLMURL: stub.URL, FactorydToken: testFactorydToken, Prices: fakePrices{"big": testPrice, "small": testPrice, "vision": testPrice}})
			body := `{"model":"vision","messages":` + tc.msgs + `}`
			rr := doFactorydChat(t, s.Routes("test"), testFactorydToken, "42", tc.purpose, body)
			if tc.refused != "" {
				if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), tc.refused) {
					t.Fatalf("call = %d %s, want 400 naming %q", rr.Code, rr.Body, tc.refused)
				}
				return
			}
			if rr.Code != http.StatusOK {
				t.Fatalf("call = %d %s", rr.Code, rr.Body)
			}
			if r := store.reqs[0]; r.ImageTokens != 256 || r.Bytes > 1<<10 {
				t.Fatalf("hold request = %d bytes, %d image tokens; want 256 image tokens and the 64 KiB payload out of the bytes", r.Bytes, r.ImageTokens)
			}
		})
	}
}

// A session's call holds the gate reserve out of its card's headroom, and factoryd's
// call keeps the full headroom. With 0.40 EUR free and a 0.40 EUR reserve the worker's
// call is refused 402 refused_budget with the card's spent and the reserve. factoryd's is served.
func TestASessionsCallHoldsTheGateReserveOut(t *testing.T) {
	stub := newStubUpstream(t)
	call := func(id gateway.Identity) (*httptest.ResponseRecorder, *memStore) {
		stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}})
		store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "a", BudgetEUR: 5, SpentEUR: 4.6, Status: "running", Repository: "sf/code"})
		s := taskServer(fakeAuth{id: id}, store, &fakeMinter{}, stub.URL)
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("small")))
		rr := httptest.NewRecorder()
		s.Routes("test").ServeHTTP(rr, r)
		return rr, store
	}
	rr, store := call(gateway.Identity{TaskID: "a", SAUID: "u", Session: "s-1"})
	if rr.Code != http.StatusPaymentRequired || rr.Header().Get(gateway.HeaderDecision) != policy.RefusedBudget ||
		!strings.Contains(rr.Body.String(), "the card spent 4.60 EUR, and 0.40 EUR is held for the review and the audit") {
		t.Fatalf("session call = %d %s %s, want 402 refused_budget naming the spent and held EUR", rr.Code, rr.Header().Get(gateway.HeaderDecision), rr.Body.String())
	}
	if len(store.reqs) != 1 || store.reqs[0].ReserveEUR != policy.DefaultGateReserveEUR {
		t.Fatalf("session hold requests = %+v, want ReserveEUR %v", store.reqs, policy.DefaultGateReserveEUR)
	}
	rr, store = call(gateway.Identity{TaskID: "a", SAUID: "u"})
	if rr.Code != http.StatusOK || len(store.reqs) != 1 || store.reqs[0].ReserveEUR != 0 {
		t.Fatalf("factoryd call = %d %s with requests %+v, want 200 and no reserve", rr.Code, rr.Body.String(), store.reqs)
	}
}

// providerLimitPolicy is testPolicy with the provider-limit section: zai
// reads Asia/Singapore, utc reads nothing but the default set, and custom
// replaces the default set with its own wording.
func providerLimitPolicy() policy.Version {
	pv := testPolicy(1, 20)
	pv.Document.ProviderLimits = map[string]policy.ProviderLimit{
		"zai":    {TZ: "Asia/Singapore"},
		"utc":    {},
		"custom": {TZ: "UTC", Patterns: []string{`(?i)next window opens (\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})`}},
	}
	pv.Document.Classes["big"] = policy.Class{Models: []string{"big"}, Provider: "zai"}
	pv.Document.Classes["utc-class"] = policy.Class{Models: []string{"big"}, Provider: "utc"}
	pv.Document.Classes["custom-class"] = policy.Class{Models: []string{"big"}, Provider: "custom"}
	return pv
}

// The class hold arms on the first dated refusal, and each later work call in the freeze
// is answered locally with the same refusal and no upstream request. A call after the
// lapse probes once and re-arms, and class_frozen and class_resumed rows land.
func TestProviderLimitHoldLocalRefusal(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore()
	task := gateway.Task{Classes: []string{"big"}, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running", ModelAlias: "big", Repository: "sf/code"}
	store.tasks[task.ID] = task
	pv := providerLimitPolicy()
	store.setPolicy(pv)
	base := time.Date(2026, 11, 14, 16, 0, 0, 0, time.UTC)
	now := base
	s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
		Store: store, Minter: &fakeMinter{}, LiteLLMURL: stub.URL, Prices: testPrices, Now: func() time.Time { return now }})
	h := s.Routes("test")

	// the first call reaches the upstream and arms the hold: zai's
	// Singapore reset 2026-11-15 01:04:50 reads 2026-11-14T17:04:50Z,
	// answered with its minute's margin
	first := `{"error":{"message":"Usage limit reached for 5 hour. Your limit will reset at 2026-11-15 01:04:50","type":"rate_limit_error","param":null,"code":"429"}}`
	stub.setResp(stubResp{status: http.StatusTooManyRequests, body: first})
	if rr := doChat(t, h, chatBody("big")); rr.Header().Get(gateway.HeaderDecision) != gateway.RefusedProviderLimit {
		t.Fatalf("the arming call = %d %q: %s, want a refused_provider_limit", rr.Code, rr.Header().Get(gateway.HeaderDecision), rr.Body.String())
	}
	wantReset := "2026-11-14T17:05:50Z"
	if hits := len(stub.auths); hits != 1 {
		t.Fatalf("upstream hits after the arming call = %d, want 1", hits)
	}

	// a second call inside the freeze is answered locally: the same
	// until, no upstream request on the wire
	now = base.Add(time.Minute)
	rr := doChat(t, h, chatBody("big"))
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get(gateway.HeaderDecision) != gateway.RefusedProviderLimit {
		t.Fatalf("the held call = %d %q: %s, want a local 429 refused_provider_limit", rr.Code, rr.Header().Get(gateway.HeaderDecision), rr.Body.String())
	}
	var body struct {
		Error struct{ Message string }
		Class string
		Reset string
		Words string
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("the held call's body %s: %v", rr.Body.String(), err)
	}
	if body.Class != "big" || body.Reset != wantReset || body.Error.Message != body.Words || !strings.Contains(body.Words, "reset at 2026-11-15 01:04:50") {
		t.Fatalf("the held call's body = {class %q reset %q words %q}, want class big reset %s and the provider's words", body.Class, body.Reset, body.Words, wantReset)
	}
	if hits := len(stub.auths); hits != 1 {
		t.Fatalf("upstream hits after the held call = %d, want 1: the freeze answers locally", hits)
	}
	if rows := store.auditRows(); len(rows) != 2 || rows[1].Decision != gateway.RefusedProviderLimit || !strings.Contains(rows[1].Reason, "provider limit hold for class big") {
		t.Fatalf("audit rows %+v, want a local refused_provider_limit row on the held call", rows)
	}

	// a call after the lapse (now past until: the arm plus provider_recheck,
	// 15 minutes here) probes the upstream exactly once; the stub serves a
	// new dated refusal and the hold re-arms at the new reset
	now = base.Add(16 * time.Minute)
	renewed := `{"error":{"message":"Usage limit reached for 5 hour. Your limit will reset at 2026-11-15 05:04:50","type":"rate_limit_error","param":null,"code":"429"}}`
	stub.setResp(stubResp{status: http.StatusTooManyRequests, body: renewed})
	rr = doChat(t, h, chatBody("big"))
	if rr.Header().Get(gateway.HeaderDecision) != gateway.RefusedProviderLimit {
		t.Fatalf("the post-lapse call = %d %q: %s, want refused_provider_limit", rr.Code, rr.Header().Get(gateway.HeaderDecision), rr.Body.String())
	}
	if hits := len(stub.auths); hits != 2 {
		t.Fatalf("upstream hits after the post-lapse call = %d, want 2: one probe", hits)
	}
	if !strings.Contains(rr.Body.String(), "2026-11-14T21:05:50Z") {
		t.Fatalf("the post-lapse call's body %s, want the new reset 2026-11-14T21:05:50Z", rr.Body.String())
	}

	// and the freeze is back: a further call is answered locally again
	now = base.Add(17 * time.Minute)
	if rr := doChat(t, h, chatBody("big")); !strings.Contains(rr.Body.String(), "2026-11-14T21:05:50Z") {
		t.Fatalf("the re-frozen call's body %s, want the re-armed reset", rr.Body.String())
	}
	if hits := len(stub.auths); hits != 2 {
		t.Fatalf("upstream hits after the re-frozen call = %d, want 2", hits)
	}

	// both events land with class, reset and words: frozen on the arm,
	// resumed on the lapse, frozen again on the re-arm
	events := store.eventRows()
	if len(events) != 3 {
		t.Fatalf("events = %+v, want frozen, resumed, frozen", events)
	}
	kinds := []string{"class_frozen", "class_resumed", "class_frozen"}
	resets := []string{wantReset, wantReset, "2026-11-14T21:05:50Z"}
	for i, e := range events {
		if e.Kind != kinds[i] || e.TaskID != "42" || e.Repository != "sf/code" {
			t.Fatalf("event %d = %+v, want kind %s on task 42 (sf/code)", i, e, kinds[i])
		}
		if e.Detail["class"] != "big" || e.Detail["reset"] != resets[i] {
			t.Fatalf("event %d detail = %+v, want class big and reset %s", i, e.Detail, resets[i])
		}
		if w, _ := e.Detail["words"].(string); !strings.Contains(w, "reset at") {
			t.Fatalf("event %d detail = %+v, want the provider's words", i, e.Detail)
		}
	}
}

// A factoryd call that names a case and a card holds under them, so its
// ledger row carries them; a sandbox's call that names them holds under
// none, and a card the call's own task is no other card.
func TestAFactorydCallHoldsUnderTheCaseAndTheCardItNames(t *testing.T) {
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: 200, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}})
	store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", Repository: "sf/code", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	store.setPolicy(factoryPolicy())
	s := gateway.NewServer(gateway.ServerOptions{
		Auth:  fakeAuth{id: gateway.Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
		Store: store, Minter: &fakeMinter{}, LiteLLMURL: stub.URL, FactorydToken: testFactorydToken,
		Prices: fakePrices{"small": testPrice, "big": testPrice},
	})
	h := s.Routes("test")
	call := func(token, purpose, model, card string) {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody(model)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set(gateway.HeaderFactoryTask, "42")
		r.Header.Set(gateway.HeaderFactoryPurpose, purpose)
		r.Header.Set(gateway.HeaderFactoryCase, "13310")
		r.Header.Set(gateway.HeaderFactoryFor, card)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		if rr.Code != http.StatusOK {
			t.Fatalf("the %s call = %d: %s", cmp.Or(purpose, "sandbox's"), rr.Code, rr.Body)
		}
	}
	call(testFactorydToken, policy.PurposeCheckin, "big", "t-card")
	call("the-agents-jwt", "", "small", "t-card")
	call(testFactorydToken, policy.PurposeCheckin, "big", "42")
	var got []string
	for _, r := range store.reqs {
		got = append(got, fmt.Sprintf("%d %q", r.CaseID, r.Card))
	}
	if want := []string{`13310 "t-card"`, `0 ""`, `13310 ""`}; !slices.Equal(got, want) {
		t.Fatalf("the holds = %q, want %q: the check-in's case and card, none of the sandbox's, no card of the call's own task", got, want)
	}
}

// A price that LiteLLM did not answer for may come once it is back; a table
// that names no price for the model stands until a human mends it.
func TestAPriceErrorSaysWhetherLiteLLMWasAway(t *testing.T) {
	closed := httptest.NewServer(nil)
	closed.Close()
	noModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"data":[]}`) }))
	t.Cleanup(noModel.Close)
	for name, tc := range map[string]struct{ url, unsent string }{"away": {closed.URL, "1"}, "no price": {noModel.URL, ""}} {
		t.Run(name, func(t *testing.T) {
			store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
			h := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, Store: store, Minter: &fakeMinter{},
				Prices: &policy.PriceBook{BaseURL: tc.url, MasterKey: "mk"}, LiteLLMURL: tc.url, UnreachedWait: 20 * time.Millisecond, UnreachedEvery: 5 * time.Millisecond})
			rr := doChat(t, h.Routes("test"), chatBody("small"))
			if d, u := rr.Header().Get(gateway.HeaderDecision), rr.Header().Get(gateway.HeaderUnsent); d != "error_price" || u != tc.unsent {
				t.Fatalf("decision %q, unsent %q; want error_price and %q", d, u, tc.unsent)
			}
		})
	}
}

// LiteLLM's 5xx without a price books nothing, so the answer says that the
// call may go again. One with a price is paid, and a 4xx refuses the call.
func TestAnUnpricedProviderErrorSaysThatNothingIsBooked(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		price  string
		unsent string
		spent  float64
	}{
		"503 without a price": {http.StatusServiceUnavailable, "", "1", 2},
		"503 with a price":    {http.StatusServiceUnavailable, "0.25", "", 2.25},
		"400":                 {http.StatusBadRequest, "", "", 2},
	} {
		t.Run(name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.price != "" {
					w.Header().Set("x-litellm-response-cost", tc.price)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, `{"error":{"message":"down"}}`)
			}))
			t.Cleanup(up.Close)
			store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
			rr := doChat(t, taskServer(fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "sa"}}, store, &fakeMinter{}, up.URL).Routes("test"), chatBody("small"))
			if u := rr.Header().Get(gateway.HeaderUnsent); rr.Code != tc.status || u != tc.unsent {
				t.Fatalf("answered %d with %s = %q; want %d with %q", rr.Code, gateway.HeaderUnsent, u, tc.status, tc.unsent)
			}
			if task, _, _ := store.Task(context.Background(), "42"); task.SpentEUR != tc.spent {
				t.Fatalf("spent %v, want %v", task.SpentEUR, tc.spent)
			}
		})
	}
}
