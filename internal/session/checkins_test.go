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

// TestTheCheckinsStatementCarriesTheFindingsJudgedBefore runs the gate
// moment at a session's start: the statement lists the round's findings
// with their ids and sources, the review's verdict, the gates' outcome,
// the findings' history with the earlier rounds, and orders the sections.
func TestTheCheckinsStatementCarriesTheFindingsJudgedBefore(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	seedRecord(t, w, "s-rev-1", `{"kind":"model_call"}`)
	const cited = "a.go:3 at head 1a2b3c4: func handler() {"
	podEvidence(w, map[string]string{
		"evidence_line path:a.go line:3 ref:head": cited,
	})
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"findings":[{"text":"TasksByPR is undefined","verdict":"dropped","evidence":{"kind":"line","path":"a.go","line":3,"ref":"head"},"why":"a.go declares it at head."},{"text":"no test covers the handler","verdict":"dropped","evidence":{"kind":"record","record":1},"why":"The record shows the test at head."},{"text":"the merge rule reads oddly","verdict":"remark","why":"A style preference, not a defect."}],"decision":"handover","handover":"drop one, fix the other"}`),
	}}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{
		TaskID: "t1", Attempt: 1, Model: "factory/small", ParentSessionID: "s-rev-1",
		CheckInAsk: &factoryd.CheckInAsk{
			Moment: factoryd.CheckInGate, ParentSession: "s-rev-1",
			Findings: []factoryd.CheckFinding{
				{Text: "TasksByPR is undefined", Source: "review"},
				{Text: "no test covers the handler", Source: "review", PriorConfirmed: 1},
				{Text: "the merge rule reads oddly", Source: "review", PriorConfirmed: 2},
			},
			Priors: []factoryd.PriorFinding{{ID: "0123456789ab", Text: "notRunRow skips the audit row", Confirmed: 2, Dropped: 1}},
			Review: &factoryd.Review{Verdict: "concerns", Summary: "the handler grows a second cache layer without a test"},
		},
	}, changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != factoryd.CheckHandover || len(ck.Verdicts) != 3 {
		t.Fatalf("check-in = %+v, want the two verdicts under a handover", ck)
	}
	if got := ck.Verdicts["TasksByPR is undefined"]; got.State != factoryd.CheckDropped || got.Evidence != cited || got.Why != "a.go declares it at head." {
		t.Fatalf("dropped verdict = %+v, want the evidence as the pod read it", got)
	}
	if got := ck.Verdicts["no test covers the handler"]; got.State != factoryd.CheckDropped || got.Evidence != `record 1: {"kind":"model_call"}` {
		t.Fatalf("second verdict = %+v, want the drop on the record line the pod read", got)
	}
	if got := ck.Verdicts["the merge rule reads oddly"]; got.State != factoryd.CheckRemark || got.Why != "A style preference, not a defect." || got.Evidence != "" {
		t.Fatalf("remark verdict = %+v, want the note and no evidence", got)
	}
	if remarks := ck.Remarks; len(remarks) != 1 || remarks[0] != "the merge rule reads oddly" {
		t.Fatalf("remarks = %v, want the remarked finding", remarks)
	}
	in := script.text(0)
	if !strings.HasPrefix(in, "The field `handover` holds at most 2000 characters.\nreverify: every finding drops and the head is verified again.\n\nFindings:") {
		t.Fatalf("the gate statement does not open on its own opening:\n%s", in)
	}
	for _, want := range []string{
		"reverify: every finding drops and the head is verified again.",
		"f1: TasksByPR is undefined (from review)\n",
		"f2: no test covers the handler (from review)\n   confirmed once before\n",
		"f3: the merge rule reads oddly (from review)\n   confirmed 2 times before\n",
		"Earlier findings, judged before:\n0123456789ab: notRunRow skips the audit row (confirmed 2, dropped 1)\n",
		"The review that raised them (verdict concerns):\nthe handler grows a second cache layer without a test",
		"calls left 20, 10.00 EUR left in the project's judgment budget this month",
	} {
		if !strings.Contains(in, want) {
			t.Fatalf("the statement lacks %q:\n%s", want, in)
		}
	}
	// the finding's history line and the evidence kinds follow the findings
	history := strings.Index(in, "confirmed once before")
	earlier := strings.Index(in, "Earlier findings, judged before:")
	tail := strings.Index(in, "<<<SESSION-TAIL>>>")
	if history < 0 || earlier < 0 || tail < 0 || !(history < earlier && earlier < tail) {
		t.Fatalf("the sections are out of order: history %d, earlier %d, tail %d:\n%s", history, earlier, tail, in)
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

// TestTheStatementCarriesTheGatesThePullRequestAndTheTripQuestions runs a
// session-moment check-in whose ask carries the card's pull request and a
// detector's trip: the statement renders the pull request's standing, the
// size, cut and close questions, and the stuck rule with the trip's own
// words only, beside a gate moment's gates block.
func TestTheStatementCarriesTheGatesThePullRequestAndTheTripQuestions(t *testing.T) {
	const detail = `tool read called 3 times with the same arguments {"filePath":"/w/a.go"} after 2 nudges`
	for _, tc := range []struct {
		name string
		ask  *factoryd.CheckInAsk
		want []string
	}{
		{"a size trip", &factoryd.CheckInAsk{Moment: factoryd.CheckInSession, ParentSession: "s-live-9",
			Trip: &factoryd.TripReport{Detector: "size", Detail: "the card's remaining work against its bounds"}, Replan: true,
			PR: &factoryd.CheckInPRFacts{Number: 1946, Checks: factoryd.ChecksSuccess, GateTrigger: true}},
			[]string{
				"The size trip asks: will the rest of the card fit its bound, budget and time? Answer continue if it will, with guidance if the agent should wrap up. Answer replan if it will not.",
				"The card's pull request #1946: its checks are green, and it is the plan's criteria-gate trigger: its merge press runs the plan's criteria gate on its head.",
			}},
		{"an agent's cut", &factoryd.CheckInAsk{Moment: factoryd.CheckInSession, ParentSession: "s-live-9",
			Trip: &factoryd.TripReport{Detector: "agent_cut", Detail: "the agent asks to cut the card: r. Its parts: 1. a; 2. b"}, Replan: true,
			PR: &factoryd.CheckInPRFacts{Number: 1946, Checks: factoryd.ChecksSuccess}},
			[]string{
				"The agent asks to cut the card. Answer replan if the cut holds. Answer continue, with its guidance, if the card should finish as one card.",
				"The card's pull request #1946: its checks are green, and it is not the plan's criteria-gate trigger.",
			}},
		{"an agent's close", &factoryd.CheckInAsk{Moment: factoryd.CheckInSession, ParentSession: "s-live-9",
			Trip: &factoryd.TripReport{Detector: "agent_close", Detail: "the agent asks to close the card: r. Its evidence: e"}, Close: true},
			[]string{"The agent asks to close the card. Answer close if the record and the repository show that the card needs no change. Answer continue, with its guidance, if the card needs a change."}},
		{"an agent's close on a changed session", &factoryd.CheckInAsk{Moment: factoryd.CheckInSession, ParentSession: "s-live-9",
			Trip: &factoryd.TripReport{Detector: "agent_close", Detail: "the agent asks to close the card: r. Its evidence: e"}},
			[]string{"The agent asks to close the card, but the session changed files, so the card cannot close. Answer continue, with its guidance."}},
		{"a stuck churn trip", &factoryd.CheckInAsk{Moment: factoryd.CheckInSession, ParentSession: "s-live-4",
			Trip: &factoryd.TripReport{Detector: "churn", Detail: "4 writes to the same file in 6 minutes",
				Stuck: "stuck after the supervisor's message: churn: 4 writes to the same file in 6 minutes", Climbs: true},
			Messages: []string{"stop reading"}},
			[]string{
				"Guidance delivered to the agent this session:\n- stop reading\n",
				"Stuck rule: after a message, the churn detector tripped.\n",
				"- on this trip a handover moves the work to the stronger model, with your note as its next instruction.\n",
			}},
		{"a stuck same_call trip on the top rung", &factoryd.CheckInAsk{Moment: factoryd.CheckInSession, ParentSession: "s-live-4",
			Trip: &factoryd.TripReport{Detector: "same_call", Detail: detail,
				Stuck: "stuck after the supervisor's message: same_call: " + detail}},
			[]string{
				"Stuck rule: after the message, the same_call detector tripped with no file written since.\n",
				"- on this trip a handover ends the session, and the next session starts from your note.\n",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			checkinTask(t, w)
			script := &checkScript{answers: []checkinAnswer{
				answerText(`{"decision":"continue"}`),
			}}
			script.start(w)
			_, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
				CheckInAsk: tc.ask}, changeLine()+doneLine())
			if err != nil {
				t.Fatalf("RunSession: %v", err)
			}
			if script.taken() != 1 {
				t.Fatalf("%d calls, want the one answer call", script.taken())
			}
			in := script.text(0)
			for _, want := range tc.want {
				if !strings.Contains(in, want) {
					t.Fatalf("%s: the statement lacks %q:\n%s", tc.name, want, in)
				}
			}
		})
	}
	t.Run("the gate moment renders the gates of the round", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		script := &checkScript{answers: []checkinAnswer{
			answerText(dropOne(`{"kind":"line","path":"a.go","line":12,"ref":"head"}`, `"One."`)),
		}}
		script.start(w)
		podEvidence(w, map[string]string{"evidence_line path:a.go line:12 ref:head": "a.go:12 at head 1a2b3c4: func handler() {"})
		_, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
			CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate,
				Findings: []factoryd.CheckFinding{{Text: "the handler leaks", Source: "review"}},
				Gates: &factoryd.GateResults{Policy: factoryd.PolicyGate{Class: "normal", Outcome: "auto", MergeRule: "auto"},
					Reproduction: factoryd.ReproResult{Ran: true, Command: "go test ./...", Exit: 0}, ChecksPassed: true}}},
			changeLine()+doneLine())
		if err != nil {
			t.Fatalf("RunSession: %v", err)
		}
		in := script.text(0)
		for _, want := range []string{
			"The gates:\n- risk class normal is auto (merge rule auto)",
			`reproduction "go test ./..." exited 0 at the head`,
			"checks green",
		} {
			if !strings.Contains(in, want) {
				t.Fatalf("the gate statement lacks %q:\n%s", want, in)
			}
		}
	})
}
