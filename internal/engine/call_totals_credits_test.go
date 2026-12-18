package engine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type creditRates struct {
	rate policy.CreditRate
	err  error
}

func (c creditRates) CreditRateOf(context.Context, string) (policy.CreditRate, bool, error) {
	return c.rate, c.err == nil, c.err
}

// One call of 20,000 prompt tokens, 10,000 of them cached, and 5,000 output tokens at the rates 4.6, 1.1 and 16 is
// (10,000 × 4.6 + 10,000 × 1.1 + 5,000 × 16) / 10,000 = 13.7 credits. When the rates cannot be read, the totals
// still hold the tokens and the cost, with no credits.
func TestCallTotalsKeepTokensAndCostWhenTheCreditRatesCannotBeRead(t *testing.T) {
	s, ctx := factorydtest.Store(t, "engine-credits"), context.Background()
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO audit (ts, task_id, decision, reason, deployment, prompt_tokens, cached_tokens, output_tokens, call_cost_eur)
		VALUES (now(), 't-credits', 'allowed', 'x', 'acme/model-large', 20000, 10000, 5000, 0.25)`); err != nil {
		t.Fatal(err)
	}
	s.CreditRates = creditRates{rate: policy.CreditRate{Input: 4.6, Cached: 1.1, Output: 16}}
	got, err := s.CallTotals(ctx, []string{"t-credits"})
	if want := (policy.CallTotals{Prompt: 20000, Cached: 10000, Output: 5000, ModeledEUR: 0.25, Credits: 13.7}); err != nil || got["t-credits"] != want {
		t.Fatalf("with rates: %+v, %v, want %+v", got["t-credits"], err, want)
	}
	s.CreditRates = creditRates{err: errors.New("the gateway gave no answer")}
	got, err = s.CallTotals(ctx, []string{"t-credits"})
	if want := (policy.CallTotals{Prompt: 20000, Cached: 10000, Output: 5000, ModeledEUR: 0.25}); err != nil || got["t-credits"] != want {
		t.Fatalf("without readable rates: %+v, %v, want %+v and no error", got["t-credits"], err, want)
	}
}
