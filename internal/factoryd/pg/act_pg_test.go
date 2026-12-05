package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// actRig is a runner on Postgres with card t1, a large agent card of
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

func newActRig(t *testing.T) actRig {
	t.Helper()
	ctx := context.Background()
	s := cardCaseStore(t, "act")
	if err := s.CreateTask(ctx, Task{ID: "t1", Kind: "agent", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: 12, Track: policy.TrackDirect, Size: "large", BudgetEUR: 3}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	c, opened, err := openAtHuman(ctx, s, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseSessionCap, StateKey: "cap",
		Problem: "Card #12 used its sessions"})
	if err != nil || !opened {
		t.Fatalf("OpenCase = %+v, %v, %v", c, opened, err)
	}
	v := policy.Version{ID: 7, Tree: projectTree(t)}
	cfg := testRunnerConfig()
	cfg.Policy = func() policy.Version { return v }
	signals, forge := &caseSignals{}, &actForge{}
	cfg.Workflows = signals
	objects := &fakeObjectStore{}
	r := PgRigRunner(s, objects, cfg, &Timeline{Objects: objects, Events: s, Store: s},
		&Forgejo{BaseURL: forge.serve(t).URL, BotUser: "factory-agent", BotPassword: "pw"})
	return actRig{r: r, s: s, c: c, signals: signals, forge: forge}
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

var oneSession = Resolution{Action: ActExtend, Args: map[string]any{"sessions": 1}}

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

// posting is a Post that answers comment id once before ran.
func posting(id int64, before func()) func(context.Context) (int64, error) {
	return func(context.Context) (int64, error) {
		if before != nil {
			before()
		}
		return id, nil
	}
}

// The human's room of 1 on the live case a trip waits on resolves it and
// raises the card's caps in one transaction. Before its first session a
// session's worth of the large card is a quarter of its 15 minutes, at
// least 5, and its 3 starts and 15 minutes hold 3, so the room adds 1
// start and 5 minutes, and no money at an opening of 0: the case reads resolved
// by sebastian on rung 3 with extend, its step says what was drawn, and
// the card_extended row is a pool draw of rung 3 naming the case. A second
// answer finds the case ended, names the first, and draws nothing.
func TestActResolvesAndDrawsInOneTransaction(t *testing.T) {
	g := newActRig(t)
	g.tripWaits(t)
	ctx := context.Background()
	got, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Via: ViaConsole, Rung: 3, Post: posting(77, nil), Res: oneSession})
	if err != nil {
		t.Fatal(err)
	}
	if got.Drawn != (policy.Draw{Sessions: 1, AgentTime: 5 * time.Minute}) || got.Comment != 77 || got.Case.ID != g.c.ID {
		t.Fatalf("result = %+v, want case %d, 1 session and 5 minutes drawn, comment 77", got, g.c.ID)
	}
	c := caseByID(t, g.s, g.c.ID)
	want := &CaseResolution{By: "sebastian", Rung: 3, Action: ActExtend, Args: map[string]any{"sessions": 1.0, "comment": 77.0}}
	if c.Status != CaseResolved || !reflect.DeepEqual(c.Resolution, want) {
		t.Fatalf("case = %s, %+v; want resolved by %+v", c.Status, c.Resolution, want)
	}
	if card := g.card(t); card.Usage.RaisedSessions != 1 || card.Usage.RaisedTime != 5*time.Minute {
		t.Fatalf("raised %+v, want 1 session and 5 minutes", card.Usage)
	}
	extended := g.rows(t, EventCardExtended)
	if len(extended) != 1 {
		t.Fatalf("card_extended rows = %+v, want one", extended)
	}
	d := extended[0].Detail
	if d["pool"] != true || d["rung"] != 3.0 || d["case_id"] != float64(g.c.ID) || d["sessions"] != 1.0 || d["agent_time_s"] != 300.0 || extended[0].Actor != "sebastian" {
		t.Fatalf("the draw row = %+v, want a pool draw of 1 session and 300 s by sebastian on rung 3 for case %d", extended[0], g.c.ID)
	}
	steps := caseStepsOf(t, g.s, g.c.ID)
	last := steps[len(steps)-1]
	if last.Rung != 3 || last.Actor != "sebastian" || last.Decision != ActExtend || last.Outcome != StepResolved ||
		len(last.Did) != 1 || last.Did[0].Action != ActExtend || last.Did[0].Result != "Added 1 session and 5 minutes of agent time." {
		t.Fatalf("the step = %+v, want sebastian's extend on rung 3, resolved, that drew 1 session and 5 minutes", last)
	}

	_, err = g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "ana", Rung: 3, Res: oneSession})
	var ended ErrCaseEnded
	at := c.ResolvedAt.UTC().Format("15:04")
	if !errors.As(err, &ended) || err.Error() != "the session cap on #12 was resolved by sebastian with extend at "+at+" UTC" {
		t.Fatalf("a second answer = %v, want the case resolved by sebastian with extend at %s UTC", err, at)
	}
	if card := g.card(t); card.Usage.RaisedSessions != 1 || len(g.rows(t, EventCardExtended)) != 1 {
		t.Fatalf("after the second answer: raised sessions %d, %d draw rows; want 1 and 1", card.Usage.RaisedSessions, len(g.rows(t, EventCardExtended)))
	}
}

// Another card drew the whole pool this month: 30 sessions, 30 hours and
// 60 EUR. Rung 2's room of 1 is refused naming the pool. The
// human's goes through and draws nothing from the pool: the month reads
// the 30 sessions drawn before it.
func TestActRefusesARungsDrawPastThePool(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "t0", Kind: "agent", Status: "running", Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: 11, Track: policy.TrackDirect, BudgetEUR: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.Record(ctx, Event{Repository: "demo-app/demo-app", TaskID: "t0", Kind: EventCardExtended, Actor: ChatUser, Via: ViaChat,
		Detail: map[string]any{"pool": true, "rung": 2, "sessions": 30, "agent_time_s": 108000, "amount_eur": 60}}); err != nil {
		t.Fatal(err)
	}
	_, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: ChatUser, Rung: 2, Res: oneSession})
	var refused ErrActRefused
	const pool = "the escalation pool leaves room for no more session's worth this month: hand it up (`hand_up`) for the human to give more"
	if !errors.As(err, &refused) || !strings.HasPrefix(err.Error(), pool+", and the factory agent may take ") {
		t.Fatalf("rung 2's extend = %v, want the pool's refusal", err)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseAtHuman {
		t.Fatalf("after the refusal the case is %s, want at_human", c.Status)
	}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3, Res: oneSession}); err != nil {
		t.Fatalf("the human's extend past the pool: %v", err)
	}
	drawn, err := g.s.PoolDrawn(ctx, "demo-app/demo-app", time.Now())
	if want := (policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}); err != nil || drawn != want {
		t.Fatalf("PoolDrawn = %+v, %v; want %+v, the human's session left out", drawn, err, want)
	}
}

