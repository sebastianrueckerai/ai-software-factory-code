package acceptance

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	factorygateway "github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The acceptance harness: a console over stand-in stores — Forgejo, the
// task state, approvals, events, the chat's store and the operator
// gateway — so a test exercises a chat action end-to-end through the
// console's HTTP surface, as a human does. It is the console test rig's
// shape kept to what one tell of a card reads and writes.

const accProjectName = "ai-software-factory-" + "code"

// AcceptanceRig is the harness: the console's handler plus the stores it
// stands on, each recording what the actions did.
// openQuestion is a thread's stored open question (card #1345): its
// text and whether a reply has passed it once.
type openQuestion struct {
	text    string
	carried bool
}

// openQKey is a thread's open-question key in a fake's map.
func openQKey(repository, login string, conversation int64) string {
	return repository + " " + login + " " + strconv.FormatInt(conversation, 10)
}

// openQOf reads a thread's open question.
func openQOf(qs map[string]openQuestion, repository, login string, conversation int64) (string, bool) {
	q, ok := qs[openQKey(repository, login, conversation)]
	return q.text, ok && q.carried
}

// putOpenQ stores a thread's open question, or removes it when text is
// empty, and answers the map to keep.
func putOpenQ(qs map[string]openQuestion, repository, login string, conversation int64, text string, carried bool) map[string]openQuestion {
	k := openQKey(repository, login, conversation)
	if text == "" {
		delete(qs, k)
		return qs
	}
	if qs == nil {
		qs = map[string]openQuestion{}
	}
	qs[k] = openQuestion{text, carried}
	return qs
}

type AcceptanceRig struct {
	t *testing.T
	c *console.Console

	mu        sync.Mutex
	tasks     []factoryd.BoardTask
	approvals []factoryd.ApprovalRequest
	events    []kernel.Event
	msgs      []accMessage
	openQ     map[string]openQuestion
	atts      []factoryd.ChatAttachment
	proposals []*accProposal
	sessions  map[string]factoryd.ConsoleSession
	timelines *stubObjects // the sessions' timelines: a test seeds the steps
	commentN  int64
	tokenN    int
	challenge string // the PKCE challenge /login sent Forgejo
	replies   [][]string
	steered   []string // "task user: text" per steer call
	bus       *factoryd.EventBus
	chat      *policy.ChatConfig // the chat block the policy in force names
	intake    map[string]bool    // the repositories' closed intake switches
	// The configuration repository's fake (the pool-policy rig): infra
	// main's files by path under factory/, the branches' changes, the
	// guarded commits, pull requests and merges it landed with its counted
	// pull numbers, and the pool the policy in force holds, which only a
	// reload's activation (onReload) changes, never an acknowledgement
	// alone. forgejo is the fake's own URL.
	forgejo  string
	infra    map[string]string
	branches map[string][]AccFileChange
	prBranch map[int64]string
	commits  []AccInfraCommit
	pulls    []AccInfraPull
	merges   []AccInfraMerge
	prNext   int64
	reloads  int
	onReload func()
	pool     *policy.Escalation
	// The pool-funding seams: the login the fake Forgejo answers
	// (LoginAs), the repositories' writers (anna writes the code project
	// too) and the autonomy the loaded policy holds (SetLoadedAutonomy).
	user      string
	writers   map[string][]string
	autonomy  string
	mergeRule string
	approvers []string
}

// accMessage is one conversation row with the human it belongs to.
type accMessage struct {
	factoryd.ChatMessage
	Repository, Login string
}

// accProposal is one stored proposal or undo, used once at most.
type accProposal struct {
	factoryd.ChatProposal
	used time.Time
}

// NewAcceptanceRig builds the rig: logged out, with the code project's
// cards #5 t-m queued, #11 t-r running its session with pull
// request #9 and #13 t-e waiting on an answer, and no event recorded.
// steer wires the steer stub: every text handed to a task's session is
// recorded as "task user: text". It answers the rig and the project's
// chat path.
func NewAcceptanceRig(t *testing.T, steer bool) (*AcceptanceRig, string) {
	t.Helper()
	return newAcceptanceRig(t, steer, nil)
}

// NewMetricsRig builds the rig with figures wired as the console's
// Figures port: the metrics page of a logged-in human reads the port a
// test hands it.
func NewMetricsRig(t *testing.T, figures console.Metrics) (*AcceptanceRig, string) {
	t.Helper()
	a, _ := newAcceptanceRig(t, false, func(cfg *console.Config) { cfg.Figures = figures })
	return a, "/projects/" + accProjectName + "/metrics"
}

