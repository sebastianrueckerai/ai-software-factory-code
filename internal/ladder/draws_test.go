package ladder_test

import (
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func drawAt(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// The pool's draw of a month is the sum of the repository's pool rows in the UTC month;
// a human's grant (rung 3) is no draw, a human's reset restarts the count for its
// repository alone, and a card's own draw is its pool rows of rungs 0 and 1.
func TestThePoolAndTheCardCountTheirOwnDraws(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-p", "running", func(c *factoryd.Task) { c.IssueNumber = 9 })
	w.task("t-o", "running", func(c *factoryd.Task) { c.IssueNumber = 10 })
	row := func(at, repository, task, kind string, detail map[string]any) {
		t.Helper()
		if _, err := w.pg.Record(ctx, factoryd.Event{At: drawAt(t, at), Repository: repository, TaskID: task, Kind: kind,
			Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: detail}); err != nil {
			t.Fatal(err)
		}
	}
	const oct, nov = "2026-10-15T12:00:00Z", "2026-11-10T08:00:00Z"
	row(oct, demoRepo, "t-p", factoryd.EventCardExtended, map[string]any{"sessions": 1, "agent_time_s": 1800, "amount_eur": 0, "pool": true, "rung": 1})
	row(oct, demoRepo, "t-p", factoryd.EventCardFunded, map[string]any{"amount_eur": 2.5, "pool": true, "rung": 0})
	row(oct, demoRepo, "t-p", factoryd.EventCardFunded, map[string]any{"amount_eur": 9, "rung": 0})
	row("2026-09-30T23:59:59Z", demoRepo, "t-p", factoryd.EventCardFunded, map[string]any{"amount_eur": 4, "pool": true, "rung": 1})
	row(oct, "sf/other", "t-o", factoryd.EventCardFunded, map[string]any{"amount_eur": 7, "pool": true, "rung": 0})
	row(nov, demoRepo, "t-p", factoryd.EventCardExtended, map[string]any{"sessions": 5, "agent_time_s": 0, "amount_eur": 100, "pool": true, "rung": 3})
	row(nov, demoRepo, "t-p", factoryd.EventCardExtended, map[string]any{"sessions": 2, "agent_time_s": 60, "amount_eur": 0, "pool": true, "rung": 2})

	if got, err := w.pg.PoolDrawn(ctx, demoRepo, drawAt(t, "2026-10-20T08:00:00Z")); err != nil || got != (policy.Draw{Sessions: 1, AgentTime: 30 * time.Minute, EUR: 2.5}) {
		t.Fatalf("October's pool = %+v, %v; want 1 session, 30m, 2.50 EUR: no unpooled row, no other month, no other repository", got, err)
	}
	if got, err := w.pg.PoolDrawn(ctx, demoRepo, drawAt(t, "2026-11-20T08:00:00Z")); err != nil || got != (policy.Draw{Sessions: 2, AgentTime: time.Minute}) {
		t.Fatalf("November's pool = %+v, %v; want rung 2's draw alone: a human's grant of rung 3 draws nothing", got, err)
	}
	if got, err := w.pg.CardDrawn(ctx, "t-p"); err != nil || got != (policy.Draw{Sessions: 1, AgentTime: 30 * time.Minute, EUR: 2.5 + 4}) {
		t.Fatalf("the card's draws = %+v, %v; want its rung 0 and 1 pool rows of all months", got, err)
	}
	if got, err := w.pg.CardDrawn(ctx, "t-none"); err != nil || !got.IsZero() {
		t.Fatalf("a card with no draw = %+v, %v; want zero", got, err)
	}

	now := time.Now().UTC()
	if _, err := w.pg.Record(ctx, factoryd.Event{At: now.Add(-time.Hour), Repository: demoRepo, TaskID: "t-p", Kind: factoryd.EventCardFunded,
		Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: map[string]any{"amount_eur": 6, "pool": true, "rung": 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.Record(ctx, factoryd.Event{At: now.Add(-time.Hour), Repository: "sf/other", TaskID: "t-o", Kind: factoryd.EventCardFunded,
		Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: map[string]any{"amount_eur": 7, "pool": true, "rung": 1}}); err != nil {
		t.Fatal(err)
	}
	if r, err := w.pg.ResetCap(ctx, policy.CapPool, demoRepo, "sebastian", 0); err != nil || math.Abs(r.BeforeEUR-6) > 1e-9 {
		t.Fatalf("ResetCap = %+v, %v; want a reset of a count of 6 EUR", r, err)
	}
	if got, err := w.pg.PoolDrawn(ctx, demoRepo, now.Add(time.Minute)); err != nil || !got.IsZero() {
		t.Fatalf("the pool right after its reset = %+v, %v; want zero", got, err)
	}
	if got, err := w.pg.PoolDrawn(ctx, "sf/other", now.Add(time.Minute)); err != nil || got.EUR != 7 {
		t.Fatalf("another repository's pool = %+v, %v; want its 7 EUR kept", got, err)
	}
	if _, err := w.pg.ResetCap(ctx, policy.CapPool, "", "sebastian", 0); err == nil {
		t.Fatal("a pool reset without its repository was taken")
	}
}

// A card's ceiling, once raised, bounds every fund: a fund above it is refused naming the
// budget it met, a card's own ceiling wins over the policy's, and a raise moves no money.
// An extend draw raises sessions and time in one write with its row, and a grant leaves
// the gate reserve whole.
func TestACardsCeilingBoundsEveryFundAndAGrantLeavesTheGateReserve(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-f", "running", func(c *factoryd.Task) { c.IssueNumber = 9; c.BudgetEUR = 5 })
	raise := func(id string, eur, policyCeiling float64) error {
		_, err := w.pg.DrawCard(ctx, id, factoryd.CaseDraw{Rung: 3, Raise: eur, PolicyCeiling: policyCeiling,
			Event: factoryd.Event{Repository: demoRepo, Actor: "sebastian", Via: factoryd.ViaConsole, Detail: map[string]any{"pool": true, "rung": 3}}})
		return err
	}
	if err := raise("t-f", 1, 5); err != nil {
		t.Fatal(err)
	}
	card, _, err := w.pg.Task(ctx, "t-f")
	if err != nil || card.CeilingEUR != 6 || card.BudgetEUR != 5 {
		t.Fatalf("the card = ceiling %v, budget %v, %v; want 6 and 5: a raise moves no money", card.CeilingEUR, card.BudgetEUR, err)
	}
	fund := factoryd.Event{Repository: demoRepo, TaskID: "t-f", IssueNumber: 9, Kind: factoryd.EventCardFunded, Actor: "sebastian", Via: factoryd.ViaConsole}
	var capped *factoryd.CardCapError
	if _, _, err := w.pg.FundCard(ctx, "t-f", 2, 0, fund); !errors.As(err, &capped) || capped.Budget != 5 {
		t.Fatalf("a fund of 2 past the ceiling = %v, want a CardCapError at 5", err)
	}
	if from, to, err := w.pg.FundCard(ctx, "t-f", 1, 0, fund); err != nil || from != 5 || to != 6 {
		t.Fatalf("a fund of 1 = (%v, %v, %v), want (5, 6, nil)", from, to, err)
	}
	if err := raise("nope", 1, 5); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a raise of no task = %v, want ErrNotFound", err)
	}
	for _, eur := range []float64{-1, 0.004, math.NaN(), math.Inf(1)} {
		if err := raise("t-f", eur, 5); err == nil || !strings.Contains(err.Error(), "at least 0.01 EUR") {
			t.Fatalf("a raise of %v = %v, want the refusal naming the least raise", eur, err)
		}
	}
	if card, _, _ := w.pg.Task(ctx, "t-f"); card.CeilingEUR != 6 {
		t.Fatalf("the ceiling is %v after the refused raises, want 6", card.CeilingEUR)
	}

	w.task("t-g", "running", func(c *factoryd.Task) { c.IssueNumber = 10; c.BudgetEUR = 2 })
	fund.TaskID, fund.IssueNumber = "t-g", 10
	if _, _, err := w.pg.FundCard(ctx, "t-g", 1.5, 3, fund); !errors.As(err, &capped) || capped.Budget != 2 {
		t.Fatalf("a fund of 1.5 on 2 under the policy's 3 = %v, want a CardCapError at 2", err)
	}
	for _, eur := range []float64{4, 1} {
		if err := raise("t-g", eur, 3); err != nil {
			t.Fatal(err)
		}
	}
	if _, to, err := w.pg.FundCard(ctx, "t-g", 5, 3, fund); err != nil || to != 7 {
		t.Fatalf("a fund of 5 on 2 under its own ceiling of 3 + 4 + 1 = %v, %v; want 7", to, err)
	}

	w.task("t-x", "running", func(c *factoryd.Task) { c.IssueNumber = 11; c.BudgetEUR = 5 })
	w.exec(`UPDATE tasks SET spent_eur = 4.60 WHERE id = 't-x'`)
	reserve := policy.DefaultGateReserveEUR
	check := func(stage string, wantBudget, wantCeiling float64) {
		t.Helper()
		card, _, err := w.pg.Task(ctx, "t-x")
		if err != nil || math.Abs(card.BudgetEUR-wantBudget) > 1e-9 {
			t.Fatalf("%s: budget = %v, %v; want %v", stage, card.BudgetEUR, err, wantBudget)
		}
		req := policy.HoldRequest{TaskID: "t-x", Kind: policy.KindModel, Ref: "small", Session: "s1", ReserveEUR: reserve, DayEUR: 20, MonthEUR: 50, ProjectEUR: math.Inf(1)}
		_, session, err := w.pg.Free(ctx, req)
		if err != nil || math.Abs(session.Task-wantCeiling) > 1e-9 || session.Reserve != reserve {
			t.Fatalf("%s: the session's ceiling = %+v, %v; want %v with the reserve %v", stage, session, err, wantCeiling, reserve)
		}
		req.Session, req.ReserveEUR = "", 0
		_, gates, err := w.pg.Free(ctx, req)
		if err != nil || math.Abs(gates.Task-(wantCeiling+reserve)) > 1e-9 {
			t.Fatalf("%s: the gates' free = %+v, %v; want %v: the reserve stays whole", stage, gates, err, wantCeiling+reserve)
		}
	}
	check("before", 5, 0)
	if _, _, err := w.pg.FundCard(ctx, "t-x", 1, 0, factoryd.Event{Kind: factoryd.EventCardFunded, Repository: demoRepo, Actor: "sebastian", Via: factoryd.ViaConsole}); err != nil {
		t.Fatal(err)
	}
	check("after the fund", 6, 1)

	if _, err := w.pg.DrawCard(ctx, "t-x", factoryd.CaseDraw{Rung: 3, Extend: policy.Draw{Sessions: 1, AgentTime: 20 * time.Minute},
		Event: factoryd.Event{Repository: demoRepo, TaskID: "t-x", IssueNumber: 11, Actor: "sebastian", Via: factoryd.ViaConsole, Detail: map[string]any{"pool": true, "rung": 3}}}); err != nil {
		t.Fatal(err)
	}
	card, _, err = w.pg.Task(ctx, "t-x")
	if err != nil || card.Usage.RaisedSessions != 1 || card.Usage.RaisedTime != 20*time.Minute || card.BudgetEUR != 6 {
		t.Fatalf("the card after an extend = %+v, %v; want 1 session and 20m raised and no money moved", card.Usage, err)
	}
	rows, err := w.pg.TaskEvents(ctx, "t-x", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the rows = %+v, %v; want the extend's one row", rows, err)
	}
	if e := rows[0].Detail; rows[0].Kind != factoryd.EventCardExtended || e["sessions"] != 1.0 || e["agent_time_s"] != 1200.0 || e["amount_eur"] != 0.0 {
		t.Fatalf("the extend's row = %+v, want sessions 1, agent_time_s 1200 and no money", rows[0])
	}
}

// Many writers at one limit cannot overshoot it: the count and the step are one write, so
// a card gets exactly its limit of rung 1 steps across its cases.
func TestRung1StepsStopAtTheLimitUnderRace(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	for round := range 5 {
		id := "race" + string(rune('a'+round))
		w.task(id, "running")
		var cases []factoryd.Case
		for i := range 4 {
			c, _, err := w.pg.OpenCase(ctx, factoryd.Case{TaskID: id, Repository: demoRepo, Kind: factoryd.CaseOther, StateKey: string(rune('a' + i)), Status: factoryd.CaseOpen, Problem: "p"})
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
				_, atLimit, err := w.pg.StartRung1Step(ctx, id, 3, factoryd.CaseStep{CaseID: cases[i%4].ID, Rung: 1, Actor: factoryd.CheckinDecider})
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
