package gateway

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
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
// ledger, with policy.Fit doing the admission as policy.TakeHold does.
type memStore struct {
	mu     sync.Mutex
	tasks  map[string]Task
	audits []AuditRow
	events []EventRow
	// failEvents refuses every event row, failAudits every audit row
	failEvents, failAudits bool
	// unbounded counts the event rows written with no deadline within
	// five seconds
	unbounded int
	// onEvent is called with the kind of each event row before it lands
	onEvent func(kind string)
	spends  map[string]float64
	ledger  []ledgerRow
	usages  []policy.Usage // each ledger row's
	holds   map[int64]policy.Hold
	nextID  int64
	// reqs are the hold requests in order
	reqs []policy.HoldRequest
	// day is today's ledger total before this test's calls, month the
	// month's before today
	day, month float64
	pol        *policy.Version // nil = none loaded
	polReads   int
}

func newMemStore(tasks ...Task) *memStore {
	pol := testPolicy(1, 20)
	m := &memStore{tasks: map[string]Task{}, spends: map[string]float64{}, holds: map[int64]policy.Hold{}, pol: &pol}
	for _, t := range tasks {
		m.tasks[t.ID] = t
	}
	return m
}

func (m *memStore) Task(_ context.Context, id string) (Task, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	return t, ok, nil
}

func (m *memStore) TakeHold(_ context.Context, r policy.HoldRequest) (policy.Hold, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[r.TaskID]
	if !ok {
		return policy.Hold{}, fmt.Errorf("hold: no task row for %s", r.TaskID)
	}
	if !policy.TakesHold(t.Status, r) {
		return policy.Hold{}, &policy.Refusal{Decision: "refused_task_status", Reason: "task " + t.ID + " is " + t.Status}
	}
	for i, l := range m.ledger {
		if u := m.usages[i]; l.taskID == r.TaskID && l.kind == r.Kind && l.ref == r.Ref && u.PromptTokens > 0 && u.BodyBytes > 0 {
			r.Earlier = u
		}
	}
	m.reqs = append(m.reqs, r)
	dayTotal, projectTotal := m.day, 0.0
	for _, l := range m.ledger {
		dayTotal += l.eur
		if m.tasks[l.taskID].Repository == t.Repository {
			projectTotal += l.eur
		}
	}
	taskHeld, dayHeld, projectHeld := 0.0, 0.0, 0.0
	for _, h := range m.holds {
		dayHeld += h.EUR
		if h.TaskID == r.TaskID {
			taskHeld += h.EUR
		}
		if m.tasks[h.TaskID].Repository == t.Repository {
			projectHeld += h.EUR
		}
	}
	dayHeadroom, monthHeadroom, projectHeadroom := r.DayEUR-dayTotal, r.MonthEUR-m.month-dayTotal, r.ProjectEUR-projectTotal
	free := policy.Free{Task: policy.SessionHeadroom(policy.Left(t.BudgetEUR, t.SpentEUR, taskHeld), r.ReserveEUR), Day: dayHeadroom - dayHeld, Month: monthHeadroom - dayHeld, Project: projectHeadroom - projectHeld,
		Reserve: r.ReserveEUR, Spent: t.SpentEUR}
	if r.PremiumEUR > 0 {
		premium := r.PremiumEUR
		onPremium := func(kind, ref string) bool {
			return kind == policy.KindModel && ref[strings.LastIndex(ref, "/")+1:] == policy.Premium
		}
		for _, l := range m.ledger {
			if onPremium(l.kind, l.ref) {
				premium -= l.eur
			}
		}
		for _, h := range m.holds {
			if onPremium(h.Kind, h.Ref) {
				premium -= h.EUR
			}
		}
		free.Premium = &premium
	}
	var h policy.Hold
	var err error
	if r.Kind == policy.KindTool {
		requests, used := 0, 0.0
		for _, l := range m.ledger {
			if l.taskID == r.TaskID && l.kind == policy.KindTool && l.ref == r.Ref {
				requests, used = requests+1, used+l.eur
			}
		}
		for _, o := range m.holds {
			if o.TaskID == r.TaskID && o.Kind == policy.KindTool && o.Ref == r.Ref {
				requests, used = requests+1, used+o.EUR
			}
		}
		h, err = policy.FitTool(free, requests, used, r)
	} else {
		h, err = policy.Fit(free, r)
	}
	if err != nil {
		return h, err
	}
	m.nextID++
	h.ID = m.nextID
	m.holds[h.ID] = h
	return h, nil
}

func (m *memStore) ReleaseHold(_ context.Context, h policy.Hold, cost *float64, u policy.Usage) (policy.Booking, error) {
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
		m.usages = append(m.usages, u)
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
func (m *memStore) TaskCosts(_ context.Context, id string) (TaskCosts, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tasks[id]; !ok {
		return TaskCosts{}, false, nil
	}
	var tc TaskCosts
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
func (m *memStore) addTask(t Task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks[t.ID] = t
}

func (m *memStore) addAudit(rows ...AuditRow) {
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

func (m *memStore) InsertAudit(_ context.Context, row AuditRow) error {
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
	return slices.ContainsFunc(m.audits, func(r AuditRow) bool {
		return r.TaskID == task && r.Session == session && r.Reason == reason && slices.Contains(decisions, r.Decision)
	}), nil
}

func (m *memStore) auditRows() []AuditRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]AuditRow(nil), m.audits...)
}

func (m *memStore) InsertEvent(ctx context.Context, row EventRow) error {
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

func (m *memStore) eventRows() []EventRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]EventRow(nil), m.events...)
}

func (m *memStore) spentOf(id string) (float64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.spends[id]
	return v, ok
}

var _ Store = (*memStore)(nil)

// taskServer is a gateway that knows a caller by auth, on the price book
// testPrices and LiteLLM at url.
func taskServer(auth Authenticator, store Store, minter KeyMinter, url string) *Server {
	return NewServer(ServerOptions{Auth: auth, Store: store, Minter: minter, LiteLLMURL: url, Prices: testPrices})
}

type fakeAuth struct {
	id  Identity
	err error
}

