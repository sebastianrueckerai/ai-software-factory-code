package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The raise of a card's budget and its card_funded row are one write, the
// cap holds under parallel raises, and a ledger row that cannot be written
// raises nothing: the human's money is neither spent unrecorded nor over the
// ceiling.
func TestAFundedCardRaisesAndRecordsOrNothing(t *testing.T) {
	ctx := context.Background()
	s := factorydtest.Store(t, "engine")
	if err := s.CreateTask(ctx, kernel.Task{ID: "t-c", BudgetEUR: 2, Status: "waiting-human", Repository: repo, IssueNumber: 7, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	fund := func() kernel.Event {
		return kernel.Event{Repository: repo, TaskID: "t-c", IssueNumber: 7, Kind: kernel.EventCardFunded, Actor: "alice", Via: kernel.ViaChat, Detail: map[string]any{"reason": "go"}}
	}
	from, to, err := s.FundCard(ctx, "t-c", 0.5, 0, fund())
	if err != nil || from != 2 || to != 2.5 {
		t.Fatalf("FundCard = (%v, %v, %v), want (2, 2.5, nil)", from, to, err)
	}
	rows, err := s.TaskEvents(ctx, "t-c", 10)
	if err != nil || len(rows) != 1 || rows[0].Detail["from_eur"] != 2.0 || rows[0].Detail["to_eur"] != 2.5 || rows[0].Detail["amount_eur"] != 0.5 {
		t.Fatalf("rows = %+v, %v; want one card_funded row of 2 to 2.5 by 0.5", rows, err)
	}
	bad := fund()
	bad.Detail = map[string]any{"unmarshalable": make(chan int)}
	if _, _, err := s.FundCard(ctx, "t-c", 1, 0, bad); err == nil {
		t.Fatal("a ledger row that cannot be written was accepted")
	}
	if got, _, _ := s.Task(ctx, "t-c"); got.BudgetEUR != 2.5 {
		t.Fatalf("budget = %v after a failed ledger write, want 2.5", got.BudgetEUR)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var raised, capped int
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := s.FundCard(ctx, "t-c", 1, 5, fund())
			var c *factoryd.CardCapError
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				raised++
			case errors.As(err, &c):
				capped++
			default:
				t.Errorf("FundCard: %v", err)
			}
		}()
	}
	wg.Wait()
	if got, _, _ := s.Task(ctx, "t-c"); raised != 2 || capped != 3 || got.BudgetEUR != 4.5 {
		t.Fatalf("%d raised, %d capped, budget %v; want 2, 3 and 4.5", raised, capped, got.BudgetEUR)
	}
}
