package routines_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A human routine files the project's one human card: the routine's title
// as the ask, its brief and the run's provenance line in the body, the
// question held so it pokes nobody, source routine, no issue, the run open
// with its card.
func TestARunFilesAHumanCard(t *testing.T) {
	tr := bumpAsHuman(t)
	bump, _ := tr.Routine(codeProject, "weekly-bump")
	bump.Brief = "routines/weekly-bump.md"
	briefs := map[string]string{"routines/weekly-bump.md": "Move each line of the upstream lists to its newest release.\n"}
	tr.Briefs = briefs
	w := newWorld(t, withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit")), nil)
	res, err := w.run(codeProject, "weekly-bump", "cron", at)
	if err != nil {
		t.Fatal(err)
	}
	card := w.oneCard()
	if res.Outcome != "filed" || res.TaskID != card.ID || res.Issue != 0 {
		t.Fatalf("the run %+v, want it filed on the card with no issue", res)
	}
	if card.Kind != "human" || card.Status != "waiting-agent" || card.Source != kernel.SourceRoutine || card.IssueNumber != 0 || card.Author != w.f.BotUser {
		t.Fatalf("the card %+v, want a human card waiting for its face under the bot", card)
	}
	if first := strings.SplitN(card.Objective, "\n\n", 2)[0]; first != "Update the fixed versions of outside software every week" {
		t.Errorf("the ask %q, want the routine's title", first)
	}
	if !strings.Contains(card.Objective, "Info: Move each line of the upstream lists to its newest release.") ||
		!strings.Contains(card.Objective, factoryd.RoutineProvenance+"weekly-bump · run 1") {
		t.Errorf("the card's body does not carry the brief and the run:\n%s", card.Objective)
	}

	// the question asked is held: it pokes nobody
	rows := w.eventRows(kernel.EventQuestionAsked)
	if len(rows) != 1 || rows[0].taskID != card.ID || rows[0].detail["held"] != true || rows[0].detail["poke"] != nil {
		t.Fatalf("the question rows %+v, want the card's one held ask with no poke", rows)
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 || runs[0].TaskID != card.ID || runs[0].Outcome != "filed" || !runs[0].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want run 1 filed and open with the card", runs)
	}
	// the card's filing event names no budget and no issue
	created := w.eventRows(kernel.EventCardCreated)
	if len(created) != 1 || created[0].taskID != card.ID {
		t.Fatalf("the card_created rows %+v, want the card's one", created)
	}
	// a tell quiet routine asks as held, too
	bump.Tell = policy.TellQuiet
	w = newWorld(t, withRoutines(tr, codeProject, bump, mustRoutine(t, tr, codeProject, "audit")), nil)
	if _, err := w.run(codeProject, "weekly-bump", "cron", at); err != nil {
		t.Fatal(err)
	}
	if rows := w.eventRows(kernel.EventQuestionAsked); len(rows) != 1 || rows[0].detail["held"] != true {
		t.Fatalf("under tell quiet the asks are %+v, want the held one", rows)
	}
}