// newAcceptanceRig is the rig's builder; ports, when not nil, seats a
// test's own ports in the console's configuration before it is built.
func newAcceptanceRig(t *testing.T, steer bool, ports func(*console.Config)) (*AcceptanceRig, string) {
	t.Helper()
	a := &AcceptanceRig{t: t, sessions: map[string]factoryd.ConsoleSession{}, bus: factoryd.NewEventBus(),
		timelines: &stubObjects{}, prNext: 100, // the counted pull numbers, 101 first
		user: "sebastian", writers: map[string][]string{"sf/code": {"sebastian", "anna"}},
		mergeRule: policy.MergeHuman,
	}
	a.tasks = []factoryd.BoardTask{
		{Task: kernel.Task{ID: "t-m", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "maintenance",
			Repository: "sf/code", IssueNumber: 5, BudgetEUR: 3, SpentEUR: 0.4,
			Objective: "Fix the cache. It drops entries.\n\nAcceptance:\n- The cache keeps entries across a restart\n"}},
		{Task: kernel.Task{ID: "t-r", Kind: "agent", Status: "running", Gate: factoryd.GateSession, Track: policy.TrackDirect,
			Process: "maintenance", Repository: "sf/code", IssueNumber: 11, PRNumber: 9, Objective: "Speed up the board."}},
		{Task: kernel.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13,
			Objective: "Use a replica?"}},
	}
	fg := httptest.NewServer(http.HandlerFunc(a.serveForgejo))
	t.Cleanup(fg.Close)
	a.forgejo = fg.URL
	gw := httptest.NewServer(http.HandlerFunc(a.serveGateway))
	t.Cleanup(gw.Close)

	cfg := console.Config{
		PublicURL: "https://console.example", ForgejoURL: fg.URL, ForgejoPublicURL: "https://git.example",
		ClientID: "cid", ClientSecret: "csecret", SessionKey: []byte("0123456789abcdef0123456789abcdef"),
		Sessions: a, Tasks: a, Timelines: a.timelines, Policies: a, Costs: a, Approvals: a, Events: a, Chat: a, Projects: a, Receipts: a,
		Bus: a.bus,
		Writers: func(context.Context) (string, map[string][]string, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return "sf/code", maps.Clone(a.writers), nil
		},
		Writes: func(_ context.Context, repository, user string) (bool, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return slices.Contains(a.writers[repository], user), nil
		},
		// every project's chat token: the project agent's own decisions go out with it
		ChatToken: func(kernel.Project) string { return "chat-token" },
		Operator:  &factoryd.OperatorModel{GatewayURL: gw.URL, Token: "gw-token"},
		InfraRepo: kernel.Repo{Owner: "sf", Name: "infra"}, InfraToken: "config-token",
		ConfigRepo: "https://git.example/sf/infra", ConfigDir: "factory",
		CheckChange: func(context.Context, map[string][]byte) ([]string, error) { return nil, nil },
		PolicyReload: func(context.Context) error {
			a.mu.Lock()
			a.reloads++
			hook := a.onReload
			a.mu.Unlock()
			if hook != nil {
				hook()
			}
			return nil
		},
	}
	if steer {
		cfg.Steer = func(_ context.Context, taskID, user, text string) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.steered = append(a.steered, taskID+" "+user+": "+text)
			return nil
		}
	}
	cardReads(&cfg, a)
	cfg.Act, cfg.PoolDrawn = a.Act, a.PoolDrawn
	if ports != nil {
		ports(&cfg)
	}
	c, err := console.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.c = c
	return a, "/projects/" + accProjectName + "/chat"
}

// cardReads wires cfg's card reads over tasks: a card's digest is its head from the task row, the rig
// holds no card step, a card waiting on a human has its live case 1 as
// after the cases' heal, no case is read by its number, and the board
// digest is empty. Its case door draws nothing and refuses every answer:
// a rig that answers cards wires its own Act.
func cardReads(cfg *console.Config, tasks console.Tasks) {
	cfg.CardDigest = func(ctx context.Context, taskID string) (factoryd.CardDigest, error) {
		k, _, err := tasks.Task(ctx, taskID)
		return factoryd.CardDigest{Head: factoryd.DigestHead{Issue: int(k.IssueNumber), BudgetEUR: k.BudgetEUR, SpentEUR: k.SpentEUR,
			Status: k.Status, Gate: k.Gate}}, err
	}
	cfg.CardStep = func(context.Context, string, int, string, factoryd.TranscriptPointer) (string, error) {
		return "", factoryd.ErrNoStep("the acceptance rig holds no card step")
	}
	cfg.BoardDigest = func(context.Context, string) (factoryd.BoardDigest, error) { return factoryd.BoardDigest{}, nil }
	ownCases := func(ctx context.Context, taskID string) ([]factoryd.Case, error) {
		if k, ok, err := tasks.Task(ctx, taskID); err != nil || !ok || k.Status != "waiting-human" {
			return nil, err
		}
		return []factoryd.Case{{ID: 1, TaskID: taskID, Kind: factoryd.CaseOther, Status: factoryd.CaseAtHuman}}, nil
	}
	cfg.OpenCasesOf = ownCases
	// the desk holds every card's cases as OpenCasesOf reads them — a
	// test's seated cases, a waiting card's standing case, the case the
	// store opens for a request — each with the register's face stored on
	// its ask, as the Runner's passes write it when a case faces the
	// human
	cfg.CaseDesk = func(ctx context.Context, repository string) (factoryd.CaseDesk, error) {
		boards, err := tasks.BoardTasks(ctx, repository)
		d := factoryd.CaseDesk{Asks: map[int64]factoryd.CaseAsk{}}
		for _, bt := range boards {
			open, _ := cfg.OpenCasesOf(ctx, bt.ID)
			for _, k := range open {
				d.Cases = append(d.Cases, k)
				if factoryd.AnswersByOffers(k) {
					face := factoryd.FaceOf(k, factoryd.Facts{CaseFacts: factoryd.FactsOf(k), Card: bt.Task})
					d.Asks[k.ID] = factoryd.CaseAsk{Detail: factoryd.FaceKeys(face)}
				}
			}
		}
		return d, err
	}
	cfg.CaseSteps = func(context.Context, int64) ([]factoryd.CaseStep, error) { return nil, nil }
	cfg.CaseByID = func(_ context.Context, id int64) (factoryd.Case, error) {
		return factoryd.Case{}, fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
	}
	cfg.NewestAskCase = func(context.Context, string) (factoryd.Case, error) { return factoryd.Case{}, nil }
	cfg.Act = func(context.Context, factoryd.ActInput) (factoryd.ActResult, error) {
		return factoryd.ActResult{}, factoryd.ErrActRefused("this rig answers no case")
	}
	cfg.PoolDrawn = func(context.Context, string, time.Time) (policy.Draw, error) { return policy.Draw{}, nil }
	cfg.RoomFacts = func(context.Context, kernel.Task) (factoryd.CaseFacts, error) { return factoryd.CaseFacts{}, nil }
	// the rigs keep no review or audit rows: every approval passes the gate
	cfg.CheckMerge = func(context.Context, string, int64, string) error { return nil }
	// the rest of the seams New requires: a rig that drives one wires its own
	// over these; those that wire theirs later replace them
	cfg.DeploymentHealth = func(context.Context, kernel.Project, string, string) (string, error) { return "", nil }
	cfg.ClusterFacts = func(context.Context, string, string, time.Time, time.Time, bool) (string, error) { return "", nil }
	if cfg.AnswerPlan == nil {
		cfg.AnswerPlan = func(context.Context, string, int, int, string, string, string) error { return nil }
	}
	if cfg.AnswerPlanQuestions == nil {
		cfg.AnswerPlanQuestions = func(context.Context, string, int, []factoryd.PlanAnswer, string) error { return nil }
	}
	cfg.DecideHoldout = func(context.Context, string, int, int, string, string) error { return nil }
	cfg.GrantCriteria = func(context.Context, string, string, int64) (int, error) { return 0, nil }
	cfg.DecideCriterion = func(context.Context, string, string, string, string, string) error { return nil }
	cfg.ConfirmDeliveredCriteria = func(context.Context, string, string, string) (int, error) { return 0, nil }
	cfg.RetryCard = func(context.Context, string, string) (int64, error) { return 0, nil }
	cfg.GoCard = func(context.Context, string, string) (int64, error) { return 0, nil }
	cfg.HoldCard = func(context.Context, string, string, string, string) (factoryd.HoldResult, error) {
		return factoryd.HoldResult{}, nil
	}
	cfg.ReleaseCardHold = func(context.Context, string) (bool, error) { return false, nil }
	cfg.CloseCard = func(context.Context, string, string) error { return nil }
	cfg.RecordCloseAnswer = func(context.Context, string, string, string) (int64, error) { return 1, nil }
	cfg.DropCloseAnswer = func(context.Context, int64) error { return nil }
	cfg.RerunStall = func(context.Context, string, string) error { return nil }
	cfg.DismissStall = func(context.Context, string, string, string) error { return nil }
	cfg.RetryRoll = func(context.Context, kernel.Task) error { return nil }
	cfg.RetryFollow = func(context.Context, kernel.Task) error { return nil }
	cfg.Replan = func(context.Context, string, string, string, bool) (string, error) { return "", nil }
	cfg.DeployNow = func(context.Context, string, string, string, string) (string, error) { return "", factoryd.ErrNotHeld }
	cfg.CheckProject = func(context.Context, string, []byte) ([]string, error) { return nil, nil }
	cfg.MainExists = func(context.Context, kernel.Repo) (bool, error) { return false, nil }
	cfg.ReconcileError = func(string) string { return "" }
	cfg.AddCollaborator = func(context.Context, kernel.Repo, string, string) error { return nil }
	cfg.SetIssueDependency = func(context.Context, kernel.Repo, int64, int64, bool) error { return nil }
}

