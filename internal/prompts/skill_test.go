package prompts

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// skillFS is a catalog with the step s profile, two skill files and one
// malformed one.
func skillFS(profile string) fstest.MapFS {
	return fstest.MapFS{
		"profiles/s.yaml":               {Data: []byte(profile)},
		"chunks/s.md":                   {Data: []byte("S\n")},
		"steps/s.md":                    {Data: []byte("P\n")},
		"skills/coding/debugging.md":    {Data: []byte("when an error does not name its cause\n\nThe body.\n")},
		"skills/coding/malformed.md":    {Data: []byte("a trigger with no blank line\nThe body is on the next line.\n")},
		"skills/coding/request-tool.md": {Data: []byte("when the check lacks a binary\n\nThe other body.\n")},
	}
}

const skillProfile = `step: s
purpose: session
reader: human
forms: []
paragraph: s
facts: session
skills: [coding/debugging, coding/request-tool]
tools:
  builtin: [bash, read]
  gateway: [manual]
  chat: []
agents_md: false
budget_words: 1
`

func TestSkillsLoad(t *testing.T) {
	c, err := load(skillFS(skillProfile), testWriting)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := c.skill("s", "request-tool", policy.StepChange{})
	if !ok || body != "The other body." {
		t.Errorf("Skill = %q, %v; want the file without its trigger and blank line", body, ok)
	}
	if _, ok := c.skill("s", "debugging", policy.StepChange{}); !ok {
		t.Error("debugging is no skill of step s")
	}
}

func TestSkillRules(t *testing.T) {
	for name, row := range map[string]struct{ from, to, want string }{
		"one skill": {
			"skills: [coding/debugging, coding/request-tool]", "skills: [coding/debugging]",
			"step s: one skill belongs in the paragraph, not in skills",
		},
		"no file": {
			"skills: [coding/debugging, coding/request-tool]", "skills: [coding/nope, coding/debugging]",
			"step s: skill coding/nope has no file skills/coding/nope.md",
		},
		"one base name": {
			"skills: [coding/debugging, coding/request-tool]", "skills: [coding/debugging, project-agent/debugging]",
			"step s: skills coding/debugging and project-agent/debugging share the base name debugging",
		},
		"no manual": {
			"gateway: [manual]", "gateway: []",
			"step s: skills are topics of the tool manual, which the step lacks",
		},
		"no blank line": {
			"skills: [coding/debugging, coding/request-tool]", "skills: [coding/malformed, coding/request-tool]",
			"step s: skill coding/malformed is not a trigger, a blank line and a body",
		},
	} {
		t.Run(name, func(t *testing.T) {
			profile := strings.Replace(skillProfile, row.from, row.to, 1)
			if profile == skillProfile {
				t.Fatalf("%q is not in the profile", row.from)
			}
			_, err := load(skillFS(profile), testWriting)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("load = %v, want it to hold %q", err, row.want)
			}
		})
	}
	if _, err := load(skillFS(skillProfile), testWriting); err != nil {
		t.Fatalf("the valid profile: %v", err)
	}
}

// The coding step's manual tool takes the topic factory and the four
// skills, and its description is the one line of 21 words.
func TestManualToolOfCoding(t *testing.T) {
	tool, ok := ManualTool("coding", policy.StepChange{})
	if !ok {
		t.Fatal("coding's manual has no topics")
	}
	if tool.Name != "manual" {
		t.Errorf("the manual tool is named %q", tool.Name)
	}
	b, err := json.Marshal(tool.Parameters)
	if err != nil {
		t.Fatal(err)
	}
	var params struct {
		Properties map[string]struct {
			Type string
			Enum []string
		}
		Required []string
	}
	if err := json.Unmarshal(b, &params); err != nil {
		t.Fatal(err)
	}
	topic := params.Properties["topic"]
	if len(params.Properties) != 1 || topic.Type != "string" || !slices.Equal(topic.Enum,
		[]string{"factory", "debugging", "delegate-card", "ask-human", "request-tool"}) {
		t.Errorf("properties = %+v, want topic alone, a string with the enum factory and the four skills", params.Properties)
	}
	if params.Required != nil {
		t.Errorf("required = %q, want none: no topic is the index", params.Required)
	}
	if n := ToolWords(tool); n != 39 {
		t.Errorf("the manual description holds %d words, want 39", n)
	}
	if _, ok := ManualTool("compact", policy.StepChange{}); ok {
		t.Error("compact, with no skills, has manual topics")
	}
	if _, ok := ManualTool("no-such-step", policy.StepChange{}); ok {
		t.Error("a step with no profile has manual topics")
	}
}

