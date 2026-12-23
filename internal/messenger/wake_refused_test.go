package messenger_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// A wake the console refuses because the chat is at its budget is held as a
// refused one. No card is filed and the cooldown is marked, and once the chat
// is funded the pass after the cooldown wakes the same turn.
func TestAWakeAStoppedChatRefusesIsHeldUntilFunded(t *testing.T) {
	for _, tc := range []struct {
		name, birth, text string
		cause             func(t *testing.T, r *wakeRig) int64
	}{
		{"a climbed case", kernel.EventCaseClimbed, "Use a replica?", func(t *testing.T, r *wakeRig) int64 {
			return wakeClimb(t, r.s, "sf/wake", "t-1", "Use a replica?")
		}},
		{"a watched card", factoryd.WakeCard, "The watched card t-1 ended", func(t *testing.T, r *wakeRig) int64 {
			conv, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
				t.Fatal(err)
			}
			return wakeMove(t, r.s, "sf/wake", "t-1", kernel.ViaFactoryd)
		}},
		{"a timer", factoryd.WakeTimer, "Timer: Check the build.", func(t *testing.T, r *wakeRig) int64 {
			conv, err := r.s.NewConversation(t.Context(), "sf/wake", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, r.clock.Add(-time.Minute), "Check the build.", "", "time"); err != nil {
				t.Fatal(err)
			}
			return 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := wakeNewRig(t, nil)
			r.starter.setErr(fmt.Errorf("the chat of wake-proj stands at its budget of 15.00 EUR: %w", messenger.ErrChatUnfunded))
			id := tc.cause(t, r)
			due := func() int {
				timers, err := r.s.DueChatTimers(t.Context(), "sf/wake", *r.clock)
				if err != nil {
					t.Fatal(err)
				}
				return len(timers)
			}
			timers := due()
			for i := range 2 {
				r.drain(t)
				var cards int
				if err := r.s.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM tasks`).Scan(&cards); err != nil {
					t.Fatal(err)
				}
				if calls := r.starter.recorded(); len(calls) != 1 || cards != 0 || due() != timers ||
					!slices.Contains(wakeKeys(t, r.s, "sf/wake"), "cooldown") || id > 0 && wakeCursorOf(t, r.s, "sf/wake") >= id {
					t.Fatalf("pass %d: wakes %+v, %d cards, %d due timers of %d, marks %v, cursor %d of the cause %d; want the one refused wake, "+
						"no card, the timer kept, the cooldown and the cursor behind", i+1, calls, cards, due(), timers,
						wakeKeys(t, r.s, "sf/wake"), wakeCursorOf(t, r.s, "sf/wake"), id)
				}
			}
			r.advance(61 * time.Second)
			r.starter.setErr(nil)
			r.drain(t)
			if calls := r.starter.recorded(); len(calls) != 2 || calls[1].birth != tc.birth || !strings.Contains(calls[1].text, tc.text) ||
				due() != 0 || wakeCursorOf(t, r.s, "sf/wake") < id {
				t.Fatalf("the funded chat's pass: wakes %+v, %d due timers, cursor %d; want the %s wake, no timer, the cursor past %d",
					calls, due(), wakeCursorOf(t, r.s, "sf/wake"), tc.birth, id)
			}
		})
	}
}
