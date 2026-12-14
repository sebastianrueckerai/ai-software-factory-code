package digest_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// stepRead names a session's transcript read by the session and its n.
func stepRead(session string, n int) string { return fmt.Sprintf("read %s n %d", session, n) }

// stepStep is step n of card id, read as the chat reads it.
func (g *digestWorld) stepStep(id string, n int) string {
	g.t.Helper()
	got, err := g.r.CardStep(g.t.Context(), id, n, "card", stepRead)
	if err != nil {
		g.t.Fatalf("CardStep(%s, %d): %v", id, n, err)
	}
	return got
}

// stepStamp is minute m as the step header writes it.
func (g *digestWorld) stepStamp(m int) string { return g.at(m).UTC().Format("2006-01-02 15:04:05 UTC") }

// stepClimbed is case c, stored and climbed to rung 2 so that an ask may name it: the ladder lets a case reach a human only after a step below.
func (g *digestWorld) stepClimbed(c factoryd.Case) int64 {
	g.t.Helper()
	id := g.caseRow(c)
	g.caseStep(factoryd.CaseStep{CaseID: id, Rung: 2, Actor: kernel.FactoryDecider, Outcome: factoryd.StepHandedUp})
	return id
}

// stepContains fails unless got holds every want.
func stepContains(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Fatalf("%s =\n%s\nwant it to hold\n%s", what, got, w)
		}
	}
}

// stepEvent is an event row to seed: its kind, actor and detail.
type stepEvent struct {
	kind, actor string
	detail      map[string]any
}

// stepRow stores an event of the card at minute m as a row, with no case written to it or
// resolved by it: the row of a writer that did not run the ladder.
func (g *digestWorld) stepRow(m int, kind, actor string, detail map[string]any) {
	g.t.Helper()
	g.stepRowOf(cardID, m, kind, actor, detail)
}

func (g *digestWorld) stepRowOf(id string, m int, kind, actor string, detail map[string]any) {
	g.t.Helper()
	exec(g.t, g.pg, `INSERT INTO events (at, repository, task_id, kind, actor, via, detail) VALUES ($1, 'sf/app', $2, $3, $4, '', $5::jsonb)`, g.at(m), id, kind, actor, mustJSON(detail))
}
