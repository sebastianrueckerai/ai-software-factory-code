package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// Every composer of a session's stop names the kind of its case: the ask's
// source and its reason's opening give it. The state machine's composers are
// internal/taskflow's test.
func TestASessionStopNamesItsKindAndFacts(t *testing.T) {
	session := func(out sessionOutcome) cases.Stop {
		res := sessionResult(sessionSpec{id: "s1"}, out)
		return cases.Stop{Reason: res.Reason, Kind: res.Kind}
	}
	escalate := func(kind sessionfacts.TripKind, reason string) sessionOutcome {
		return sessionOutcome{trip: &sessionfacts.Trip{Kind: kind}, decision: &sessionfacts.Decision{Action: sessionfacts.ActionEscalate, Reason: reason}}
	}
	for _, tc := range []struct {
		name  string
		stop  cases.Stop
		kind  casekinds.CaseKind
		facts map[string]any
	}{
		{"the agent's ask", session(escalate(sessionfacts.TripAgentEscalation, cases.AgentAsk{Question: "Which file?", Reason: "open", Recommendation: "a.txt"}.ReasonText())), casekinds.CaseAgentEscalate, nil},
		{"the agent's question to the author", session(escalate(sessionfacts.TripAgentInfoRequest, cases.InfoRequestReason("Which browser?", "the steps", "the version"))), casekinds.CaseAgentRequestInfo, nil},
		{"the supervisor's escalation", session(escalate(sessionfacts.TripLoop, "the agent runs one command again and again")), casekinds.CaseOther, nil},
		{"a refused start", session(sessionOutcome{start: &sessionfacts.StartFailure{Step: sessionfacts.StepImagePull, Text: "start failed: image pull: not found"}}), casekinds.CaseOther, nil},
		{"the budget's refused start", session(sessionOutcome{start: &sessionfacts.StartFailure{Step: sessionfacts.StepBudget, Text: activityio.BudgetRefused + ": 0.02 EUR left"}}), casekinds.CaseBudgetFloor, nil},
		{"the content filter", session(sessionOutcome{result: &harness.Result{Summary: "error 1301: unsafe or sensitive content"}}), casekinds.CaseContentFilter, nil},
	} {
		if tc.stop.Reason == "" || tc.stop.Kind != tc.kind || !reflect.DeepEqual(tc.stop.Facts, tc.facts) {
			t.Errorf("%s: %q names %s %v; want %s %v", tc.name, tc.stop.Reason, tc.stop.Kind, tc.stop.Facts, tc.kind, tc.facts)
		}
	}
}

// scriptedChat answers the check-in's calls in order through the answer
// tool and keeps each call's input.
type scriptedChat struct {
	answers []map[string]any
	inputs  []string
}

func (c *scriptedChat) Call(_ context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	c.inputs = append(c.inputs, in.Input)
	return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: c.answers[len(c.inputs)-1]}, nil
}

// A scheduled check-in, which no detector started, stops a session only on
// a failure it names from the closed kinds and the lines of the session's
// record that show it, each read at the call; continue needs neither, and
// a conversation that gives no readable answer continues. A detector's
// check-in keeps every answer without them.
func TestAScheduledCheckinStopsOnlyOnANamedFailure(t *testing.T) {
	record := []byte(`{"kind":"file_change","detail":{"path":"a.go"}}` + "\n" + `{"kind":"command","detail":{"command":"go test ./...","exit":0}}` + "\n")
	ask := func(detector sessionfacts.TripKind) *gateresults.CheckInAsk {
		return &gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: "s1",
			Trip: &sessionfacts.TripReport{Detector: detector, Detail: "the detail"}}
	}
	handover := func(extra ...any) map[string]any {
		a := map[string]any{"decision": "handover", "handover": "start again from the issue"}
		for i := 0; i < len(extra); i += 2 {
			a[extra[i].(string)] = extra[i+1]
		}
		return a
	}
	const refusal = "Your last answer was unreadable: a scheduled check-in stops a session only on a failure it names: answer continue, or name the failure in `failure` and the lines of this session's record that show it in `steps`. Answer again"
	for _, tc := range []struct {
		name     string
		detector sessionfacts.TripKind
		answers  []map[string]any
		decision string
		failure  string
		steps    []int
		repair   string // what the second call's input holds; "" for one call
	}{
		{"a stop without its failure is refused, the repaired one stops", sessionfacts.TripCheckIn,
			[]map[string]any{handover(), handover("failure", "off_goal", "steps", []any{2.0})},
			sessionfacts.CheckHandover, "off_goal", []int{2}, refusal},
		{"a failure without its steps is refused", sessionfacts.TripCheckIn,
			[]map[string]any{handover("failure", "wrong_premise"), handover("failure", "wrong_premise", "steps", []any{1.0, 2.0})},
			sessionfacts.CheckHandover, "wrong_premise", []int{1, 2}, refusal},
		{"a line the record lacks is refused", sessionfacts.TripCheckIn,
			[]map[string]any{handover("failure", "off_goal", "steps", []any{3.0}), handover("failure", "off_goal", "steps", []any{1.0})},
			sessionfacts.CheckHandover, "off_goal", []int{1},
			"`steps` names 3: the session's record holds 2 lines, not 3. Name lines of this session's record by the numbers transcript_read shows, or answer continue. Answer again"},
		{"a measured failure is no kind of its own", sessionfacts.TripCheckIn,
			[]map[string]any{handover("failure", "no_write", "steps", []any{1.0}), handover("failure", "needs_human", "steps", []any{1.0})},
			sessionfacts.CheckHandover, "needs_human", []int{1},
			`unknown failure "no_write"; allowed: off_goal, wrong_premise, goal_met, needs_human. Answer again`},
		{"continue needs nothing", sessionfacts.TripCheckIn,
			[]map[string]any{{"decision": "continue"}}, cases.ActContinue, "", nil, ""},
		{"no readable answer continues", sessionfacts.TripCheckIn,
			[]map[string]any{handover(), handover()}, cases.ActContinue, "", nil, refusal},
		{"a detector's check-in stops without them", sessionfacts.TripRepetition,
			[]map[string]any{handover()}, sessionfacts.CheckHandover, "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := &scriptedChat{answers: tc.answers}
			out := (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", ask(tc.detector), record, chat,
				&runnerTools{parent: record}, 20, 5, 2000, 10*time.Minute)
			if out.Decision != tc.decision || out.Record.Decision != tc.decision || out.Record.Failure != tc.failure || !slices.Equal(out.Record.Steps, tc.steps) {
				t.Fatalf("outcome %s (%s: %s), record %+v; want %s on %q at %v", out.Decision, out.ReasonKind, out.Reason, out.Record, tc.decision, tc.failure, tc.steps)
			}
			if len(chat.inputs) != len(tc.answers) {
				t.Fatalf("calls = %d, want %d", len(chat.inputs), len(tc.answers))
			}
			if tc.repair != "" && !strings.Contains(chat.inputs[1], tc.repair) {
				t.Fatalf("the repair input lacks %q:\n%s", tc.repair, chat.inputs[1])
			}
			if tc.name == "no readable answer continues" && (out.ReasonKind != sessionfacts.CheckUnreadable || !strings.HasPrefix(out.Reason, "check-in answer unreadable: ")) {
				t.Fatalf("outcome %+v, want the unreadable answer's kind and reason", out)
			}
			scheduledLine := strings.Contains(chat.inputs[0], "The scheduled check asks one question: is this session still working toward its card's goal?")
			props := MomentAnswerTool(ask(tc.detector)).Parameters.(map[string]any)["properties"].(map[string]any)
			failure, named := props["failure"].(map[string]any)
			_, steps := props["steps"]
			if want := tc.detector == sessionfacts.TripCheckIn; scheduledLine != want || named != want || steps != want ||
				want && !slices.Equal(failure["enum"].([]string), []string{"off_goal", "wrong_premise", "goal_met", "needs_human"}) {
				t.Fatalf("for %s the statement's question shows %v, the answer's failure %v and steps %v:\n%s", tc.detector, scheduledLine, failure, steps, chat.inputs[0])
			}
		})
	}
}

// toolsChat records each call's tools and tool choice and answers from its script: a tool name
// with no arguments is an evidence call.
type toolsChat struct {
	script  []string
	tools   [][]string
	choices []any
	inputs  []string
}

