package ladder_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

var oneSession = factoryd.Resolution{Action: factoryd.ActExtend, Args: map[string]any{"sessions": 1}}

// The human's room of one session on a case at the human resolves it and
// raises the card's caps in one write: the case reads resolved with extend,
// its draw is one pool row of rung 3, and the step names what it raised. A
// second answer finds the case ended and draws nothing.
func TestAnExtendResolvesTheCaseAndRaisesTheCardInOneWrite(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-cap", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 3 })
	c := w.tripCapCase("t-cap")

	got := w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3, Res: oneSession})
	if got.Drawn.Sessions != 1 || got.Case.ID != c.ID {
		t.Fatalf("result = %+v, want the case and one session with its time drawn", got)
	}
	ended := w.caseByID(c.ID)
	if ended.Status != factoryd.CaseResolved || ended.Resolution == nil || ended.Resolution.By != "sebastian" ||
		ended.Resolution.Rung != 3 || ended.Resolution.Action != factoryd.ActExtend {
		t.Fatalf("case = %s, %+v; want resolved by sebastian on rung 3 with extend", ended.Status, ended.Resolution)
	}
	card, _, err := w.pg.Task(ctx, "t-cap")
	if err != nil || card.Usage.RaisedSessions != 1 {
		t.Fatalf("the card raised %+v, %v; want the one session", card.Usage, err)
	}
	rows := w.drawRowsOf("t-cap")
	if len(rows) != 1 || rows[0]["pool"] != true || rows[0]["rung"] != 3.0 || rows[0]["case_id"] != float64(c.ID) {
		t.Fatalf("draw rows = %+v, want one pool draw of rung 3 for the case", rows)
	}
	steps := w.steps(c.ID)
	last := steps[len(steps)-1]
	if last.Rung != 3 || last.Actor != "sebastian" || last.Outcome != factoryd.StepResolved || last.Decision != factoryd.ActExtend ||
		len(last.Did) != 1 || last.Did[0].Action != factoryd.ActExtend || !strings.HasPrefix(last.Did[0].Result, "Added 1 session") {
		t.Fatalf("the step = %+v, want sebastian's resolved extend that names what it added", last)
	}

	_, err = w.r.Act(ctx, factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "ana", Rung: 3, Res: oneSession})
	var over factoryd.ErrCaseEnded
	if !errors.As(err, &over) || !strings.Contains(err.Error(), "was resolved by sebastian with extend") {
		t.Fatalf("a second answer = %v, want the case resolved by sebastian with extend", err)
	}
	card, _, _ = w.pg.Task(ctx, "t-cap")
	if card.Usage.RaisedSessions != 1 || len(w.drawRowsOf("t-cap")) != 1 {
		t.Fatalf("after the second answer: raised %d, %d rows; want 1 and 1", card.Usage.RaisedSessions, len(w.drawRowsOf("t-cap")))
	}
}

// When another card drew the whole pool this month, rung 2's room is refused
// naming the pool, and the case stays at the human. The human's room goes
// through and the pool counts none of it. A grant a run made itself is one
// row per identity: a retry writes nothing, and the project agent's grant
// past the pool is refused with no row.
func TestThePoolBoundsAgentDrawsAndAGrantIsWrittenOnce(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	pool := w.tree.EscalationOf(demoRepo).Pool
	w.task("t-other", "running")
	w.task("t-cap", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 3 })
	if _, err := w.pg.Record(ctx, kernel.Event{Repository: demoRepo, TaskID: "t-other", Kind: factoryd.EventCardExtended,
		Actor: factoryd.ChatUser, Via: factoryd.ViaChat, Detail: map[string]any{"pool": true, "rung": 2, "sessions": pool.Sessions,
			"agent_time_s": pool.AgentTime.Seconds(), "amount_eur": pool.EUR}}); err != nil {
		t.Fatal(err)
	}
	c := w.tripCapCase("t-cap")

	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: factoryd.ChatUser, Rung: 2, Res: oneSession})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "escalation pool leaves room for no more") {
		t.Fatalf("rung 2's extend = %v, want the pool's refusal", err)
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseAtHuman {
		t.Fatalf("after the refusal the case is %s, want at_human", got.Status)
	}
	w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Rung: 3, Res: oneSession})
	if drawn, err := w.pg.PoolDrawn(ctx, demoRepo, time.Now()); err != nil || drawn != pool {
		t.Fatalf("PoolDrawn = %+v, %v; want %+v, the human's session left out", drawn, err, pool)
	}

	w.task("t-run", "running")
	grant := policy.Draw{AgentTime: 10 * time.Minute}
	for range 2 {
		if err := w.r.RecordGrant(ctx, "t-run", "sebastian", grant, "grant-1"); err != nil {
			t.Fatal(err)
		}
	}
	if rows := len(w.drawRowsOf("t-run")); rows != 1 {
		t.Fatalf("a grant recorded twice wrote %d rows, want 1", rows)
	}
	if card, _, _ := w.pg.Task(ctx, "t-run"); card.Usage.RaisedTime != 0 {
		t.Fatalf("a run's own grant raised the card's row by %v, want nothing", card.Usage.RaisedTime)
	}
	if err := w.r.AgentDraw(ctx, "t-run", factoryd.ChatUser, grant, "grant-2"); err == nil || !strings.Contains(err.Error(), "pool") {
		t.Fatalf("the agent's grant past the pool = %v, want the draw refused naming the pool", err)
	}
	if rows := len(w.drawRowsOf("t-run")); rows != 1 {
		t.Fatalf("a refused grant left %d rows, want the one", rows)
	}
}

