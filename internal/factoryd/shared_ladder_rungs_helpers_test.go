package factoryd

import (
	"context"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// requireStoredDecisionsOnTheRungsNames guards the stored-decision proofs:
// every name a moment offers is one of the rungs' action names, and the
// names the store wrote before the change — human, dropped_all, message —
// are none of the rungs' own, folding onto hand_up, reverify and continue
// the way the run reads them back, so the stored rows and the rungs hold
// one vocabulary.
// rungReadBackNames are the decision names the run reads back: every name
// the three moments offer, gathered once.
func rungReadBackNames() []string {
	var out []string
	for _, moment := range []string{CheckInSession, CheckInGate, CheckInDead} {
		out = append(out, momentDecisions(moment, true)...)
	}
	return out
}

func requireStoredDecisionsOnTheRungsNames(t *testing.T) {
	t.Helper()
	readBack := rungReadBackNames()
	for _, c := range []struct{ legacy, rung string }{
		{"human", RungHandUp},
		{"dropped_all", ActReverify},
		{"message", ActContinue},
	} {
		if _, ok := ActionByName(c.legacy); ok {
			t.Fatalf("the stored decision %q is still a name on the rungs' action list", c.legacy)
		}
		if !slices.Contains(readBack, c.rung) {
			t.Fatalf("the stored decision %q folds onto %q, which is no name the run reads back", c.legacy, c.rung)
		}
	}
	for _, moment := range []string{CheckInSession, CheckInGate, CheckInDead} {
		for _, d := range momentDecisions(moment, true) {
			if d == RungHandUp {
				continue
			}
			if _, ok := ActionByName(d); !ok {
				t.Fatalf("the %s moment offers %q, which is no name on the rungs' action list", moment, d)
			}
		}
	}
}

// factsRig is a runner on a fake store, a fake object store and a Forgejo
// whose head h2 is green and whose fork holds no branch of a card, at noon
// on 2026-11-03, under a policy where card t1, a card of
// demo-app/demo-app, runs the direct track's coder
// class: 3 sessions, 10 minutes of agent time, task_max_eur 5, floors of
// 0.30 EUR cheap and 0.60 EUR frontier, and the default pool and card
// draw. Its last session ran on small, whose recorded opening is two
// calls at once (TestSessionFundedPricesASessionsOpening's s1): 44,342
// bytes on big and 7,031 on small, each asking 24,576 output tokens, held
// at 0.501666 + 0.105335 = 0.607001 EUR.
type factsRig struct {
	r     *Runner
	store *fakeStore
	tl    *Timeline
}

func (g factsRig) event(task string, at time.Time, kind string, detail map[string]any) {
	g.store.events = append(g.store.events, Event{ID: int64(len(g.store.events) + 1), At: at, Repository: "demo-app/demo-app",
		TaskID: task, Kind: kind, Detail: detail})
}

// card writes t1's life: a draw at h1 with red checks, a push, h2 reviewed
// twice and approved the second time, green, a push of h3 the merge gate
// has not read whose review has concerns, and a fund at 10:04 on h2 with
// the findings idA and idB and no push after it. A draw of t1 last month and one of t2 this month count
// for the card and for the pool. t1 depends on a failed card already
// retried, one the policy forbade, one whose issue closed, a running and
// a done one. A case on h1 ran its checks again, one on h2 resumed.
func (g factsRig) card() {
	g.event("t1", time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC), EventCardFunded, map[string]any{"pool": true, "rung": 1, "amount_eur": 2.0})
	g.event("t2", factsAt(8, 0), EventCardFunded, map[string]any{"pool": true, "rung": 2, "amount_eur": 1.0})
	g.event("t1", factsAt(9, 0), EventCardExtended, map[string]any{"pool": true, "rung": 1, "sessions": 1, "agent_time_s": 300,
		"amount_eur": 0.0, "head": "h1", "checks": "red"})
	g.event("t1", factsAt(9, 10), EventGateHead, map[string]any{"head": "h1"})
	g.event("t1", factsAt(9, 20), EventSessionPushed, map[string]any{"session": "s2"})
	g.event("t1", factsAt(9, 30), EventModelReview, map[string]any{"commit": "h2", "round": 1, "reviewed": true, "verdict": "concerns"})
	g.event("t1", factsAt(9, 40), EventGateHead, map[string]any{"head": "h2"})
	g.event("t1", factsAt(9, 45), EventModelReview, map[string]any{"commit": "h2", "round": 2, "reviewed": true, "verdict": "approve"})
	g.event("t1", factsAt(9, 48), EventSessionPushed, map[string]any{"session": "s3"})
	g.event("t1", factsAt(9, 50), EventModelReview, map[string]any{"commit": "h3", "round": 1, "reviewed": true, "verdict": "concerns"})
	g.event("t1", factsAt(10, 4), EventCardFunded, map[string]any{"pool": true, "rung": 3, "amount_eur": 0.5, "head": "h2", "checks": "green",
		"findings": []any{idB, idA}})
	for id, d := range map[string]Task{
		"d1": {IssueNumber: 20, Status: "failed"}, "d2": {IssueNumber: 21, Status: "failed"},
		"d3": {IssueNumber: 22, Status: "running"}, "d4": {IssueNumber: 23, Status: "done"}, "d5": {IssueNumber: 24, Status: "closed"},
		RetryID("d1"): {IssueNumber: 30, Status: "queued"},
	} {
		d.ID, d.Repository = id, "demo-app/demo-app"
		g.store.tasks[id] = d
	}
	g.store.deps = map[string][]string{"t1": {"d1", "d2", "d3", "d4", "d5"}}
	g.event("d1", factsAt(8, 30), EventTaskEnded, map[string]any{"state": "failed", "reason": "session error: the pod is gone"})
	g.event("d1", factsAt(8, 31), EventQuestionWithdrawn, map[string]any{"reason": "moved on"})
	g.event("d2", factsAt(8, 40), EventTaskEnded, map[string]any{"state": "failed",
		"reason": "policy version 7: risk class forbidden is forbidden to agents: .forgejo/ci.yaml"})
	g.event("d5", factsAt(8, 50), EventTaskEnded, map[string]any{"state": "closed", "reason": ReasonIssueClosed})
	g.store.cases = []Case{
		{ID: 1, TaskID: "t1", Kind: CaseSessionCap, Facts: map[string]any{"head": "h1"}, Resolution: &CaseResolution{Action: ActRerunChecks}},
		{ID: 2, TaskID: "t1", Kind: CaseSessionCap, Facts: map[string]any{"head": "h2"}, Resolution: &CaseResolution{Action: ActResume}},
	}
}