func (c *toolsChat) Call(_ context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	var names []string
	for _, t := range in.Tools {
		names = append(names, t.Name)
	}
	c.tools, c.choices, c.inputs = append(c.tools, names), append(c.choices, in.ToolChoice), append(c.inputs, in.Input)
	if name := c.script[len(c.inputs)-1]; name != CheckinAnswerTool {
		return CheckinResponse{ToolName: name, ToolArgs: map[string]any{}}, nil
	}
	return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: map[string]any{"decision": "continue"}}, nil
}

// A check-in of 3 calls posts the same tools on its last call as on the first, so the provider's
// cache keeps the prefix, and forces the answer by the tool choice alone. A last call that asks for
// an evidence tool anyway runs nothing and gets one more call, which answers; a second such call is
// the call cap.
func TestACheckinsLastCallKeepsTheToolsAndForcesTheAnswerByItsChoice(t *testing.T) {
	record := []byte(`{"kind":"file_change","detail":{"path":"a.go"}}` + "\n")
	ask := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: "s1",
		Trip: &sessionfacts.TripReport{Detector: sessionfacts.TripRepetition, Detail: "the detail"}}
	run := func(script ...string) (*toolsChat, gateresults.CheckInOutcome) {
		chat := &toolsChat{script: script}
		out := (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", ask, record, chat,
			&runnerTools{parent: record}, 3, 5, 2000, 10*time.Minute)
		return chat, out
	}
	chat, out := run("transcript_read", "transcript_read", CheckinAnswerTool)
	if out.Decision != cases.ActContinue || len(chat.tools) != 3 {
		t.Fatalf("outcome %s after %d calls, want continue after 3", out.Decision, len(chat.tools))
	}
	if !slices.Equal(chat.tools[2], chat.tools[0]) || !slices.Contains(chat.tools[0], CheckinAnswerTool) || len(chat.tools[0]) < 2 {
		t.Fatalf("tools: first call %v, last call %v; want the same evidence and answer tools", chat.tools[0], chat.tools[2])
	}
	if chat.choices[0] != nil || !reflect.DeepEqual(chat.choices[2], ForcedToolChoice(CheckinAnswerTool)) {
		t.Fatalf("tool choices %v, want none, then the answer tool forced", chat.choices)
	}

	chat, out = run("transcript_read", "transcript_read", "transcript_read", CheckinAnswerTool)
	if out.Decision != cases.ActContinue || len(chat.tools) != 4 || !strings.Contains(chat.inputs[3], "transcript_read was not run: this was your last call. Answer now through the answer tool.") {
		t.Fatalf("outcome %s after %d calls, want continue after the repair call", out.Decision, len(chat.tools))
	}
	if _, out = run("transcript_read", "transcript_read", "transcript_read", "transcript_read"); out.ReasonKind != sessionfacts.CheckCallCap {
		t.Fatalf("outcome %+v, want the call cap", out)
	}
}

// A line the pod sent while a check-in judged its stall is a sign of life when it is an envelope,
// and it stays the stream's next line, the rest after it; with no line waiting the stream is as it
// was.
func TestALineThatWaitsIsTakenAndPutBackAtTheStreamsHead(t *testing.T) {
	ctx := context.Background()
	quiet := make(chan []byte)
	if lines := quiet; delivered(ctx, &lines) || lines != quiet {
		t.Fatal("an empty stream delivered, or was replaced")
	}
	for _, c := range []struct {
		first string
		want  bool
	}{
		{`{"type":"event","event":{"kind":"model_call"}}`, true},
		{`{"type":"result","result":{"success":true,"summary":"done"}}`, true},
		{`worker: opencode serve started`, false},
	} {
		src := make(chan []byte)
		go func() {
			defer close(src)
			src <- []byte(c.first)
			src <- []byte("second")
		}()
		lines, life := src, false
		for lines == src {
			life = delivered(ctx, &lines)
		}
		if life != c.want {
			t.Fatalf("%s: delivered = %v, want %v", c.first, life, c.want)
		}
		var got []string
		for l := range lines {
			got = append(got, string(l))
		}
		if len(got) != 2 || got[0] != c.first || got[1] != "second" {
			t.Fatalf("%s: the stream reads %q, want the line, then the rest", c.first, got)
		}
	}
}

// measuredWork feeds a report session's supervisor n reads, the first n-1 of 7 ms and perRead
// bytes each and the last with what is left of toolMs and toolBytes, then the model call that
// ended its last step with finish, out and reasoning tokens, and returns what the work measured.
func measuredWork(t *testing.T, n, toolMs, toolBytes, perRead int, finish string, out, reasoning float64, ran time.Duration) (sessionWork, []string) {
	t.Helper()
	s, err := NewSupervisor(SupervisorConfig{NoProgressAfter: time.Hour, WallClockCap: 10 * time.Hour, RepetitionEvents: 1000, ReadOnly: true}, time.Unix(0, 0), time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i := 1; i <= n; i++ {
		ms, bytes := 7, perRead
		if i == n {
			ms, bytes = toolMs-7*(n-1), toolBytes-perRead*(n-1)
		}
		p := fmt.Sprintf("/workspace/repo/f%d.go", i)
		paths = append(paths, p)
		s.Event(harness.Event{Kind: harness.EventToolCall, Detail: map[string]any{"tool": "read", "status": "completed",
			"args": map[string]any{"filePath": p}, "duration_ms": float64(ms), "bytes": float64(bytes)}}, time.Unix(int64(i), 0))
	}
	s.Event(harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": finish,
		"tokens": map[string]any{"output": out, "reasoning": reasoning}}}, time.Unix(100, 0))
	w := s.Work()
	w.ran = ran
	return w, paths
}

