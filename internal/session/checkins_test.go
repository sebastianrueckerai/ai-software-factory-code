package session_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	res, err := w.run(factoryd.SessionInput{
		TaskID: "t1", Attempt: 1, Model: "factory/small", ParentSessionID: "s-dead-1",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock with the work uncommitted"},
	}, changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != factoryd.OutcomeNoPush || res.Summary != "done" {
		t.Fatalf("result = %+v, want the session run on to its own end", res)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || ck.Handover != "start from the failing test" {
		t.Fatalf("check-in = %+v, want the answer's handover", ck)
	}
	if ck.Record == nil || ck.Record.Moment != factoryd.CheckInDead || ck.Record.ParentSession != "s-dead-1" ||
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

// TestTheCheckinsDecisionVocabularyFollowsTheMoment drives the three
// moments and reads the answer tool each call posts: the gate offers
// handover and reverify, the dead one handover alone, the session's
// continue, each beside hand_up and none of the moments' old names; every
// call names the card's classes, posts no output limit, and leaves the
// answer unforced with the evidence tools beside it.
func TestTheCheckinsDecisionVocabularyFollowsTheMoment(t *testing.T) {
	for _, tc := range []struct {
		name string
		ask  *factoryd.CheckInAsk
		want []string
	}{
		{"dead", &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}, []string{"handover", "hand_up"}},
		{"gate", &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
			{Text: "the handler leaks", Source: "review"}}}, []string{"handover", "reverify", "hand_up"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			checkinTask(t, w)
			script := &checkScript{answers: []checkinAnswer{
				answerText(`{"decision":"handover","handover":"go on"}`),
			}}
			script.start(w)
			_, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
				CheckInAsk: tc.ask}, changeLine()+doneLine())
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			if script.taken() == 0 {
				t.Fatal("the gateway took no call")
			}
			tools := script.names(0)
			if tools[len(tools)-1] != factoryd.CheckinAnswerTool {
				t.Fatalf("the call posts %v, want the answer tool last", tools)
			}
			if !slices.Contains(tools[:len(tools)-1], "transcript_search") || slices.Contains(tools, "run") {
				t.Fatalf("the tools hold %v, want the evidence reads and no run", tools)
			}
			if enum := script.decisionEnum(t, 0); !slices.Equal(enum, tc.want) {
				t.Fatalf("the %s decisions = %v, want %v", tc.name, enum, tc.want)
			}
			if script.forcedAt(0) {
				t.Fatal("the first call forces a tool, want the answer left free")
			}
			if card := script.cardOf(0); card != "coder" {
				t.Fatalf("the call named the card %q, want the card's classes", card)
			}
			body := script.bodyMap(t, 0)
			for _, k := range []string{"max_tokens", "max_completion_tokens"} {
				if _, ok := body[k]; ok {
					t.Fatalf("the check-in call posts %s, which would cap the reasoning", k)
				}
			}
		})
	}
	t.Run("session", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		script := &checkScript{answers: []checkinAnswer{
			answerArgs(map[string]any{"decision": "continue"}),
		}}
		script.start(w)
		_, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			AgentTime: 3 * time.Hour},
			tripRepetition(w, script, "", doneLine()), tripCommands(24))
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		if enum := script.decisionEnum(t, 0); !slices.Equal(enum, []string{"continue", "handover", "hand_up"}) {
			t.Fatalf("the session decisions = %v, want continue, handover and hand_up", enum)
		}
	})
}
