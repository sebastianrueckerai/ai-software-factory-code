package session_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A session's timeline keeps the rows it had: the session appends its own
// rows after them and rewrites none, so the audit holds the whole history
// of the card's sessions.
func TestASessionsTimelineKeepsTheRowsItHad(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	old := `{"time":"2026-11-12T09:04:00Z","step":"checkin","round":2,"decision":"human","reason_kind":"goal_conflict"}` + "\n" +
		`{"time":"2026-11-12T09:06:00Z","step":"handover","handover":"start from the store"}` + "\n"
	w.store.Put("sessions/t1/timeline.jsonl", []byte(old))
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "README.md"}})+"\n"+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	body, ok := w.store.Object("sessions/t1/timeline.jsonl")
	if !ok {
		t.Fatal("the session wrote no timeline")
	}
	lines := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
	if len(lines) <= 2 || strings.Join(lines[:2], "\n")+"\n" != old {
		t.Fatalf("the session rewrote the old rows: %q", lines)
	}
	joined := strings.Join(lines[2:], "\n")
	if !strings.Contains(joined, `"session":"`+res.SessionID+`"`) && !strings.Contains(joined, res.SessionID) {
		t.Fatalf("the new rows hold no row of session %s: %s", res.SessionID, joined)
	}
}
