package prompts

import (
	"slices"
	"strings"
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
		"skills/coding/twice.md":     "before escalate\n\nA second gate of escalate.\n",
	}
}

func loadGate(t *testing.T, files map[string]string) (*catalog, error) {
	t.Helper()
	return load(mapFS(files), testWriting)
}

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

func TestManualToolListsTheToolsInstructions(t *testing.T) {
	c, err := loadGate(t, gateFS(gateProfile))
	if err != nil {
		t.Fatal(err)
	}
	enum := func(tool Tool) []string {
		return tool.Parameters["properties"].(map[string]any)["topic"].(map[string]any)["enum"].([]string)
	}
	tool, ok := c.manualTool("s", policy.StepChange{})
	if !ok || tool.Name != "manual" || tool.Description != "Learn about your tools, your skills and the factory you work in. Call with no topic for the list of topics, with topic \"factory\" for the process, or with another, such as \"debugging\", for that part of your job." {
		t.Errorf("the manual tool = %+v, %v; want manual with the line of the topics", tool, ok)
	} else if got := enum(tool); !slices.Equal(got, []string{"factory", "debugging", "escalate", "request_info", "delegate"}) {
		t.Errorf("the topics = %q, want factory, debugging and the three tools", got)
	}
	_, lines := c.manualTopics("s", policy.StepChange{})
	if want := []string{"factory: Card flow, gates and how a plan becomes a feature. Read when a state, a gate or a refusal is unclear.",
		"debugging: when an error does not name its cause", "Instructions of a tool, which the tool also gives at its first call:",
		"escalate: before escalate or request_info", "request_info: The same text as escalate.", "delegate: before delegate"}; !slices.Equal(lines, want) {
		t.Errorf("the index = %q, want %q", lines, want)
	}
	tool, ok = c.manualTool("s", policy.StepChange{RemoveSkills: []string{"coding/debugging"}})
	if !ok || !slices.Equal(enum(tool), []string{"factory", "escalate", "request_info", "delegate"}) {
		t.Errorf("the manual without debugging = %+v, %v; want the topics factory and the three tools", tool, ok)
	}
}

func TestGateRules(t *testing.T) {
	for name, row := range map[string]struct{ from, to, want string }{
		"two skills gate one tool": {"delegate: [delegate]}", "delegate: [delegate, escalate]}", "step s: skills coding/delegate and coding/escalate both gate escalate"},
		"a tool the step lacks":    {"delegate: [delegate]}", "delegate: [web_search]}", "step s: skill coding/delegate gates web_search, which the step lacks"},
		"no skill of the step":     {"delegate: [delegate]}", "twice: [delegate]}", "step s: gated names twice, which is no skill of the step"},
	} {
		t.Run(name, func(t *testing.T) {
			profile := strings.Replace(gateProfile, row.from, row.to, 1)
			if profile == gateProfile {
				t.Fatalf("%q is not in the profile", row.from)
			}
			if _, err := loadGate(t, gateFS(profile)); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("load = %v, want it to hold %q", err, row.want)
			}
		})
	}
}

func mapFS(files map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, text := range files {
		out[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return out
}
