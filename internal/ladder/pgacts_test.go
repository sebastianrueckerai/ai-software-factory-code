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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

var oneSession = cases.Resolution{Action: cases.ActExtend, Args: map[string]any{"sessions": 1}}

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
	if _, err := w.pg.Record(ctx, kernel.Event{Repository: demoRepo, TaskID: "t-other", Kind: kernel.EventCardExtended,
		Actor: kernel.ChatUser, Via: kernel.ViaChat, Detail: map[string]any{"pool": true, "rung": 2, "sessions": pool.Sessions,
			"agent_time_s": pool.AgentTime.Seconds(), "amount_eur": pool.EUR}}); err != nil {
		t.Fatal(err)
	}
	c := w.tripCapCase("t-cap")

	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: kernel.ChatUser, Rung: 2, Res: oneSession})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "escalation pool leaves room for no more") {
		t.Fatalf("rung 2's extend = %v, want the pool's refusal", err)
	}
	if got := w.caseByID(c.ID); got.Status != cases.CaseAtHuman {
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
	if err := w.r.AgentDraw(ctx, "t-run", kernel.ChatUser, grant, "grant-2"); err == nil || !strings.Contains(err.Error(), "pool") {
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
		if e.Kind == kernel.EventCardExtended {
			out = append(out, e.Detail)
		}
	}
	return out
}

// tripCapCase is the session cap's case of a card, as a trip under the
// cases gate leaves it at the human: its trip fact says the answer's room
// raises the card's caps itself.
func (w *world) tripCapCase(taskID string) cases.Case {
	w.t.Helper()
	c, _, err := w.pg.OpenCase(w.t.Context(), cases.Case{TaskID: taskID, Repository: demoRepo, Kind: casekinds.CaseSessionCap,
		StateKey: taskID, Problem: "the card used its sessions", Facts: map[string]any{"trip": true}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pg.AppendCaseStep(w.t.Context(), cases.CaseStep{CaseID: c.ID, Rung: 2,
		Actor: kernel.ChatUser, Outcome: cases.StepHandedUp, Decision: cases.ActClose, Grounds: "the rung ended it"}); err != nil {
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
		Res: cases.Resolution{Action: cases.ActRouteApproval}}); err == nil {
		t.Fatal("the human's route_approval went through, want it refused")
	}
	w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Rung: 3,
		Res: cases.Resolution{Action: cases.ActNote, Note: "keep waiting for the image"}})
	if got := w.caseByID(c.ID); got.Status != cases.CaseAtHuman || got.Resolution != nil || comments() != 0 || len(w.wf.signalled) != 0 {
		t.Fatalf("after a refusal and a note: case %s, %d comments, signals %v; want it open and nothing posted or sent", got.Status, comments(), w.wf.signalled)
	}

	got := w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Via: kernel.ViaConsole, Rung: 3, Res: oneSession})
	if got.Comment == 0 || comments() != 1 {
		t.Fatalf("comment %d, %d on the issue; want factoryd's one comment", got.Comment, comments())
	}
	if want := []string{"t-cap " + stepnames.SignalCaseResolved, "t-cap " + stepnames.SignalAnswerWhole}; !slices.Equal(w.wf.signalled, want) {
		t.Fatalf("the run was told %v, want %v", w.wf.signalled, want)
	}
	rows := w.eventRows(kernel.EventSessionGranted)
	if len(rows) != 1 || rows[0]["action"] != cases.ActExtend || rows[0]["case_id"] != float64(c.ID) || rows[0]["comment"] != float64(got.Comment) {
		t.Fatalf("answer rows = %+v, want one session_granted naming extend, the case and the comment", rows)
	}

	w.wf.signalled = nil
	second := w.humanCase("t-cap", casekinds.CaseAgentEscalate, "Which file?")
	res := w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: second.ID, By: "sebastian", Rung: 3,
		Res:  cases.Resolution{Action: cases.ActContinue, Note: "the one under cmd"},
		Post: func(ctx context.Context) (int64, error) { return 88, nil }})
	if res.Comment != 88 || comments() != 1 {
		t.Fatalf("comment %d, %d on the issue; want the caller's 88 and no second comment", res.Comment, comments())
	}
	if want := []string{"t-cap " + stepnames.SignalCaseResolved, "t-cap " + stepnames.SignalAnswerWhole}; !slices.Equal(w.wf.signalled, want) {
		t.Fatalf("the run was told %v, want %v", w.wf.signalled, want)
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
		{"a class that keeps a human", policy.AutonomyFullAuto, policy.ClassRunner, "risk class runner keeps a human on its merge"},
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
			id, err := w.pg.OpenApproval(t.Context(), kernel.ApprovalRequest{
				Kind: kernel.ApprovalMerge, TaskID: "t-merge", Project: demoRepo, PRNumber: pull.Number, Spec: spec})
			if err != nil {
				t.Fatal(err)
			}
			w.backdateApproval(id)
			if _, err := w.pg.ReconcileCases(t.Context(), demoRepo); err != nil {
				t.Fatal(err)
			}
			c := w.caseByID(mergeID(t, w, id))
			for _, action := range []string{cases.ActApproveMerge, cases.ActDenyMerge} {
				if tc.class == policy.ClassRunner && action == cases.ActDenyMerge {
					continue
				}
				_, err = w.r.Act(t.Context(), factoryd.ActInput{TaskID: "t-merge", CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaFactoryd, Rung: 2,
					Res: cases.Resolution{Action: action}})
				var refused factoryd.ErrActRefused
				if !errors.As(err, &refused) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("rung 2's %s = %v, want a refusal containing %q", action, err, tc.want)
				}
			}
			if got := w.caseByID(c.ID); got.Status != cases.CaseOpen || len(w.steps(c.ID)) != 0 {
				t.Fatalf("case %s with %d steps, want it open and untouched", got.Status, len(w.steps(c.ID)))
			}
		})
	}
}