// Login logs the human in as Forgejo answers the OAuth flow and answers
// their session cookie and form token.
func (a *AcceptanceRig) Login(t *testing.T) (*http.Cookie, string) {
	t.Helper()
	rec := a.request(http.MethodGet, "/login", nil, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("/login = %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.challenge = loc.Query().Get("code_challenge")
	a.mu.Unlock()
	state := cookieValue(rec, "__Host-console-login")
	if state == "" {
		t.Fatal("/login set no login cookie")
	}
	cb := a.request(http.MethodGet, "/auth/callback?code=the-code&state="+url.QueryEscape(loc.Query().Get("state")), nil,
		&http.Cookie{Name: "__Host-console-login", Value: state, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}) // #nosec G124 -- test harness cookie stub
	ck := cookieValue(cb, "__Host-console")
	if cb.Code != http.StatusSeeOther || ck == "" {
		t.Fatalf("the callback = %d, session cookie set: %v", cb.Code, ck != "")
	}
	session := &http.Cookie{Name: "__Host-console", Value: ck, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode} // #nosec G124 -- test harness cookie stub
	page := a.request(http.MethodGet, "/", nil, session)
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(page.Body.Bytes())
	if page.Code != http.StatusOK || m == nil {
		t.Fatalf("the board after the login = %d, a form token on it: %v", page.Code, m != nil)
	}
	return session, string(m[1])
}

// LoginAs logs the human named login in — the fake Forgejo answers the
// OAuth flow with their name — and answers their session cookie and form
// token. The rig's writers hold sebastian and anna.
func (a *AcceptanceRig) LoginAs(t *testing.T, login string) (*http.Cookie, string) {
	t.Helper()
	a.mu.Lock()
	a.user = login
	a.mu.Unlock()
	return a.Login(t)
}

// Handler is the console's HTTP handler, for tests that need a real server
// (streaming SSE through httptest.ResponseRecorder drops writes because it
// does not implement SetWriteDeadline).
func (a *AcceptanceRig) Handler() http.Handler { return a.c }

// Steered answers the steer calls recorded so far.
func (a *AcceptanceRig) Steered() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.steered)
}

// Events answers the event spine's rows, oldest first.
func (a *AcceptanceRig) Events() []kernel.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.events)
}

// ToolCalls answers the conversation's tool-call rows of repository for
// login, oldest first.
func (a *AcceptanceRig) ToolCalls(repository, login string) []factoryd.ChatToolCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []factoryd.ChatToolCall
	for _, m := range a.msgs {
		if m.Repository == repository && m.Login == login {
			out = append(out, m.ToolCalls...)
		}
	}
	return out
}

// Reply scripts the next model calls: each reply is one call's stream
// chunks, made with Say and Call.
func (a *AcceptanceRig) Reply(replies ...[]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.replies = append(a.replies, replies...)
}

// Say is a chunk of the answer's text.
func Say(s string) string { return operatorChunk(map[string]any{"content": s}) }

// Call is a chunk of tool calls, each name and arguments JSON at indexes
// 0, 1, …, with ids call_<n>, n counting from first.
func Call(first int, nameArgs ...string) string {
	var calls []any
	for i := 0; i < len(nameArgs); i += 2 {
		calls = append(calls, map[string]any{"index": i / 2, "id": fmt.Sprintf("call_%d", first+i/2), "type": "function",
			"function": map[string]any{"name": nameArgs[i], "arguments": nameArgs[i+1]}})
	}
	return operatorChunk(map[string]any{"tool_calls": calls})
}

// operatorChunk is one streamed answer chunk carrying delta.
func operatorChunk(delta map[string]any) string {
	b, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": delta}}})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// requestRaw runs req on the console with ck added.
func (a *AcceptanceRig) requestRaw(req *http.Request, ck *http.Cookie) *httptest.ResponseRecorder {
	if ck != nil {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	a.c.ServeHTTP(rec, req)
	return rec
}

func (a *AcceptanceRig) request(method, path string, form url.Values, ck *http.Cookie) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return a.requestRaw(req, ck)
}

// cookieValue is the response's Set-Cookie value of name, "" when none.
func cookieValue(rec *httptest.ResponseRecorder, name string) string {
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == name {
			return ck.Value
		}
	}
	return ""
}