func (f fakeAuth) Authenticate(*http.Request) (Identity, error) { return f.id, f.err }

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
	runningTask := Task{Classes: coder, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"}
	testIdentity := Identity{
		Subject:   "system:serviceaccount:factory:task-42",
		Namespace: "factory",
		TaskID:    "42",
		SAUID:     "sa-uid-1",
	}

	tests := []struct {
		name string

		authErr     error
		task        *Task
		reqBody     string
		mintErr     error
		upstreamURL string // "" = stub URL; "closed" = unreachable port
		resp        stubResp
		noPolicy    bool    // no policy version loaded yet
		oldPolicy   bool    // the version in force is a row from before the tree
		dayTotal    float64 // today's ledger total before the call (policy day cap 20)
		monthTotal  float64 // the month's ledger total before today (policy month cap 50)

		wantStatus      int
		wantDecision    string
		wantReason      string // "" = don't check
		wantOverHold    string // the last audit row's over-hold flag
		wantDeployment  string // the last audit row's deployment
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
			task:         &Task{ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"},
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
			dayTotal:     20,
			task:         &runningTask,
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusPaymentRequired,
			wantDecision: "refused_day_cap",
			wantErrType:  "budget_exceeded",
		},
		{
			name:         "the month cap reached refuses 402",
			wantNoMint:   true,
			monthTotal:   49,
			dayTotal:     1,
			task:         &runningTask,
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusPaymentRequired,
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
			task:         &Task{Classes: coder, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "completed"},
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusConflict,
			wantDecision: "refused_task_status",
			wantErrType:  "invalid_request_error",
		},
		{
			name:            "spent equals budget refuses 402",
			wantNoMint:      true,
			task:            &Task{Classes: coder, ID: "42", BudgetEUR: 10, SpentEUR: 10, Status: "running"},
			reqBody:         chatBody("small"),
			wantStatus:      http.StatusPaymentRequired,
			wantDecision:    "refused_budget",
			wantErrType:     "budget_exceeded",
			wantUpstreamHit: 0,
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
			// 196 input tokens at 1e-6 and 32768 output tokens at 4e-6
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantReason:      "cost not reported, booked the hold 0.13 EUR",
			wantSpent:       ptr(2.131268),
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
			wantUpstreamHit: 1,
		},
		{
			// 196 input bytes and 32768 output tokens at 1e-6 and 4e-6 EUR
			// hold 0.131268 EUR
			name:            "a cost above the hold is booked in full and flagged",
			task:            &runningTask,
			reqBody:         chatBody("small"),
			resp:            stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.5"}},
			wantStatus:      http.StatusOK,
			wantDecision:    "allowed",
			wantOverHold:    "COST OVER HOLD: model small cost 0.50 EUR against a hold of 0.13 EUR; booked in full",
			wantSpent:       ptr(2.5),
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
			task:         &Task{Classes: coder, ID: "42", BudgetEUR: 0.01, Status: "running"},
			reqBody:      `{"model":"small","max_completion_tokens":50000,"messages":[]}`,
			resp:         stubResp{status: http.StatusOK, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.001"}},
			wantStatus:   http.StatusOK,
			wantDecision: "allowed",
			// 0.01 free: 132 body bytes (the depth small thinks at included)
			// + 64 = 196 input tokens at 1e-6 leave 0.009804, 2451 output
			// tokens at 4e-6
			wantUpstreamReq: `{"allowed_openai_params":["reasoning_effort"],"max_completion_tokens":2451,"messages":[],"model":"small","reasoning_effort":"high"}`,
			wantSpent:       ptr(0.001),
			wantUpstreamHit: 1,
		},
		{
			name:       "a headroom below the minimum call refuses 402",
			wantNoMint: true,
			// 0.004 free: 196 input tokens leave room for 951 output tokens
			task:         &Task{Classes: coder, ID: "42", BudgetEUR: 0.004, Status: "running"},
			reqBody:      chatBody("small"),
			wantStatus:   http.StatusPaymentRequired,
			wantDecision: "refused_budget",
			wantErrType:  "budget_exceeded",
		},
		{
			name:         "an alias LiteLLM cannot price refuses 503",
			wantNoMint:   true,
			task:         &Task{Classes: []string{"odd"}, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"},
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
			wantUpstreamReq: `{"allowed_openai_params":["reasoning_effort"],"messages":[],"model":"small","reasoning_effort":"high"}`,
			wantSpent:       ptr(2.1),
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

			task := Task{Classes: coder, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"}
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
			store.day, store.month = tt.dayTotal, tt.monthTotal
			minter := &fakeMinter{err: tt.mintErr}

			url := stub.URL
			if tt.upstreamURL == "closed" {
				url = "http://127.0.0.1:1"
			}
			s := taskServer(fakeAuth{id: testIdentity, err: tt.authErr}, store, minter, url)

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
			// an agent never learns the deployment behind its alias
			if d := rr.Header().Get(HeaderDeployment); d != "" {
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
					// a sandbox call on small thinks high
					want = withThinking(t, tt.reqBody, "high")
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

func TestKeyCachedPerTask(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	minter := &fakeMinter{}
	s := taskServer(fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}}, store, minter, stub.URL)

	stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.5"}})
	if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("first call status = %d", rr.Code)
	}
	stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.25"}})
	if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("second call status = %d", rr.Code)
	}

	if calls := minter.mintCalls(); len(calls) != 1 {
		t.Fatalf("mint calls = %d, want 1 (key cached per task)", len(calls))
	}
	if spent, ok := store.spentOf("42"); !ok || spent != 2.75 {
		t.Fatalf("spent = (%v, %v), want (2.75, true): 2 + 0.5 + 0.25", spent, ok)
	}
	auths, _, _ := stub.seen()
	if len(auths) != 2 || auths[0] != "Bearer sk-task-key-1" || auths[1] != "Bearer sk-task-key-1" {
		t.Fatalf("upstream auths = %v, want the same cached key twice", auths)
	}
	audits := store.auditRows()
	if n := len(audits); n != 2 || *audits[1].SpendEUR != 2.75 {
		t.Fatalf("audits = %+v, want 2 rows, the last at spend 2.75", audits)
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

	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
	minter := &fakeMinter{}
	s := taskServer(fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}}, store, minter, up.URL)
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

func (authByTask) Authenticate(r *http.Request) (Identity, error) {
	id := r.Header.Get("X-Task")
	return Identity{Subject: "system:serviceaccount:factory:task-" + id, Namespace: "factory", TaskID: id, SAUID: "uid-" + id}, nil
}

func TestKeyRemintedForNewServiceAccount(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	minter := &fakeMinter{}
	id := Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}
	s := taskServer(fakeAuth{id: id}, store, minter, stub.URL)
	stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.5"}})

	if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("first run status = %d", rr.Code)
	}
	id.SAUID = "sa-uid-2"
	s.opts.Auth = fakeAuth{id: id}
	if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("second run status = %d", rr.Code)
	}

	calls := minter.mintCalls()
	if len(calls) != 2 || calls[0].taskID != "42" || calls[1].taskID != "42" {
		t.Fatalf("mint calls = %+v, want one per run of task 42", calls)
	}
	auths, _, _ := stub.seen()
	if len(auths) != 2 || auths[0] != "Bearer sk-task-key-1" || auths[1] != "Bearer sk-task-key-2" {
		t.Fatalf("upstream auths = %v, want the first key then the re-minted one", auths)
	}
}

func TestBodyLimit(t *testing.T) {
	old := maxBodyBytes
	maxBodyBytes = 16
	t.Cleanup(func() { maxBodyBytes = old })

	stub := newStubUpstream(t)
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
	s := taskServer(fakeAuth{id: Identity{TaskID: "42"}}, store, &fakeMinter{}, stub.URL)

	rr := doChat(t, s.Routes("test"), strings.Repeat("x", 32))
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rr.Code)
	}
	audits := store.auditRows()
	if len(audits) != 1 || audits[0].Decision != "refused_body" {
		t.Fatalf("audits = %+v, want one refused_body", audits)
	}
	if auths, _, _ := stub.seen(); len(auths) != 0 {
		t.Fatalf("upstream hit %d times, want 0", len(auths))
	}
}

func ptr(f float64) *float64 { return &f }

// The window route serves the alias's context window and exact model from the price
// book's /model/info poll. A priced alias with no window serves 0, an unknown or
// unpriced alias answers 404 with the reason, an unidentified caller 401, and no hold is made.
func TestWindowRoute(t *testing.T) {
	s := NewServer(ServerOptions{
		Auth:          fakeAuth{err: errors.New("not a JWT")},
		Store:         newMemStore(),
		Minter:        &fakeMinter{},
		LiteLLMURL:    "http://127.0.0.1:1",
		Prices:        fakePrices{"premium": {In: 2e-6, Out: 1e-5, MaxOutput: 128000, Window: 128000, Model: "zai/glm-5.3-flash"}, "big": testPrice},
		FactorydToken: testFactorydToken,
	})
	h := s.Routes("test")
	get := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set(HeaderFactoryTask, "t-window-x-2026-11")
			r.Header.Set(HeaderFactoryPurpose, policy.PurposeOperator)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		return rr
	}
	for name, tc := range map[string]struct {
		alias  string
		token  string
		status int
		body   string
	}{
		"the alias's window":   {alias: "premium", token: testFactorydToken, status: 200, body: `{"window":128000,"model":"zai/glm-5.3-flash"}`},
		"a window nobody sets": {alias: "big", token: testFactorydToken, status: 200, body: `{"window":0,"model":""}`},
		"an unknown alias":     {alias: "nope", token: testFactorydToken, status: 404, body: `has no model`},
		"an unidentified call": {alias: "premium", status: 401, body: `not a JWT`},
	} {
		t.Run(name, func(t *testing.T) {
			rr := get("/v1/window/"+tc.alias, tc.token)
			if rr.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.status, rr.Body)
			}
			if !strings.Contains(rr.Body.String(), tc.body) {
				t.Fatalf("body %q, want it to contain %q", rr.Body.String(), tc.body)
			}
		})
	}
}

// An agent calls only its session's alias (tasks.model_alias): another alias of its
// class is refused 403 naming both before any hold or upstream call, and its own goes
// through. A factoryd call keeps its purpose's alias.
func TestAgentCallsOnlyItsSessionAlias(t *testing.T) {
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.125"}})
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
	s := taskServer(fakeAuth{id: Identity{TaskID: "42", SAUID: "sa"}}, store, &fakeMinter{}, stub.URL)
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

// A call with no output limit is held and forwarded at its alias's prices.max_output_tokens,
// lowered by a smaller deployment limit, never raised. An alias with no policy limit is
// refused like an unpriced one. Hand-derived at 1e-6 in, 4e-6 out per token.
func TestCallAskingNoLimitTakesTheAliasLimit(t *testing.T) {
	for _, tc := range []struct {
		name       string
		published  int
		configured map[string]int
		wantLimit  int
		wantEUR    float64
	}{
		// 32768 output tokens 0.131072
		{name: "the configured limit", configured: map[string]int{"small": 32768}, wantLimit: 32768, wantEUR: 0.131238},
		// 8192 output tokens 0.032768
		{name: "a smaller published limit lowers it", published: 8192, configured: map[string]int{"small": 32768}, wantLimit: 8192, wantEUR: 0.032934},
		{name: "a larger published limit leaves it", published: 65536, configured: map[string]int{"small": 8192}, wantLimit: 8192, wantEUR: 0.032934},
		{name: "no configured limit", published: 32768},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.001"}})
			store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
			v := testPolicy(1, 20)
			v.Document.Prices.MaxOutputTokens = tc.configured
			store.setPolicy(v)
			price := testPrice
			price.MaxOutput = tc.published
			s := NewServer(ServerOptions{Auth: fakeAuth{id: Identity{TaskID: "42", SAUID: "sa"}}, Store: store, Minter: &fakeMinter{},
				LiteLLMURL: stub.URL, Prices: fakePrices{"small": price}})
			const body = `{"messages":[],"model":"small"}`
			rr := doChat(t, s.Routes("test"), body)
			_, bodies, _ := stub.seen()
			a := store.auditRows()
			last := a[len(a)-1]
			if tc.wantLimit == 0 {
				if rr.Code != http.StatusServiceUnavailable || last.Decision != "error_price" || last.Reason != "small has no output limit: prices.max_output_tokens in policy.yaml names none" || len(bodies) != 0 {
					t.Fatalf("%d %s, audit %+v, %d upstream calls; want 503 error_price for the missing limit", rr.Code, rr.Body.String(), last, len(bodies))
				}
				return
			}
			if rr.Code != http.StatusOK || last.Decision != "allowed" || len(bodies) != 1 ||
				bodies[0] != withMaxTokens(t, withThinking(t, body, "high"), tc.wantLimit) || *last.OutputLimit != tc.wantLimit || math.Abs(*last.HoldEUR-tc.wantEUR) > 1e-12 {
				t.Fatalf("%d %s, audit %+v, upstream %q; want max_tokens %d held at %g EUR", rr.Code, rr.Body.String(), last, bodies, tc.wantLimit, tc.wantEUR)
			}
			if got := rr.Header().Get(HeaderOutputLimit); got != fmt.Sprint(tc.wantLimit) {
				t.Fatalf("output limit header %q, want %d: the caller reads the limit its call got", got, tc.wantLimit)
			}
		})
	}
}