// On the merge ask of a pull request the factory opened whose class keeps a
// human and whose checks are red, rung 2's one action is the re-run of the
// red checks, as on case 16188, where the project agent judged the red test
// flaky and could only hand it up: a denial would close the factory's pull
// request and end its card with no person's word, and a re-run decides
// nothing. It runs once per head: after a re-run of the head rung 2 has no
// action. The same class on an agent's pull request is no such ask.
func TestRung2RerunsTheRedChecksOfAHumanClassPullRequestTheFactoryOpened(t *testing.T) {
	const factoryOnly = "class forbidden keeps a human on the merge of a pull request the factory opened, so `rerun_checks` on its red checks, once per head, is the factory agent's one action on it"
	for _, tc := range []struct {
		name    string
		factory bool
	}{{"factory pull request", true}, {"agent's pull request", false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			ctx := t.Context()
			atLevel(w, policy.AutonomyFullAuto)
			w.task("t-merge", "in-review", func(c *kernel.Task) { c.Source = "" })
			head := w.fj.Commit(demoRepo, "card", "the card's work", map[string]string{"x.go": "package x\n"})
			pull := w.fj.AddPull(demoRepo, demoRepo, "card", "main", w.fj.BotUser, "the card")
			w.exec(`UPDATE tasks SET pr_number = $1 WHERE id = 't-merge'`, pull.Number)
			w.fj.AddStatus(demoRepo, head, "pr / checks (pull_request)", "failure")
			spec, err := json.Marshal(factoryd.MergeSpec{RiskClass: "forbidden", HeadSHA: head, Factory: tc.factory})
			if err != nil {
				t.Fatal(err)
			}
			// the request's case, as the merge gate asks on the head
			ask := func() cases.Case {
				t.Helper()
				id, err := w.pg.OpenApproval(ctx, kernel.ApprovalRequest{
					Kind: kernel.ApprovalMerge, TaskID: "t-merge", Project: demoRepo, PRNumber: pull.Number, Spec: spec})
				if err != nil {
					t.Fatal(err)
				}
				w.backdateApproval(id)
				if _, err := w.pg.ReconcileCases(ctx, demoRepo); err != nil {
					t.Fatal(err)
				}
				return w.caseByID(mergeID(t, w, id))
			}
			c := ask()
			act := func(action string, work func(context.Context) (int64, error)) error {
				_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-merge", CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaFactoryd, Rung: 2,
					Res: cases.Resolution{Action: action, Args: map[string]any{"action": "reject"}, Note: "flaky"}, Work: work})
				return err
			}
			err = act(cases.ActDenyMerge, nil)
			if got := err != nil && strings.Contains(err.Error(), factoryOnly); got != tc.factory {
				t.Fatalf("rung 2's deny_merge = %v, refused as the factory's human-class ask %v, want %v", err, got, tc.factory)
			}
			if !tc.factory {
				return
			}
			offers := func() []string {
				t.Helper()
				card, _, err := w.pg.Task(ctx, "t-merge")
				if err != nil {
					t.Fatal(err)
				}
				f, err := w.r.FactsAtCase(ctx, card, c)
				if err != nil {
					t.Fatal(err)
				}
				statement := w.r.RungStatement(c, f, "", nil, 2)
				var out []string
				for _, a := range cases.Actions {
					if factoryd.StatementOffers(statement, a.Name) {
						out = append(out, a.Name)
					}
				}
				return out
			}
			if got := offers(); !slices.Equal(got, []string{cases.ActRerunChecks}) {
				t.Fatalf("rung 2 is offered %v, want [rerun_checks]", got)
			}
			ran := 0
			rerun := func(ctx context.Context) (int64, error) {
				ran++
				return 0, factoryd.RerunFactoryChecks(ctx, w.pg, w.wf, "t-merge", pull.Number, kernel.ChatUser)
			}
			if err := act(cases.ActRerunChecks, rerun); err != nil || ran != 1 || !slices.Contains(w.wf.signalled, "t-merge "+stepnames.SignalRerunChecks) {
				t.Fatalf("rung 2's rerun_checks = %v, its work ran %d times, the run was told %v; want one re-run signalled", err, ran, w.wf.signalled)
			}
			line, err := json.Marshal(map[string]any{"step": "checks_rerun", "commit": head, "head": head})
			if err != nil {
				t.Fatal(err)
			}
			if err := w.obj.Put(ctx, "sessions/t-merge/timeline.jsonl", append(line, '\n')); err != nil {
				t.Fatal(err)
			}
			c = ask()
			if got := offers(); len(got) != 0 {
				t.Fatalf("on the head's request after its re-run rung 2 is offered %v, want nothing", got)
			}
			if err := act(cases.ActRerunChecks, rerun); err == nil || !strings.Contains(err.Error(), "the checks on this head were run again once already") || ran != 1 {
				t.Fatalf("rung 2's second rerun_checks = %v, its work ran %d times; want it refused as run once already", err, ran)
			}
		})
	}
}

