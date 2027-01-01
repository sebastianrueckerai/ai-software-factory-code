package ladder_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// readStale rebuilds the runner over a store that reads task id as status.
func (w *world) readStale(id, status string) {
	w.t.Helper()
	w.r = w.build(factorydtest.StaleStore{PGStore: w.pg, ID: id, Status: status}, w.kube)
}

// A later attempt of a trip whose first attempt put the card at the human
// ends on the same case, asks nothing twice and finishes the issue's label,
// whether it reads the card moved already or read it before the move.
func TestATripHoldsWhenAnotherAttemptMovedTheCardToTheHuman(t *testing.T) {
	w := newWorld(t)
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "alice", "the card", "", "state/running").Number
	w.task("t-run", "running", func(k *kernel.Task) { k.IssueNumber = issue })
	in := cases.Stop{Reason: "the agent asked for information", Kind: casekinds.CaseAgentRequestInfo}.Input()
	in.TaskID = "t-run"
	trip := func(n int32) cases.TripOutcome {
		t.Helper()
		out, err := w.r.OpenTrip(t.Context(), in, factoryd.TripAttempt{ID: "run/1", N: n})
		if err != nil {
			t.Fatalf("attempt %d: %v", n, err)
		}
		return out
	}
	first := trip(1)
	if got := w.taskNow("t-run").Status; got != "waiting-human" || first.Rung != 3 || first.Comment == 0 {
		t.Fatalf("the first attempt = %+v, card %s; want the card at the human with a comment", first, got)
	}
	for n, read := range map[int32]string{2: "waiting-human", 3: "running"} {
		w.fj.Label(demoRepo, issue, "alice", "state/waiting-human", false)
		w.readStale("t-run", read)
		if got := trip(n); got.CaseID != first.CaseID || got.Comment != first.Comment || got.Rung != 3 {
			t.Errorf("read %s: the attempt = %+v, want the first's %+v", read, got, first)
		}
		if got := w.taskNow("t-run").Status; got != "waiting-human" {
			t.Errorf("read %s: card %s, want waiting-human", read, got)
		}
		is := w.fj.Issue(demoRepo, issue)
		if asks := len(w.eventRows(kernel.EventQuestionAsked)); asks != 1 || len(is.Comments) != 1 || !slices.Contains(is.Labels, "state/waiting-human") {
			t.Errorf("read %s: %d asks, %d comments, labels %v; want one of each and state/waiting-human", read, asks, len(is.Comments), is.Labels)
		}
	}
}

// A later attempt of a trip whose first moved the card to waiting-deps on the
// chat's open ask, and died there, waits on that ask too and asks no human,
// whether it reads the card moved already or read it before the move.
func TestATripHoldsWhenAnotherAttemptPutTheCardOnTheChatsAsk(t *testing.T) {
	for _, read := range []string{"waiting-deps", "running"} {
		t.Run(read, func(t *testing.T) { tripOnTheChatsAsk(t, read) })
	}
}

func tripOnTheChatsAsk(t *testing.T, read string) {
	w := newWorld(t)
	w.repo()
	card := w.fj.AddIssue(demoRepo, "alice", "the card", "").Number
	ask := w.fj.AddIssue(demoRepo, "alice", "the chat's ask", "").Number
	w.task("t-run", "waiting-deps", func(k *kernel.Task) { k.IssueNumber = card })
	w.task("t-ask", "waiting-human", func(k *kernel.Task) { k.Kind, k.Source, k.IssueNumber = "human", kernel.SourceChat, ask })
	about := w.openCase(casekinds.CaseHumanCard, "t-ask", "which store?")
	if err := w.pg.SetCaseFact(t.Context(), about.ID, factoryd.FactAbout, "t-run"); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE cases SET status = $2 WHERE id = $1`, about.ID, cases.CaseAtHuman)
	w.readStale("t-run", read)
	in := cases.Stop{Reason: "Which store?", Kind: casekinds.CaseAgentEscalate}.Input()
	in.TaskID = "t-run"
	out := w.trip(in)
	deps, err := w.pg.OpenDependencies(t.Context(), "t-run")
	if err != nil || len(deps) != 1 || deps[0].TaskID != "t-ask" {
		t.Errorf("the card's dependencies %+v (%v), want t-ask alone", deps, err)
	}
	if c := w.caseByID(out.CaseID); out.Rung != 0 || c.Status != cases.CaseOpen || w.taskNow("t-run").Status != "waiting-deps" || len(w.eventRows(kernel.EventQuestionAsked)) != 0 {
		t.Errorf("the trip = %+v, case %s, card %s; want the case open at rung 0, the card in waiting-deps and no ask", out, c.Status, w.taskNow("t-run").Status)
	}
}
