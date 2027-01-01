package acceptance

// The console acceptance rig: the console's real handler over a real
// PostgreSQL store for its sessions, cards, events and chat, with the
// loaded policy, the code project and the configuration repository as
// fakes a test sets, and the operator gateway scripted — so a test
// exercises a chat action end to end through the console's HTTP surface,
// as a human does.

import (
	"context"
	"crypto/sha256"
	"database/sql"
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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	factorygateway "github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const accProjectName = "ai-software-factory-" + "code"

// AcceptanceRig is the harness: the console's handler, the store it
// stands on, and the fakes a test turns.
type AcceptanceRig struct {
	t     *testing.T
	c     *console.Console
	store *factoryd.PGStore
	db    *sql.DB

	mu        sync.Mutex
	tokenN    int
	commentN  int64
	challenge string // the PKCE challenge /login sent Forgejo
	replies   [][]string
	steered   []string           // "task user: text" per steer call
	chat      *policy.ChatConfig // the chat block the policy in force names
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
	approved map[int64]string // the head of each pull request that the gate approved
	commits  []AccInfraCommit
	pulls    []AccInfraPull
	merges   []AccInfraMerge
	prNext   int64
	reloads  int
	onReload func()
	pool     *policy.Escalation
	// The pool-funding seams: the login the fake Forgejo answers
	// (LoginAs), the repositories' writers (anna writes the code project
	// too), the autonomy, merge rule and approvers the loaded policy holds.
	user      string
	writers   map[string][]string
	autonomy  string
	mergeRule string
	approvers []string
}

// NewAcceptanceRig builds the rig: logged out, with the code project's
// cards #5 t-m queued, #11 t-r running its session with pull request #9
// and #13 t-e waiting on an answer. steer wires the steer stub: every text
// handed to a task's session is recorded as "task user: text". It answers
// the rig and the project's chat path.
func NewAcceptanceRig(t *testing.T, steer bool) (*AcceptanceRig, string) {
	t.Helper()
	store, db := accStore(t, "acceptance_console")
	for _, k := range []kernel.Task{
		{ID: "t-m", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "maintenance",
			Repository: "sf/code", IssueNumber: 5, BudgetEUR: 3, Source: "api",
			Objective: "Fix the cache. It drops entries.\n\nAcceptance:\n- The cache keeps entries across a restart\n"},
		{ID: "t-r", Kind: "agent", Status: "running", Gate: gateresults.GateSession, Track: policy.TrackDirect, Source: "api",
			Process: "maintenance", Repository: "sf/code", IssueNumber: 11, PRNumber: 9, BudgetEUR: 3, Objective: "Speed up the board."},
		{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13, BudgetEUR: 3, Source: "api",
			Track: policy.TrackDirect, Objective: "Use a replica?"},
	} {
		if err := store.CreateTask(context.Background(), k); err != nil {
			t.Fatal(err)
		}
	}
	return newAcceptanceRig(t, store, db, steer, nil)
}

// NewMetricsRig builds the rig over store, its Figures port too: the
// metrics page of a logged-in human reads the figures store computes.
func NewMetricsRig(t *testing.T, store *factoryd.PGStore, db *sql.DB) (*AcceptanceRig, string) {
	t.Helper()
	a, _ := newAcceptanceRig(t, store, db, false, func(cfg *console.Config) { cfg.Figures = store })
	return a, "/projects/" + accProjectName + "/metrics"
}

// newAcceptanceRig is the rig's builder over store and its database;
// ports, when not nil, seats a test's own ports in the console's
// configuration before it is built.
func newAcceptanceRig(t *testing.T, store *factoryd.PGStore, db *sql.DB, steer bool, ports func(*console.Config)) (*AcceptanceRig, string) {
	t.Helper()
	a := &AcceptanceRig{t: t, store: store, db: db, approved: map[int64]string{}, prNext: 100, // the counted pull numbers, 101 first
		user: "sebastian", writers: map[string][]string{"sf/code": {"sebastian", "anna"}},
		mergeRule: policy.MergeHuman}
	fg := httptest.NewServer(http.HandlerFunc(a.serveForgejo))
	t.Cleanup(fg.Close)
	a.forgejo = fg.URL
	gw := httptest.NewServer(http.HandlerFunc(a.serveGateway))
	t.Cleanup(gw.Close)

	cfg := console.Config{
		PublicURL: "https://console.example", ForgejoURL: fg.URL, ForgejoPublicURL: "https://git.example",
		ClientID: "cid", ClientSecret: "csecret", SessionKey: []byte("0123456789abcdef0123456789abcdef"),
		Sessions: store, Tasks: store, Timelines: &stubObjects{}, Policies: a, Costs: store, Approvals: store,
		Events: store, Chat: &messenger.Store{PGStore: store}, Projects: a, Receipts: store, PoolDrawn: store.PoolDrawn,
		Bus: factoryd.NewEventBus(), CodeStats: codehealth.NewStore(store.DB()),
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
		ApproveInfra: func(_ context.Context, number int64, head, _ string) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.approved[number] = head
			return nil
		},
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
	cardReads(&cfg, store)
	cfg.Act = func(context.Context, factoryd.ActInput) (factoryd.ActResult, error) {
		t.Errorf("an unexpected Act")
		return factoryd.ActResult{}, nil
	}
	cfg.RungTwoChoices = func(context.Context, int64) (takes, humans []cases.QuestionChoice, err error) {
		return nil, nil, nil
	}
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
	cfg.CardDigest = func(ctx context.Context, taskID string) (carddigest.CardDigest, error) {
		k, _, err := tasks.Task(ctx, taskID)
		return carddigest.CardDigest{Head: carddigest.DigestHead{Issue: int(k.IssueNumber), BudgetEUR: k.BudgetEUR, SpentEUR: k.SpentEUR,
			Status: k.Status, Gate: k.Gate}}, err
	}
	cfg.CardStep = func(context.Context, string, int, string, cardfaces.TranscriptPointer) (string, error) {
		return "", cardfaces.ErrNoStep("the acceptance rig holds no card step")
	}
	cfg.BoardDigest = func(context.Context, string) (cardfaces.BoardDigest, error) { return cardfaces.BoardDigest{}, nil }
	ownCases := func(ctx context.Context, taskID string) ([]cases.Case, error) {
		if k, ok, err := tasks.Task(ctx, taskID); err != nil || !ok || k.Status != "waiting-human" {
			return nil, err
		}
		return []cases.Case{{ID: 1, TaskID: taskID, Kind: casekinds.CaseOther, Status: cases.CaseAtHuman}}, nil
	}
	cfg.OpenCasesOf = ownCases
	// the desk holds every card's cases as OpenCasesOf reads them — a
	// test's seated cases, a waiting card's standing case, the case the
	// store opens for a request — each with the register's face stored on
	// its ask, as the Runner's passes write it when a case faces the
	// human
	cfg.CaseDesk = func(ctx context.Context, repository string) (factoryd.CaseDesk, error) {
		boards, err := tasks.BoardTasks(ctx, repository)
		d := factoryd.CaseDesk{Asks: map[int64]cases.CaseAsk{}}
		for _, bt := range boards {
			open, _ := cfg.OpenCasesOf(ctx, bt.ID)
			for _, k := range open {
				d.Cases = append(d.Cases, k)
				if factoryd.AnswersByOffers(k) {
					face := factoryd.FaceOf(k, cases.Facts{CaseFacts: cases.FactsOf(k), Card: bt.Task})
					d.Asks[k.ID] = cases.CaseAsk{Detail: cardfaces.FaceKeys(face)}
				}
			}
		}
		return d, err
	}
	cfg.CaseSteps = func(context.Context, int64) ([]cases.CaseStep, error) { return nil, nil }
	cfg.CaseByID = func(_ context.Context, id int64) (cases.Case, error) {
		return cases.Case{}, fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
	}
	cfg.NewestAskCase = func(context.Context, string) (cases.Case, error) { return cases.Case{}, nil }
	cfg.Act = func(context.Context, factoryd.ActInput) (factoryd.ActResult, error) {
		return factoryd.ActResult{}, factoryd.ErrActRefused("this rig answers no case")
	}
	cfg.StageEnd = func(context.Context, kernel.Task) (factoryd.StageEnd, error) { return factoryd.StageEnd{}, nil }
	cfg.PoolDrawn = func(context.Context, string, time.Time) (policy.Draw, error) { return policy.Draw{}, nil }
	cfg.RoomFacts = func(context.Context, kernel.Task) (cases.CaseFacts, error) { return cases.CaseFacts{}, nil }
	// the rigs keep no review or audit rows: every approval passes the gate
	cfg.CheckMerge = func(context.Context, string, int64, string) error { return nil }
	// the rest of the seams New requires: a rig that drives one wires its own
	// over these; those that wire theirs later replace them
	cfg.DeploymentHealth = func(context.Context, kernel.Project, string, string) (string, error) { return "", nil }
	cfg.ClusterFacts = func(context.Context, string, string, time.Time, time.Time, bool) (string, error) { return "", nil }
	cfg.Inspect = func(context.Context, kernel.Project, string) (string, error) { return "", nil }
	if cfg.AnswerPlan == nil {
		cfg.AnswerPlan = func(context.Context, string, int, int, string, string, string) error { return nil }
	}
	if cfg.AnswerPlanQuestions == nil {
		cfg.AnswerPlanQuestions = func(context.Context, string, int, []factoryd.PlanAnswer, string) error { return nil }
	}
	cfg.AnswerLabel = func(context.Context, string, int, plans.PlanQuestion, int, string) (string, bool, error) {
		return "", false, nil
	}
	cfg.DecideHoldout = func(context.Context, string, int, int, string, string, bool) error { return nil }
	cfg.GrantCriteria = func(context.Context, string, string, int64) (int, error) { return 0, nil }
	cfg.DecideCriterion = func(context.Context, string, string, string, string, string) error { return nil }
	cfg.ConfirmDeliveredCriteria = func(context.Context, string, string, string) (int, error) { return 0, nil }
	cfg.RetryCard = func(context.Context, string, string) (int64, error) { return 0, nil }
	cfg.GoCard = func(context.Context, string, string, factoryd.Handover) (string, error) { return "", nil }
	cfg.HoldCard = func(context.Context, string, string, string, string) (factoryd.HoldResult, error) {
		return factoryd.HoldResult{}, nil
	}
	cfg.ReleaseCardHold = func(context.Context, string) (bool, error) { return false, nil }
	cfg.CloseCard = func(context.Context, string, string) error { return nil }
	cfg.RecordCloseAnswer = func(context.Context, string, string, string) (int64, error) { return 1, nil }
	cfg.DropCloseAnswer = func(context.Context, int64) error { return nil }
	cfg.DismissStall = func(context.Context, string, string, string) error { return nil }
	cfg.RetryRoll = func(context.Context, kernel.Task) error { return nil }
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

// Events answers the code project's event rows, oldest first.
func (a *AcceptanceRig) Events() []kernel.Event {
	a.t.Helper()
	rows, err := a.store.ProjectEvents(context.Background(), "sf/code", 0, 1000)
	if err != nil {
		a.t.Fatal(err)
	}
	slices.Reverse(rows)
	return rows
}

// ToolCalls answers the conversation's tool-call rows of repository for
// login, oldest first.
func (a *AcceptanceRig) ToolCalls(repository, login string) []messenger.ChatToolCall {
	a.t.Helper()
	msgs, err := (&messenger.Store{PGStore: a.store}).ChatMessages(context.Background(), repository, login, 0, 1000)
	if err != nil {
		a.t.Fatal(err)
	}
	var out []messenger.ChatToolCall
	for _, m := range msgs {
		out = append(out, m.ToolCalls...)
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

// ExpireProposal moves the proposal named by token into the past, the
// store's own expiry: the press that would answer it finds nothing.
func (a *AcceptanceRig) ExpireProposal(token string) {
	a.t.Helper()
	if _, err := a.db.Exec(`UPDATE chat_proposals SET expires_at = now() - interval '1 second' WHERE token = $1`, token); err != nil {
		a.t.Fatal(err)
	}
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

// Projects: the code project, a coder of maintenance, and no others.
func (a *AcceptanceRig) Projects(ctx context.Context) ([]kernel.Project, error) {
	v, _, _ := a.CurrentPolicy(ctx)
	return []kernel.Project{{Name: accProjectName, Repository: "sf/code", MergeRule: "human", Objects: policy.ObjectsSeed,
		Agents: "coder", File: true, Process: "maintenance", Tracks: v.Tree.Processes["maintenance"].Tracks,
		Namespaces: []string{"factory"},
		Tokens:     policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge}}}, nil
}

// CurrentPolicy is the policy in force: the shipped default with the
// maintenance process, and the code project's hold a test set.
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
	// the loaded policy's own hold of the code project: its autonomy (an
	// empty one is manual) and, when a reload activated it, its pool
	code := policy.ProjectConfig{Repository: "sf/code", MergeRule: mergeRule, Objects: policy.ObjectsSeed, Agents: "coder",
		Process: "maintenance", Autonomy: autonomy}
	if pool != nil {
		code.Budget, code.Escalation = &policy.ProjectBudget{MonthEUR: 600, TaskMaxEUR: 5}, pool
	}
	return policy.Version{ID: 4, Commit: "c9d98bb0aa11", LoadedAt: time.Now(), ActivatedAt: time.Now(),
			Tree: policy.Tree{
				Document: policy.Document{Version: 1, Chat: chat,
					Budget:          policy.Budget{TaskDefaultEUR: 2, PlanEUR: 2, TaskMaxEUR: 5, DayEUR: 20, MonthEUR: 50},
					Classes:         map[string]policy.Class{"coder": {Models: []string{"factory/small"}}},
					Limits:          policy.Limits{Sessions: 3, AgentTime: 20 * time.Minute, SupervisorTimeout: 6 * time.Minute, StrongerAfter: 1},
					Approvers:       approvers,
					EnvelopeDefault: policy.Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23"}, MaxCount: 2, MaxLeaseHours: 4, VolumeMaxGB: 20}},
				Projects:  map[string]policy.ProjectConfig{accProjectName: code},
				Processes: processes}},
		true, nil
}
