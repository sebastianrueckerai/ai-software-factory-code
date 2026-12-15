package session_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	w.task(kernel.Task{ID: "t1", Parent: "tp", Source: kernel.SourcePlan, Kind: "agent", Status: "running",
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
