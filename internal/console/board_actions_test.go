package console

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// roomyFacts are the facts of a card that stopped with room to draw: three
// attempts of three, a pool, a card draw and the project's month to take
// from. over changes them.
func roomyFacts(over func(*factoryd.CaseFacts)) map[string]any {
	f := factoryd.CaseFacts{Attempts: 3, SessionCap: 3, AgentTimeS: 600, AgentTimeCapS: 7200, SessionLeastS: 300, BudgetEUR: 2, LeftEUR: 1.5, FloorEUR: 0.3,
		CeilingEUR: 10, MonthLeftEUR: 50, PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}, CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}}
	if over != nil {
		over(&f)
	}
	b, _ := json.Marshal(f)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// seatAsk replaces the live ask of card id with a case of kind at the human with facts.
func seatAsk(t testing.TB, r *rig, id string, kind casekinds.CaseKind, facts map[string]any) factoryd.Case {
	t.Helper()
	if _, err := r.pg.DB().Exec(`DELETE FROM case_steps WHERE case_id IN (SELECT id FROM cases WHERE task_id = $1 AND NOT facts ? 'approval')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.DB().Exec(`DELETE FROM cases WHERE task_id = $1 AND NOT facts ? 'approval'`, id); err != nil {
		t.Fatal(err)
	}
	return r.seat(t, factoryd.Case{TaskID: id, Kind: kind, Facts: facts}, true)
}

// boardFixtureInfo and boardFixtureSource fill what the export's shape does
// not carry, as the ask's own detail keeps it in production: the sentence
// every board fixture's face shows as its info part, and who wrote its
// recommendation.
const ()
