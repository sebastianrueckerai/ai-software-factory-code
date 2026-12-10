package gateway

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const gatedSession = "s-000000000003"

type gateEnv struct {
	session   *mcp.ClientSession
	store     *memStore
	escalator *fakeEscalator
	delegator *fakeDelegator
}

// newGateEnv is an MCP session of a coding-card caller named session.
func newGateEnv(t *testing.T, session string) *gateEnv {
	t.Helper()
	pv := toolPolicy(policy.ToolCap{})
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
		"recommendation": "MIT, as the other repositories", "choices": []string{"MIT", "Apache-2.0"}, "choice": "MIT"}
	aQuestion   = map[string]any{"question": "Which browser?", "tried": "the steps on Go 1.26", "needs": "the browser and its version"}
	aDelegation = map[string]any{"title": "Add the rung index", "why": "So the board reads cards by rung at once.",
		"summary": "An index on tasks.rung. A test reads the plan.", "brief": "In store.go add an index on tasks.rung; a test reads it.",
		"acceptance": []string{"TestRungIndex passes"}}
)

func TestGateFirstCallHandsOutTheSkillAndTheSecondRuns(t *testing.T) {
	e := newGateEnv(t, gatedSession)
	text, isErr := e.call(t, policy.ToolEscalate, anEscalation)
	if want := skillText(t, "escalate") + "\n\nNow call escalate again, written this way."; isErr || text != want {
		t.Fatalf("the first escalate = %q (error %v), want %q", text, isErr, want)
	}
	if len(e.escalator.calls) != 0 {
		t.Fatalf("the first escalate asked a human: %v", e.escalator.calls)
	}
	rows := e.store.auditRows()
	if a := rows[len(rows)-1]; a.Decision != "skill_handed" || a.Tool != policy.ToolEscalate || a.Reason != "escalate" || a.Session != gatedSession || a.Step != "coding-card" {
		t.Fatalf("the hand-out's audit row = %+v, want skill_handed of escalate on escalate in the session and step coding-card", a)
	}
	if text, isErr := e.call(t, policy.ToolEscalate, anEscalation); isErr || !strings.HasPrefix(text, "escalated; this session will end") || len(e.escalator.calls) != 1 {
		t.Fatalf("the second escalate = %q (error %v) with %d calls, want it to run", text, isErr, len(e.escalator.calls))
	}
}

func TestGateTheOtherToolOfTheSkillRunsAtOnce(t *testing.T) {
	e := newGateEnv(t, gatedSession)
	if text, _ := e.call(t, policy.ToolEscalate, map[string]any{}); !strings.HasSuffix(text, "Now call escalate again, written this way.") {
		t.Fatalf("the first escalate with no arguments = %q, want the hand-out", text)
	}
	if text, isErr := e.call(t, policy.ToolRequestInfo, aQuestion); isErr || !strings.HasPrefix(text, "asked the issue's author") || len(e.escalator.calls) != 1 {
		t.Fatalf("request_info after escalate's hand-out = %q (error %v), want it to run", text, isErr)
	}
	text, isErr := e.call(t, policy.ToolDelegate, aDelegation)
	if want := skillText(t, "delegate") + "\n\nNow call delegate again, written this way."; isErr || text != want || len(e.delegator.calls) != 0 {
		t.Fatalf("the first delegate = %q (error %v, %d filed), want the hand-out of another skill", text, isErr, len(e.delegator.calls))
	}
}

func TestGateAManualReadLiftsTheGate(t *testing.T) {
	e := newGateEnv(t, gatedSession)
	if text, isErr := e.call(t, policy.ToolManual, map[string]any{"topic": "delegate"}); isErr || text != skillText(t, "delegate") {
		t.Fatalf("manual of delegate = %q (error %v), want the skill's body", text, isErr)
	}
	rows := e.store.auditRows()
	if a := rows[len(rows)-1]; a.Decision != "skill_read" || a.Tool != policy.ToolManual || a.Reason != "delegate" || a.Session != gatedSession {
		t.Fatalf("the read's audit row = %+v, want skill_read of delegate on manual in the session", a)
	}
	if text, isErr := e.call(t, policy.ToolDelegate, aDelegation); isErr || len(e.delegator.calls) != 1 {
		t.Fatalf("delegate after the manual's read = %q (error %v), want it to run", text, isErr)
	}
	if text, _ := e.call(t, policy.ToolRequestInfo, aQuestion); !strings.HasSuffix(text, "Now call request_info again, written this way.") {
		t.Fatalf("request_info = %q, want the hand-out: the read was of another skill", text)
	}
}

// The topic request_info reads escalate's instructions, so after it
// escalate runs at its first call too.
func TestGateAReadOfAToolsTopicLiftsTheGateOfItsSkill(t *testing.T) {
	e := newGateEnv(t, gatedSession)
	if text, isErr := e.call(t, policy.ToolManual, map[string]any{"topic": "request_info"}); isErr || text != skillText(t, "escalate") {
		t.Fatalf("manual of request_info = %q (error %v), want escalate's body", text, isErr)
	}
	rows := e.store.auditRows()
	if a := rows[len(rows)-1]; a.Decision != "skill_read" || a.Reason != "escalate" {
		t.Fatalf("the read's audit row = %+v, want skill_read of escalate", a)
	}
	if text, isErr := e.call(t, policy.ToolEscalate, anEscalation); isErr || !strings.HasPrefix(text, "escalated; this session will end") {
		t.Fatalf("escalate after the read of request_info = %q (error %v), want it to run", text, isErr)
	}
}

func TestGateIsPerSession(t *testing.T) {
	e := newGateEnv(t, gatedSession)
	e.store.addAudit(AuditRow{TaskID: "42", Session: "s-earlier", Tool: policy.ToolEscalate, Decision: "skill_handed", Reason: "escalate"})
	if text, _ := e.call(t, policy.ToolEscalate, anEscalation); !strings.HasSuffix(text, "Now call escalate again, written this way.") {
		t.Fatalf("escalate = %q, want the hand-out: the task's earlier session had it, this one did not", text)
	}
}

// A hand-out the store cannot record would come again at every call, so
// the call runs instead.
func TestGateLetsTheCallRunWhenItCannotRecordTheHandOut(t *testing.T) {
	e := newGateEnv(t, gatedSession)
	e.store.failAudits = true
	if text, isErr := e.call(t, policy.ToolEscalate, anEscalation); isErr || strings.HasSuffix(text, "Now call escalate again, written this way.") {
		t.Fatalf("the first escalate = %q (error %v), want it to run", text, isErr)
	}
	if len(e.escalator.calls) != 1 {
		t.Fatalf("escalations = %v, want the one call", e.escalator.calls)
	}
}
