package ladder_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// diesAt is a store whose first event row of kind is never written, as for an
// attempt that died before it.
type diesAt struct {
	*factoryd.PGStore
	kind string
	died bool
}

func (s *diesAt) Record(ctx context.Context, e kernel.Event) (int64, error) {
	if e.Kind == s.kind && !s.died {
		s.died = true
		return 0, errors.New("the attempt died")
	}
	return s.PGStore.Record(ctx, e)
}

const timelineKey = "sessions/t-run/timeline.jsonl"

// linesOf are the lines of step on t-run's timeline.
func (w *world) linesOf(step string) []map[string]any {
	w.t.Helper()
	b, err := w.obj.Get(w.t.Context(), timelineKey)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []map[string]any
	for line := range bytes.SplitSeq(bytes.TrimSpace(b), []byte("\n")) {
		var m map[string]any
		if len(line) == 0 {
			continue
		}
		if err := json.Unmarshal(line, &m); err != nil {
			w.t.Fatal(err)
		}
		if m["step"] == step {
			out = append(out, m)
		}
	}
	return out
}

// askingCard is running card t-run on a new issue, and its trip on the agent's
// request for information with two choices, by attempt.
func askingCard(t *testing.T) (*world, int64, func(n int32) (cases.TripOutcome, error)) {
	w := newWorld(t)
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "alice", "the card", "").Number
	w.task("t-run", "running", func(k *kernel.Task) { k.IssueNumber = issue })
	in := cases.Stop{Reason: "the agent asked for information", Kind: casekinds.CaseAgentRequestInfo}.Input()
	in.TaskID, in.Choices = "t-run", []string{"the newer", "the older"}
	return w, issue, func(n int32) (cases.TripOutcome, error) {
		return w.r.OpenTrip(t.Context(), in, factoryd.TripAttempt{ID: "run/1", N: n})
	}
}

// An attempt that died between its question's comment and the question's row
// is followed by one that takes that comment: one comment, one row that names it.
func TestAnAskThatDiedAfterItsCommentPostsNoSecondOne(t *testing.T) {
	w, issue, trip := askingCard(t)
	w.r = w.build(&diesAt{PGStore: w.pg, kind: kernel.EventQuestionAsked}, w.kube)
	if _, err := trip(1); err == nil {
		t.Fatal("the first attempt ended well, want it dead before the row")
	}
	posted := w.fj.Issue(demoRepo, issue).Comments
	if len(posted) != 1 || len(w.eventRows(kernel.EventQuestionAsked)) != 0 {
		t.Fatalf("%d comments after the dead attempt, want its one and no row", len(posted))
	}
	out, err := trip(2)
	rows := w.eventRows(kernel.EventQuestionAsked)
	if n := len(w.fj.Issue(demoRepo, issue).Comments); err != nil || n != 1 || out.Comment != posted[0].ID || len(rows) != 1 || rows[0]["comment"] != float64(posted[0].ID) {
		t.Errorf("the second attempt = %+v (%v), %d comments, rows %v; want comment %d alone, named by one row", out, err, n, rows, posted[0].ID)
	}
}

// An attempt that died after the card's move, before the escalated line, is
// followed by one that writes the line as the first would have, once.
func TestAnAskThatDiedAfterTheMoveWritesItsEscalatedLine(t *testing.T) {
	w, _, trip := askingCard(t)
	first, err := trip(1)
	if err != nil {
		t.Fatal(err)
	}
	want := w.linesOf("escalated")
	if len(want) != 1 || want[0]["comment"] != float64(first.Comment) || want[0]["reason"] != "the agent asked for information" {
		t.Fatalf("the first attempt's lines %v, want one with its comment %d and its reason", want, first.Comment)
	}
	if err := w.obj.Put(t.Context(), timelineKey, nil); err != nil {
		t.Fatal(err)
	}
	for n := int32(2); n < 4; n++ {
		if _, err := trip(n); err != nil {
			t.Fatal(err)
		}
		got := w.linesOf("escalated")
		if len(got) != 1 || got[0]["comment"] != float64(first.Comment) || got[0]["reason"] != want[0]["reason"] || got[0]["case"] != float64(first.CaseID) {
			t.Fatalf("attempt %d: lines %v, want the first's %v alone", n, got, want)
		}
		if c, _ := got[0]["choices"].([]any); !slices.Equal(c, []any{"the newer", "the older"}) {
			t.Errorf("attempt %d: choices %v, want the two asked", n, c)
		}
	}
}

