package ladder_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A provider stop at the human resumes by itself once a call on its model
// answers after the stop opened, from whichever card; a call on another model,
// or one from before the stop, leaves it with the human.
func TestAProviderStopResumesOnceItsModelAnswers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alias string
		secs  int
		took  bool
	}{
		{"big answered after the stop", "big", 0, true},
		{"small alone answered", "small", 0, false},
		{"big answered before the stop", "big", -3600, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.task("t1", "waiting-human", func(t *kernel.Task) { t.BudgetEUR = 20 })
			w.task("t2", "running")
			c, _, err := w.pg.OpenCase(t.Context(), factoryd.Case{TaskID: "t1", Repository: demoRepo, Kind: factoryd.CaseProviderRefused,
				StateKey: "k", Problem: "big refused", Facts: map[string]any{"model": "big"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.pg.AppendCaseStep(t.Context(), factoryd.CaseStep{CaseID: c.ID, Rung: 2, Actor: factoryd.ChatUser,
				Outcome: factoryd.StepHandedUp, Decision: factoryd.ActClose, Grounds: "the rung ended it"}); err != nil {
				t.Fatal(err)
			}
			if err := w.pg.ToHuman(t.Context(), c.ID); err != nil {
				t.Fatal(err)
			}
			w.exec(`INSERT INTO audit (task_id, decision, reason, kind, model_alias, tool, ts)
				VALUES ('t2', 'allowed', 'ok', 'model_call', $1, '', now() + make_interval(secs => $2))`, tc.alias, tc.secs)
			w.cfg.Prices = priceBook{"big": {}, "small": {}}
			w.r = w.build(w.pg, w.kube)
			m := &factoryd.Monitor{Store: w.pg, Runner: w.r, Now: time.Now, Policy: func() policy.Tree { return w.tree }}
			if err := m.Retake(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := w.caseByID(c.ID)
			if !tc.took {
				if got.Status != factoryd.CaseAtHuman {
					t.Fatalf("case %s, want it still with the human", got.Status)
				}
				return
			}
			if got.Status != factoryd.CaseResolved || got.Resolution == nil || got.Resolution.Rung != 0 || got.Resolution.Action != factoryd.ActResume {
				t.Fatalf("case %s by %+v, want resolved on rung 0 with resume", got.Status, got.Resolution)
			}
			if len(w.wf.signalled) != 1 || w.wf.signalled[0] != "t1 case_resolved" {
				t.Fatalf("signals %q, want the run told", w.wf.signalled)
			}
		})
	}
}
