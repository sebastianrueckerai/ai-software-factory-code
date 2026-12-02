package gateway

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The first byte of the SHA-256 of s-000000000003 is 0x26, even, so chance
// gives that session the gate; of s-000000000001 it is 0x19, odd, so that
// session runs direct (sha256sum).
const (
	gatedSession  = "s-000000000003"
	directSession = "s-000000000001"
)

type gateEnv struct {
	session   *mcp.ClientSession
	store     *memStore
	escalator *fakeEscalator
	delegator *fakeDelegator
}

// newGateEnv is an MCP session of a coding-card caller named session, on a
// project whose coding-card step has the gate set to gate.
func newGateEnv(t *testing.T, session, gate string) *gateEnv {
	t.Helper()
	pv := toolPolicy(policy.ToolCap{})
	pv.Document.Classes["coder"].Tools[policy.ToolGuide] = policy.ToolCap{}
	project := pv.Projects["code"]
	project.Steps = map[string]policy.StepChange{"coding-card": {Gate: gate}}
	pv.Projects["code"] = project
	task := running("coder")
	e := &gateEnv{store: newMemStore(task), escalator: &fakeEscalator{}, delegator: &fakeDelegator{}}
	c := &toolCaller{pv: &pv, task: task, session: session, step: "coding-card"}
	server, client := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := NewServer(ServerOptions{Store: e.store, Prices: testPrices, Escalator: e.escalator, Delegator: e.delegator}).toolServer(c).Connect(ctx, server, nil); err != nil {
		t.Fatal(err)
	}
	var err error
	if e.session, err = mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, client, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.session.Close() })
	return e
}

func (e *gateEnv) call(t *testing.T, tool string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := e.session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func (e *gateEnv) guideDescription(t *testing.T) string {
	t.Helper()
	list, err := e.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == policy.ToolGuide })
	if i < 0 {
		t.Fatal("tools/list holds no guide")
	}
	return list.Tools[i].Description
}

// skillText is the body of a coding skill's file: what follows its first
// blank line.
func skillText(t *testing.T, name string) string {
	t.Helper()
	full, err := os.ReadFile("../prompts/skills/coding/" + name + ".md")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	return body
}

var (
	anEscalation = map[string]any{"question": "Which license?", "reason": "the issue names none",
		"recommendation": "MIT, as the other repositories", "choices": []string{"MIT", "Apache-2.0"}}
	aQuestion   = map[string]any{"question": "Which browser?", "tried": "the steps on Go 1.26", "needs": "the browser and its version"}
	aDelegation = map[string]any{"title": "Add the rung index", "why": "So the board reads cards by rung at once.",
		"summary": "An index on tasks.rung. A test reads the plan.", "brief": "In store.go add an index on tasks.rung; a test reads it.",
		"acceptance": []string{"TestRungIndex passes"}}
)

func TestGateFirstCallHandsOutTheSkillAndTheSecondRuns(t *testing.T) {
	e := newGateEnv(t, gatedSession, "chance")
	text, isErr := e.call(t, policy.ToolEscalate, anEscalation)
	if want := skillText(t, "ask-human") + "\n\nNow call escalate again, written this way."; isErr || text != want {
		t.Fatalf("the first escalate = %q (error %v), want %q", text, isErr, want)
	}
	if len(e.escalator.calls) != 0 {
		t.Fatalf("the first escalate asked a human: %v", e.escalator.calls)
	}
	rows := e.store.auditRows()
	if a := rows[len(rows)-1]; a.Decision != "skill_handed" || a.Tool != policy.ToolEscalate || a.Reason != "ask-human" || a.Session != gatedSession {
		t.Fatalf("the hand-out's audit row = %+v, want skill_handed of ask-human on escalate in the session", a)
	}
	if text, isErr := e.call(t, policy.ToolEscalate, anEscalation); isErr || !strings.HasPrefix(text, "escalated; this session will end") || len(e.escalator.calls) != 1 {
		t.Fatalf("the second escalate = %q (error %v) with %d calls, want it to run", text, isErr, len(e.escalator.calls))
	}
}

