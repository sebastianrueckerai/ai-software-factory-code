package roll_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A repair card at work holds the pause however long main stays red: no
// time bound files anything beside it.
func TestARepairCardAtWorkFilesNothingHoweverLongMainStaysRed(t *testing.T) {
	w := mfNewWorld(t)
	w.Commit("base")
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "running"})
	w.PauseOf(red, bad, time.Now().Add(-30*24*time.Hour), fix.ID, "")
	w.Polls(2)
	if p, _ := w.Pause(); p.FixTask != fix.ID || p.RevertTask != "" || len(w.Pulls()) != 0 || len(w.Issues()) != 1 {
		t.Fatalf("pause %+v, %d pull requests, %d issues; want the repair card alone", p, len(w.Pulls()), len(w.Issues()))
	}
	if is := w.Issue(fix.IssueNumber); is.State != "open" || len(is.Comments) != 0 {
		t.Fatalf("repair issue %q, comments %+v; want it left at work", is.State, is.Comments)
	}
}

// A repair card that ends without a merge while main is red files the red
// main card, whose case climbs the ladder, and the pause names it.
func TestARepairCardThatEndsWithoutAMergeFilesTheRedMainCard(t *testing.T) {
	for _, status := range []string{"failed", "closed"} {
		t.Run(status, func(t *testing.T) {
			w := mfNewWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
			fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: status})
			w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
			w.Polls(2)
			p, _ := w.Pause()
			card := w.Task(p.FixTask)
			if card.ID == fix.ID || card.Source != kernel.SourceStillRed || card.Kind != "human" || card.Status != "waiting-agent" || card.SHA != bad || p.RunID != red.ID {
				t.Fatalf("pause %+v, card %+v; want the red main card waiting for its case's face", p, card)
			}
			want := "Main stays red after its repair card. How should it go on?"
			if !strings.HasPrefix(card.Objective, want) ||
				!strings.Contains(card.Objective, "CI run "+itoa(red.Index)+" on main, at commit "+bad[:7]+", failed after the repair card #"+itoa(fix.IssueNumber)+" ended "+status+" without a merge. The run: https://git.example/"+mfRepo+"/actions/runs/"+itoa(red.Index)) ||
				!strings.Contains(card.Objective, "- File a new repair card\n- I did it\n- Not now\n") {
				t.Fatalf("objective %q", card.Objective)
			}
			if len(w.Pulls()) != 0 {
				t.Fatalf("%d pull requests, want none: nothing reverts by itself", len(w.Pulls()))
			}
		})
	}
}

// The red main card's answer files a new repair card, its note the first
// line, the pause names it and the red main card closes; a second press
// files nothing more.
func TestTheRedMainCardsAnswerFilesANewRepairCard(t *testing.T) {
	w := mfNewWorld(t)
	good := w.Commit("good")
	w.Run("success", good, mfJob("check", "success", 1, "ok"))
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
	w.Status(bad, "ci / check (push)", "failure", red, 0)
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "failed"})
	w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
	w.Polls(1)
	p, _ := w.Pause()
	redMain := w.Task(p.FixTask)
	ctx := context.Background()

	card, err := w.Roller.RepairMain(ctx, redMain, "Revert commit "+bad[:7]+": the parser change broke the check.")
	if err != nil {
		t.Fatal(err)
	}
	if card.ID != activityio.SuccessorID(redMain.ID) || card.Source != kernel.SourceMainFix || card.Kind != "agent" || card.SHA != bad {
		t.Fatalf("card %+v, want the repair card that follows the red main card", card)
	}
	title, body, _ := strings.Cut(card.Objective, "\n\n")
	note := "The red main card " + cases.ShownName(redMain) + " filed this card, as the repair card before it did not make main green. Its note: Revert commit " + bad[:7] + ": the parser change broke the check."
	if title != "Fix the failing check ci / check (push) on main" || !strings.HasPrefix(body, note+"\n\nCI run "+itoa(red.Index)+" on main, at commit "+bad+", failed: ci / check (push).") ||
		!strings.Contains(body, "`git log --oneline "+good+".."+bad+"`") || !strings.Contains(body, "check, attempt 2:\n\n```\nboom") {
		t.Fatalf("objective %q", card.Objective)
	}
	if got, _ := w.Pause(); got.FixTask != card.ID || got.RunID != red.ID || !got.Since.Equal(p.Since) {
		t.Fatalf("pause %+v, want it to name the new repair card", got)
	}
	events, err := w.S.IntakeEvents(ctx, redMain.ID)
	if err != nil || !cases.BotCloseRecorded(events, redMain) {
		t.Fatalf("events %+v (%v), want the red main card's close recorded", events, err)
	}
	issues := len(w.Issues())
	_, err = w.Roller.RepairMain(ctx, w.Task(redMain.ID), "")
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "is not paused on card "+cases.ShownName(redMain)) || len(w.Issues()) != issues {
		t.Fatalf("second press: %v, issues %d then %d; want a refusal naming the pause and no new issue", err, issues, len(w.Issues()))
	}
}