// serveGateway answers the operator's streamed completion with the next
// scripted reply.
func (a *AcceptanceRig) serveGateway(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer gw-token" {
		http.Error(w, "not the operator's call", http.StatusInternalServerError)
		return
	}
	// a naming call (roadmap 304) answers nothing and consumes no reply:
	// today's head stands
	if r.Header.Get(factorygateway.HeaderFactoryPurpose) == policy.PurposeTitle {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", operatorChunk(map[string]any{"content": ""}))
		return
	}
	if len(a.replies) == 0 {
		a.t.Errorf("an unscripted model call")
		http.Error(w, "unscripted", http.StatusInternalServerError)
		return
	}
	reply := a.replies[0]
	a.replies = a.replies[1:]
	w.Header().Set("Content-Type", "text/event-stream")
	for _, line := range append(reply, "[DONE]") {
		fmt.Fprintf(w, "data: %s\n\n", line)
	}
}

// serveForgejo is the fake Forgejo: the OAuth endpoints, the reviews and
// comments a tell writes, and the reads the board needs.
func (a *AcceptanceRig) serveForgejo(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.URL.Path == "/login/oauth/access_token" {
		if err := r.ParseForm(); err != nil {
			a.t.Errorf("token form: %v", err)
		}
		if r.PostForm.Get("grant_type") == "authorization_code" {
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != a.challenge {
				http.Error(w, `{"error":"unauthorized_client","error_description":"failed PKCE code challenge"}`, http.StatusBadRequest)
				return
			}
		}
		a.tokenN++
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("access-%d", a.tokenN), // #nosec G104 -- test harness stub response
			"refresh_token": fmt.Sprintf("refresh-%d", a.tokenN), "token_type": "bearer", "expires_in": 3600})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/infra/") {
		a.serveInfra(w, r)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
		_ = json.NewEncoder(w).Encode(map[string]any{"login": a.user}) // #nosec G104 -- test harness stub response
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body) // #nosec G104 -- test harness stub request
		a.commentN++
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": a.commentN}) // #nosec G104 -- test harness stub response
	default:
		http.NotFound(w, r)
	}
}

// Sessions: the logins in memory, sealed as the store keeps them.

func (a *AcceptanceRig) SaveConsoleSession(_ context.Context, sess factoryd.ConsoleSession) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessions[sess.IDHash] = sess
	return nil
}

func (a *AcceptanceRig) ConsoleSessionByHash(_ context.Context, hash string) (factoryd.ConsoleSession, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	row, ok := a.sessions[hash]
	if !ok || time.Now().After(row.ExpiresAt) {
		delete(a.sessions, hash)
		return factoryd.ConsoleSession{}, false, nil
	}
	return row, true, nil
}

func (a *AcceptanceRig) DeleteConsoleSession(_ context.Context, hash string) error {
	return nil
}

func (a *AcceptanceRig) TouchConsoleSession(_ context.Context, hash string, seenAt time.Time) (bool, error) {
	return false, nil
}

func (a *AcceptanceRig) UpdateConsoleSessionTokens(_ context.Context, login, access, refresh string, expiry time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for hash, row := range a.sessions {
		if row.Login == login {
			row.Access, row.Refresh, row.TokenExpiry = access, refresh, expiry
			a.sessions[hash] = row
		}
	}
	return nil
}

func (a *AcceptanceRig) PurgeConsoleSessions(_ context.Context, at time.Time) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var n int64
	for hash, row := range a.sessions {
		if row.ExpiresAt.Before(at) {
			delete(a.sessions, hash)
			n++
		}
	}
	return n, nil
}

// Tasks: the board's cards in memory.

func (a *AcceptanceRig) Task(_ context.Context, id string) (kernel.Task, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range a.tasks {
		if t.ID == id {
			return t.Task, true, nil
		}
	}
	return kernel.Task{}, false, nil
}

func (a *AcceptanceRig) ParentEnds(_ context.Context, ids []string) (map[string]time.Time, error) {
	return nil, nil
}

func (a *AcceptanceRig) TaskStatuses(_ context.Context, ids []string) (map[string]string, error) {
	return nil, nil
}

// TaskByIssue mirrors PGStore.TaskByIssue: the live card first, the
// newest one among the rest.
func (a *AcceptanceRig) TaskByIssue(_ context.Context, repository string, issue int64) (kernel.Task, bool, error) {
	return kernel.Task{}, false, nil
}

func (a *AcceptanceRig) BoardTasks(_ context.Context, repository string) ([]factoryd.BoardTask, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cards := slices.DeleteFunc(slices.Clone(a.tasks), func(t factoryd.BoardTask) bool {
		return t.Repository != repository || t.Kind == factoryd.KindChat || kernel.Final(t.Status)
	})
	factoryd.SortBoardTasks(cards)
	return cards, nil
}

// ChainFacts: the rig's cards ride no chain.
func (a *AcceptanceRig) ChainFacts(context.Context, string, int64) (factoryd.ChainFacts, error) {
	return factoryd.ChainFacts{}, nil
}

// ProjectImageParks: the rig's cards wait for no image.
func (a *AcceptanceRig) ProjectImageParks(context.Context, string) ([]factoryd.ImagePark, error) {
	return nil, nil
}

func (a *AcceptanceRig) FinishedTasks(_ context.Context, q factoryd.FinishedQuery) ([]factoryd.BoardTask, int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	page, rest := factoryd.FinishedPage(a.tasks, q)
	return page, rest, nil
}

func (a *AcceptanceRig) BoardTask(_ context.Context, id string) (factoryd.BoardTask, bool, error) {
	return factoryd.BoardTask{}, false, nil
}

// MergeReceipt is the task's stored receipt (the Receipts seam): the row
// a test seeds, none for a task without one.
func (a *AcceptanceRig) MergeReceipt(_ context.Context, taskID string) (factoryd.MergeReceipt, bool, error) {
	return factoryd.MergeReceipt{}, false, nil
}

// PlanRevision answers the seated revisions of plan id, the newest when n
// is 0, as the fakeTasks the internal rig reads does.
func (a *AcceptanceRig) PlanRevision(_ context.Context, id string, n int) (factoryd.PlanRevision, bool, error) {
	return factoryd.PlanRevision{}, false, nil
}

// PlanQuestions answers the seated questions of plan id's revision, keyed
// "task revision" as the internal rig's fake holds them.
func (a *AcceptanceRig) PlanQuestions(_ context.Context, id string, revision int) ([]factoryd.PlanQuestion, error) {
	return nil, nil
}

