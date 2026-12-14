package session_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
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

// dropOne renders a gate answer that drops the ask's one finding on the
// given evidence and why.
func dropOne(evidence, why string) string {
	return `{"findings":[{"id":"f1","verdict":"dropped","evidence":` + evidence + `,"why":` + why + `}],"decision":"handover","handover":"n"}`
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

// TestACheckinReadsTheEvidenceItsDropCites reads a drop's evidence at the
// call, whatever its kind: a line the ref holds stands as read, a read that
// names no line the ref holds is refused with the numbers, and a record
// keeps its command with its exit and output.
func TestACheckinReadsTheEvidenceItsDropCites(t *testing.T) {
	ask := func() *factoryd.CheckInAsk {
		return &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
			{Text: "the handler leaks", Source: "review"},
		}}
	}
	t.Run("a line the ref does not hold is refused and repaired", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		const right = "a.go:12 at head 1a2b3c4: func handler() {"
		podEvidence(w, map[string]string{
			"evidence_line path:a.go line:12 ref:head":   right,
			"evidence_line path:a.go line:9999 ref:head": "!ERR a.go has 12 lines at head 1a2b3c4, not 9999",
		})
		script := &checkScript{answers: []checkinAnswer{
			answerText(dropOne(`{"kind":"line","path":"a.go","line":9999,"ref":"head"}`, `"One."`)),
			answerText(dropOne(`{"kind":"line","path":"a.go","line":12,"ref":"head"}`, `"One."`)),
			answerText(`{"decision":"handover","handover":"n"}`),
		}}
		script.start(w)
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small", CheckInAsk: ask()},
			changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		if got := res.CheckIn.Verdicts["the handler leaks"]; got.Evidence != right {
			t.Fatalf("verdict evidence = %q, want the line the pod read", got.Evidence)
		}
		in := script.text(1)
		if want := "finding f1: `evidence` cites no line that the ref holds (tool evidence_line: worker answered 400: a.go has 12 lines at head 1a2b3c4, not 9999). Cite evidence that a tool showed you."; !strings.Contains(in, want) {
			t.Fatalf("the repair input lacks %q:\n%s", want, in)
		}
	})
	t.Run("a record keeps its command with its exit and output", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		seedRecord(t, w, "s-rev-7",
			`{"kind":"model_call"}`,
			`{"kind":"command","detail":{"command":"go build ./...","exit":1,"output":"FAIL"}}`)
		script := &checkScript{answers: []checkinAnswer{
			answerText(dropOne(`{"kind":"record","record":2}`, `"The build already failed at head."`)),
			answerText(`{"decision":"handover","handover":"n"}`),
		}}
		script.start(w)
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			ParentSessionID: "s-rev-7",
			CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, ParentSession: "s-rev-7", Findings: []factoryd.CheckFinding{
				{Text: "the handler leaks", Source: "review"},
			}}}, changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		if got := res.CheckIn.Verdicts["the handler leaks"]; got.Evidence != "record 2: $ go build ./...\n(exit 1)\nFAIL" {
			t.Fatalf("verdict evidence = %q, want the record's command, exit and output", got.Evidence)
		}
	})
}

