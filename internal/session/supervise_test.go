package session_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

var supStart = time.Unix(0, 0)

func supAt(m float64) time.Time { return supStart.Add(time.Duration(m * float64(time.Minute))) }

func supervisor(t *testing.T, mutate func(*factoryd.SupervisorConfig)) *factoryd.Supervisor {
	t.Helper()
	cfg := factoryd.SupervisorConfig{NoProgressAfter: 10 * time.Hour, WallClockCap: 100 * time.Hour, RepetitionEvents: 1000, NoWriteAfter: 100 * time.Hour}
	if mutate != nil {
		mutate(&cfg)
	}
	s, err := factoryd.NewSupervisor(cfg, supStart, supStart)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func supCmd(command string, exit int, output string) harness.Event {
	return harness.Event{Kind: harness.EventCommand, Detail: map[string]any{"command": command, "exit": float64(exit), "output": output}}
}

func supTool(tool string, args map[string]any) harness.Event {
	return harness.Event{Kind: harness.EventToolCall, Detail: map[string]any{"tool": tool, "status": "completed", "args": args}}
}

func supRead(path string) harness.Event { return supTool("read", map[string]any{"filePath": path}) }

func supFile(path, sha string) harness.Event {
	return harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": path, "sha256": sha}}
}

func supDiff(key string, ins, del int) harness.Event {
	return harness.Event{Kind: harness.EventCheckpoint, Detail: map[string]any{key: map[string]any{"files": float64(1), "insertions": float64(ins), "deletions": float64(del)}}}
}

// feed sends the events at one instant and returns the first trip.
func feed(s *factoryd.Supervisor, at time.Time, evs ...harness.Event) *sessionfacts.Trip {
	for _, ev := range evs {
		if trip := s.Event(ev, at); trip != nil {
			return trip
		}
	}
	return nil
}

func wantTrip(t *testing.T, what string, trip *sessionfacts.Trip, kind sessionfacts.TripKind) {
	t.Helper()
	if trip == nil || trip.Kind != kind {
		t.Fatalf("%s: trip = %+v, want %s", what, trip, kind)
	}
}

func wantQuiet(t *testing.T, what string, trip *sessionfacts.Trip) {
	t.Helper()
	if trip != nil {
		t.Fatalf("%s tripped: %+v", what, trip)
	}
}

func TestEachDetectorTripsOnItsEvidenceAndAnOpenCallHoldsTheStall(t *testing.T) {
	t.Run("no progress: silence trips, an open call holds it up to its bound", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) {
			c.NoProgressAfter, c.OpenCallBound = 5*time.Minute, 15*time.Minute
		})
		wantQuiet(t, "silence under the bound", s.Tick(supAt(4.9)))
		s2 := supervisor(t, func(c *factoryd.SupervisorConfig) {
			c.NoProgressAfter, c.OpenCallBound = 5*time.Minute, 15*time.Minute
		})
		wantQuiet(t, "the call start", s2.Event(harness.Event{Kind: harness.EventToolRunning, Detail: map[string]any{"call_id": "c1", "tool": "bash"}}, supStart))
		wantQuiet(t, "a stall under an open call", s2.Tick(supAt(14)))
		wantTrip(t, "the call open past its bound", s2.Tick(supAt(15)), sessionfacts.TripNoProgress)
		wantTrip(t, "silence", s.Tick(supAt(5)), sessionfacts.TripNoProgress)
	})

	t.Run("no progress: a model step is alive while its stream delivers", func(t *testing.T) {
		bounds := func(c *factoryd.SupervisorConfig) {
			c.NoProgressAfter, c.OpenCallBound, c.ModelCallBound = 5*time.Minute, 15*time.Minute, 20*time.Minute
		}
		modelRunning := harness.Event{Kind: harness.EventModelRunning}
		wantDetail := func(trip *sessionfacts.Trip, want string) {
			t.Helper()
			if trip.Detail != want {
				t.Fatalf("detail = %q, want %q", trip.Detail, want)
			}
		}

		// the measured call: 24 minutes of reasoning, a delta at least every minute, holds the stall
		// past the 23 minutes the old clock bound gave it, and its end is no stall
		s := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s.Event(modelRunning, supStart))
		for m := 1.0; m <= 24; m++ {
			s.Alive(supAt(m), false)
			wantQuiet(t, "a step that streams", s.Tick(supAt(m+0.5)))
		}
		wantQuiet(t, "the step's end at 24.2", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(24.2)))

		s2 := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s2.Event(modelRunning, supStart))
		wantQuiet(t, "4.9 minutes with no delta", s2.Tick(supAt(4.9)))
		trip := s2.Tick(supAt(5))
		wantTrip(t, "5 minutes with no delta", trip, sessionfacts.TripNoProgress)
		wantDetail(trip, "no harness events for 5m0s, a model call open for 5m0s that streamed nothing since it started")

		s3 := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s3.Event(modelRunning, supStart))
		s3.Alive(supAt(4), false)
		s3.Alive(supAt(8), false)
		wantQuiet(t, "4.9 minutes after the last delta", s3.Tick(supAt(12.9)))
		trip = s3.Tick(supAt(13))
		wantTrip(t, "5 minutes after the last delta", trip, sessionfacts.TripNoProgress)
		wantDetail(trip, "no harness events for 5m0s, a model call open for 13m0s whose stream's last delta came 5m0s ago")

		// a tool call's arguments stream with no delta: their start holds the stall up to the bound
		s4 := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s4.Event(modelRunning, supStart))
		s4.Alive(supAt(1), true)
		wantQuiet(t, "arguments for 19.9 minutes", s4.Tick(supAt(20.9)))
		trip = s4.Tick(supAt(21))
		wantTrip(t, "arguments for 20 minutes", trip, sessionfacts.TripNoProgress)
		wantDetail(trip, "no harness events for 20m0s, a model call open for 21m0s whose tool call's arguments began 20m0s ago, past the 20m0s that a whole answer may last")

		// once the call runs, its own bound holds the stall, not the arguments'
		s5 := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s5.Event(modelRunning, supStart))
		s5.Alive(supAt(1), true)
		wantQuiet(t, "the call's start at 2", s5.Event(harness.Event{Kind: harness.EventToolRunning, Detail: map[string]any{"call_id": "c1", "tool": "bash"}}, supAt(2)))
		wantQuiet(t, "the call open for 14.9 minutes", s5.Tick(supAt(16.9)))
		trip = s5.Tick(supAt(17))
		wantTrip(t, "the call open for 15 minutes", trip, sessionfacts.TripNoProgress)
		wantDetail(trip, "no harness events for 15m0s, a bash call open for 15m0s")

		s6 := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s6.Event(modelRunning, supStart))
		wantQuiet(t, "the step's end at 6", s6.Event(harness.Event{Kind: harness.EventModelCall}, supAt(6)))
		wantQuiet(t, "4.9 minutes of silence after the step", s6.Tick(supAt(10.9)))
		wantTrip(t, "5 minutes of silence after the step", s6.Tick(supAt(11)), sessionfacts.TripNoProgress)
	})

	t.Run("wall clock: the cap spans the task's sessions", func(t *testing.T) {
		cfg := factoryd.SupervisorConfig{NoProgressAfter: time.Hour, WallClockCap: 30 * time.Minute, RepetitionEvents: 100}
		s, err := factoryd.NewSupervisor(cfg, supStart, supAt(25))
		if err != nil {
			t.Fatal(err)
		}
		wantQuiet(t, "before the task's cap", s.Tick(supAt(29)))
		wantTrip(t, "the task's cap, 25 minutes into a later session", s.Tick(supAt(30)), sessionfacts.TripWallClock)
	})

	t.Run("repetition: tool calls without a file change", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.RepetitionEvents = 3 })
		wantQuiet(t, "two calls", feed(s, supStart, supRead("a"), supRead("b")))
		wantQuiet(t, "a file change", feed(s, supStart, supFile("a.go", "h1")))
		wantQuiet(t, "two calls after it", feed(s, supStart, supRead("c"), supRead("d")))
		wantTrip(t, "the third call without a change", feed(s, supStart, supRead("e")), sessionfacts.TripRepetition)
	})

	t.Run("same failure: the same normalised failure in a row", func(t *testing.T) {
		s := supervisor(t, nil)
		fail := func(at string) harness.Event {
			return supCmd("sh scripts/loopcheck.sh", 1, "loopcheck: FAIL at "+at+" (took 12ms)\nexpected the impossible")
		}
		wantQuiet(t, "two failures", feed(s, supStart, supDiff("diff", 0, 0), fail("10:00:01"), supFile("a.go", "h1"), fail("10:00:09")))
		wantTrip(t, "the third, whose clock differs, after a shell edit", feed(s, supStart, supDiff("diff", 1, 0), fail("10:01:30")), sessionfacts.TripSameFailure)
	})

	t.Run("same call: the same arguments, whatever their key order", func(t *testing.T) {
		s := supervisor(t, nil)
		a := map[string]any{"filePath": "/w/a.go", "limit": float64(200)}
		b := map[string]any{"limit": float64(200), "filePath": "/w/a.go"}
		for range 3 {
			wantQuiet(t, "a repeat", feed(s, supStart, supTool("read", a), supTool("grep", a)))
		}
		trip := feed(s, supStart, supTool("read", b))
		if trip != nil {
			t.Fatalf("the fourth call tripped before its nudge: %+v", trip)
		}
		n := s.TakeNudge()
		if n == nil || n.Tool != "read" || n.Count != 4 {
			t.Fatalf("nudge = %+v, want read after 4", n)
		}
		wantQuiet(t, "the nudge's delivery", s.NudgeSent(*n))
		var last *sessionfacts.Trip
		for range 4 {
			last = feed(s, supStart, supTool("read", a), supTool("grep", a))
			if last != nil {
				break
			}
		}
		wantTrip(t, "four more after the nudge", last, sessionfacts.TripSameCall)
	})

	t.Run("flip flop: a failing check fails again after a file returned to an earlier content", func(t *testing.T) {
		const check = "go test ./..."
		s := supervisor(t, nil)
		wantQuiet(t, "the first failure, A, B and A again", feed(s, supStart,
			supCmd(check, 1, "FAIL: TestLinks"), supFile("x.go", "A"), supFile("x.go", "B"), supFile("x.go", "A")))
		trip := feed(s, supStart, supCmd(check, 1, "FAIL: TestLinks"))
		wantTrip(t, "the refail after the return", trip, sessionfacts.TripFlipFlop)
		if trip.Detail == "" {
			t.Fatal("the flip-flop trip names nothing")
		}
		s = supervisor(t, nil)
		wantQuiet(t, "a check that passes after the return", feed(s, supStart,
			supCmd(check, 1, "FAIL: TestLinks"), supFile("x.go", "A"), supFile("x.go", "B"), supFile("x.go", "A"), supCmd(check, 0, "ok"),
			supCmd(check, 1, "FAIL: TestLinks"), supCmd(check, 1, "FAIL: TestLinks"), supCmd(check, 1, "FAIL: TestLinks")))
	})

	t.Run("churn: changes without the diff growing", func(t *testing.T) {
		s := supervisor(t, nil)
		wantQuiet(t, "the first diff", feed(s, supStart, supDiff("diff", 10, 0)))
		for i := 1; i < 15; i++ {
			wantQuiet(t, "a change", feed(s, supStart, supFile("x.go", fmt.Sprint("h", i))))
			if i%5 == 0 {
				wantQuiet(t, "a diff of the same size", feed(s, supStart, supDiff("diff", 6, 4)))
			}
		}
		wantTrip(t, "the 15th change without growth", feed(s, supStart, supFile("x.go", "h15")), sessionfacts.TripChurn)
	})

	t.Run("no write: an agent event five minutes after the last write", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoWriteAfter = 0 })
		wantQuiet(t, "the write", s.Event(supFile("main.go", "h1"), supAt(2)))
		wantQuiet(t, "a model call under five minutes", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(6.9)))
		wantTrip(t, "a model call past five minutes", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(7.1)), sessionfacts.TripNoWrite)
	})

	t.Run("a report session writes no file: repetition and no write do not apply", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) {
			c.RepetitionEvents, c.NoWriteAfter, c.ReadOnly, c.WallClockCap = 3, time.Minute, true, 20*time.Minute
		})
		for i := range 9 {
			wantQuiet(t, "a read", s.Event(supRead(fmt.Sprint("f", i)), supAt(float64(i))))
		}
		wantTrip(t, "the cap", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(20)), sessionfacts.TripWallClock)
	})

	t.Run("spend without a push: past the share of what the card had left, once", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoPushSpend = 0.6 })
		wantQuiet(t, "58 percent", s.Spent(2.9, 5))
		trip := s.Spent(3.1, 5)
		wantTrip(t, "62 percent", trip, sessionfacts.TripSpendNoPush)
		s.Resume(supAt(1))
		wantQuiet(t, "a second trip in the session", s.Spent(4.9, 5))
		s = supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoPushSpend = 0.6 })
		wantQuiet(t, "a push", s.Event(harness.Event{Kind: harness.EventPushed, Detail: map[string]any{"commit": "c1"}}, supAt(1)))
		wantQuiet(t, "spend after a push", s.Spent(4.9, 5))
	})

	t.Run("cheap cap: a start-rung session without a push climbs at the cap", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.CheapCap = 8 * time.Minute })
		wantQuiet(t, "before the cap", s.Tick(supAt(7.9)))
		wantTrip(t, "at the cap", s.Tick(supAt(8)), sessionfacts.TripCheapCap)
		s = supervisor(t, func(c *factoryd.SupervisorConfig) { c.CheapCap = 8 * time.Minute })
		wantQuiet(t, "a push", s.Event(harness.Event{Kind: harness.EventPushed, Detail: map[string]any{"commit": "c1"}}, supAt(3)))
		wantQuiet(t, "the cap after a push", s.Tick(supAt(9)))
	})

	t.Run("cheap cap: the time a check runs counts toward no cap", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) {
			c.CheapCap = 8 * time.Minute
			c.Check = func(command string) bool { return command == "bash check" }
		})
		wantQuiet(t, "a check starts at 1", s.Event(harness.Event{Kind: harness.EventToolRunning,
			Detail: map[string]any{"call_id": "c1", "tool": "bash", "args": map[string]any{"command": "bash check"}}}, supAt(1)))
		wantQuiet(t, "at 8.5 with the check running since 1: 1 minute ran", s.Tick(supAt(8.5)))
		wantQuiet(t, "the check ends at 9 after 8 minutes", s.Event(harness.Event{Kind: harness.EventCommand,
			Detail: map[string]any{"call_id": "c1", "command": "bash check", "exit": float64(0), "duration_ms": float64(8 * 60000)}}, supAt(9)))
		wantQuiet(t, "at 15.9: 7.9 minutes ran", s.Tick(supAt(15.9)))
		wantTrip(t, "at 16: 8 minutes ran", s.Tick(supAt(16)), sessionfacts.TripCheapCap)
	})

	t.Run("cheap cap: the turn's end holds it until the next model step starts", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.CheapCap = 8 * time.Minute })
		wantQuiet(t, "the step's start at 7.9", s.Event(harness.Event{Kind: harness.EventModelRunning}, supAt(7.9)))
		wantQuiet(t, "the step's end on stop at the cap", s.Event(harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": "stop"}}, supAt(8)))
		wantQuiet(t, "at 30, the cap due and the turn ended: the worker's check and push run", s.Tick(supAt(30)))
		wantTrip(t, "the next step's start", s.Event(harness.Event{Kind: harness.EventModelRunning}, supAt(30)), sessionfacts.TripCheapCap)
	})

	t.Run("a trip is sticky until a continue", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoProgressAfter = time.Minute })
		first := s.Tick(supAt(1))
		wantTrip(t, "the stall", first, sessionfacts.TripNoProgress)
		if again := s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(3)); again != first {
			t.Fatalf("a later event changed the verdict: %+v", again)
		}
	})
}

