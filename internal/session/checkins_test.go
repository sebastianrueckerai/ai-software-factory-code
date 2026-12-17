package session_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// TestADeadSessionCheckinHandsItsNoteToTheNextBrief runs a session that
// opens on its predecessor's dead check-in: the conversation judges from
// the parent's record, its handover note becomes the brief the session
// codes on, and the record rides the result.
func TestADeadSessionCheckinHandsItsNoteToTheNextBrief(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	seedRecord(t, w, "s-dead-1",
		`{"kind":"model_call"}`,
		`{"kind":"command","detail":{"command":"go build ./...","exit":1,"output":"store.go:9:2: undefined: TasksByPR"}}`)
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"decision":"handover","handover":"start from the failing test"}`),
	}}
	script.start(w)
	res, err := w.run(activityio.SessionInput{
		TaskID: "t1", Attempt: 1, Model: "factory/small", ParentSessionID: "s-dead-1",
		CheckInAsk: &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, Stop: "wall clock with the work uncommitted"},
	}, changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != activityio.OutcomeNoPush || res.Summary != "done" {
		t.Fatalf("result = %+v, want the session run on to its own end", res)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != sessionfacts.CheckHandover || ck.Handover != "start from the failing test" {
		t.Fatalf("check-in = %+v, want the answer's handover", ck)
	}
	if ck.Record == nil || ck.Record.Moment != sessionfacts.CheckInDead || ck.Record.ParentSession != "s-dead-1" ||
		ck.Record.Session != res.SessionID || len(ck.Record.Calls) != 1 || ck.Record.Calls[0].Name != "big" {
		t.Fatalf("record = %+v, want the dead moment's one call on the big alias", ck.Record)
	}
	briefs := w.worker.Briefs()
	if len(briefs) != 1 || !strings.Contains(briefs[0], "start from the failing test") {
		t.Fatalf("briefs = %q, want the note as the session's brief", briefs)
	}
	if script.taken() != 1 {
		t.Fatalf("calls = %d, want the one answer call", script.taken())
	}
	in := script.text(0)
	if !strings.Contains(in, "Session s-dead-1 ended without a result: wall clock with the work uncommitted.") {
		t.Fatalf("the statement does not open on the dead session's stop:\n%s", in)
	}
	if !strings.Contains(in, "The parent session's whole record sits at /workspace/.factory/sessions/s-dead-1.jsonl") ||
		!strings.Contains(in, `store.go:9:2: undefined: TasksByPR`) {
		t.Fatalf("the statement lacks the record's path or its tail:\n%s", in)
	}
	if !strings.Contains(in, "The agent's report per finding is the last message in its record") {
		t.Fatalf("the dead statement does not name the agent's report:\n%s", in)
	}
}
