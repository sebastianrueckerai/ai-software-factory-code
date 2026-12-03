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
		"skills/coding/request_tool.md": {Data: []byte("when the check lacks a binary\n\nThe other body.\n")},
	}
}

const skillProfile = `step: s
purpose: session
reader: human
forms: []
paragraph: s
facts: session
skills: [coding/debugging, coding/request_tool]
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
	skill, body, ok := c.skill("s", "request_tool", policy.StepChange{})
	if !ok || skill != "request_tool" || body != "The other body." {
		t.Errorf("Skill = %q, %q, %v; want request_tool and the file without its trigger and blank line", skill, body, ok)
	}
	if _, _, ok := c.skill("s", "debugging", policy.StepChange{}); !ok {
		t.Error("debugging is no skill of step s")
	}
}

func TestSkillRules(t *testing.T) {
	for name, row := range map[string]struct{ from, to, want string }{
		"one skill": {
			"skills: [coding/debugging, coding/request_tool]", "skills: [coding/debugging]",
			"step s: one skill belongs in the paragraph, not in skills",
		},
		"no file": {
			"skills: [coding/debugging, coding/request_tool]", "skills: [coding/nope, coding/debugging]",
			"step s: skill coding/nope has no file skills/coding/nope.md",
		},
		"one base name": {
			"skills: [coding/debugging, coding/request_tool]", "skills: [coding/debugging, project-agent/debugging]",
			"step s: skills coding/debugging and project-agent/debugging share the base name debugging",
		},
		"no manual": {
			"gateway: [manual]", "gateway: []",
			"step s: skills are topics of the tool manual, which the step lacks",
		},
		"no blank line": {
			"skills: [coding/debugging, coding/request_tool]", "skills: [coding/malformed, coding/request_tool]",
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

// The coding step's manual tool takes the topic factory, debugging and one
// topic per tool with instructions, and its description holds 39 words.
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
		[]string{"factory", "debugging", "delegate", "escalate", "request_info", "request_tool"}) {
		t.Errorf("properties = %+v, want topic alone, a string with the enum factory, debugging and the four tools", params.Properties)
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

// codingIndexHead is the coding index up to the instructions of its tools.
const codingIndexHead = "Call manual with one of these topics:\n" +
	"factory: Card flow, gates and how a plan becomes a feature. Read when a state, a gate or a refusal is unclear.\n" +
	"debugging: Steps to find the cause of a fault. Read when an error does not show its cause, or a reported fault does not happen.\n" +
	"Instructions of a tool, which the tool also gives at its first call:\n"

// A manual call with no topic lists the factory, then the skill that
// belongs to no tool, then the instructions of each tool under the tool's
// name, a tool that shares its text with the one before it pointing there.
func TestManualIndexOfCoding(t *testing.T) {
	want := codingIndexHead +
		"delegate: Which work may go to a new card, and what its text must hold.\n" +
		"escalate: When to ask for a decision, and how to word the question and its choices.\n" +
		"request_info: The same text as escalate.\n" +
		"request_tool: What to try when the sandbox lacks a program, and how to request it."
	if got := ManualIndex("coding", policy.StepChange{}); got != want {
		t.Errorf("the index = %q, want %q", got, want)
	}
}

// A tool's instructions are a topic only while the step holds the tool;
// the first tool it holds carries the text's line.
func TestManualIndexFollowsTheStepsTools(t *testing.T) {
	const tail = "request_tool: What to try when the sandbox lacks a program, and how to request it."
	one := policy.StepChange{RemoveTools: []string{"delegate", "escalate"}}
	if got, want := ManualIndex("coding", one), codingIndexHead+
		"request_info: When to ask for a decision, and how to word the question and its choices.\n"+tail; got != want {
		t.Errorf("the index without delegate and escalate = %q, want %q", got, want)
	}
	both := policy.StepChange{RemoveTools: []string{"escalate", "request_info"}}
	if got, want := ManualIndex("coding", both), codingIndexHead+"delegate: Which work may go to a new card, and what its text must hold.\n"+tail; got != want {
		t.Errorf("the index without escalate and request_info = %q, want %q", got, want)
	}
	if _, got, ok := Skill("coding", "escalate", both); ok || got != "manual: escalate is no topic of this job: read one of factory, debugging, delegate, request_tool" {
		t.Errorf("the instructions of tools the step lacks = %q, %v; want the refusal", got, ok)
	}
}

// manual {"topic":"request_tool"} returns the file without its first two
// lines, and a topic no skill of the coding job holds is refused with the
// topics it may read.
func TestSkillOfCoding(t *testing.T) {
	full, err := fs.ReadFile(embedded, "skills/coding/request_tool.md")
	if err != nil {
		t.Fatal(err)
	}
	_, wantBody, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	skill, body, ok := Skill("coding", "request_tool", policy.StepChange{})
	if !ok || skill != "request_tool" || body != wantBody {
		t.Errorf("Skill = %q, %q, %v; want request_tool and the file without its first two lines", skill, body, ok)
	}
	escalate, err := fs.ReadFile(embedded, "skills/coding/escalate.md")
	if err != nil {
		t.Fatal(err)
	}
	_, wantBody, _ = strings.Cut(strings.TrimSpace(string(escalate)), "\n\n")
	if skill, body, ok := Skill("coding", "request_info", policy.StepChange{}); !ok || skill != "escalate" || body != wantBody {
		t.Errorf("Skill(coding, request_info) = %q, %q, %v; want escalate's skill and body", skill, body, ok)
	}
	if _, body, ok := Skill("coding", "tables", policy.StepChange{}); ok ||
		body != "manual: tables is no topic of this job: read one of factory, debugging, delegate, escalate, request_info, request_tool" {
		t.Errorf("Skill(coding, tables) = %q, %v; want the refusal with the coding topics", body, ok)
	}
	if _, body, ok := Skill("no-such-step", "tables", policy.StepChange{}); ok || body != "manual: tables is no topic of this job: read one of factory" {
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
	if got, want := ManualIndex("planner-spec", change), "Call manual with one of these topics:\n"+
		"factory: Card flow, gates and how a plan becomes a feature. Read when a state, a gate or a refusal is unclear.\n"+
		"code-reading: How to read only the part of a code file you need. Read before you read a code file whole, or to find who calls a function."; got != want {
		t.Errorf("the index = %q, want %q", got, want)
	}
	if _, body, ok := Skill("planner-spec", "code-reading", change); !ok || body != wantBody {
		t.Errorf("Skill = %q, %v; want the file without its first two lines", body, ok)
	}
	if _, ok := ManualTool("planner-spec", policy.StepChange{}); ok {
		t.Error("planner-spec without a change has manual topics")
	}
	if _, body, ok := Skill("coding", "debugging", policy.StepChange{RemoveSkills: []string{"coding/debugging"}}); ok ||
		body != "manual: debugging is no topic of this job: read one of factory, delegate, escalate, request_info, request_tool" {
		t.Errorf("Skill of a removed skill = %q, %v; want the refusal with the five topics left", body, ok)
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
		"no harness":   {"project-agent", policy.StepChange{AddSkills: []string{"project-agent/escalate"}}, "step project-agent is no harness session: change a harness step, one of " + harness},
		"foreign tool": {"planner-spec", policy.StepChange{RemoveTools: []string{"edit"}}, "step planner-spec: remove_tools names edit, which the step lacks: name one of outline, uses, bash, glob, grep, read"},
		"no tool left": {"planner-spec", policy.StepChange{RemoveTools: []string{"bash", "glob", "grep", "outline", "read", "uses"}}, "step planner-spec: remove_tools takes every built-in tool: keep at least one of outline, uses, bash, glob, grep, read"},
		"no file": {"coding-card", policy.StepChange{AddSkills: []string{"coding/nope"}}, "step coding-card: add_skills names coding/nope, which has no file skills/coding/nope.md: name one of " +
			"coding/code-reading, coding/debugging, coding/delegate, coding/escalate, coding/request_tool, planner/code-reading, project-agent/escalate, project-agent/new_card, project-agent/tables"},
		"had already":    {"coding-card", policy.StepChange{AddSkills: []string{"coding/debugging"}}, "step coding-card: add_skills names coding/debugging, which the step has already: drop it from add_skills"},
		"foreign skill":  {"coding-card", policy.StepChange{RemoveSkills: []string{"coding/code-reading"}}, "step coding-card: remove_skills names coding/code-reading, which the step lacks: name one of coding/debugging, coding/delegate, coding/escalate, coding/request_tool"},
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
		{"coding", policy.StepChange{RemoveSkills: []string{"coding/debugging", "coding/delegate", "coding/escalate", "coding/request_tool"}}},
		{"screening", policy.StepChange{}},
	} {
		if err := CheckStepChange(ok.step, ok.change); err != nil {
			t.Errorf("CheckStepChange(%s, %+v) = %v, want nil", ok.step, ok.change, err)
		}
	}
}
