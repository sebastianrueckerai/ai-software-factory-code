package prompts

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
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
	body, ok := c.skill("s", "request-tool")
	if !ok || body != "The other body." {
		t.Errorf("Skill = %q, %v; want the file without its trigger and blank line", body, ok)
	}
	if _, ok := c.skill("s", "debugging"); !ok {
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
	tool, ok := GuideTool("coding")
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
	if _, ok := GuideTool("compact"); ok {
		t.Error("compact, with no skills, offers a guide tool")
	}
	if _, ok := GuideTool("no-such-step"); ok {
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
	body, ok := Skill("coding", "request-tool")
	if !ok || body != wantBody {
		t.Errorf("Skill = %q, %v; want the file without its first two lines", body, ok)
	}
	if body, ok := Skill("coding", "tables"); ok ||
		body != "guide: tables is no skill of this job: read one of debugging, delegate-card, ask-human, request-tool" {
		t.Errorf("Skill(coding, tables) = %q, %v; want the refusal with the coding skills", body, ok)
	}
	if _, ok := Skill("no-such-step", "tables"); ok {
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