func (a *AcceptanceRig) PlanProofs(context.Context, string) ([]factoryd.PlanProof, error) {
	return nil, nil
}

func (a *AcceptanceRig) PlanCards(context.Context, string) ([]kernel.Task, error) { return nil, nil }
func (a *AcceptanceRig) PlanDelivered(context.Context, string) (bool, kernel.Task, error) {
	return true, kernel.Task{}, nil
}
func (a *AcceptanceRig) CriteriaVerdicts(context.Context, string) ([]factoryd.CriterionVerdict, error) {
	return nil, nil
}

func (a *AcceptanceRig) Dependencies(_ context.Context, id string) ([]factoryd.Dependency, error) {
	return nil, nil
}

func (a *AcceptanceRig) Dependents(context.Context, string) ([]factoryd.Dependency, error) {
	return nil, nil
}

func (a *AcceptanceRig) RollCarries(context.Context, string) ([]kernel.Task, error) {
	return nil, nil
}

func (a *AcceptanceRig) SetBrief(context.Context, string, string, string, bool) error { return nil }
func (a *AcceptanceRig) MarkChatFiled(context.Context, string, int64, string) error   { return nil }

func (a *AcceptanceRig) SetTaskAccent(context.Context, string, string) error { return nil }

func (a *AcceptanceRig) SetObjective(context.Context, string, string) error { return nil }

func (a *AcceptanceRig) RaiseTaskBudget(_ context.Context, id string, eur float64) (float64, float64, error) {
	return 0, 0, nil
}

// Act is the room's door, which no test here walks.
func (a *AcceptanceRig) Act(context.Context, factoryd.ActInput) (factoryd.ActResult, error) {
	a.t.Errorf("an unexpected Act")
	return factoryd.ActResult{}, nil
}

// toInt reads a number from an event detail or an answer's args: float64
// after a JSON trip, int or int64 when built in process.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}

func (a *AcceptanceRig) AddTaskDeps(_ context.Context, id string, deps []string) error {
	return nil
}

func (a *AcceptanceRig) RemoveTaskDeps(_ context.Context, id string, deps []string) error {
	return nil
}

// Approvals: the approval_requests table in memory.

func (a *AcceptanceRig) ApprovalRequests(_ context.Context, status string) ([]factoryd.ApprovalRequest, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []factoryd.ApprovalRequest
	for _, q := range a.approvals {
		if q.Status == status {
			out = append(out, q)
		}
	}
	return out, nil
}

func (a *AcceptanceRig) DecideApproval(_ context.Context, id int64, kind, status, by, note string) error {
	return nil
}

// SetLoadedMergeRule installs the merge rule the policy in force holds
// for the code project's own pull requests — auto completes the
// full-autonomy pair with an autonomous chat level. A reload's
// activation is its only honest caller.
func (a *AcceptanceRig) SetLoadedMergeRule(rule string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mergeRule = rule
}

// SetLoadedApprovers installs the approvers the policy in force names,
// nil the shipped pair again. A reload's activation is its only honest
// caller.
func (a *AcceptanceRig) SetLoadedApprovers(logins []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.approvers = logins
}

// SetLoadedChat installs the chat block the policy in force names, a
// custom confirm list for one.
func (a *AcceptanceRig) SetLoadedChat(chat *policy.ChatConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.chat = chat
}

// AddProjectWriter seats login as a writer of the code project, a
// writer of its repository without the approvers' authority.
func (a *AcceptanceRig) AddProjectWriter(login string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.writers["sf/code"] = append(a.writers["sf/code"], login)
}

// ExpireProposal moves the proposal named by token into the past, the
// store's own expiry: the press that would answer it finds nothing.
func (a *AcceptanceRig) ExpireProposal(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.proposals {
		if p.Token == token {
			p.ExpiresAt = time.Now().Add(-time.Second)
		}
	}
}

// Events: the event spine in memory.

// appendEventLocked stores e on the event spine with a.mu held, so a
// write and its audit row commit as one. It answers the stored row.
func (a *AcceptanceRig) appendEventLocked(e kernel.Event) (kernel.Event, error) {
	e.ID = int64(len(a.events) + 1)
	if e.At.IsZero() {
		e.At = time.Now()
	}
	a.events = append(a.events, e)
	return e, nil
}

func (a *AcceptanceRig) Record(_ context.Context, e kernel.Event) (int64, error) {
	if e.Repository == "" || e.Kind == "" {
		return 0, fmt.Errorf("event: repository and kind are required")
	}
	a.mu.Lock()
	stored, err := a.appendEventLocked(e)
	a.mu.Unlock()
	if err != nil {
		return 0, err
	}
	a.bus.Publish(stored)
	return stored.ID, nil
}

// PoolDrawn mirrors PGStore.PoolDrawn: the pool draws of repository's
// cards in the UTC calendar month of month, every rung's but a human's,
// in three parts.
func (a *AcceptanceRig) PoolDrawn(_ context.Context, repository string, month time.Time) (policy.Draw, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	month = month.UTC()
	from := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	until := from.AddDate(0, 1, 0)
	var d policy.Draw
	for _, e := range a.events {
		if e.Repository != repository || e.Kind != kernel.EventCardFunded && e.Kind != kernel.EventCardExtended ||
			e.Detail["pool"] != true || e.At.Before(from) || !e.At.Before(until) {
			continue
		}
		if rung, ok := toInt(e.Detail["rung"]); ok && rung == 3 {
			continue
		}
		sessions, _ := toInt(e.Detail["sessions"])
		seconds, _ := toInt(e.Detail["agent_time_s"])
		eur, _ := e.Detail["amount_eur"].(float64)
		d = d.Plus(policy.Draw{Sessions: sessions, AgentTime: time.Duration(seconds) * time.Second, EUR: eur})
	}
	return d, nil
}

func (a *AcceptanceRig) ProjectEvents(_ context.Context, repository string, after int64, limit int) ([]kernel.Event, error) {
	return nil, nil
}

func (a *AcceptanceRig) FiledPR(_ context.Context, name string) (int64, bool, error) {
	return 0, false, nil
}

func (a *AcceptanceRig) TaskEvents(_ context.Context, id string, limit int) ([]kernel.Event, error) {
	return nil, nil
}

func (a *AcceptanceRig) TaskEventsFor(ctx context.Context, ids []string, limit int) (map[string][]kernel.Event, error) {
	return nil, nil
}

