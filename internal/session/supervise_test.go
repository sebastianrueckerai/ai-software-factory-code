package session_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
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
func feed(s *factoryd.Supervisor, at time.Time, evs ...harness.Event) *factoryd.Trip {
	for _, ev := range evs {
		if trip := s.Event(ev, at); trip != nil {
			return trip
		}
	}
	return nil
}

func wantTrip(t *testing.T, what string, trip *factoryd.Trip, kind factoryd.TripKind) {
	t.Helper()
	if trip == nil || trip.Kind != kind {
		t.Fatalf("%s: trip = %+v, want %s", what, trip, kind)
	}
}

func wantQuiet(t *testing.T, what string, trip *factoryd.Trip) {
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
		wantTrip(t, "the call open past its bound", s2.Tick(supAt(15)), factoryd.TripNoProgress)
		wantTrip(t, "silence", s.Tick(supAt(5)), factoryd.TripNoProgress)
	})

	t.Run("wall clock: the cap spans the task's sessions", func(t *testing.T) {
		cfg := factoryd.SupervisorConfig{NoProgressAfter: time.Hour, WallClockCap: 30 * time.Minute, RepetitionEvents: 100}
		s, err := factoryd.NewSupervisor(cfg, supStart, supAt(25))
		if err != nil {
			t.Fatal(err)
		}
		wantQuiet(t, "before the task's cap", s.Tick(supAt(29)))
		wantTrip(t, "the task's cap, 25 minutes into a later session", s.Tick(supAt(30)), factoryd.TripWallClock)
	})

	t.Run("repetition: tool calls without a file change", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.RepetitionEvents = 3 })
		wantQuiet(t, "two calls", feed(s, supStart, supRead("a"), supRead("b")))
		wantQuiet(t, "a file change", feed(s, supStart, supFile("a.go", "h1")))
		wantQuiet(t, "two calls after it", feed(s, supStart, supRead("c"), supRead("d")))
		wantTrip(t, "the third call without a change", feed(s, supStart, supRead("e")), factoryd.TripRepetition)
	})

	t.Run("same failure: the same normalised failure in a row", func(t *testing.T) {
		s := supervisor(t, nil)
		fail := func(at string) harness.Event {
			return supCmd("sh scripts/loopcheck.sh", 1, "loopcheck: FAIL at "+at+" (took 12ms)\nexpected the impossible")
		}
		wantQuiet(t, "two failures", feed(s, supStart, supDiff("diff", 0, 0), fail("10:00:01"), supFile("a.go", "h1"), fail("10:00:09")))
		wantTrip(t, "the third, whose clock differs, after a shell edit", feed(s, supStart, supDiff("diff", 1, 0), fail("10:01:30")), factoryd.TripSameFailure)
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
		var last *factoryd.Trip
		for range 4 {
			last = feed(s, supStart, supTool("read", a), supTool("grep", a))
			if last != nil {
				break
			}
		}
		wantTrip(t, "four more after the nudge", last, factoryd.TripSameCall)
	})

	t.Run("flip flop: a failing check fails again after a file returned to an earlier content", func(t *testing.T) {
		const check = "go test ./..."
		s := supervisor(t, nil)
		wantQuiet(t, "the first failure, A, B and A again", feed(s, supStart,
			supCmd(check, 1, "FAIL: TestLinks"), supFile("x.go", "A"), supFile("x.go", "B"), supFile("x.go", "A")))
		trip := feed(s, supStart, supCmd(check, 1, "FAIL: TestLinks"))
		wantTrip(t, "the refail after the return", trip, factoryd.TripFlipFlop)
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
		wantTrip(t, "the 15th change without growth", feed(s, supStart, supFile("x.go", "h15")), factoryd.TripChurn)
	})

	t.Run("no write: an agent event five minutes after the last write", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoWriteAfter = 0 })
		wantQuiet(t, "the write", s.Event(supFile("main.go", "h1"), supAt(2)))
		wantQuiet(t, "a model call under five minutes", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(6.9)))
		wantTrip(t, "a model call past five minutes", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(7.1)), factoryd.TripNoWrite)
	})

	t.Run("a report session writes no file: repetition and no write do not apply", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) {
			c.RepetitionEvents, c.NoWriteAfter, c.ReadOnly, c.WallClockCap = 3, time.Minute, true, 20*time.Minute
		})
		for i := range 9 {
			wantQuiet(t, "a read", s.Event(supRead(fmt.Sprint("f", i)), supAt(float64(i))))
		}
		wantTrip(t, "the cap", s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(20)), factoryd.TripWallClock)
	})

	t.Run("spend without a push: past the share of what the card had left, once", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoPushSpend = 0.6 })
		wantQuiet(t, "58 percent", s.Spent(2.9, 5))
		trip := s.Spent(3.1, 5)
		wantTrip(t, "62 percent", trip, factoryd.TripSpendNoPush)
		s.Resume(supAt(1))
		wantQuiet(t, "a second trip in the session", s.Spent(4.9, 5))
		s = supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoPushSpend = 0.6 })
		wantQuiet(t, "a push", s.Event(harness.Event{Kind: harness.EventPushed, Detail: map[string]any{"commit": "c1"}}, supAt(1)))
		wantQuiet(t, "spend after a push", s.Spent(4.9, 5))
	})

	t.Run("size: the card's diff past the line bound, once", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.SizeLines = 600 })
		wantQuiet(t, "600 lines", s.Event(supDiff("card_diff", 300, 300), supAt(1)))
		wantTrip(t, "610 lines", s.Event(supDiff("card_diff", 450, 160), supAt(2)), factoryd.TripSize)
		s.Resume(supAt(3))
		wantQuiet(t, "past the bound again", s.Event(supDiff("card_diff", 600, 300), supAt(4)))
	})

	t.Run("cheap cap: a start-rung session without a push climbs at the cap", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.CheapCap = 8 * time.Minute })
		wantQuiet(t, "before the cap", s.Tick(supAt(7.9)))
		wantTrip(t, "at the cap", s.Tick(supAt(8)), factoryd.TripCheapCap)
		s = supervisor(t, func(c *factoryd.SupervisorConfig) { c.CheapCap = 8 * time.Minute })
		wantQuiet(t, "a push", s.Event(harness.Event{Kind: harness.EventPushed, Detail: map[string]any{"commit": "c1"}}, supAt(3)))
		wantQuiet(t, "the cap after a push", s.Tick(supAt(9)))
	})

	t.Run("a trip is sticky until a continue", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoProgressAfter = time.Minute })
		first := s.Tick(supAt(1))
		wantTrip(t, "the stall", first, factoryd.TripNoProgress)
		if again := s.Event(harness.Event{Kind: harness.EventModelCall}, supAt(3)); again != first {
			t.Fatalf("a later event changed the verdict: %+v", again)
		}
	})
}

