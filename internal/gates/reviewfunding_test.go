package gates_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// g1Prices is a price book by alias.
type g1Prices map[string]policy.Price

func (p g1Prices) Price(_ context.Context, alias string) (policy.Price, error) { return p[alias], nil }

// g1Funded is a rig whose pull request carries the four-part diff (four files of 40 KiB), whose
// card has budget EUR free and whose calls are priced at in and out a token.
func g1Funded(t *testing.T, budget, in, out float64) *rig {
	t.Helper()
	r := newRig(t, g1Classes(0))
	g1Edit(r, nil, map[string]string{"README.md": "x\n"}, g1FourParts)
	r.card(func(k *kernel.Task) { k.BudgetEUR = budget })
	r.cfg.Prices = g1Prices{policy.Big: {In: in, Out: out}}
	r.build()
	return r
}

func TestAReviewTheCardCannotPayForIsNotStartedAndAFundedOneRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		budget float64
		calls  int
		note   string
	}{
		"0.30 EUR": {0.30, 0, "model review not run: its 4 calls would cost about 0.36 EUR, and the card has 0.30 EUR free. " +
			"Read the diff, then Approve the merge or Deny it (Close on a pull request factoryd opened)."},
		"0.40 EUR": {0.40, 4, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := g1Funded(t, tc.budget, 1e-9, 1e-5)
			r.gateway.answer(slices.Repeat([]string{g1Approve}, max(tc.calls, 1))...)
			rv, err := g1Review(r, gateresults.GateResults{})
			if err != nil {
				t.Fatal(err)
			}
			if rv.Note != tc.note || len(r.gateway.asked()) != tc.calls {
				t.Fatalf("review = %+v after %d calls, want the note %q after %d", rv, len(r.gateway.asked()), tc.note, tc.calls)
			}
			if tc.note != "" && (len(r.comments()) != 1 || !strings.Contains(r.comments()[0], tc.note)) {
				t.Fatalf("comments = %q", r.comments())
			}
		})
	}
}
