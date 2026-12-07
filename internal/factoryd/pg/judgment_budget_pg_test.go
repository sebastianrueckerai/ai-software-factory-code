package pg

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// askOf and infoOf are the question the face asked on case id.
func (g rungRig) askOf(t *testing.T, id int64) string { return g.askedOf(t, id, "ask") }

// A chat task with 0.00 of 10.00 EUR left (the default budget): a session
// cap that rung 0 does not resolve goes to the human on card t1 and on
// card t2, no conversation runs, the agent's view leads with the mark and
// no problem line or ask carries it, and the project has one chat_budget
// card and one judgment_budget case.
func TestSpentJudgmentBudgetFacesTheHumanUnjudged(t *testing.T) {
	g := newRungRig(t, "success")
	g.r.PgSetStore(projectStore{g.s})
	g.r.PgSetPrices(nil)
	cardForge, _ := newAlertForgejo(t)
	g.r.ChatBudget = &ChatBudgetCards{Store: projectStore{g.s}, Forgejo: cardForge, Timeline: g.r.PgTimeline()}
	ctx := context.Background()
	chat := g.spendChat(t)
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE tasks SET status = 'running' WHERE id = $1`, chat.ID); err != nil {
		t.Fatal(err)
	}
	if err := g.s.CreateTask(ctx, Task{ID: "t2", Kind: "agent", Status: "running", Objective: "y", Repository: "demo-app/demo-app",
		Track: policy.TrackDirect, Size: "medium", BudgetEUR: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE tasks SET required_capabilities = '["coder"]'::jsonb, size = 'medium' WHERE id = 't2'`); err != nil {
		t.Fatal(err)
	}
	a := g.trip(t, tripCapStop)
	b, err := g.r.OpenTrip(ctx, TripInput{TaskID: "t2", Reason: tripCap, Kind: CaseSessionCap}, tripAttempt{N: 1})
	if err != nil {
		t.Fatal(err)
	}
	g.settle()
	if g.chat.calls != 0 {
		t.Fatalf("%d conversations, want none", g.chat.calls)
	}
	for _, out := range []TripOutcome{a, b} {
		c := caseByID(t, g.s, out.CaseID)
		if out.Rung != 3 || c.Status != CaseAtHuman || strings.Contains(c.Problem, "not judged") {
			t.Errorf("outcome %+v, case %d %s %q; want at the human with no mark in the problem", out, c.ID, c.Status, c.Problem)
		}
		if out.CaseID == a.CaseID {
			if q, ask := g.askedOf(t, c.ID, "question"), g.askOf(t, c.ID); strings.Contains(q, "not judged") || strings.Contains(ask, "not judged") || ask != c.Problem {
				t.Errorf("the question %q and the ask %q of case %d, want the case's problem %q with no mark", q, ask, c.ID, c.Problem)
			}
			if info := g.infoOf(t, c.ID); !strings.Contains(info, noJudgmentLine+" The project's judgment budget has 0.00 of 10.00 EUR left this month.") || strings.Contains(info, "The check-in found") || strings.Contains(info, "t-chat") {
				t.Errorf("the info of case %d = %q, want it led by the factory", c.ID, info)
			}
		}
		steps := g.steps(t, c.ID)
		want := fmt.Sprintf("not judged, judgment budget spent: the chat task %s has 0.00 of 10.00 EUR left", chat.ID)
		if !slices.ContainsFunc(steps, func(s CaseStep) bool {
			return s.Rung == 0 && s.Actor == FactoryDecider && s.Found == want && s.Outcome == StepHandedUp
		}) {
			t.Errorf("steps %+v, want rung 0 by the factory finding %q", steps, want)
		}
	}
	var cards, cases int
	if err := g.s.PgDB().QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE source = $1 AND parent_task = $2`, SourceChatBudget, chat.ID).Scan(&cards); err != nil {
		t.Fatal(err)
	}
	if err := g.s.PgDB().QueryRowContext(ctx, `SELECT count(*) FROM cases WHERE kind = 'judgment_budget'`).Scan(&cases); err != nil {
		t.Fatal(err)
	}
	if cards != 1 || cases != 1 {
		t.Fatalf("%d chat_budget cards and %d judgment_budget cases, want one of each", cards, cases)
	}
}

// Six rung 1 steps on the card's cases and no rung1_runs key: the next trip
// runs no rung 1 conversation, and the count does not bound rung 2: the case
// goes to rung 2 with rung 0's step naming the count, no comment, one
// case_climbed row; the face follows rung 2's bound.
func TestRung1PerCardCountSendsTheCaseToRung2(t *testing.T) {
	g := newRungRig(t, "success")
	ctx := context.Background()
	for i := range 2 {
		c, _, err := openAtHuman(ctx, g.s, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseOther, StateKey: fmt.Sprint("k", i), Problem: "old"})
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			now := time.Now()
			if _, err := g.s.AppendCaseStep(ctx, CaseStep{CaseID: c.ID, Rung: 1, Actor: CheckinDecider, Outcome: StepHandedUp, EndedAt: &now}); err != nil {
				t.Fatal(err)
			}
		}
	}
	out := g.trip(t, tripCapStop)
	g.settle()
	if out.Rung != 2 || g.chat.calls != 0 || len(g.forge.comments) != 0 || len(g.rows(t, EventCaseClimbed)) != 1 {
		t.Fatalf("outcome %+v, %d conversations, %d comments; want rung 2 and no conversation of rung 1", out, g.chat.calls, len(g.forge.comments))
	}
	if !slices.ContainsFunc(g.steps(t, out.CaseID), func(s CaseStep) bool {
		return s.Rung == 0 && s.Found == "rung 1 reached its per-card count of 6 on this card"
	}) || len(g.stepsOfRung(t, out.CaseID, 2)) != 1 {
		t.Fatalf("steps %+v, want rung 0's step naming the count and rung 2's", g.steps(t, out.CaseID))
	}
	g.afterRung2(t, out.CaseID)
	if c := caseByID(t, g.s, out.CaseID); c.Status != CaseAtHuman || len(g.forge.comments) != 1 {
		t.Fatalf("case %s, %d comments; want the face after rung 2's bound", c.Status, len(g.forge.comments))
	}
}

// With rung1_runs 7 the same six steps leave room: the seventh runs.
func TestRung1PerCardCountFollowsPolicy(t *testing.T) {
	g := newRungRig(t, "success")
	v := g.r.PgCfg().Policy()
	v.Document.Escalation.Rung1Runs = 7
	g.r.PgSetPolicy(func() policy.Version { return v })
	ctx := context.Background()
	c, _, err := openAtHuman(ctx, g.s, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseOther, StateKey: "k", Problem: "old"})
	if err != nil {
		t.Fatal(err)
	}
	for range 6 {
		now := time.Now()
		if _, err := g.s.AppendCaseStep(ctx, CaseStep{CaseID: c.ID, Rung: 1, Actor: CheckinDecider, Outcome: StepHandedUp, EndedAt: &now}); err != nil {
			t.Fatal(err)
		}
	}
	g.chat.answers = []CheckinResponse{g.handUp(t)}
	out := g.trip(t, tripCapStop)
	g.settle()
	if g.chat.calls != 1 || out.Rung != 1 {
		t.Fatalf("outcome %+v, %d conversations; want the seventh to run", out, g.chat.calls)
	}
}

// The chat task's left money below the cheapest call on the check-in
// alias is spent: with big at 1.5e-5 EUR per output token and the minimum
// call of 1024 tokens a call needs 0.01536 EUR. 0.01 left is spent, 0.02
// left is not.
func TestJudgmentBudgetSpentBelowOneCall(t *testing.T) {
	for left, spent := range map[float64]bool{0.01: true, 0.02: false} {
		g := newRungRig(t, "success")
		g.chat.answers = []CheckinResponse{g.handUp(t)}
		chat := g.spendChat(t)
		if _, err := g.s.PgDB().ExecContext(context.Background(), `UPDATE tasks SET spent_eur = budget_eur - $2 WHERE id = $1`, chat.ID, left); err != nil {
			t.Fatal(err)
		}
		out := g.trip(t, tripCapStop)
		g.settle()
		if got := out.Rung == 3 && g.chat.calls == 0; got != spent {
			t.Errorf("left %v: outcome %+v, %d conversations; spent = %v want %v", left, out, g.chat.calls, got, spent)
		}
	}
}

// A month cap of 0.01 EUR leaves no room for one call of the factory agent,
// whose cheapest call on big costs about 0.015 EUR: a month cap case on
// card t1 goes to the human at once, marked not judged by rung 0's step
// that names the cap's refusal, with no rung 1 or rung 2 step, no
// conversation and no stop of the chat's own budget. With 10 EUR of the
// month free, rung 2 takes the case.
func TestRungsSkipACaseWhileTheMonthCapRefusesTheirCall(t *testing.T) {
	for _, monthEUR := range []float64{0.01, 10} {
		g, _, _ := rungTwoRig(t, policy.JudgmentAlways)
		v := g.r.PgCfg().Policy()
		v.Document.Budget.MonthEUR = monthEUR
		g.r.PgSetPolicy(func() policy.Version { return v })
		out := g.trip(t, Stop{Reason: monthCapReached + " for 2026-11", Kind: CaseMonthCap})
		g.settle()
		c := caseByID(t, g.s, out.CaseID)
		two := g.stepsOfRung(t, c.ID, 2)
		if monthEUR == 10 {
			if out.Rung != 2 || len(two) != 1 {
				t.Fatalf("10 EUR free: outcome %+v, rung 2 steps %+v; want rung 2 at work", out, two)
			}
			continue
		}
		if out.Rung != 3 || c.Status != CaseAtHuman || len(two) != 0 || len(g.stepsOfRung(t, c.ID, 1)) != 0 || g.chat.calls != 0 {
			t.Fatalf("0.01 EUR: outcome %+v, case %s, rung 2 steps %+v, %d conversations; want the human asked at once", out, c.Status, two, g.chat.calls)
		}
		const mark = "not judged: a cap refuses the rungs' calls: "
		if !slices.ContainsFunc(g.steps(t, c.ID), func(s CaseStep) bool { return s.Rung == 0 && strings.HasPrefix(s.Found, mark) }) {
			t.Fatalf("steps %+v; want rung 0's step found %q…", g.steps(t, c.ID), mark)
		}
		if info := g.infoOf(t, c.ID); !strings.Contains(info, "The factory agent did not judge it: the month cap refuses its model calls too.") {
			t.Fatalf("the info = %q, want the factory agent's line", info)
		}
		var stops int
		if err := g.s.PgDB().QueryRowContext(context.Background(), `SELECT count(*) FROM events WHERE kind = $1`, EventChatBudgetSpent).Scan(&stops); err != nil || stops != 0 {
			t.Fatalf("%d chat_budget_spent rows (%v), want none", stops, err)
		}
	}
}

// A case rung 1 judged already, climbing at a spent budget, is not marked
// unjudged: its problem stays as it was, the face keeps rung 1's
// recommendation and adds the line that the factory agent did not judge it,
// and the one money case is filed.
func TestJudgedCaseIsNotMarkedUnjudged(t *testing.T) {
	g := newRungRig(t, "success")
	g.r.PgSetPrices(nil)
	g.r.PgSetStore(projectStore{g.s})
	cardForge, _ := newAlertForgejo(t)
	g.r.ChatBudget = &ChatBudgetCards{Store: projectStore{g.s}, Forgejo: cardForge, Timeline: g.r.PgTimeline()}
	ctx := context.Background()
	chat := g.spendChat(t)
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE tasks SET status = 'running' WHERE id = $1`, chat.ID); err != nil {
		t.Fatal(err)
	}
	c, _, err := g.s.OpenCase(ctx, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseOther, StateKey: "k", Status: CaseOpen, Problem: "stuck"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := g.s.AppendCaseStep(ctx, CaseStep{CaseID: c.ID, Rung: 1, Actor: CheckinDecider, Outcome: StepHandedUp, Found: "the stop reads as gate_stop", Decision: "close", Grounds: "done on main", EndedAt: &now}); err != nil {
		t.Fatal(err)
	}
	task, _, err := g.r.PgTask(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Climb(ctx, task, c, CaseFacts{}, 1, "the stop reads as gate_stop"); err != nil {
		t.Fatal(err)
	}
	if got := caseByID(t, g.s, c.ID); got.Problem != "stuck" || got.Status != CaseAtHuman {
		t.Fatalf("case %s %q, want at the human, unmarked", got.Status, got.Problem)
	}
	var rec, by, info, ask string
	for _, e := range g.asks(t) {
		rec, _ = e.Detail["recommendation"].(string)
		by, _ = e.Detail["recommended_by"].(string)
		info, _ = e.Detail["info"].(string)
		ask, _ = e.Detail["ask"].(string)
	}
	var money int
	if err := g.s.PgDB().QueryRowContext(ctx, `SELECT count(*) FROM cases WHERE kind = 'judgment_budget'`).Scan(&money); err != nil {
		t.Fatal(err)
	}
	for _, st := range g.steps(t, c.ID) {
		if st.Rung == 0 && (strings.Contains(st.Found, "not judged") || !strings.HasPrefix(st.Found, noJudgmentLine)) && strings.Contains(st.Found, "chat task") {
			t.Fatalf("rung 0's step reads %q, want the missing rung worded, no \"not judged\"", st.Found)
		}
	}
	if rec != "done on main" || by != "the check-in" || !strings.Contains(info, "The check-in found:\n\n> the stop reads as gate_stop") ||
		!strings.Contains(info, "The factory agent did not judge it: the judgment budget is spent.") || strings.Contains(ask, "not judged") || money != 1 || g.chat.calls != 0 {
		t.Fatalf("recommendation %q, info %q, ask %q, %d money cases, %d conversations; want rung 1's judgment with the missing line and one money case", rec, info, ask, money, g.chat.calls)
	}
}

// Many writers at one limit: the count and the step are one write, so a
// card gets exactly limit steps of rung 1 across its cases. The writers
// wait at a barrier so they all reach the count together; 20 cards run
// the race.
func TestRung1StepsStopAtTheLimitUnderRace(t *testing.T) {
	g := newRungRig(t, "success")
	ctx := context.Background()
	for round := range 20 {
		id := fmt.Sprint("race", round)
		if err := g.s.CreateTask(ctx, Task{ID: id, Kind: "agent", Status: "running", Objective: "x", Repository: "demo-app/demo-app", Track: policy.TrackDirect, Size: "medium", BudgetEUR: 3}); err != nil {
			t.Fatal(err)
		}
		var cases []Case
		for i := range 4 {
			c, _, err := g.s.OpenCase(ctx, Case{TaskID: id, Repository: "demo-app/demo-app", Kind: CaseOther, StateKey: fmt.Sprint("k", i), Status: CaseOpen, Problem: "p"})
			if err != nil {
				t.Fatal(err)
			}
			cases = append(cases, c)
		}
		var ready, done sync.WaitGroup
		start := make(chan struct{})
		var started atomic.Int32
		for i := range 12 {
			ready.Add(1)
			done.Add(1)
			go func() {
				defer done.Done()
				ready.Done()
				<-start
				_, atLimit, err := g.s.StartRung1Step(ctx, id, 3, CaseStep{CaseID: cases[i%4].ID, Rung: 1, Actor: CheckinDecider})
				if err != nil {
					t.Error(err)
				}
				if !atLimit {
					started.Add(1)
				}
			}()
		}
		ready.Wait()
		close(start)
		done.Wait()
		if started.Load() != 3 {
			t.Fatalf("card %s: %d steps written, want 3", id, started.Load())
		}
	}
}

// A card the filing of the money case fails for still faces its human; the
// failure is retried by the card loop from the recorded stop, and a second
// pass of the case adds no second step of rung 0.
func TestFailedMoneyCardDoesNotHoldTheFace(t *testing.T) {
	g := newRungRig(t, "success")
	g.r.PgSetPrices(nil)
	g.r.PgSetStore(projectStore{g.s})
	ctx := context.Background()
	dead := &Forgejo{BaseURL: "http://127.0.0.1:1", BotUser: "factory-agent", BotPassword: "pw"}
	g.r.ChatBudget = &ChatBudgetCards{Store: projectStore{g.s}, Forgejo: dead, Timeline: g.r.PgTimeline()}
	chat := g.spendChat(t)
	out := g.trip(t, tripCapStop)
	if out.Rung != 3 || out.Comment == 0 {
		t.Fatalf("outcome %+v, want the face", out)
	}
	task, _, _ := g.r.PgTask(ctx, "t1")
	c := caseByID(t, g.s, out.CaseID)
	for range 2 {
		if _, err := g.r.PgSpentJudgment(ctx, task, c); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, s := range g.steps(t, c.ID) {
		if s.Rung == 0 && strings.HasPrefix(s.Found, markJudgmentSpent) {
			n++
		}
	}
	stops, _ := g.s.TaskEventsOfKind(ctx, chat.ID, EventChatBudgetSpent, 5)
	if n != 1 || len(stops) != 1 {
		t.Fatalf("%d spent steps and %d stops, want one of each", n, len(stops))
	}
	cardForge, _ := newAlertForgejo(t)
	cards := &ChatBudgetCards{Store: projectStore{g.s}, Forgejo: cardForge, Timeline: g.r.PgTimeline()}
	if err := cards.Check(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var made int
	if err := g.s.PgDB().QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE source = $1 AND parent_task = $2`, SourceChatBudget, chat.ID).Scan(&made); err != nil || made != 1 {
		t.Fatalf("%d money cards after the loop, %v; want 1", made, err)
	}
}

// The stop a failed filing records holds the suggestion the console
// computes for the same chat task: 7 EUR over the last 7 days on the 20th,
// 11 days left is 7/7*11 = 11.
func TestFailedMoneyCardRecordsTheConsolesSuggestion(t *testing.T) {
	g := newRungRig(t, "success")
	g.r.PgSetPrices(nil)
	g.r.PgSetStore(projectStore{g.s})
	ctx := context.Background()
	now := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	g.r.PgSetNow(func() time.Time { return now })
	dead := &Forgejo{BaseURL: "http://127.0.0.1:1", BotUser: "factory-agent", BotPassword: "pw"}
	g.r.ChatBudget = &ChatBudgetCards{Store: projectStore{g.s}, Forgejo: dead, Timeline: g.r.PgTimeline()}
	chat := g.spendChat(t)
	task, _, _ := g.r.PgTask(ctx, "t1")
	g.r.FileJudgmentCard(ctx, task, chat)
	stops, err := g.s.TaskEventsOfKind(ctx, chat.ID, EventChatBudgetSpent, 1)
	if err != nil || len(stops) != 1 {
		t.Fatalf("stops %+v, %v", stops, err)
	}
	spent7, _ := g.s.TaskSpendSince(ctx, chat.ID, now.Add(-7*24*time.Hour))
	if got, want := stops[0].Detail["suggest_eur"], SuggestFund(spent7, now); got != want || want < 1 {
		t.Fatalf("suggest_eur = %v, want %v (at least 1)", got, want)
	}
}

// A repository with no project faces the case unjudged with a step naming
// it, once however often the case climbs.
func TestUnreadJudgmentBudgetFacesTheCase(t *testing.T) {
	g := newRungRig(t, "success")
	ctx := context.Background()
	task, _, _ := g.r.PgTask(ctx, "t1")
	task.Repository = "other/unknown"
	c, _, err := g.s.OpenCase(ctx, Case{TaskID: "t1", Repository: "other/unknown", Kind: CaseOther, StateKey: "u", Status: CaseOpen, Problem: "stuck"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		up, err := g.r.PgSpentJudgment(ctx, task, c)
		if err != nil || up == nil || !strings.Contains(up.Found, "other/unknown names no project") {
			t.Fatalf("hand-up %+v, %v; want it naming the missing project", up, err)
		}
	}
	n := 0
	for _, s := range g.steps(t, c.ID) {
		if s.Rung == 0 && strings.HasPrefix(s.Found, markJudgmentUnread) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d steps, want 1", n)
	}
}

// A card at its count gets one step of rung 0 for the count however many
// passes the case makes.
func TestCountReachedAddsOneStep(t *testing.T) {
	g := newRungRig(t, "success")
	ctx := context.Background()
	c, _, err := g.s.OpenCase(ctx, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseOther, StateKey: "n", Status: CaseOpen, Problem: "p"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := g.r.CountReached(ctx, c, 6); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(g.steps(t, c.ID)); n != 1 {
		t.Fatalf("%d steps, want 1", n)
	}
}

// A card on a repository with no project trips: no rung runs and the
// face's agent view names the unreadable mark, which the ask does not.
func TestUnreadJudgmentBudgetEndToEnd(t *testing.T) {
	g := newRungRig(t, "success")
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: "t3", Kind: "agent", Status: "running", Objective: "z", Repository: "other/unknown", Track: policy.TrackDirect, Size: "medium", BudgetEUR: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE tasks SET required_capabilities = '["coder"]'::jsonb WHERE id = 't3'`); err != nil {
		t.Fatal(err)
	}
	out, err := g.r.OpenTrip(ctx, TripInput{TaskID: "t3", Reason: tripCap, Kind: CaseSessionCap}, tripAttempt{N: 1})
	if err != nil {
		t.Fatal(err)
	}
	g.settle()
	if out.Rung != 3 || g.chat.calls != 0 {
		t.Fatalf("outcome %+v, %d conversations; want the face and none", out, g.chat.calls)
	}
	asks, err := g.s.TaskEventsOfKind(ctx, "t3", EventQuestionAsked, 1)
	if err != nil || len(asks) != 1 {
		t.Fatalf("asks %+v, %v", asks, err)
	}
	ask, _ := asks[0].Detail["ask"].(string)
	info, _ := asks[0].Detail["info"].(string)
	if strings.Contains(ask, "not judged") || strings.Contains(info, "not judged") || !strings.Contains(info, "The factory agent did not judge it: other/unknown names no project, so the factory cannot read its judgment budget.") {
		t.Fatalf("ask %q, info %q; want the unreadable mark in the agent's view, not in the ask", ask, info)
	}
}

// The unread finding is scrubbed: a repository text carrying URL userinfo
// and a bearer value reaches the step masked.
func TestUnreadJudgmentFindingIsMasked(t *testing.T) {
	g := newRungRig(t, "success")
	ctx := context.Background()
	task, _, _ := g.r.PgTask(ctx, "t1")
	task.Repository = "https://user:pass@host.example/x Authorization: Bearer abc123"
	c, _, err := g.s.OpenCase(ctx, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseOther, StateKey: "m", Status: CaseOpen, Problem: "p"})
	if err != nil {
		t.Fatal(err)
	}
	up, err := g.r.PgSpentJudgment(ctx, task, c)
	if err != nil || up == nil {
		t.Fatalf("hand-up %+v, %v", up, err)
	}
	var found string
	for _, s := range g.steps(t, c.ID) {
		if s.Rung == 0 && strings.HasPrefix(s.Found, markJudgmentUnread) {
			found = s.Found
		}
	}
	for _, bad := range []string{"user:pass", "abc123"} {
		if found == "" || strings.Contains(found, bad) || strings.Contains(up.Found, bad) {
			t.Fatalf("finding %q, hand-up %q: want both masked of %s", found, up.Found, bad)
		}
	}
}
