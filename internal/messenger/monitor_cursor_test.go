package messenger_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// monitorKinds are the kinds the monitor reads from the board, as
// monitor.go lists them.
var monitorKinds = []string{factoryd.EventTaskStatus, factoryd.EventTaskEnded, factoryd.EventSessionEnd, factoryd.EventSessionPushed,
	factoryd.EventGateHead, factoryd.EventModelReview, factoryd.EventGateAudit, factoryd.EventCardFunded, factoryd.EventCardExtended,
	factoryd.EventQuestionAsked, factoryd.EventQuestionAnswered, factoryd.EventPlanQuestionAnswered, factoryd.EventApprovalRequested,
	factoryd.EventMergeApproved, factoryd.EventMergeDenied, factoryd.EventPullRequestMerged, factoryd.EventCardCreated,
	factoryd.EventIssueClosed, factoryd.EventProofsJudged}

// The monitor's read answers its kinds past the cursor, oldest first up to
// the limit, a kind that is not the monitor's between them skipped: the
// first read answers nothing, and the cursor never moves back, so a board
// event flags a card once and none is missed.
func TestTheMonitorsReadAnswersItsKindsPastItsCursorOnce(t *testing.T) {
	r := newPokeRig(t, "monitor", pokeTree("sebastian"))
	ctx, s := r.ctx, r.s
	record := func(kind string) int64 {
		t.Helper()
		id, err := s.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-1", Kind: kind, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd})
		if err != nil || id == 0 {
			r.t.Fatalf("Record %s = %d, %v", kind, id, err)
		}
		return id
	}
	read := func(after int64, limit int) []int64 {
		t.Helper()
		events, err := s.MonitorEvents(ctx, after, monitorKinds, limit)
		if err != nil {
			r.t.Fatal(err)
		}
		ids := make([]int64, len(events))
		for i, e := range events {
			ids[i] = e.ID
		}
		return ids
	}
	record(factoryd.EventTaskStatus)
	record(factoryd.EventSessionEnd)
	if got := read(0, 100); len(got) != 0 {
		r.t.Fatalf("the first read = %v, want nothing: the cursor starts at the newest event", got)
	}
	review := record(factoryd.EventModelReview)
	record(factoryd.EventSessionStarted)
	audit := record(factoryd.EventGateAudit)
	if got := read(0, 100); !slices.Equal(got, []int64{review, audit}) {
		r.t.Fatalf("read = %v, want the review %d and the audit %d, not the session's start", got, review, audit)
	}
	if got := read(0, 1); !slices.Equal(got, []int64{review}) {
		r.t.Fatalf("read of one = %v, want the review %d", got, review)
	}
	if got := read(review, 100); !slices.Equal(got, []int64{audit}) {
		r.t.Fatalf("read past the review = %v, want the audit %d", got, audit)
	}
	for _, id := range []int64{audit, review} {
		if err := s.SetMonitorCursor(ctx, id); err != nil {
			r.t.Fatal(err)
		}
		if got := read(0, 100); len(got) != 0 {
			r.t.Fatalf("read after the cursor moved to %d = %v, want nothing: the cursor stays at the audit %d", id, got, audit)
		}
	}
}
