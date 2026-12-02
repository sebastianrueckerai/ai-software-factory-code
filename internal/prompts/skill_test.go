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
  gateway: []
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
		"a tool list names it": {
			"gateway: []", "gateway: [guide]",
			"step s: tool guide comes from the skills key, no tool list names it",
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

// The coding step's guide tool names its four skills, its parameter name is
// their enum, and the description holds 45 words, at the gateway's cap:
// the lead's 11, debugging's 16, delegate-card's 3, ask-human's 5 and
// request-tool's 10, each with its name.
func TestGuideToolOfCoding(t *testing.T) {
	tool, ok := GuideTool("coding", policy.StepChange{})
	if !ok {
		t.Fatal("coding offers no guide tool")
	}
	if tool.Name != "guide" {
		t.Errorf("the guide tool is named %q", tool.Name)
	}
	b, err := json.Marshal(tool.Parameters)
	if err != nil {
		t.Fatal(err)
	}
	var params struct {
		Properties struct {
			Name struct {
				Type string
				Enum []string
			}
		}
		Required []string
	}
	if err := json.Unmarshal(b, &params); err != nil {
		t.Fatal(err)
	}
	if params.Properties.Name.Type != "string" || !slices.Equal(params.Properties.Name.Enum,
		[]string{"debugging", "delegate-card", "ask-human", "request-tool"}) {
		t.Errorf("name = %s %q, want string and the enum of the four skills", params.Properties.Name.Type, params.Properties.Name.Enum)
	}
	if !slices.Equal(params.Required, []string{"name"}) {
		t.Errorf("required = %q, want name", params.Required)
	}
	if n := ToolWords(tool); n != 45 {
		t.Errorf("the guide description holds %d words, want 45, at the cap", n)
	}
	if _, ok := GuideTool("compact", policy.StepChange{}); ok {
		t.Error("compact, with no skills, offers a guide tool")
	}
	if _, ok := GuideTool("no-such-step", policy.StepChange{}); ok {
		t.Error("a step with no profile offers a guide tool")
	}
}

// guide {"name":"request-tool"} returns the file without its first two
// lines, and a name no skill of the coding job holds is refused with the
// skills it may read.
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
		body != "guide: tables is no skill of this job: read one of debugging, delegate-card, ask-human, request-tool" {
		t.Errorf("Skill(coding, tables) = %q, %v; want the refusal with the coding skills", body, ok)
	}
	if _, ok := Skill("no-such-step", "tables", policy.StepChange{}); ok {
		t.Error("a step with no profile holds skills")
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

// A planner step given one skill by its project offers a guide tool of that
// one skill and reads its body; without the change it has none.
func TestGuideToolTakesTheStepChange(t *testing.T) {
	change := policy.StepChange{AddSkills: []string{"planner/code-reading"}}
	tool, ok := GuideTool("planner-spec", change)
	if !ok {
		t.Fatal("planner-spec with code-reading offers no guide tool")
	}
	full, err := fs.ReadFile(embedded, "skills/planner/code-reading.md")
	if err != nil {
		t.Fatal(err)
	}
	trigger, wantBody, _ := strings.Cut(strings.TrimSpace(string(full)), "\n\n")
	if want := "Read a skill of your job before you act on it.\ncode-reading: " + trigger; tool.Description != want {
		t.Errorf("description = %q, want %q", tool.Description, want)
	}
	enum := tool.Parameters["properties"].(map[string]any)["name"].(map[string]any)["enum"]
	if !slices.Equal(enum.([]string), []string{"code-reading"}) {
		t.Errorf("enum = %q, want [code-reading]", enum)
	}
	if body, ok := Skill("planner-spec", "code-reading", change); !ok || body != wantBody {
		t.Errorf("Skill = %q, %v; want the file without its first two lines", body, ok)
	}
	if _, ok := GuideTool("planner-spec", policy.StepChange{}); ok {
		t.Error("planner-spec without a change offers a guide tool")
	}
	if body, ok := Skill("coding", "debugging", policy.StepChange{RemoveSkills: []string{"coding/debugging"}}); ok ||
		body != "guide: debugging is no skill of this job: read one of delegate-card, ask-human, request-tool" {
		t.Errorf("Skill of a removed skill = %q, %v; want the refusal with the three left", body, ok)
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
