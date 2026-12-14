package session_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

func carryFile(path string) harness.Event {
	return harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": path}}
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
func resumed(t *testing.T, outcome factoryd.SessionOutcome, trip, stop string, deadEnd bool, evs ...harness.Event) harness.BriefPush {
	t.Helper()
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "carry on", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	w.store.Put("sessions/t1/s-parent.jsonl", carryRecord(t, evs...))
	if _, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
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
	push := resumed(t, factoryd.OutcomeNoPush, "repetition", "check-in: handover after repetition", false,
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

// The check-in's dead end is named in the heading and the todo list is
// labelled the dead end's, not a plan to follow.
func TestADeadEndsTodoListIsLabelledAsSuch(t *testing.T) {
	push := resumed(t, factoryd.OutcomeNoPush, "repetition", "", true, carryTodo([2]string{"pending", "x"}))
	if push.Prior == nil {
		t.Fatal("the brief carries no prior state")
	}
	if !strings.HasSuffix(push.Prior.Heading, " The check-in judged this approach wrong; the todo list below is the dead end's, not a plan to follow.") {
		t.Errorf("heading = %q", push.Prior.Heading)
	}
	if !strings.HasPrefix(push.Prior.Body, "Todo list at the stop (the dead end's):\n- [pending] x") {
		t.Errorf("body = %q", push.Prior.Body)
	}
}

// The changed files come as one list, relative to the checkout root, a
// path said twice once, cut at thirty with the rest counted.
func TestTheWorkingStateListsTheChangedFiles(t *testing.T) {
	evs := []harness.Event{carryFile("/workspace/repo/a.go"), carryFile("/workspace/repo/a.go"), carryFile("/workspace/repo/b/c.go")}
	for i := 1; i <= 30; i++ {
		evs = append(evs, carryFile(fmt.Sprintf("/workspace/repo/f%d.go", i)))
	}
	push := resumed(t, factoryd.OutcomeNoPush, "", "", false, evs...)
	if push.Prior == nil {
		t.Fatal("the brief carries no prior state")
	}
	// the first 30 of the 32 unique paths are listed, the rest counted
	var lines []string
	for i := 1; i <= 28; i++ {
		lines = append(lines, fmt.Sprintf("- f%d.go", i))
	}
	want := "Files the session changed:\n- a.go\n- b/c.go\n" + strings.Join(lines, "\n") + "\n- and 2 more."
	if push.Prior.Body != want {
		t.Errorf("body = %q, want %q", push.Prior.Body, want)
	}
}

// A todo past the carry's size is cut on a rune boundary with an ellipsis.
func TestTheWorkingStateCutsOnRuneBoundaries(t *testing.T) {
	push := resumed(t, factoryd.OutcomeNoPush, "", "", false,
		carryTodo([2]string{"pending", strings.Repeat("€", 1000)}))
	if push.Prior == nil {
		t.Fatal("the brief carries no prior state")
	}
	if !utf8.ValidString(push.Prior.Body) {
		t.Fatal("invalid UTF-8")
	}
	want := "Todo list at the stop:\n- [pending] " + strings.Repeat("€", 337) + "…"
	if push.Prior.Body != want {
		t.Errorf("todo block has %d €, want %q", strings.Count(push.Prior.Body, "€"), want)
	}
}

// A record whose events hold no time gives no made-up time in the heading,
// and a todo without a status shows its content alone.
func TestTheWorkingStateNamesNoTimeWithoutTimesAndDropsNoStatus(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "carry on", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	line, err := json.Marshal(carryTodo([2]string{"", "write it"}))
	if err != nil {
		t.Fatal(err)
	}
	w.store.Put("sessions/t1/s-parent.jsonl", append(line, '\n'))
	if _, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small", ParentSessionID: "s-parent",
		ParentOutcome: factoryd.OutcomeNoPush, ParentTrip: "repetition"}, resultLine(true, "done")); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	push := briefPush(t, w)
	if push.Prior == nil {
		t.Fatal("the brief carries no prior state")
	}
	wantH := "From session s-parent, stopped with outcome no_push after the repetition trip, branch at commit abc123. Written before your session started. Where they differ from the code on the branch, the code is right."
	if push.Prior.Heading != wantH {
		t.Errorf("heading = %q, want %q", push.Prior.Heading, wantH)
	}
	if want := "Todo list at the stop:\n- write it"; push.Prior.Body != want {
		t.Errorf("body = %q, want %q", push.Prior.Body, want)
	}
}

// Without a trip the heading names the outcome alone.
func TestTheHeadingNamesTheOutcomeAndTheTrip(t *testing.T) {
	push := resumed(t, factoryd.OutcomeNoPush, "", "", false, carryTodo([2]string{"pending", "a"}))
	if push.Prior == nil {
		t.Fatal("the brief carries no prior state")
	}
	if want := "From session s-parent, stopped at 23:03 UTC with outcome no_push, branch at commit abc123."; !strings.HasPrefix(push.Prior.Heading, want) {
		t.Errorf("no trip: heading = %q, want the prefix %q", push.Prior.Heading, want)
	}
}

// A record with no todo list and no file change hands over nothing: no
// heading over an empty fence, not even after a stop reason, and an empty
// last todo list alone is nothing too.
func TestAWorkingStateWithNothingToCopyIsNone(t *testing.T) {
	push := resumed(t, factoryd.OutcomeNoPush, "", "gate said no", false,
		harness.Event{Kind: harness.EventModelCall}, harness.Event{Kind: harness.EventCheckpoint})
	if push.Prior != nil {
		t.Errorf("a record with nothing to copy carried %+v, want none", push.Prior)
	}
	push = resumed(t, factoryd.OutcomeNoPush, "", "", false, carryTodo([2]string{"pending", "a"}), carryTodo())
	if push.Prior != nil {
		t.Errorf("an empty last todo list carried %+v, want none", push.Prior)
	}
}

// The largest brief factoryd can push fits the worker's cap: every part at
// its bound — the handover note, the prior state's sections (the stop
// reason at 200 bytes, the todo list at 1 KiB, thirty changed files of
// 4 KiB each), the record files and the proofs — with all "<", which JSON
// escapes to six bytes.
func TestTheLargestBriefPushFitsTheWorkersCap(t *testing.T) {
	lt := func(n int) string { return strings.Repeat("<", n) }
	var files []string
	for range 30 {
		files = append(files, "- "+lt(4096))
	}
	push := harness.BriefPush{
		Handover: lt(8000),
		Prior: &harness.PriorState{Session: "s-parent", Heading: lt(300),
			Body: "Stop reason: " + lt(200) + "\n\nTodo list at the stop:\n" + lt(1<<10) +
				"\n\nFiles the session changed:\n" + strings.Join(files, "\n")},
	}
	for i := range 8 {
		push.Files = append(push.Files, harness.RecordFile{Name: fmt.Sprintf("card-%d.md", i), Text: lt(16 << 10)})
	}
	for i := range (512 << 10) / (16 << 10) {
		push.Proofs = append(push.Proofs, harness.ProofFile{Path: fmt.Sprintf("proofs/criterion_%02d/criterion_%02d_test.go", i, i), Content: lt(16 << 10)})
	}
	b, err := json.Marshal(push)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the largest brief push is %d bytes", len(b))
	if len(b) >= harness.MaxBriefPush {
		t.Fatalf("the largest brief push is %d bytes, the worker takes %d", len(b), harness.MaxBriefPush)
	}
}