// TestTheVerdictGuardsCarryTheFindingsToTheHuman hands the findings the
// guards catch to the human: a finding confirmed as often as the sessions
// grant and one dropped again after a drop go up with the guard's words, a
// remark and a clean set stand as answered.
func TestTheVerdictGuardsCarryTheFindingsToTheHuman(t *testing.T) {
	for _, tc := range []struct {
		name    string
		finding factoryd.CheckFinding
		answer  string
		human   bool
		reason  string
	}{
		{"confirmed as often as the sessions grant",
			factoryd.CheckFinding{Text: "no test covers the handler", PriorConfirmed: 1},
			`{"findings":[{"text":"no test covers the handler","verdict":"confirmed"}],"decision":"handover","handover":"fix it"}`,
			true, "confirmed 1 times"},
		{"dropped again after a drop",
			factoryd.CheckFinding{Text: "the handler leaks", PriorDropped: 1},
			dropOne(`{"kind":"line","path":"a.go","line":12,"ref":"head"}`, `"One."`),
			true, "re-raised after a drop"},
		{"a clean set stands as answered",
			factoryd.CheckFinding{Text: "no test covers the handler"},
			`{"findings":[{"text":"no test covers the handler","verdict":"confirmed"}],"decision":"handover","handover":"fix it"}`,
			false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			checkinTask(t, w)
			if tc.name == "dropped again after a drop" {
				podEvidence(w, map[string]string{"evidence_line path:a.go line:12 ref:head": "a.go:12 at head 1a2b3c4: func handler() {"})
			}
			script := &checkScript{answers: []checkinAnswer{answerText(tc.answer)}}
			script.start(w)
			res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
				CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{tc.finding}}},
				changeLine()+doneLine())
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			ck := res.CheckIn
			if tc.human {
				if res.Outcome != factoryd.OutcomeCheckinHuman || ck.Decision != factoryd.RungHandUp || ck.Reason != tc.reason {
					t.Fatalf("outcome %q, check-in %+v; want the human with reason %q", res.Outcome, ck, tc.reason)
				}
				if ck.ReasonKind != "" {
					t.Fatalf("reason kind %q, want no kind on a guard's hand up", ck.ReasonKind)
				}
				return
			}
			if ck.Decision != factoryd.CheckHandover || ck.Handover != "fix it" {
				t.Fatalf("check-in %+v, want the answered handover", ck)
			}
		})
	}
}

// TestARepeatedFindingCountsItsPriors counts the earlier verdicts a
// repeated finding names toward its bound: enough confirmations hand it to
// the human and the verdict keeps the id it repeats; an id the ask never
// carried is refused with the ids it may use, and the repair stands.
func TestARepeatedFindingCountsItsPriors(t *testing.T) {
	priors := []factoryd.PriorFinding{{ID: "0123456789ab", Text: "notRunRow skips the audit row", Confirmed: 2}}
	answer := func(id, decision string) string {
		return `{"findings":[{"id":"f1","verdict":"confirmed","repeats":"` + id + `"}],"decision":"` + decision + `","handover":"fix it"}`
	}
	t.Run("an earlier id counts its confirmations", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		script := &checkScript{answers: []checkinAnswer{answerText(answer(strings.ToUpper("0123456789ab"), "handover"))}}
		script.start(w)
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
				{Text: "the guard drops the row", Source: "review"}}, Priors: priors}},
			changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		ck := res.CheckIn
		if ck.Decision != factoryd.RungHandUp || ck.Reason != "confirmed 2 times" {
			t.Fatalf("check-in = %+v, want the human at two confirmations", ck)
		}
		if got := ck.Verdicts["the guard drops the row"]; got.Repeats != "0123456789ab" {
			t.Fatalf("repeats = %q, want the earlier id as the answer named it", got.Repeats)
		}
	})
	t.Run("an unknown id is refused and the repair stands", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		script := &checkScript{answers: []checkinAnswer{
			answerText(answer("ffffffffffff", "handover")),
			answerText(`{"findings":[{"id":"f1","verdict":"confirmed"}],"decision":"handover","handover":"fix it"}`),
		}}
		script.start(w)
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
				{Text: "the guard drops the row", Source: "review"}}, Priors: priors}},
			changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		if res.CheckIn.Decision != factoryd.CheckHandover || script.taken() != 2 {
			t.Fatalf("check-in %+v after %d calls, want the repaired handover", res.CheckIn, script.taken())
		}
		if want := `unknown repeats "ffffffffffff"; earlier findings you may name: 0123456789ab`; !strings.Contains(script.text(1), want) {
			t.Fatalf("the repair input lacks %q:\n%s", want, script.text(1))
		}
	})
	t.Run("repeats with no earlier findings is refused", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		script := &checkScript{answers: []checkinAnswer{
			answerText(answer("0123456789ab", "handover")),
			answerText(`{"findings":[{"id":"f1","verdict":"confirmed"}],"decision":"handover","handover":"fix it"}`),
		}}
		script.start(w)
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
				{Text: "the guard drops the row", Source: "review"}}}},
			changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		if res.CheckIn.Decision != factoryd.CheckHandover {
			t.Fatalf("check-in %+v, want the repaired handover", res.CheckIn)
		}
		if !strings.Contains(script.text(1), "there are no earlier findings") {
			t.Fatalf("the repair input lacks the absence:\n%s", script.text(1))
		}
	})
}