// A withdrawal that runs again adds nothing: after a lost answer it reads its
// row, and after a death before the row it takes the comment it posted.
func TestAWithdrawalThatRunsTwicePostsAndRecordsOnce(t *testing.T) {
	for name, dies := range map[string]string{"a lost answer": "", "a death before the row": kernel.EventQuestionWithdrawn} {
		t.Run(name, func(t *testing.T) {
			w, issue, trip := askingCard(t)
			ask, err := trip(1)
			if err != nil {
				t.Fatal(err)
			}
			w.r = w.build(&diesAt{PGStore: w.pg, kind: dies}, w.kube)
			withdraw := func() (int64, error) {
				return w.r.WithdrawQuestion(t.Context(), "t-run", "", ask.Comment, "the checks ended", ask.CaseID)
			}
			if _, err := withdraw(); (err != nil) != (dies != "") {
				t.Fatalf("the first run = %v", err)
			}
			id, err := withdraw()
			if err != nil {
				t.Fatal(err)
			}
			said, rows, lines := w.fj.Issue(demoRepo, issue).Comments, w.eventRows(kernel.EventQuestionWithdrawn), w.linesOf("question_withdrawn")
			if len(said) != 2 || id != said[1].ID || len(rows) != 1 || rows[0]["withdrawal"] != float64(id) || len(lines) != 1 {
				t.Errorf("comment %d of %d, rows %v, %d lines; want the ask's comment and one withdrawal, one row and one line", id, len(said), rows, len(lines))
			}
			if got := w.taskNow("t-run").Status; got != "in-review" || w.caseByID(ask.CaseID).Status != cases.CaseWithdrawn {
				t.Errorf("card %s, case %s; want in-review and withdrawn", got, w.caseByID(ask.CaseID).Status)
			}
		})
	}
}

// A retried trip on a monitor flag's case at the human moves no card and
// writes no escalated line, as its first attempt: the flag stands beside the
// run.
func TestARetriedTripOnAFlagLeavesTheCardRunning(t *testing.T) {
	w := newWorld(t)
	w.repo()
	w.task("t-run", "running")
	c := w.humanCase("t-run", casekinds.CaseMonitorFlag, "the card spends fast")
	if err := w.pg.SetCaseFact(t.Context(), c.ID, "trip", "run/1"); err != nil {
		t.Fatal(err)
	}
	in := cases.Stop{Reason: "the card spends fast", Kind: casekinds.CaseMonitorFlag}.Input()
	in.TaskID = "t-run"
	out, err := w.r.OpenTrip(t.Context(), in, factoryd.TripAttempt{ID: "run/1", N: 2})
	if err != nil || out.CaseID != c.ID || out.Rung != 3 {
		t.Fatalf("the trip = %+v (%v), want case %d at the human", out, err, c.ID)
	}
	if got, lines := w.taskNow("t-run").Status, w.linesOf("escalated"); got != "running" || len(lines) != 0 {
		t.Errorf("card %s, escalated lines %v; want it running and none", got, lines)
	}
}

// heldCard is the factory's own human card t-run with no issue, and its climb
// to the human.
func heldCard(t *testing.T) (*world, func() error) {
	w := newWorld(t)
	w.repo()
	card, _, err := w.pg.CreateHumanCard(t.Context(), kernel.Task{ID: "t-run", Kind: "human", Source: kernel.SourceRoutine, Repository: demoRepo, BudgetEUR: 1, Objective: "Which store?"},
		cases.HumanAsk{Q: cases.HumanQuestion{Ask: "Which store?", Why: "Two stores exist.", Choices: []cases.QuestionChoice{{Value: cases.AnswerDone, Label: "Done"}}}, By: "factoryd", Asker: "routine", Via: kernel.ViaFactoryd})
	if err != nil || card.Status != "waiting-agent" {
		t.Fatalf("card %s (%v), want it held", card.Status, err)
	}
	c := w.openCases("t-run")[0]
	if _, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	return w, func() error {
		_, err := w.r.Climb(t.Context(), w.taskNow("t-run"), w.caseByID(c.ID), cases.CaseFacts{}, 2, "a human decides")
		return err
	}
}

