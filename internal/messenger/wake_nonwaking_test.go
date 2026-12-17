package messenger_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// No ask and no approval row wakes the agent: the Waker reads none of a
// factory card's, a month cap's, a chat budget's, a plan's or factoryd's own
// human card's asks, nor a merge's, a plan's or the criteria's approvals.
// Each reaches rung 2 or the human on its own. The cursor stays where the
// Waker's own rows leave it.
func TestNoAskAndNoApprovalWakesTheAgent(t *testing.T) {
	r := wakeNewRig(t, nil)
	before := wakeCursorOf(t, r.s, "sf/wake")
	var events []kernel.Event
	for _, detail := range []map[string]any{
		{"ask": "3 rolls failed since the last one merged. Retry the roll?", "source": kernel.SourceRollFailed},
		{"ask": "The month cap is reached. Raise it?", "source": kernel.SourceMonthCap},
		{"ask": "The judgment budget of 50.00 EUR for 2026-11 is spent: raise it?", "source": kernel.SourceChatBudget},
		{"question": "Confirmation of the spec and the criteria of plan revision 6", "revision": 6, "index": 1, "kind": factoryd.QuestionConfirmation,
			"settled": "the same plan as revision 5, confirmed there"},
		{"question": "Which database?", "revision": 6, "index": 2, "choices": []string{"Postgres", "SQLite"}},
		{"question": "Which queue?", "revision": 6, "index": 3, "case_id": 31, "case_kind": string(casekinds.CasePlanQuestion), "comment": 501},
		{"ask": "3 rolls failed since the last one merged. Retry the roll?", "source": kernel.SourceRollFailed, "held": true},
		{"ask": "Use a replica?", "comment": 27247},
	} {
		events = append(events, kernel.Event{Repository: "sf/wake", TaskID: "t-ask", Kind: kernel.EventQuestionAsked, Via: kernel.ViaFactoryd, Detail: detail})
	}
	for i, kind := range []string{factoryd.ApprovalMerge, factoryd.ApprovalPlan, factoryd.ApprovalCriteria, factoryd.ApprovalCriteriaRerun} {
		events = append(events, kernel.Event{Repository: "sf/wake", TaskID: "t-plan", IssueNumber: 50, Kind: kernel.EventApprovalRequested,
			Via: kernel.ViaFactoryd, Detail: map[string]any{"approval": int64(i + 3), "kind": kind}})
	}
	for _, e := range events {
		if _, err := r.s.Record(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		r.drain(t)
		if calls := r.starter.recorded(); len(calls) != 0 || wakeCursorOf(t, r.s, "sf/wake") != before {
			t.Fatalf("%s %v: wakes %+v, cursor %d; want none and the cursor at %d", e.Kind, e.Detail, calls, wakeCursorOf(t, r.s, "sf/wake"), before)
		}
	}
}

// The Waker starts no turn faster than its gaps: a second wake inside ten
// seconds of the last one waits, and a wake that fails leaves the cursor
// behind and cools the project down a minute before the same cause starts.
func TestTheWakerStartsNoTurnInsideItsGaps(t *testing.T) {
	r := wakeNewRig(t, nil)
	wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	capped := wakeCursorOf(t, r.s, "sf/wake")
	second := wakeClimb(t, r.s, "sf/wake", "t-2", "Fund the build?")
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 || wakeCursorOf(t, r.s, "sf/wake") != capped {
		t.Fatalf("inside the turn gap: wakes %+v, cursor %d; want 1 and the cursor at %d", calls, wakeCursorOf(t, r.s, "sf/wake"), capped)
	}
	r.advance(11 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 2 || !strings.Contains(calls[1].text, "Fund the build?") || wakeCursorOf(t, r.s, "sf/wake") < second {
		t.Fatalf("after the turn gap: wakes %+v, want the second", calls)
	}

	r.advance(11 * time.Second)
	r.starter.setErr(errors.New("the wake did not run"))
	third := wakeClimb(t, r.s, "sf/wake", "t-3", "Raise the day cap?")
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 3 {
		t.Fatalf("%d starts, want the failed third", len(calls))
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got >= third {
		t.Fatalf("the cursor moved to %d past the unhandled event %d", got, third)
	}
	r.advance(30 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 3 {
		t.Fatalf("%d starts inside the cooldown, want 3", len(calls))
	}
	r.advance(31 * time.Second)
	r.starter.setErr(nil)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 4 || !strings.Contains(calls[3].text, "Raise the day cap?") || wakeCursorOf(t, r.s, "sf/wake") < third {
		t.Fatalf("the retry after the cooldown = %+v", calls)
	}
}
