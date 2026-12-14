package intake_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The card_created row the factory's own filing leaves carries the factory
// as its actor and via, and the card's repository and issue: every reader of
// the event spine places a row by them.
func TestTheCardCreatedRowCarriesItsActorItsViaAndItsCard(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	p := filingProject(t, r)
	tl := newTimeline(t, r.pg)
	if _, ref, err := factoryd.FileAgentTask(ctx, r.pg, r.f, r.wf, tl, p, factoryd.BriefText{Title: "Fix it", Body: "body"}, []string{"agent"},
		kernel.Task{ID: "t-api", Source: "api", Author: r.fj.BotUser}); err != nil || ref.Number != 1 {
		t.Fatal(ref, err)
	}
	rows, err := r.pg.TaskEventsOfKind(ctx, "t-api", factoryd.EventCardCreated, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d card_created rows, %v; want one", len(rows), err)
	}
	e := rows[0]
	if e.Via != factoryd.ViaFactoryd || e.Actor != factoryd.FactoryDecider || e.Repository != codeRepo || e.IssueNumber != 1 {
		t.Fatalf("row is by %s via %s on %s#%d, want the factory's row on %s#1", e.Actor, e.Via, e.Repository, e.IssueNumber, codeRepo)
	}
}