// The two criteria sessions of 2026-12-22 that filed nothing: each last model step was cut at
// 65536 output tokens, then the supervisor stopped the session, and their reads took 304 ms and
// 202 ms of 33 and 29 minutes and 55031 and 43638 bytes. The finding names the cut with its
// numbers, the stop with its kind and the way on from the cut, and no reads: light reads change
// nothing the next session does.
func TestAPlannerSessionThatFiledNothingIsToldItsMeasuredCause(t *testing.T) {
	tools := []string{policy.ToolFileCriteria, policy.ToolManual, policy.ToolDigest}
	for _, c := range []struct {
		name                              string
		reads, toolMs, toolBytes, perRead int
		output, reasoning                 float64
		ran                               time.Duration
		trip, wantTokens                  string
	}{
		{"s-ef37a435acdc", 41, 304, 55031, 1342, 4391, 61145, 1969125 * time.Millisecond,
			"no harness events for 23m9s, a model call open for 23m9s", "65536 output tokens (61145 of them reasoning)"},
		{"s-05b0725bcf05", 27, 202, 43638, 1600, 4008, 61528, 1748378 * time.Millisecond,
			"no harness events for 23m13s, a model call open for 23m13s", "65536 output tokens (61528 of them reasoning)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			work, _ := measuredWork(t, c.reads, c.toolMs, c.toolBytes, c.perRead, "length", c.output, c.reasoning, c.ran)
			out := sessionOutcome{trip: &sessionfacts.Trip{Kind: sessionfacts.TripNoProgress, Detail: c.trip},
				result: &harness.Result{Summary: "opencode serve: context canceled"}, work: work}
			got := noPlanFindings(stepPlanCriteria, policy.StepChange{}, "", out.endWhy(4*time.Hour, tools), work, tools)
			want := []string{
				"plan: the session ended without filing through the file_criteria tool",
				"plan: the session ended without a last message: its last finished model step was cut at its output limit after " +
					c.wantTokens + "; then the supervisor stopped the session on no_progress: " + c.trip,
				"plan: a model step cut at its output limit loses the answer it was writing: file earlier and smaller",
			}
			if !slices.Equal(got, want) {
				t.Fatalf("findings =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A step with item writers stores one item per call; reads that took half the session's time are
// what the work measured, and the finding says how to read less; a session whose time ran out
// says so after the cut; a session that went idle keeps the worker's words, which name the cut.
func TestTheWayOnFollowsTheMeasuredCause(t *testing.T) {
	work, _ := measuredWork(t, 2, 600, 100, 50, "length", 2000, 62000, time.Second)
	got := noPlanFindings(stepPlanCards, policy.StepChange{}, "", "x", work, []string{policy.ToolPutCard, policy.ToolWriteBrief, policy.ToolEditBrief, policy.ToolFileCards})
	if want := "plan: a model step cut at its output limit loses the answer it was writing: store one item per call with put_card, write_brief and edit_brief"; got[2] != want {
		t.Fatalf("cut finding = %q, want %q", got[2], want)
	}
	replan := noPlanFindings(StepPlanReplan, policy.StepChange{}, "", "x", work, []string{policy.ToolPutSpec, policy.ToolPutCriterion, policy.ToolPutCard, policy.ToolPlanDrop, policy.ToolFileReplan})
	if want := "plan: a model step cut at its output limit loses the answer it was writing: store one item per call with put_spec, put_criterion and put_card"; replan[2] != want {
		t.Fatalf("replan's cut finding = %q, want %q", replan[2], want)
	}
	if want := "the planner session read 2 files before it ended, 100 bytes in 600ms of tool calls: /workspace/repo/f1.go, /workspace/repo/f2.go. Their text ended with it: outline the code files and read only the ranges the plan needs."; got[3] != want {
		t.Fatalf("reads finding = %q, want %q", got[3], want)
	}
	wall := sessionOutcome{trip: &sessionfacts.Trip{Kind: sessionfacts.TripWallClock}, work: work}
	if got, want := wall.endWhy(4*time.Hour, []string{policy.ToolPutCard, policy.ToolWriteBrief, policy.ToolEditBrief, policy.ToolFileCards}), "its last finished model step was cut at its output limit after 64000 output tokens (62000 of them reasoning); then the session's 4h of agent time ran out before it reported: store one item per call with put_card, write_brief and edit_brief"; got != want {
		t.Fatalf("why = %q, want %q", got, want)
	}
	if got, want := wall.endWhy(4*time.Hour, []string{policy.ToolManual}), "its last finished model step was cut at its output limit after 64000 output tokens (62000 of them reasoning); then the session's 4h of agent time ran out before it reported: report early, and a large report in parts"; got != want {
		t.Fatalf("why of a step with no item writer = %q, want %q", got, want)
	}
	idle := sessionOutcome{result: &harness.Result{Summary: "the agent's last model step finished on \"length\""}, work: work}
	if got := idle.endWhy(4*time.Hour, nil); got != idle.result.Summary {
		t.Fatalf("why = %q, want the worker's words", got)
	}
}

// A stored filing's line names the tool and the revision a last step's hand-in stored.
func TestAStoredFilingsLineNamesWhatWasStored(t *testing.T) {
	for _, c := range []struct {
		tool     string
		revision int
		want     string
	}{
		{policy.ToolFileSpec, 0, "file_spec stored"},
		{policy.ToolFileCards, 3, "file_cards stored the plan as revision 3"},
		{policy.ToolFileScreening, 0, "file_screening stored"},
	} {
		if got := filedSummary(c.tool, c.revision); got != c.want {
			t.Errorf("%s = %q, want %q", c.tool, got, c.want)
		}
	}
}

// The agent time cap's note on a plan card counts the draft's cards' rows
// and their briefs apart, and every item stored with findings, a brief's
// too: a spec, two criteria (one with a finding), two rows and one brief
// with a finding make two with findings.
func TestTheDraftNoteCountsTheBriefsAndTheirFindings(t *testing.T) {
	d := PlanDraft{Items: []DraftItem{
		{Kind: draftSpec, ID: draftSpec},
		{Kind: draftCriterion, ID: "a", Findings: []string{"x"}},
		{Kind: draftCriterion, ID: "b"},
		{Kind: draftCard, ID: "api"},
		{Kind: draftCard, ID: "web"},
		{Kind: draftBrief, ID: "api", Findings: []string{"y", "z"}},
	}}
	if got, want := draftHolds(d), "The planner's draft holds a spec, 2 criteria, 2 cards and 1 brief, 2 of them with findings."; got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
}

// A check-in whose stop speaks after its first call lets that call end, its context never cut,
// and makes no call after it: the outcome hands up with the stop's words.
func TestACheckinsStopEndsItBeforeItsNextCall(t *testing.T) {
	record := []byte(`{"kind":"file_change","detail":{"path":"a.go"}}` + "\n")
	ask := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: "s1",
		Trip: &sessionfacts.TripReport{Detector: sessionfacts.TripRepetition, Detail: "the detail"}}
	chat := &toolsChat{script: []string{"transcript_read", "transcript_read", CheckinAnswerTool}}
	ctx := WithCallStop(context.Background(), func() string {
		if len(chat.inputs) > 0 {
			return "the session took the replan ask during the check-in"
		}
		return ""
	})
	out := (&session{runnerBase: &runnerBase{}}).RunCheckin(ctx, "t1", "big", ask, record, chat, &runnerTools{parent: record}, 3, 5, 2000, 10*time.Minute)
	if len(chat.inputs) != 1 || out.Decision != cases.RungHandUp || out.Reason != "the session took the replan ask during the check-in" {
		t.Fatalf("%d calls, outcome %s %q; want one call, then the hand-up with the stop's words", len(chat.inputs), out.Decision, out.Reason)
	}
}

// factoryd's stop during a start check-in's call lets that call end and makes no call after it:
// the check-in ends with the words that hand the session back to the next factoryd.
func TestAStartCheckinFactorydStopsMakesNoCallAfterTheOneInFlight(t *testing.T) {
	record := []byte(`{"kind":"file_change","detail":{"path":"a.go"}}` + "\n")
	ask := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, ParentSession: "s1", Stop: "wall clock"}
	stop := make(chan struct{})
	chat := &stopChat{toolsChat: toolsChat{script: []string{"transcript_read", "transcript_read", CheckinAnswerTool}}, stop: stop}
	out := (&session{runnerBase: &runnerBase{}}).RunCheckin(rollStop(context.Background(), stop), "t1", "big", ask, record, chat, &runnerTools{parent: record}, 3, 5, 2000, 10*time.Minute)
	if len(chat.inputs) != 1 || out.Reason != checkinRolled {
		t.Fatalf("%d calls, outcome %s %q; want one call, then the stop's words", len(chat.inputs), out.Decision, out.Reason)
	}
}

// stopChat is toolsChat that closes stop during its first call, as a roll's SIGTERM comes.
type stopChat struct {
	toolsChat
	stop chan struct{}
}

func (c *stopChat) Call(ctx context.Context, task, alias string, in CheckinRequest) (CheckinResponse, error) {
	if len(c.inputs) == 0 {
		close(c.stop)
	}
	return c.toolsChat.Call(ctx, task, alias, in)
}

// The line bound reads in one wording for each reader: the planner's facts
// name the direct track's and hold each filed card to it, a coding
// session's name its card's, which adds the card's opened proofs' lines,
// and the track step's facts state the bound alone, as its paragraph asks
// the question.
func TestTheLineBoundReadsInOneWording(t *testing.T) {
	planner := SessionFacts{BudgetEUR: 2, TimeLeft: 30 * time.Minute, LineBound: 600}.Line()
	if want := " The direct track's line bound: at most 600 changed lines, added plus deleted, tests included, lock files left out. Size each card you file under it. The gate holds a card to it, plus the lines of the tests it opens to the card, and each session reads its own bound in its own facts, so a brief names none."; !strings.HasSuffix(planner, want) {
		t.Errorf("the planner's facts %q, want them to end %q", planner, want)
	}
	coding := SessionFacts{BudgetEUR: 2, TimeLeft: 30 * time.Minute, Attempt: 1, Sessions: 3, LineBound: 640}.Line()
	if want := "; session 1 of the 3 the policy allows before a human is asked. This card's line bound: at most 640 changed lines, added plus deleted, tests included, lock files left out."; !strings.HasSuffix(coding, want) {
		t.Errorf("the coding session's facts %q, want them to end %q", coding, want)
	}
	if got, _ := trackFacts(600); got != "The direct track's line bound: at most 600 changed lines, added plus deleted, tests included, lock files left out." {
		t.Errorf("the track step's facts %q", got)
	}
}

// Each follow-up finding names the put that fixes it: the card put again
// with another card of its stage, with the words, or without the line.
func TestAFollowUpFindingNamesThePutThatFixesIt(t *testing.T) {
	card := plans.PlanCard{Key: "links", FollowUps: []answers.FollowUp{{What: "docs"}, {What: "docs", Card: "links"}, {What: "docs", Card: "ghost"}, {Card: "stats"}}}
	got := followUpFindings([]plans.PlanCard{card, {Key: "stats"}})
	want := []string{
		"plan: card links names follow-up work for no card: put_card it with the other card of this stage that does it, or without the line",
		"plan: card links names follow-up work for itself: put_card it with the other card of this stage that does it, or without the line",
		"plan: card links names follow-up work for card ghost, which this stage lacks: put_card that card, or put_card links without the line",
		"plan: card links names follow-up work for card stats in no words: put_card it with what that card does, or without the line",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("findings =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An evidence call is cut where the answer and its repair keep twice a
// fifth of the time left each, or twice the longest call so far each, at
// least 90 s each: of a 10-minute check-in at 40 s with 20 s the longest,
// the call made then ends at 2m32s (112 s, a fifth of the 560 s left, so
// 448 s stay). With 3 minutes the longest call, the reserve of 12 minutes
// is past the cap, and the answer is due at once.
func TestAnEvidenceCallLeavesTheAnswerAndItsRepairTwiceItsOwnTime(t *testing.T) {
	for _, tc := range []struct {
		elapsed, longest, want time.Duration
	}{
		{40 * time.Second, 20 * time.Second, 2*time.Minute + 32*time.Second},
		{0, 0, 2 * time.Minute},
		{5 * time.Minute, 20 * time.Second, 6 * time.Minute},
		{7 * time.Minute, 3 * time.Minute, 0},
	} {
		if got := evidenceDue(10*time.Minute, tc.elapsed, tc.longest); got != tc.want {
			t.Errorf("evidenceDue(10m, %s, %s) = %s, want %s", tc.elapsed, tc.longest, got, tc.want)
		}
	}
}

// measuredChat replays the calls of a measured check-in: each evidence call
// runs its measured time, or until its deadline, and asks for card_facts;
// each forced call runs its measured time, the first answers unreadable and
// the next readable.
type measuredChat struct {
	evidence, forced []time.Duration
	calls            []time.Duration
}

func (c *measuredChat) Call(ctx context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	at := time.Now()
	defer func() { c.calls = append(c.calls, time.Since(at)) }()
	run := func(d time.Duration) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if in.ToolChoice == nil {
		d := c.evidence[0]
		c.evidence = c.evidence[1:]
		if err := run(d); err != nil {
			return CheckinResponse{}, err
		}
		return CheckinResponse{ToolName: "card_facts", ToolArgs: map[string]any{}}, nil
	}
	d := c.forced[0]
	c.forced = c.forced[1:]
	if err := run(d); err != nil {
		return CheckinResponse{}, err
	}
	if len(c.forced) > 0 {
		return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: map[string]any{"decision": "bogus"}}, nil
	}
	return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: map[string]any{"decision": "handover", "handover": "Edit cmd/fake-provider/main.go now."}}, nil
}

// answeringTools answers every tool at once.
type answeringTools struct{}

func (answeringTools) Tool(context.Context, string, map[string]any) (string, bool, error) {
	return "{}", false, nil
}

// The two start check-ins of card #3108 ran into their 10-minute cap: an
// evidence call cut at 117 s, then at 208.5 s, the forced answer refused and
// its repair cut by the cap. Replayed with their measured calls, the answer
// comes once an evidence call twice the longest would leave its reserve
// short, and the repair answers inside the cap. The first: after the
// 102.0 s call at 3m10s, a 204 s call and the 816 s reserve it needs pass
// the cap, so the answer (92.7 s) and its repair (141.7 s) end at 7m4s.
// The second: after the 61.8 s call at 1m31s, the answer (212.9 s) and its
// repair, as long, end at 8m37s.
func TestTheMeasuredStartCheckinsAnswerInsideTheirCap(t *testing.T) {
	ms := func(ns ...int64) []time.Duration {
		out := make([]time.Duration, len(ns))
		for i, n := range ns {
			out[i] = time.Duration(n)
		}
		return out
	}
	for name, tc := range map[string]struct {
		chat  *measuredChat
		calls int
		took  time.Duration
	}{
		"session 2's": {&measuredChat{evidence: ms(6873682976, 17648673600, 7427955461, 15365015046, 19621951650, 20726428985, 102041344433, 58467573233, 117156570923),
			forced: ms(92650130223, 141662158696)}, 9, 424017341070},
		"session 3's": {&measuredChat{evidence: ms(7519811637, 11234265940, 10666293937, 61817100368, 208499780633),
			forced: ms(212886783844, 212886783844)}, 6, 517011039570},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gate := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInGate, ParentSession: "s1"}
				out := (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", gate, nil, tc.chat,
					answeringTools{}, 20, 5, 2000, 10*time.Minute)
				var took time.Duration
				for _, d := range tc.chat.calls {
					took += d
				}
				if out.Decision != sessionfacts.CheckHandover || out.Handover != "Edit cmd/fake-provider/main.go now." || len(tc.chat.calls) != tc.calls || took != tc.took {
					t.Errorf("%s %q after %d calls in %s; want the repair's handover after %d calls in %s", out.Decision, out.Handover, len(tc.chat.calls), took, tc.calls, tc.took)
				}
			})
		})
	}
}