// drawRowsOf are the pool draws that card id's rows hold.
func (w *world) drawRowsOf(id string) []map[string]any {
	w.t.Helper()
	rows, err := w.pg.TaskEvents(w.t.Context(), id, 100)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range rows {
		if e.Kind == factoryd.EventCardExtended {
			out = append(out, e.Detail)
		}
	}
	return out
}

// tripCapCase is the session cap's case of a card, as a trip under the
// cases gate leaves it at the human: its trip fact says the answer's room
// raises the card's caps itself.
func (w *world) tripCapCase(taskID string) factoryd.Case {
	w.t.Helper()
	c, _, err := w.pg.OpenCase(w.t.Context(), factoryd.Case{TaskID: taskID, Repository: demoRepo, Kind: factoryd.CaseSessionCap,
		StateKey: taskID, Problem: "the card used its sessions", Facts: map[string]any{"trip": true}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pg.AppendCaseStep(w.t.Context(), factoryd.CaseStep{CaseID: c.ID, Rung: 2,
		Actor: factoryd.ChatUser, Outcome: factoryd.StepHandedUp, Decision: factoryd.ActClose, Grounds: "the rung ended it"}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.pg.ToHuman(w.t.Context(), c.ID); err != nil {
		w.t.Fatal(err)
	}
	return w.caseByID(c.ID)
}

// A note records a step and resolves nothing; a refused answer does as
// little. An answer that resolves posts factoryd's comment on the card's
// issue once, tells the run its case resolved and its answer whole, and writes
// one answer row naming the comment. A caller's own comment is the one posted.
func TestAnAnswerPostsOneCommentTellsTheRunAndWritesOneRow(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the card used its sessions", "work")
	w.task("t-cap", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 3; c.IssueNumber = issue.Number })
	c := w.tripCapCase("t-cap")
	comments := func() int { return len(w.fj.Issue(demoRepo, issue.Number).Comments) }

	if _, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActRouteApproval}}); err == nil {
		t.Fatal("the human's route_approval went through, want it refused")
	}
	w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActNote, Note: "keep waiting for the image"}})
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseAtHuman || got.Resolution != nil || comments() != 0 || len(w.wf.signalled) != 0 {
		t.Fatalf("after a refusal and a note: case %s, %d comments, signals %v; want it open and nothing posted or sent", got.Status, comments(), w.wf.signalled)
	}

	got := w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3, Res: oneSession})
	if got.Comment == 0 || comments() != 1 {
		t.Fatalf("comment %d, %d on the issue; want factoryd's one comment", got.Comment, comments())
	}
	if want := []string{"t-cap " + factoryd.SignalCaseResolved, "t-cap " + factoryd.SignalAnswerWhole}; !slices.Equal(w.wf.signalled, want) {
		t.Fatalf("the run was told %v, want %v", w.wf.signalled, want)
	}
	rows := w.eventRows(factoryd.EventSessionGranted)
	if len(rows) != 1 || rows[0]["action"] != factoryd.ActExtend || rows[0]["case_id"] != float64(c.ID) || rows[0]["comment"] != float64(got.Comment) {
		t.Fatalf("answer rows = %+v, want one session_granted naming extend, the case and the comment", rows)
	}

	w.wf.signalled = nil
	second := w.humanCase("t-cap", factoryd.CaseAgentEscalate, "Which file?")
	res := w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: second.ID, By: "sebastian", Rung: 3,
		Res:  factoryd.Resolution{Action: factoryd.ActContinue, Note: "the one under cmd"},
		Post: func(ctx context.Context) (int64, error) { return 88, nil }})
	if res.Comment != 88 || comments() != 1 {
		t.Fatalf("comment %d, %d on the issue; want the caller's 88 and no second comment", res.Comment, comments())
	}
	if want := []string{"t-cap " + factoryd.SignalCaseResolved, "t-cap " + factoryd.SignalAnswerWhole}; !slices.Equal(w.wf.signalled, want) {
		t.Fatalf("the run was told %v, want %v", w.wf.signalled, want)
	}
}

