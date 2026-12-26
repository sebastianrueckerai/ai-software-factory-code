package factoryd

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

type answeredStore struct {
	Store
	answered time.Time
}

func (s answeredStore) ModelAnsweredSince(_ context.Context, _ string, since time.Time) (time.Time, error) {
	if s.answered.After(since) {
		return s.answered, nil
	}
	return time.Time{}, nil
}

// unpriced is a price table that has no model for the alias.
type unpriced struct{}

func (unpriced) Price(_ context.Context, alias string) (policy.Price, error) {
	return policy.Price{}, fmt.Errorf("LiteLLM has no model %q", alias)
}

type taskStore struct{ Store }

func (taskStore) Task(_ context.Context, id string) (kernel.Task, bool, error) {
	return kernel.Task{ID: id}, true, nil
}

func refusedStep(start, end time.Time) cases.CaseStep {
	return cases.CaseStep{Rung: 2, StartedAt: start, EndedAt: &end, Found: markProviderRefused + ": connection refused"}
}

// Two refusals of rung 2 are no judgment: the case is missed, and rung 2 has
// worked it only while no call on big answered after the newest refusal.
func TestTwoRefusedRungTwoStepsAreNoJudgment(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	steps := []cases.CaseStep{
		{Rung: 0, Found: "climbed"},
		refusedStep(t0, t0.Add(1*time.Minute)),
		refusedStep(t0.Add(2*time.Minute), t0.Add(3*time.Minute)),
	}
	if !rungTwoMissed(steps) {
		t.Fatal("rungTwoMissed is false for two provider refusals of rung 2")
	}
	for _, tc := range []struct {
		name     string
		answered time.Time
		worked   bool
	}{
		{"answered after the newest refusal", t0.Add(4 * time.Minute), false},
		{"answered only between the two", t0.Add(90 * time.Second), true},
	} {
		r := &ladder{runnerBase: &runnerBase{store: answeredStore{answered: tc.answered}}}
		worked, err := r.rungTwoWorked(t.Context(), steps)
		if err != nil || worked != tc.worked {
			t.Errorf("%s: rungTwoWorked = %v, %v; want %v", tc.name, worked, err, tc.worked)
		}
	}
	judged := append(steps[:2:2], cases.CaseStep{Rung: 2, Found: "the diff is fine", Outcome: cases.StepHandedUp})
	if rungTwoMissed(judged) {
		t.Fatal("rungTwoMissed is true with a rung 2 step that judged")
	}
}

func fundingOn(prices Pricer) *flow {
	return &flow{runnerBase: &runnerBase{
		store: taskStore{},
		cfg:   RunnerConfig{Prices: prices, Policy: func() policy.Version { return policy.Version{} }},
	}}
}

// A price table that cannot be read is an error the activity retries, no
// refusal that stops the card; a model the table has no price for is the
// refusal.
func TestFundingSeparatesAnUnreadableTableFromAnUnpricedModel(t *testing.T) {
	f, err := fundingOn(&policy.PriceBook{BaseURL: "http://127.0.0.1:1"}).Funding(t.Context(), "t-1", "big")
	if err == nil || f.Unread || f.Why != "" {
		t.Errorf("an unreadable table: Funding = %+v, %v; want an error and no refusal", f, err)
	}
	f, err = fundingOn(unpriced{}).Funding(t.Context(), "t-1", "big")
	if err != nil || !f.Unread || f.Why != `the attempt's floor on big cannot be read: LiteLLM has no model "big"` {
		t.Errorf("an unpriced model: Funding = %+v, %v; want the unread refusal", f, err)
	}
}
