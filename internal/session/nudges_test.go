package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// A human's chat message reaches the session that is running: the worker
// gets it as its message step, composed with who speaks, and the delivery
// is recorded on the session's record. An undelivered message answers its
// caller instead of vanishing.
func TestAHumanMessageReachesTheRunningSession(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	// the session is live while the message arrives, and ends after it
	logs := commands(0, 2)
	var msgErr error
	if _, err := w.drive(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, func() error {
		// the worker's brief push is the session's live signal
		if err := waitBrief(w); err != nil {
			return err
		}
		msgErr = w.runner.MessageSession(context.Background(), "t1", "sebastian", "also fix the lint error")
		w.moreLog("t1", resultLine(true, "done")+"\n")
		return nil
	}, logs); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if msgErr != nil {
		t.Fatalf("MessageSession: %v", msgErr)
	}
	if !slices.Contains(w.worker.Steps(), "message-responder-human") {
		t.Fatalf("worker steps = %q, want the human's message step", w.worker.Steps())
	}
	joined := strings.Join(w.worker.Posts(), "\n")
	if strings.Contains(joined, "check-in:") || !strings.Contains(joined, "sebastian, a writer of this project") || !strings.Contains(joined, "also fix the lint error") {
		t.Fatalf("the worker saw %q, want the composed message", joined)
	}
	timeline := timelineOf(t, w, "t1")
	if !strings.Contains(timeline, `"step":"message"`) || !strings.Contains(timeline, `"from":"sebastian"`) {
		t.Fatalf("the record lacks the delivery: %s", timeline)
	}
}

// The factory's own message to a running session names the factory, not a human
// or the project agent: here that the work the card built on came off main.
func TestTheFactorysMessageReachesTheRunningSession(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	live, _ := factoryd.BuiltOnReverted(kernel.Task{IssueNumber: 5}, kernel.Task{IssueNumber: 9})
	if _, err := w.drive(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, func() error {
		if err := waitBrief(w); err != nil {
			return err
		}
		defer w.moreLog("t1", resultLine(true, "done")+"\n")
		return w.runner.MessageSession(context.Background(), "t1", kernel.FactoryDecider, live)
	}, commands(0, 2)); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	joined := strings.Join(w.worker.Posts(), "\n")
	if !slices.Contains(w.worker.Steps(), "message-responder") || !strings.Contains(joined, "A message from the factory: The repair of main took the merged work of card #5 off main") {
		t.Fatalf("worker steps %q, posts %q; want the factory's message", w.worker.Steps(), joined)
	}
}

// A merge took work that a running card builds on off main. A session whose clone is
// older goes on with the message: main in its clone still holds the work. One whose
// clone came after the merge, or in its second, could merge that main, so it stops
// for the card's hold, its message kept for the next session.
func TestASessionWithACloneFromAfterTheRevertStopsForTheHold(t *testing.T) {
	for name, tc := range map[string]struct {
		merged time.Duration // from now, long after the session registered
		stops  bool
	}{"an older clone": {0, false}, "a newer clone": {-24 * time.Hour, true}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
			res, err := w.drive(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small", HoldStop: true}, func() error {
				if err := waitBrief(w); err != nil {
					return err
				}
				time.Sleep(2 * time.Second)
				h := kernel.CardHold{By: kernel.FactoryDecider, Reason: "its work came off main"}
				if err := w.runner.HoldSession(context.Background(), "t1", h, time.Now().Add(tc.merged), "the live text", "the later text"); err != nil {
					return err
				}
				time.Sleep(time.Second)
				w.moreLog("t1", resultLine(!tc.stops, "done")+"\n")
				return nil
			}, commands(0, 2))
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			if told := strings.Contains(strings.Join(w.worker.Posts(), "\n"), "the live text"); told == tc.stops || (res.Outcome == activityio.OutcomeHeld) != tc.stops {
				t.Fatalf("outcome %s, told %v; want it stopped: %v", res.Outcome, told, tc.stops)
			}
			if kept := strings.Contains(timelineOf(t, w, "t1"), "the later text"); kept != tc.stops {
				t.Fatalf("the later text kept: %v, want %v", kept, tc.stops)
			}
		})
	}
}