// The factory's own human card takes its face's issue once: a climb that died
// before the question's row is followed by one that posts no comment there.
func TestAHumanCardsFaceThatDiedAfterItsIssuePostsNoComment(t *testing.T) {
	w, climb := heldCard(t)
	w.r = w.build(&diesAt{PGStore: w.pg, kind: kernel.EventQuestionAsked}, w.kube)
	if err := climb(); err == nil || w.taskNow("t-run").IssueNumber == 0 {
		t.Fatalf("the first climb = %v, issue #%d; want it dead after its issue", err, w.taskNow("t-run").IssueNumber)
	}
	if err := climb(); err != nil {
		t.Fatal(err)
	}
	now := w.taskNow("t-run")
	if is := w.fj.Repo(demoRepo).Issues; len(is) != 1 || len(is[0].Comments) != 0 || now.IssueNumber != 1 || now.Status != "waiting-human" {
		t.Errorf("%d issues, %d comments, card %s on #%d; want its one issue with none", len(is), len(is[0].Comments), now.Status, now.IssueNumber)
	}
}

// unlinked is a store whose first fact of a case is never written, as for an
// attempt that died before it.
type unlinked struct {
	*factoryd.PGStore
	died bool
}

func (s *unlinked) SetCaseFact(ctx context.Context, id int64, key, value string) error {
	if !s.died {
		s.died = true
		return errors.New("the attempt died")
	}
	return s.PGStore.SetCaseFact(ctx, id, key, value)
}

// A face that died between its issue and the card's link to it is followed by
// one that takes that issue on by the card's id, whatever its title now, and
// writes the card_created row that the card's filing lost.
func TestAHumanCardsFaceThatDiedBeforeItsLinkFilesNoSecondIssue(t *testing.T) {
	w, climb := heldCard(t)
	w.r = w.build(&unlinked{PGStore: w.pg}, w.kube)
	if err := climb(); err == nil || w.taskNow("t-run").IssueNumber != 0 {
		t.Fatalf("the first climb = %v, issue #%d; want it dead before the link", err, w.taskNow("t-run").IssueNumber)
	}
	if is := w.fj.Repo(demoRepo).Issues; len(is) != 1 {
		t.Fatalf("%d issues after the dead climb, want its one", len(is))
	}
	w.fj.Repo(demoRepo).Issues[0].Title = "Which of the stores?"
	if err := climb(); err != nil {
		t.Fatal(err)
	}
	now, is, rows := w.taskNow("t-run"), w.fj.Repo(demoRepo).Issues, w.eventRows(kernel.EventCardCreated)
	if len(is) != 1 || now.IssueNumber != 1 || now.Status != "waiting-human" || !strings.HasSuffix(is[0].Body, "\n\n<!-- factoryd card t-run -->") {
		t.Errorf("%d issues, card %s on #%d; want it on the one that names it:\n%s", len(is), now.Status, now.IssueNumber, is[0].Body)
	}
	if len(rows) != 1 || rows[0]["issue"] != 1.0 {
		t.Errorf("card_created rows %v, want one that names #1", rows)
	}
}

// stopsAt is a store that ends the attempt's context at its first write of
// the gate, as a factoryd that stops there.
type stopsAt struct {
	*factoryd.PGStore
	stop func()
}

func (s *stopsAt) SetGate(ctx context.Context, id, gate string, since time.Time) error {
	if s.stop != nil {
		s.stop()
		s.stop = nil
		return ctx.Err()
	}
	return s.PGStore.SetGate(ctx, id, gate, since)
}

