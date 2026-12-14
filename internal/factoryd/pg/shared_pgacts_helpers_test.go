package pg

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type deployCall struct{ repository, by, via, decider string }

type deployStub struct {
	mu    sync.Mutex
	calls []deployCall
	err   error
}

func (d *deployStub) deploy(_ context.Context, repository, by, via, decider string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, deployCall{repository, by, via, decider})
	return "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d", d.err
}

const heldRepo = "demo-app/demo-app"

// pgKeeperStore is the PG store with the project of heldRepo, which the
// keeper files its ask under.
type pgKeeperStore struct{ *PGStore }

func (s pgKeeperStore) ProjectByRepository(_ context.Context, repository string) (Project, bool, error) {
	return seedProject(repository), true, nil
}

// heldRig is the rung rig whose store holds plan #1580 open on demo-app's
// main: #1581 merged at 10:00, #1602 done, and #1609 running,
// #1610 queued and #1611 failed unmerged, so 2 of 5 cards are merged and
// the plan waits on three. The release keeper, at 16:00 with the hold since
// 10:00, files the ask; caseID is its roll-held case.
type heldRig struct {
	rungRig
	stub   *deployStub
	keeper *ReleaseKeeper
	clock  *time.Time
	forge  *chainForgejo
	caseID int64
	cardID string
}

func heldAt(h, m int) time.Time { return time.Date(2026, 10, 29, h, m, 0, 0, time.UTC) }

