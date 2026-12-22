package session_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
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

	t.Run("no progress: a model step in flight holds the stall up to its own bound", func(t *testing.T) {
		bounds := func(c *factoryd.SupervisorConfig) {
			c.NoProgressAfter, c.OpenCallBound, c.ModelCallBound = 5*time.Minute, 15*time.Minute, 20*time.Minute
		}
		modelRunning := harness.Event{Kind: harness.EventModelRunning}
		s := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s.Event(modelRunning, supStart))
		wantQuiet(t, "a step reasoning for 5.9 minutes", s.Tick(supAt(5.9)))
		wantQuiet(t, "a step past the tool bound", s.Tick(supAt(19.9)))
		trip := s.Tick(supAt(20))
		wantTrip(t, "the step open past its bound", trip, sessionfacts.TripNoProgress)
		if want := "a model call open for 20m0s"; !strings.Contains(trip.Detail, want) {
			t.Fatalf("detail = %q, want it to hold %q", trip.Detail, want)
		}

		s2 := supervisor(t, bounds)
		wantQuiet(t, "the step's start", s2.Event(modelRunning, supStart))
		wantQuiet(t, "the step's end at 6", s2.Event(harness.Event{Kind: harness.EventModelCall}, supAt(6)))
		wantQuiet(t, "4.9 minutes of silence after the step", s2.Tick(supAt(10.9)))
		wantTrip(t, "5 minutes of silence after the step", s2.Tick(supAt(11)), sessionfacts.TripNoProgress)

		// the loop budget's 8192 + 57344 tokens at 48 a second: 1365 s, and
		// 19 s for the call's start
		s3 := supervisor(t, func(c *factoryd.SupervisorConfig) { c.NoProgressAfter = 5 * time.Minute })
		wantQuiet(t, "the step's start", s3.Event(modelRunning, supStart))
		wantQuiet(t, "1380 s into the step", s3.Tick(supAt(23)))
		wantTrip(t, "1386 s into the step", s3.Tick(supAt(23.1)), sessionfacts.TripNoProgress)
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

	t.Run("size: the card's diff past the line bound, once", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.SizeLines = 600 })
		wantQuiet(t, "600 lines", s.Event(supDiff("card_diff", 300, 300), supAt(1)))
		wantTrip(t, "610 lines", s.Event(supDiff("card_diff", 450, 160), supAt(2)), sessionfacts.TripSize)
		s.Resume(supAt(3))
		wantQuiet(t, "past the bound again", s.Event(supDiff("card_diff", 600, 300), supAt(4)))
	})

	t.Run("cheap cap: a start-rung session without a push climbs at the cap", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) { c.CheapCap = 8 * time.Minute })
		wantQuiet(t, "before the cap", s.Tick(supAt(7.9)))
		wantTrip(t, "at the cap", s.Tick(supAt(8)), sessionfacts.TripCheapCap)
		s = supervisor(t, func(c *factoryd.SupervisorConfig) { c.CheapCap = 8 * time.Minute })
		wantQuiet(t, "a push", s.Event(harness.Event{Kind: harness.EventPushed, Detail: map[string]any{"commit": "c1"}}, supAt(3)))
		wantQuiet(t, "the cap after a push", s.Tick(supAt(9)))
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

	t.Run("a model step that never returns: the stall at its bound, not the check-in", func(t *testing.T) {
		s := supervisor(t, func(c *factoryd.SupervisorConfig) {
			every45(c)
			c.NoProgressAfter, c.ModelCallBound = 5*time.Minute, 20*time.Minute
		})
		wantQuiet(t, "the step's start at 40", s.Event(harness.Event{Kind: harness.EventModelRunning}, supAt(40)))
		wantQuiet(t, "59.9 minutes in, the step open", s.Tick(supAt(59.9)))
		trip := s.Tick(supAt(60))
		wantTrip(t, "60 minutes in, the step past its bound", trip, sessionfacts.TripNoProgress)
		if want := "a model call open for 20m0s"; !strings.Contains(trip.Detail, want) {
			t.Fatalf("detail = %q, want it to hold %q", trip.Detail, want)
		}
	})
}
