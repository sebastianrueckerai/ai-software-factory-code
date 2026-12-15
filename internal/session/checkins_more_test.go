package session_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// dropWith renders a gate answer that confirms finding f1 and drops f2 on
// the given evidence and why.
func dropWith(evidence, why string) string {
	f2 := `{"id":"f2","verdict":"dropped","evidence":` + evidence
	if why != "" {
		f2 += `,"why":` + why
	}
	return `{"findings":[{"id":"f1","verdict":"confirmed"},` + f2 + `}],"decision":"handover","handover":"n"}`
}

const kindsText = "The kinds of evidence:"

// TestACheckinRefusesBrokenEvidenceShapes refuses every drop whose evidence
// is no kind whole or whose why says nothing, naming the finding and the
// field, and takes the corrected answer after its repair round.
func TestACheckinRefusesBrokenEvidenceShapes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence string
		why      string
		want     string
		kinds    bool // the refusal names the kinds of evidence
	}{
		{"a why of two sentences", `{"kind":"record","record":3}`, `"One. Two."`,
			"finding f2: a dropped verdict needs its `why`: one sentence that says how the evidence takes the finding out of the way.", false},
		{"no kind", `{"path":"x.go","line":1,"ref":"head"}`, `"One."`, "finding f2: `evidence` names the kind \"\".", true},
		{"a line with no path", `{"kind":"line","line":3,"ref":"head"}`, `"One."`, "finding f2: `evidence` names no `path`.", true},
		{"line 0", `{"kind":"line","path":"x.go","line":0,"ref":"head"}`, `"One."`, "finding f2: `evidence` names `line` 0. A line number starts at 1.", true},
		{"a commit as the ref", `{"kind":"line","path":"x.go","line":3,"ref":"f92f5b6"}`, `"One."`, "The ref is head or main.", true},
		{"a path outside the repository", `{"kind":"absent","path":"../x.go","ref":"head"}`, `"One."`, "which is no path inside the repository", true},
		{"a text absent with no text", `{"kind":"text_absent","ref":"head"}`, `"One."`, "finding f2: `evidence` names no `text`.", true},
		{"an evidence that is not one object", `"x.go:3 at head"`, `"One."`, "finding f2: `evidence` is not one object with its `kind`", true},
		{"no why", `{"kind":"line","path":"x.go","line":3,"ref":"head"}`, "", "finding f2: a dropped verdict needs its `why`", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			checkinTask(t, w)
			fixed := dropWith(`{"kind":"line","path":"x.go","line":3,"ref":"head"}`, `"One."`)
			script := &checkScript{answers: []checkinAnswer{
				answerText(dropWith(tc.evidence, tc.why)),
				answerText(fixed),
			}}
			script.start(w)
			res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
				CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
					{Text: "the handler leaks", Source: "review"},
					{Text: "no test covers the handler", Source: "review"},
				}}}, changeLine()+doneLine())
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			ck := res.CheckIn
			if ck == nil || ck.Decision != factoryd.CheckHandover || ck.Handover != "n" {
				t.Fatalf("check-in = %+v, want the repaired handover", ck)
			}
			if script.taken() != 2 {
				t.Fatalf("calls = %d, want the broken answer and its repair", script.taken())
			}
			in := script.text(1)
			if !strings.Contains(in, tc.want) || tc.kinds && !strings.Contains(in, kindsText) {
				t.Fatalf("the repair input lacks %q:\n%s", tc.want, in)
			}
			if !strings.Contains(in, "Your last answer was unreadable:") {
				t.Fatalf("the repair input does not name the refusal:\n%s", in)
			}
		})
	}
}

// TestTheStuckCheckinHandsTheWorkToTheStrongerModel runs a session whose
// second repetition trip carries the stuck rule after a delivered
// guidance: the statement lists the guidance, names the stuck rule with the
// climb once, and the handover moves the work to the stronger model.
func TestTheStuckCheckinHandsTheWorkToTheStrongerModel(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		answerArgs(map[string]any{"decision": "continue", "guidance": "stop reading"}),
		answerText(`{"decision":"handover","handover":"go on from the stronger model"}`),
	}}
	script.start(w)
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/big",
		AgentTime: 3 * time.Hour},
		func() error {
			if err := waitBrief(w); err != nil {
				return err
			}
			w.moreLog("t1", commands(24, 1))
			if err := waitFor(w, script, 1); err != nil {
				return err
			}
			w.moreLog("t1", commands(25, 24))
			if err := waitFor(w, script, 2); err != nil {
				return err
			}
			w.moreLog("t1", doneLine())
			return nil
		}, tripCommands(23))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Model != "factory/big" {
		t.Fatalf("model = %q, want the session carried over to the stronger model", res.Model)
	}
	in := script.text(1)
	// the statement tells the agent what was delivered, why it is stuck,
	// and that a handover ends the session with the note as the next
	// session's start (the stronger model itself is the result above)
	for _, want := range []string{
		"Guidance delivered to the agent this session:\n- stop reading\n",
		"Stuck rule: after the message, the repetition detector tripped with no file written since.\n",
		"a handover ends the session, and the next session starts from your note.",
	} {
		if !strings.Contains(in, want) {
			t.Fatalf("the stuck statement lacks %q:\n%s", want, in)
		}
	}
	if n := strings.Count(in[:strings.Index(in, "<<<SESSION-TAIL>>>")], "24 tool calls and commands without a file change"); n != 1 {
		t.Fatalf("the trip's detail appears %d times in the statement, want once, in the opening line:\n%s", n, in)
	}
}

