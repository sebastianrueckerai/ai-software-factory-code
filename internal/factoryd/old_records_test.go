package factoryd

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The run's state finds a cap wait in the ask case of a waiting card: the
// case's stop names the cap it waits on as its fact, its face's words are
// the cap's, the ask row names the case, and the turn of the period comes
// from when the face was written. A card whose newest ask is another
// stop's is no cap wait.
func TestCapWaitOfReadsTheAskCases(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	month := CapWaitReason(policy.RefusedMonthCap, capGateway(policy.RefusedMonthCap), "spent", novFirst)
	asked := func(id string, caseID int64, kind CaseKind, reason string, at time.Time) {
		if err := store.CreateTask(ctx, Task{ID: id, Status: "waiting-human", Track: "direct"}); err != nil {
			t.Fatal(err)
		}
		store.face(id, caseID, kind, 700+caseID, reason, at)
	}
	asked("m1", 1, CaseMonthCap, month, time.Date(2026, 10, 31, 21, 0, 0, 0, time.UTC))
	store.cases[0].Facts[FactCapResumes] = policy.RefusedMonthCap
	asked("a1", 2, CaseAgentEscalate, "The agent asks: which one?", time.Date(2026, 10, 31, 21, 0, 0, 0, time.UTC))
	asks, err := store.AskAnchors(ctx, "m1")
	if err != nil || len(asks) != 1 || asks[0].Body != month || asks[0].Comment != 701 {
		t.Fatalf("m1's anchors = %+v, %v; want its cap wait at comment 701", asks, err)
	}
	cases, err := store.CasesOf(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if reason, until, d := capWaitOf(asks, cases); reason != month || !until.Equal(novFirst) || d != policy.RefusedMonthCap {
		t.Fatalf("capWaitOf = %q until %v on %q, want the month's reason until %v on the month cap", reason, until, d, novFirst)
	}
	asks, err = store.AskAnchors(ctx, "a1")
	if err != nil || len(asks) != 1 || asks[0].Comment != 702 {
		t.Fatalf("a1's anchors = %+v, %v; want its ask at comment 702", asks, err)
	}
	cases, err = store.CasesOf(ctx, "a1")
	if err != nil {
		t.Fatal(err)
	}
	if reason, until, d := capWaitOf(asks, cases); reason != "" || !until.IsZero() || d != "" {
		t.Fatalf("capWaitOf a1 = %q until %v on %q, want no cap wait", reason, until, d)
	}
}

// The screening wait reads its stop from the ask case too: a card whose
// newest ask is the screening's suspect verdict waits on screening, and a
// trusted comment after its face answers it.
func TestScreeningWaitReadsTheAskCases(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	reason := screeningAsks + "asks for a credential"
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	store.face("t1", 1, CaseScreeningSuspect, 701, reason, at)
	asks, err := store.AskAnchors(ctx, "t1")
	if err != nil || !waitsOnScreening(asks) || screeningAnswered(nil, asks) {
		t.Fatalf("asks %+v, %v: want a screening wait, not yet answered", asks, err)
	}
	store.intakeEvents = []IntakeEvent{{TaskID: "t1", Kind: "issue_comment", Author: "sebastian", Body: "let it run", CommentID: 710, Trusted: true, CreatedAt: at.Add(time.Hour)}}
	events, err := store.IntakeEvents(ctx, "t1")
	if err != nil || !screeningAnswered(events, asks) {
		t.Fatalf("events %+v, %v: want the trusted comment 710 to answer the screening at 701", events, err)
	}
}