// TestTheHandoverNoteIsCutAtTheCap cuts a handover note at the cap on its
// runes, whole in their UTF-8, and briefs the session on the cut note.
func TestTheHandoverNoteIsCutAtTheCap(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	note := strings.Repeat("ü", 1000) + strings.Repeat("n", 2000)
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"decision":"handover","handover":"` + note + `"}`),
	}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}},
		changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || len([]rune(ck.Handover)) != 2000 || !utf8.ValidString(ck.Handover) {
		t.Fatalf("handover holds %d runes, want the note's first 2000 whole runes", len([]rune(ck.Handover)))
	}
	want := strings.Repeat("ü", 1000) + strings.Repeat("n", 1000)
	if ck.Handover != want {
		t.Fatal("the cut handover is not the note's head")
	}
	briefs := w.worker.Briefs()
	if len(briefs) != 1 || !strings.Contains(briefs[0], want) {
		t.Fatalf("briefs = %d, want the cut note as the session's brief", len(briefs))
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

// TestARemoteCutNamesItsLimit asks the human over an answer the gateway cut
// at its limit, and tells the repair round the cause.
func TestARemoteCutNamesItsLimit(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{cutAnswer("24576"), cutAnswer("24576")}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}})
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	const cause = "the model used its whole answer limit of 24576 tokens before it answered"
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.RungHandUp || ck.ReasonKind != factoryd.CheckUnreadable || ck.Reason != "check-in answer unreadable: "+cause {
		t.Fatalf("outcome %+v, want the human with the cut named", ck)
	}
	if script.taken() != 2 || !strings.Contains(script.text(1), "Your last answer was unreadable: "+cause+".") {
		t.Fatalf("%d calls, repair input %q; want one repair round that names the cut", script.taken(), script.text(1))
	}
}

// TestAMalformedToolCallComesBackAsAScrubbedToolError feeds the
// conversation a tool call whose arguments are no JSON object and carry a
// secret across the excerpt's cut: the next call carries the tool error
// scrubbed and cut, and the corrected conversation stands.
func TestAMalformedToolCallComesBackAsAScrubbedToolError(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		malformedAnswer("read_file"),
		answerText(`{"decision":"handover","handover":"start from the failing test"}`),
	}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}},
		changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || ck.Handover != "start from the failing test" {
		t.Fatalf("check-in = %+v, want the handover after the corrected call", ck)
	}
	in := script.text(1)
	if !strings.Contains(in, "tool read_file") || !strings.Contains(in, "tool error: the arguments are not one JSON object") ||
		!strings.Contains(in, "call read_file again with one JSON object of its parameters: path (required)") {
		t.Fatalf("the second call lacks the tool error:\n%s", in)
	}
	for _, leak := range []string{"user:pass", "a1b2c3d4e5"} {
		if strings.Contains(in, leak) {
			t.Fatalf("the tool error leaks %q:\n%s", leak, in)
		}
	}
	if !strings.Contains(in, "[redacted]") {
		t.Fatalf("the tool error carries no mask:\n%s", in)
	}
	if ck.Record == nil {
		t.Fatal("the record is missing")
	}
	for _, c := range ck.Record.Calls {
		if c.Name == "read_file" {
			if strings.Contains(c.Args, "a1b2c3d4e5") || !strings.Contains(c.Args, "[redacted]") {
				t.Fatalf("the record's excerpt = %q, want the scrubbed excerpt", c.Args)
			}
		}
	}
}

// TestARefusedConversationRunsAsIfNoCheckinRan ends the conversation at the
// provider's first refusal: the round hands over with no note and no
// verdicts and the session runs on.
func TestARefusedConversationRunsAsIfNoCheckinRan(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}},
		changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || ck.Handover != "" || len(ck.Verdicts) != 0 {
		t.Fatalf("check-in = %+v, want a handover with no note and no verdicts", ck)
	}
	if ck.Record == nil || !strings.HasPrefix(ck.Record.Reason, "check-in calls refused: status 500:") {
		t.Fatalf("record = %+v, want the refusal named", ck.Record)
	}
	if script.taken() != 1 {
		t.Fatalf("calls = %d, want the conversation ended at the first refusal", script.taken())
	}
	if res.Outcome != factoryd.OutcomeNoPush {
		t.Fatalf("outcome %q, want the session run on as if no check-in existed", res.Outcome)
	}
}

// TestAHandoverNeedsItsNote refuses a handover without its note, asks again
// in the repair round, and the handover with its note stands.
func TestAHandoverNeedsItsNote(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"decision":"handover","reason":"the agent circles"}`),
		answerText(`{"decision":"handover","reason":"the agent circles","handover":"start from the failing test"}`),
	}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}},
		changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || ck.Handover != "start from the failing test" {
		t.Fatalf("check-in = %+v, want the second answer's handover", ck)
	}
	if script.taken() != 2 {
		t.Fatalf("calls = %d, want one repair round", script.taken())
	}
	if !strings.Contains(script.text(1), "Your last answer was unreadable: a handover needs the note to the next session.") {
		t.Fatalf("the repair round does not name the missing note:\n%s", script.text(1))
	}
}