// A refused answer and a note call no Post. With no Post, Act posts
// factoryd's comment on the card's issue, naming the human and the action.
// case_resolved carries the case, the rung, the answer and that comment,
// and answer_whole the comment. The answer row is a session_granted: its
// draw holds a session. A caller's Post is called once, its comment is not
// posted again by factoryd and rides in both signals.
func TestActSignalsTheRunAndPostsTheComment(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	posted := 0
	count := posting(90, func() { posted++ })
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3, Post: count, Res: Resolution{Action: ActRouteApproval}}); err == nil {
		t.Fatal("the human's route_approval went through, want it refused")
	}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3, Post: count, Res: Resolution{Action: ActNote, Note: "wait"}}); err != nil {
		t.Fatal(err)
	}
	if posted != 0 || len(g.forge.comments) != 0 {
		t.Fatalf("Post called %d times, forgejo holds %q; want none for a refusal and a note", posted, g.forge.comments)
	}
	got, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Via: ViaConsole, Rung: 3, Res: oneSession})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sebastian answered with “Give more room”: 1 session's worth."}; got.Comment != 501 || !reflect.DeepEqual(g.forge.comments, want) {
		t.Fatalf("comment %d, forgejo holds %q; want 501 and %q", got.Comment, g.forge.comments, want)
	}
	want := []reopenCall{
		{"t1", SignalCaseResolved, TaskSignal{Author: "sebastian", Comment: 501,
			Case: &CaseSignal{CaseID: g.c.ID, Rung: 3, By: "sebastian", Res: oneSession, Comment: 501}}},
		{"t1", SignalAnswerWhole, TaskSignal{Author: "sebastian", Comment: 501}},
	}
	if !reflect.DeepEqual(g.signals.got, want) {
		t.Fatalf("signals = %+v, want %+v", g.signals.got, want)
	}
	answers := g.rows(t, EventSessionGranted)
	if len(answers) != 1 || answers[0].Detail["action"] != ActExtend || answers[0].Detail["case_id"] != float64(g.c.ID) ||
		answers[0].Detail["comment"] != 501.0 || answers[0].Actor != "sebastian" || answers[0].Via != ViaConsole {
		t.Fatalf("answer rows = %+v, want sebastian's session_granted via console naming extend, the case and comment 501", answers)
	}

	g.signals.got = nil
	second, _, err := openAtHuman(ctx, g.s, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseAgentEscalate, StateKey: "ask",
		Problem: "Which file?", CommentID: 71})
	if err != nil {
		t.Fatal(err)
	}
	cont := Resolution{Action: ActContinue, Note: "the one under cmd"}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: second.ID, By: "sebastian", Rung: 3, Post: posting(88, nil), Res: cont}); err != nil {
		t.Fatal(err)
	}
	if len(g.forge.comments) != 1 {
		t.Fatalf("forgejo holds %q, want the caller's comment not posted again", g.forge.comments)
	}
	want = []reopenCall{
		{"t1", SignalCaseResolved, TaskSignal{Author: "sebastian", Comment: 88, Case: &CaseSignal{CaseID: second.ID, Rung: 3, By: "sebastian", Res: cont, Comment: 88}}},
		{"t1", SignalAnswerWhole, TaskSignal{Author: "sebastian", Comment: 88}},
	}
	if !reflect.DeepEqual(g.signals.got, want) {
		t.Fatalf("signals = %+v, want %+v", g.signals.got, want)
	}
	if answers := g.rows(t, EventQuestionAnswered); len(answers) != 1 || answers[0].Detail["action"] != ActContinue || answers[0].Detail["comment"] != 88.0 {
		t.Fatalf("answer rows = %+v, want the continue's question_answered naming comment 88", answers)
	}
}

// A note records a step and resolves nothing: the case stays at the human,
// no comment, no answer row, no signal.
func TestActNoteKeepsTheCaseOpen(t *testing.T) {
	g := newActRig(t)
	got, err := g.r.Act(context.Background(), ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3,
		Res: Resolution{Action: ActNote, Note: "keep waiting for the image"}})
	if err != nil {
		t.Fatal(err)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseAtHuman || c.Resolution != nil || got.Case.Status != CaseAtHuman {
		t.Fatalf("case = %+v, result %+v; want it at the human, unresolved", c, got.Case)
	}
	steps := caseStepsOf(t, g.s, g.c.ID)
	if len(steps) != 1 || steps[0].Rung != 3 || steps[0].Actor != "sebastian" || steps[0].Decision != ActNote ||
		steps[0].Grounds != "keep waiting for the image" || steps[0].Outcome != StepInProgress {
		t.Fatalf("steps = %+v, want sebastian's note in progress", steps)
	}
	if len(g.forge.comments) != 0 || len(g.signals.got) != 0 || len(g.rows(t, EventQuestionAnswered)) != 0 {
		t.Fatalf("comments %q, signals %+v: want none", g.forge.comments, g.signals.got)
	}
}

// The run's end of a wait withdraws the case at the human with its reason,
// and the card goes back to review on the board and on its issue. A case
// that ended already, and no case at all, are no error.
func TestEndCaseWithdrawsWithTheReason(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	const why = "the wait ended on its own: the month cap turned"
	if err := g.r.EndCase(ctx, g.c.ID, why, nil); err != nil {
		t.Fatal(err)
	}
	c := caseByID(t, g.s, g.c.ID)
	if c.Status != CaseWithdrawn || c.Resolution == nil || c.Resolution.Reason != why || c.Resolution.By != FactoryDecider {
		t.Fatalf("case = %s, %+v; want withdrawn by factoryd for %q", c.Status, c.Resolution, why)
	}
	if got := g.card(t).Status; got != "in-review" || !slices.Equal(g.forge.labels, []string{"state/in-review"}) {
		t.Fatalf("card is %s with labels %q, want in-review on both", got, g.forge.labels)
	}
	if err := g.r.EndCase(ctx, g.c.ID, "again", nil); err != nil {
		t.Fatalf("a second end = %v, want none", err)
	}
	if err := g.r.EndCase(ctx, 0, why, nil); err != nil {
		t.Fatalf("no case = %v, want none", err)
	}
}

// The run's end of a wait on an ask at the human of a card with no issue,
// as the sizing helper of #2286 waited on 2026-11-24, writes the one row
// that records the close: by the factory, naming the case, with the
// reason and the moment the reason names. The events writer withdraws the
// case by that row, and the card leaves waiting-human.
func TestEndCaseOfAnAskOnACardWithNoIssueWritesItsRow(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if _, err := g.s.DB().ExecContext(ctx, `UPDATE tasks SET issue_number = 0 WHERE id = 't1'`); err != nil {
		t.Fatal(err)
	}
	const why = "the month cap's count was reset at 07:30 UTC by sebastian"
	said := factoryd.Moments{{At: time.Date(2026, 11, 24, 7, 30, 32, 0, time.UTC), Layout: factoryd.LayoutClock}}
	if err := g.r.EndCase(ctx, g.c.ID, why, said); err != nil {
		t.Fatal(err)
	}
	rows := g.rows(t, EventQuestionWithdrawn)
	if len(rows) != 1 {
		t.Fatalf("question_withdrawn rows = %+v, want one", rows)
	}
	id, _ := toInt(rows[0].Detail["case_id"])
	if rows[0].Actor != FactoryDecider || int64(id) != g.c.ID || rows[0].Detail["reason"] != why || !reflect.DeepEqual(factoryd.MomentsOf(rows[0].Detail), said) {
		t.Fatalf("row = %+v; want factoryd's, naming case %d, for %q with %+v", rows[0], g.c.ID, why, said)
	}
	c := caseByID(t, g.s, g.c.ID)
	if c.Status != CaseWithdrawn || c.Resolution == nil || c.Resolution.Reason != why {
		t.Fatalf("case = %s, %+v; want withdrawn for %q", c.Status, c.Resolution, why)
	}
	if got := g.card(t).Status; got != "in-review" {
		t.Fatalf("card is %s, want in-review", got)
	}
}

// A case still open, which no face put to anyone, ends with no row: no
// human was asked.
func TestEndCaseOfAnOpenCaseWritesNoRow(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	open, opened, err := g.s.OpenCase(ctx, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseGateStop, StateKey: "h2", Problem: "checks wait"})
	if err != nil || !opened {
		t.Fatalf("OpenCase = %+v, %v, %v", open, opened, err)
	}
	if err := g.r.EndCase(ctx, open.ID, "the run left the wait", nil); err != nil {
		t.Fatal(err)
	}
	if c := caseByID(t, g.s, open.ID); c.Status != CaseWithdrawn {
		t.Fatalf("case = %s, want withdrawn", c.Status)
	}
	if rows := g.rows(t, EventQuestionWithdrawn); len(rows) != 0 {
		t.Fatalf("question_withdrawn rows = %+v, want none", rows)
	}
}

