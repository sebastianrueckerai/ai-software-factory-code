package ladder_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// TestAHumansRoomIsRefusedPastTheMonthAndOnUnreadLimits: a card that spent
// 1.00 EUR in its one session and has 0.50 EUR left prices a session's worth at 1.00 EUR, so a
// month with 1.20 EUR left pays for one, and a room whose limits could not
// be read is not weighed at all.
func TestAHumansRoomIsRefusedPastTheMonthAndOnUnreadLimits(t *testing.T) {
	extend := func(args map[string]any) factoryd.Resolution {
		return factoryd.Resolution{Action: factoryd.ActExtend, Args: args}
	}
	f := doorFacts()
	f.LeftEUR = 0.5
	if got := factoryd.HumanRefusal(f, extend(map[string]any{"sessions": 2})); got != "" {
		t.Fatalf("a room within the month = %q, want it taken", got)
	}
	f.MonthLeftEUR = 1.20
	got := factoryd.HumanRefusal(f, extend(map[string]any{"sessions": 2}))
	if !strings.Contains(got, "1.20 EUR left this month, which pays for 1 session's worth") {
		t.Errorf("two sessions with 1.20 EUR left = %q, want it naming the one session the month pays", got)
	}
	f.MonthLeftEUR = -3
	got = factoryd.HumanRefusal(f, extend(map[string]any{"sessions": 1}))
	if !strings.Contains(got, "0.00 EUR left this month, which pays for no session's worth") {
		t.Errorf("an overspent month = %q, want it naming that no session is paid", got)
	}
	if got := factoryd.HumanRefusal(f, extend(map[string]any{"sessions": 1, "money": false})); got != "" {
		t.Errorf("a room without money in an overspent month = %q, want it taken", got)
	}

	cfg := doorFacts()
	cfg.Partial = []string{"config"}
	if got := factoryd.HumanRefusal(cfg, extend(map[string]any{"sessions": 1, "money": false})); !strings.Contains(got, "could not be read") {
		t.Errorf("a room with the card's config unread = %q, want it refused as unread", got)
	}
	floor := doorFacts()
	floor.Partial = []string{"floor"}
	if got := factoryd.HumanRefusal(floor, extend(map[string]any{"sessions": 1})); !strings.Contains(got, "could not be read") {
		t.Errorf("a room with money and the floor unread = %q, want it refused as unread", got)
	}
	if got := factoryd.HumanRefusal(floor, extend(map[string]any{"sessions": 1, "money": false})); got != "" {
		t.Errorf("a room without money with the floor unread = %q, want it taken", got)
	}
}

// TestAnExtendIsNotOfferedAgainWhereTheLastDrawBoughtNothing: a draw at 10:04
// that no push, new head, new checks or new finding followed bought nothing,
// so the deciders below the human are not offered another until something
// moved.
func TestAnExtendIsNotOfferedAgainWhereTheLastDrawBoughtNothing(t *testing.T) {
	at := time.Date(2026, 11, 3, 10, 4, 0, 0, time.UTC)
	stuck := doorFacts()
	stuck.Kind, stuck.Attempts, stuck.LastDrawAt = factoryd.CaseSessionCap, 3, &at
	stuck.DrawHead, stuck.DrawChecks, stuck.DrawFindings = stuck.Head, stuck.Checks, stuck.Findings
	for _, rung := range []int{1, 2} {
		if got := offeredNames(stuck, rung); slices.Contains(got, factoryd.ActExtend) {
			t.Errorf("rung %d is offered %v after a draw that bought nothing, want no extend", rung, got)
		}
	}
	moved := stuck
	moved.PushedSinceDraw = true
	if got := offeredNames(moved, 2); !slices.Contains(got, factoryd.ActExtend) {
		t.Errorf("rung 2 after a push is offered %v, want the extend", got)
	}
}