// TestTheAnswerToolCallParsesNeverRuns takes the final answer from the
// answer tool's arguments as it takes the same JSON as text, and never runs
// the answer tool through the pod.
func TestTheAnswerToolCallParsesNeverRuns(t *testing.T) {
	const answer = `{"findings":[{"id":"f1","verdict":"confirmed"}],"decision":"handover","handover":"drop one, fix the other"}`
	run := func(t *testing.T, ans checkinAnswer) *factoryd.CheckInOutcome {
		t.Helper()
		w := newWorld(t)
		checkinTask(t, w)
		script := &checkScript{answers: []checkinAnswer{ans}}
		script.start(w)
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
				{Text: "the handler leaks", Source: "review"}}}}, changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		if asks := w.worker.Tools(); len(asks) != 0 {
			t.Fatalf("the pod ran tool asks %v, want none", asks)
		}
		return res.CheckIn
	}
	asTool := run(t, answerArgs(map[string]any{
		"findings": []any{map[string]any{"id": "f1", "verdict": "confirmed"}},
		"decision": "handover", "handover": "drop one, fix the other",
	}))
	asText := run(t, answerText(answer))
	if asTool.Decision != asText.Decision || asTool.Handover != asText.Handover || asTool.Decision != factoryd.CheckHandover ||
		asTool.Handover != "drop one, fix the other" || len(asTool.Verdicts) != 1 {
		t.Fatalf("the tool answer's outcome = %+v, want the text answer's %+v", asTool, asText)
	}
	if asTool.Record.ToolCalls != 0 {
		t.Fatalf("tool calls ran: %+v", asTool.Record)
	}
}

// TestTheGuidanceStaysInsideTheShellTool clamps a continue's guidance that
// names a shell timeout past the tool's ceiling, keeps the clamped text in
// the record, and delivers it to the agent.
func TestTheGuidanceStaysInsideTheShellTool(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		answerArgs(map[string]any{"decision": "continue", "guidance": "run bash check with a timeout of 1800000 ms"}),
	}}
	script.start(w)
	_, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour},
		tripRepetition(w, script, "run bash check with a timeout of 600000 ms", doneLine()), tripCommands(24))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if want := "run bash check with a timeout of 600000 ms"; len(messagesTo(w, want)) != 1 {
		t.Fatalf("the delivered guidance is not the clamped text:\n%q", w.worker.Posts())
	}
	notes := messagesTo(w, "600000 ms")
	if len(notes) != 1 {
		t.Fatalf("the worker got %d notes naming the clamp, want the guidance delivered:\n%q", len(notes), w.worker.Posts())
	}
}

// messagesTo is the worker's message posts holding part.
func messagesTo(w *world, part string) []string {
	var notes []string
	for _, p := range w.worker.Posts() {
		if strings.Contains(p, part) {
			notes = append(notes, p)
		}
	}
	return notes
}