// flakyFlows fails its first fails sends of a signal.
type flakyFlows struct {
	*fakeFlows
	fails int
}

func (f *flakyFlows) Signal(ctx context.Context, taskID, signal string, sig activityio.TaskSignal) error {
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
	w.act(factoryd.ActInput{TaskID: "t-cap", CaseID: c.ID, By: "sebastian", Via: kernel.ViaConsole, Rung: 3, Res: oneSession})
	if got := w.caseByID(c.ID); got.Status != cases.CaseResolved {
		t.Fatalf("case %s, want resolved though the run was not told", got.Status)
	}
	pending := func() []factoryd.PendingSignal {
		p, err := w.pg.PendingCaseSignals(ctx, time.Now().Add(time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := pending(); len(p) == 0 || p[0].CaseID != c.ID || p[0].Name != stepnames.SignalCaseResolved {
		t.Fatalf("pending %+v, want case %d's case_resolved", p, c.ID)
	}
	w.wf.signalled = nil
	w.exec(`UPDATE case_signals SET pending_since = now() - interval '2 minutes'`)
	in := &intake.Intake{Store: w.pg, Forgejo: w.f, Workflows: flaky, BotUser: w.fj.BotUser}
	intake.HealPass(ctx, w.pg, flaky, in, nil, func(context.Context, string) (bool, error) { return false, nil }, nil)
	if !slices.Contains(w.wf.signalled, "t-cap "+stepnames.SignalCaseResolved) || len(pending()) != 0 {
		t.Fatalf("the run was told %v, pending %+v; want case_resolved sent and nothing pending", w.wf.signalled, pending())
	}
}