// A room of 2 on a card 2 sessions in, its 3.00 EUR budget spent, passes
// the policy's ceiling of 5. A session's worth is 3.00 / 2 = 1.50 EUR;
// 0.00 EUR is left, less the 0.40 reserve, and 1 of its 3 starts, so the
// room adds 1 start and 2 x 1.50 + 0.40 = 3.40 EUR, a budget of 6.40,
// which passes the limit by 1.40. The human's press writes the raise of
// the limit first, then the start, then the money, in the one transaction
// that resolves the case: the ceiling's row is off the pool, the start's
// and the money's rows are pool rows of rung 3, a human's, which the pool
// does not count.
func TestActRaisesTheCeilingThenFundsInOneTransaction(t *testing.T) {
	g := newActRig(t)
	g.tripWaits(t)
	ctx := context.Background()
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE tasks SET attempts = 2, spent_eur = 3 WHERE id = 't1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: ActExtend, Args: map[string]any{"sessions": 2}}}); err != nil {
		t.Fatal(err)
	}
	card := g.card(t)
	if card.CeilingEUR != 6.4 || card.BudgetEUR != 6.4 || card.Usage.RaisedSessions != 1 {
		t.Fatalf("ceiling %v, budget %v, raised %d; want 6.40, 6.40 and 1", card.CeilingEUR, card.BudgetEUR, card.Usage.RaisedSessions)
	}
	funded, extended := g.rows(t, EventCardFunded), g.rows(t, EventCardExtended)
	if len(funded) != 2 || funded[0].Detail["ceiling_eur"] != 6.4 || funded[0].Detail["pool"] != nil || funded[0].Detail["case_id"] != float64(g.c.ID) ||
		funded[1].Detail["amount_eur"] != 3.4 || funded[1].Detail["pool"] != true || funded[0].ID > funded[1].ID {
		t.Fatalf("card_funded rows = %+v, want the ceiling of 6.40 off the pool, then a pool row of 3.40 EUR", funded)
	}
	if len(extended) != 1 || extended[0].Detail["sessions"] != 1.0 || extended[0].Detail["agent_time_s"] != 0.0 || extended[0].ID < funded[0].ID || extended[0].ID > funded[1].ID {
		t.Fatalf("card_extended rows = %+v, want the one start between the ceiling and the money", extended)
	}
	if drawn, err := g.s.PoolDrawn(ctx, "demo-app/demo-app", time.Now()); err != nil || !drawn.IsZero() {
		t.Fatalf("PoolDrawn = %+v, %v; want nothing, the human's rows left out", drawn, err)
	}
}

// A room press is never the evidence of its own failure. The rig's card
// ran no session ever, so its first press writes the card's only event: a
// pool draw of rung 3 on the empty head and checks. The guard weighs no
// draw on a card with no session (boughtNothing false on the facts), so
// the second press is taken with no bought-nothing refusal, and the card
// gets room on without running once. Before its first session a session's
// worth is a quarter of its 15 minutes, at least 5, and the opening, which
// the rig's policy leaves at 0: 3 starts and 15 minutes hold 3, so each
// press adds 1 start and 5 minutes and no money.
func TestARoomPressIsNotBoughtNothing(t *testing.T) {
	g := newActRig(t)
	g.tripWaits(t)
	ctx := context.Background()
	if card := g.card(t); card.Usage.Attempts != 0 {
		t.Fatalf("the rig's card ran %d sessions, want none ever", card.Usage.Attempts)
	}
	press := ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Via: ViaConsole, Rung: 3, Res: oneSession}
	if _, err := g.r.Act(ctx, press); err != nil {
		t.Fatalf("the first press on the never-ran card: %v", err)
	}
	rows := g.rows(t, EventCardExtended)
	if len(rows) != 1 {
		t.Fatalf("card_extended rows = %+v, want the one press", rows)
	}
	if d := rows[0].Detail; d["pool"] != true || d["rung"] != 3.0 || d["head"] != "" || d["checks"] != "" || d["sessions"] != 1.0 || d["agent_time_s"] != 300.0 {
		t.Fatalf("the press's row = %+v, want a rung-3 pool draw of 1 start and 300 s on the empty head and checks", rows[0])
	}
	f, err := g.r.FactsAtCase(ctx, g.card(t), Case{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Attempts != 0 || f.LastDrawAt == nil || f.Head != "" || f.Checks != "" {
		t.Fatalf("facts = %+v, want no session ever and the press the newest draw, on an empty head and checks", f)
	}
	if boughtNothing(f) {
		t.Error("the press of a card that ran no session: the guard weighs no draw")
	}
	press.CaseID = 0 // the first press ended the case, so the second answers the card
	got, err := g.r.Act(ctx, press)
	if err != nil {
		t.Fatalf("the second press = %v, want it taken with no bought-nothing refusal", err)
	}
	if got.Drawn != (policy.Draw{Sessions: 1, AgentTime: 5 * time.Minute}) {
		t.Fatalf("drawn = %+v, want 1 start and 5 minutes", got.Drawn)
	}
	if card := g.card(t); card.Usage.RaisedSessions != 2 || card.Usage.RaisedTime != 10*time.Minute || card.Usage.Attempts != 0 {
		t.Fatalf("after the second press: %+v, want 2 starts and 10 minutes raised and the card still never run", card.Usage)
	}
}

// The human's close of a card with an issue records the close answer,
// then posts the note and closes the issue as factoryd's recorded close,
// which the webhook then ends the card on. The case reads resolved with
// close.
func TestActClosesTheIssueAsFactory(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: ActClose, Note: "not worth it"}}); err != nil {
		t.Fatal(err)
	}
	if !g.forge.closed || len(g.forge.comments) != 1 || !strings.HasPrefix(g.forge.comments[0], "sebastian answered with “End the card”.") ||
		!strings.Contains(g.forge.comments[0], "not worth it") {
		t.Fatalf("closed %v, comments %q; want the issue closed after one comment naming sebastian and the note", g.forge.closed, g.forge.comments)
	}
	events, err := g.s.IntakeEvents(ctx, "t1")
	if err != nil || len(events) != 2 || events[0].Kind != IntakeCloseAnswer || events[0].Author != "sebastian" || events[0].Body != "closed by sebastian: not worth it" ||
		events[1].Kind != IntakeFactoryClosed || events[1].CommentID != 12 {
		t.Fatalf("intake rows = %+v, %v; want sebastian's close answer, then factoryd's recorded close of issue 12", events, err)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseResolved || c.Resolution.Action != ActClose {
		t.Fatalf("case = %s, %+v; want resolved with close", c.Status, c.Resolution)
	}
}

// The human's comment comes after the close: a close Forgejo refuses
// leaves the case open with nothing posted and no close answer, and once
// the close goes through, Post runs on the closed issue and factoryd posts
// no comment of its own, one close answer standing.
func TestActPostsTheHumansCommentAfterTheClose(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	var closedAtPost []bool
	post := func(context.Context) (int64, error) {
		g.forge.mu.Lock()
		defer g.forge.mu.Unlock()
		closedAtPost = append(closedAtPost, g.forge.closed)
		return 91, nil
	}
	in := ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: ActClose, Note: "not worth it"}, Post: post}
	g.forge.closeFails = true
	if _, err := g.r.Act(ctx, in); err == nil {
		t.Fatal("the close Forgejo refused went through")
	}
	answers := func() (n int) {
		t.Helper()
		rows, err := g.s.IntakeEvents(ctx, "t1")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range rows {
			if e.Kind == IntakeCloseAnswer {
				n++
			}
		}
		return n
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseAtHuman || len(closedAtPost) != 0 || answers() != 0 {
		t.Fatalf("case %s, Post called %d times, %d close answers; want the case open, no Post and no close answer", c.Status, len(closedAtPost), answers())
	}
	g.forge.closeFails = false
	got, err := g.r.Act(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(closedAtPost, []bool{true}) || got.Comment != 91 || len(g.forge.comments) != 0 || caseByID(t, g.s, g.c.ID).Status != CaseResolved || answers() != 1 {
		t.Fatalf("closed at Post %v, comment %d, factoryd's comments %q; want one Post after the close, comment 91, none of factoryd's, the case resolved",
			closedAtPost, got.Comment, g.forge.comments)
	}
}

// A withdrawal with no note gives the reason who withdrew it, so its end
// never reads as a withdrawal for no reason. Withdraw is the factory's
// own: factoryd withdraws on rung 0.
func TestActWithdrawalWithNoNoteNamesWhoWithdrew(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: FactoryDecider, Rung: 0, Res: Resolution{Action: ActWithdraw}}); err != nil {
		t.Fatal(err)
	}
	c := caseByID(t, g.s, g.c.ID)
	want := fmt.Sprintf("the session cap on #12 was withdrawn at %s UTC: withdrawn by %s", c.ResolvedAt.UTC().Format("15:04"), FactoryDecider)
	if err := (ErrCaseEnded{Case: c, Card: "#12"}); err.Error() != want {
		t.Fatalf("the ended case reads %q, want %q", err.Error(), want)
	}
}