func (a *AcceptanceRig) TaskEventsOfKind(_ context.Context, id, kind string, limit int) ([]kernel.Event, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []kernel.Event
	for i := len(a.events) - 1; i >= 0 && len(out) < limit; i-- {
		if a.events[i].TaskID == id && a.events[i].Kind == kind {
			out = append(out, a.events[i])
		}
	}
	return out, nil
}

func (a *AcceptanceRig) ClosedAsks(context.Context, []string) (map[string]factoryd.ClosedAsk, error) {
	return map[string]factoryd.ClosedAsk{}, nil
}

func (a *AcceptanceRig) NewestTaskEvents(_ context.Context, tasks []string) (map[string]kernel.Event, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]kernel.Event{}
	for i := len(a.events) - 1; i >= 0; i-- {
		e := a.events[i]
		if slices.Contains(tasks, e.TaskID) {
			if _, ok := out[e.TaskID]; !ok {
				out[e.TaskID] = e
			}
		}
	}
	return out, nil
}

// Chat: the conversations, proposals and spend in memory.

func (a *AcceptanceRig) EnsureChatTask(_ context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error) {
	id := factoryd.ChatTaskID(name, time.Time{}, at)
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.tasks {
		if a.tasks[i].ID == id {
			a.tasks[i].BudgetEUR = max(a.tasks[i].BudgetEUR, budget)
			return a.tasks[i].Task, nil
		}
	}
	t := kernel.Task{ID: id, Kind: factoryd.KindChat, Status: "running", BudgetEUR: budget, Repository: repository}
	a.tasks = append(a.tasks, factoryd.BoardTask{Task: t})
	return t, nil
}

func (a *AcceptanceRig) AddAsk(ctx context.Context, repository, login string, m factoryd.ChatMessage, _ factoryd.PokeDelivery) (int64, error) {
	return a.AddChatMessage(ctx, repository, login, m)
}

func (a *AcceptanceRig) AddChatMessage(_ context.Context, repository, login string, m factoryd.ChatMessage) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m.ID = a.nextID()
	m.At = time.Now()
	m.Conversation = 1
	a.msgs = append(a.msgs, accMessage{ChatMessage: m, Repository: repository, Login: login})
	if q := factoryd.OpenedQuestion(m); q != "" {
		a.openQ = putOpenQ(a.openQ, repository, login, m.Conversation, q, false)
	}
	return m.ID, nil
}

func (a *AcceptanceRig) ChatOpenQuestion(_ context.Context, repository, login string, conversation int64) (string, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	q, passed := openQOf(a.openQ, repository, login, conversation)
	return q, passed, nil
}

func (a *AcceptanceRig) PutChatQuestion(_ context.Context, repository, login string, conversation int64, question string, carried bool) error {
	return nil
}

// nextID is one past the highest message id; a.mu held.
func (a *AcceptanceRig) nextID() int64 {
	var n int64
	for _, m := range a.msgs {
		n = max(n, m.ID)
	}
	return n + 1
}

func (a *AcceptanceRig) AddChatAttachment(_ context.Context, _ string, _ string, at factoryd.ChatAttachment) (factoryd.ChatAttachment, error) {
	return factoryd.ChatAttachment{}, nil
}

func (a *AcceptanceRig) ChatAttachments(_ context.Context, _ string, _ string, _ int64) ([]factoryd.ChatAttachment, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.atts), nil
}

func (a *AcceptanceRig) ChatAttachmentByID(_ context.Context, _ string, id int64) (factoryd.ChatAttachment, bool, error) {
	return factoryd.ChatAttachment{}, false, nil
}

func (a *AcceptanceRig) ChatMessages(_ context.Context, repository, login string, _ int64, limit int) ([]factoryd.ChatMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var all []factoryd.ChatMessage
	for _, m := range a.msgs {
		if m.Repository == repository && m.Login == login {
			all = append(all, m.ChatMessage)
		}
	}
	return all[max(0, len(all)-limit):], nil
}

func (a *AcceptanceRig) ChatRequestsBefore(_ context.Context, repository, login string, conversation, before int64) ([]factoryd.ChatMessage, error) {
	return nil, nil
}

func (a *AcceptanceRig) ChatMessagesAfter(_ context.Context, repository, login string, _, after int64, limit int) ([]factoryd.ChatMessage, error) {
	return nil, nil
}

func (a *AcceptanceRig) ChatAsks(_ context.Context, repository, login string) ([]factoryd.ChatAsk, error) {
	return nil, nil
}

func (a *AcceptanceRig) CurrentConversation(context.Context, string, string) (int64, error) {
	return 1, nil
}

func (a *AcceptanceRig) NewConversation(context.Context, string, string) (int64, error) {
	return 1, nil
}

func (a *AcceptanceRig) SideConversation(context.Context, string, string, string) (int64, error) {
	return 2, nil
}

func (a *AcceptanceRig) Conversations(context.Context, string, string) ([]factoryd.ChatConversation, error) {
	return nil, nil
}

func (a *AcceptanceRig) ProjectConversations(context.Context, string) ([]factoryd.ChatConversation, error) {
	return nil, nil
}

func (a *AcceptanceRig) ProposalStates(_ context.Context, _, _ string, tokens []string, now time.Time) ([]factoryd.ProposalState, error) {
	return nil, nil
}

func (a *AcceptanceRig) ProjectMonthSpend(context.Context, string, time.Time) (factoryd.ProjectSpend, error) {
	return factoryd.ProjectSpend{}, nil
}

func (a *AcceptanceRig) TaskSpendSince(context.Context, string, time.Time) (float64, error) {
	return 0, nil
}

// BudgetStoppedThreads are the humans of repository whose one thread
// ends on the chat budget's stop, as the store's query reads them.
func (a *AcceptanceRig) BudgetStoppedThreads(_ context.Context, repository string) ([]factoryd.ChatConversation, error) {
	return nil, nil
}