// TestACheckinStopsAtItsCallCap ends the conversation that would read past
// its calls: the stop rides its own kind with the count, and the last
// call's tool never runs.
func TestACheckinStopsAtItsCallCap(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	answers := make([]checkinAnswer, 20)
	for i := range answers {
		answers[i] = answerTool("read_file", map[string]any{"path": "a.go"})
	}
	script := &checkScript{answers: answers}
	script.start(w)
	podEvidence(w, map[string]string{"read_file path:a.go": "the line a.go holds"})
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour},
		tripRepetition(w, script, "", ""), tripCommands(24))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if res.Outcome != factoryd.OutcomeCheckinHuman || ck == nil || ck.ReasonKind != factoryd.CheckCallCap ||
		ck.Reason != "check-in call cap reached after 20 calls" {
		t.Fatalf("outcome %q, check-in %+v; want the call cap's stop under its own kind", res.Outcome, ck)
	}
	if asks := w.worker.Tools(); len(asks) != 19 {
		t.Fatalf("the pod ran %d reads, want 19: the last call's tool never ran", len(asks))
	}
}

// TestAnUnreadableAnswerAsksTheHumanWithItsCause repairs an unreadable
// answer once and asks the human with the cause of the second: the answer
// that is no JSON object, an unknown finding, an unknown verdict and a
// finding the ask named that got no verdict.
func TestAnUnreadableAnswerAsksTheHumanWithItsCause(t *testing.T) {
	for _, tc := range []struct {
		name, first, cause string
	}{
		{"not json", "the finding is false, take my word", "not one JSON object"},
		{"an unknown finding", `{"findings":[{"text":"a finding never raised","verdict":"confirmed"}],"decision":"handover","handover":"n"}`, `unknown finding "a finding never raised"`},
		{"an unknown verdict", `{"findings":[{"text":"the handler leaks","verdict":"maybe"}],"decision":"handover","handover":"n"}`, `unknown verdict "maybe"`},
		{"a verdict missing", `{"findings":[{"id":"f1","verdict":"dropped","evidence":{"kind":"absent","path":"a.go","ref":"head"},"why":"gone."}],"decision":"handover","handover":"n"}`, `no verdict for "no test covers the handler"`},
		{"a decision outside the vocabulary", `{"decision":"teleport","reason":"r"}`, `unknown decision "teleport"; allowed: handover, reverify, hand_up`},
		{"a reason kind outside the vocabulary", `{"decision":"hand_up","reason_kind":"policy class","reason":"r"}`, `unknown reason_kind "policy class"; allowed: goal_conflict, spend_above_policy, change_needs_human_approval, access_factory_lacks`},
		{"a hand_up with no reason kind", `{"decision":"hand_up","reason":"r"}`, "a hand_up needs its `reason_kind`: goal_conflict, spend_above_policy, change_needs_human_approval, access_factory_lacks"},
		{"a hand_up with a blank reason", `{"decision":"hand_up","reason_kind":"goal_conflict","reason":" "}`, "a hand_up needs its `reason`: why only a human can act, in one sentence for a human"},
		{"an unknown finding named by its id alone", `{"findings":[{"id":"f9","verdict":"confirmed"}],"decision":"handover","handover":"n"}`, `unknown finding "f9"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			checkinTask(t, w)
			script := &checkScript{answers: []checkinAnswer{answerText(tc.first), answerText(tc.first)}}
			script.start(w)
			res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
				CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
					{Text: "the handler leaks", Source: "review"},
					{Text: "no test covers the handler", Source: "review"},
				}}})
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			ck := res.CheckIn
			if res.Outcome != factoryd.OutcomeCheckinHuman || ck.Decision != factoryd.RungHandUp ||
				ck.ReasonKind != factoryd.CheckUnreadable || !strings.HasPrefix(ck.Reason, "check-in answer unreadable: ") {
				t.Fatalf("outcome %q, check-in %+v; want the human over the unreadable answer", res.Outcome, ck)
			}
			if !strings.Contains(ck.Reason, tc.cause) {
				t.Fatalf("reason %q lacks %q", ck.Reason, tc.cause)
			}
			if script.taken() != 2 {
				t.Fatalf("calls = %d, want the one repair round", script.taken())
			}
			if ck.Record == nil || ck.Record.Reason != ck.Reason {
				t.Fatalf("record = %+v, want the reason recorded", ck.Record)
			}
		})
	}
	t.Run("the repair round names the refusal", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		script := &checkScript{answers: []checkinAnswer{
			answerText("not json"),
			answerText(dropWith(`{"kind":"line","path":"a.go","line":12,"ref":"head"}`, `"One."`)),
		}}
		script.start(w)
		podEvidence(w, map[string]string{"evidence_line path:a.go line:12 ref:head": "a.go:12 at head 1a2b3c4: func handler() {"})
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
				{Text: "the handler leaks", Source: "review"},
				{Text: "no test covers the handler", Source: "review"},
			}}}, changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		if res.CheckIn.Decision != factoryd.CheckHandover || script.taken() != 2 {
			t.Fatalf("check-in %+v after %d calls, want the repaired answer to stand", res.CheckIn, script.taken())
		}
		if !strings.Contains(script.text(1), "Your last answer was unreadable: not one JSON object") {
			t.Fatalf("the repair input does not name the refusal:\n%s", script.text(1))
		}
	})
}