// timeline writes t1's checks, reviews and audit: of the findings on h2,
// the newest review's and the audit's are open.
func (g factsRig) timeline(t *testing.T) {
	t.Helper()
	for _, l := range []struct {
		at     time.Time
		step   string
		detail map[string]any
	}{
		{factsAt(9, 5), "checks", map[string]any{"commit": "h1", "state": "failure", "findings": []string{"check lint failed"}}},
		{factsAt(9, 30), "model_review", map[string]any{"commit": "h2", "verdict": "concerns", "findings": []string{"an older remark"}}},
		{factsAt(9, 45), "model_review", map[string]any{"commit": "h2", "verdict": "approve", "findings": []string{findingA}}},
		{factsAt(9, 46), "audit", map[string]any{"commit": "h2", "verdict": "findings", "findings": []map[string]any{{"item": findingB}}}},
	} {
		g.tl.now = func() time.Time { return l.at }
		if err := g.tl.Append(context.Background(), "t1", l.step, l.detail); err != nil {
			t.Fatalf("append %s: %v", l.step, err)
		}
	}
}

func newFactsRig(t *testing.T) factsRig {
	t.Helper()
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/demo-app/branches/") {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/demo-app/demo-app/commits/w1/status":
			fmt.Fprint(w, `{"state":"","statuses":[]}`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/factory-agent/demo-app/git/commits/w1":
			fmt.Fprintf(w, `{"commit":{"committer":{"email":%q}},"parents":[{"sha":"h2"}]}`, wipEmail)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/repos/demo-app/demo-app/commits/h2/status" {
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"state":"success","statuses":[{"status":"success","context":"ci / check"}]}`)
	}))
	t.Cleanup(forge.Close)
	v := policy.Version{ID: 7, Tree: projectTree(t)}
	v.Document.Budget.SessionFloorCheapEUR, v.Document.Budget.SessionFloorFrontierEUR = 0.3, 0.6
	// the card's agent time is 15m
	v.Document.Limits.AgentTime = 15 * time.Minute
	cfg := testRunnerConfig()
	cfg.Policy = func() policy.Version { return v }
	cfg.Prices = aliasPrices{"big": {In: 3e-6, CacheRead: 3e-7, Out: 1.5e-5, MaxOutput: 32768},
		"small": {In: 1e-6, CacheRead: 1e-7, Out: 4e-6, MaxOutput: 32768}}
	store, objects := newFakeStore(), &fakeObjectStore{}
	store.openings = map[string]policy.Opening{"small": {Sessions: [][]policy.OpeningCall{{
		{Ref: "big", Bytes: 44342, WantOut: 24576}, {Ref: "small", Bytes: 7031, WantOut: 24576}}}}}
	r := assemble(&runnerBase{store: store, objects: objects, cfg: cfg, now: func() time.Time { return factsNow },
		forgejo: &Forgejo{BaseURL: forge.URL, BotUser: "factory-agent", BotPassword: "pw"}})
	store.tasks["t1"] = Task{ID: "t1", Kind: "agent", Repository: "demo-app/demo-app", IssueNumber: 12, Status: "waiting-human",
		Gate: GateApproval, Track: policy.TrackDirect, PRNumber: 9, ModelAlias: "small",
		BudgetEUR: 5, SpentEUR: 4.5, HeldEUR: 0.25,
		Usage: TaskUsage{Attempts: 3, AgentTime: 8 * time.Minute, RaisedSessions: 1, RaisedTime: 5 * time.Minute}}
	return factsRig{r: r, store: store, tl: &Timeline{Objects: objects}}
}

var factsNow = time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)

func factsAt(hh, mm int) time.Time { return time.Date(2026, 11, 3, hh, mm, 0, 0, time.UTC) }

// tripRig is a runner on Postgres with card t1, a large agent card of
// demo-app/demo-app on the direct track, running on issue 12 with a
// budget of 3 EUR, under the policy of the act rig with session floors of
// 0.30 EUR. Forgejo answers the checks of the heads in checks by their
// state, takes comments on issue 12 (ids 501 on, failing the next one
// when failComment is set) and its labels, and knows nothing else. The
// workflows record every signal.
type tripRig struct {
	r       *Runner
	s       *PGStore
	forge   *tripForge
	signals *caseSignals
}

type tripForge struct {
	mu          sync.Mutex
	checks      map[string]string // a head's combined state: success or failure
	comments    []string
	failComment bool
	// files holds a repository file by "ref:path", prCommits the body of
	// pull request 9's commits, and redLog the log of the one failed job of
	// run 7, which the red heads' statuses point at when it is set
	files     map[string]string
	prCommits string
	redLog    string
}

func (f *tripForge) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		const issue = "/api/v1/repos/demo-app/demo-app/issues/12"
		const repo = "/api/v1/repos/demo-app/demo-app"
		switch {
		case strings.HasPrefix(r.URL.Path, repo+"/raw/"):
			body, ok := f.files[r.URL.Query().Get("ref")+":"+strings.TrimPrefix(r.URL.Path, repo+"/raw/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprint(w, body)
		case r.URL.Path == repo+"/pulls/9/commits" && r.URL.Query().Get("page") == "1" && f.prCommits != "":
			fmt.Fprint(w, f.prCommits)
		case r.URL.Path == repo+"/pulls/9/commits":
			fmt.Fprint(w, `[]`)
		case r.URL.Path == repo+"/actions/runs":
			fmt.Fprint(w, `{"workflow_runs":[{"id":70,"index_in_repo":7}]}`)
		case r.URL.Path == repo+"/actions/runs/70/jobs":
			fmt.Fprint(w, `[{"id":12,"name":"test","status":"failure","attempt":1}]`)
		case r.URL.Path == repo+"/actions/jobs/12/logs":
			fmt.Fprint(w, f.redLog)
		case r.Method == http.MethodPost && r.URL.Path == issue+"/comments" && f.failComment:
			f.failComment = false
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPost && r.URL.Path == issue+"/comments":
			b, _ := io.ReadAll(r.Body)
			f.comments = append(f.comments, string(b))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id": %d}`, 500+len(f.comments))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/demo-app/demo-app/commits/") && strings.HasSuffix(r.URL.Path, "/status") &&
			f.checks[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/demo-app/demo-app/commits/"), "/status")] != "":
			state := f.checks[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/demo-app/demo-app/commits/"), "/status")]
			target := ""
			if state == "failure" && f.redLog != "" {
				target = "/demo-app/demo-app/actions/runs/7/jobs/0"
			}
			fmt.Fprintf(w, `{"state":%q,"statuses":[{"status":%[1]q,"context":"ci / check","target_url":%q}]}`, state, target)
		case strings.HasPrefix(r.URL.Path, issue+"/labels"):
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTripRig(t *testing.T, checks string) tripRig {
	t.Helper()
	ctx := context.Background()
	s := cardCaseStore(t, "ladder")
	if err := s.CreateTask(ctx, Task{ID: "t1", Kind: "agent", Status: "running", Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: 12, Track: policy.TrackDirect, BudgetEUR: 3}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	v := policy.Version{ID: 7, Tree: projectTree(t)}
	v.Document.Budget.SessionFloorCheapEUR, v.Document.Budget.SessionFloorFrontierEUR = 0.3, 0.3
	cfg := testRunnerConfig()
	cfg.Policy = func() policy.Version { return v }
	signals, forge := &caseSignals{}, &tripForge{checks: map[string]string{"h2": checks}}
	cfg.Workflows = signals
	objects := &fakeObjectStore{}
	r := assemble(&runnerBase{store: s, objects: objects, cfg: cfg, timeline: &Timeline{Objects: objects, Events: s, Store: s},
		forgejo: &Forgejo{BaseURL: forge.serve(t).URL, BotUser: "factory-agent", BotPassword: "pw"}})
	return tripRig{r: r, s: s, forge: forge, signals: signals}
}

func (g tripRig) trip(t *testing.T, s Stop) TripOutcome {
	t.Helper()
	in := s.Input()
	in.TaskID = "t1"
	out, err := g.r.OpenTrip(context.Background(), in, tripAttempt{N: 1})
	if err != nil {
		t.Fatalf("OpenTrip: %v", err)
	}
	return out
}

// askFaced is faced of the agent's ask a, its facts typed on the case.
func (g tripRig) askFaced(t *testing.T, a AgentAsk) TripOutcome {
	t.Helper()
	out, err := g.r.OpenTrip(context.Background(), a.PgTrip("t1"), tripAttempt{N: 1})
	if err != nil {
		t.Fatalf("OpenTrip: %v", err)
	}
	return rung2Faces(t, g.r, "t1", out)
}

// faced is trip with rung 2's turn after it (rung2Faces).
func (g tripRig) faced(t *testing.T, s Stop) TripOutcome {
	t.Helper()
	return rung2Faces(t, g.r, "t1", g.trip(t, s))
}

// rungRig is tripRig's card t1 with a check-in model: a card of the
// coder class, whose head h2 on pull request 9 is green and not approved,
// and the review's one finding, rungFindingText, on h2. The check-in's
// model is a script that notes the task each call booked on.
type rungRig struct {
	tripRig
	chat *idChat
	id   string // the finding's id
}

type idChat struct {
	scriptedChat
	mu    sync.Mutex
	ids   []string
	cards []string // each call's X-Factory-Card, as the check-in client sends it
}

func (c *idChat) Call(ctx context.Context, taskID, alias string, in CheckinRequest) (CheckinResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids, c.cards = append(c.ids, taskID), append(c.cards, cardHeader(ctx))
	return c.scriptedChat.Call(ctx, taskID, alias, in)
}

// projectStore answers the project row of demo-app, which no policy stored
// in the rig's database names.
type projectStore struct{ *PGStore }

func (projectStore) ProjectByRepository(context.Context, string) (Project, bool, error) {
	return Project{Name: "demo-app", Repository: "demo-app/demo-app", File: true}, true, nil
}

// settle waits for the rung 1 goroutines the trips started.
func (g rungRig) settle() { g.r.rungs.Wait() }

func (g rungRig) steps(t *testing.T, id int64) []CaseStep { return caseStepsOf(t, g.s, id) }

// rung2Faces is trip outcome out of card taskID after rung 2's turn: a
// case rung 2 holds is handed up with nothing found, so it faces the human,
// and the outcome names that face as a trip's names it. Any other outcome
// stands.
func rung2Faces(t *testing.T, r *Runner, taskID string, out TripOutcome) TripOutcome {
	t.Helper()
	if out.Rung != 2 {
		return out
	}
	ctx := context.Background()
	if _, err := r.HandUpRung2(ctx, taskID, out.CaseID, "", RungTwoRecommendation{}, nil); err != nil {
		t.Fatalf("rung 2's hand-up of case %d: %v", out.CaseID, err)
	}
	c, err := r.store.CaseByID(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	return TripOutcome{CaseID: c.ID, Comment: c.CommentID, Rung: 3}
}

func (g rungRig) stepsOfRung(t *testing.T, id int64, rung int) []CaseStep {
	t.Helper()
	return slices.DeleteFunc(g.steps(t, id), func(s CaseStep) bool { return s.Rung != rung })
}

// afterRung2 lets rung 2's step on case id run past its bound, as the sweep
// finds it: the step ends handed up and the case climbs to the human.
func (g rungRig) afterRung2(t *testing.T, id int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := g.s.db.ExecContext(ctx, `UPDATE case_steps SET started_at = due_at - interval '35 minutes' WHERE case_id = $1 AND rung = 2`, id); err != nil {
		t.Fatal(err)
	}
	own := g.stepsOfRung(t, id, 2)
	if len(own) != 1 || own[0].DueAt == nil {
		t.Fatalf("rung 2 steps = %+v, want one with a bound", own)
	}
	g.r.now = func() time.Time { return own[0].DueAt.Add(time.Minute) }
	expired, err := g.s.ExpireSteps(ctx, g.r.Clock())
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.ClimbExpired(ctx, expired); err != nil {
		t.Fatal(err)
	}
	g.settle()
}

const caseTask = "t1410"

// cardCaseStore is caseEventStore on database name.
func cardCaseStore(t *testing.T, name string) *PGStore {
	t.Helper()
	ctx := context.Background()
	s := pgStore(t, name, `TRUNCATE cases, events, intake_events, tasks, approval_requests, plan_revisions, plan_questions CASCADE`)
	if err := s.CreateTask(ctx, Task{ID: caseTask, Kind: "agent", Status: "waiting-human", Objective: "x", Repository: "sf/r",
		IssueNumber: 1410, Track: "direct", BudgetEUR: 5}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return s
}

func caseByID(t *testing.T, s *PGStore, id int64) Case {
	t.Helper()
	c, err := s.CaseByID(context.Background(), id)
	if err != nil {
		t.Fatalf("CaseByID %d: %v", id, err)
	}
	return c
}

func caseStepsOf(t *testing.T, s *PGStore, id int64) []CaseStep {
	t.Helper()
	steps, err := s.CaseSteps(context.Background(), id)
	if err != nil {
		t.Fatalf("CaseSteps %d: %v", id, err)
	}
	return steps
}

func autoGates(g *gateHarness) {
	g.gate = PolicyGate{Class: "normal", Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto, PolicyVersion: 7, Changed: 2}
	g.repro = []ReproResult{{Ran: true, Command: "make repro", Exit: 0, BaseExit: 2}}
	yes := true
	g.review.StrictImprovement = &yes
}

var licenseAsk = AgentAsk{Kind: AskEscalation, Question: "Which license applies?", Reason: "the issue names none", Recommendation: "MIT, as the other repositories",
	Choices: []string{"MIT", "Apache-2.0", "GPL-3.0"}}