func TestARepeatedCallIsNudgedAndTheThirdNudgeWithoutNewContentEndsTheSession(t *testing.T) {
	s := supervisor(t, nil)
	nudge := func(ev harness.Event) *sessionfacts.Trip {
		t.Helper()
		wantQuiet(t, "three identical calls", feed(s, supStart, ev, ev, ev))
		n := s.TakeNudge()
		if n == nil {
			t.Fatalf("no nudge after three of %v", ev.Detail)
		}
		return s.NudgeSent(*n)
	}
	wantQuiet(t, "nudge 1", nudge(supRead("/w/a.go")))
	wantQuiet(t, "new file content", feed(s, supStart, supFile("a_test.go", "h1")))
	wantQuiet(t, "nudge 2", nudge(supRead("/w/b.go")))
	wantQuiet(t, "nudge 3", nudge(supCmd("go vet ./...", 1, "vet: x")))
	trip := nudge(supRead("/w/c.go"))
	wantTrip(t, "nudge 4, three since the last new content", trip, sessionfacts.TripLoop)
	if again := s.Event(supRead("/w/d.go"), supStart); again != trip {
		t.Fatalf("after the trip: %+v, want the sticky loop trip", again)
	}

	ro := supervisor(t, func(c *factoryd.SupervisorConfig) { c.ReadOnly = true })
	for _, p := range []string{"/w/a.go", "/w/b.go", "/w/c.go"} {
		wantQuiet(t, "a report session's nudge", func() *sessionfacts.Trip {
			wantQuiet(t, "three reads", feed(ro, supStart, supRead(p), supRead(p), supRead(p)))
			n := ro.TakeNudge()
			if n == nil {
				t.Fatal("no nudge")
			}
			return ro.NudgeSent(*n)
		}())
	}
}