// dueChat's first call runs 20 s and asks for card_facts; its second
// keeps its input and answers.
type dueChat struct{ second string }

func (c *dueChat) Call(_ context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	if c.second == "" && in.ToolChoice == nil && !strings.Contains(in.Input, "card_facts") {
		time.Sleep(20 * time.Second)
		return CheckinResponse{ToolName: "card_facts", ToolArgs: map[string]any{}}, nil
	}
	c.second = in.Input
	return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: map[string]any{"decision": "handover", "handover": "go on"}}, nil
}

// The due the conversation shows is when the answer is asked: after a
// 20 s evidence call of a 10-minute check-in, the answer comes once a
// call of 40 s would leave less than the 180 s reserve (twice 90 s, as
// twice 40 s is less), at 6m20s, so the call's answer says 6m0s are left.
func TestTheCheckinShowsTheDueItKeeps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		chat := &dueChat{}
		gate := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInGate, ParentSession: "s1"}
		(&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", gate, nil, chat, answeringTools{}, 20, 5, 2000, 10*time.Minute)
		if !strings.Contains(chat.second, "your answer due within 6m0s") {
			t.Fatalf("the second call's input lacks the due of 6m0s:\n%s", chat.second)
		}
	})
}

// stallChat answers nothing: each call runs until its context ends.
type stallChat struct{ calls int }

func (c *stallChat) Call(ctx context.Context, _, _ string, _ CheckinRequest) (CheckinResponse, error) {
	c.calls++
	<-ctx.Done()
	return CheckinResponse{}, ctx.Err()
}

// A check-in at a session's start that gives no answer, at its time cap or
// after an unreadable repair, judged nothing: the session runs on the
// findings as the gates raised them, with no note, and the record keeps the
// failure's kind. A detector's check-in hands up as before. An evidence call
// that runs into the answer's reserve is cut and the answer is asked next.
func TestACheckinAtTheStartThatGivesNoAnswerLetsTheSessionRun(t *testing.T) {
	gate := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInGate, ParentSession: "s1",
		Findings: []sessionfacts.CheckFinding{{Text: "this card changes .forgejo/layers/go.mod"}}}
	dead := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, ParentSession: "s1", Stop: "no push"}
	trip := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: "s1",
		Trip: &sessionfacts.TripReport{Detector: sessionfacts.TripRepetition, Detail: "the detail"}}
	unreadable := []map[string]any{{"decision": "bogus"}, {"decision": "bogus"}}
	run := func(ask *gateresults.CheckInAsk, chat checkinChat, timeCap time.Duration) gateresults.CheckInOutcome {
		return (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", ask, nil, chat,
			&runnerTools{}, 20, 5, 2000, timeCap)
	}
	stall := &stallChat{}
	out := run(gate, stall, 300*time.Millisecond)
	if out.Decision != sessionfacts.CheckHandover || out.Handover != "" ||
		out.ReasonKind != sessionfacts.CheckTimeCap || out.Reason != "check-in time cap reached after 300ms" || out.Record.Decision != sessionfacts.CheckHandover {
		t.Fatalf("gate at the time cap: %+v, record %+v; want a handover with no note under checkin_time_cap", out, out.Record)
	}
	if stall.calls != 1 {
		t.Fatalf("gate at the time cap: %d calls, want the answer call at once, as the cap holds no reserve", stall.calls)
	}
	for name, ask := range map[string]*gateresults.CheckInAsk{"gate": gate, "dead": dead} {
		out := run(ask, &scriptedChat{answers: unreadable}, 10*time.Minute)
		if out.Decision != sessionfacts.CheckHandover || out.Handover != "" || out.ReasonKind != sessionfacts.CheckUnreadable {
			t.Fatalf("%s unreadable: %+v; want a handover with no note under checkin_unreadable", name, out)
		}
	}
	if out := run(trip, &scriptedChat{answers: unreadable}, 10*time.Minute); out.Decision != cases.RungHandUp || out.ReasonKind != sessionfacts.CheckUnreadable {
		t.Fatalf("detector unreadable: %+v; want the hand-up under checkin_unreadable", out)
	}
}