// TestTheCheckinTripAsksItsQuestionAndCarriesTheFigures runs the check-in a
// detector's trip opens: its statement opens on the pause, carries the pace
// beside the cost and state block before the record's tail, and the answer
// tool offers continue, handover and hand_up.
func TestTheCheckinTripAsksItsQuestionAndCarriesTheFigures(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		answerArgs(map[string]any{"decision": "continue", "guidance": "finish the handler"}),
	}}
	script.start(w)
	_, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour},
		tripRepetition(w, script, "finish the handler", doneLine()), tripCommands(24))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if notes := messagesTo(w, "finish the handler"); len(notes) != 1 {
		t.Fatalf("the answer's continue delivered no guidance:\n%q", w.worker.Posts())
	}
	in := script.text(0)
	if !strings.Contains(in, "The factory paused session") ||
		!strings.Contains(in, "The detector repetition found: 24 tool calls and commands without a file change.") {
		t.Fatalf("the statement does not open on the detector's pause:\n%s", in)
	}
	pace, cost, tail := strings.Index(in, "Pace of the card:"), strings.Index(in, "Cost and state:"), strings.Index(in, "SESSION-TAIL>>>")
	if pace < 0 || cost < 0 || !(pace < cost && cost < tail) {
		t.Fatalf("the figures do not ride between the pace and the tail: pace %d, cost %d, tail %d", pace, cost, tail)
	}
	if !strings.Contains(in, `"budget_eur":2`) || !strings.Contains(in, `"reserve_eur":0.4`) {
		t.Fatalf("the cost block lacks the card's budget and the held reserve:\n%s", in)
	}
	if enum := script.decisionEnum(t, 0); !slices.Equal(enum, []string{"continue", "handover", "hand_up"}) {
		t.Fatalf("the session decisions = %v, want continue, handover and hand_up", enum)
	}
}

// TestTheCheckinsStatementFloorsTheSpendLeftAtZero floors the pace's left
// at zero for a card past its budget: no negative money is spoken.
func TestTheCheckinsStatementFloorsTheSpendLeftAtZero(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Kind: "agent", Status: "running", Objective: "fix the leak",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, SpentEUR: 5.5, Track: "direct",
		RequiredCapabilities: []string{policy.ClassCoder}})
	script := &checkScript{answers: []checkinAnswer{
		answerArgs(map[string]any{"decision": "continue"}),
	}}
	script.start(w)
	if _, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour},
		tripRepetition(w, script, "", doneLine()), tripCommands(24)); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if !strings.Contains(script.text(0), "5.50 EUR spent, 0.00 left;") {
		t.Fatalf("the pace does not floor the spend left:\n%s", script.text(0))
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

// TestTheScheduledCheckinOffersTheReplanOnAPlanCard offers the cut on a
// plan's card: its statement carries the replan rule, its answer tool the
// replan decision, and the answer's replan stops the session for the
// planner.
func TestTheScheduledCheckinOffersTheReplanOnAPlanCard(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "tp", Kind: "plan", Status: "running", Objective: "the plan", Repository: repo,
		SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if _, err := w.pg.AddPlanRevision(context.Background(), "tp", json.RawMessage(`{"summary":"the plan"}`), "sha-1"); err != nil {
		t.Fatalf("AddPlanRevision: %v", err)
	}
	w.task(kernel.Task{ID: "t1", Parent: "tp", Source: factoryd.SourcePlan, Kind: "agent", Status: "running",
		Objective: "fix the leak", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct",
		RequiredCapabilities: []string{policy.ClassCoder}})
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"decision":"replan","reason":"  "}`),
		answerText(`{"decision":"replan","reason":"the rest of the card is two packages"}`),
	}}
	script.start(w)
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour},
		tripRepetition(w, script, "", doneLine()), tripCommands(24))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	in := script.text(0)
	const rule = "replan: the session stops, its work is pushed and kept, and the planner cuts the card's remaining work into smaller cards, the first of which lands what the branch holds."
	if !strings.Contains(in, rule) {
		t.Fatalf("the plan card's statement lacks the replan rule:\n%s", in)
	}
	if !strings.Contains(script.text(1), "a replan needs its reason") {
		t.Fatalf("the repair does not name the missing reason:\n%s", script.text(1))
	}
	if enum := script.decisionEnum(t, 0); !slices.Equal(enum, []string{"continue", "handover", "replan", "hand_up"}) {
		t.Fatalf("the cut card's decisions = %v, want replan among them", enum)
	}
	if res.Outcome != factoryd.OutcomeReplan || res.Reason != "the rest of the card is two packages" {
		t.Fatalf("outcome %q reason %q, want the replan with the check-in's words", res.Outcome, res.Reason)
	}
}

// TestTheScheduledCheckinOffersTheCloseOnAnUnchangedSession offers close
// only where code measured that the session changed nothing: the statement
// carries the close rule, the answer tool the close decision, a close
// without its reason is refused, and the reasoned close ends the card.
func TestTheScheduledCheckinOffersTheCloseOnAnUnchangedSession(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"decision":"close"}`),
		answerText(`{"decision":"close","reason":"the fault is gone from main"}`),
	}}
	script.start(w)
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour, Close: true},
		tripRepetition(w, script, "", doneLine()), tripCommands(24))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	in := script.text(0)
	const rule = "close: the session changed no file. Decide close when the card needs no change, because its fault is gone or its work is already on main."
	if !strings.Contains(in, rule) {
		t.Fatalf("the unchanged session's statement lacks the close rule:\n%s", in)
	}
	if enum := script.decisionEnum(t, 0); !slices.Equal(enum, []string{"continue", "handover", "close", "hand_up"}) {
		t.Fatalf("the closable card's decisions = %v, want close among them", enum)
	}
	if !strings.Contains(script.text(1), "a close needs its reason") {
		t.Fatalf("the repair does not name the missing reason:\n%s", script.text(1))
	}
	if res.Outcome != factoryd.OutcomeClosed || res.Reason != "the fault is gone from main" {
		t.Fatalf("outcome %q reason %q, want the card closed on the check-in's reason", res.Outcome, res.Reason)
	}
}

