package ladder_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The salvage ends a stuck run and files its successor: the successor
// carries the digest as its findings, the card closes, the case resolves
// with the successor named, and the run hears no case_resolved. A second
// press files no second successor.
func TestTheSalvageEndsTheStuckRunAndFilesTheSuccessor(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.repo()
	w.task("t-b", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1 })
	w.fj.AddIssue(demoRepo, "factory-agent", "the run of #6 is stuck", "") // the card's issue, for the face comment
	c := w.openCase(casekinds.CaseAgentRequestInfo, "t-b", "the agent asked for information")
	// the climb hands the case up and writes the ask the face answers
	card, _, taskErr := w.pg.Task(ctx, "t-b")
	if taskErr != nil {
		t.Fatal(taskErr)
	}
	if _, err := w.r.Climb(ctx, card, w.caseByID(c.ID), cases.CaseFacts{}, 0, "the agent asked for information"); err != nil {
		t.Fatal(err)
	}
	c = w.caseByID(c.ID)
	got := w.act(factoryd.ActInput{TaskID: "t-b", CaseID: c.ID, By: "alice", Rung: 3,
		Res: cases.Resolution{Action: cases.ActSalvage, Note: "the run is stuck"}})
	succ := w.successors()
	if len(succ) != 1 || succ[0].IssueNumber != 2 {
		t.Fatalf("%d successors (%v), want the one at #2", len(succ), succ)
	}
	if got.Case.Status != cases.CaseResolved || got.Case.Resolution.By != "alice" || got.Case.Resolution.Action != cases.ActSalvage ||
		got.Case.Resolution.Args["successor"] != succ[0].ID {
		t.Fatalf("the case is %+v, want it resolved by alice with the successor named", got.Case.Resolution)
	}
	if !strings.Contains(got.Text, "Salvaged: the run of card #1 ended, and its successor #2 starts from main's tip.") {
		t.Fatalf("the answer %q, want it to say what was salvaged", got.Text)
	}
	if slices.Contains(w.wf.signalled, "t-b "+stepnames.SignalCaseResolved) {
		t.Fatal("a salvaged card's run hears case_resolved")
	}
	card, _, err := w.pg.Task(ctx, "t-b")
	if err != nil || card.Status != "closed" {
		t.Fatalf("the card is %s (%v), want it closed", card.Status, err)
	}
	if _, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-b", CaseID: c.ID, By: "alice", Rung: 3,
		Res: cases.Resolution{Action: cases.ActSalvage, Note: "the run is stuck"}}); err == nil ||
		!strings.Contains(err.Error(), "was resolved by alice") {
		t.Fatalf("the second salvage = %v, want the resolved case's refusal", err)
	}
	if len(w.successors()) != 1 {
		t.Fatal("a second salvage filed a second successor")
	}
}

// successors are the successor cards filed, oldest first.
func (w *world) successors() []kernel.Task {
	w.t.Helper()
	rows, err := w.pg.DB().QueryContext(w.t.Context(),
		`SELECT id, coalesce(issue_number, 0) FROM tasks WHERE source = $1 ORDER BY created_at, id`, kernel.SourceSuccessor)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []kernel.Task
	for rows.Next() {
		var t kernel.Task
		if err := rows.Scan(&t.ID, &t.IssueNumber); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// Only the run of a part's card asks part-guard whether the move may end, so a
// salvage, which ends the card without it, is refused.
func TestTheSalvageOfAPartsCardIsRefused(t *testing.T) {
	w := newWorld(t)
	w.repo()
	w.task("t-p", "waiting-human", func(t *kernel.Task) { t.IssueNumber, t.Source = 1, kernel.SourcePart })
	c := w.openCase(casekinds.CaseRollRevert, "t-p", "the return did not hold")
	_, err := w.r.Act(t.Context(), factoryd.ActInput{TaskID: "t-p", CaseID: c.ID, By: "alice", Rung: 3, Res: cases.Resolution{Action: cases.ActSalvage, Note: "the run is stuck"}})
	card, _, taskErr := w.pg.Task(t.Context(), "t-p")
	if err == nil || !strings.Contains(err.Error(), "only the card's own run asks it before the end") || taskErr != nil || card.Status != "waiting-human" || len(w.successors()) != 0 {
		t.Fatalf("the salvage = %v over a card %s (%v) with %d successors, want the refusal and the card as it was", err, card.Status, taskErr, len(w.successors()))
	}
}
