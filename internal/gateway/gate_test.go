package gateway_test

import (
	"os"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const gatedSession = "s-000000000003"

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

var anEscalation = map[string]any{"question": "Which license?", "reason": "the issue names none",
	"recommendation": "MIT, as the other repositories", "choices": []string{"MIT", "Apache-2.0"}, "choice": "MIT"}

func TestGateFirstCallHandsOutTheSkillAndTheSecondRuns(t *testing.T) {
	e := newToolEnvAs(t, running("coder"), toolPolicy(policy.ToolCap{MaxRequests: 3, MaxEUR: 0.1}), gatedSession, "coding-card")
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
