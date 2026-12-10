package factoryd

import (
	"context"
	"testing"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/mocks"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// capWaitStore is a store of cards by id with their cases: a month wait at
// the human (m1), a day wait at the human (d1), an agent's ask at the human
// (a1), a month wait rung 2 holds on a running card (r1), a month wait a
// human answered before the agent asked (l1), a month wait withdrawn when
// it ended on its own (w1), a card with two live cap waits, the
// project's rung 0 holds and the month's at the human (b1), and a done
// card whose month wait is still live (x1).
func capWaitStore(t *testing.T) *fakeStore {
	t.Helper()
	store, ctx := newFakeStore(), context.Background()
	month := CapWaitReason(policy.RefusedMonthCap, capGateway(policy.RefusedMonthCap), "spent", novFirst)
	day := CapWaitReason(policy.RefusedDayCap, capGateway(policy.RefusedDayCap), "spent", oct(15, 0, 0))
	for id, status := range map[string]string{"m1": "waiting-human", "d1": "waiting-human", "a1": "waiting-human", "r1": "running",
		"l1": "waiting-human", "w1": "running", "b1": "waiting-human", "x1": "done"} {
		if err := store.CreateTask(ctx, Task{ID: id, Status: status, Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	open := func(id string, kind CaseKind) int64 {
		c, opened, err := store.OpenCase(ctx, Case{TaskID: id, Kind: kind, StateKey: "k", Problem: "p"})
		if err != nil || !opened {
			t.Fatalf("OpenCase %s %s = %v, %v", id, kind, opened, err)
		}
		return c.ID
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	store.face("m1", 1, CaseMonthCap, 101, month, oct31(21, 0, 0))
	store.face("d1", 2, CaseDayCap, 102, day, oct(14, 20, 43))
	store.face("a1", 3, CaseAgentEscalate, 103, "The agent asks: which one?", oct31(21, 0, 0))
	due := oct31(21, 35, 0)
	_, err := store.StartRungStep(ctx, CaseStep{CaseID: open("r1", CaseMonthCap), Rung: 2, Actor: FactoryDecider, DueAt: &due})
	must(err)
	store.face("l1", 5, CaseMonthCap, 105, month, oct31(21, 0, 0))
	must(store.ResolveCase(ctx, 5, CaseResolution{By: "sebastian", Rung: 3, Action: ActContinue}, nil, nil, nil))
	store.face("l1", 6, CaseAgentEscalate, 106, "The agent asks: which one?", oct31(22, 0, 0))
	must(store.WithdrawCase(ctx, open("w1", CaseMonthCap), "the wait ended on its own: the cap no longer binds a session"))
	open("b1", CaseProjectCap)
	store.face("b1", 9, CaseMonthCap, 109, month, oct31(21, 0, 0))
	store.face("x1", 10, CaseMonthCap, 110, month, oct31(21, 0, 0))
	return store
}

// A card whose workflow ended has no wait to wake: its NotFound counts as delivered and the
// other waits are signalled. A frontend that is down fails the signal and the head stays
// unsettled for the next poll.
func TestPolicyLoadWakesCapWaitsPastAnEndedWorkflow(t *testing.T) {
	ctx := context.Background()
	c := &mocks.Client{}
	c.On("SignalWorkflow", mock.Anything, "task-d1", "", SignalPolicyLoaded, TaskSignal{Author: "factoryd"}).
		Return(serviceerror.NewNotFound("workflow execution not found")).Once()
	for _, id := range []string{"task-m1", "task-r1", "task-b1"} {
		c.On("SignalWorkflow", mock.Anything, id, "", SignalPolicyLoaded, TaskSignal{Author: "factoryd"}).Return(nil).Once()
	}
	inner := TemporalWorkflows{Client: c}
	waits := &CapWaits{Store: capWaitStore(t), Signal: func(ctx context.Context, id string) error {
		return inner.SignalRunning(ctx, id, SignalPolicyLoaded)
	}}
	src := &memSource{}
	l := &PolicyLoader{Source: src, Store: &memPolicy{}, Wake: waits.Wake}
	src.push("c1", testFiles(testPolicyYAML))
	if err := l.Load(ctx); err != nil {
		t.Fatalf("Load = %v, want the head settled", err)
	}
	if err := l.Load(ctx); err != nil {
		t.Fatal(err)
	}
	c.AssertNumberOfCalls(t, "SignalWorkflow", 4)
	c.AssertNotCalled(t, "SignalWithStartWorkflow", mock.Anything)

	down := &mocks.Client{}
	down.On("SignalWorkflow", mock.Anything, mock.Anything, "", SignalPolicyLoaded, mock.Anything).Return(serviceerror.NewUnavailable("down"))
	if err := (TemporalWorkflows{Client: down}).SignalRunning(ctx, "m1", SignalPolicyLoaded); err == nil {
		t.Fatal("SignalRunning against a frontend that is down = nil, want the failure")
	}
	down.AssertNumberOfCalls(t, "SignalWorkflow", 2)
}
