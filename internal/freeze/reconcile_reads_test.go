package freeze_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// liveWorkflows answers a live workflow for every task, so Reconcile reads
// the card's rows without a run acting on it.
type liveWorkflows struct{ factoryd.Workflows }

func (liveWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }

// readRig builds a runner over Postgres and the fake Forgejo with the
// project acme on sf/acme, so a test can drive Reconcile on rows it stores.
type readRig struct {
	t      *testing.T
	s      *factoryd.PGStore
	f      *forgetest.Forgejo
	runner *factoryd.Runner
}

func newReadRig(t *testing.T) *readRig {
	t.Helper()
	s := pgStore(t)
	f, fj := newForge(t, "sf/acme")
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{
		"acme": {Repository: "sf/acme", WorkInProgress: 5}}}
	tree.Document.Limits.AgentTime = time.Hour
	v := policy.Version{ID: 1, Commit: "c1", Tree: tree}
	tl := timeline(t, s)
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24, WallClockCap: time.Hour},
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
		Workflows:            liveWorkflows{},
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
		Timeline:             tl,
	}
	runner, err := factoryd.NewRunner(cfg, s, nil, fj, nil, tl.Objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	return &readRig{t: t, s: s, f: f, runner: runner}
}

// ask opens kind's case on waiting card id with its issue and its face: the
// ask the card's last ask holds, whose words and time the run's state reads.
func (x *readRig) ask(id string, n int64, kind factoryd.CaseKind, reason string, facts map[string]any) factoryd.Case {
	x.t.Helper()
	ctx := context.Background()
	if _, ok, _ := x.s.Task(ctx, id); !ok {
		create(x.t, x.s, kernel.Task{ID: id, Kind: "agent", Status: "waiting-human", Objective: "x", Repository: "sf/acme",
			IssueNumber: n, Track: policy.TrackDirect})
	}
	x.f.AddIssue("sf/acme", "sebastian", id, "body")
	c, _, err := x.s.OpenCase(ctx, factoryd.Case{TaskID: id, Repository: "sf/acme", Kind: kind, StateKey: id, Problem: "p", Facts: facts})
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := x.s.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 2, Actor: factoryd.ChatUser, Outcome: factoryd.StepHandedUp}); err != nil {
		x.t.Fatal(err)
	}
	faced, _, err := x.s.Task(ctx, id)
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := x.runner.Face(ctx, faced, c, factoryd.Stop{Reason: reason}, "next", nil, nil); err != nil {
		x.t.Fatal(err)
	}
	return c
}

// askedAt is the time the face of kind's ask on card id was written.
func (x *readRig) askedAt(id string) time.Time {
	x.t.Helper()
	asks, err := x.s.TaskEventsOfKind(context.Background(), id, factoryd.EventQuestionAsked, 10)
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
	x.ask("t-cap", 1, factoryd.CaseMonthCap, "the month cap is reached, the card waits",
		map[string]any{factoryd.FactCapResumes: policy.RefusedMonthCap})
	x.ask("t-capped", 2, factoryd.CaseMonthCap, "the month cap is reached, the card waits",
		map[string]any{factoryd.FactCapResumes: policy.RefusedMonthCap})
	x.ask("t-capped", 2, factoryd.CaseAgentEscalate, "The agent asks: which one?", nil)

	st, err := x.runner.Reconcile(ctx, "t-cap")
	if err != nil {
		t.Fatal(err)
	}
	if st.Cap == "" || st.CapDecision != policy.RefusedMonthCap ||
		!st.CapUntil.Equal(factoryd.CapTurn(policy.RefusedMonthCap, x.askedAt("t-cap"))) {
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

// The run's state reads the screening wait out of the ask case too, and a
// trusted comment written after the face answers it.
func TestTheRunsStateReadsItsScreeningWaitAndItsAnswer(t *testing.T) {
	x := newReadRig(t)
	ctx := context.Background()
	x.ask("t1", 1, factoryd.CaseScreeningSuspect, "the screening found this issue unsafe", nil)

	st, err := x.runner.Reconcile(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Screening || st.ScreeningAnswered {
		t.Fatalf("screening %v answered %v, want a card waiting on its screening with no answer", st.Screening, st.ScreeningAnswered)
	}
	comment := int64(1)
	for _, ev := range func() []kernel.Event {
		asks, _ := x.s.TaskEventsOfKind(ctx, "t1", factoryd.EventQuestionAsked, 10)
		return asks
	}() {
		if n, ok := ev.Detail["comment"].(float64); ok {
			comment = int64(n)
		}
	}
	if _, err := x.s.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: "sebastian",
		Body: "let it run", CommentID: comment + 9, Trusted: true, CreatedAt: x.askedAt("t1").Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	st, err = x.runner.Reconcile(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Screening || !st.ScreeningAnswered {
		t.Fatalf("screening %v answered %v, want the trusted comment to answer the screening", st.Screening, st.ScreeningAnswered)
	}
}