// openHeldPlan opens plan id (issue) on heldRepo's main with one card merged at merged.
func (g rungRig) openHeldPlan(t *testing.T, id string, issue int64, merged time.Time, others map[int64]string) {
	t.Helper()
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: id, Kind: "agent", Status: "running", Objective: "x", Repository: heldRepo, IssueNumber: issue, Track: policy.TrackPlan}); err != nil {
		t.Fatal(err)
	}
	card := func(n int64, status string) string {
		cid := fmt.Sprintf("%s-%d", id, n)
		if err := g.s.CreateTask(ctx, Task{ID: cid, Kind: "agent", Status: status, Objective: "x", Repository: heldRepo, IssueNumber: n, Track: policy.TrackDirect,
			Source: SourcePlan, Parent: id, PlanKey: cid}); err != nil {
			t.Fatal(err)
		}
		return cid
	}
	cid := card(issue+1, "merged")
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE tasks SET merge_commit = 'm1', finished_at = $2 WHERE id = $1`, cid, merged); err != nil {
		t.Fatal(err)
	}
	for n, status := range others {
		card(n, status)
	}
}

func newHeldRig(t *testing.T, state string) heldRig {
	t.Helper()
	ctx := context.Background()
	g, _, _ := rungTwoRig(t, policy.JudgmentAlways)
	g.atAutonomy(state)
	if _, err := g.s.PgDB().ExecContext(ctx, `DELETE FROM releases`); err != nil {
		t.Fatal(err)
	}
	h := heldRig{rungRig: g, stub: &deployStub{}, forge: &chainForgejo{}}
	g.r.DeployNow = h.stub.deploy
	g.openHeldPlan(t, "p1580", 1580, heldAt(10, 0), map[int64]string{1602: "done", 1609: "running", 1610: "queued", 1611: "failed"})
	if err := g.s.RecordReleaseAsk(ctx, heldRepo, "c0c0c0c", false, heldAt(9, 0)); err != nil {
		t.Fatal(err)
	}
	now := heldAt(16, 0)
	own, _ := SplitRepo(codeRepo)
	h.clock = &now
	h.keeper = &ReleaseKeeper{Store: pgKeeperStore{g.s}, Forgejo: h.forge.srv(t), Timeline: g.r.PgTimeline(), Own: own, Now: func() time.Time { return now }}
	if err := h.keeper.Pass(ctx); err != nil {
		t.Fatalf("the keeper's pass: %v", err)
	}
	card, ok, err := g.s.ChainCard(ctx, heldRepo, SourceProductionHeld)
	if err != nil || !ok {
		t.Fatalf("the keeper filed no ask: %v", err)
	}
	c, err := g.s.NewestAskCase(ctx, card.ID)
	if err != nil || c.ID == 0 {
		t.Fatalf("NewestAskCase = %+v, %v", c, err)
	}
	h.caseID, h.cardID = c.ID, card.ID
	g.r.PgSetForgejo(h.forge.srv(t))
	return h
}

func (h heldRig) deployAct(rung int, by string) (ActResult, error) {
	via := ViaChat
	if rung == 3 {
		via = ViaConsole
	}
	return h.r.Act(context.Background(), ActInput{TaskID: h.cardID, CaseID: h.caseID, By: by, Via: via, Rung: rung, Res: Resolution{Action: ActDeployNow, Note: "Deploy anyway"}})
}

// actRig is a runner on Postgres with card t1, an agent card of
// demo-app/demo-app on the direct track, waiting at a human on issue 12
// with a budget of 3 EUR under the policy's ceiling of 5 EUR, the default
// pool (30 sessions, 30 hours, 60 EUR) and card draw. Its live session cap
// case was asked with no comment of its own. Forgejo takes comments on the
// project's issues (ids 501 on) and closes them, and the workflows record
// every signal.
type actRig struct {
	r       *Runner
	s       *PGStore
	c       Case
	signals *caseSignals
	forge   *actForge
}

// caseSignals records the signals that reached the workflows.
type caseSignals struct {
	Workflows
	mu  sync.Mutex
	got []reopenCall
}

func (w *caseSignals) Signal(_ context.Context, taskID, name string, sig TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.got = append(w.got, reopenCall{taskID, name, sig})
	return nil
}

// actForge is a Forgejo for the issues of demo-app/demo-app: it keeps the
// comments posted and whether issue 12 was closed. The bot's fork holds no
// branch of a card.
type actForge struct {
	mu         sync.Mutex
	comments   []string
	closed     bool
	closes     int  // the closes of issue 12 that went through
	closeFails bool // the close of issue 12 answers 500
	labels     []string
}

func (f *actForge) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		const issue = "/api/v1/repos/demo-app/demo-app/issues/12"
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/repos/demo-app/demo-app/issues/") && strings.HasSuffix(r.URL.Path, "/comments"):
			var c struct{ Body string }
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &c)
			f.comments = append(f.comments, c.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id": %d}`, 500+len(f.comments))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/demo-app/demo-app/pulls":
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == issue:
			fmt.Fprint(w, `{"state":"open"}`)
		case r.Method == http.MethodGet && r.URL.Path == issue+"/labels":
			names := []map[string]string{}
			for _, l := range f.labels {
				names = append(names, map[string]string{"name": l})
			}
			_ = json.NewEncoder(w).Encode(names)
		case r.Method == http.MethodPut && r.URL.Path == issue+"/labels":
			var put struct{ Labels []string }
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &put)
			f.labels = put.Labels
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == issue+"/dependencies":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/demo-app/branches/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPatch && r.URL.Path == issue && f.closeFails:
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPatch && r.URL.Path == issue:
			f.closed = true
			f.closes++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// rows are card t1's events of kind, oldest first.
func (g actRig) rows(t *testing.T, kind string) []Event { return taskRows(t, g.s, "t1", kind) }

// taskRows are card taskID's rows of kind, oldest first.
func taskRows(t *testing.T, s *PGStore, taskID, kind string) []Event {
	t.Helper()
	events, err := s.TaskEvents(context.Background(), taskID, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == kind {
			out = append(out, events[i])
		}
	}
	return out
}