// The webhook's copy of the human's comment may resolve the case between
// Post and the transaction: Act's answer on that very comment resolves it
// again with its action and draw. A case the copy of another comment
// resolved stays ended as that answer, and the run hears nothing more.
func TestActTakesOverTheWebhooksCopyOfItsComment(t *testing.T) {
	g := newActRig(t)
	g.tripWaits(t)
	ctx := context.Background()
	webhook := func(comment int64) func() {
		return func() {
			if _, err := g.s.Record(ctx, Event{Repository: "demo-app/demo-app", TaskID: "t1", IssueNumber: 12, Kind: EventQuestionAnswered,
				Actor: "sebastian", Via: ViaWebhook, Detail: map[string]any{"comment": comment}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3, Post: posting(77, webhook(77)), Res: oneSession}); err != nil {
		t.Fatalf("the answer on comment 77: %v", err)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseResolved || c.Resolution.Action != ActExtend || g.card(t).Usage.RaisedSessions != 1 {
		t.Fatalf("case = %s, %+v, raised %d; want resolved with extend and 1 session raised", c.Status, c.Resolution, g.card(t).Usage.RaisedSessions)
	}
	second, _, err := openAtHuman(ctx, g.s, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseAgentEscalate, StateKey: "ask",
		Problem: "Which file?"})
	if err != nil {
		t.Fatal(err)
	}
	cont := Resolution{Action: ActContinue, Note: "the one under cmd"}
	_, err = g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: second.ID, By: "sebastian", Rung: 3, Post: posting(79, webhook(78)), Res: cont})
	var ended ErrCaseEnded
	if !errors.As(err, &ended) || ended.Case.Resolution.Action != CaseAnswer {
		t.Fatalf("an answer on comment 79 after the copy of 78 resolved its case = %v, want the case ended with answer", err)
	}
	if c := caseByID(t, g.s, second.ID); c.Resolution.Action != CaseAnswer || len(g.signals.got) != 2 {
		t.Fatalf("the second case = %+v, signals %+v; want the webhook copy's answer kept and only the first answer's two signals", c.Resolution, g.signals.got)
	}
}

// factoryd withdraws a case the card outgrew on rung 0, withdraw being
// the factory's own: the case reads withdrawn by factoryd with the
// reason, its step says so, and no comment, answer row or signal follows.
// The case is at the human, so its question_withdrawn row says why, and it
// was never faced, so the row names no withdrawal comment.
func TestActWithdrawsTheCase(t *testing.T) {
	g := newActRig(t)
	if _, err := g.r.Act(context.Background(), ActInput{TaskID: "t1", CaseID: g.c.ID, By: FactoryDecider, Rung: 0,
		Res: Resolution{Action: ActWithdraw, Note: "the card moved past its cap"}}); err != nil {
		t.Fatal(err)
	}
	c := caseByID(t, g.s, g.c.ID)
	want := &CaseResolution{By: FactoryDecider, Rung: 0, Action: ActWithdraw, Reason: "the card moved past its cap"}
	if c.Status != CaseWithdrawn || !reflect.DeepEqual(c.Resolution, want) {
		t.Fatalf("case = %s, %+v; want withdrawn by %+v", c.Status, c.Resolution, want)
	}
	if steps := caseStepsOf(t, g.s, g.c.ID); len(steps) != 1 || steps[0].Outcome != StepWithdrawn || steps[0].Rung != 0 {
		t.Fatalf("steps = %+v, want factoryd's withdrawn step", steps)
	}
	if len(g.forge.comments) != 0 || len(g.signals.got) != 0 || len(g.rows(t, EventQuestionAnswered)) != 0 {
		t.Fatalf("comments %q, signals %+v: want none", g.forge.comments, g.signals.got)
	}
	if rows := g.rows(t, EventQuestionWithdrawn); len(rows) != 1 || rows[0].Detail["reason"] != "the card moved past its cap" || rows[0].Detail["withdrawal"] != nil {
		t.Fatalf("withdrawals %+v; want one with the reason and no comment", rows)
	}
}

// Rung 0's withdrawal of a case at the human posts its note exactly where
// the case's face asked. A session cap faced at comment 400 gets the note
// as comment 501, which its question_withdrawn row names. A merge approval
// gets none and its row names none: a merge's face posts no comment, and
// its kind alone keeps the note off, even beside a face step naming 400.
func TestActWithdrawalPostsItsNoteWhereTheFaceAsked(t *testing.T) {
	for _, tc := range []struct {
		kind       CaseKind
		comments   []string
		withdrawal any
	}{
		{CaseSessionCap, []string{"This card withdraws its question above because the stop cleared. It needs no answer."}, float64(501)},
		{CaseMergeApproval, nil, nil},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			ctx := context.Background()
			g := newActRig(t)
			c := g.c
			if tc.kind == CaseMergeApproval {
				var err error
				if c, _, err = openAtHuman(ctx, g.s, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseMergeApproval, StateKey: "merge",
					Problem: "Merge #9?"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := g.s.AppendCaseStep(ctx, CaseStep{CaseID: c.ID, Rung: 3, Actor: FactoryDecider, CommentID: 400, Outcome: StepInProgress}); err != nil {
				t.Fatal(err)
			}
			if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: c.ID, By: FactoryDecider, Rung: 0,
				Res: Resolution{Action: ActWithdraw, Note: "the stop cleared"}}); err != nil {
				t.Fatal(err)
			}
			if got := caseByID(t, g.s, c.ID); got.Status != CaseWithdrawn || !slices.Equal(g.forge.comments, tc.comments) {
				t.Fatalf("case %s, comments %q; want it withdrawn and the comments %q", got.Status, g.forge.comments, tc.comments)
			}
			if rows := g.rows(t, EventQuestionWithdrawn); len(rows) != 1 || rows[0].Detail["case_id"] != float64(c.ID) || rows[0].Detail["withdrawal"] != tc.withdrawal {
				t.Fatalf("withdrawals %+v; want one naming case %d and the comment %v", rows, c.ID, tc.withdrawal)
			}
		})
	}
}

// One session is left in the project's pool and two cards' cases are
// answered by the chat at the same moment, each drawing one: one lands, the
// other is refused naming the pool, and the month reads 30 sessions drawn.
func TestActDrawsThePoolOnceUnderTwoAnswers(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "t2", Kind: "agent", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: 14, Track: policy.TrackDirect, Size: "large", BudgetEUR: 3}); err != nil {
		t.Fatal(err)
	}
	other, _, err := openAtHuman(ctx, g.s, Case{TaskID: "t2", Repository: "demo-app/demo-app", Kind: CaseSessionCap, StateKey: "cap",
		Problem: "Card #14 used its sessions"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.Record(ctx, Event{Repository: "demo-app/demo-app", TaskID: "t2", Kind: EventCardExtended, Actor: ChatUser, Via: ViaChat,
		Detail: map[string]any{"pool": true, "rung": 2, "sessions": 29}}); err != nil {
		t.Fatal(err)
	}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, in := range []ActInput{{TaskID: "t1", CaseID: g.c.ID}, {TaskID: "t2", CaseID: other.ID}} {
		in.By, in.Rung, in.Res = ChatUser, 2, oneSession
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = g.r.Act(ctx, in)
		}()
	}
	wg.Wait()
	var refused ErrActRefused
	landed := slices.IndexFunc(errs, func(err error) bool { return err == nil })
	if landed < 0 || !errors.As(errs[1-landed], &refused) || !strings.Contains(errs[1-landed].Error(), "the escalation pool leaves room for no more session's worth this month") {
		t.Fatalf("errors = %v, want one answer to land and the other refused by the pool", errs)
	}
	if drawn, err := g.s.PoolDrawn(ctx, "demo-app/demo-app", time.Now()); err != nil || drawn.Sessions != 30 {
		t.Fatalf("PoolDrawn = %+v, %v; want 30 sessions", drawn, err)
	}
}