// A room on a card that spent its budget and passes the policy's ceiling
// writes the ceiling raise, then the start, then the money, in the one write
// that resolves the case. The ceiling's row is off the pool and the money's
// row is the pool's; a human's rows stay out of the pool's count.
func TestARoomPastTheCeilingRaisesTheCeilingThenFundsInOneWrite(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-cap", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 3 })
	w.exec(`UPDATE tasks SET attempts = 2, spent_eur = 3 WHERE id = 't-cap'`)
	c := w.tripCapCase("t-cap")
	w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActExtend, Args: map[string]any{"sessions": 2}}})

	card, _, err := w.pg.Task(ctx, "t-cap")
	if err != nil || card.CeilingEUR != 6.4 || card.BudgetEUR != 6.4 || card.Usage.RaisedSessions != 1 {
		t.Fatalf("ceiling %v, budget %v, raised %d, %v; want 6.40, 6.40 and 1", card.CeilingEUR, card.BudgetEUR, card.Usage.RaisedSessions, err)
	}
	funded := w.eventRows(factoryd.EventCardFunded)
	if len(funded) != 2 || funded[0]["ceiling_eur"] != 6.4 || funded[0]["pool"] != nil || funded[0]["case_id"] != float64(c.ID) ||
		funded[1]["amount_eur"] != 3.4 || funded[1]["pool"] != true {
		t.Fatalf("card_funded rows = %+v, want the ceiling of 6.40 off the pool, then a pool row of 3.40 EUR", funded)
	}
	if extended := w.eventRows(factoryd.EventCardExtended); len(extended) != 1 || extended[0]["sessions"] != 1.0 {
		t.Fatalf("card_extended rows = %+v, want the one start", extended)
	}
	if drawn, err := w.pg.PoolDrawn(ctx, demoRepo, time.Now()); err != nil || !drawn.IsZero() {
		t.Fatalf("PoolDrawn = %+v, %v; want nothing, the human's rows left out", drawn, err)
	}
}

// Rung 2 decides no merge below full auto, where the merge rule is human, and
// approves none of a class that keeps a human on its merge, whatever the
// autonomy. The refusal names why and the case stays open, with nothing run.
func TestRung2DecidesNoMergeWhereAHumanKeepsIt(t *testing.T) {
	for _, tc := range []struct {
		name, level, class, want string
	}{
		{"merge rule human", policy.AutonomyAssisted, "normal", "the merge rule is human at `assisted`"},
		{"a migration class", policy.AutonomyFullAuto, "migration", "risk class migration keeps a human on its merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			atLevel(w, tc.level)
			w.task("t-merge", "in-review", func(c *kernel.Task) { c.Source = "" })
			head := w.fj.Commit(demoRepo, "card", "the card's work", map[string]string{"x.go": "package x\n"})
			pull := w.fj.AddPull(demoRepo, demoRepo, "card", "main", w.fj.BotUser, "the card")
			w.exec(`UPDATE tasks SET pr_number = $1 WHERE id = 't-merge'`, pull.Number)
			w.fj.AddStatus(demoRepo, head, "ci/check", "success")
			spec, err := json.Marshal(factoryd.MergeSpec{RiskClass: tc.class, HeadSHA: head})
			if err != nil {
				t.Fatal(err)
			}
			id, err := w.pg.OpenApproval(t.Context(), factoryd.ApprovalRequest{
				Kind: factoryd.ApprovalMerge, TaskID: "t-merge", Project: demoRepo, PRNumber: pull.Number, Spec: spec})
			if err != nil {
				t.Fatal(err)
			}
			w.backdateApproval(id)
			if _, err := w.pg.ReconcileCases(t.Context(), demoRepo); err != nil {
				t.Fatal(err)
			}
			c := w.caseByID(mergeID(t, w, id))
			for _, action := range []string{factoryd.ActApproveMerge, factoryd.ActDenyMerge} {
				if tc.class == "migration" && action == factoryd.ActDenyMerge {
					continue
				}
				_, err = w.r.Act(t.Context(), factoryd.ActInput{TaskID: "t-merge", CaseID: c.ID, By: factoryd.ChatUser, Via: factoryd.ViaFactoryd, Rung: 2,
					Res: factoryd.Resolution{Action: action}})
				var refused factoryd.ErrActRefused
				if !errors.As(err, &refused) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("rung 2's %s = %v, want a refusal containing %q", action, err, tc.want)
				}
			}
			if got := w.caseByID(c.ID); got.Status != factoryd.CaseOpen || len(w.steps(c.ID)) != 0 {
				t.Fatalf("case %s with %d steps, want it open and untouched", got.Status, len(w.steps(c.ID)))
			}
		})
	}
}