func (a *AcceptanceRig) PutProposal(_ context.Context, p factoryd.ChatProposal) error {
	if (p.Kind == "ask") != p.ExpiresAt.IsZero() {
		return factoryd.ErrProposalExpiry
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.proposals = append(a.proposals, &accProposal{ChatProposal: p})
	return nil
}

func (a *AcceptanceRig) ReadProposal(_ context.Context, kind, token, repository, login string, now time.Time) (factoryd.ChatProposal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.proposals {
		if p.Kind != kind || p.Token != token || p.Repository != repository {
			continue
		}
		switch {
		case p.Login != login:
			return factoryd.ChatProposal{}, factoryd.ErrOthersProposal
		case !p.used.IsZero():
			return factoryd.ChatProposal{}, factoryd.ErrUsedProposal
		case !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt):
			return factoryd.ChatProposal{}, factoryd.ErrNoProposal
		}
		return p.ChatProposal, nil
	}
	return factoryd.ChatProposal{}, factoryd.ErrNoProposal
}

func (a *AcceptanceRig) TakeProposal(_ context.Context, kind, token, repository, login string, now time.Time) (factoryd.ChatProposal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.proposals {
		if p.Kind != kind || p.Token != token || p.Repository != repository || !p.used.IsZero() || !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt) {
			continue
		}
		if p.Login != login {
			return factoryd.ChatProposal{}, factoryd.ErrOthersProposal
		}
		p.used = now
		return p.ChatProposal, nil
	}
	return factoryd.ChatProposal{}, factoryd.ErrNoProposal
}

func (a *AcceptanceRig) PurgeProposals(_ context.Context, before time.Time) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.proposals)
	a.proposals = slices.DeleteFunc(a.proposals, func(p *accProposal) bool {
		return !p.ExpiresAt.IsZero() && p.ExpiresAt.Before(before) && (p.used.IsZero() || p.Kind == "undo") ||
			askDead(a.rowsOf(p.Repository, p.Login), p.ChatProposal)
	})
	return int64(n - len(a.proposals)), nil
}

func (a *AcceptanceRig) LiveAskBinds(_ context.Context, repository, login string, conversation int64, now time.Time) ([]factoryd.ChatProposal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rows := threadRows(a.rowsOf(repository, login), conversation)
	var binds []factoryd.ChatProposal
	for _, p := range a.proposals {
		if p.Repository == repository && p.Login == login && p.Conversation == conversation && askLive(rows, p.ChatProposal, p.used, now) {
			binds = append(binds, p.ChatProposal)
		}
	}
	return binds, nil
}

func (a *AcceptanceRig) OpenChatAsks(_ context.Context, repository, login string) ([]factoryd.ChatMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return openAsks(a.rowsOf(repository, login)), nil
}

// rowsOf are login's rows on repository, every thread's, oldest first,
// a.mu held.
func (a *AcceptanceRig) rowsOf(repository, login string) []factoryd.ChatMessage {
	var rows []factoryd.ChatMessage
	for _, m := range a.msgs {
		if m.Repository == repository && m.Login == login {
			rows = append(rows, m.ChatMessage)
		}
	}
	return rows
}

// threadRows are the rows of thread n among rows.
func threadRows(rows []factoryd.ChatMessage, n int64) []factoryd.ChatMessage {
	var out []factoryd.ChatMessage
	for _, m := range rows {
		if m.Conversation == n {
			out = append(out, m)
		}
	}
	return out
}

// openAsks are the open ask rows (factoryd.AskOpen) of rows, one human's
// rows of every thread, oldest first, as the store's OpenChatAsks reads.
func openAsks(rows []factoryd.ChatMessage) []factoryd.ChatMessage {
	var out []factoryd.ChatMessage
	for _, m := range rows {
		thread := threadRows(rows, m.Conversation)
		if m.Kind == factoryd.MessageAsk && factoryd.AskOpen(thread, slices.IndexFunc(thread, func(n factoryd.ChatMessage) bool { return n.ID == m.ID })) {
			out = append(out, m)
		}
	}
	return out
}

// askLive says ask binding p, used at used, is live at now in its thread's
// rows, as the store's LiveAskBinds reads it: untaken, within an expiry
// the rule before stored, and named by an open ask.
func askLive(rows []factoryd.ChatMessage, p factoryd.ChatProposal, used, now time.Time) bool {
	i := slices.IndexFunc(rows, func(m factoryd.ChatMessage) bool { return m.Kind == factoryd.MessageAsk && m.Proposal == p.Token })
	return p.Kind == "ask" && used.IsZero() && (p.ExpiresAt.IsZero() || !p.ExpiresAt.Before(now)) && i >= 0 && factoryd.AskOpen(rows, i)
}

// askDead says ask binding p is the binding of a closed ask among rows,
// one human's rows of every thread, which the store's purge deletes.
func askDead(rows []factoryd.ChatMessage, p factoryd.ChatProposal) bool {
	thread := threadRows(rows, p.Conversation)
	i := slices.IndexFunc(thread, func(m factoryd.ChatMessage) bool { return m.Kind == factoryd.MessageAsk && m.Proposal == p.Token })
	return p.Kind == "ask" && i >= 0 && !factoryd.AskOpen(thread, i)
}

// Projects: the code project, a coder of maintenance, and no others.

func (a *AcceptanceRig) Projects(ctx context.Context) ([]kernel.Project, error) {
	v, _, _ := a.CurrentPolicy(ctx)
	return []kernel.Project{{Name: accProjectName, Repository: "sf/code", MergeRule: "human", Objects: policy.ObjectsSeed,
		Agents: "coder", File: true, Process: "maintenance", Tracks: v.Tree.Processes["maintenance"].Tracks,
		Namespaces: []string{"factory"},
		Tokens:     policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge}}}, nil
}

// Policies and Costs: the shipped default policy with the maintenance
// process, no ledger rows.

