package prompts

import (
	"maps"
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
  lead: "Stuck? Read on."
  drop: "Drop me."
tools:
  builtin: [bash, read]
  gateway: [delegate, escalate, request_info]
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
		t.Errorf("the guide's read of a gating skill = %q, %v; want the body alone", body, ok)
	}
}

func TestGuideToolOfAGatedSession(t *testing.T) {
	c, err := loadGate(t, gateFS(gateProfile))
	if err != nil {
		t.Fatal(err)
	}
	direct, _ := c.guideTool("s", policy.StepChange{})
	if want := "Read a skill of your job before you act on it.\ndebugging: when an error does not name its cause\nask-human: before escalate or request_info\ndelegate-card: before delegate"; direct.Description != want {
		t.Errorf("the direct guide = %q, want %q", direct.Description, want)
	}
	if off, _ := c.guideTool("s", policy.StepChange{Gate: "off"}); off.Description != direct.Description {
		t.Errorf("the guide with gate off = %q, want the direct one", off.Description)
	}
	gated, ok := c.guideTool("s", policy.StepChange{Gate: "on"})
	if want := "Stuck? Read on.\ndebugging: when an error does not name its cause"; !ok || gated.Description != want {
		t.Errorf("the gated guide = %q, %v; want %q", gated.Description, ok, want)
	}
	enum := gated.Parameters["properties"].(map[string]any)["name"].(map[string]any)["enum"].([]string)
	if len(enum) != 1 || enum[0] != "debugging" {
		t.Errorf("the gated guide's names = %q, want debugging alone", enum)
	}
	if _, ok := c.guideTool("s", policy.StepChange{Gate: "on", RemoveSkills: []string{"coding/debugging"}}); ok {
		t.Error("a gated session whose skills all gate a tool offers a guide tool")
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
		"no lead":                  {"  lead: \"Stuck? Read on.\"\n", "", "step s: a skill gates a tool, so gated.lead must hold the guide tool's first line in a gated session"},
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
	chat := strings.NewReplacer("step: s", "step: chat", "builtin: [bash, read]", "builtin: []", "  gateway: [delegate, escalate, request_info]", "  gateway: []", "chat: []", "chat: [escalate, new_card]", "budget_words: 9", "budget_words: 9\nbudget_tool_words: 500", "coding/ask-human, coding/delegate-card]", "coding/twice]", "{ask-human: [escalate, request_info], delegate-card: [delegate]}", "{twice: [escalate]}").Replace(gateProfile)
	plain := strings.NewReplacer("step: s", "step: plain", "skills: [coding/debugging, coding/ask-human, coding/delegate-card]\ngated:\n  skills: {ask-human: [escalate, request_info], delegate-card: [delegate]}\n  lead: \"Stuck? Read on.\"\n  drop: \"Drop me.\"\n", "skills: []\n").Replace(gateProfile)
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
