package session_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// A stopped session's moment runs on the project's chat task: the
// conversation is booked on the chat task of the month, the card's own
// budget pays nothing, and the statement tells the judge what is left of
// the judgment budget.
func TestAMomentsCallsAreBookedOnTheProjectsChatTask(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		answerArgs(map[string]any{"decision": "continue"}),
	}}
	script.start(w)
	if _, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &gateresults.CheckInAsk{Moment: sessionfacts.CheckInGate, Findings: []sessionfacts.CheckFinding{
			{Text: "the handler leaks", Source: "review"}}}}, changeLine()+doneLine()); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if !strings.Contains(script.text(0), "the project's judgment budget this month") {
		t.Fatalf("the statement names no judgment budget:\n%s", script.text(0))
	}
	var id, kind, source string
	var budget, spent float64
	if err := w.pg.DB().QueryRowContext(w.t.Context(),
		`SELECT id, kind, source, budget_eur, spent_eur FROM tasks WHERE source = 'chat'`).Scan(&id, &kind, &source, &budget, &spent); err != nil || kind != "chat" {
		t.Fatalf("the month's chat task = %s %s %s (%.2f of %.2f), %v; want the chat card of the month with its money", id, kind, source, spent, budget, err)
	}
	booked := false
	for i, purpose := range w.gw.calls {
		if purpose == policy.PurposeCheckin && w.gw.tasks[i] == id {
			booked = true
		}
	}
	if !booked {
		t.Fatalf("the gateway took calls for %v on %v, want the moment's call booked on the chat task %s", w.gw.calls, w.gw.tasks, id)
	}
}