func TestGateTheOtherToolOfTheSkillRunsAtOnce(t *testing.T) {
	e := newGateEnv(t, gatedSession, "on")
	if text, _ := e.call(t, policy.ToolEscalate, map[string]any{}); !strings.HasSuffix(text, "Now call escalate again, written this way.") {
		t.Fatalf("the first escalate with no arguments = %q, want the hand-out", text)
	}
	if text, isErr := e.call(t, policy.ToolRequestInfo, aQuestion); isErr || !strings.HasPrefix(text, "asked the issue's author") || len(e.escalator.calls) != 1 {
		t.Fatalf("request_info after escalate's hand-out = %q (error %v), want it to run", text, isErr)
	}
	text, isErr := e.call(t, policy.ToolDelegate, aDelegation)
	if want := skillText(t, "delegate-card") + "\n\nNow call delegate again, written this way."; isErr || text != want || len(e.delegator.calls) != 0 {
		t.Fatalf("the first delegate = %q (error %v, %d filed), want the hand-out of another skill", text, isErr, len(e.delegator.calls))
	}
}

func TestGateAGuideReadLiftsTheGate(t *testing.T) {
	e := newGateEnv(t, gatedSession, "on")
	if text, isErr := e.call(t, policy.ToolGuide, map[string]any{"name": "delegate-card"}); isErr || text != skillText(t, "delegate-card") {
		t.Fatalf("guide of delegate-card = %q (error %v), want the skill's body", text, isErr)
	}
	if text, isErr := e.call(t, policy.ToolDelegate, aDelegation); isErr || len(e.delegator.calls) != 1 {
		t.Fatalf("delegate after the guide's read = %q (error %v), want it to run", text, isErr)
	}
	if text, _ := e.call(t, policy.ToolRequestInfo, aQuestion); !strings.HasSuffix(text, "Now call request_info again, written this way.") {
		t.Fatalf("request_info = %q, want the hand-out: the read was of another skill", text)
	}
}

func TestGateIsPerSession(t *testing.T) {
	e := newGateEnv(t, gatedSession, "on")
	e.store.addAudit(AuditRow{TaskID: "42", Session: "s-earlier", Tool: policy.ToolEscalate, Decision: "skill_handed", Reason: "ask-human"})
	if text, _ := e.call(t, policy.ToolEscalate, anEscalation); !strings.HasSuffix(text, "Now call escalate again, written this way.") {
		t.Fatalf("escalate = %q, want the hand-out: the task's earlier session had it, this one did not", text)
	}
}

// A session without the gate is today's session: every gated tool runs at
// its first call, and the guide lists the four skills under today's line.
func TestGateLeavesADirectSessionAlone(t *testing.T) {
	today := "Read a skill of your job before you act on it.\n" +
		"debugging: when an error does not show its cause, or a reported fault does not happen\n" +
		"delegate-card: before delegate\n" +
		"ask-human: before escalate or request_info\n" +
		"request-tool: when a command needs a program the sandbox lacks"
	for name, tc := range map[string]struct{ session, gate string }{
		"no gate key":      {gatedSession, ""},
		"off":              {gatedSession, "off"},
		"chance, odd hash": {directSession, "chance"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newGateEnv(t, tc.session, tc.gate)
			if got := e.guideDescription(t); got != today {
				t.Errorf("guide = %q, want today's %q", got, today)
			}
			if text, isErr := e.call(t, policy.ToolEscalate, anEscalation); isErr || !strings.HasPrefix(text, "escalated; this session will end") {
				t.Errorf("the first escalate = %q (error %v), want it to run", text, isErr)
			}
			if text, isErr := e.call(t, policy.ToolDelegate, aDelegation); isErr || len(e.delegator.calls) != 1 {
				t.Errorf("the first delegate = %q (error %v), want it to run", text, isErr)
			}
		})
	}
	gated := newGateEnv(t, gatedSession, "chance")
	if got, want := gated.guideDescription(t), "Stuck? Read how to go on before you try more.\ndebugging: when an error does not show its cause, or a reported fault does not happen"; got != want {
		t.Errorf("the gated guide = %q, want %q", got, want)
	}
}