func TestAPersonsReplanAndHoldStopTheSessionDecidedAndTheAgentsCutGoesToTheCheckin(t *testing.T) {
	s := supervisor(t, nil)
	wantTrip(t, "a replan", s.AgentAsk(cases.AgentAsk{Kind: cases.AskReplan, Reason: "replanned by ana: two parts"}), sessionfacts.TripReplan)
	s = supervisor(t, nil)
	wantTrip(t, "a hold", s.AgentAsk(cases.AgentAsk{Kind: cases.AskHold, Reason: "held by sebastian: out of the way"}), sessionfacts.TripHold)
	s = supervisor(t, nil)
	wantTrip(t, "the agent's cut", s.AgentAsk(cases.AgentAsk{Kind: cases.AskCut, Reason: "too big", Parts: []string{"one", "two"}}), sessionfacts.TripAgentCut)
}

// The scheduled check-in trips at each multiple of check_in counted from
// the task's start, none in the first ten minutes, and waits while a step
// is in flight: a model step or a tool call still running shows nothing of
// its outcome yet. A step past its bound trips the stall instead.
func TestTheScheduledCheckInWaitsForAStepInFlight(t *testing.T) {
	every45 := func(c *factoryd.SupervisorConfig) { c.CheckIn = 45 * time.Minute }

	t.Run("a coding session: at 45 and 90 minutes", func(t *testing.T) {
		s := supervisor(t, every45)
		wantQuiet(t, "44.9 minutes in", s.Tick(supAt(44.9)))
		wantTrip(t, "45 minutes in", s.Tick(supAt(45)), sessionfacts.TripCheckIn)
		s.Resume(supAt(46))
		wantQuiet(t, "89.9 minutes in", s.Tick(supAt(89.9)))
		wantTrip(t, "90 minutes in", s.Tick(supAt(90)), sessionfacts.TripCheckIn)
	})

	t.Run("a planner's report session: at 45 minutes, its reads no sign of trouble", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) {
			every45(c)
			c.ReadOnly, c.WallClockCap, c.NoWriteAfter = true, 4*time.Hour, 15*time.Minute
		})
		for m := 1.0; m < 45; m += 4 {
			wantQuiet(t, fmt.Sprintf("a read at %.0f minutes", m), feed(s, supAt(m), supRead(fmt.Sprintf("docs/%.0f.md", m))))
		}
		wantTrip(t, "45 minutes in", s.Tick(supAt(45)), sessionfacts.TripCheckIn)
	})

	t.Run("a model step open at the due time: the check-in comes at its end", func(t *testing.T) {
		s := supervisor(t, every45)
		wantQuiet(t, "the step's start at 40", s.Event(harness.Event{Kind: harness.EventModelRunning}, supAt(40)))
		wantQuiet(t, "45 minutes in, the step open", s.Tick(supAt(45)))
		wantQuiet(t, "50 minutes in, the step open", s.Tick(supAt(50)))
		wantTrip(t, "the step's end at 51", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(51)), sessionfacts.TripCheckIn)
		s.Resume(supAt(52))
		wantQuiet(t, "89.9 minutes in", s.Tick(supAt(89.9)))
		wantTrip(t, "90 minutes in", s.Tick(supAt(90)), sessionfacts.TripCheckIn)
	})

	t.Run("a tool call open at the due time: the check-in comes at its end", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { every45(c); c.OpenCallBound = 15 * time.Minute })
		wantQuiet(t, "the call's start at 44", s.Event(harness.Event{Kind: harness.EventToolRunning, Detail: map[string]any{"call_id": "c1", "tool": "bash"}}, supAt(44)))
		wantQuiet(t, "48 minutes in, the call open", s.Tick(supAt(48)))
		trip := feed(s, supAt(49), harness.Event{Kind: harness.EventCommand, Detail: map[string]any{"call_id": "c1", "command": "go test ./...", "exit": float64(0)}})
		wantTrip(t, "the call's end at 49", trip, sessionfacts.TripCheckIn)
	})

	t.Run("a model step that streams at the due time: the check-in comes at its end", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { every45(c); c.NoProgressAfter = 5 * time.Minute })
		wantQuiet(t, "the step's start at 40", s.Event(harness.Event{Kind: harness.EventModelRunning}, supAt(40)))
		for m := 41.0; m <= 59; m++ {
			s.Alive(supAt(m), false)
			wantQuiet(t, "the step streams past the due time", s.Tick(supAt(m+0.5)))
		}
		wantTrip(t, "the step's end at 60", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(60)), sessionfacts.TripCheckIn)
	})

	t.Run("a model step that never streams: the stall at its window, not the check-in", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { every45(c); c.NoProgressAfter = 5 * time.Minute })
		wantQuiet(t, "the step's start at 42", s.Event(harness.Event{Kind: harness.EventModelRunning}, supAt(42)))
		wantQuiet(t, "46.9 minutes in, the step quiet for 4.9", s.Tick(supAt(46.9)))
		wantTrip(t, "47 minutes in, the step quiet for 5", s.Tick(supAt(47)), sessionfacts.TripNoProgress)
	})
}