func (a *AcceptanceRig) CurrentPolicy(context.Context) (policy.Version, bool, error) {
	a.mu.Lock()
	chat, pool, autonomy, mergeRule, approvers := a.chat, a.pool, a.autonomy, a.mergeRule, a.approvers
	a.mu.Unlock()
	if approvers == nil {
		approvers = []string{"sebastian", "anna"}
	}
	stages := []policy.Stage{
		{Name: "screening", OnFindings: "human", When: "outsider"},
		{Name: "checks", OnFindings: "agent", Enabled: true},
		{Name: "merge", OnFindings: "human", Enabled: true},
	}
	processes := map[string]policy.Process{
		"maintenance": {Tracks: policy.Tracks{Direct: policy.Track{Class: "coder"}},
			Stages: stages, Merge: policy.Merge{Queue: "none"}},
	}
	projects := map[string]policy.ProjectConfig{accProjectName: {Repository: "sf/code", MergeRule: mergeRule, Objects: policy.ObjectsSeed, Agents: "coder", Process: "maintenance"}}

	// the loaded policy's own hold of the code project: its autonomy (an
	// empty one is manual) and, when a reload activated it, its pool
	code := projects[accProjectName]
	code.Autonomy = autonomy
	if pool != nil {
		code.Budget, code.Escalation = &policy.ProjectBudget{MonthEUR: 600, TaskMaxEUR: 5}, pool
	}
	projects[accProjectName] = code
	return policy.Version{ID: 4, Commit: "c9d98bb0aa11", LoadedAt: time.Now(), ActivatedAt: time.Now(),
			Tree: policy.Tree{
				Document: policy.Document{Version: 1, Chat: chat,
					Budget:          policy.Budget{TaskDefaultEUR: 2, PlanEUR: 2, TaskMaxEUR: 5, DayEUR: 20, MonthEUR: 50},
					Classes:         map[string]policy.Class{"coder": {Models: []string{"factory/small"}}},
					Limits:          policy.Limits{Sessions: 3, AgentTime: 20 * time.Minute, SupervisorTimeout: 6 * time.Minute, StrongerAfter: 1},
					Approvers:       approvers,
					EnvelopeDefault: policy.Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23"}, MaxCount: 2, MaxLeaseHours: 4, VolumeMaxGB: 20}},
				Projects:  projects,
				Processes: processes}},
		true, nil
}

func (a *AcceptanceRig) Costs(context.Context, time.Time, time.Time) (policy.Costs, error) {
	return policy.Costs{}, nil
}

func (a *AcceptanceRig) Enforced(context.Context, time.Time) (policy.Enforced, error) {
	return policy.Enforced{}, nil
}

func (a *AcceptanceRig) ModelCalls(context.Context, string) ([]policy.ModelCall, error) {
	return nil, nil
}

func (a *AcceptanceRig) CallTotals(context.Context, []string) (map[string]policy.CallTotals, error) {
	return nil, nil
}

// Timelines: the package's in-memory object store, so a card's face
// reads the timeline a test seeds and none otherwise.

func (a *AcceptanceRig) CountAdmitted(_ context.Context, repository string) (int, error) {
	return 0, nil
}

func (a *AcceptanceRig) CountQueue(_ context.Context, repository string) (int, error) {
	return 0, nil
}

// RoadmapHolder answers none: the acceptance rig holds no roadmap pull.
func (a *AcceptanceRig) IntakeRefusals(context.Context, string, int64) ([]factoryd.IntakeRefusal, error) {
	return nil, nil
}

func (a *AcceptanceRig) RoadmapHolder(context.Context, string, int, int64) (kernel.Task, bool, error) {
	return kernel.Task{}, false, nil
}

func (a *AcceptanceRig) Conversation(_ context.Context, _, _ string, n int64) (factoryd.ChatConversation, bool, error) {
	return factoryd.ChatConversation{Number: n, State: factoryd.ThreadActive, Current: true}, true, nil
}

func (a *AcceptanceRig) OpenConversation(context.Context, string, string, int64) error { return nil }

func (a *AcceptanceRig) RenameConversation(context.Context, string, string, int64, string) (bool, error) {
	return true, nil
}

func (a *AcceptanceRig) ModelTitle(context.Context, string, string, int64, string, string) (bool, error) {
	return true, nil
}

func (a *AcceptanceRig) MarkSeen(context.Context, string, string, int64) error { return nil }

func (a *AcceptanceRig) MarkCleared(context.Context, string, string, int64) error { return nil }

func (a *AcceptanceRig) EnsureInbox(context.Context, string, string) (int64, error) { return 0, nil }

func (a *AcceptanceRig) EnsureCardThread(context.Context, string, string, string) (int64, error) {
	return 0, nil
}

func (a *AcceptanceRig) CardThreadFor(context.Context, string, string) (string, int64, bool, error) {
	return "", 0, false, nil
}

func (a *AcceptanceRig) CardThreads(context.Context, string, []string) (map[string]factoryd.CardThread, error) {
	return map[string]factoryd.CardThread{}, nil
}

func (a *AcceptanceRig) AddChatWatch(context.Context, string, string, int64, string) error {
	return nil
}

func (a *AcceptanceRig) RemoveChatWatch(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (a *AcceptanceRig) AddChatTimer(context.Context, string, string, int64, time.Time, string, string, string) (string, error) {
	return "", nil
}

func (a *AcceptanceRig) DropHumanTimers(context.Context, string, string, int64) error {
	return nil
}

func (a *AcceptanceRig) ArchiveConversation(context.Context, string, string, int64, bool) (bool, error) {
	return true, nil
}

func (a *AcceptanceRig) SetChatIntake(_ context.Context, repository string, closed bool, _ string, _ time.Time) error {
	return nil
}

func (a *AcceptanceRig) ChatIntakeClosed(_ context.Context, repository string) (bool, error) {
	return false, nil
}

func (a *AcceptanceRig) ChatIntake(_ context.Context, repository string) (factoryd.IntakeRow, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	closed, ok := a.intake[repository]
	return factoryd.IntakeRow{Closed: closed}, ok, nil
}

func (a *AcceptanceRig) DeleteConversation(context.Context, string, string, int64) (int64, []int64, error) {
	return 0, nil, nil
}

func (a *AcceptanceRig) AbandonChatMessage(context.Context, string, string, int64, int64) ([]int64, error) {
	return nil, nil
}

func (a *AcceptanceRig) StartQueued(_ context.Context, _, _ string, id int64) (int64, error) {
	return 0, nil
}

func (a *AcceptanceRig) RequeueChatMessage(_ context.Context, _, _ string, id int64) error {
	return nil
}

func (a *AcceptanceRig) SaveSummary(context.Context, string, string, int64, factoryd.ThreadSummary) error {
	return nil
}

func (a *AcceptanceRig) ThreadTokens(context.Context, string, time.Time) (int, error) { return 0, nil }

func (a *AcceptanceRig) ThreadTotals(context.Context, string) (int, float64, error) { return 0, 0, nil }

func (s *AcceptanceRig) PlanClosed(context.Context, string) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (s *AcceptanceRig) PlanMerged(context.Context, string) (bool, error) { return false, nil }
