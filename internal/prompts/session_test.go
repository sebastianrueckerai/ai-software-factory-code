package prompts

import (
	"reflect"
	"slices"
	"strings"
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

// A harness session is offered only what its profile names. The harness tools a profile
// does not keep, the tools no step keeps and the gateway tools it does not name are denied, and its standing text replaces the harness preamble.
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

// A project's change to a harness step reaches the session's permissions: a
// removed tool is denied and an added skill opens no tool. A change the step
// cannot take is refused, naming what is wrong.
func TestAStepChangeReachesThePermissionsOrIsRefused(t *testing.T) {
	permission := func(step string, change policy.StepChange) map[string]any {
		t.Helper()
		cfg, err := SessionConfig(step, change)
		if err != nil {
			t.Fatalf("step %s: %v", step, err)
		}
		return cfg["permission"].(map[string]any)
	}
	if got := permission("coding-card", policy.StepChange{}); got["outline"] != nil || got["uses"] != nil {
		t.Errorf("coding-card permission = %v, want outline and uses open", got)
	}
	if got := permission("coding-card", policy.StepChange{RemoveTools: []string{"outline", "uses"}}); got["outline"] != "deny" || got["uses"] != "deny" {
		t.Errorf("coding-card without outline and uses: permission = %v, want both denied", got)
	}
	base := permission("planner-spec", policy.StepChange{})
	if got := permission("planner-spec", policy.StepChange{AddSkills: []string{"planner/code-reading"}}); !reflect.DeepEqual(got, base) {
		t.Errorf("a skill opened or closed a tool: %v, want %v", got, base)
	}
	for name, tc := range map[string]struct {
		step   string
		change policy.StepChange
		want   string
	}{
		"no harness":     {"project-agent", policy.StepChange{AddSkills: []string{"project-agent/escalate"}}, "is no harness session"},
		"foreign tool":   {"planner-spec", policy.StepChange{RemoveTools: []string{"edit"}}, "remove_tools names edit"},
		"no tool left":   {"planner-spec", policy.StepChange{RemoveTools: []string{"glob", "grep", "outline", "read", "uses"}}, "takes every built-in tool"},
		"no file":        {"coding-card", policy.StepChange{AddSkills: []string{"coding/nope"}}, "has no file skills/coding/nope.md"},
		"same base name": {"coding-card", policy.StepChange{AddSkills: []string{"coding/code-reading", "planner/code-reading"}}, "share the base name code-reading"},
	} {
		if _, err := SessionConfig(tc.step, tc.change); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: SessionConfig = %v, want %q", name, err, tc.want)
		}
	}
}