// The resolution's transaction weighs the draw against the pool again
// under the project's lock: with the pool's 30 sessions drawn, a draw of
// one more the facts let through is refused, the case stays live and
// nothing is drawn. The human's draw, with no bound, goes through.
func TestResolveCaseWeighsThePoolUnderItsLock(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if _, err := g.s.Record(ctx, Event{Repository: "demo-app/demo-app", TaskID: "t1", Kind: EventCardExtended, Actor: ChatUser, Via: ViaChat,
		Detail: map[string]any{"pool": true, "rung": 2, "sessions": 30}}); err != nil {
		t.Fatal(err)
	}
	draw := CaseDraw{Rung: 2, Extend: policy.Draw{Sessions: 1}, Pool: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60},
		Event: Event{Repository: "demo-app/demo-app", IssueNumber: 12, Actor: ChatUser, Via: ViaChat, Detail: map[string]any{"pool": true, "rung": 2}}}
	res := CaseResolution{By: ChatUser, Rung: 2, Action: ActExtend}
	var spent *DrawBoundError
	const want = "the escalation pool leaves room for no more session's worth this month: hand it up (`hand_up`) for the human to give more"
	if err := g.s.ResolveCase(ctx, g.c.ID, res, &draw, &CaseStep{Rung: 2, Actor: ChatUser}, nil); !errors.As(err, &spent) || spent.Card || err.Error() != want {
		t.Fatalf("ResolveCase past the pool = %v, want the pool's DrawBoundError: %s", err, want)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseAtHuman || g.card(t).Usage.RaisedSessions != 0 || len(caseStepsOf(t, g.s, g.c.ID)) != 0 {
		t.Fatalf("case %s, raised %d: want it live, nothing raised and no step", c.Status, g.card(t).Usage.RaisedSessions)
	}
	draw.Rung, res.By, res.Rung = 3, "sebastian", 3
	if err := g.s.ResolveCase(ctx, g.c.ID, res, &draw, nil, nil); err != nil || g.card(t).Usage.RaisedSessions != 1 {
		t.Fatalf("the human's draw = %v, raised %d; want it through", err, g.card(t).Usage.RaisedSessions)
	}
}

// A pool drawn past its 30 sessions, 30 hours and 60 EUR, to 49 sessions,
// 52554 s and 84.30 EUR, by rung 2 before a change lowered it. Under the
// lock rung 2's room of 2 without money, a session and 30 minutes, is
// refused naming the room of 1 below it, its 30 minutes alone, which the
// pool's 924 minutes hold; that draw lands: a part drawn past its bound
// refuses only a draw that asks for some of it.
func TestResolveCaseNamesTheFitOfAnOverdrawnPool(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	for _, e := range []Event{
		{Kind: EventCardExtended, Detail: map[string]any{"pool": true, "rung": 2, "sessions": 49, "agent_time_s": 52554}},
		{Kind: EventCardFunded, Detail: map[string]any{"pool": true, "rung": 2, "amount_eur": 84.30}},
	} {
		e.Repository, e.TaskID, e.Actor, e.Via = "demo-app/demo-app", "t1", ChatUser, ViaChat
		if _, err := g.s.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	draw := CaseDraw{Rung: 2, Extend: policy.Draw{Sessions: 1, AgentTime: 30 * time.Minute}, Pool: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60},
		Below: []Room{{N: 1, Est: Estimate{Time: 30 * time.Minute}, AgentTime: 30 * time.Minute}},
		Event: Event{Repository: "demo-app/demo-app", IssueNumber: 12, Actor: ChatUser, Via: ViaChat, Detail: map[string]any{"pool": true, "rung": 2}}}
	res := CaseResolution{By: ChatUser, Rung: 2, Action: ActExtend}
	const want = "the escalation pool leaves room for 1 more session's worth this month, about 30 minutes: ask for that, or hand it up (`hand_up`) for the human to give more"
	var spent *DrawBoundError
	err := g.s.ResolveCase(ctx, g.c.ID, res, &draw, &CaseStep{Rung: 2, Actor: ChatUser}, nil)
	if !errors.As(err, &spent) || spent.Fit.N != 1 || err.Error() != want {
		t.Fatalf("rung 2's session and 30 minutes = %v, want the pool's refusal\n%s", err, want)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseAtHuman || g.card(t).Usage.RaisedTime != 0 {
		t.Fatalf("case %s, raised %v: want it live and nothing raised", c.Status, g.card(t).Usage.RaisedTime)
	}
	draw.Extend = policy.Draw{AgentTime: 30 * time.Minute}
	if err := g.s.ResolveCase(ctx, g.c.ID, res, &draw, &CaseStep{Rung: 2, Actor: ChatUser}, nil); err != nil || g.card(t).Usage.RaisedTime != 30*time.Minute {
		t.Fatalf("rung 2's 30 minutes alone = %v, raised %v; want them drawn", err, g.card(t).Usage.RaisedTime)
	}
}

// The store names a fit among the rooms below the one asked, as
// drawWithin does: with the pool's 30 hours drawn, rung 2's room of 2 at
// an agent time cap, a session and 30 minutes, has below it a room of 1
// that needs a minute, so nothing fits, not the session alone.
func TestResolveCaseNamesNoFitWhenNoRoomBelowFits(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if _, err := g.s.Record(ctx, Event{Repository: "demo-app/demo-app", TaskID: "t1", Kind: EventCardExtended, Actor: ChatUser, Via: ViaChat,
		Detail: map[string]any{"pool": true, "rung": 2, "sessions": 10, "agent_time_s": 108000}}); err != nil {
		t.Fatal(err)
	}
	draw := CaseDraw{Rung: 2, Extend: policy.Draw{Sessions: 1, AgentTime: 30 * time.Minute}, Pool: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60},
		Below: []Room{{N: 1, Est: Estimate{Time: 30 * time.Minute}, AgentTime: time.Minute}},
		Event: Event{Repository: "demo-app/demo-app", IssueNumber: 12, Actor: ChatUser, Via: ViaChat, Detail: map[string]any{"pool": true, "rung": 2}}}
	const want = "the escalation pool leaves room for no more session's worth this month: hand it up (`hand_up`) for the human to give more"
	err := g.s.ResolveCase(ctx, g.c.ID, CaseResolution{By: ChatUser, Rung: 2, Action: ActExtend}, &draw, &CaseStep{Rung: 2, Actor: ChatUser}, nil)
	var spent *DrawBoundError
	if !errors.As(err, &spent) || err.Error() != want {
		t.Fatalf("rung 2's session and 30 minutes = %v, want\n%s", err, want)
	}
}

// The card's draw bound is weighed in the transaction too: with rung 1's
// draws of 3 sessions on t1, the whole bound of a large card, rung 1's
// draw of one more is refused naming the bound and the case stays live.
// Rung 2 draws past the card's bound, within the pool.
func TestResolveCaseWeighsTheCardsDrawBoundUnderTheLock(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if _, err := g.s.Record(ctx, Event{Repository: "demo-app/demo-app", TaskID: "t1", Kind: EventCardExtended, Actor: FactoryDecider, Via: ViaFactoryd,
		Detail: map[string]any{"pool": true, "rung": 1, "sessions": 3}}); err != nil {
		t.Fatal(err)
	}
	draw := CaseDraw{Rung: 1, Extend: policy.Draw{Sessions: 1}, CardBound: policy.Draw{Sessions: 3, AgentTime: 90 * time.Minute, EUR: 6},
		Pool:  policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60},
		Event: Event{Repository: "demo-app/demo-app", IssueNumber: 12, Actor: FactoryDecider, Via: ViaFactoryd, Detail: map[string]any{"pool": true, "rung": 1}}}
	res := CaseResolution{By: FactoryDecider, Rung: 1, Action: ActExtend}
	var bound *DrawBoundError
	err := g.s.ResolveCase(ctx, g.c.ID, res, &draw, nil, nil)
	if !errors.As(err, &bound) || !bound.Card || err.Error() != "the card's draw bound leaves room for no more session's worth: hand it up (`hand_up`) for the factory agent or the human to give more" {
		t.Fatalf("ResolveCase past the card's bound = %v, want the card's DrawBoundError", err)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Status != CaseAtHuman || g.card(t).Usage.RaisedSessions != 0 {
		t.Fatalf("case %s, raised %d: want it live and nothing raised", c.Status, g.card(t).Usage.RaisedSessions)
	}
	draw.Rung, res.Rung = 2, 2
	if err := g.s.ResolveCase(ctx, g.c.ID, res, &draw, nil, nil); err != nil || g.card(t).Usage.RaisedSessions != 1 {
		t.Fatalf("rung 2's draw = %v, raised %d; want it through", err, g.card(t).Usage.RaisedSessions)
	}
}

