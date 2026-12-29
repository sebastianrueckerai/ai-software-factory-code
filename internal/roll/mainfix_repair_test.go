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
				!strings.Contains(card.Objective, "CI run "+itoa(red.Index)+" on main, at commit "+bad[:7]+", is red after the repair card #"+itoa(fix.IssueNumber)+" ended "+status+" without a merge. The run: https://git.example/"+mfRepo+"/actions/runs/"+itoa(red.Index)) ||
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

	card, err := w.Main.RepairMain(ctx, redMain, "Revert commit "+bad[:7]+": the parser change broke the check.")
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
	_, err = w.Main.RepairMain(ctx, w.Task(redMain.ID), "")
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "is not paused on card "+cases.ShownName(redMain)) || len(w.Issues()) != issues {
		t.Fatalf("second press: %v, issues %d then %d; want a refusal naming the pause and no new issue", err, issues, len(w.Issues()))
	}
}

// A repair card that stands queued for one reason for 30 minutes asks once, on
// a red main card that names the reason. The pause keeps the repair card, which
// starts by itself once the reason is gone, and the ask closes then or at main's
// green. A shorter wait asks nothing, and neither does the move of a part, which
// ends by itself.
func TestARepairCardThatCannotStartAsksOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		waited time.Duration
		reason string
		asks   bool
		ends   func(w *mfWorld, fix kernel.Task)
	}{
		"the month cap, then it starts": {waited: 31 * time.Minute, reason: "project month cap", asks: true, ends: func(w *mfWorld, fix kernel.Task) {
			if err := w.S.SetAdmitted(context.Background(), fix.ID); err != nil {
				w.t.Fatal(err)
			}
		}},
		"a provider's freeze, then main turns green": {waited: 31 * time.Minute, reason: "every model provider is frozen", asks: true, ends: func(w *mfWorld, _ kernel.Task) {
			w.Run("success", w.Commit("fixed"), mfJob("check", "success", 1, "ok"))
		}},
		"29 minutes":    {waited: 29 * time.Minute, reason: "project month cap"},
		"a part's move": {waited: 5 * time.Hour, reason: "waits for the update of forgejo, card #40: no session, check or merge starts until it ends"},
	} {
		t.Run(name, func(t *testing.T) {
			w := mfNewWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
			fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "queued"})
			if err := w.S.SetQueueReason(context.Background(), fix.ID, tc.reason, false, time.Now().Add(-tc.waited)); err != nil {
				t.Fatal(err)
			}
			w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
			w.Polls(2)
			ask, ok, err := w.S.ChainCard(context.Background(), mfRepo, kernel.SourceStillRed)
			if err != nil || ok != tc.asks {
				t.Fatalf("ask %+v (%v, %v) after %s, want one: %v", ask, ok, err, tc.waited, tc.asks)
			}
			if p, _ := w.Pause(); p.FixTask != fix.ID {
				t.Fatalf("pause %+v, want it to keep the repair card %s", p, fix.ID)
			}
			if !ok {
				return
			}
			want := "Main is red, and its repair card #" + itoa(fix.IssueNumber) + " cannot start. Can you free it?"
			if !strings.HasPrefix(ask.Objective, want) || !strings.Contains(ask.Objective, "stands in the queue for this reason: "+tc.reason+".") || !strings.Contains(ask.Objective, "- I did it\n- Not now\n") {
				t.Fatalf("objective %q", ask.Objective)
			}
			tc.ends(w, fix)
			w.Polls(2)
			events, err := w.S.IntakeEvents(context.Background(), ask.ID)
			if err != nil || !cases.BotCloseRecorded(events, ask) {
				t.Fatalf("events %+v (%v), want the ask's close recorded", events, err)
			}
			if cards, err := w.S.DB().QueryContext(context.Background(), `SELECT id FROM tasks WHERE source = $1`, kernel.SourceStillRed); err != nil {
				t.Fatal(err)
			} else {
				defer cards.Close()
				n := 0
				for cards.Next() {
					n++
				}
				if n != 1 {
					t.Fatalf("%d red main cards, want the one", n)
				}
			}
		})
	}
}