// The scheduled check-in also waits out the turn's end: the last model
// step finished on "stop", so guidance sent before the next model step
// starts has no agent to take. A step that ends on another reason holds
// nothing, and a session that hangs after its turn ended still trips the
// stall.
func TestTheScheduledCheckInWaitsOutTheTurnsEnd(t *testing.T) {
	every45 := func(c *factoryd.SupervisorConfig) { c.CheckIn = 45 * time.Minute }
	modelRunning := harness.Event{Kind: harness.EventModelRunning}
	stop := harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": "stop"}}
	toolCalls := harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": "tool-calls"}}
	turnEnd := func(t *testing.T, s *factoryd.Supervisor, at float64) {
		t.Helper()
		wantQuiet(t, "the step's start", s.Event(modelRunning, supAt(at-1)))
		wantQuiet(t, "the step's end on stop", s.Event(stop, supAt(at)))
	}

	t.Run("a due check-in trips nothing between the turn's end and the next step", func(t *testing.T) {
		s := supervisor(t, every45)
		turnEnd(t, s, 40)
		wantQuiet(t, "45 minutes in, the turn has ended", s.Tick(supAt(45)))
		wantQuiet(t, "60 minutes in, still nothing to guide", s.Tick(supAt(60)))
	})

	t.Run("a session that hangs after its turn ended trips the stall", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { every45(c); c.NoProgressAfter = 5 * time.Minute })
		turnEnd(t, s, 42)
		wantQuiet(t, "45 minutes in, the turn has ended", s.Tick(supAt(45)))
		wantTrip(t, "47 minutes in, five silent minutes", s.Tick(supAt(47)), sessionfacts.TripNoProgress)
	})

	t.Run("the turn runs again: the due check-in trips", func(t *testing.T) {
		s := supervisor(t, every45)
		turnEnd(t, s, 40)
		wantQuiet(t, "45 minutes in, the turn has ended", s.Tick(supAt(45)))
		wantQuiet(t, "the next step's start at 46", s.Event(modelRunning, supAt(46)))
		wantTrip(t, "its end on tool-calls with nothing in flight", s.Event(toolCalls, supAt(47)), sessionfacts.TripCheckIn)
		wantTrip(t, "the next tick", s.Tick(supAt(48)), sessionfacts.TripCheckIn)
	})

	t.Run("a step that ended on tool-calls holds nothing, as today", func(t *testing.T) {
		s := supervisor(t, every45)
		wantQuiet(t, "the step's start at 40", s.Event(modelRunning, supAt(40)))
		wantQuiet(t, "the step's end on tool-calls at 44", s.Event(toolCalls, supAt(44)))
		wantTrip(t, "45 minutes in", s.Tick(supAt(45)), sessionfacts.TripCheckIn)
	})
}