// A draw that fails in the resolution's transaction, a fund of 10 EUR past
// the policy's ceiling of 5 on a budget of 3, rolls the case's end back:
// it stays at the human with no step, and nothing is drawn.
func TestResolveCaseLeavesTheCaseLiveWhenItsDrawFails(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	draw := CaseDraw{Rung: 3, FundEUR: 10, PolicyCeiling: 5, Event: Event{Repository: "demo-app/demo-app", IssueNumber: 12, Actor: "sebastian", Via: ViaConsole,
		Detail: map[string]any{"pool": true, "rung": 3}}}
	var capped *CardCapError
	if err := g.s.ResolveCase(ctx, g.c.ID, CaseResolution{By: "sebastian", Rung: 3, Action: ActExtend}, &draw, &CaseStep{Rung: 3, Actor: "sebastian"}, nil); !errors.As(err, &capped) {
		t.Fatalf("ResolveCase = %v, want CardCapError", err)
	}
	c := caseByID(t, g.s, g.c.ID)
	if c.Status != CaseAtHuman || c.Resolution != nil || g.card(t).BudgetEUR != 3 || len(g.rows(t, EventCardFunded)) != 0 || len(caseStepsOf(t, g.s, g.c.ID)) != 0 {
		t.Fatalf("case %s, %+v, budget %v: want it at the human, unresolved, 3 EUR, no row and no step", c.Status, c.Resolution, g.card(t).BudgetEUR)
	}
}

// A human card's case takes a value of its question's choices: Act records
// it, resolves the case and runs nothing, and no run is signalled. A value
// the question does not offer is refused with the choices.
func TestActTakesAHumanCardsChoice(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "h1", Kind: "human", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: 13, BudgetEUR: 0}); err != nil {
		t.Fatal(err)
	}
	q := HumanQuestion{Ask: "Roll the release?", Choices: []QuestionChoice{{Value: AnswerDismiss, Label: "Dismiss"}, {Value: AnswerCheckAgain, Label: "Check again"}}}
	c, _, err := openAtHuman(ctx, g.s, Case{TaskID: "h1", Repository: "demo-app/demo-app", Kind: CaseHumanCard, StateKey: "roll", Problem: q.Ask})
	if err != nil {
		t.Fatal(err)
	}
	askOwn(t, g.s, "h1", c.ID, q.Choices...)
	_, err = g.r.Act(ctx, ActInput{TaskID: "h1", CaseID: c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: "deploy"}})
	var refused ErrActRefused
	if want := "card #13 takes one of its choices, with your note beside it: Dismiss (dismiss), Check again (check_again)"; !errors.As(err, &refused) || err.Error() != want {
		t.Fatalf("a value it does not offer = %v, want %q", err, want)
	}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "h1", CaseID: c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: AnswerDismiss}}); err != nil {
		t.Fatal(err)
	}
	if got := caseByID(t, g.s, c.ID); got.Status != CaseResolved || got.Resolution.Action != AnswerDismiss {
		t.Fatalf("case = %s, %+v; want resolved with %s", got.Status, got.Resolution, AnswerDismiss)
	}
	events, err := g.s.TaskEventsOfKind(ctx, "h1", EventQuestionAnswered, 10)
	if err != nil || len(events) != 1 || events[0].Detail["value"] != AnswerDismiss {
		t.Fatalf("h1's rows = %+v, %v; want the answer row with the value", events, err)
	}
	if len(g.signals.got) != 0 || len(g.forge.comments) != 0 {
		t.Fatalf("signals %+v, comments %q; want none for a human card", g.signals.got, g.forge.comments)
	}
}

// A card with two live cases takes a choice on the case whose own ask offers
// it: a value only the older case's ask offers is taken there and refused on
// the newer case, though the newer ask is the card's newest.
func TestActReadsTheChoicesOfTheCasesOwnAsk(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "h2", Kind: "human", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app", IssueNumber: 14}); err != nil {
		t.Fatal(err)
	}
	open := func(key string, offers ...QuestionChoice) Case {
		c, _, err := openAtHuman(ctx, g.s, Case{TaskID: "h2", Repository: "demo-app/demo-app", Kind: CaseHumanCard, StateKey: key, Problem: key})
		if err != nil {
			t.Fatal(err)
		}
		askOwn(t, g.s, "h2", c.ID, offers...)
		return c
	}
	older := open("older", QuestionChoice{Value: AnswerDismiss, Label: "Dismiss"}, QuestionChoice{Value: AnswerCheckAgain, Label: "Check again"})
	newer := open("newer", QuestionChoice{Value: AnswerDismiss, Label: "Dismiss"})
	_, err := g.r.Act(ctx, ActInput{TaskID: "h2", CaseID: newer.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: AnswerCheckAgain}})
	var refused ErrActRefused
	if want := "card #14 takes one of its choices, with your note beside it: Dismiss (dismiss)"; !errors.As(err, &refused) || err.Error() != want {
		t.Fatalf("the newer case taking the older's choice = %v, want %q", err, want)
	}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "h2", CaseID: older.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: AnswerCheckAgain}}); err != nil {
		t.Fatalf("the older case taking its own choice: %v", err)
	}
	if got := caseByID(t, g.s, older.ID); got.Status != CaseResolved || got.Resolution.Action != AnswerCheckAgain {
		t.Fatalf("older case = %s, %+v; want resolved with %s", got.Status, got.Resolution, AnswerCheckAgain)
	}
	if got := caseByID(t, g.s, newer.ID); got.Status != CaseAtHuman {
		t.Fatalf("newer case = %s; want it still at the human", got.Status)
	}
}

// A human card's close is a choice like any other: Act records it and
// resolves the case, and leaves the issue to the console, which closes it
// as the human. Nothing goes to Forgejo.
func TestActLeavesAHumanCardsCloseToTheConsole(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "h1", Kind: "human", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: 13}); err != nil {
		t.Fatal(err)
	}
	q := HumanQuestion{Ask: "Rotate the key?", Choices: []QuestionChoice{{Value: AnswerGo, Label: "Have the factory do it"}, {Value: AnswerClose, Label: "Done"}}}
	c, _, err := openAtHuman(ctx, g.s, Case{TaskID: "h1", Repository: "demo-app/demo-app", Kind: CaseHumanCard, StateKey: "key", Problem: q.Ask})
	if err != nil {
		t.Fatal(err)
	}
	out, err := g.r.Act(ctx, ActInput{TaskID: "h1", CaseID: c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: AnswerClose, Note: "Done"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := caseByID(t, g.s, c.ID); got.Status != CaseResolved || got.Resolution.Action != AnswerClose || len(out.Did) != 0 {
		t.Fatalf("case = %s, %+v, did %+v; want resolved with close and nothing run", got.Status, got.Resolution, out.Did)
	}
	if g.forge.closed || len(g.forge.comments) != 0 || len(g.signals.got) != 0 {
		t.Fatalf("closed %v, comments %q, signals %+v; want no Forgejo call and no signal", g.forge.closed, g.forge.comments, g.signals.got)
	}
}

// The keys the caller hands beside an answer ride every row Act writes for
// it, the draw's and the answer's, so a chat token's turn names its token
// on each; a key of Act's own is never replaced.
func TestActCarriesTheCallersDetailOnEveryRow(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	token := map[string]any{"id": 3, "name": "laptop"}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Via: ViaChat, Rung: 3,
		Res:    Resolution{Action: ActExtend, Args: map[string]any{"sessions": 1}, Note: "go on"},
		Detail: map[string]any{"token": token, "rung": "the caller's"}}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": 3.0, "name": "laptop"}
	extended, answered := g.rows(t, EventCardExtended), g.rows(t, EventSessionGranted)
	if len(extended) != 1 || !reflect.DeepEqual(extended[0].Detail["token"], want) || extended[0].Detail["rung"] != 3.0 {
		t.Fatalf("card_extended rows = %+v; want one with the token and rung 3", extended)
	}
	if len(answered) != 1 || !reflect.DeepEqual(answered[0].Detail["token"], want) {
		t.Fatalf("session_granted rows = %+v; want one with the token", answered)
	}
}

