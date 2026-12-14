package gates_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g1Prices is a price book by alias.
type g1Prices map[string]policy.Price

func (p g1Prices) Price(_ context.Context, alias string) (policy.Price, error) { return p[alias], nil }

// g1Build rebuilds the runner over sup.
func g1Build(r *rig, sup *factoryd.SupervisorModel) {
	r.t.Helper()
	runner, err := factoryd.NewRunner(r.cfg, r.pg, nil, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, sup)
	if err != nil {
		r.t.Fatal(err)
	}
	r.runner = runner
}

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

// g1LedgerRow books one settled model call.
func g1LedgerRow(t *testing.T, r *rig, task, ref string, prompt, body, output int, eur string) {
	t.Helper()
	exec(t, r.pg, `INSERT INTO ledger (task_id, kind, ref, eur, prompt_tokens, body_bytes, output_tokens) VALUES ($1, 'model', $2, $3::numeric, $4, $5, $6)`, task, ref, eur, prompt, body, output)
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
			rv, err := g1Review(r, factoryd.GateResults{})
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

func TestTheEstimateIsTheGatewaysHoldUntilASettledCallCalibratesIt(t *testing.T) {
	for name, calibrate := range map[string]bool{"uncalibrated": false, "calibrated": true} {
		t.Run(name, func(t *testing.T) {
			r := g1Funded(t, 0.15, 1e-6, 0)
			if calibrate { // the settled call calibrates the estimate
				g1LedgerRow(t, r, r.task, "review/big", 1, 100, 1, "0")
			}
			r.gateway.answer(slices.Repeat([]string{g1Approve}, 5)...)
			rv, err := g1Review(r, factoryd.GateResults{})
			if err != nil {
				t.Fatal(err)
			}
			ran := len(r.gateway.asked()) == 4 && rv.Note == ""
			if ran != calibrate {
				t.Fatalf("review = %+v after %d calls, want the calls to run %t", rv, len(r.gateway.asked()), calibrate)
			}
			if !calibrate && !strings.Contains(rv.Note, "and the card has 0.15 EUR free") {
				t.Fatalf("note = %q", rv.Note)
			}
		})
	}
}

func TestAReviewWithoutAReviewModelNamedIsANote(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Edit(r, nil, map[string]string{"README.md": "x\n"}, "d")
	r.card(func(k *kernel.Task) { k.RequiredCapabilities = nil })
	r.gateway.answer("{}")
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rv.Note, "the policy names no review model") || len(r.gateway.asked()) != 0 {
		t.Fatalf("review = %+v, calls %d", rv, len(r.gateway.asked()))
	}
	if c := r.comments(); len(c) != 1 || !strings.HasPrefix(c[0], "The model review (no review model named by the policy) of "+r.head+" is evidence") {
		t.Fatalf("comments = %q", c)
	}
}