// A manual call with no topic lists the factory and each skill with its
// trigger line; in a gated session the three skills that gate a tool drop
// out, and so do their topics.
func TestManualIndexOfCoding(t *testing.T) {
	const head = "Call manual with one of these topics:\nfactory: how the factory works: the card states, the gates, the process\n" +
		"debugging: when an error does not show its cause, or a reported fault does not happen"
	if got, want := ManualIndex("coding", policy.StepChange{}), head+"\ndelegate-card: before delegate\nask-human: before escalate or request_info\n"+
		"request-tool: when a command needs a program the sandbox lacks"; got != want {
		t.Errorf("the index = %q, want %q", got, want)
	}
	on := policy.StepChange{Gate: "on"}
	if got := ManualIndex("coding", on); got != head {
		t.Errorf("the gated index = %q, want %q", got, head)
	}
	tool, ok := ManualTool("coding", on)
	if enum, _ := tool.Parameters["properties"].(map[string]any)["topic"].(map[string]any)["enum"].([]string); !ok || !slices.Equal(enum, []string{"factory", "debugging"}) {
		t.Errorf("the gated topics = %q, %v; want factory and debugging", enum, ok)
	}
}

// A skill about tools is a topic only while the step holds one of them.
func TestManualIndexFollowsTheStepsTools(t *testing.T) {
	const head = "Call manual with one of these topics:\nfactory: how the factory works: the card states, the gates, the process\n" +
		"debugging: when an error does not show its cause, or a reported fault does not happen\n"
	const tail = "request-tool: when a command needs a program the sandbox lacks"
	one := policy.StepChange{RemoveTools: []string{"delegate", "escalate"}}
	if got, want := ManualIndex("coding", one), head+"ask-human: before escalate or request_info\n"+tail; got != want {
		t.Errorf("the index without delegate and escalate = %q, want %q", got, want)
	}
	both := policy.StepChange{RemoveTools: []string{"escalate", "request_info"}}
	if got, want := ManualIndex("coding", both), head+"delegate-card: before delegate\n"+tail; got != want {
		t.Errorf("the index without escalate and request_info = %q, want %q", got, want)
	}
	if got, ok := Skill("coding", "ask-human", both); ok || got != "manual: ask-human is no topic of this job: read one of factory, debugging, delegate-card, request-tool" {
		t.Errorf("the skill of tools the step lacks = %q, %v; want the refusal", got, ok)
	}
}

// manual {"topic":"request-tool"} returns the file without its first two
// lines, and a topic no skill of the coding job holds is refused with the
// topics it may read.
func TestSkillOfCoding(t *testing.T) {
	full, err := fs.ReadFile(embedded, "skills/coding/request-tool.md")
	if err != nil {
		t.Fatal(err)
	}
	_, wantBody, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	body, ok := Skill("coding", "request-tool", policy.StepChange{})
	if !ok || body != wantBody {
		t.Errorf("Skill = %q, %v; want the file without its first two lines", body, ok)
	}
	if body, ok := Skill("coding", "tables", policy.StepChange{}); ok ||
		body != "manual: tables is no topic of this job: read one of factory, debugging, delegate-card, ask-human, request-tool" {
		t.Errorf("Skill(coding, tables) = %q, %v; want the refusal with the coding topics", body, ok)
	}
	if body, ok := Skill("no-such-step", "tables", policy.StepChange{}); ok || body != "manual: tables is no topic of this job: read one of factory" {
		t.Errorf("Skill(no-such-step, tables) = %q, %v; want the refusal with the topic factory alone", body, ok)
	}
}

// The code-reading skill of the coder and of the planner holds at most 150
// words in the shape a profile's skills key loads.
func TestCodeReadingSkill(t *testing.T) {
	for _, file := range []string{"skills/coding/code-reading.md", "skills/planner/code-reading.md"} {
		b, err := fs.ReadFile(embedded, file)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(strings.Fields(string(b))); n > 150 {
			t.Errorf("%s holds %d words, want at most 150", file, n)
		}
		if _, _, ok := skillBody(strings.TrimSpace(string(b))); !ok {
			t.Errorf("%s is not a trigger, a blank line and a body", file)
		}
	}
}