// A coding session that ended on a model call cut at its output limit,
// as the measured sessions' calls were after 1 output and 24575 reasoning
// tokens, trips whatever tool calls came before. The second measured
// session's shape: one read, a cut, the worker's message, a cut again. On
// small the next session runs on big, a model_switched naming the trip and
// what it measured, and the work the session's end pushed rides the
// outcome; on big the card asks with that measurement. A session whose
// last call was not cut is not tripped.
func TestASessionThatEndedOnACutClimbsOrAsks(t *testing.T) {
	const measured = "the session ended on a model call cut at its output limit of 24576 tokens; 2 of its 3 model calls were cut there"
	read := envLine(harness.Event{Kind: harness.EventToolCall, Detail: map[string]any{"tool": "read", "status": "completed", "args": map[string]any{"filePath": "internal/board/board.go"}}}) + "\n" +
		envLine(harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": "tool-calls", "tokens": map[string]any{"output": 34, "reasoning": 57}}}) + "\n"
	cut := envLine(harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": "length", "tokens": map[string]any{"output": 1, "reasoning": 24575}}}) + "\n"
	sentOn := envLine(harness.Event{Kind: harness.EventNote, Detail: map[string]any{"cut_message": "Your answer was cut at its output limit of 24576 tokens, so nothing of it is kept."}}) + "\n"
	stop := envLine(harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": "stop", "tokens": map[string]any{"output": 40}}}) + "\n"
	end := resultLine(false, `the agent's last model step finished on "length" after 1 output and 24575 reasoning tokens, not on "stop"`) + "\n"
	for _, c := range []struct {
		name, model, log string
		outcome          activityio.SessionOutcome
		trip, commit     string
		switched         string
	}{
		{"small, a read then two cuts", "factory/small", read + cut + sentOn + cut + end, activityio.OutcomeRetryStronger, "ended_on_cut", "",
			`{"from": "small", "reason": "` + measured + `", "session": "%s", "to": "big", "trip": "ended_on_cut"}`},
		{"small, its end pushed the work", "factory/small", read + cut + sentOn + cut + pushedLine("t1", "c1") + "\n" + end, activityio.OutcomeRetryStronger, "ended_on_cut", "c1",
			`{"from": "small", "reason": "` + measured + `", "session": "%s", "to": "big", "trip": "ended_on_cut"}`},
		{"small, a cut then a finished answer", "factory/small", cut + sentOn + read + stop + resultLine(true, "done") + "\n", activityio.OutcomeNoPush, "", "", ""},
		{"big, a read then two cuts", "factory/big", read + cut + sentOn + cut + end, activityio.OutcomeEscalate, "ended_on_cut", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.task(kernel.Task{ID: "t1", Status: "running", Objective: "write the board parser", Repository: repo, SHA: "abc123", BudgetEUR: 5, Track: "direct"})
			res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: c.model}, c.log)
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			if res.Outcome != c.outcome || res.Trip != c.trip || res.Commit != c.commit {
				t.Fatalf("outcome %s after trip %q at commit %q, want %s after %q at %q: %+v", res.Outcome, res.Trip, res.Commit, c.outcome, c.trip, c.commit, res)
			}
			if c.outcome == activityio.OutcomeEscalate {
				if want := "The session ended on a model call cut at its output limit of 24576 tokens; 2 of its 3 model calls were cut there."; !strings.HasPrefix(res.Reason, want) {
					t.Fatalf("the ask's reason %q, want it to open on %q", res.Reason, want)
				}
			}
			want := "{}"
			if c.switched != "" {
				want = fmt.Sprintf(c.switched, res.SessionID)
			}
			var switched string
			var same bool
			err = w.pg.DB().QueryRow(`SELECT detail::text, detail - 'minutes' = $1::jsonb FROM events WHERE task_id = 't1' AND kind = 'model_switched'`, want).Scan(&switched, &same)
			if c.switched == "" {
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("model_switched %s (%v), want none", switched, err)
				}
				return
			}
			if err != nil || !same {
				t.Fatalf("model_switched %s (%v), want %s", switched, err, want)
			}
		})
	}
}

