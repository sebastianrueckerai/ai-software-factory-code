package digest_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
)

// refusedCall is a gateway call of the card at time at that the gateway refused with decision.
func (g *digestWorld) refusedCall(at time.Time, decision string) {
	g.t.Helper()
	exec(g.t, g.pg, `INSERT INTO audit (ts, task_id, decision, reason, model_alias) VALUES ($1, $2, $3, '', 'small')`, at, cardID, decision)
}

func TestADigestFlagsAGrantThatBoughtNothing(t *testing.T) {
	bought := []carddigest.DigestFlag{{Name: "grant_bought_nothing", Detail: "session 4"}}
	answer := func(g *digestWorld) {
		g.event(10, kernel.EventQuestionAnswered, "sebastian", map[string]any{"answer": "Grant one session"})
	}
	for _, tc := range []struct {
		name   string
		budget float64
		seed   func(g *digestWorld)
		want   []carddigest.DigestFlag
	}{
		{"an answer", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
		}, bought},
		{"a granted session", 5, func(g *digestWorld) {
			g.event(10, kernel.EventSessionGranted, "sebastian", map[string]any{"comment": 27002})
			g.session(11, 20, 4, "escalate")
			g.spend(g.at(12), 0.05)
		}, bought},
		{"a fund", 6, func(g *digestWorld) {
			g.event(10, kernel.EventCardFunded, "sebastian", map[string]any{"amount_eur": 1.0, "from_eur": 5.0, "to_eur": 6.0})
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
		}, bought},
		{"a later push", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
			g.session(21, 30, 5, "pushed")
			g.spend(g.at(22), 0.05)
		}, nil},
		{"a session whose pod never started", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, string(activityio.OutcomeNotStarted))
		}, nil},
		{"a session a cap refused", 5, func(g *digestWorld) {
			g.event(10, kernel.EventSessionGranted, "sebastian", map[string]any{"comment": 27002})
			g.session(11, 20, 4, "escalate")
			g.refusedCall(g.at(12), policy.RefusedProjectCap)
		}, nil},
		{"a session cut before its first call, then one that ran", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, "no_push")
			g.session(21, 30, 5, "no_push")
			g.spend(g.at(22), 0.05)
		}, []carddigest.DigestFlag{{Name: "grant_bought_nothing", Detail: "session 5"}}},
		{"a planner session that filed its part, then another that runs", 6, func(g *digestWorld) {
			g.event(10, kernel.EventCardFunded, kernel.FactoryDecider, map[string]any{"amount_eur": 1.0, "from_eur": 5.0, "to_eur": 6.0})
			g.line(11, "session_start", map[string]any{"session": "s-spec", "model": "factory/big", "mode": "report", "role": "planner-spec"})
			g.line(20, "session_end", map[string]any{"session": "s-spec", "model": "factory/big", "mode": "report", "role": "planner-spec",
				"outcome": "reported", "summary": "the spec", "started": g.at(11).Format(time.RFC3339)})
			g.spend(g.at(12), 0.01)
			g.line(21, "session_start", map[string]any{"session": "s-crit", "model": "factory/big", "mode": "report", "role": "planner-criteria"})
		}, nil},
		{"no run of three sessions without a push when one never ran", 5, func(g *digestWorld) {
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
			g.session(21, 30, 5, "no_push")
			g.session(31, 40, 6, "no_push")
			g.spend(g.at(32), 0.05)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, 45, func(c *kernel.Task) { c.BudgetEUR = tc.budget })
			tc.seed(g)
			if got := g.digest().Flags; !slices.Equal(got, tc.want) {
				t.Fatalf("Flags = %v, want %v", got, tc.want)
			}
		})
	}
}