// A message the session never read reaches the next session: it came after
// the session's last model step started and the session ended with no step
// after it, so the next session's brief holds it once among its findings,
// after the ones the session handed on, with its sender and its time. A
// message a later model step read is not carried.
func TestAMessageTheSessionNeverReadReachesTheNextSession(t *testing.T) {
	for _, c := range []struct {
		name  string
		after bool
	}{{"no model step after it", false}, {"a model step after it", true}} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
				Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
			// the session's first model step starts with it, on the bubble's
			// clock, which starts at 2000-01-01 00:00 UTC
			step := envLine(harness.Event{Kind: harness.EventModelRunning, Time: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}) + "\n"
			var sent time.Time
			res, err := w.drive(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, func() error {
				if err := waitBrief(w); err != nil {
					return err
				}
				if err := w.runner.MessageSession(context.Background(), "t1", "sebastian", "also fix the lint error"); err != nil {
					return err
				}
				sent = time.Now()
				time.Sleep(time.Second)
				if c.after {
					w.moreLog("t1", envLine(harness.Event{Kind: harness.EventModelRunning, Time: time.Now()})+"\n")
				}
				w.moreLog("t1", resultLine(true, "done")+"\n")
				return nil
			}, step)
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			handed := []string{"previous session ended without a pushed commit: done"}
			if !slices.Equal(res.Findings, handed) {
				t.Fatalf("the session's findings = %q, want %q", res.Findings, handed)
			}
			if _, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 2, Model: "factory/small", Findings: res.Findings, ParentSessionID: res.SessionID},
				resultLine(true, "done")); err != nil {
				t.Fatalf("the next session: %v", err)
			}
			want := handed
			if !c.after {
				want = append(want, "a message the last session never read, sent at "+sent.UTC().Format("15:04")+
					" UTC: A message from sebastian, a writer of this project: also fix the lint error")
			}
			var findings []string
			if err := json.Unmarshal([]byte(w.podEnvs[len(w.podEnvs)-1]["FINDINGS"]), &findings); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(findings, want) {
				t.Fatalf("the next brief's findings = %q, want %q", findings, want)
			}
		})
	}
}

// A message for a card between sessions is kept for its next one: the next session's brief
// holds it among its findings with its sender and time, as a message its last session never
// read. A card that ran no session keeps none.
func TestAMessageBetweenSessionsReachesTheNextSession(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if err := w.runner.KeepMessage(context.Background(), "t1", kernel.ChatUser, "rebase on main first"); !errors.Is(err, sessionfacts.ErrNoSessionYet) {
		t.Fatalf("KeepMessage before any session = %v, want ErrNoSessionYet", err)
	}
	res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, resultLine(true, "done"))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if err := w.runner.KeepMessage(context.Background(), "t1", kernel.ChatUser, "rebase on main first"); err != nil {
		t.Fatalf("KeepMessage between sessions: %v", err)
	}
	// the time the message was kept at, which the brief names
	lines := strings.Split(strings.TrimSpace(timelineOf(t, w, "t1")), "\n")
	var kept struct {
		Text string
		Time time.Time
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &kept); err != nil || kept.Text != "rebase on main first" || time.Since(kept.Time).Abs() > time.Hour {
		t.Fatalf("the timeline's last line %s, %v; want the message kept just now", lines[len(lines)-1], err)
	}
	if _, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 2, Model: "factory/small", Findings: res.Findings, ParentSessionID: res.SessionID},
		resultLine(true, "done")); err != nil {
		t.Fatalf("the next session: %v", err)
	}
	var findings []string
	if err := json.Unmarshal([]byte(w.podEnvs[len(w.podEnvs)-1]["FINDINGS"]), &findings); err != nil {
		t.Fatal(err)
	}
	want := append(slices.Clone(res.Findings), "a message the last session never read, sent at "+kept.Time.UTC().Format("15:04")+
		" UTC: A message from the project agent: rebase on main first")
	if !slices.Equal(findings, want) {
		t.Fatalf("the next brief's findings = %q, want %q", findings, want)
	}
}
