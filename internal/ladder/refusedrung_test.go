package ladder_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

type unpricedBook struct{}

func (unpricedBook) Price(_ context.Context, alias string) (policy.Price, error) {
	return policy.Price{}, fmt.Errorf("LiteLLM has no model %q", alias)
}

// A case at the human whose rung 2 steps are two provider refusals goes to
// rung 2 again once a call on big answered after the newest refusal ended,
// and stays at the human while the only answered call lies between them.
func TestTwoRefusedRungTwoStepsGiveTheCaseToRungTwoAgain(t *testing.T) {
	for _, tc := range []struct {
		name       string
		answeredAt string
		want       int
	}{
		{"answered after the newest refusal", "now() - interval '1 minute'", 3},
		{"answered between the two refusals", "now() - interval '25 minutes'", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			ctx := t.Context()
			w.task("t-refused", "running")
			c := w.openCase(casekinds.CaseSessionCap, "t-refused", "the session cap is reached")
			for _, ago := range []int{30, 10} {
				id, err := w.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser,
					Outcome: cases.StepHandedUp, Found: "not judged: the model provider refused: connection refused"})
				if err != nil {
					t.Fatal(err)
				}
				w.exec(fmt.Sprintf(`UPDATE case_steps SET started_at = now() - interval '%d minutes', ended_at = now() - interval '%d minutes' WHERE id = $1`, ago+1, ago), id)
			}
			if err := w.pg.ToHuman(ctx, c.ID); err != nil {
				t.Fatal(err)
			}
			w.exec(fmt.Sprintf(`INSERT INTO audit (ts, task_id, decision, reason, model_alias, tool) VALUES (%s, 'other', 'allowed', '', $1, '')`, tc.answeredAt), policy.Big)
			if err := w.r.JudgeAgain(ctx, w.caseByID(c.ID)); err != nil {
				t.Fatal(err)
			}
			if got := len(w.steps(c.ID)); got != tc.want {
				t.Fatalf("%d steps after JudgeAgain, want %d: %+v", got, tc.want, w.steps(c.ID))
			}
			if tc.want == 3 {
				if s := w.stepsOfRung(c.ID, 2); s.Outcome != cases.StepInProgress {
					t.Fatalf("newest rung 2 step is %q, want in_progress", s.Outcome)
				}
			}
		})
	}
}

// A price table that cannot be read is an error the activity retries, no
// refusal; a model the table has no price for is the refusal.
func TestFundingSeparatesAnUnreadableTableFromAnUnpricedModel(t *testing.T) {
	w := newWorld(t)
	w.task("t-fund", "running")
	for _, tc := range []struct {
		name   string
		prices factoryd.Pricer
		check  func(t *testing.T, f activityio.Funding, err error)
	}{
		{"an unreadable table", &policy.PriceBook{BaseURL: "http://127.0.0.1:1"}, func(t *testing.T, f activityio.Funding, err error) {
			if err == nil || f.Unread || f.Why != "" {
				t.Errorf("Funding = %+v, %v; want an error and no refusal", f, err)
			}
		}},
		{"an unpriced model", unpricedBook{}, func(t *testing.T, f activityio.Funding, err error) {
			if want := `the attempt's floor on big cannot be read: LiteLLM has no model "big"`; err != nil || !f.Unread || f.Why != want {
				t.Errorf("Funding = %+v, %v; want Unread with %q", f, err, want)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w.cfg.Prices = tc.prices
			w.r = w.build(w.pg, w.kube)
			f, err := w.r.Funding(t.Context(), "t-fund", "big")
			tc.check(t, f, err)
		})
	}
}