// TestTheCheckinReadsTheWorkspaceThroughThePod runs the conversation's
// workspace reads through the pod's tool endpoint: the answer the model
// sees, a long output cut at its cap, a refused read named as the tool's
// error, and the session's bearer on every ask.
func TestTheCheckinReadsTheWorkspaceThroughThePod(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	podEvidence(w, map[string]string{
		"read_file path:a.go": "the line a.go holds",
		"read_file path:big":  strings.Repeat("k", 40<<10),
		"read_file path:bad":  "!ERR no such file: bad",
	})
	script := &checkScript{answers: []checkinAnswer{
		answerTool("read_file", map[string]any{"path": "a.go"}),
		answerTool("read_file", map[string]any{"path": "big"}),
		answerTool("read_file", map[string]any{"path": "bad"}),
		answerArgs(map[string]any{"decision": "handover", "handover": "read enough"}),
	}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}},
		changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if ck == nil || ck.Handover != "read enough" {
		t.Fatalf("check-in = %+v, want the handover after the reads", ck)
	}
	if len(script.inputs) != 4 {
		t.Fatalf("%d calls, want three reads and the answer", len(script.inputs))
	}
	for _, ask := range w.worker.Tools() {
		if !strings.HasPrefix(ask, "read_file ") {
			t.Fatalf("the pod got ask %q, want reads alone", ask)
		}
	}
	auths := w.worker.Auths()
	tools := w.worker.Tools()
	if len(auths) < len(tools) {
		t.Fatalf("auths = %v for asks %v, want the session's bearer on every tool ask", auths, tools)
	}
	for _, a := range auths[len(auths)-len(tools):] {
		if !strings.HasPrefix(a, "Bearer ") {
			t.Fatalf("auths = %v, want the session's bearer on every tool ask", auths)
		}
	}
	if !strings.Contains(script.text(1), "the line a.go holds") {
		t.Fatalf("the second call lacks the read:\n%s", script.text(1))
	}
	const cap32 = 32 << 10
	if !strings.Contains(script.text(2), strings.Repeat("k", cap32)) || strings.Contains(script.text(2), strings.Repeat("k", cap32+1)) {
		t.Fatal("the big read does not ride cut at 32 KiB")
	}
	if !strings.Contains(script.text(3), "tool error: tool read_file: worker answered 400: no such file: bad") {
		t.Fatalf("the fourth call lacks the refused read:\n%s", script.text(3))
	}
}