const sseBody = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
	"data: {\"choices\":[{\"index\":0,\"delta\":{}}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"cost\":0.125}}\n\n" +
	"data: [DONE]\n\n"

// Two tasks, each within its own budget, together exhaust the day: the day
// cap refuses the next call of either.
func TestDayCapAcrossTasks(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore(
		Task{Classes: coder, ModelAlias: "small", ID: "a", BudgetEUR: 5, Status: "running"},
		Task{Classes: coder, ModelAlias: "small", ID: "b", BudgetEUR: 5, Status: "running"},
	)
	store.setPolicy(testPolicy(3, 1))
	minter := &fakeMinter{}
	s := taskServer(authByTask{}, store, minter, stub.URL)
	call := func(task, cost string) *httptest.ResponseRecorder {
		stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": cost}})
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("small")))
		r.Header.Set("X-Task", task)
		rr := httptest.NewRecorder()
		s.Routes("test").ServeHTTP(rr, r)
		return rr
	}

	if rr := call("a", "0.625"); rr.Code != http.StatusOK {
		t.Fatalf("a's first call = %d, want 200", rr.Code)
	}
	if rr := call("b", "0.5"); rr.Code != http.StatusOK {
		t.Fatalf("b's first call = %d, want 200", rr.Code)
	}
	if calls := minter.mintCalls(); !reflect.DeepEqual(calls, []mintCall{{"a", "big,small", nil}, {"b", "big,small", nil}}) {
		t.Fatalf("mint calls = %+v, want a's, then b's", calls)
	}
	for _, task := range []string{"a", "b"} {
		rr := call(task, "0.1")
		if rr.Code != http.StatusPaymentRequired || !strings.Contains(rr.Body.String(), "day -0.12") {
			t.Fatalf("%s after the day's 1.125 = %d %s, want 402 naming the day's headroom", task, rr.Code, rr.Body.String())
		}
	}
	// both calls report more than their 0.131268 EUR holds
	audits := store.auditRows()
	for i, want := range []string{"allowed", "allowed", "refused_day_cap", "refused_day_cap"} {
		if audits[i].Decision != want || (i < 2) != (audits[i].OverHold != "") || audits[i].PolicyVersion == nil || *audits[i].PolicyVersion != 3 {
			t.Fatalf("audit %d = %+v, want %s under policy version 3", i, audits[i], want)
		}
	}
	if len(store.ledger) != 2 || store.ledger[0] != (ledgerRow{"a", "small", 0.625, "model"}) || store.ledger[1] != (ledgerRow{"b", "small", 0.5, "model"}) {
		t.Fatalf("ledger = %+v, want one model row per allowed call", store.ledger)
	}
}

// Two tasks of a project whose file caps it at 1 EUR a month spend it together: the cap
// binds both keys and refuses the next call of either with the file to raise it in.
// A project without a cap keeps its own headroom.
func TestProjectCapAcrossTasks(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore(
		Task{Classes: coder, ModelAlias: "small", ID: "a", BudgetEUR: 5, Status: "running", Repository: "linkshort/linkshort"},
		Task{Classes: coder, ModelAlias: "small", ID: "b", BudgetEUR: 5, Status: "running", Repository: "linkshort/linkshort"},
		Task{Classes: coder, ModelAlias: "small", ID: "c", BudgetEUR: 5, Status: "running", Repository: "notes/notes"},
	)
	pv := testPolicy(3, 20)
	pv.Projects = map[string]policy.ProjectConfig{
		"linkshort": {Repository: "linkshort/linkshort", Budget: &policy.ProjectBudget{MonthEUR: 1}},
		"notes":     {Repository: "notes/notes"},
	}
	store.setPolicy(pv)
	minter := &fakeMinter{}
	s := taskServer(authByTask{}, store, minter, stub.URL)
	call := func(task, cost string) *httptest.ResponseRecorder {
		stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": cost}})
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("small")))
		r.Header.Set("X-Task", task)
		rr := httptest.NewRecorder()
		s.Routes("test").ServeHTTP(rr, r)
		return rr
	}
	if rr := call("a", "0.625"); rr.Code != http.StatusOK {
		t.Fatalf("a's first call = %d, want 200", rr.Code)
	}
	if rr := call("b", "0.5"); rr.Code != http.StatusOK {
		t.Fatalf("b's first call = %d, want 200", rr.Code)
	}
	for _, task := range []string{"a", "b"} {
		rr := call(task, "0.1")
		if rr.Code != http.StatusPaymentRequired || rr.Header().Get(HeaderDecision) != policy.RefusedProjectCap ||
			!strings.Contains(rr.Body.String(), "project -0.12) fits 0 output tokens") ||
			!strings.Contains(rr.Body.String(), "; the project cap budget.month_eur in projects/linkshort.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit") {
			t.Fatalf("%s after the project's 1.125 = %d %s %s, want 402 refused_project_cap naming projects/linkshort.yaml", task, rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
		}
	}
	if rr := call("c", "0.1"); rr.Code != http.StatusOK {
		t.Fatalf("c's call = %d %s, want 200: notes has no cap", rr.Code, rr.Body.String())
	}
	if calls := minter.mintCalls(); !reflect.DeepEqual(calls, []mintCall{{"a", "big,small", nil}, {"b", "big,small", nil}, {"c", "big,small", nil}}) {
		t.Fatalf("mint calls = %+v, want a's, b's, then c's", calls)
	}
	audits := store.auditRows()
	for i, want := range []string{"allowed", "allowed", policy.RefusedProjectCap, policy.RefusedProjectCap, "allowed"} {
		if audits[i].Decision != want {
			t.Fatalf("audit %d = %+v, want %s", i, audits[i], want)
		}
	}
	if r := store.reqs[0]; r.Project != "linkshort" || r.ProjectEUR != 1 {
		t.Fatalf("a's hold request = %+v, want linkshort's cap 1", r)
	}
	if r := store.reqs[len(store.reqs)-1]; r.TaskID != "c" || r.Project != "notes" || !math.IsInf(r.ProjectEUR, 1) {
		t.Fatalf("c's hold request = %+v, want notes without a cap", r)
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
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	minter := &fakeMinter{}
	s := taskServer(fakeAuth{id: Identity{TaskID: "42", SAUID: "u"}}, store, minter, stub.URL)
	now := time.Date(2026, 9, 27, 23, 59, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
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
	now = now.Add(PolicyTTL)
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

// Two concurrent calls, headroom for one: one gets through, the other is
// refused while the first holds the headroom.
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
	// 0.135 free: the first call holds 196e-6 + 32768 * 4e-6 = 0.131268,
	// leaving 0.003732, below 1024 output tokens
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 0.135, Status: "running"})
	s := taskServer(fakeAuth{id: Identity{TaskID: "42", SAUID: "u"}}, store, &fakeMinter{}, up.URL)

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
	if last.Decision != "allowed" || *last.OutputLimit != 32768 || math.Abs(*last.HoldEUR-0.131268) > 1e-12 {
		t.Fatalf("allowed audit = %+v, want output limit 32768 and hold 0.131268", last)
	}
}

const testFactorydToken = "factoryd-shared-token"

