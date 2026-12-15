package ladder_test

import (
	"errors"
	"math"
	"strings"

	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A card's ceiling, once raised, bounds every fund: a fund above it is refused naming the
// budget it met, a card's own ceiling wins over the policy's, and a raise moves no money.
// An extend draw raises sessions and time in one write with its row, and a grant leaves
// the gate reserve whole.
func TestACardsCeilingBoundsEveryFundAndAGrantLeavesTheGateReserve(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-f", "running", func(c *kernel.Task) { c.IssueNumber = 9; c.BudgetEUR = 5 })
	raise := func(id string, eur, policyCeiling float64) error {
		_, err := w.pg.DrawCard(ctx, id, factoryd.CaseDraw{Rung: 3, Raise: eur, PolicyCeiling: policyCeiling,
			Event: kernel.Event{Repository: demoRepo, Actor: "sebastian", Via: kernel.ViaConsole, Detail: map[string]any{"pool": true, "rung": 3}}})
		return err
	}
	if err := raise("t-f", 1, 5); err != nil {
		t.Fatal(err)
	}
	card, _, err := w.pg.Task(ctx, "t-f")
	if err != nil || card.CeilingEUR != 6 || card.BudgetEUR != 5 {
		t.Fatalf("the card = ceiling %v, budget %v, %v; want 6 and 5: a raise moves no money", card.CeilingEUR, card.BudgetEUR, err)
	}
	fund := kernel.Event{Repository: demoRepo, TaskID: "t-f", IssueNumber: 9, Kind: kernel.EventCardFunded, Actor: "sebastian", Via: kernel.ViaConsole}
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

	w.task("t-g", "running", func(c *kernel.Task) { c.IssueNumber = 10; c.BudgetEUR = 2 })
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

	w.task("t-x", "running", func(c *kernel.Task) { c.IssueNumber = 11; c.BudgetEUR = 5 })
	w.exec(`UPDATE tasks SET spent_eur = 4.60 WHERE id = 't-x'`)
	reserve := policy.DefaultGateReserveEUR
	check := func(stage string, wantBudget, wantCeiling float64) {
		t.Helper()
		card, _, err := w.pg.Task(ctx, "t-x")
		if err != nil || math.Abs(card.BudgetEUR-wantBudget) > 1e-9 {
			t.Fatalf("%s: budget = %v, %v; want %v", stage, card.BudgetEUR, err, wantBudget)
		}
		req := policy.HoldRequest{TaskID: "t-x", Kind: policy.KindModel, Ref: "small", Session: "s1", ReserveEUR: reserve, DayEUR: 20, MonthEUR: 50, ProjectEUR: math.Inf(1)}
		_, session, err := w.pg.Free(ctx, req, time.Now())
		if err != nil || math.Abs(session.Task-wantCeiling) > 1e-9 || session.Reserve != reserve {
			t.Fatalf("%s: the session's ceiling = %+v, %v; want %v with the reserve %v", stage, session, err, wantCeiling, reserve)
		}
		req.Session, req.ReserveEUR = "", 0
		_, gates, err := w.pg.Free(ctx, req, time.Now())
		if err != nil || math.Abs(gates.Task-(wantCeiling+reserve)) > 1e-9 {
			t.Fatalf("%s: the gates' free = %+v, %v; want %v: the reserve stays whole", stage, gates, err, wantCeiling+reserve)
		}
	}
	check("before", 5, 0)
	if _, _, err := w.pg.FundCard(ctx, "t-x", 1, 0, kernel.Event{Kind: kernel.EventCardFunded, Repository: demoRepo, Actor: "sebastian", Via: kernel.ViaConsole}); err != nil {
		t.Fatal(err)
	}
	check("after the fund", 6, 1)

	if _, err := w.pg.DrawCard(ctx, "t-x", factoryd.CaseDraw{Rung: 3, Extend: policy.Draw{Sessions: 1, AgentTime: 20 * time.Minute},
		Event: kernel.Event{Repository: demoRepo, TaskID: "t-x", IssueNumber: 11, Actor: "sebastian", Via: kernel.ViaConsole, Detail: map[string]any{"pool": true, "rung": 3}}}); err != nil {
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
	if e := rows[0].Detail; rows[0].Kind != kernel.EventCardExtended || e["sessions"] != 1.0 || e["agent_time_s"] != 1200.0 || e["amount_eur"] != 0.0 {
		t.Fatalf("the extend's row = %+v, want sessions 1, agent_time_s 1200 and no money", rows[0])
	}
}