// TestTheCheckinAnswersItsCardFactsAndItsTranscript answers the record and
// card questions itself: the card's digest leads card_facts with the
// figures behind it, and transcript_search finds a line of the parent
// session's record exactly.
func TestTheCheckinAnswersItsCardFactsAndItsTranscript(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	seedRecord(t, w, "s-dead-9",
		`{"kind":"model_call"}`,
		`{"kind":"command","detail":{"command":"grep beta x.go","exit":0}}`)
	script := &checkScript{answers: []checkinAnswer{
		answerTool("card_facts", nil),
		answerTool("transcript_search", map[string]any{"query": "beta"}),
		answerTool("transcript_search", map[string]any{"query": "zzz"}),
		answerArgs(map[string]any{"decision": "handover", "handover": "enough"}),
	}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		ParentSessionID: "s-dead-9",
		CheckInAsk:      &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, ParentSession: "s-dead-9", Stop: "wall clock"}},
		changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.CheckIn == nil || res.CheckIn.Handover != "enough" || len(script.inputs) != 4 {
		t.Fatalf("check-in %+v over %d calls, want the answers", res.CheckIn, len(script.inputs))
	}
	facts := script.text(1)
	if !strings.Contains(facts, "budget 2.00 spent 0.00 holds 0.00 EUR") || !strings.Contains(facts, "flags:") ||
		!strings.Contains(facts, `{"budget_eur":2`) {
		t.Fatalf("card_facts does not lead with the digest and carry the facts:\n%s", facts)
	}
	found := script.text(2)
	if !strings.Contains(found, "beta") || strings.Contains(found, `no line of the record holds`) {
		t.Fatalf("transcript_search did not answer its hit:\n%s", found)
	}
	if !strings.Contains(script.text(3), `no line of the record holds "zzz" (the match is exact and case-sensitive)`) {
		t.Fatalf("the miss is not said:\n%s", script.text(3))
	}
}

// TestTheCheckinPromptsCarryNoShapeAndNoToolList holds the four check-in
// personas: each speaks in paragraphs, spells no answer as JSON, names no
// tool list, and the line form rides the case check-in alone.
func TestTheCheckinPromptsCarryNoShapeAndNoToolList(t *testing.T) {
	const lineSentence = "This text is one short line or one short paragraph that a human reads on a card."
	for _, step := range []string{"checkin-gate", "checkin-session", "checkin-dead", "case-checkin"} {
		p, err := prompts.Build(step, nil)
		if err != nil {
			t.Fatalf("Build(%s): %v", step, err)
		}
		text := p.Text()
		if strings.Contains(text, `"decision":`) {
			t.Errorf("step %s spells the answer's shape:\n%s", step, text)
		}
		if strings.Contains(text, "Your tools:") {
			t.Errorf("step %s lists its tools:\n%s", step, text)
		}
		if strings.Contains(text, lineSentence) == (step != "case-checkin") {
			t.Errorf("step %s carries the line form %v, want it on the case check-in alone", step, strings.Contains(text, lineSentence))
		}
	}
}

// TestTheLastCallForcesTheAnswerTool walks a conversation to its call cap:
// every call posts the evidence tools with the answer tool appended and
// unforced, the tool answers name the calls left, and the last call posts
// the answer tool alone, forced, after asking for the answer.
func TestTheLastCallForcesTheAnswerTool(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	answers := make([]checkinAnswer, 20)
	for i := range answers[:19] {
		answers[i] = answerTool("card_facts", nil)
	}
	answers[19] = answerArgs(map[string]any{"decision": "continue"})
	script := &checkScript{answers: answers}
	script.start(w)
	_, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour},
		tripRepetition(w, script, "", doneLine()), tripCommands(24))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if script.taken() != 20 {
		t.Fatalf("%d calls, want the conversation run to its call cap", script.taken())
	}
	if !strings.Contains(script.text(0), "calls left 20,") {
		t.Fatalf("the statement does not name the calls left:\n%s", script.text(0))
	}
	for i := 0; i < 19; i++ {
		if script.forcedAt(i) {
			t.Fatalf("call %d forces a tool, want the answer left free", i)
		}
		if script.names(i)[len(script.names(i))-1] != factoryd.CheckinAnswerTool {
			t.Fatalf("call %d posts %v, want the answer tool appended", i, script.names(i))
		}
		if !strings.Contains(script.text(i+1), fmt.Sprintf("(calls left %d, your answer due within", 19-i)) {
			t.Fatalf("call %d's answer does not name the calls left:\n%s", i, script.text(i+1))
		}
	}
	if !script.forcedAt(19) || len(script.names(19)) != 1 || script.names(19)[0] != factoryd.CheckinAnswerTool {
		t.Fatalf("the last call posts %v forced %v, want the answer tool alone, forced", script.names(19), script.forcedAt(19))
	}
	if !strings.HasSuffix(script.text(19), "This is your last call: answer now through the answer tool.") {
		t.Fatalf("the last call does not end on the ask for the answer:\n%s", script.text(19))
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

// TestAContinueThatSteersNeedsItsGuidance refuses a continue whose guidance
// the answer carries blank, asks again, and clamps the guidance that names
// a shell timeout past the tool's ceiling while one within it stands.
func TestAContinueThatSteersNeedsItsGuidance(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		answerArgs(map[string]any{"decision": "continue", "guidance": "  "}),
		answerArgs(map[string]any{"decision": "continue",
			"guidance": "run bash check with a timeout of 1800000 ms, then one of 600000 ms stays"}),
	}}
	script.start(w)
	podEvidence(w, map[string]string{"read_file path:a.go": "the line a.go holds"})
	_, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		AgentTime: 3 * time.Hour},
		tripRepetition(w, script, "", doneLine()), tripCommands(24))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if !strings.Contains(script.text(1), "Your last answer was unreadable: a continue that steers needs its guidance") {
		t.Fatalf("the repair does not name the blank guidance:\n%s", script.text(1))
	}
	want := "run bash check with a timeout of 600000 ms, then one of 600000 ms stays"
	if len(messagesTo(w, want)) != 1 {
		t.Fatalf("the delivered guidance is not the clamped one:\n%q", w.worker.Posts())
	}
}