func TestARepeatedCallIsNudgedAndTheThirdNudgeWithoutNewContentEndsTheSession(t *testing.T) {
	s := supervisor(t, nil)
	nudge := func(ev harness.Event) *factoryd.Trip {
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
	wantTrip(t, "nudge 4, three since the last new content", trip, factoryd.TripLoop)
	if again := s.Event(supRead("/w/d.go"), supStart); again != trip {
		t.Fatalf("after the trip: %+v, want the sticky loop trip", again)
	}

	ro := supervisor(t, func(c *factoryd.SupervisorConfig) { c.ReadOnly = true })
	for _, p := range []string{"/w/a.go", "/w/b.go", "/w/c.go"} {
		wantQuiet(t, "a report session's nudge", func() *factoryd.Trip {
			wantQuiet(t, "three reads", feed(ro, supStart, supRead(p), supRead(p), supRead(p)))
			n := ro.TakeNudge()
			if n == nil {
				t.Fatal("no nudge")
			}
			return ro.NudgeSent(*n)
		}())
	}
}

func TestATripAfterTheSupervisorsMessageWithNoWriteSinceIsStuck(t *testing.T) {
	cfg := func(c *factoryd.SupervisorConfig) { c.RepetitionEvents, c.CheckIn = 2, 45*time.Minute }
	s := supervisor(t, cfg)
	wantTrip(t, "the first trip", feed(s, supAt(1), supRead("a"), supRead("b")), factoryd.TripRepetition)
	s.Messaged(supAt(2))
	wantTrip(t, "the scheduled check-in after the message", s.Tick(supAt(45)), factoryd.TripCheckIn)
	s.Resume(supAt(45))
	trip := feed(s, supAt(46), supRead("c"), supRead("d"))
	wantTrip(t, "a repetition with no write since the message", trip, factoryd.TripRepetition)
	if trip.Stuck == "" {
		t.Fatal("the trip is not marked stuck")
	}

	s = supervisor(t, cfg)
	feed(s, supAt(1), supRead("a"), supRead("b"))
	s.Messaged(supAt(1))
	wantQuiet(t, "a write", s.Event(supFile("a.go", "1"), supAt(2)))
	trip = feed(s, supAt(3), supRead("c"), supRead("d"))
	wantTrip(t, "a repetition after a write", trip, factoryd.TripRepetition)
	if trip.Stuck != "" {
		t.Fatalf("a trip after a write is stuck: %q", trip.Stuck)
	}
}

func TestAPersonsReplanAndHoldStopTheSessionDecidedAndTheAgentsCutGoesToTheCheckin(t *testing.T) {
	s := supervisor(t, nil)
	wantTrip(t, "a replan", s.AgentAsk(factoryd.AgentAsk{Kind: factoryd.AskReplan, Reason: "replanned by ana: two parts"}), factoryd.TripReplan)
	s = supervisor(t, nil)
	wantTrip(t, "a hold", s.AgentAsk(factoryd.AgentAsk{Kind: factoryd.AskHold, Reason: "held by sebastian: out of the way"}), factoryd.TripHold)
	s = supervisor(t, nil)
	wantTrip(t, "the agent's cut", s.AgentAsk(factoryd.AgentAsk{Kind: factoryd.AskCut, Reason: "too big", Parts: []string{"one", "two"}}), factoryd.TripAgentCut)
}
