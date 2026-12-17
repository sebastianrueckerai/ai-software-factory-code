package session_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// carryAt is one record's event time.
var carryAt = time.Date(2026, 10, 28, 23, 3, 32, 0, time.UTC)

// carryTodo is one todo list event.
func carryTodo(todos ...[2]string) harness.Event {
	var l []any
	for _, td := range todos {
		l = append(l, map[string]any{"status": td[0], "content": td[1]})
	}
	return harness.Event{Kind: harness.EventToolCall,
		Detail: map[string]any{"tool": "todowrite", "status": "completed", "args": map[string]any{"todos": l}}}
}

// carryRecord is the parent record the events make, one JSON line each,
// every event at carryAt.
func carryRecord(t *testing.T, evs ...harness.Event) []byte {
	t.Helper()
	var b []byte
	for _, ev := range evs {
		ev.Time = carryAt
		line, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, line...)
		b = append(b, '\n')
	}
	return b
}

// resumed runs one session whose parent stopped with the outcome, trip and
// stop note given and whose record the events make, in its own world, and
// returns the prior state the brief push carried.
func resumed(t *testing.T, outcome activityio.SessionOutcome, trip, stop string, deadEnd bool, evs ...harness.Event) harness.BriefPush {
	t.Helper()
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "carry on", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	w.store.Put("sessions/t1/s-parent.jsonl", carryRecord(t, evs...))
	if _, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		ParentSessionID: "s-parent", ParentStop: stop, ParentOutcome: outcome, ParentTrip: trip, ParentDeadEnd: deadEnd},
		resultLine(true, "the worker asks for nothing")); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	return briefPush(t, w)
}

// briefPush is the one brief the world's session pushed.
func briefPush(t *testing.T, w *world) harness.BriefPush {
	t.Helper()
	briefs := w.worker.Briefs()
	if len(briefs) != 1 {
		t.Fatalf("the session pushed %d briefs, want one", len(briefs))
	}
	var push harness.BriefPush
	if err := json.Unmarshal([]byte(briefs[0]), &push); err != nil {
		t.Fatalf("brief push: %v", err)
	}
	return push
}

// A session that continues a stopped one is handed the working state its
// parent's record holds: the heading says what factoryd owns — the
// session, its stop time, outcome and trip, the branch commit — the stop
// reason, often the agent's own last message, stands inside the body on
// one line without hidden markup, and the last todo list follows.
func TestASessionIsHandedItsParentsWorkingState(t *testing.T) {
	push := resumed(t, activityio.OutcomeNoPush, "repetition", "check-in: handover after repetition", false,
		carryTodo([2]string{"pending", "old"}),
		carryTodo([2]string{"completed", "map the code"}, [2]string{"in_progress", "write the migration"}),
	)
	if push.Prior == nil {
		t.Fatal("the brief carries no prior state")
	}
	wantH := "From session s-parent, stopped at 23:03 UTC with outcome no_push after the repetition trip, branch at commit abc123. Written before your session started. Where they differ from the code on the branch, the code is right."
	if push.Prior.Heading != wantH {
		t.Errorf("heading = %q, want %q", push.Prior.Heading, wantH)
	}
	wantB := "Stop reason: check-in: handover after repetition\n\nTodo list at the stop:\n- [completed] map the code\n- [in_progress] write the migration"
	if push.Prior.Body != wantB {
		t.Errorf("body = %q, want %q", push.Prior.Body, wantB)
	}
	if push.Prior.Session != "s-parent" {
		t.Errorf("session = %q, want s-parent", push.Prior.Session)
	}
	if len(push.Files) != 0 {
		t.Errorf("files = %+v, want none", push.Files)
	}
}