// TestAReverifyThatLeavesAFindingStandingIsAHandover takes a reverify whose
// verdicts leave a finding standing as a handover: a set with a standing
// finding verifies nothing.
func TestAReverifyThatLeavesAFindingStandingIsAHandover(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	const goodDrop = `{"kind":"line","path":"a.go","line":12,"ref":"head"},"why":"One."`
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"findings":[{"text":"the handler leaks","verdict":"dropped","evidence":` + goodDrop + `},{"text":"no test covers the handler","verdict":"confirmed"}],"decision":"reverify"}`),
	}}
	script.start(w)
	podEvidence(w, map[string]string{"evidence_line path:a.go line:12 ref:head": "a.go:12 at head 1a2b3c4: func handler() {"})
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
			{Text: "the handler leaks", Source: "review"},
			{Text: "no test covers the handler", Source: "review"},
		}}},
		func() error {
			if err := waitFor(w, script, len(script.answers)); err != nil {
				return err
			}
			w.moreLog("t1", doneLine())
			return nil
		}, changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || len(ck.Verdicts) != 2 {
		t.Fatalf("check-in = %+v, want the handover over the mixed reverify", ck)
	}
	if ck.Handover != "" {
		t.Fatalf("handover = %q, want the round to run as if the check-in gave no note", ck.Handover)
	}
}

// TestAMalformedAnswerArgumentsReachTheParserAsText feeds a final answer
// that arrives as the answer tool's arguments no JSON object: it is read as
// text, gets its repair round, and the second one fails the check-in to the
// human, never the silent handover of a refused call.
func TestAMalformedAnswerArgumentsReachTheParserAsText(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	script := &checkScript{answers: []checkinAnswer{
		{raw: `{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"answer","arguments":"{\"decision\":\"handover\",\"handover\":\"go"}}]},"finish_reason":"tool_calls"}],"usage":{"cost":0.01}}`},
		{raw: `{"choices": [{"message": {"content": null, "tool_calls": [{"function": {"name": "answer", "arguments": "{\"decision\": \"handover\", \"handover\": \"go on\"}"}}]}, "finish_reason": "tool_calls"}], "usage": {"cost": 0.01}}`},
	}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInDead, Stop: "wall clock"}},
		changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if script.taken() != 2 {
		t.Fatalf("%d calls, want the malformed answer and its repair past the cap too", script.taken())
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || ck.Handover != "go on" {
		t.Fatalf("check-in = %+v, want the repaired answer to stand", ck)
	}
	if !strings.Contains(script.text(1), "Your last answer was unreadable: not one JSON object") {
		t.Fatalf("the repair input does not name the malformed arguments:\n%s", script.text(1))
	}
}