// flakyFlows fails its first fails sends of a signal.
type flakyFlows struct {
	*fakeFlows
	fails int
}

func (f *flakyFlows) Signal(ctx context.Context, taskID, signal string, sig factoryd.TaskSignal) error {
	if f.fails > 0 {
		f.fails--
		return errors.New("temporal is down")
	}
	return f.fakeFlows.Signal(ctx, taskID, signal, sig)
}

// An answer whose send to the run failed still resolves its case and leaves
// the signal pending in the store; the heal pass sends it again once it has
// waited, and the run hears it once with nothing left pending.
func TestAnAnswersSignalLostToTheRunIsSentAgainByTheHealPass(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	flaky := &flakyFlows{fakeFlows: w.wf, fails: 1}
	w.cfg.Workflows = flaky
	w.r = w.build(w.pg, w.kube)
	w.task("t-cap", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 3 })
	c := w.tripCapCase("t-cap")
	w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3, Res: oneSession})
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseResolved {
		t.Fatalf("case %s, want resolved though the run was not told", got.Status)
	}
	pending := func() []factoryd.PendingSignal {
		p, err := w.pg.PendingCaseSignals(ctx, time.Now().Add(time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := pending(); len(p) == 0 || p[0].CaseID != c.ID || p[0].Name != factoryd.SignalCaseResolved {
		t.Fatalf("pending %+v, want case %d's case_resolved", p, c.ID)
	}
	w.wf.signalled = nil
	w.exec(`UPDATE case_signals SET pending_since = now() - interval '2 minutes'`)
	in := &factoryd.Intake{Store: w.pg, Forgejo: w.f, Workflows: flaky, BotUser: w.fj.BotUser}
	factoryd.HealPass(ctx, w.pg, flaky, in, nil, func(context.Context, string) (bool, error) { return false, nil }, nil)
	if !slices.Contains(w.wf.signalled, "t-cap "+factoryd.SignalCaseResolved) || len(pending()) != 0 {
		t.Fatalf("the run was told %v, pending %+v; want case_resolved sent and nothing pending", w.wf.signalled, pending())
	}
}

// Two humans answering one live case at once cannot both run: the first holds
// the case from its read to its end, the second finds it resolved and is
// refused, and the card is raised once.
func TestTwoAnswersToOneCaseRunOnce(t *testing.T) {
	w := newWorld(t)
	w.task("t-cap", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 3 })
	c := w.tripCapCase("t-cap")
	errs := make(chan error, 2)
	for _, by := range []string{"sebastian", "ana"} {
		go func() {
			_, err := w.r.Act(w.t.Context(), factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: by, Via: factoryd.ViaConsole, Rung: 3, Res: oneSession})
			errs <- err
		}()
	}
	first, second := <-errs, <-errs
	if (first == nil) == (second == nil) {
		t.Fatalf("the answers ended %v and %v, want exactly one refused", first, second)
	}
	if rows := w.eventRows(factoryd.EventCardExtended); len(rows) != 1 {
		t.Fatalf("%d draw rows, want one", len(rows))
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseResolved {
		t.Fatalf("case %s, want resolved", got.Status)
	}
}

// The run's end of a wait withdraws the case at the human with its reason, and
// the card goes back to review on the board and on its issue. A second end and
// a case that does not exist are no error.
func TestTheEndOfAWaitWithdrawsItsCaseAndReturnsTheCardToReview(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the card used its sessions", "work")
	w.task("t-cap", "waiting-human", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	c := w.tripCapCase("t-cap")
	const why = "the wait ended on its own: the month cap turned"
	if err := w.r.EndCase(ctx, c.ID, why, nil); err != nil {
		t.Fatal(err)
	}
	got := w.caseByID(c.ID)
	if got.Status != factoryd.CaseWithdrawn || got.Resolution == nil || got.Resolution.Reason != why || got.Resolution.By != factoryd.FactoryDecider {
		t.Fatalf("case = %s, %+v; want withdrawn by factoryd for %q", got.Status, got.Resolution, why)
	}
	card, _, err := w.pg.Task(ctx, "t-cap")
	labels := w.fj.Issue(demoRepo, issue.Number).Labels
	if err != nil || card.Status != "in-review" || !slices.Contains(labels, "state/in-review") || slices.Contains(labels, "state/waiting-human") {
		t.Fatalf("card is %s with labels %q (%v), want in-review on both", card.Status, labels, err)
	}
	if err := w.r.EndCase(ctx, c.ID, "again", nil); err != nil {
		t.Fatalf("a second end = %v, want none", err)
	}
	if err := w.r.EndCase(ctx, 0, why, nil); err != nil {
		t.Fatalf("no case = %v, want none", err)
	}
}