// cardUnderAnAsk is running card t-run on its issue, the chat's open ask
// t-ask about it, and the trip of the agent's escalation.
func cardUnderAnAsk(t *testing.T) (*world, int64, cases.TripInput) {
	w := newWorld(t)
	w.repo()
	card := w.fj.AddIssue(demoRepo, "alice", "the card", "").Number
	ask := w.fj.AddIssue(demoRepo, "alice", "the chat's ask", "").Number
	w.task("t-run", "running", func(k *kernel.Task) { k.IssueNumber, k.BudgetEUR = card, 5 })
	w.task("t-ask", "waiting-human", func(k *kernel.Task) { k.Kind, k.Source, k.IssueNumber = "human", kernel.SourceChat, ask })
	about := w.openCase(casekinds.CaseHumanCard, "t-ask", "which store?")
	if err := w.pg.SetCaseFact(t.Context(), about.ID, factoryd.FactAbout, "t-run"); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE cases SET status = $2 WHERE id = $1`, about.ID, cases.CaseAtHuman)
	in := cases.Stop{Reason: "Which store?", Kind: casekinds.CaseAgentEscalate}.Input()
	in.TaskID = "t-run"
	return w, card, in
}

// A trip that stopped in the middle of its wait on the chat's ask is followed
// by one that finishes the wait: the gate, the label and one line.
func TestAWaitOnTheChatsAskThatStoppedHalfwayIsFinished(t *testing.T) {
	w, card, in := cardUnderAnAsk(t)
	ctx, stop := context.WithCancel(t.Context())
	w.r = w.build(&stopsAt{PGStore: w.pg, stop: stop}, w.kube)
	if _, err := w.r.OpenTrip(ctx, in, factoryd.TripAttempt{ID: "run/1", N: 1}); err == nil {
		t.Fatal("the first attempt ended well, want it stopped at the gate")
	}
	for n := int32(2); n < 4; n++ {
		if _, err := w.r.OpenTrip(t.Context(), in, factoryd.TripAttempt{ID: "run/1", N: n}); err != nil {
			t.Fatal(err)
		}
		k, lines, labels := w.taskNow("t-run"), w.linesOf("dependencies_wait"), w.fj.Issue(demoRepo, card).Labels
		if k.Status != "waiting-deps" || k.Gate != gateresults.GateDependencies || len(lines) != 1 || !slices.Contains(labels, "state/waiting-deps") {
			t.Errorf("attempt %d: card %s in gate %q, %d lines, labels %v; want the whole wait once", n, k.Status, k.Gate, len(lines), labels)
		}
	}
}

// Once the chat's ask ended, a trip that stopped before it resumed the card is
// followed by one that resumes it: the case resolves and no human is asked.
func TestTheEndOfTheChatsAskThatStoppedHalfwayResumesTheCard(t *testing.T) {
	w, _, in := cardUnderAnAsk(t)
	held, err := w.r.OpenTrip(t.Context(), in, factoryd.TripAttempt{ID: "run/1", N: 1})
	if err != nil {
		t.Fatal(err)
	}
	w.setStatus("t-ask", "done")
	in.Live = true
	ctx, stop := context.WithCancel(t.Context())
	w.fj.Before("DELETE /api/v1/repos/{owner}/{repo}/issues/{index}/dependencies", func(int) { stop() })
	if _, err := w.r.OpenTrip(ctx, in, factoryd.TripAttempt{ID: "wake/1", N: 1}); err == nil {
		t.Fatal("the first attempt ended well, want it stopped before the resume")
	}
	if _, err := w.r.OpenTrip(t.Context(), in, factoryd.TripAttempt{ID: "wake/1", N: 2}); err != nil {
		t.Fatal(err)
	}
	c := w.caseByID(held.CaseID)
	if c.Status != cases.CaseResolved || c.Resolution == nil || c.Resolution.Action != cases.ActResume || len(w.linesOf("dependencies_done")) != 1 {
		t.Errorf("case %s, resolution %+v, %d lines; want the card resumed once", c.Status, c.Resolution, len(w.linesOf("dependencies_done")))
	}
}
