package ladder_test

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The room the card has and the raises that make room for n more sessions'
// worth: the starts and the agent time are rounded to whole minutes, the
// money is left out when money is false, a tight budget binds the count
// before the starts, and the ceiling caps the limit.
func TestRoomForGivesTheRaisesTheCaseNeeds(t *testing.T) {
	m := time.Minute
	half := factoryd.CaseFacts{SessionCap: 4, Attempts: 2, AgentTimeS: 1800, AgentTimeCapS: 3600}
	t.Run("ahead of time, no money", func(t *testing.T) {
		r := factoryd.RoomFor(half, 1, false)
		if r.StartsLeft != 2 || r.TimeLeft != 30*m || r.Est.Time != 15*m || r.Est.EUR != 0 {
			t.Fatalf("the room's own state is %+v, want 2 starts left, 30 m of time and a 15 m estimate", r)
		}
		if r.Now != 2 || r.Starts != 1 || r.AgentTime != 15*m || r.EUR != 0 || r.Limit != 0 {
			t.Fatalf("the raises are %+v, want one start and 15 m, no money", r)
		}
	})
	t.Run("money ahead, nothing to raise", func(t *testing.T) {
		f := half
		f.SpentEUR, f.FloorEUR, f.LeftEUR, f.BudgetEUR = 2, 0.5, 5, 3
		r := factoryd.RoomFor(f, 1, true)
		if r.Est.EUR != 1.0 {
			t.Fatalf("the estimate is %v, want the last two sessions' average 1.00", r.Est.EUR)
		}
		if r.Now != 2 || r.Starts != 1 || r.AgentTime != 15*m || r.EUR != 0 || r.Limit != 0 {
			t.Fatalf("the raises are %+v, want the standing room alone", r)
		}
	})
	t.Run("money tight, the count binds first", func(t *testing.T) {
		f := half
		f.SpentEUR, f.FloorEUR, f.LeftEUR, f.BudgetEUR = 2, 0.5, 1.5, 3
		r := factoryd.RoomFor(f, 1, true)
		if r.Now != 1 || r.Starts != 0 || r.AgentTime != 0 {
			t.Fatalf("the raises are %+v, want the count cut to 1 before any raise", r)
		}
		if r.EUR != 0.5 || r.Limit != 3.5 {
			t.Fatalf("the money is %v of %v, want 0.50 asked and the limit 3.50", r.EUR, r.Limit)
		}
	})
	t.Run("the ceiling caps the limit", func(t *testing.T) {
		f := half
		f.SpentEUR, f.FloorEUR, f.LeftEUR, f.BudgetEUR, f.CeilingEUR = 2, 0.5, 1.5, 3, 7
		if r := factoryd.RoomFor(f, 1, true); r.EUR != 0.5 || r.Limit != 0 {
			t.Fatalf("the limit is %v of %v, want the raise 0.50 and the limit at the ceiling 0", r.EUR, r.Limit)
		}
	})
	t.Run("the guard carries the readout", func(t *testing.T) {
		f := half
		f.SpentEUR, f.FloorEUR, f.LeftEUR, f.BudgetEUR = 2, 0.5, 1.5, 3
		shown := factoryd.RoomFor(f, 1, true).Shown()
		want := map[string]string{"shown_now": "1", "shown_starts": "0", "shown_agent_time_s": "0", "shown_eur": "0.50", "shown_limit": "3.50"}
		if !reflect.DeepEqual(shown, want) {
			t.Fatalf("the readout is %v, want exactly the guard's %v", shown, want)
		}
	})
}

// Before the first session the estimate is a quarter of the class's own
// time, never under the floor session, and the money its opening floor.
func TestSessionEstimateBeforeTheFirstSession(t *testing.T) {
	got := factoryd.SessionEstimate(factoryd.CaseFacts{AgentTimeCapS: 3600, OwnTimeS: 3600, FloorEUR: 0.80})
	if got.Time != factoryd.AnswerSlice(time.Hour) || got.FromSessions != 0 || got.EUR != 0.80 {
		t.Fatalf("the estimate is %+v, want a quarter of the class's time at the opening floor", got)
	}
	// EstimateTime takes the last sessions' average once one ran
	if per := factoryd.EstimateTime(20*time.Minute, 2, time.Hour); per != 10*time.Minute {
		t.Fatalf("EstimateTime = %v, want the 20 m of two sessions' average", per)
	}
}

// SessionRoom rounds to whole minutes and never asks past what is left.
func TestSessionRoomRoundsMinutesUp(t *testing.T) {
	now, starts, agent := factoryd.SessionRoom(1, 10*time.Minute, 14*time.Minute+30*time.Second, math.MaxInt, 1)
	if now != 0 || starts != 0 || agent != 5*time.Minute {
		t.Fatalf("SessionRoom = %d, %d, %v; want the session cut to none and 5 m raised", now, starts, agent)
	}
	// with no starts left, the raise comes as a start alone
	now, starts, agent = factoryd.SessionRoom(0, 18*time.Minute, 14*time.Minute, math.MaxInt, 1)
	if now != 0 || starts != 1 || agent != 0 {
		t.Fatalf("SessionRoom = %d, %d, %v; want one start and no time raise", now, starts, agent)
	}
}