func (g actRig) card(t *testing.T) Task {
	t.Helper()
	card, _, err := g.s.Task(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	return card
}

// tripWaits writes on t1's case the step of rung 0 a trip under the cases
// gate writes on the case it waits on: its run reads an extend's raise
// from the card's row (runGrants).
func (g actRig) tripWaits(t *testing.T) {
	t.Helper()
	if _, err := g.s.AppendCaseStep(context.Background(), CaseStep{CaseID: g.c.ID, Rung: 0, Actor: FactoryDecider, Found: "no resolver fits",
		Outcome: StepHandedUp}); err != nil {
		t.Fatal(err)
	}
}

func (w *caseSignals) Terminate(context.Context, string, string, string) error { return nil }

func (w *caseSignals) Alive(context.Context, string) (bool, error) { return true, nil }

func (w *caseSignals) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionRunning, nil
}

func (w *caseSignals) RunningRuns(context.Context) ([]RunningRun, error) { return nil, nil }

// onlyLiveCase is taskID's one live case.
func onlyLiveCase(t *testing.T, s *PGStore, taskID string) Case {
	t.Helper()
	open, err := s.OpenCasesOf(context.Background(), taskID)
	if err != nil || len(open) != 1 {
		t.Fatalf("OpenCasesOf = %+v, %v; want one case", open, err)
	}
	return open[0]
}

var whichFile = AgentAsk{Kind: AskEscalation, Question: "Which file?", Reason: "two match", Recommendation: "a.txt"}

func (g rungRig) signalsOf(name string) []reopenCall {
	g.signals.mu.Lock()
	defer g.signals.mu.Unlock()
	var out []reopenCall
	for _, s := range g.signals.got {
		if s.signal == name {
			out = append(out, s)
		}
	}
	return out
}

// refusedTrip is a trip on the rung 2 rig whose check-in's one call the
// provider refuses: rung 1's step ends "not judged: the model provider
// refused: provider refused", and rung 2's is in progress.
func refusedTrip(t *testing.T) (rungRig, int64) {
	t.Helper()
	g, _, _ := rungTwoRig(t, policy.JudgmentAlways)
	out := g.trip(t, tripCapStop)
	g.settle()
	one, two := g.stepsOfRung(t, out.CaseID, 1), g.stepsOfRung(t, out.CaseID, 2)
	if len(one) != 1 || one[0].Found != "not judged: the model provider refused: provider refused" || len(two) != 1 || two[0].Outcome != StepInProgress {
		t.Fatalf("rung 1 steps %+v, rung 2 steps %+v; want rung 1's refused and rung 2 in progress", one, two)
	}
	return g, out.CaseID
}

func (g monitorRig) rung1Off() {
	rung1Off(g.m.Runner)
	g.m.Policy = func() policy.Tree { return g.m.Runner.PgCfg().Policy().Tree }
}

// pokeRowsOf is pokeRows of card taskID.
func (g rungRig) pokeRowsOf(t *testing.T, taskID string) []string {
	t.Helper()
	ctx := context.Background()
	if _, err := g.s.PgDB().ExecContext(ctx, `TRUNCATE chat_poke_cursor; INSERT INTO chat_poke_cursor (event_id) VALUES (0)`); err != nil {
		t.Fatal(err)
	}
	poker := &Poker{Store: g.s, Current: g.r.PgCfg().Policy, Line: &busyLine{busy: map[string]bool{}, landed: map[string][]int64{}}}
	if err := poker.Pass(ctx); err != nil {
		t.Fatalf("Poker.Pass: %v", err)
	}
	rows, err := g.s.PgDB().QueryContext(ctx, `SELECT birth_kind FROM chat_messages WHERE task_id = $2 AND kind = $1 ORDER BY id`, MessageEscalation, taskID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}

// bigAnswered records a call on big the gateway allowed, a second from now,
// on another card.
func (g rungRig) bigAnswered(t *testing.T) {
	t.Helper()
	if _, err := g.s.PgDB().ExecContext(context.Background(), `INSERT INTO audit (ts, task_id, decision, reason, tool, model_alias)
		VALUES (now() + interval '1 second', 't-other', 'allowed', 'x', '', 'big')`); err != nil {
		t.Fatal(err)
	}
}
