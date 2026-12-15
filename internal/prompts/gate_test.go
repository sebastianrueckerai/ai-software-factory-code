package prompts

import (
	"testing"
	"testing/fstest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const gateProfile = `step: s
purpose: session
reader: model
forms: []
chunks: [s]
paragraph: s
facts: session
skills: [coding/debugging, coding/escalate, coding/delegate]
gated: {escalate: [escalate, request_info], delegate: [delegate]}
tools:
  builtin: [bash, read]
  gateway: [delegate, escalate, manual, request_info]
  chat: []
agents_md: false
budget_words: 9
`

// gateFS is skillFS with two skills that gate tools: escalate gates
// escalate and request_info, delegate gates delegate.
func gateFS(profile string) map[string]string {
	return map[string]string{
		"profiles/s.yaml":            profile,
		"chunks/s.md":                "S\n",
		"steps/s.md":                 "P\n",
		"skills/coding/debugging.md": "when an error does not name its cause\n\nThe body.\n",
		"skills/coding/escalate.md":  "before escalate or request_info\n\nAsk one question.\n",
		"skills/coding/delegate.md":  "before delegate\n\nOne card, one behaviour.\n",
	}
}

func loadGate(t *testing.T, files map[string]string) (*catalog, error) {
	t.Helper()
	return load(mapFS(files), testWriting)
}

// The first call of a gated tool in a session answers with its skill's
// text instead of running; a tool no skill gates, or whose skill the
// project removed, runs.
func TestGateHandsOutTheSkillOfTheTool(t *testing.T) {
	c, err := loadGate(t, gateFS(gateProfile))
	if err != nil {
		t.Fatal(err)
	}
	none := policy.StepChange{}
	for tool, want := range map[string][2]string{
		"escalate":     {"escalate", "Ask one question.\n\nNow call escalate again, written this way."},
		"request_info": {"escalate", "Ask one question.\n\nNow call request_info again, written this way."},
		"delegate":     {"delegate", "One card, one behaviour.\n\nNow call delegate again, written this way."},
	} {
		skill, text, ok := c.gate("s", tool, none)
		if !ok || skill != want[0] || text != want[1] {
			t.Errorf("gate of %s = %q, %q, %v; want %q, %q", tool, skill, text, ok, want[0], want[1])
		}
	}
	if _, _, ok := c.gate("s", "bash", none); ok {
		t.Error("bash, which no skill gates, has a hand-out")
	}
	if _, _, ok := c.gate("s", "delegate", policy.StepChange{RemoveSkills: []string{"coding/delegate"}}); ok {
		t.Error("delegate has a hand-out after the project removed its skill")
	}
	for _, topic := range []string{"escalate", "request_info"} {
		if skill, body, ok := c.skill("s", topic, none); !ok || skill != "escalate" || body != "Ask one question." {
			t.Errorf("the manual's read of %s = %q, %q, %v; want escalate's body alone", topic, skill, body, ok)
		}
	}
}

func mapFS(files map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, text := range files {
		out[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return out
}