// A check-in's first evidence call, of a 10-minute check-in with no call
// before it, is cut at 2m0s: as if it ran a fifth of the 10 minutes, the
// answer and its repair keep twice that each. The answer call then has the
// 8 minutes left.
func TestTheFirstEvidenceCallIsCutWhereTheAnswerKeepsItsReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInGate, ParentSession: "s1",
			Findings: []sessionfacts.CheckFinding{{Text: "this card changes .forgejo/layers/go.mod"}}}
		out := (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", gate, nil, &stallChat{},
			&runnerTools{}, 20, 5, 2000, 10*time.Minute)
		if calls := out.Record.Calls; len(calls) != 2 || calls[0].Duration != 2*time.Minute || calls[1].Duration != 8*time.Minute {
			t.Fatalf("calls %+v; want the evidence call cut at 2m0s and the answer given the 8 minutes left", calls)
		}
	})
}

// cutChat cuts its first answer at the output limit, then answers.
type cutChat struct {
	answer map[string]any
	reqs   []CheckinRequest
}

func (c *cutChat) Call(_ context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	c.reqs = append(c.reqs, in)
	if len(c.reqs) == 1 {
		return CheckinResponse{UsageEUR: 0.07, Cut: in.Tokens, Thinking: 12000}, nil
	}
	return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: c.answer}, nil
}

// A call of a turn bounded to 10 minutes may take a third of it, 200 s,
// so it asks (200 s - 19 s) × 36 = 6516 tokens; a turn with no bound
// asks 16384 in 16384/36 + 19 = 474 s, and a turn of 1 minute, too short
// for three calls, the least of 2048 in 2048/36 + 19 = 75 s.
func TestACallOfABoundedTurnFitsAThirdOfIt(t *testing.T) {
	for _, c := range []struct {
		bound  time.Duration
		tokens int
		time   time.Duration
	}{{10 * time.Minute, 6516, 200 * time.Second}, {0, 16384, 7*time.Minute + 54*time.Second}, {time.Minute, 2048, 75 * time.Second}} {
		if tokens := CallTokens(c.bound); tokens != c.tokens || callTime(tokens) != c.time {
			t.Errorf("a call in a turn of %s asks %d tokens in %s; want %d in %s", c.bound, tokens, callTime(tokens), c.tokens, c.time)
		}
	}
}

// An evidence call that spends its output limit, 6516 tokens in a check-in
// of 10 minutes, fails nothing: the next call is the answer call, forced
// and told why, and the check-in keeps the answer it gives, the cut call's
// cost in its record.
func TestACheckinCallCutAtItsOutputLimitAsksTheAnswerNext(t *testing.T) {
	ask := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: "s1",
		Trip: &sessionfacts.TripReport{Detector: sessionfacts.TripRepetition, Detail: "the detail"}}
	chat := &cutChat{answer: map[string]any{"decision": "handover", "handover": "start again from the issue"}}
	out := (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", ask, nil, chat,
		&runnerTools{}, 20, 5, 2000, 10*time.Minute)
	if len(chat.reqs) != 2 || chat.reqs[0].ToolChoice != nil || chat.reqs[1].ToolChoice == nil {
		t.Fatalf("%d calls; want the cut evidence call, then the forced answer call", len(chat.reqs))
	}
	if chat.reqs[0].Low || !chat.reqs[1].Low {
		t.Fatalf("low thinking %t then %t; want the model's own depth, then low depth after the cut", chat.reqs[0].Low, chat.reqs[1].Low)
	}
	if chat.reqs[0].Tokens != 6516 || chat.reqs[1].Tokens != 6516 {
		t.Fatalf("the calls asked %d then %d tokens; want 6516 each", chat.reqs[0].Tokens, chat.reqs[1].Tokens)
	}
	for _, line := range []string{"Your last call used its whole output limit of 6516 tokens before it called a tool. 12000 of them were thinking, which counts toward the limit.", "This is your last call: answer now through the answer tool."} {
		if !strings.Contains(chat.reqs[1].Input, line) {
			t.Errorf("the answer call's input lacks %q", line)
		}
	}
	if out.Decision != sessionfacts.CheckHandover || out.Handover != "start again from the issue" || out.Record.CostEUR != 0.07 {
		t.Fatalf("outcome %s %q at %v EUR; want the handover answered after the cut, the cut call's 0.07 EUR kept", out.Decision, out.Handover, out.Record.CostEUR)
	}
}

// lateChat's first call runs past its own timeout, then it answers.
type lateChat struct {
	answer map[string]any
	reqs   []CheckinRequest
	first  error
}

func (c *lateChat) Call(_ context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	c.reqs = append(c.reqs, in)
	if len(c.reqs) == 1 {
		return CheckinResponse{}, cmp.Or(c.first, error(answerTimeout(OperatorTimeout)))
	}
	return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: c.answer}, nil
}

// A call that sent nothing within its timeout is a provider that does not
// answer, no model thinking: the check-in ends refused at once, as the
// provider's refusals do.
func TestACheckinCallThatSentNothingEndsRefused(t *testing.T) {
	ask := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: "s1",
		Trip: &sessionfacts.TripReport{Detector: sessionfacts.TripRepetition, Detail: "the detail"}}
	silent := fmt.Errorf("the model sent nothing within 7m54s: %w", context.DeadlineExceeded)
	chat := &lateChat{first: silent}
	out := (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", ask, nil, chat,
		&runnerTools{}, 1, 5, 2000, 10*time.Minute)
	if want := sessionfacts.CheckinRefusedReason + silent.Error(); len(chat.reqs) != 1 || out.Record.Reason != want {
		t.Fatalf("%d calls, record reason %q; want one call and %q", len(chat.reqs), out.Record.Reason, want)
	}
}

// Case 16831's rung 1 on 2026-12-24: its forced answer call on big thought
// for its whole timeout of 7m54s and wrote nothing, and the check-in ended
// as a provider's refusal. A call its own timeout cuts is cut as one at its
// output limit: a forced answer call gets its one repair, an evidence call
// has the answer asked next, each at low depth, and the answer stands.
func TestACheckinCallCutByItsTimeoutIsAskedAgainAtLowDepth(t *testing.T) {
	ask := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: "s1",
		Trip: &sessionfacts.TripReport{Detector: sessionfacts.TripRepetition, Detail: "the detail"}}
	for name, tc := range map[string]struct {
		calls int
		line  string
	}{
		"the answer call":  {1, "Your last answer did not come: the model did not answer within 7m54s. Answer again through the answer tool."},
		"an evidence call": {20, "Your last call ran past its time of 7m54s before it called a tool."},
	} {
		t.Run(name, func(t *testing.T) {
			chat := &lateChat{answer: map[string]any{"decision": "handover", "handover": "start again from the issue"}}
			out := (&session{runnerBase: &runnerBase{}}).RunCheckin(context.Background(), "t1", "big", ask, nil, chat,
				&runnerTools{}, tc.calls, 5, 2000, 10*time.Minute)
			if len(chat.reqs) != 2 || (chat.reqs[0].ToolChoice == nil) != (tc.calls > 1) || chat.reqs[1].ToolChoice == nil {
				t.Fatalf("%d calls; want the cut call, then the forced answer call", len(chat.reqs))
			}
			if chat.reqs[0].Low || !chat.reqs[1].Low {
				t.Fatalf("low thinking %t then %t; want the model's own depth, then low depth after the timeout", chat.reqs[0].Low, chat.reqs[1].Low)
			}
			if !strings.Contains(chat.reqs[1].Input, tc.line) {
				t.Errorf("the second call's input lacks %q", tc.line)
			}
			if out.Decision != sessionfacts.CheckHandover || out.Handover != "start again from the issue" {
				t.Fatalf("outcome %s %q; want the handover the second call answered", out.Decision, out.Handover)
			}
		})
	}
}

