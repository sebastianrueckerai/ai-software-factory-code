package planning_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Two humans answering one question at once: one answer lands and stays, the other is
// refused as answered, and the stored answer is never overwritten.
func TestTwoBatchesAtOnceNeverOverwriteAnAnswer(t *testing.T) {
	ctx := context.Background()
	for round := range 10 {
		w := newWorld(t)
		questAsking(w)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		start := make(chan struct{})
		for i, by := range []string{"alice", "bob"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = factoryd.AnswerPlanQuestions(ctx, w.pg, &questSignals{}, "t-plan", 1, []factoryd.PlanAnswer{{Idx: 1, Text: "from " + by}}, by)
			}()
		}
		close(start)
		wg.Wait()
		winners := 0
		for _, err := range errs {
			switch {
			case err == nil:
				winners++
			case !errors.Is(err, factoryd.ErrAnswered):
				t.Fatalf("round %d: %v, want ErrAnswered for the loser", round, err)
			}
		}
		qs, err := w.pg.PlanQuestions(ctx, "t-plan", 1)
		if err != nil || winners != 1 || qs[0].Answer != "from "+qs[0].AnsweredBy {
			t.Fatalf("round %d: %d winners, stored %q by %q (%v); want one winner whose answer stands", round, winners, qs[0].Answer, qs[0].AnsweredBy, err)
		}
	}
}