// A planner step given one skill by its project has the topic of that one
// skill and reads its body; without the change its manual has no topics.
func TestManualToolTakesTheStepChange(t *testing.T) {
	change := policy.StepChange{AddSkills: []string{"planner/code-reading"}}
	tool, ok := ManualTool("planner-spec", change)
	if !ok {
		t.Fatal("planner-spec with code-reading has no manual topics")
	}
	full, err := fs.ReadFile(embedded, "skills/planner/code-reading.md")
	if err != nil {
		t.Fatal(err)
	}
	_, wantBody, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	enum := tool.Parameters["properties"].(map[string]any)["topic"].(map[string]any)["enum"]
	if !slices.Equal(enum.([]string), []string{"factory", "code-reading"}) {
		t.Errorf("enum = %q, want [factory code-reading]", enum)
	}
	if got, want := ManualIndex("planner-spec", change), "Call manual with one of these topics:\nfactory: how the factory works: the card states, the gates, the process\n"+
		"code-reading: before you read a code file whole, or to find who calls a function"; got != want {
		t.Errorf("the index = %q, want %q", got, want)
	}
	if body, ok := Skill("planner-spec", "code-reading", change); !ok || body != wantBody {
		t.Errorf("Skill = %q, %v; want the file without its first two lines", body, ok)
	}
	if _, ok := ManualTool("planner-spec", policy.StepChange{}); ok {
		t.Error("planner-spec without a change has manual topics")
	}
	if body, ok := Skill("coding", "debugging", policy.StepChange{RemoveSkills: []string{"coding/debugging"}}); ok ||
		body != "manual: debugging is no topic of this job: read one of factory, delegate-card, ask-human, request-tool" {
		t.Errorf("Skill of a removed skill = %q, %v; want the refusal with the four topics left", body, ok)
	}
}

// CheckStepChange refuses each change that does not fit the step's profile,
// naming the step and what to write instead.
func TestCheckStepChange(t *testing.T) {
	const harness = "coding, coding-card, planner-cards, planner-criteria, planner-replan, planner-revert, planner-spec, prover, repo-map, screening"
	for name, tc := range map[string]struct {
		step   string
		change policy.StepChange
		want   string
	}{
		"no profile":   {"no-such-step", policy.StepChange{}, "step no-such-step has no profile: change a harness step, one of " + harness},
		"no harness":   {"project-agent", policy.StepChange{AddSkills: []string{"project-agent/ask"}}, "step project-agent is no harness session: change a harness step, one of " + harness},
		"foreign tool": {"planner-spec", policy.StepChange{RemoveTools: []string{"edit"}}, "step planner-spec: remove_tools names edit, which the step lacks: name one of bash, glob, grep, outline, read, uses"},
		"no tool left": {"planner-spec", policy.StepChange{RemoveTools: []string{"bash", "glob", "grep", "outline", "read", "uses"}}, "step planner-spec: remove_tools takes every built-in tool: keep at least one of bash, glob, grep, outline, read, uses"},
		"no file": {"coding-card", policy.StepChange{AddSkills: []string{"coding/nope"}}, "step coding-card: add_skills names coding/nope, which has no file skills/coding/nope.md: name one of " +
			"coding/ask-human, coding/code-reading, coding/debugging, coding/delegate-card, coding/request-tool, planner/code-reading, project-agent/ask, project-agent/card-text, project-agent/tables"},
		"had already":    {"coding-card", policy.StepChange{AddSkills: []string{"coding/debugging"}}, "step coding-card: add_skills names coding/debugging, which the step has already: drop it from add_skills"},
		"foreign skill":  {"coding-card", policy.StepChange{RemoveSkills: []string{"coding/code-reading"}}, "step coding-card: remove_skills names coding/code-reading, which the step lacks: name one of coding/debugging, coding/delegate-card, coding/ask-human, coding/request-tool"},
		"no skills":      {"planner-spec", policy.StepChange{RemoveSkills: []string{"planner/code-reading"}}, "step planner-spec: remove_skills names planner/code-reading, but the step has no skills: drop remove_skills"},
		"same base name": {"coding-card", policy.StepChange{AddSkills: []string{"coding/code-reading", "planner/code-reading"}}, "step coding-card: skills coding/code-reading and planner/code-reading share the base name code-reading: keep one of them"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := CheckStepChange(tc.step, tc.change); err == nil || err.Error() != tc.want {
				t.Errorf("CheckStepChange = %v, want %s", err, tc.want)
			}
		})
	}
	c, err := load(skillFS(skillProfile), testWriting)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.checkStepChange("s", policy.StepChange{AddSkills: []string{"coding/malformed"}}); err == nil ||
		err.Error() != "step s: add_skills names coding/malformed, which is not a trigger, a blank line and a body: fix skills/coding/malformed.md" {
		t.Errorf("checkStepChange with a malformed skill = %v, want the refusal", err)
	}
	for _, ok := range []struct {
		step   string
		change policy.StepChange
	}{
		{"coding-card", policy.StepChange{RemoveTools: []string{"outline", "uses"}, AddSkills: []string{"coding/code-reading"}}},
		{"planner-spec", policy.StepChange{AddSkills: []string{"planner/code-reading"}}},
		{"coding", policy.StepChange{RemoveSkills: []string{"coding/debugging", "coding/delegate-card", "coding/ask-human", "coding/request-tool"}}},
		{"screening", policy.StepChange{}},
	} {
		if err := CheckStepChange(ok.step, ok.change); err != nil {
			t.Errorf("CheckStepChange(%s, %+v) = %v, want nil", ok.step, ok.change, err)
		}
	}
}
