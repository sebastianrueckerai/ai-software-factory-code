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
// harness tools a profile may keep, the 3 tools no step keeps and 27 of
// the 28 gateway tools are denied, 7 + 3 + 27 = 37 keys, and its standing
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
	if len(permission) != 37 {
		t.Errorf("permission holds %d keys, want 37: %v", len(permission), permission)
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

// A project's change reaches the session's permissions. coding-card keeps
// all 9 built-in tools and 11 of the 28 gateway tools: 3 + 0 + (28 - 11) =
// 20 denies; without outline and uses, 22. planner-spec keeps 6 built-in
// tools and 6 gateway tools, manual among them: 3 + 3 + (28 - 6) = 28
// denies; a skill added is a topic of manual and opens no tool: 28.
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
	for _, change := range []policy.StepChange{{}, {AddSkills: []string{"planner/code-reading"}}} {
		if got := permission("planner-spec", change); len(got) != 28 || got["factory-tools_manual"] != nil {
			t.Errorf("planner-spec with %+v: permission = %v, want 28 denies, manual open", change, got)
		}
	}
	if _, err := SessionConfig("planner-spec", policy.StepChange{RemoveTools: []string{"edit"}}); err == nil ||
		err.Error() != "step planner-spec: remove_tools names edit, which the step lacks: name one of outline, uses, bash, glob, grep, read" {
		t.Errorf("SessionConfig with a tool the step lacks = %v, want the refusal", err)
	}
}

// The zero change is every profile as it is: SessionConfig, Offered,
// ManualTool and Skill read only the resolved profile, so each step's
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

// A project's skills add no gateway tool: they are topics of manual, which
// the profile names, so Offered is the allowed tools the profile names.
func TestOfferedTakesTheStepChange(t *testing.T) {
	allowed := []string{policy.ToolDigest, policy.ToolManual, policy.ToolEscalate}
	for _, change := range []policy.StepChange{{}, {AddSkills: []string{"planner/code-reading"}}} {
		if got := Offered("planner-spec", allowed, change); !slices.Equal(got, []string{policy.ToolDigest, policy.ToolManual}) {
			t.Errorf("Offered with %+v = %q, want [digest manual]", change, got)
		}
	}
	if got := Offered("planner-spec", []string{policy.ToolDigest}, policy.StepChange{AddSkills: []string{"planner/code-reading"}}); !slices.Equal(got, []string{policy.ToolDigest}) {
		t.Errorf("Offered with code-reading, manual not allowed = %q, want [digest]", got)
	}
}