// Closing a human card is open to the human whatever its question offers,
// as its Close button is: Act resolves its case with close on a card whose
// ask offers no close.
func TestActTakesAHumanCardsCloseItsQuestionDoesNotOffer(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	for _, tc := range []struct {
		id    string
		issue int64
	}{{"h1", 13}, {"h2", 14}} {
		if err := g.s.CreateTask(ctx, Task{ID: tc.id, Kind: "human", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app",
			IssueNumber: tc.issue}); err != nil {
			t.Fatal(err)
		}
		c, _, err := openAtHuman(ctx, g.s, Case{TaskID: tc.id, Repository: "demo-app/demo-app", Kind: CaseHumanCard, StateKey: tc.id,
			Problem: "a person's work"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.r.Act(ctx, ActInput{TaskID: tc.id, CaseID: c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: ActClose, Note: "done by hand"}}); err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		if got := caseByID(t, g.s, c.ID); got.Status != CaseResolved || got.Resolution.Action != ActClose {
			t.Fatalf("%s: case = %s, %+v; want resolved with close", tc.id, got.Status, got.Resolution)
		}
	}
	if g.forge.closed || len(g.forge.comments) != 0 {
		t.Fatalf("closed %v, comments %q; want no Forgejo call", g.forge.closed, g.forge.comments)
	}
}

// A caller's own "comment" key never reaches the case: the comment the
// resolution names is the one the answer posted, and an answer that
// posted none names none.
func TestActDropsTheCallersComment(t *testing.T) {
	g := newActRig(t)
	if _, err := g.r.Act(context.Background(), ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3,
		Res: Resolution{Action: ActExtend, Args: map[string]any{"sessions": 1, "comment": 99}}}); err != nil {
		t.Fatal(err)
	}
	if c := caseByID(t, g.s, g.c.ID); c.Resolution == nil || c.Resolution.Args["comment"] != nil {
		t.Fatalf("resolution = %+v, want no comment of the caller's", c.Resolution)
	}
}

// A grant on a card that ended, with no case, is refused by the table
// naming the end: nothing is drawn, no row is written and the card's
// sessions stay.
func TestActRefusesAnExtendOnAnEndedCard(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "t2", Kind: "agent", Status: "done", Objective: "x", Repository: "demo-app/demo-app", IssueNumber: 14, Track: policy.TrackDirect}); err != nil {
		t.Fatal(err)
	}
	_, err := g.r.Act(ctx, ActInput{TaskID: "t2", By: "sebastian", Rung: 3, Res: oneSession})
	var refused ErrActRefused
	if !errors.As(err, &refused) || !strings.HasPrefix(err.Error(), "this card ended done: more room buys nothing, file a new card") {
		t.Fatalf("an extend on a done card = %v, want the refusal naming its end", err)
	}
	card, _, err := g.s.Task(ctx, "t2")
	if err != nil || card.Usage.RaisedSessions != 0 {
		t.Fatalf("t2 = %+v, %v; want no session raised", card.Usage, err)
	}
	if events, err := g.s.TaskEvents(ctx, "t2", 10); err != nil || len(events) != 0 {
		t.Fatalf("t2's rows = %+v, %v; want none", events, err)
	}
}

