package prompts

import (
	"maps"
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
skills: [coding/debugging, coding/ask-human, coding/delegate-card]
gated:
  skills: {ask-human: [escalate, request_info], delegate-card: [delegate]}
  drop: "Drop me."
tools:
  builtin: [bash, read]
  gateway: [delegate, escalate, manual, request_info]
  chat: []
agents_md: false
budget_words: 9
`

// gateFS is skillFS with two skills that gate tools: ask-human gates
// escalate and request_info, delegate-card gates delegate.
func gateFS(profile string) map[string]string {
	return map[string]string{
		"profiles/s.yaml":                profile,
		"chunks/s.md":                    "S\n",
		"steps/s.md":                     "Keep me. Drop me.\n",
		"skills/coding/debugging.md":     "when an error does not name its cause\n\nThe body.\n",
		"skills/coding/ask-human.md":     "before escalate or request_info\n\nAsk one question.\n",
		"skills/coding/delegate-card.md": "before delegate\n\nOne card, one behaviour.\n",
		"skills/coding/twice.md":         "before escalate\n\nA second gate of escalate.\n",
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
	on := policy.StepChange{Gate: "on"}
	for tool, want := range map[string][2]string{
		"escalate":     {"ask-human", "Ask one question.\n\nNow call escalate again, written this way."},
		"request_info": {"ask-human", "Ask one question.\n\nNow call request_info again, written this way."},
		"delegate":     {"delegate-card", "One card, one behaviour.\n\nNow call delegate again, written this way."},
	} {
		skill, text, ok := c.gate("s", tool, on)
		if !ok || skill != want[0] || text != want[1] {
			t.Errorf("gate of %s = %q, %q, %v; want %q, %q", tool, skill, text, ok, want[0], want[1])
		}
	}
	if _, _, ok := c.gate("s", "bash", on); ok {
		t.Error("bash, which no skill gates, has a hand-out")
	}
	for _, change := range []policy.StepChange{{}, {Gate: "off"}, {Gate: "chance"}} {
		if _, _, ok := c.gate("s", "escalate", change); ok {
			t.Errorf("escalate has a hand-out with gate %q, want one only with on", change.Gate)
		}
	}
	if _, _, ok := c.gate("s", "delegate", policy.StepChange{Gate: "on", RemoveSkills: []string{"coding/delegate-card"}}); ok {
		t.Error("delegate has a hand-out after the project removed its skill")
	}
	if body, ok := c.skill("s", "ask-human", on); !ok || body != "Ask one question." {
		t.Errorf("the manual's read of a gating skill = %q, %v; want the body alone", body, ok)
	}
}

func TestManualToolOfAGatedSession(t *testing.T) {
	c, err := loadGate(t, gateFS(gateProfile))
	if err != nil {
		t.Fatal(err)
	}
	factory := "factory: how the factory works: the card states, the gates, the process"
	enum := func(tool Tool) []string {
		return tool.Parameters["properties"].(map[string]any)["topic"].(map[string]any)["enum"].([]string)
	}
	for _, change := range []policy.StepChange{{}, {Gate: "off"}} {
		tool, ok := c.manualTool("s", change)
		if !ok || tool.Name != "manual" || tool.Description != "Learn about your tools, your skills and the factory you work in. Call with no topic for the list of topics, with topic \"factory\" for the process, or with another, such as \"debugging\", for that part of your job." {
			t.Errorf("gate %q: the manual tool = %+v, %v; want manual with the line of the topics", change.Gate, tool, ok)
		} else if got := enum(tool); !slices.Equal(got, []string{"factory", "debugging", "ask-human", "delegate-card"}) {
			t.Errorf("gate %q: the topics = %q, want factory and the three skills", change.Gate, got)
		}
		_, lines := c.manualTopics("s", change)
		if want := []string{factory, "debugging: when an error does not name its cause", "ask-human: before escalate or request_info", "delegate-card: before delegate"}; !slices.Equal(lines, want) {
			t.Errorf("gate %q: the index = %q, want %q", change.Gate, lines, want)
		}
	}
	gated, ok := c.manualTool("s", policy.StepChange{Gate: "on"})
	if !ok || !slices.Equal(enum(gated), []string{"factory", "debugging"}) {
		t.Errorf("the gated manual = %+v, %v; want the topics factory and debugging", gated, ok)
	}
	if _, lines := c.manualTopics("s", policy.StepChange{Gate: "on"}); !slices.Equal(lines, []string{factory, "debugging: when an error does not name its cause"}) {
		t.Errorf("the gated index = %q, want factory and debugging", lines)
	}
	if _, ok := c.manualTool("s", policy.StepChange{Gate: "on", RemoveSkills: []string{"coding/debugging"}}); ok {
		t.Error("a gated session whose skills all gate a tool offers the manual's topics")
	}
}

func TestGatedSessionPromptDropsTheSentence(t *testing.T) {
	c, err := loadGate(t, gateFS(gateProfile))
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(change policy.StepChange) string {
		cfg, err := c.sessionConfig("s", change)
		if err != nil {
			t.Fatal(err)
		}
		return cfg["agent"].(map[string]any)["build"].(map[string]any)["prompt"].(string)
	}
	direct, gated := prompt(policy.StepChange{}), prompt(policy.StepChange{Gate: "on"})
	if !strings.Contains(direct, "Keep me. Drop me.") {
		t.Fatalf("the direct prompt = %q, want the whole paragraph", direct)
	}
	if want := strings.Replace(direct, "Keep me. Drop me.", "Keep me.", 1); gated != want {
		t.Errorf("the gated prompt = %q, want %q", gated, want)
	}
	if off := prompt(policy.StepChange{Gate: "off"}); off != direct {
		t.Errorf("the prompt with gate off = %q, want the direct one", off)
	}
}

func TestGateRules(t *testing.T) {
	for name, row := range map[string]struct{ from, to, want string }{
		"two skills gate one tool": {"delegate-card: [delegate]}", "delegate-card: [delegate, escalate]}", "step s: skills coding/ask-human and coding/delegate-card both gate escalate"},
		"a tool the step lacks":    {"delegate-card: [delegate]}", "delegate-card: [web_search]}", "step s: skill coding/delegate-card gates web_search, which the step lacks"},
		"no skill of the step":     {"delegate-card: [delegate]}", "twice: [delegate]}", "step s: gated.skills names twice, which is no skill of the step"},
		"drop is no sentence":      {"Drop me.\"", "Drop you.\"", "step s: gated.drop is no sentence of steps/s.md"},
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

func TestCheckStepChangeOfTheGate(t *testing.T) {
	files := gateFS(gateProfile)
	chat := strings.NewReplacer("step: s", "step: chat", "builtin: [bash, read]", "builtin: []", "  gateway: [delegate, escalate, manual, request_info]", "  gateway: []", "chat: []", "chat: [escalate, manual, new_card]", "budget_words: 9", "budget_words: 9\nbudget_tool_words: 500", "coding/ask-human, coding/delegate-card]", "coding/twice]", "{ask-human: [escalate, request_info], delegate-card: [delegate]}", "{twice: [escalate]}").Replace(gateProfile)
	plain := strings.NewReplacer("step: s", "step: plain", "skills: [coding/debugging, coding/ask-human, coding/delegate-card]\ngated:\n  skills: {ask-human: [escalate, request_info], delegate-card: [delegate]}\n  drop: \"Drop me.\"\n", "skills: []\n").Replace(gateProfile)
	maps.Copy(files, map[string]string{"profiles/chat.yaml": chat, "profiles/plain.yaml": plain, "chunks/chat.md": "S\n", "chunks/plain.md": "S\n", "steps/chat.md": "Keep me. Drop me.\n", "steps/plain.md": "Keep me.\n"})
	for _, name := range []string{"chat", "plain"} {
		files["profiles/"+name+".yaml"] = strings.NewReplacer("chunks: [s]", "chunks: ["+name+"]", "paragraph: s", "paragraph: "+name).Replace(files["profiles/"+name+".yaml"])
	}
	c, err := loadGate(t, files)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		step   string
		change policy.StepChange
		want   string
	}{
		"another value":         {"s", policy.StepChange{Gate: "sometimes"}, "step s: gate is sometimes: set one of off, on, chance"},
		"no skill gates":        {"plain", policy.StepChange{Gate: "chance"}, "step plain: gate is chance, but no skill of the step gates a tool: drop gate"},
		"the gating skills go":  {"s", policy.StepChange{Gate: "on", RemoveSkills: []string{"coding/ask-human", "coding/delegate-card"}}, "step s: gate is on, but no skill of the step gates a tool: drop gate"},
		"a chat step's tools":   {"chat", policy.StepChange{Gate: "on", AddSkills: []string{"coding/twice"}}, "step chat is no harness session: change a harness step, one of plain, s"},
		"on":                    {"s", policy.StepChange{Gate: "on"}, ""},
		"chance":                {"s", policy.StepChange{Gate: "chance"}, ""},
		"off without a gate":    {"plain", policy.StepChange{Gate: "off"}, ""},
		"a chat step's gate":    {"chat", policy.StepChange{Gate: "chance"}, ""},
		"a chat step, gate off": {"chat", policy.StepChange{Gate: "off"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := c.checkStepChange(tc.step, tc.change)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || err.Error() != tc.want) {
				t.Errorf("checkStepChange = %v, want %q", err, tc.want)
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
