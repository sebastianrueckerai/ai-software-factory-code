package factoryd

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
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
				&runnerTools{parent: record}, 20, 5, 1, 2000, 10*time.Minute)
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
			&runnerTools{parent: record}, 3, 5, 1, 2000, 10*time.Minute)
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