// Card #3108's session 3 answers the review's finding as refuted, with two
// lines of its own record as the evidence: the companion's project file it
// read (model_alias_target: scripted) and the router's log line it fetched
// (no canned answer proofs.json). The session's own model call, which
// names both texts first, is no evidence of them: code reads each text in
// the first line where a tool or a command showed it, and keeps where it
// stands with the text; the answer names the finding by its id.
func TestAFindingIsRefutedWithTheLinesOfTheSessionsRecord(t *testing.T) {
	finding := "The diff only adds a canned proof-judgment answer and a test in cmd/fake-provider/main.go and cmd/fake-provider/main_test.go. Nothing in it addresses the card: investigate the upstream 500s of model big and small."
	id := carddigest.FindingID(finding)
	open := map[string]string{id: finding}
	record := []byte(`{"kind":"model_call","detail":{"text":"I refute it: model_alias_target: scripted, and no canned answer proofs.json."}}` + "\n" +
		`{"kind":"tool_call","detail":{"tool":"read","args":{"filePath":"model_alias_target: scripted"},"result":"model_alias_target: scripted"}}` + "\n" +
		`{"kind":"command","detail":{"command":"kubectl -n platform logs deploy/litellm | grep 500","exit":0,"output":"litellm.InternalServerError: OpenAIException - no canned answer proofs.json"}}` + "\n")
	tools := &runnerTools{parent: record}
	refuted := answers.FindingAnswer{Finding: id, Answer: "refuted", Why: "The load test's models big and small go to the scripted provider, whose missing answer made the 500s; the change adds it.",
		Evidence: []answers.CheckEvidence{{Kind: "record", Text: "model_alias_target: scripted"}, {Kind: "record", Text: "no canned answer proofs.json"}}}
	step, refused := ReadFindingAnswer(context.Background(), tools, func(s string) string { return s }, "answer_finding", "your brief", open, refuted)
	want := []string{
		"record 2: the tool read, its result: model_alias_target: scripted",
		"record 3: the command $ kubectl -n platform logs deploy/litellm | grep 500 (exit 0), its output: litellm.InternalServerError: OpenAIException - no canned answer proofs.json",
	}
	if len(refused) != 0 || step.Finding != id || step.Text != finding || step.Answer != "refuted" || !slices.Equal(step.Read, want) {
		t.Fatalf("step %+v, refused %q; want the refutation with both lines read", step, refused)
	}
	for name, tc := range map[string]struct {
		a    answers.FindingAnswer
		want string
	}{
		"an id no finding has": {answers.FindingAnswer{Finding: "0123456789ab", Answer: "fixed", Why: "done"},
			`answer_finding: "0123456789ab" is the id of no open review finding of this card. The open ones are ` + id + `, each named before its finding in your brief.`},
		"a refutation without evidence": {answers.FindingAnswer{Finding: id, Answer: "refuted", Why: "wrong premise"},
			"answer_finding: a refutation carries the evidence that shows the finding wrong, one to three items. " + evidenceKindsText},
		"a line the record lacks": {answers.FindingAnswer{Finding: id, Answer: "refuted", Why: "wrong premise", Evidence: []answers.CheckEvidence{{Kind: "record", Text: "model: scripted"}}},
			"answer_finding: evidence 1: `evidence` cites no line that the record holds (no line of the session's record shows \"model: scripted\" where a tool or a command put it (the match is exact and case-sensitive)). Cite evidence that a tool showed you. " + evidenceKindsText},
		"a text only the model's own words hold": {answers.FindingAnswer{Finding: id, Answer: "refuted", Why: "wrong premise", Evidence: []answers.CheckEvidence{{Kind: "record", Text: "I refute it"}}},
			"answer_finding: evidence 1: `evidence` cites no line that the record holds (no line of the session's record shows \"I refute it\" where a tool or a command put it (the match is exact and case-sensitive)). Cite evidence that a tool showed you. " + evidenceKindsText},
	} {
		if _, refused := ReadFindingAnswer(context.Background(), tools, func(s string) string { return s }, "answer_finding", "your brief", open, tc.a); len(refused) != 1 || refused[0] != tc.want {
			t.Errorf("%s: refused %q, want %q", name, refused, tc.want)
		}
	}
}