func doFactorydChat(t *testing.T, h http.Handler, token, task, purpose, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(HeaderFactoryTask, task)
	r.Header.Set(HeaderFactoryPurpose, purpose)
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

// factoryd's review call on a task in review takes the policy's review alias, holds, and
// books the cost to the task under ref review/big with an audit row of kind review.
// The agent's JWT path never reaches the alias.
func TestFactorydReviewCall(t *testing.T) {
	prices := fakePrices{"small": testPrice, "big": testPrice, "supervisor": testPrice}
	type want struct {
		status   int
		decision string
		header   string // X-Gateway-Decision
		upstream int
		ledger   []ledgerRow
		spent    float64
		// deployment is the answer's deployment header
		deployment string
	}
	for name, tc := range map[string]struct {
		task    Task
		token   string
		purpose string
		model   string
		resp    stubResp
		want    want
		// authKind is a refused_auth row's kind; noToken runs the gateway
		// without a FactorydToken
		authKind string
		noToken  bool
	}{
		"authorised": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "in-review"}, token: testFactorydToken,
			purpose: "review", model: "big",
			resp: stubResp{status: 200, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.125"}},
			want: want{status: 200, decision: "allowed", upstream: 1,
				ledger: []ledgerRow{{"42", "review/big", 0.125, policy.KindModel}}, spent: 2.125},
		},
		// the audit learns the deployment that answered
		"audit": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "in-review"}, token: testFactorydToken,
			purpose: "audit", model: "big",
			resp: stubResp{status: 200, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.125", "x-litellm-model-name": "zai/glm-5.3"}},
			want: want{status: 200, decision: "allowed", upstream: 1, deployment: "zai/glm-5.3",
				ledger: []ledgerRow{{"42", "audit/big", 0.125, policy.KindModel}}, spent: 2.125},
		},
		"at the budget cap": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 2, SpentEUR: 2, Status: "in-review"}, token: testFactorydToken,
			purpose: "review", model: "big",
			want: want{status: 402, decision: "refused_budget", header: "refused_budget", spent: 2},
		},
		"upstream error": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "in-review"}, token: testFactorydToken,
			purpose: "review", model: "big",
			resp: stubResp{status: 500, body: `{"error":"provider down"}`},
			want: want{status: 500, decision: "error_upstream", upstream: 1, spent: 2},
		},
		"not the review alias": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "in-review"}, token: testFactorydToken,
			purpose: "review", model: "supervisor",
			want: want{status: 403, decision: "refused_capability", header: "refused_capability", spent: 2},
		},
		// a done task takes factoryd's review alone (policy.TakesHold)
		"a finished task": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "done"}, token: testFactorydToken,
			purpose: "audit", model: "big",
			want: want{status: 402, decision: "refused_task_status", header: "refused_task_status", spent: 2},
		},
		"unknown purpose": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "in-review"}, token: testFactorydToken,
			purpose: "session", model: "big", authKind: "factoryd",
			want: want{status: 401, decision: "refused_auth", header: "refused_auth", spent: 2},
		},
		// the headers without the token are an agent's call: its JWT is
		// checked, and fails here
		"a wrong token with the factoryd headers": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "in-review"}, token: "not-the-token",
			purpose: "review", model: "big",
			want: want{status: 401, decision: "refused_auth", header: "refused_auth", spent: 2},
		},
		"no factoryd token configured": {
			task: Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "in-review"}, token: testFactorydToken,
			purpose: "review", model: "big", noToken: true,
			want: want{status: 401, decision: "refused_auth", header: "refused_auth", spent: 2},
		},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(tc.resp)
			store := newMemStore(tc.task)
			store.setPolicy(factoryPolicy())
			minter := &fakeMinter{}
			token := testFactorydToken
			if tc.noToken {
				token = ""
			}
			s := NewServer(ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: minter,
				LiteLLMURL: stub.URL, Prices: prices, FactorydToken: token})
			rr := doFactorydChat(t, s.Routes("test"), tc.token, "42", tc.purpose, chatBody(tc.model))
			if rr.Header().Get(HeaderDeployment) != tc.want.deployment {
				t.Fatalf("deployment header %q, want %q", rr.Header().Get(HeaderDeployment), tc.want.deployment)
			}
			if rr.Code != tc.want.status || rr.Header().Get(HeaderDecision) != tc.want.header {
				t.Fatalf("status %d decision header %q, want %d %q: %s", rr.Code, rr.Header().Get(HeaderDecision), tc.want.status, tc.want.header, rr.Body)
			}
			// a task header behind no token names no task
			wantTask := "42"
			if tc.want.decision == "refused_auth" && tc.authKind == "" {
				wantTask = ""
			}
			audits := store.auditRows()
			if len(audits) != 1 || audits[0].Decision != tc.want.decision || audits[0].TaskID != wantTask {
				t.Fatalf("audits = %+v, want one %s row on task %q", audits, tc.want.decision, wantTask)
			}
			wantKind := tc.purpose
			if tc.want.decision == "refused_auth" {
				wantKind = tc.authKind
			}
			if audits[0].Kind != wantKind {
				t.Fatalf("audit kind = %q, want %q", audits[0].Kind, wantKind)
			}
			if tc.want.decision != "refused_auth" && audits[0].ModelAlias != tc.model {
				t.Fatalf("audit alias = %q, want %q", audits[0].ModelAlias, tc.model)
			}
			if tc.want.decision == "allowed" && (audits[0].SpendEUR == nil || *audits[0].SpendEUR != tc.want.spent) {
				t.Fatalf("audit spend = %v, want %v", audits[0].SpendEUR, tc.want.spent)
			}
			auths, _, _ := stub.seen()
			if len(auths) != tc.want.upstream {
				t.Fatalf("upstream calls = %d, want %d", len(auths), tc.want.upstream)
			}
			if tc.want.upstream > 0 {
				if calls := minter.mintCalls(); len(calls) != 1 || calls[0].models != "big,premium,small,supervisor" || calls[0].taskID != "42" {
					t.Fatalf("mints = %+v, want one key for task 42 on the factory aliases only", calls)
				}
			}
			if !reflect.DeepEqual(store.ledger, tc.want.ledger) {
				t.Fatalf("ledger = %+v, want %+v", store.ledger, tc.want.ledger)
			}
			if got := store.tasks["42"].SpentEUR; got != tc.want.spent {
				t.Fatalf("spent = %v, want %v", got, tc.want.spent)
			}
			if store.openHolds() != 0 {
				t.Fatal("a hold is left open")
			}
		})
	}
}