// An extend's step names what it raised, a start and the 5 minutes a
// session's worth of the never-run card lacks, and its answer's text the
// room it gave.
func TestActStepNamesWhatAnExtendRaised(t *testing.T) {
	g := newActRig(t)
	got, err := g.r.Act(context.Background(), ActInput{TaskID: "t1", CaseID: g.c.ID, By: "sebastian", Rung: 3,
		Res: Resolution{Action: ActExtend, Args: map[string]any{"sessions": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []CaseAction{{Action: ActExtend, Args: map[string]any{"sessions": 1}, Result: "Added 1 session and 5 minutes of agent time."}}
	if !reflect.DeepEqual(got.Did, want) {
		t.Fatalf("did = %+v, want %+v", got.Did, want)
	}
	if text := `The session cap on #12 ("Card #12 used its sessions") is resolved with “Give more room”: 1 session's worth.`; got.Text != text {
		t.Fatalf("text = %q, want %q", got.Text, text)
	}
}

// A check-in's spend stop names its stop in the case's facts, from the
// trip, not from its reason: the repeat of a call cap's stop, whose ask names
// no cap, still opens as the call cap's.
func TestTripCaseKeepsTheCheckinStop(t *testing.T) {
	g := newActRig(t)
	repeat := CheckinSpendAsk + "The restart produced no new commit, the head is still c1. What should the agent do?"
	c, _, err := g.r.PgTripCase(context.Background(), g.card(t), CaseFacts{}, TripInput{TaskID: "t1", Reason: repeat, CheckinStop: CheckinStopCallCap, Kind: CaseCheckinShare})
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != CaseCheckinShare || c.Facts["checkin_stop"] != CheckinStopCallCap {
		t.Fatalf("case = %s, facts %v; want checkin_share with checkin_stop %q", c.Kind, c.Facts, CheckinStopCallCap)
	}
}

// alice and bob both close t1's live case at once. alice's answer holds
// the case from its read to its end: her close of #12 runs and her Post
// waits while bob's answer comes. bob's waits for the case, then finds it
// resolved by alice with close and is refused, with no close and no Post
// of his run: one close of #12, one Post.
func TestActHoldsTheCaseFromItsReadToItsEnd(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	closing := Resolution{Action: ActClose}
	var mu sync.Mutex
	var posts []string
	inside, release, bobPosted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	post := func(by string, wait bool) func(context.Context) (int64, error) {
		return func(context.Context) (int64, error) {
			mu.Lock()
			posts = append(posts, by)
			mu.Unlock()
			if wait {
				close(inside)
				<-release
				return 601, nil
			}
			close(bobPosted)
			return 602, nil
		}
	}
	errs := make(chan error, 2)
	go func() {
		_, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "alice", Rung: 3, Res: closing, Post: post("alice", true)})
		errs <- err
	}()
	<-inside
	var bob error
	bobDone := make(chan struct{})
	go func() {
		_, bob = g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: g.c.ID, By: "bob", Rung: 3, Res: closing, Post: post("bob", false)})
		close(bobDone)
	}()
	select {
	case <-bobPosted:
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := <-errs; err != nil {
		t.Fatalf("alice's close: %v", err)
	}
	<-bobDone
	var ended ErrCaseEnded
	if !errors.As(bob, &ended) || ended.Case.Resolution == nil || ended.Case.Resolution.By != "alice" || ended.Case.Resolution.Action != ActClose {
		t.Fatalf("bob's close = %v; want refused, the case resolved by alice with close", bob)
	}
	g.forge.mu.Lock()
	closes := g.forge.closes
	g.forge.mu.Unlock()
	if closes != 1 || !slices.Equal(posts, []string{"alice"}) {
		t.Fatalf("closes of #12 %d, posts %q; want one close and alice's Post alone", closes, posts)
	}
}

// RecordGrant retried after its commit (a timeout, a crash) writes nothing
// twice: the second run of the same identity drops its row on the events'
// identity, adds nothing to the card's row, and publishes nothing. The
// one row is a human's grant, of rung 3, which the month's pool does not
// count.
func TestRecordGrantIsOnceByItsIdentity(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	bus := NewEventBus()
	g.s.SetBus(bus)
	ch := make(chan Event, 4)
	defer bus.Subscribe("demo-app/demo-app", ch)()
	key := IdentityKey(EventCardExtended, "run-1", "3")
	for range 2 {
		if err := g.r.RecordGrant(ctx, "t1", "sebastian", policy.Draw{Sessions: 1}, key); err != nil {
			t.Fatal(err)
		}
	}
	if rows := g.rows(t, EventCardExtended); len(rows) != 1 || rows[0].Actor != "sebastian" || rows[0].Detail["sessions"] != 1.0 {
		t.Fatalf("card_extended rows = %+v, want sebastian's one", rows)
	}
	if drawn, err := g.s.PoolDrawn(ctx, "demo-app/demo-app", time.Now()); err != nil || !drawn.IsZero() {
		t.Fatalf("the pool drew %+v, %v; want nothing", drawn, err)
	}
	if card := g.card(t); card.Usage.RaisedSessions != 0 {
		t.Fatalf("raised sessions = %d, want 0: the run granted it", card.Usage.RaisedSessions)
	}
	if got := len(ch); got != 1 {
		t.Fatalf("published %d rows, want the one", got)
	}
}

// By hand, on Postgres: the project agent's draw at the cap is rung 2's,
// a card_extended row by factory-chat that the pool counts, and refused
// past the pool (drawFits weighs rung 2 against it) with a typed
// draw-refused and no second row.
func TestAgentDrawIsBoundedByThePool(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.r.AgentDraw(ctx, "t1", ChatUser, policy.Draw{Sessions: 1}, IdentityKey(EventCardExtended, "run-1", "1", "0s")); err != nil {
		t.Fatal(err)
	}
	if rows := g.rows(t, EventCardExtended); len(rows) != 1 || rows[0].Actor != ChatUser || rows[0].Detail["rung"] != 2.0 || rows[0].Detail["pool"] != true {
		t.Fatalf("card_extended rows = %+v, want factory-chat's one on rung 2", rows)
	}
	if drawn, err := g.s.PoolDrawn(ctx, "demo-app/demo-app", time.Now()); err != nil || drawn != (policy.Draw{Sessions: 1}) {
		t.Fatalf("the pool drew %+v, %v; want 1 session", drawn, err)
	}
	var app *temporal.ApplicationError
	if err := g.r.AgentDraw(ctx, "t1", ChatUser, policy.Draw{Sessions: 999}, IdentityKey(EventCardExtended, "run-1", "2", "0s")); !errors.As(err, &app) || app.Type() != ErrDrawRefused {
		t.Fatalf("past the pool = %v, want a typed draw-refused", err)
	}
	if rows := g.rows(t, EventCardExtended); len(rows) != 1 {
		t.Fatalf("card_extended rows = %+v, want the first alone", rows)
	}
}

// By hand, on Postgres: a retry after the commit of a draw that filled its
// bound meets its own row's identity and is refused nothing, so the run
// keeps the session it bought, and the pool holds the one row. The agent's
// draw of 30 sessions fills the default pool of 30; the audit's rung 0 draw
// of 3 fills the large card's draw bound of 3.
func TestARetriedDrawThatFilledItsBoundPasses(t *testing.T) {
	key := IdentityKey(EventCardExtended, "run-1", "1", "0s")
	for _, c := range []struct {
		name string
		d    policy.Draw
		draw func(r *Runner, d policy.Draw) error
	}{
		{"the agent's", policy.Draw{Sessions: 30}, func(r *Runner, d policy.Draw) error {
			return r.AgentDraw(context.Background(), "t1", ChatUser, d, key)
		}},
		{"the audit's", policy.Draw{Sessions: 3}, func(r *Runner, d policy.Draw) error {
			return r.AuditDraw(context.Background(), "t1", d, key)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newActRig(t)
			for attempt := range 2 {
				if err := c.draw(g.r, c.d); err != nil {
					t.Fatalf("attempt %d: %v", attempt+1, err)
				}
			}
			if rows := g.rows(t, EventCardExtended); len(rows) != 1 {
				t.Fatalf("card_extended rows = %+v, want the one", rows)
			}
			if drawn, err := g.s.PoolDrawn(context.Background(), "demo-app/demo-app", time.Now()); err != nil || drawn != c.d {
				t.Fatalf("the pool drew %+v, %v; want %+v", drawn, err, c.d)
			}
		})
	}
}

// By hand: a person's change request at the cap that bought agent time
// counts one extra_time intervention, and RecordGrant retried after its
// commit with the same identity writes no second row, so it counts no
// second one.
func TestRecordGrantCountsItsInterventionOnce(t *testing.T) {
	g := newActRig(t)
	m, reader := testMetrics(t)
	g.r.PgSetMetrics(m)
	key := IdentityKey(EventCardExtended, "run-1", "3")
	for range 2 {
		if err := g.r.RecordGrant(context.Background(), "t1", "sebastian", policy.Draw{Sessions: 1, AgentTime: 9 * time.Minute}, key); err != nil {
			t.Fatal(err)
		}
	}
	wantSums(t, sums(t, reader, "factory.human.intervention"), map[string]float64{"kind=extra_time,process=none,track=direct": 1})
}

// An answer on a trip's fresh case before the trip writes its step: the
// case's trip fact marks it a trip's under the gate all the same, so the
// human's extend of one session there raises the card's row, which the run
// reads.
func TestAnExtendOnAFreshTripCaseRaisesTheRow(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	c, _, err := g.s.OpenCase(ctx, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseSessionCap, StateKey: "h2",
		Problem: "Card #12 used its sessions", Facts: map[string]any{"trip": "run-1/7"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: c.ID, By: "sebastian", Rung: 3, Res: oneSession}); err != nil {
		t.Fatal(err)
	}
	if card := g.card(t); card.Usage.RaisedSessions != 1 {
		t.Fatalf("raised sessions = %d, want 1", card.Usage.RaisedSessions)
	}
}

// Two grants of one run at one attempt value, the session cap's and then
// the agent time's after a session that took no number, are two rows, 1
// session and 300 s; a retry of the second writes nothing more. Both are
// a human's grants, which the month's pool does not count.
func TestRecordGrantKeysEachGrant(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	first := TaskUsage{Attempts: 3, ExtraAttempts: 1}
	second := TaskUsage{Attempts: 3, ExtraAttempts: 1, ExtraTime: 5 * time.Minute}
	for _, grant := range []struct {
		d policy.Draw
		u TaskUsage
	}{{policy.Draw{Sessions: 1}, first}, {policy.Draw{AgentTime: 5 * time.Minute}, second}, {policy.Draw{AgentTime: 5 * time.Minute}, second}} {
		if err := g.r.RecordGrant(ctx, "t1", "sebastian", grant.d, GrantKey("run-1", grant.u)); err != nil {
			t.Fatal(err)
		}
	}
	if rows := g.rows(t, EventCardExtended); len(rows) != 2 || rows[0].Detail["sessions"] != 1.0 || rows[1].Detail["agent_time_s"] != 300.0 {
		t.Fatalf("card_extended rows = %+v, want the two grants'", rows)
	}
	if drawn, err := g.s.PoolDrawn(ctx, "demo-app/demo-app", time.Now()); err != nil || !drawn.IsZero() {
		t.Fatalf("the pool drew %+v, %v; want nothing", drawn, err)
	}
}

// The judgment budget's money card is a human card to Act: its close is a
// choice, recorded and resolved with nothing run.
func TestActTakesTheJudgmentBudgetCardsClose(t *testing.T) {
	g := newActRig(t)
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "h1", Kind: "human", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: 13}); err != nil {
		t.Fatal(err)
	}
	q := ChatBudgetQuestion(Task{ID: "t-chat-demo-app-2026-11", BudgetEUR: 10})
	c, _, err := openAtHuman(ctx, g.s, Case{TaskID: "h1", Repository: "demo-app/demo-app", Kind: CaseJudgmentBudget, StateKey: "budget", Problem: q.Ask})
	if err != nil {
		t.Fatal(err)
	}
	out, err := g.r.Act(ctx, ActInput{TaskID: "h1", CaseID: c.ID, By: "sebastian", Rung: 3, Res: Resolution{Action: AnswerClose, Note: "Decided, close"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := caseByID(t, g.s, c.ID); got.Status != CaseResolved || got.Resolution.Action != AnswerClose || len(out.Did) != 0 {
		t.Fatalf("case = %s, %+v, did %+v; want resolved with close and nothing run", got.Status, got.Resolution, out.Did)
	}
}

func (w *caseSignals) Terminate(context.Context, string, string, string) error { return nil }

func (w *caseSignals) Alive(context.Context, string) (bool, error) { return true, nil }
func (w *caseSignals) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionRunning, nil
}
func (w *caseSignals) RunningRuns(context.Context) ([]RunningRun, error) { return nil, nil }

// The close a salvage makes (Finish, as salvage calls it) leaves the card's
// other open case to the heal, which withdraws it with the end as its reason.
func TestSalvageCloseWithdrawsTheCardsOtherCases(t *testing.T) {
	ctx := context.Background()
	g := newActRig(t)
	flag, _, err := openAtHuman(ctx, g.s, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseMonitorFlag, StateKey: "wait_over_bound|run_quiet",
		Problem: "Monitor flag: wait_over_bound"})
	if err != nil {
		t.Fatal(err)
	}
	back := &recordingBackend{forgejoStatus: 204, litellmStatus: 200}
	fjURL, llURL := back.srv(t)
	g.r.PgSetCompletion(newCompletion(g.s, fjURL, llURL))
	g.r.PgSetKube(newFakeKube())
	if err := g.r.Finish(ctx, "t1", "closed", "salvaged into #9"); err != nil {
		t.Fatal(err)
	}
	if got, err := g.s.ReconcileCases(ctx, "demo-app/demo-app"); err != nil || got.Withdrawn != 1 {
		t.Fatalf("ReconcileCases = %+v, %v; want the one other case withdrawn", got, err)
	}
	other := caseByID(t, g.s, g.c.ID)
	if other.Status != CaseWithdrawn || other.Resolution == nil || other.Resolution.Reason != "card ended closed" {
		t.Fatalf("other case %s %+v, want withdrawn with the end as reason", other.Status, other.Resolution)
	}
	if own := caseByID(t, g.s, flag.ID); own.Status != CaseAtHuman {
		t.Fatalf("the salvage's own flag case is %s, want it left to Act's resolution", own.Status)
	}
}