// A text found in a long line is kept in its context: 200 bytes on each
// side of it, where the line stands and the field it stands in, so the
// review reads the text itself and where it came from.
func TestARecordTextIsKeptInItsContext(t *testing.T) {
	output := strings.Repeat("x", 300) + "no canned answer proofs.json" + strings.Repeat("y", 300)
	record := []byte(`{"kind":"command","detail":{"command":"echo","exit":1,"output":"` + output + `"}}` + "\n")
	got, err := recordRead(record, map[string]any{"text": "no canned answer proofs.json"})
	want := "record 1: the command $ echo (exit 1), its output: …" + strings.Repeat("x", 200) + "no canned answer proofs.json" + strings.Repeat("y", 200) + "…"
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

// The open review findings are the newest verdict's, less those a human
// overruled since; a review that gave no verdict (a note) leaves the last
// verdict's standing. The brief names each open one by its id.
func TestTheOpenReviewFindingsAreTheNewestVerdictsLessTheOverruled(t *testing.T) {
	a, b := "cmd/fake-provider/main.go: nothing addresses the card.", "Reproduction command: it tests the fake answers, not the fault."
	ida, idb := carddigest.FindingID(a), carddigest.FindingID(b)
	tl := []byte(`{"step":"model_review","verdict":"concerns","findings":["old finding"]}` + "\n" +
		`{"step":"model_review","verdict":"concerns","findings":[` + strconv.Quote(a) + `,` + strconv.Quote(b) + `]}` + "\n" +
		`{"step":"model_review","note":"no model review: the call failed"}` + "\n" +
		`{"step":"finding_answer","finding":"` + idb + `","answer":"overruled","why":"the command shows the fault","by":"controller"}` + "\n")
	order, texts := ReviewFindingsOf(tl)
	if !slices.Equal(order, []string{ida}) || texts[ida] != a || len(texts) != 1 {
		t.Fatalf("open findings %v %v; want %s alone", order, texts, ida)
	}
	got := labelledFindings([]string{a, b, "checks: the login test fails"}, texts)
	if want := []string{"[" + ida + "] " + a, b, "checks: the login test fails"}; !slices.Equal(got, want) {
		t.Errorf("the brief's findings %q, want %q", got, want)
	}
}

// The hand-in refuses while an open review finding of the newest verdict
// has no answer since that review, naming each such finding by its id and
// the call that answers it; each finding answered, by the session or by a
// check-in's refutation, it refuses nothing, and neither does a card with
// no review. An answer given before the newest review answers nothing.
func TestTheHandInRefusesWhileAReviewFindingHasNoAnswer(t *testing.T) {
	a, b := "cmd/fake-provider/main.go: nothing addresses the card.", "Reproduction command: it tests the fake answers, not the fault."
	ida, idb := carddigest.FindingID(a), carddigest.FindingID(b)
	review := `{"step":"model_review","verdict":"concerns","findings":[` + strconv.Quote(a) + `,` + strconv.Quote(b) + `]}` + "\n"
	early := `{"step":"finding_answer","finding":"` + ida + `","answer":"fixed","why":"done","by":"agent"}` + "\n"
	fixedA := `{"step":"finding_answer","finding":"` + ida + `","answer":"fixed","why":"the change reads the card","by":"agent"}` + "\n"
	refutedB := `{"step":"finding_answer","finding":"` + idb + `","answer":"refuted","why":"the command shows the fault","by":"checkin"}` + "\n"
	head := "The review findings below have no answer, and the next review reads only the answers. Call answer_finding for each:\n"
	for name, c := range map[string]struct {
		timeline string
		want     string
	}{
		"no review":       {`{"step":"session_start"}` + "\n", ""},
		"none answered":   {early + review, head + "- [" + ida + "] " + a + "\n- [" + idb + "] " + b},
		"one answered":    {review + fixedA, head + "- [" + idb + "] " + b},
		"each answered":   {review + fixedA + refutedB, ""},
		"answered before": {review + fixedA + refutedB + review, head + "- [" + ida + "] " + a + "\n- [" + idb + "] " + b},
	} {
		t.Run(name, func(t *testing.T) {
			if got := unansweredRefusal([]byte(c.timeline)); got != c.want {
				t.Errorf("refusal %q\nwant %q", got, c.want)
			}
		})
	}
	objects := timelineObjects{"sessions/t-1/timeline.jsonl": []byte(review + fixedA)}
	rec := httptest.NewRecorder()
	HandInHandler(objects)(rec, httptest.NewRequest(http.MethodPost, "/internal/hand-in", strings.NewReader(`{"task_id":"t-1"}`)))
	var got struct{ Text string }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.Text != head+"- ["+idb+"] "+b {
		t.Errorf("POST /internal/hand-in = %d %q, want 200 naming %s", rec.Code, rec.Body, idb)
	}
	rec = httptest.NewRecorder()
	HandInHandler(objects)(rec, httptest.NewRequest(http.MethodPost, "/internal/hand-in", strings.NewReader(`{"task_id":"t-2"}`)))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"text":""}` {
		t.Errorf("a card with no timeline: %d %q, want no refusal", rec.Code, rec.Body)
	}
}

// The review rules on each finding its input lists once, by its id, and a
// kept one says why it stands: an id the input lacks, a kept finding with
// no why and a finding with no ruling are each a fault of the answer.
func TestTheReviewRulesOnEachListedFindingOnce(t *testing.T) {
	in := ReviewInput{LastReview: &reviewLast{Findings: []reviewLastFinding{{ID: "1006937116ea"}, {ID: "125d39201cee"}}}}
	a := ReviewAnswer{LastFindings: []LastFindingRuling{{ID: "5138a4cefdf2", Verdict: "withdrawn"}, {ID: "1006937116ea", Verdict: "kept"}}}
	var got []string
	for _, f := range a.Faults(in) {
		got = append(got, f.Line)
	}
	want := []string{
		"last_findings[0].id: 5138a4cefdf2 is the id of no finding the input lists",
		"last_findings[1].why: empty: a kept finding says why it stands",
		"last_findings: no ruling on 125d39201cee: rule each finding the input lists, kept or withdrawn",
	}
	if !slices.Equal(got, want) {
		t.Errorf("faults\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if faults := (ReviewAnswer{}).Faults(ReviewInput{}); len(faults) != 0 {
		t.Errorf("a first review's answer has faults %v", faults)
	}
}

// timelineObjects is an object store holding the cards' timelines in memory.
type timelineObjects map[string][]byte

func (o timelineObjects) Put(_ context.Context, key string, b []byte) error { o[key] = b; return nil }
func (o timelineObjects) Get(_ context.Context, key string) ([]byte, error) { return o[key], nil }
func (o timelineObjects) Delete(_ context.Context, key string) error        { delete(o, key); return nil }

const (
	refutedReview = "The diff only adds a canned proof-judgment answer in cmd/fake-provider/main.go. Nothing in it addresses the card."
	otherFinding  = "this card changes .forgejo/layers/go.mod"
	scriptedLine  = "model_alias_target: scripted"
	refutedRecord = `{"kind":"tool_call","detail":{"tool":"read","result":"repository: loadtest/loadtest\nmodel_alias_target: scripted\n"}}`
	// refutedRead is refutedRecord as a refutation citing scriptedLine keeps it
	refutedRead = "record 1: the tool read, its result: repository: loadtest/loadtest\nmodel_alias_target: scripted\n"
)

// storedAnswers are the finding_answer lines of a card's timeline.
func storedAnswers(t *testing.T, o timelineObjects, task string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(string(o["sessions/"+task+"/timeline.jsonl"]), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["step"] == StepFindingAnswer {
			out = append(out, m)
		}
	}
	return out
}

func refutation(id string, evidence ...any) map[string]any {
	return map[string]any{"finding": id, "evidence": evidence, "why": "The load test's models go to the scripted provider."}
}

func gateAsk(open map[string]string) *gateresults.CheckInAsk {
	return &gateresults.CheckInAsk{Moment: sessionfacts.CheckInGate, ParentSession: "s1", Open: open,
		Findings: []sessionfacts.CheckFinding{{Text: refutedReview, Source: "review"}, {Text: otherFinding, Source: "checks"}}}
}

// A start check-in refutes an open review finding with a line of the
// session's record. Code reads the line, and the answer lands on the
// card's timeline as one finding_answer step by the check-in, refuted,
// with the evidence as cited and as read, for the next review to judge.
// The statement names the review finding by its id in brackets and the
// other by no id; the gate moment offers handover and hand_up, no reverify.
func TestAStartCheckinRefutesAReviewFindingAndTheAnswerIsStoredForTheReview(t *testing.T) {
	id := carddigest.FindingID(refutedReview)
	ask := gateAsk(map[string]string{id: refutedReview})
	obj := timelineObjects{}
	chat := &scriptedChat{answers: []map[string]any{{"decision": "handover", "handover": "start from the diff",
		"refutations": []any{refutation(id, map[string]any{"kind": "record", "text": scriptedLine})}}}}
	record := []byte(refutedRecord + "\n")
	out := (&session{runnerBase: &runnerBase{timeline: &Timeline{Objects: obj}}}).RunCheckin(context.Background(), "t1", "big", ask, record, chat,
		&runnerTools{parent: record}, 20, 5, 2000, 10*time.Minute)
	if out.Decision != sessionfacts.CheckHandover || out.Handover != "start from the diff" || len(chat.inputs) != 1 {
		t.Fatalf("outcome %s %q after %d calls, want the handover after one", out.Decision, out.Handover, len(chat.inputs))
	}
	for _, want := range []string{"- [" + id + "] " + refutedReview + " (from review)\n", "- " + otherFinding + " (from checks)\n"} {
		if !strings.Contains(chat.inputs[0], want) {
			t.Errorf("the statement lacks %q:\n%s", want, chat.inputs[0])
		}
	}
	if strings.Contains(chat.inputs[0], "reverify") {
		t.Errorf("the gate statement offers a reverify:\n%s", chat.inputs[0])
	}
	got := storedAnswers(t, obj, "t1")
	if len(got) != 1 {
		t.Fatalf("%d finding_answer steps, want the one refutation: %s", len(got), obj["sessions/t1/timeline.jsonl"])
	}
	step := got[0]
	wantEvidence := []any{map[string]any{"kind": "record", "text": scriptedLine}}
	wantRead := []any{refutedRead}
	if step["finding"] != id || step["text"] != refutedReview || step["answer"] != FindingRefuted || step["by"] != "checkin" || step["session"] != "s1" ||
		step["why"] != "The load test's models go to the scripted provider." ||
		!jsonEqual(step["evidence"], wantEvidence) || !jsonEqual(step["read"], wantRead) {
		t.Fatalf("step %v; want %s refuted by the check-in in s1 with its evidence %v and the line code read %v", step, id, wantEvidence, wantRead)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// A refutation of an id that is no open review finding, the other finding
// of the statement's included, is refused with the open ids named and
// repaired by the next answer, which stores nothing.
func TestARefutationOfNoOpenReviewFindingIsRefusedAndRepaired(t *testing.T) {
	id, other := carddigest.FindingID(refutedReview), carddigest.FindingID(otherFinding)
	obj := timelineObjects{}
	evidence := map[string]any{"kind": "record", "text": scriptedLine}
	chat := &scriptedChat{answers: []map[string]any{
		{"decision": "handover", "handover": "n", "refutations": []any{refutation(other, evidence)}},
		{"decision": "handover", "handover": "n"},
	}}
	record := []byte(refutedRecord + "\n")
	out := (&session{runnerBase: &runnerBase{timeline: &Timeline{Objects: obj}}}).RunCheckin(context.Background(), "t1", "big", gateAsk(map[string]string{id: refutedReview}), record, chat,
		&runnerTools{parent: record}, 20, 5, 2000, 10*time.Minute)
	want := `refutations: "` + other + `" is the id of no open review finding of this card. The open ones are ` + id + `, each named before its finding in the statement.`
	if len(chat.inputs) != 2 || !strings.Contains(chat.inputs[1], want) {
		t.Fatalf("%d calls; the repair input lacks %q", len(chat.inputs), want)
	}
	if out.Decision != sessionfacts.CheckHandover || len(storedAnswers(t, obj, "t1")) != 0 {
		t.Fatalf("outcome %s with %d stored answers, want the repaired handover and none stored", out.Decision, len(storedAnswers(t, obj, "t1")))
	}
}

// The gate moment offers a handover and a hand_up: no reverify, which
// dropped every finding, whether or not a merge conflict stands. The
// answer schema carries refutations only while a review finding is open,
// and no findings with verdicts.
func TestTheGateMomentOffersNoReverifyAndRefutationsOnlyForAnOpenFinding(t *testing.T) {
	for _, conflict := range []string{"", "main conflicts"} {
		ask := gateAsk(nil)
		ask.Conflict = conflict
		if got, want := askDecisions(ask), []string{sessionfacts.CheckHandover, cases.RungHandUp}; !slices.Equal(got, want) {
			t.Errorf("conflict %q: decisions %v, want %v", conflict, got, want)
		}
	}
	props := func(ask *gateresults.CheckInAsk) map[string]any {
		return MomentAnswerTool(ask).Parameters.(map[string]any)["properties"].(map[string]any)
	}
	open, none := props(gateAsk(map[string]string{"0123456789ab": "f"})), props(gateAsk(nil))
	if _, ok := open["refutations"]; !ok {
		t.Error("the gate schema with an open review finding lacks refutations")
	}
	for name, p := range map[string]map[string]any{"open": open, "none": none} {
		if _, ok := p["findings"]; ok {
			t.Errorf("%s: the gate schema still holds findings", name)
		}
	}
	if _, ok := none["refutations"]; ok {
		t.Error("the gate schema with no open review finding holds refutations")
	}
}

func rungFacts(review ...string) cases.CaseFacts {
	f := cases.CaseFacts{Kind: casekinds.CaseGateStop, Gate: "review", Attempts: 1, SessionCap: 3, SessionLeastS: 300,
		AgentTimeS: 300, AgentTimeCapS: 3600, BudgetEUR: 5, SpentEUR: 1, LeftEUR: 4, FloorEUR: 0.3, CeilingEUR: 7, MonthLeftEUR: 40,
		PROpen: true, Head: "c1", PR: 9, Checks: "green", FindingTexts: map[string]string{},
		CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}, PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}}
	for _, text := range review {
		id := carddigest.FindingID(text)
		f.Findings, f.ReviewFindings, f.FindingTexts[id] = append(f.Findings, id), append(f.ReviewFindings, id), text
	}
	return f
}

// Rung 1 refutes an open review finding in the answer's refutations: code
// reads the evidence on the case's tools, and a refutation of an id that is
// no open review finding is refused with the open ids named and repaired.
// The answer carries no verdicts, and the schema offers none.
func TestRung1RefutesAReviewFindingWithEvidenceCodeReads(t *testing.T) {
	id := carddigest.FindingID(refutedReview)
	f := rungFacts(refutedReview)
	f.Findings = append(f.Findings, "c0ffee000001")
	answer := func(refutations ...any) map[string]any {
		return map[string]any{"decision": "handover", "model": "stronger", "note": "the review stopped on the diff",
			"recommendation": map[string]any{"action": "handover", "grounds": "the diff holds the fix"}, "refutations": refutations}
	}
	evidence := map[string]any{"kind": "record", "text": scriptedLine}
	chat := &scriptedChat{answers: []map[string]any{answer(refutation("c0ffee000001", evidence)), answer(refutation(id, evidence))}}
	system, err := prompts.Build("case-checkin", nil)
	if err != nil {
		t.Fatal(err)
	}
	record := []byte(refutedRecord + "\n")
	out := (&session{runnerBase: &runnerBase{}}).runRung(context.Background(), chat, "t1", "big", f, 1, system, "the statement", CaseEvidence(),
		&runnerTools{parent: record}, 20, 10*time.Minute)
	want := `refutations: "c0ffee000001" is the id of no open review finding of this card. The open ones are ` + id + `, each named before its finding in the statement.`
	if out.End != RungAnswered || len(chat.inputs) != 2 || !strings.Contains(chat.inputs[1], want) {
		t.Fatalf("end %s after %d calls, found %q; want the repaired answer after one refusal naming %q", out.End, len(chat.inputs), out.Found, want)
	}
	steps := out.Answer.refuted
	if len(steps) != 1 || steps[0].Finding != id || steps[0].Text != refutedReview || steps[0].Answer != FindingRefuted || !slices.Equal(steps[0].Read, []string{refutedRead}) {
		t.Fatalf("refuted %+v, want %s refuted with the line code read", steps, id)
	}
	if _, ok := AnswerSchema(f, 1)["properties"].(map[string]any)["verdicts"]; ok {
		t.Error("rung 1's schema still offers verdicts")
	}
	if _, ok := AnswerSchema(f, 1)["properties"].(map[string]any)["refutations"]; !ok {
		t.Error("rung 1's schema with an open review finding lacks refutations")
	}
	if _, ok := AnswerSchema(rungFacts(), 1)["properties"].(map[string]any)["refutations"]; ok {
		t.Error("rung 1's schema with no open review finding holds refutations")
	}
	_, err = ParseRungAnswer(f, 1, `{"decision":"handover","model":"stronger","verdicts":{},"note":"n","recommendation":{"action":"handover","grounds":"the diff holds the fix"}}`)
	if err == nil || !strings.Contains(err.Error(), `the answer holds the field "verdicts"`) {
		t.Errorf("an answer with verdicts: %v, want the field refused", err)
	}
}

// The budget warning tells each session the one way its work outlives it:
// a coding session's push, a planner's and a report session's filing. The
// prover of 2026-12-23 read "so the factory pushes your work", committed
// its tests in a sandbox that pushes nothing, and lost them.
func TestTheBudgetWarningNamesTheWayASessionKeepsItsWork(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		planner, report bool
		want            string
	}{
		{false, false, codingWrapUp},
		{true, true, planWrapUp},
		{false, true, "File what you have now with the filing tool of your step: only what it files outlives the session."},
	} {
		due := newLimitWatch(policy.Limits{}, c.planner, c.report, now, time.Hour).due(5, 5, now)
		if len(due) != 1 || !strings.HasSuffix(due[0].text, ". "+c.want) {
			t.Errorf("planner %t, report %t: warnings %+v, want the budget's ending %q", c.planner, c.report, due, c.want)
		}
	}
}

// A session detaches only when the activity's next attempt can take it
// over. The waits double from 10 s: 10 s after the first attempt and 80 s
// after the fourth. The session's grace of 2 minutes stays free before the
// deadline.
func TestASessionDetachesOnlyForAnAttemptToCome(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	retries := &temporal.RetryPolicy{InitialInterval: 10 * time.Second, BackoffCoefficient: 2, MaximumAttempts: 10}
	for name, tc := range map[string]struct {
		info activity.Info
		want bool
	}{
		"the first of ten":                   {activity.Info{Attempt: 1, RetryPolicy: retries, Deadline: now.Add(time.Hour)}, true},
		"the last of ten":                    {activity.Info{Attempt: 10, RetryPolicy: retries, Deadline: now.Add(time.Hour)}, false},
		"the window ends in the wait":        {activity.Info{Attempt: 4, RetryPolicy: retries, Deadline: now.Add(200 * time.Second)}, false},
		"the window ends just past the wait": {activity.Info{Attempt: 4, RetryPolicy: retries, Deadline: now.Add(201 * time.Second)}, true},
		"no policy told":                     {activity.Info{Attempt: 3, Deadline: now.Add(time.Hour)}, true},
	} {
		if got := nextAttempt(tc.info, now); got != tc.want {
			t.Errorf("%s: nextAttempt = %v, want %v", name, got, tc.want)
		}
	}
}