// reattachActivity is the RunSession the test environment runs, by its
// workflow run and activity id: the one a retry of it takes over.
const reattachActivity = "default-test-run-id/0"

// A session the stopped factoryd detached from had climbed in place: the
// switch set the card's row to the stronger rung's alias. The retry
// reattaches to the pod on the model the row names, not the start model
// the activity's input still holds: no cheap cap arms again, so the
// session records no second model_switched however long it runs without a
// push, and its result and its end name the stronger model. The log ends
// without a result, so the session runs on without a push until the
// wall clock ends it, eight minutes in: the cheap cap's own mark.
func TestAReattachedSessionRunsOnTheModelItsRowNames(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "write the board parser", Repository: repo, SHA: "abc123", BudgetEUR: 5, Track: "direct"})
	// the stopped factoryd's session: its row on the start rung, the
	// switch to the stronger one, its record, its pod and the live row
	ctx := context.Background()
	if err := w.pg.InsertSession(ctx, kernel.Session{ID: "s1", TaskID: "t1", Model: "small"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.SetTaskModelAlias(ctx, "t1", "big"); err != nil {
		t.Fatal(err)
	}
	seedRecord(t, w, "s1")
	const pod = "/api/v1/namespaces/factory-agents-t1/pods/worker-s1"
	w.kube.Put(pod, `{"spec":{"containers":[{"name":"worker","env":[{"name":"REPO_SHA","value":"abc123"}]}]}}`)
	w.kube.SetPodStatus(pod, "Running", "127.0.0.1")
	began := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := w.pg.PutLiveSession(ctx, sessionfacts.LiveSession{TaskID: "t1", SessionID: "s1", Namespace: "factory-agents-t1", Pod: "worker-s1",
		MessageToken: "s1-token", Owner: "stopped-factoryd", Activity: reattachActivity, StartedAt: began, Deadline: began.Add(10 * time.Minute), Briefed: true}); err != nil {
		t.Fatal(err)
	}

	res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, changeLine()+commands(0, 3))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.SessionID != "s1" || res.Outcome != activityio.OutcomeWallClock || res.Model != "factory/big" {
		t.Fatalf("session %s ended %s on %s, want the reattached s1 ending on the wall clock on factory/big: %+v", res.SessionID, res.Outcome, res.Model, res)
	}
	var switched int
	if err := w.pg.DB().QueryRow(`SELECT count(*) FROM events WHERE task_id = 't1' AND kind = 'model_switched'`).Scan(&switched); err != nil {
		t.Fatal(err)
	}
	timeline, _ := w.store.Object("sessions/t1/timeline.jsonl")
	if switched != 0 || !strings.Contains(string(timeline), `"model":"factory/big"`) || strings.Contains(string(timeline), "factory/small") {
		t.Fatalf("%d model_switched rows and the timeline %s, want none and the end on factory/big", switched, timeline)
	}
}
