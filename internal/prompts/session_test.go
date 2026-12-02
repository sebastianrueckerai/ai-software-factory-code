package prompts

import (
	"reflect"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const sessionProfile = `step: s
purpose: session
reader: model
forms: []
chunks: [s]
paragraph: ""
facts: text
answer: ""
tools:
  builtin: [bash, read]
  gateway: [digest]
  chat: []
agents_md: false
budget_words: 1
`

// A harness session is offered only what its profile names: 7 of the 9
// harness tools a profile may keep, the 3 tools no step keeps and 28 of
// the 29 gateway tools are denied, 7 + 3 + 28 = 38 keys, and its standing
// text replaces the harness preamble.
func TestSessionConfigDeniesWhatTheProfileDrops(t *testing.T) {
	c, err := load(fstest.MapFS{"profiles/s.yaml": {Data: []byte(sessionProfile)}, "chunks/s.md": {Data: []byte("S\n")}}, testWriting)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := c.sessionConfig("s", policy.StepChange{})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg["agent"].(map[string]any)["build"].(map[string]any)["prompt"]; got != "S" {
		t.Errorf("agent.build.prompt = %q, want S", got)
	}
	permission := cfg["permission"].(map[string]any)
	if len(permission) != 38 {
		t.Errorf("permission holds %d keys, want 38: %v", len(permission), permission)
	}
	for _, tool := range []string{"check", "edit", "glob", "grep", "outline", "todowrite", "uses", "skill", "task", "webfetch", "factory-tools_web_search", "factory-tools_escalate"} {
		if permission[tool] != "deny" {
			t.Errorf("permission %s = %v, want deny", tool, permission[tool])
		}
	}
	for _, tool := range []string{"bash", "read", "factory-tools_digest"} {
		if _, ok := permission[tool]; ok {
			t.Errorf("permission denies %s, which the profile keeps", tool)
		}
	}
	env, err := c.sessionEnv("s")
	if err != nil || !slices.Equal(env, []string{"OPENCODE_DISABLE_PROJECT_CONFIG=1"}) {
		t.Errorf("sessionEnv = %q, %v; want the project config off", env, err)
	}
	c.profiles["s"] = Profile{Step: "s", Tools: Tools{Builtin: []string{"bash"}}, AgentsMD: true}
	if env, err := c.sessionEnv("s"); err != nil || len(env) != 0 {
		t.Errorf("sessionEnv with agents_md = %q, %v; want none", env, err)
	}
}

// skill, task and webfetch are off in every harness session, whatever
// its profile lists.
func TestSessionConfigAlwaysDeniesTheConstants(t *testing.T) {
	sessions := 0
	for _, p := range Profiles() {
		if len(p.Tools.Builtin) == 0 {
			continue
		}
		sessions++
		cfg, err := SessionConfig(p.Step, policy.StepChange{})
		if err != nil {
			t.Fatalf("step %s: %v", p.Step, err)
		}
		permission := cfg["permission"].(map[string]any)
		for _, tool := range []string{"skill", "task", "webfetch"} {
			if permission[tool] != "deny" {
				t.Errorf("step %s: permission %s = %v, want deny", p.Step, tool, permission[tool])
			}
		}
	}
	if sessions != 10 {
		t.Errorf("%d profiles list built-in tools, want the 10 session steps", sessions)
	}
}

// The guide tool comes with the profile's skills: screening, with none, has
// factory-tools_guide denied, coding, with four skills, does not.
func TestSessionConfigDeniesGuideWithoutSkills(t *testing.T) {
	for step, denied := range map[string]bool{"screening": true, "coding": false} {
		cfg, err := SessionConfig(step, policy.StepChange{})
		if err != nil {
			t.Fatalf("step %s: %v", step, err)
		}
		permission := cfg["permission"].(map[string]any)
		got, ok := permission["factory-tools_guide"]
		if denied && got != "deny" {
			t.Errorf("step %s: permission factory-tools_guide = %v, %v; want deny", step, got, ok)
		}
		if !denied {
			if _, ok := permission["factory-tools_guide"]; ok {
				t.Errorf("step %s: factory-tools_guide is denied, want it offered beside its skills", step)
			}
			if !slices.Contains(Offered(step, append(slices.Clone(policy.PaidTools), policy.FreeTools...), policy.StepChange{}), policy.ToolGuide) {
				t.Errorf("step %s: offered lacks guide", step)
			}
		}
	}
	if slices.Contains(Offered("screening", policy.FreeTools, policy.StepChange{}), policy.ToolGuide) {
		t.Error("screening is offered guide")
	}
}

// A project's change reaches the session's permissions. coding-card keeps
// all 9 built-in tools and 11 of the 29 gateway tools, guide open beside its
// skills: 3 + 0 + (29 - 11 - 1) = 20 denies; without outline and uses, 22.
// planner-spec keeps 6 built-in tools and 6 gateway tools and has no
// skills: 3 + 3 + (29 - 6) = 29 denies; with planner/code-reading, guide
// opens: 28.
func TestSessionConfigTakesTheStepChange(t *testing.T) {
	permission := func(step string, change policy.StepChange) map[string]any {
		t.Helper()
		cfg, err := SessionConfig(step, change)
		if err != nil {
			t.Fatalf("step %s: %v", step, err)
		}
		return cfg["permission"].(map[string]any)
	}
	if got := permission("coding-card", policy.StepChange{}); len(got) != 20 || got["outline"] != nil || got["uses"] != nil {
		t.Errorf("coding-card permission = %v, want 20 denies, outline and uses open", got)
	}
	got := permission("coding-card", policy.StepChange{RemoveTools: []string{"outline", "uses"}})
	if len(got) != 22 || got["outline"] != "deny" || got["uses"] != "deny" {
		t.Errorf("coding-card without outline and uses: permission = %v, want 22 denies, outline and uses among them", got)
	}
	if got := permission("planner-spec", policy.StepChange{}); len(got) != 29 || got["factory-tools_guide"] != "deny" {
		t.Errorf("planner-spec permission = %v, want 29 denies, guide among them", got)
	}
	got = permission("planner-spec", policy.StepChange{AddSkills: []string{"planner/code-reading"}})
	if _, denied := got["factory-tools_guide"]; len(got) != 28 || denied {
		t.Errorf("planner-spec with code-reading: permission = %v, want 28 denies, guide open", got)
	}
	if _, err := SessionConfig("planner-spec", policy.StepChange{RemoveTools: []string{"edit"}}); err == nil ||
		err.Error() != "step planner-spec: remove_tools names edit, which the step lacks: name one of bash, glob, grep, outline, read, uses" {
		t.Errorf("SessionConfig with a tool the step lacks = %v, want the refusal", err)
	}
}

// The zero change is every profile as it is: SessionConfig, Offered,
// GuideTool and Skill read only the resolved profile, so each step's
// sessions are as they were without a project file.
func TestTheZeroChangeIsTheProfile(t *testing.T) {
	for _, p := range Profiles() {
		r, ok := ProfileOf(p.Step, policy.StepChange{})
		if !ok || !slices.Equal(r.Tools.Builtin, p.Tools.Builtin) || !slices.Equal(r.Skills, p.Skills) {
			t.Errorf("step %s: the zero change gives builtin %q, skills %q; want the profile's %q, %q", p.Step, r.Tools.Builtin, r.Skills, p.Tools.Builtin, p.Skills)
			continue
		}
		r.Tools.Builtin, r.Skills = p.Tools.Builtin, p.Skills
		if !reflect.DeepEqual(r, p) {
			t.Errorf("step %s: the zero change gives %+v, want the profile %+v", p.Step, r, p)
		}
	}
}

// guide is offered with the changed profile's skills, and only when the
// task's classes allow it.
func TestOfferedTakesTheStepChange(t *testing.T) {
	code := policy.StepChange{AddSkills: []string{"planner/code-reading"}}
	if got := Offered("planner-spec", []string{policy.ToolDigest, policy.ToolGuide, policy.ToolEscalate}, code); !slices.Equal(got, []string{policy.ToolDigest, policy.ToolGuide}) {
		t.Errorf("Offered with code-reading = %q, want [digest guide]", got)
	}
	if got := Offered("planner-spec", []string{policy.ToolDigest, policy.ToolEscalate}, code); !slices.Equal(got, []string{policy.ToolDigest}) {
		t.Errorf("Offered with code-reading, guide not allowed = %q, want [digest]", got)
	}
	if got := Offered("planner-spec", []string{policy.ToolDigest, policy.ToolGuide}, policy.StepChange{}); !slices.Equal(got, []string{policy.ToolDigest}) {
		t.Errorf("Offered without a change = %q, want [digest]", got)
	}
}
