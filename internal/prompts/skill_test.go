package prompts

import (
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

// codingIndexHead is the coding index up to the instructions of its tools.
const codingIndexHead = "Call manual with one of these topics:\n" +
	"factory: Card flow, gates and how a plan becomes a feature. Read when a state, a gate or a refusal is unclear.\n" +
	"debugging: Steps to find the cause of a fault. Read when an error does not show its cause, or a reported fault does not happen.\n" +
	"Instructions of a tool, which the tool also gives at its first call:\n"

// CheckStepChange refuses each change that does not fit the step's profile,
// naming the step and what to write instead.
func TestCheckStepChange(t *testing.T) {
	for name, tc := range map[string]struct {
		step   string
		change policy.StepChange
		want   string
	}{
		"no profile":     {"no-such-step", policy.StepChange{}, "step no-such-step has no profile"},
		"no harness":     {"project-agent", policy.StepChange{AddSkills: []string{"project-agent/escalate"}}, "step project-agent is no harness session"},
		"foreign tool":   {"planner-spec", policy.StepChange{RemoveTools: []string{"edit"}}, "step planner-spec: remove_tools names edit, which the step lacks"},
		"no tool left":   {"planner-spec", policy.StepChange{RemoveTools: []string{"glob", "grep", "outline", "read", "uses"}}, "step planner-spec: remove_tools takes every built-in tool: keep at least one"},
		"no file":        {"coding-card", policy.StepChange{AddSkills: []string{"coding/nope"}}, "step coding-card: add_skills names coding/nope, which has no file skills/coding/nope.md"},
		"had already":    {"coding-card", policy.StepChange{AddSkills: []string{"coding/debugging"}}, "step coding-card: add_skills names coding/debugging, which the step has already: drop it from add_skills"},
		"foreign skill":  {"coding-card", policy.StepChange{RemoveSkills: []string{"coding/code-reading"}}, "step coding-card: remove_skills names coding/code-reading, which the step lacks"},
		"no skills":      {"planner-spec", policy.StepChange{RemoveSkills: []string{"planner/code-reading"}}, "step planner-spec: remove_skills names planner/code-reading, but the step has no skills: drop remove_skills"},
		"same base name": {"coding-card", policy.StepChange{AddSkills: []string{"coding/code-reading", "planner/code-reading"}}, "step coding-card: skills coding/code-reading and planner/code-reading share the base name code-reading: keep one of them"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := CheckStepChange(tc.step, tc.change); err == nil || !strings.Contains(err.Error(), tc.want) {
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
