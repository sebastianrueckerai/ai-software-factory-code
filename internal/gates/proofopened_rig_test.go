package gates_test

import (
	"cmp"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g7ProofOpened are the proof_opened events of card id, oldest first, by their details.
func (g *gateRig) g7ProofOpened(id string) []map[string]any {
	g.t.Helper()
	events, err := g.pg.TaskEventsOfKind(g.t.Context(), id, factoryd.EventProofOpened, 50)
	if err != nil {
		g.t.Fatal(err)
	}
	slices.SortFunc(events, func(a, b kernel.Event) int { return cmp.Compare(a.ID, b.ID) })
	var out []map[string]any
	for _, e := range events {
		out = append(out, e.Detail)
	}
	return out
}