// The project agent's call (purpose operator) and a chat compaction (purpose compact) are a
// chat task's: each runs on its alias, books under the task and stops at its budget.
// An agent task's account takes neither.
func TestOperatorCallOnTheChatTask(t *testing.T) {
	prices := fakePrices{"big": testPrice, "small": testPrice, "supervisor": testPrice}
	chat := []string{policy.ClassChat}
	for name, tc := range map[string]struct {
		task   Task
		use    string // the purpose, "" for operator
		alias  string // the model the body names
		status int
		header string
		ledger []ledgerRow
	}{
		"the chat task": {task: Task{Classes: chat, ID: "t-chat-x-2026-10", BudgetEUR: 5, Status: "running"}, alias: policy.Big, status: 200,
			ledger: []ledgerRow{{"t-chat-x-2026-10", "operator/big", 0.125, policy.KindModel}}},
		"the compaction": {task: Task{Classes: chat, ID: "t-chat-x-2026-10", BudgetEUR: 5, Status: "running"}, use: policy.PurposeCompact, alias: policy.Small, status: 200,
			ledger: []ledgerRow{{"t-chat-x-2026-10", "compact/small", 0.125, policy.KindModel}}},
		"the compaction on an agent task": {task: Task{Classes: coder, ModelAlias: "small", ID: "t-chat-x-2026-10", BudgetEUR: 5, Status: "running"}, use: policy.PurposeCompact, alias: policy.Small,
			status: 403, header: "refused_capability"},
		"its budget spent": {task: Task{Classes: chat, ID: "t-chat-x-2026-10", BudgetEUR: 5, SpentEUR: 5, Status: "running"},
			status: 402, header: "refused_budget"},
		"an agent task": {task: Task{Classes: coder, ModelAlias: "small", ID: "t-chat-x-2026-10", BudgetEUR: 5, Status: "running"},
			status: 403, header: "refused_capability"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(stubResp{status: 200, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.125"}})
			store := newMemStore(tc.task)
			store.setPolicy(factoryPolicy())
			minter := &fakeMinter{}
			s := NewServer(ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: minter,
				LiteLLMURL: stub.URL, Prices: prices, FactorydToken: testFactorydToken})
			use := cmp.Or(tc.use, policy.PurposeOperator)
			rr := doFactorydChat(t, s.Routes("test"), testFactorydToken, tc.task.ID, use, chatBody(cmp.Or(tc.alias, policy.Big)))
			if rr.Code != tc.status || rr.Header().Get(HeaderDecision) != tc.header {
				t.Fatalf("status %d decision %q, want %d %q: %s", rr.Code, rr.Header().Get(HeaderDecision), tc.status, tc.header, rr.Body)
			}
			if !reflect.DeepEqual(store.ledger, tc.ledger) {
				t.Fatalf("ledger = %+v, want %+v", store.ledger, tc.ledger)
			}
			if calls := minter.mintCalls(); tc.status == 200 && (len(calls) != 1 || calls[0].models != "big,premium,small,supervisor,vision") {
				t.Fatalf("mints = %+v, want one key on the chat task's aliases, the classes' supervisor alias among them", calls)
			}
		})
	}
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
			store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", Repository: "sf/code", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
			store.setPolicy(pv)
			minter := &fakeMinter{}
			s := NewServer(ServerOptions{
				Auth:  fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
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
func canceledCall(t *testing.T, spend SpendLog, settleWait time.Duration, stream bool) (*memStore, *httptest.ResponseRecorder, string) {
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
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
	s := NewServer(ServerOptions{
		Auth:       fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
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

// An unreadable spend log is no proof of no spend: the hold is booked in
// full, as before.
func TestCanceledCallWithAnUnreadableSpendLogBooksTheHold(t *testing.T) {
	store, _, _ := canceledCall(t, &fakeSpend{err: errors.New("litellm down")}, 200*time.Millisecond, false)
	if got, ok := store.spentOf("42"); !ok || got != 2.131268 {
		t.Fatalf("spent = (%v, %v), want (2.131268, true): the hold of 196 input tokens at 1e-6 and 32768 output tokens at 4e-6", got, ok)
	}
	audits := store.auditRows()
	want := "caller left; spend log unreadable (litellm down): cost not reported, booked the hold 0.13 EUR"
	if last := audits[len(audits)-1]; last.Reason != want {
		t.Fatalf("reason = %q, want %q", last.Reason, want)
	}
}

// The existing "litellm unreachable refuses 502" case in TestChatCompletions
// is the regression for this same site with the client still connected: a
// real transport failure must keep answering 502 error_upstream.

// The existing "key mint failure refuses 502" case in TestChatCompletions is
// the regression for this site with the client still connected.

// The price book leaves out an OpenAI deployment's rates for the request
// options the gateway never forwards (policy's openAIUnbilled): a call
// carrying one is refused, so no hold can be short of its bill.
func TestUnbilledOptionsAreNotForwarded(t *testing.T) {
	for _, field := range []string{"service_tier", "prompt_cache_retention", "web_search_options"} {
		if forwardedFields[field] {
			t.Errorf("%s is forwarded, but the price book leaves its rates out", field)
		}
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
			wantReason: "the premium cap budget.premium_month_eur in policy.yaml cannot pay for it; served on big"},
		"no cap": {wantModel: policy.Premium, wantLedger: "operator/premium"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newStubUpstream(t)
			stub.setResp(stubResp{status: 200, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.0001"}})
			task := Task{Classes: []string{policy.ClassChat}, ID: "t-chat-x-2026-10", BudgetEUR: 5, Status: "running"}
			store := newMemStore(task)
			pol := factoryPolicy()
			pol.Document.Chat = &policy.ChatConfig{Model: policy.Premium}
			pol.Document.Budget.PremiumMonthEUR = tc.capEUR
			pol.Document.Prices.MaxOutputTokens[policy.Premium] = 32768
			store.setPolicy(pol)
			s := NewServer(ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: &fakeMinter{},
				LiteLLMURL: stub.URL, Prices: fakePrices{"big": testPrice, "small": testPrice, "premium": testPrice}, FactorydToken: testFactorydToken})
			rr := doFactorydChat(t, s.Routes("test"), testFactorydToken, task.ID, policy.PurposeOperator, chatBody(policy.Premium))
			if rr.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rr.Code, rr.Body)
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

func jpegHeader(w, h int) []byte {
	b := []byte{0xff, 0xd8, 0xff, 0xc0, 0x00, 0x11, 0x08}
	b = binary.BigEndian.AppendUint16(b, uint16(h))
	b = binary.BigEndian.AppendUint16(b, uint16(w))
	return append(b, 1, 0x22, 0, 2, 0x11, 1, 3, 0x11, 1, 0xff, 0xd9)
}

func webpVP8(w, h int) []byte {
	b := []byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00\x30\x01\x00\x9d\x01\x2a")
	b = binary.LittleEndian.AppendUint16(b, uint16(w)&0x3fff)
	return binary.LittleEndian.AppendUint16(b, uint16(h)&0x3fff)
}

func webpVP8L(w, h int) []byte {
	b := []byte("RIFF\x15\x00\x00\x00WEBPVP8L\x0f\x00\x00\x00\x2f")
	return binary.LittleEndian.AppendUint32(b, uint32(w-1)|uint32(h-1)<<14)
}

func webpVP8X(w, h int) []byte {
	b := []byte("RIFF\x1e\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00")
	b = append(b, 0, 0, 0, 0)
	b = append(b, byte(w-1), byte((w-1)>>8), byte((w-1)>>16), byte(h-1), byte((h-1)>>8), byte((h-1)>>16))
	return b
}

func gifHeader(w, h int) []byte {
	b := []byte("GIF89a")
	b = binary.LittleEndian.AppendUint16(b, uint16(w))
	return binary.LittleEndian.AppendUint16(b, uint16(h))
}

func imageDataURL(t *testing.T, data []byte) string {
	t.Helper()
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
}

// checkMessages admits one image_url part for the vision purpose only, as a data URL of
// PNG, JPEG, WebP or GIF whose header it can size. The hold bounds the image's tokens,
// so anything it cannot size is refused, never guessed at.
func TestCheckMessagesAdmitsOneImageForVision(t *testing.T) {
	png := imageDataURL(t, pngHeader(1, 1))
	part := func(url string) string {
		return `[{"role":"user","content":[{"type":"text","text":"see"},{"type":"image_url","image_url":{"url":"` + url + `"}}]}]`
	}
	for name, tc := range map[string]struct {
		purpose  string
		body     string
		tokens   int
		stripped int
		refused  string
	}{
		"vision carries one image":          {purpose: policy.PurposeVision, body: part(png), tokens: 256, stripped: len(png) - len("data:image/png;base64,")},
		"another purpose refuses the image": {purpose: policy.PurposeOperator, body: part(png), refused: "only text parts are accepted"},
		"a second image refuses":            {purpose: policy.PurposeVision, body: `[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + png + `"}},{"type":"image_url","image_url":{"url":"` + png + `"}}]}]`, refused: "one image rides a call"},
		"a fetched URL refuses":             {purpose: policy.PurposeVision, body: part("https://pics.example/i.png"), refused: "data URL of PNG, JPEG, WebP or GIF"},
		"an unaccepted type refuses":        {purpose: policy.PurposeVision, body: part("data:image/svg+xml;base64,PHN2Zy8="), refused: "data URL of PNG, JPEG, WebP or GIF"},
		"undecodable base64 refuses":        {purpose: policy.PurposeVision, body: part("data:image/png;base64,!!!"), refused: "data URL of PNG, JPEG, WebP or GIF"},
		"an unsizable header refuses":       {purpose: policy.PurposeVision, body: part(imageDataURL(t, []byte("not a png at all"))), refused: "cannot size the image"},
		"text only stays as it was":         {purpose: policy.PurposeVision, body: `[{"role":"user","content":"hi"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			img, err := checkMessages(json.RawMessage(tc.body), tc.purpose)
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("checkMessages error = %v, want it to contain %q", err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("checkMessages = %v", err)
			}
			if img.tokens != tc.tokens || img.stripped != tc.stripped {
				t.Fatalf("image = %+v, want %d tokens and %d stripped", img, tc.tokens, tc.stripped)
			}
		})
	}
}

// The worst-case tokens of an image come from its sniffed dimensions:
// 627 pixels per token (a 28x28 patch with a quarter margin), floored at
// a small image's bill, capped at a 16k-patch image's.
func TestImageTokensBySniffedDimensions(t *testing.T) {
	for name, tc := range map[string]struct {
		data   []byte
		tokens int
	}{
		"a 1x1 PNG floors at the small bill": {pngHeader(1, 1), 256},
		"a 1024x768 PNG":                     {pngHeader(1024, 768), 1255},
		"a 1280x768 JPEG":                    {jpegHeader(1280, 768), 1568},
		"a 100x100 lossy WebP floors":        {webpVP8(100, 100), 256},
		"a 2000x1500 lossless WebP":          {webpVP8L(2000, 1500), 4785},
		"a huge canvas WebP caps":            {webpVP8X(16385, 16385), 20480},
		"a 1x1 GIF floors":                   {gifHeader(1, 1), 256},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := imageTokens(tc.data)
			if err != nil || got != tc.tokens {
				t.Fatalf("imageTokens = (%d, %v), want %d", got, err, tc.tokens)
			}
		})
	}
}

// A factoryd vision call on the chat task forwards the data URL whole to LiteLLM, while
// the hold prices the sniffed image tokens with the payload left out of Bytes, or an
// image-sized body would price as millions of text tokens and refuse.
func TestFactorydVisionCallStripsThePayloadFromTheHold(t *testing.T) {
	data := pngHeader(12000, 12000)
	data = append(data, make([]byte, 3<<20)...) // pixel bytes the hold never counts
	body := fmt.Sprintf(`{"messages":[{"role":"user","content":[{"type":"text","text":"what is in the image"},{"type":"image_url","image_url":{"url":%q}}]}],"model":"vision"}`, imageDataURL(t, data))
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: 200, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}})
	store := newMemStore(Task{Classes: []string{"chat"}, ModelAlias: "operator", ID: "42", BudgetEUR: 2, Status: "running"})
	store.setPolicy(factoryPolicy())
	minter := &fakeMinter{}
	s := NewServer(ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: minter,
		LiteLLMURL: stub.URL, FactorydToken: testFactorydToken,
		Prices: fakePrices{"big": testPrice, "small": testPrice, "vision": testPrice}})
	h := s.Routes("test")
	if rr := doFactorydChat(t, h, testFactorydToken, "42", policy.PurposeVision, body); rr.Code != http.StatusOK {
		t.Fatalf("the vision call = %d: %s", rr.Code, rr.Body)
	}
	if got := stub.bodies[0]; !strings.Contains(got, "data:image/png;base64,") {
		t.Fatalf("LiteLLM received %q, want the data URL forwarded whole", got)
	}
	if calls := minter.mintCalls(); len(calls) != 1 || calls[0].models != "big,premium,small,supervisor,vision" {
		t.Fatalf("mints = %+v, want one key on the chat task's aliases, the classes' supervisor alias among them", calls)
	}
	if rr := doFactorydChat(t, h, testFactorydToken, "42", policy.PurposeOperator, body); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "only text parts") {
		t.Fatalf("the operator purpose with an image = %d: %s, want 400 refused_body", rr.Code, rr.Body)
	}
}

// A session's analyze_image is factoryd's vision call on the card's own
// task: the class's vision_model is the alias it may name, beside the
// class's other factoryd models on the key; a class naming none refuses.
func TestFactorydVisionCallOnACodersTask(t *testing.T) {
	body := fmt.Sprintf(`{"messages":[{"role":"user","content":[{"type":"text","text":"is the button blue"},{"type":"image_url","image_url":{"url":%q}}]}],"model":"vision"}`,
		imageDataURL(t, pngHeader(800, 600)))
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: 200, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.002"}})
	store := newMemStore(Task{Classes: []string{"coder"}, ModelAlias: "small", ID: "42", BudgetEUR: 2, Status: "running"})
	pv := factoryPolicy()
	coder := pv.Document.Classes["coder"]
	coder.VisionModel = "vision"
	pv.Document.Classes["coder"] = coder
	store.setPolicy(pv)
	minter := &fakeMinter{}
	s := NewServer(ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: minter,
		LiteLLMURL: stub.URL, FactorydToken: testFactorydToken,
		Prices: fakePrices{"big": testPrice, "small": testPrice, "supervisor": testPrice, "vision": testPrice}})
	h := s.Routes("test")
	if rr := doFactorydChat(t, h, testFactorydToken, "42", policy.PurposeVision, body); rr.Code != http.StatusOK {
		t.Fatalf("the vision call = %d: %s", rr.Code, rr.Body)
	}
	if calls := minter.mintCalls(); len(calls) != 1 || calls[0].models != "big,premium,small,supervisor,vision" {
		t.Fatalf("mints = %+v, want one key on the coder's factoryd aliases", calls)
	}

	store.setPolicy(factoryPolicy())
	s = NewServer(ServerOptions{Auth: fakeAuth{err: errors.New("not a JWT")}, Store: store, Minter: &fakeMinter{},
		LiteLLMURL: stub.URL, FactorydToken: testFactorydToken,
		Prices: fakePrices{"big": testPrice, "small": testPrice, "supervisor": testPrice, "vision": testPrice}})
	if rr := doFactorydChat(t, s.Routes("test"), testFactorydToken, "42", policy.PurposeVision, body); rr.Code != http.StatusForbidden || rr.Header().Get(HeaderDecision) != "refused_capability" {
		t.Fatalf("a class without vision_model = %d %q: %s, want 403 refused_capability", rr.Code, rr.Header().Get(HeaderDecision), rr.Body)
	}
}

// A session's call holds the gate reserve out of its card's headroom, and factoryd's
// call keeps the full headroom. With 0.40 EUR free and a 0.40 EUR reserve the worker's
// call is refused 402 refused_budget with the card's spent and the reserve. factoryd's is served.
func TestASessionsCallHoldsTheGateReserveOut(t *testing.T) {
	stub := newStubUpstream(t)
	call := func(id Identity) (*httptest.ResponseRecorder, *memStore) {
		stub.setResp(stubResp{status: http.StatusOK, body: `{}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}})
		store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "a", BudgetEUR: 5, SpentEUR: 4.6, Status: "running", Repository: "sf/code"})
		s := taskServer(fakeAuth{id: id}, store, &fakeMinter{}, stub.URL)
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("small")))
		rr := httptest.NewRecorder()
		s.Routes("test").ServeHTTP(rr, r)
		return rr, store
	}
	rr, store := call(Identity{TaskID: "a", SAUID: "u", Session: "s-1"})
	if rr.Code != http.StatusPaymentRequired || rr.Header().Get(HeaderDecision) != policy.RefusedBudget ||
		!strings.Contains(rr.Body.String(), "the card spent 4.60 EUR, and 0.40 EUR is held for the review and the audit") {
		t.Fatalf("session call = %d %s %s, want 402 refused_budget naming the spent and held EUR", rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
	}
	if len(store.reqs) != 1 || store.reqs[0].ReserveEUR != policy.DefaultGateReserveEUR {
		t.Fatalf("session hold requests = %+v, want ReserveEUR %v", store.reqs, policy.DefaultGateReserveEUR)
	}
	rr, store = call(Identity{TaskID: "a", SAUID: "u"})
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

func TestProviderLimitZaiBodyFreeze(t *testing.T) {
	pv := providerLimitPolicy()
	tests := []struct {
		name       string
		classes    string // the policy class the task holds
		resp       stubResp
		wantReset  string
		wantStatus int
	}{
		{
			// today's zai body: the naive stamp reads Asia/Singapore and
			// the reset carries the minute's margin
			name:       "zai body reads Asia/Singapore",
			classes:    "big",
			resp:       stubResp{status: http.StatusTooManyRequests, body: `{"error":{"message":"Usage limit reached for 5 hour. Your limit will reset at 2026-11-15 01:04:50","type":"rate_limit_error","param":null,"code":"429"}}`},
			wantReset:  "2026-11-14T17:05:50Z",
			wantStatus: http.StatusTooManyRequests,
		},
		{
			// a naive stamp with no zone of its own reads UTC
			name:       "a naive stamp with no tz reads UTC",
			classes:    "utc-class",
			resp:       stubResp{status: http.StatusTooManyRequests, body: `{"error":{"message":"Your limit will reset at 2026-11-15 01:04:50"}}`},
			wantReset:  "2026-11-15T01:05:50Z",
			wantStatus: http.StatusTooManyRequests,
		},
		{
			// a stamp with an offset reads as is
			name:    "an offset reset header reads as is",
			classes: "big",
			resp: stubResp{status: http.StatusTooManyRequests, body: `{"error":{"message":"rate limited"}}`,
				headers: map[string]string{"x-ratelimit-reset": "2026-11-15T01:04:50+08:00"}},
			wantReset:  "2026-11-14T17:05:50Z",
			wantStatus: http.StatusTooManyRequests,
		},
		{
			// a reset header beats an HTTP-date Retry-After
			name:    "a reset header beats a dated Retry-After",
			classes: "big",
			resp: stubResp{status: http.StatusTooManyRequests, body: `{"error":{"message":"rate limited"}}`,
				headers: map[string]string{"Retry-After": "Mon, 02 Nov 2026 01:04:50 GMT", "x-ratelimit-reset": "2026-11-15T01:04:50+08:00"}},
			wantReset:  "2026-11-14T17:05:50Z",
			wantStatus: http.StatusTooManyRequests,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := pv.Tree.Document
			store := newMemStore()
			task := Task{Classes: []string{tt.classes}, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running", ModelAlias: "big"}
			store.tasks[task.ID] = task
			store.setPolicy(policy.Version{ID: pv.ID, Commit: pv.Commit, Tree: policy.Tree{Document: doc}})
			stub := newStubUpstream(t)
			stub.setResp(tt.resp)
			s := taskServer(fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}}, store, &fakeMinter{}, stub.URL)
			rr := doChat(t, s.Routes("test"), chatBody("big"))
			if rr.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rr.Code, tt.wantStatus, rr.Body.String())
			}
			if got := rr.Header().Get(HeaderDecision); got != RefusedProviderLimit {
				t.Fatalf("decision = %q, want %q (body %s)", got, RefusedProviderLimit, rr.Body.String())
			}
			words := s.upstreamMessage([]byte(tt.resp.body))
			var body struct {
				Error struct{ Message string }
				Class string
				Reset string
				Words string
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatalf("body %s: %v", rr.Body.String(), err)
			}
			if body.Class != tt.classes || body.Reset != tt.wantReset || body.Words != words || body.Error.Message != words {
				t.Fatalf("body = {class %q reset %q words %q message %q}, want class %q reset %q words %q", body.Class, body.Reset, body.Words, body.Error.Message, tt.classes, tt.wantReset, words)
			}
			last := store.auditRows()
			if len(last) == 0 || last[len(last)-1].Decision != RefusedProviderLimit {
				t.Fatalf("audit rows %+v, want a %s row", last, RefusedProviderLimit)
			}
			if want := "provider limit for class " + tt.classes + ": reset " + tt.wantReset + ": " + words; last[len(last)-1].Reason != want {
				t.Fatalf("reason = %q, want %q", last[len(last)-1].Reason, want)
			}
		})
	}
}

// The class hold arms on the first dated refusal, and each later work call in the freeze
// is answered locally with the same refusal and no upstream request. A call after the
// lapse probes once and re-arms, and class_frozen and class_resumed rows land.
func TestProviderLimitHoldLocalRefusal(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore()
	task := Task{Classes: []string{"big"}, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running", ModelAlias: "big", Repository: "sf/code"}
	store.tasks[task.ID] = task
	pv := providerLimitPolicy()
	store.setPolicy(pv)
	s := taskServer(fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}}, store, &fakeMinter{}, stub.URL)
	base := time.Date(2026, 11, 14, 16, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base }
	h := s.Routes("test")

	// the first call reaches the upstream and arms the hold: zai's
	// Singapore reset 2026-11-15 01:04:50 reads 2026-11-14T17:04:50Z,
	// answered with its minute's margin
	first := `{"error":{"message":"Usage limit reached for 5 hour. Your limit will reset at 2026-11-15 01:04:50","type":"rate_limit_error","param":null,"code":"429"}}`
	stub.setResp(stubResp{status: http.StatusTooManyRequests, body: first})
	if rr := doChat(t, h, chatBody("big")); rr.Header().Get(HeaderDecision) != RefusedProviderLimit {
		t.Fatalf("the arming call = %d %q: %s, want a refused_provider_limit", rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
	}
	wantReset := "2026-11-14T17:05:50Z"
	if hits := len(stub.auths); hits != 1 {
		t.Fatalf("upstream hits after the arming call = %d, want 1", hits)
	}

	// a second call inside the freeze is answered locally: the same
	// until, no upstream request on the wire
	s.now = func() time.Time { return base.Add(time.Minute) }
	rr := doChat(t, h, chatBody("big"))
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get(HeaderDecision) != RefusedProviderLimit {
		t.Fatalf("the held call = %d %q: %s, want a local 429 refused_provider_limit", rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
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
	if rows := store.auditRows(); len(rows) != 2 || rows[1].Decision != RefusedProviderLimit || !strings.Contains(rows[1].Reason, "provider limit hold for class big") {
		t.Fatalf("audit rows %+v, want a local refused_provider_limit row on the held call", rows)
	}

	// a call after the lapse (now past until: the arm plus provider_recheck,
	// 15 minutes here) probes the upstream exactly once; the stub serves a
	// new dated refusal and the hold re-arms at the new reset
	s.now = func() time.Time { return base.Add(16 * time.Minute) }
	renewed := `{"error":{"message":"Usage limit reached for 5 hour. Your limit will reset at 2026-11-15 05:04:50","type":"rate_limit_error","param":null,"code":"429"}}`
	stub.setResp(stubResp{status: http.StatusTooManyRequests, body: renewed})
	rr = doChat(t, h, chatBody("big"))
	if rr.Header().Get(HeaderDecision) != RefusedProviderLimit {
		t.Fatalf("the post-lapse call = %d %q: %s, want refused_provider_limit", rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
	}
	if hits := len(stub.auths); hits != 2 {
		t.Fatalf("upstream hits after the post-lapse call = %d, want 2: one probe", hits)
	}
	if !strings.Contains(rr.Body.String(), "2026-11-14T21:05:50Z") {
		t.Fatalf("the post-lapse call's body %s, want the new reset 2026-11-14T21:05:50Z", rr.Body.String())
	}

	// and the freeze is back: a further call is answered locally again
	s.now = func() time.Time { return base.Add(17 * time.Minute) }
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

// The hold-clear door ends a class's hold on factoryd's token alone. Any other token
// is refused and the hold stays armed. A clear writes one class_resumed row, with no
// reset when no hold was armed, and the next call probes the upstream.
func TestHoldClearPath(t *testing.T) {
	stub := newStubUpstream(t)
	store := newMemStore()
	store.tasks["42"] = Task{Classes: []string{"big"}, ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running", ModelAlias: "big", Repository: "sf/code"}
	store.tasks["fc"] = Task{ID: "fc", Status: "waiting-human", Repository: "sf/code"}
	store.setPolicy(providerLimitPolicy())
	s := NewServer(ServerOptions{
		Auth:          fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
		Store:         store,
		Minter:        &fakeMinter{},
		LiteLLMURL:    stub.URL,
		Prices:        testPrices,
		FactorydToken: testFactorydToken,
	})
	base := time.Date(2026, 11, 14, 16, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base }
	h := s.Routes("test")

	// the first call arms the hold (TestProviderLimitHoldLocalRefusal's zai body)
	first := `{"error":{"message":"Usage limit reached for 5 hour. Your limit will reset at 2026-11-15 01:04:50","type":"rate_limit_error","param":null,"code":"429"}}`
	stub.setResp(stubResp{status: http.StatusTooManyRequests, body: first})
	if rr := doChat(t, h, chatBody("big")); rr.Header().Get(HeaderDecision) != RefusedProviderLimit {
		t.Fatalf("the arming call = %d %q: %s, want a refused_provider_limit", rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
	}
	stub.setResp(stubResp{status: http.StatusOK, body: `{}`})

	clear := func(bearer, task string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/hold/clear", strings.NewReader(`{"class":"big"}`))
		r.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if task != "" {
			r.Header.Set(HeaderFactoryTask, task)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		return rr
	}

	// no token, and a sandbox's token the identity check accepts: both
	// refused, the hold stays armed and the next call is answered locally
	for _, bearer := range []string{"", "forged-but-fakeAuth-ignores"} {
		if rr := clear(bearer, "fc"); rr.Code != http.StatusUnauthorized || rr.Header().Get(HeaderDecision) != "refused_auth" {
			t.Fatalf("a clear with bearer %q = %d %q: %s, want 401 refused_auth", bearer, rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
		}
		if rr := doChat(t, h, chatBody("big")); rr.Header().Get(HeaderDecision) != RefusedProviderLimit {
			t.Fatalf("the call after a refused clear = %d %q: %s, want the hold's local refusal", rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
		}
	}
	if hits := len(stub.auths); hits != 1 {
		t.Fatalf("upstream hits after the refused clears = %d, want 1: the hold stands", hits)
	}
	if events := store.eventRows(); len(events) != 1 {
		t.Fatalf("events after the refused clears = %+v, want the arm alone", events)
	}
	refused := 0
	for _, row := range store.auditRows() {
		if row.Decision == "refused_auth" && row.TaskID == "fc" {
			refused++
		}
	}
	if refused != 2 {
		t.Fatalf("refused_auth audit rows on fc = %d, want one per refused clear", refused)
	}

	// factoryd's clear on the pressing card ends the hold: one
	// class_resumed row on that card, with the hold's reset
	if rr := clear(testFactorydToken, "fc"); rr.Code != http.StatusOK || rr.Body.String() != "{\"class\":\"big\"}\n" {
		t.Fatalf("the clear = %d %q, want 200 naming the cleared class", rr.Code, rr.Body.String())
	}
	events := store.eventRows()
	if len(events) != 2 || events[1].Kind != "class_resumed" || events[1].TaskID != "fc" || events[1].Repository != "sf/code" ||
		events[1].Detail["class"] != "big" || events[1].Detail["reset"] != "2026-11-14T17:05:50Z" {
		t.Fatalf("events = %+v, want the arm then one class_resumed of class big on fc (sf/code)", events)
	}

	// inside the old freeze window the next call is the probe: served upstream
	s.now = func() time.Time { return base.Add(time.Minute) }
	if rr := doChat(t, h, chatBody("big")); rr.Code != http.StatusOK {
		t.Fatalf("the call after the clear = %d %s, want the probe served", rr.Code, rr.Body.String())
	}
	if hits := len(stub.auths); hits != 2 {
		t.Fatalf("upstream hits after the clear = %d, want 2: the hold is gone", hits)
	}

	// a clear of a class with no armed hold leaves its row too
	if rr := clear(testFactorydToken, "fc"); rr.Code != http.StatusOK {
		t.Fatalf("the second clear = %d %s, want 200", rr.Code, rr.Body.String())
	}
	if events = store.eventRows(); len(events) != 3 || events[2].Kind != "class_resumed" || events[2].TaskID != "fc" ||
		events[2].Detail["class"] != "big" || events[2].Detail["reset"] != nil {
		t.Fatalf("events after the second clear = %+v, want a third row, the class_resumed of class big on fc with no reset", events)
	}

	// a clear whose row the store refuses fails and leaves the hold armed
	stub.setResp(stubResp{status: http.StatusTooManyRequests, body: first})
	if rr := doChat(t, h, chatBody("big")); rr.Header().Get(HeaderDecision) != RefusedProviderLimit {
		t.Fatalf("the arming call = %d %q: %s, want a refused_provider_limit", rr.Code, rr.Header().Get(HeaderDecision), rr.Body.String())
	}
	hits := len(stub.auths)
	store.mu.Lock()
	store.failEvents = true
	store.mu.Unlock()
	if rr := clear(testFactorydToken, "fc"); rr.Code != http.StatusInternalServerError {
		t.Fatalf("the clear whose row the store refused = %d %s, want 500", rr.Code, rr.Body.String())
	}
	if rr := doChat(t, h, chatBody("big")); rr.Header().Get(HeaderDecision) != RefusedProviderLimit || len(stub.auths) != hits {
		t.Fatalf("the call after the failed clear = %d %q with %d upstream hits, want the hold's local refusal and %d hits", rr.Code, rr.Header().Get(HeaderDecision), len(stub.auths), hits)
	}
	if events = store.eventRows(); len(events) != 4 || events[3].Kind != "class_frozen" {
		t.Fatalf("events after the failed clear = %+v, want the new arm as the fourth and last row", events)
	}

	// every row was written under a deadline of a few seconds: a store
	// that stalls holds the calls of the gateway no longer than that
	store.mu.Lock()
	unbounded := store.unbounded
	store.mu.Unlock()
	if unbounded != 0 {
		t.Fatalf("%d event rows were written with no deadline within five seconds, want none", unbounded)
	}
}

// With a bound of 1 on a provider account, a second call reaches LiteLLM only after the
// first's answer ended. A call whose caller leaves while waiting books nothing and is
// audited client_canceled naming the account, and without a bound calls run side by side.
func TestProviderAccountBoundsCallsInFlight(t *testing.T) {
	bound := map[string]int{"zai-coding": 1}
	rig := func(t *testing.T, inFlight map[string]int) (*Server, *memStore, *flightStub) {
		up := &flightStub{arrived: make(chan struct{}, 2), release: make(chan struct{})}
		up.Server = httptest.NewServer(http.HandlerFunc(up.serve))
		t.Cleanup(up.Close)
		t.Cleanup(func() { close(up.release) })
		store := newMemStore(Task{Classes: coder, ModelAlias: "big", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
		s := NewServer(ServerOptions{
			Auth:  fakeAuth{id: Identity{Subject: "system:serviceaccount:factory:task-42", Namespace: "factory", TaskID: "42", SAUID: "sa-uid-1"}},
			Store: store, Minter: &fakeMinter{}, LiteLLMURL: up.URL,
			Prices: fakePrices{
				"big":   {In: 1e-6, Out: 4e-6, MaxOutput: 32768, InFlight: inFlight},
				"small": {In: 1e-7, Out: 4e-7, MaxOutput: 32768, InFlight: inFlight},
			},
		})
		return s, store, up
	}
	call := func(ctx context.Context, s *Server, model string, done chan<- *httptest.ResponseRecorder) {
		r := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(chatBody(model)))
		r.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		s.Routes("test").ServeHTTP(rr, r)
		done <- rr
	}
	arrive := func(t *testing.T, up *flightStub) {
		t.Helper()
		select {
		case <-up.arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("no call reached LiteLLM")
		}
	}
	// waiting returns once the store holds n holds, so the n-th call is
	// past its hold and at the account's slot, then gives it a moment there
	waiting := func(t *testing.T, store *memStore, n int) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			store.mu.Lock()
			held := len(store.holds)
			store.mu.Unlock()
			if held == n {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("holds = %d, want %d", held, n)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}

	t.Run("a call over the bound waits for the answer before it", func(t *testing.T) {
		s, store, up := rig(t, bound)
		done := make(chan *httptest.ResponseRecorder, 2)
		go call(context.Background(), s, "big", done)
		arrive(t, up)
		go call(context.Background(), s, "small", done)
		waiting(t, store, 2)
		if seen, _ := up.counts(); seen != 1 {
			t.Fatalf("LiteLLM saw %d calls while the first ran, want 1", seen)
		}
		up.release <- struct{}{}
		arrive(t, up)
		up.release <- struct{}{}
		for range 2 {
			if rr := <-done; rr.Code != http.StatusOK {
				t.Fatalf("status = %d (%s), want 200", rr.Code, rr.Body.String())
			}
		}
		if _, most := up.counts(); most != 1 {
			t.Fatalf("LiteLLM saw %d calls at once, want 1", most)
		}
	})

	t.Run("a caller that leaves while it waits never reaches LiteLLM", func(t *testing.T) {
		s, store, up := rig(t, bound)
		done := make(chan *httptest.ResponseRecorder, 2)
		go call(context.Background(), s, "big", done)
		arrive(t, up)
		ctx, cancel := context.WithCancel(context.Background())
		go call(ctx, s, "small", done)
		waiting(t, store, 2)
		cancel()
		rr := <-done
		if rr.Code != statusClientCanceled || rr.Header().Get(HeaderDecision) != "client_canceled" {
			t.Fatalf("waiting call = %d %q, want %d client_canceled", rr.Code, rr.Header().Get(HeaderDecision), statusClientCanceled)
		}
		rows := store.auditRows()
		want := "waited for a slot of provider account zai-coding, which bounds its calls in flight at 1: context canceled"
		if len(rows) != 1 || rows[0].Decision != "client_canceled" || rows[0].Reason != want || rows[0].ModelAlias != "small" {
			t.Fatalf("audit rows %+v, want one client_canceled row of small with reason %q", rows, want)
		}
		store.mu.Lock()
		held, spent := len(store.holds), store.tasks["42"].SpentEUR
		store.mu.Unlock()
		if held != 1 || spent != 2 {
			t.Fatalf("holds %d, spent %v EUR, want the first call's hold alone and 2 EUR spent", held, spent)
		}
		up.release <- struct{}{}
		if rr := <-done; rr.Code != http.StatusOK {
			t.Fatalf("first call = %d, want 200", rr.Code)
		}
		if seen, _ := up.counts(); seen != 1 {
			t.Fatalf("LiteLLM saw %d calls, want only the first", seen)
		}
	})

	for name, inFlight := range map[string]map[string]int{"no bound": nil, "a bound of 0": {"zai-coding": 0}} {
		t.Run(name+" runs calls side by side", func(t *testing.T) {
			s, _, up := rig(t, inFlight)
			done := make(chan *httptest.ResponseRecorder, 2)
			go call(context.Background(), s, "big", done)
			go call(context.Background(), s, "small", done)
			arrive(t, up)
			arrive(t, up)
			up.release <- struct{}{}
			up.release <- struct{}{}
			<-done
			<-done
			if _, most := up.counts(); most != 2 {
				t.Fatalf("LiteLLM saw at most %d calls at once, want 2", most)
			}
		})
	}
}

// flightStub is a LiteLLM whose answers wait for release, counting the
// calls it holds at once.
type flightStub struct {
	*httptest.Server
	mu        sync.Mutex
	now, most int
	seen      int
	arrived   chan struct{}
	release   chan struct{}
}

func (f *flightStub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.now++
	f.seen++
	f.most = max(f.most, f.now)
	f.mu.Unlock()
	f.arrived <- struct{}{}
	<-f.release
	f.mu.Lock()
	f.now--
	f.mu.Unlock()
	w.Header().Set("x-litellm-response-cost", "0.0001")
	w.Write([]byte(`{}`))
}

func (f *flightStub) counts() (seen, most int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen, f.most
}

// A call still using a superseded key finishes on it: the key is blocked
// only when its last call is done.
func TestSupersededKeyBlockedAfterItsCalls(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var mu sync.Mutex
	first := true
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		wait := first
		first = false
		mu.Unlock()
		if wait {
			started <- struct{}{}
			<-release
		}
		w.Header().Set("x-litellm-response-cost", "0.01")
		w.Write([]byte(`{}`))
	}))
	defer up.Close()
	store := newMemStore(Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, Status: "running"})
	minter := &fakeMinter{}
	s := taskServer(fakeAuth{id: Identity{TaskID: "42", SAUID: "u"}}, store, minter, up.URL)
	now := time.Date(2026, 9, 27, 23, 59, 0, 0, time.UTC)
	var clock sync.Mutex
	s.now = func() time.Time { clock.Lock(); defer clock.Unlock(); return now }

	done := make(chan int, 1)
	go func() { done <- doChat(t, s.Routes("test"), chatBody("small")).Code }()
	<-started // the first call runs on key 1
	store.setPolicy(testPolicy(2, 20))
	clock.Lock()
	now = now.Add(PolicyTTL) // version 2: key 2
	clock.Unlock()
	if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != http.StatusOK {
		t.Fatalf("call under the new version = %d", rr.Code)
	}
	if b := minter.blockedKeys(); len(b) != 0 {
		t.Fatalf("blocked %v while a call still runs on key 1, want none", b)
	}
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("the call on the superseded key = %d, want 200", code)
	}
	if b := minter.blockedKeys(); !reflect.DeepEqual(b, []string{"sk-task-key-1"}) {
		t.Fatalf("blocked = %v, want key 1 once its call is done", b)
	}
}