// A human closed the red main card, and a run of main ended red after that:
// the factory asks again. A red from before the close asks nothing.
func TestARedAfterAHumanClosedTheRedMainCardAsksAgain(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
	closed := w.Card(kernel.Task{Source: kernel.SourceStillRed, Kind: "human", Status: "waiting-human"})
	if err := w.S.EndClosed(context.Background(), closed.ID, []string{"waiting-human"}, "done"); err != nil {
		t.Fatal(err)
	}
	w.PauseOf(red, bad, time.Now().Add(-time.Hour), closed.ID, "")
	w.F.Edit(func() { red.Stopped = time.Now().Add(-time.Hour) })
	w.Polls(1)
	if p, _ := w.Pause(); p.FixTask != closed.ID {
		t.Fatalf("pause %+v, want the closed card kept: main has not run since", p)
	}
	next := w.Commit("a human's fix")
	again := w.Run("failure", next, mfJob("check", "failure", 2, "boom"))
	w.F.Edit(func() { again.Stopped = time.Now().Add(time.Second) })
	w.Polls(2)
	p, _ := w.Pause()
	if card := w.Task(p.FixTask); card.ID == closed.ID || card.Source != kernel.SourceStillRed || p.RunID != again.ID || !strings.Contains(card.Objective, "is red after the card "+cases.ShownName(closed)+" closed.") {
		t.Fatalf("pause %+v, card %+v; want a new red main card on run %d", p, card, again.ID)
	}
}

// A human closed the pause's card, and main stands red from the same run: no
// new run comes, since the pause holds every merge. Once 30 minutes passed the
// factory asks again, one card a close, so the pause always has an open card.
func TestAPauseWhoseCardAHumanClosedGetsANewCard(t *testing.T) {
	for _, source := range []string{kernel.SourceStillRed, kernel.SourceRerun, kernel.SourceMainFix} {
		t.Run(source, func(t *testing.T) {
			w := mfNewWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
			w.F.Edit(func() { red.Stopped = time.Now().Add(-2 * time.Hour) })
			closed := w.Card(kernel.Task{Source: source, Kind: "human", Status: "waiting-human"})
			if err := w.S.EndClosed(t.Context(), closed.ID, []string{"waiting-human"}, "done"); err != nil {
				t.Fatal(err)
			}
			w.PauseOf(red, bad, time.Now().Add(-3*time.Hour), closed.ID, "")
			ago := func(d time.Duration) {
				t.Helper()
				if _, err := w.S.DB().ExecContext(t.Context(), `UPDATE tasks SET finished_at = $2 WHERE id = $1`, closed.ID, time.Now().Add(-d)); err != nil {
					t.Fatal(err)
				}
			}
			cards := func() (n int) {
				t.Helper()
				if err := w.S.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM tasks`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			ago(29 * time.Minute)
			w.Polls(2)
			if p, _ := w.Pause(); p.FixTask != closed.ID || cards() != 1 {
				t.Fatalf("pause %+v, %d cards 29 minutes after the close; want no new card yet", p, cards())
			}
			ago(31 * time.Minute)
			w.Polls(2)
			p, _ := w.Pause()
			card := w.Task(p.FixTask)
			if card.ID == closed.ID || card.Source != kernel.SourceStillRed || kernel.Final(card.Status) || p.RunID != red.ID || cards() != 2 {
				t.Fatalf("pause %+v, card %+v, %d cards; want one new open red main card on run %d", p, card, cards(), red.ID)
			}
			if !strings.Contains(card.Objective, "at commit "+bad[:7]+", is red after the card "+cases.ShownName(closed)+" closed.") {
				t.Fatalf("objective %q", card.Objective)
			}
		})
	}
}

// A human closed the card that asks for a repair card that cannot start, and the
// repair card still stands queued: 30 minutes after the close the factory asks
// again, so no pause stands with nobody asked.
func TestAClosedAskOnARepairCardThatCannotStartIsAskedAgain(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "queued"})
	if err := w.S.SetQueueReason(t.Context(), fix.ID, "project month cap", false, time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	w.PauseOf(red, bad, time.Now().Add(-2*time.Hour), fix.ID, "")
	w.Polls(1)
	asks := func() (n int) {
		t.Helper()
		if err := w.S.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM tasks WHERE source = $1`, kernel.SourceStillRed).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, step := range []struct {
		closed string
		want   int
	}{{"29 minutes", 1}, {"31 minutes", 2}} {
		if _, err := w.S.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'done', finished_at = now() - $2::interval WHERE source = $1`, kernel.SourceStillRed, step.closed); err != nil {
			t.Fatal(err)
		}
		w.Polls(2)
		if n := asks(); n != step.want {
			t.Fatalf("%d asks %s after the close, want %d", n, step.closed, step.want)
		}
	}
}
