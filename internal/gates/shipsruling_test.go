package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const designDecisions = `# Design decisions

## C19. An earlier ruling (2026-10-16, Sebastian)

Body of the earlier ruling.

## C20. The pulse band goes: the strip carries the status line (2026-10-17, Sebastian)

Decided in conversation, 2026-10-17 evening, no image round.

The screen after: the strip stays as it is; the SPEND / provider / configuration panel renders always, without an expand control; the band's markup, the Pulser loop and the pulse's model calls are deleted. The chat task stays for the conversation.

What goes: the pulse sentence.

## C21. A later ruling (2026-10-17, Sebastian)

Body of the later ruling, no screen after.
`

// shipsReview runs the model review, at the model's approve, of card t1 citing ruling with clauses
// over a document repository holding doc ("" holds no design decisions file) and the sibling
// cards of the same repository.
func shipsReview(t *testing.T, ruling string, clauses []int, doc string, siblings ...kernel.Task) factoryd.Review {
	t.Helper()
	r := newRig(t, func(tr *policy.Tree) {
		if tr.Document.Chat == nil {
			tr.Document.Chat = &policy.ChatConfig{}
		}
		tr.Document.Chat.DocRepo = "sf/docs"
	})
	r.fj.AddRepo("sf/docs", map[string]string{"README.md": "docs\n"})
	r.fj.Grant("sf/docs", r.fj.BotUser, "read")
	if doc != "" {
		r.fj.Commit("sf/docs", "master", "the rulings", map[string]string{"design/design-decisions.md": doc})
	}
	g1Serve(r, "diff --git a/Makefile b/Makefile\n+check:\n")
	r.card(func(c *kernel.Task) { c.ShipsRuling, c.ShipsClauses = ruling, clauses })
	for _, s := range siblings {
		s.Repository, s.Status, s.Track, s.Kind = repoFull, "done", "direct", "agent"
		if err := r.pg.CreateTask(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	r.gateway.answer(g1Approve)
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	return rv
}

func sibling(id string, clauses ...int) kernel.Task {
	return kernel.Task{ID: id, ShipsRuling: "C20", ShipsClauses: clauses}
}

// A card that cites a design ruling ships it when its clauses with every other card's of the
// repository cover the ruling's screen after; a clause left to no card refuses the card whatever
// the model judged.
func TestAReviewRefusesARulingClauseLeftToNoCard(t *testing.T) {
	rv := shipsReview(t, "C20", []int{1, 3}, designDecisions)
	joined := strings.Join(rv.Findings, "\n")
	if rv.Verdict != "concerns" || !strings.Contains(joined, "clause 2 of C20") ||
		!strings.Contains(joined, "the SPEND / provider / configuration panel renders always, without an expand control") {
		t.Fatalf("review = %+v, want clause 2 named", rv)
	}
	rv = shipsReview(t, "C20", []int{2}, designDecisions, sibling("t2", 1, 3))
	if rv.Verdict != "approve" || len(rv.Findings) != 0 {
		t.Fatalf("review = %+v, want the model's approve with every clause covered", rv)
	}
}
