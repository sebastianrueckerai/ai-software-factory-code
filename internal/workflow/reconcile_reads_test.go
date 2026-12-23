package workflow_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
)

// liveWorkflows answers a live workflow for every task, so Reconcile reads
// the card's rows without a run acting on it.
type liveWorkflows struct{ factoryd.Workflows }

func (liveWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }

// readRig is a runner on the world with the project acme on sf/acme, so a
// test can drive Reconcile on rows it stores.
type readRig struct {
	*world
	runner *factoryd.Runner
}

func newReadRig(t *testing.T) *readRig {
	t.Helper()
	w := newWorld(t, func(tree *policy.Tree) {
		tree.Projects = map[string]policy.ProjectConfig{"acme": {Repository: "sf/acme", WorkInProgress: 5}}
		tree.Document.Limits.AgentTime = time.Hour
	})
	w.fj.AddRepo("sf/acme", nil).Collaborators[w.fj.BotUser] = "write"
	if _, err := w.f.EnsureLabels(t.Context(), "sf", "acme", factoryd.ProjectIssueLabels(policy.Tracks{})); err != nil {
		t.Fatal(err)
	}
	cfg := w.config()
	cfg.Supervisor = factoryd.SupervisorConfig{RepetitionEvents: 24, WallClockCap: time.Hour}
	cfg.Workflows = liveWorkflows{}
	cfg.Timeline = &factoryd.Timeline{Objects: w.objects, Store: w.pg, Events: w.pg}
	runner, err := factoryd.NewRunner(cfg, w.pg, kubeFake{}, w.f, nil, w.objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(runner.WaitRungs)
	return &readRig{world: w, runner: runner}
}

// ask opens kind's case on waiting card id with its issue and its face: the
// ask the card's last ask holds, whose words and time the run's state reads.
func (x *readRig) ask(id string, n int64, kind casekinds.CaseKind, reason string, facts map[string]any) cases.Case {
	x.t.Helper()
	ctx := context.Background()
	if _, ok, _ := x.pg.Task(ctx, id); !ok {
		x.task(kernel.Task{ID: id, Kind: "agent", Status: "waiting-human", Objective: "x", Repository: "sf/acme",
			IssueNumber: n, Track: policy.TrackDirect})
	}
	x.fj.AddIssue("sf/acme", "sebastian", id, "body")
	c, _, err := x.pg.OpenCase(ctx, cases.Case{TaskID: id, Repository: "sf/acme", Kind: kind, StateKey: id, Problem: "p", Facts: facts})
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := x.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepHandedUp}); err != nil {
		x.t.Fatal(err)
	}
	faced, _, err := x.pg.Task(ctx, id)
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := x.runner.Face(ctx, faced, c, cases.Stop{Reason: reason}, "next", nil, nil); err != nil {
		x.t.Fatal(err)
	}
	return c
}

// askedAt is the time the face of kind's ask on card id was written.
func (x *readRig) askedAt(id string) time.Time {
	x.t.Helper()
	asks, err := x.pg.TaskEventsOfKind(context.Background(), id, kernel.EventQuestionAsked, 10)
	if err != nil || len(asks) == 0 {
		x.t.Fatalf("ask rows of %s = %d, %v", id, len(asks), err)
	}
	return asks[len(asks)-1].At
}

// The run's state reads a card's cap wait out of its last ask's case: the
// words and the turn of the period from when the face was written, and an
// ask of another stop that came later holds no cap wait.
func TestTheRunsStateReadsACapWaitFromItsLastAskCase(t *testing.T) {
	x := newReadRig(t)
	ctx := context.Background()
	x.ask("t-cap", 1, casekinds.CaseMonthCap, "the month cap is reached, the card waits",
		map[string]any{money.FactCapResumes: policy.RefusedMonthCap})
	x.ask("t-capped", 2, casekinds.CaseMonthCap, "the month cap is reached, the card waits",
		map[string]any{money.FactCapResumes: policy.RefusedMonthCap})
	x.ask("t-capped", 2, casekinds.CaseAgentEscalate, "The agent asks: which one?", nil)

	st, err := x.runner.Reconcile(ctx, "t-cap")
	if err != nil {
		t.Fatal(err)
	}
	if st.Cap == "" || st.CapDecision != policy.RefusedMonthCap ||
		!st.CapUntil.Equal(money.CapTurn(policy.RefusedMonthCap, x.askedAt("t-cap"))) {
		t.Fatalf("the run's state holds cap %q until %v (%v), want the ask's words until the month's turn",
			st.Cap, st.CapUntil, st.CapDecision)
	}

	st, err = x.runner.Reconcile(ctx, "t-capped")
	if err != nil {
		t.Fatal(err)
	}
	if st.Cap != "" || !st.CapUntil.IsZero() || st.CapDecision != "" {
		t.Fatalf("a card whose newest ask is the agent's holds cap %q until %v (%v), want none",
			st.Cap, st.CapUntil, st.CapDecision)
	}
}

// A new run rebuilds a comment no ask took as a comment on the card, beside
// the answer to the ask: the answer under its escalation first, then the
// comment, as the live run keys them.
func TestTheRebuiltAnswersHoldACommentNoAskTook(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 31, 21, 0, time.UTC)
	events := []kernel.IntakeEvent{
		{Kind: "issue_comment", Trusted: true, Author: "controller", Body: "The fix is right.", CommentID: 590, CreatedAt: at},
		{Kind: "issue_comment", Trusted: true, Author: "controller", Body: "Go on.", CommentID: 610, CreatedAt: at},
	}
	answers, _, _ := factoryd.AnswersFrom(events, []cases.AskAnchor{{CaseID: 701, Comment: 601, Question: "How should the card go on?"}}, nil)
	want := []string{`controller (2026-12-23), to "How should the card go on?": Go on.`, "controller (2026-12-23), on the card: The fix is right."}
	if len(answers) != 2 || answers[0] != want[0] || answers[1] != want[1] {
		t.Errorf("answers = %q, want %q", answers, want)
	}
}

// The findings a human was asked about are the disputed ids of the card's
// findings-repeated cases, each once, oldest first.
func TestTheRebuiltRunKnowsTheDisputesAsked(t *testing.T) {
	ofCard := []cases.Case{
		{Kind: casekinds.CaseFindingsRepeated, Facts: map[string]any{cases.FactDisputed: []any{"5138a4cefdf2", "125d39201cee"}}},
		{Kind: casekinds.CaseFindingsRepeated},
		{Kind: casekinds.CaseSessionCap, Facts: map[string]any{cases.FactDisputed: []any{"0123456789ab"}}},
		{Kind: casekinds.CaseFindingsRepeated, Facts: map[string]any{cases.FactDisputed: []any{"125d39201cee", "1006937116ea"}}},
	}
	if got, want := factoryd.DisputesAskedOf(ofCard), []string{"5138a4cefdf2", "125d39201cee", "1006937116ea"}; !slices.Equal(got, want) {
		t.Errorf("disputes asked %v, want %v", got, want)
	}
}
