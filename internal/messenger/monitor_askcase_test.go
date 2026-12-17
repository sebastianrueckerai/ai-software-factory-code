package messenger_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// The run's newest ask is the card's ask: a monitor flag beside it, newer
// and at the human, is left out, so a human's answer settles the run's
// case and no flag is answered by mistake.
func TestTheNewestAskLeavesAMonitorCaseOut(t *testing.T) {
	r := newPokeRig(t, pokeTree("sebastian"))
	ctx, s := r.ctx, r.s
	atHuman := func(kind casekinds.CaseKind, key string) factoryd.Case {
		r.t.Helper()
		got, _, err := s.OpenCase(ctx, factoryd.Case{TaskID: "t-1", Repository: "sf/code", Kind: kind, StateKey: key, Problem: "p"})
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := s.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, got.ID); err != nil {
			r.t.Fatal(err)
		}
		got, err = s.CaseByID(ctx, got.ID)
		if err != nil {
			r.t.Fatal(err)
		}
		return got
	}
	run := atHuman(casekinds.CaseSessionCap, "cap")
	atHuman(casekinds.CaseMonitorFlag, "checkin_cut|+0:20")
	if got, err := s.NewestAskCase(ctx, "t-1"); err != nil || got.ID != run.ID {
		r.t.Fatalf("NewestAskCase = case %d (%s), %v; want the run's case %d", got.ID, got.Kind, err, run.ID)
	}
}
