package prompts

import (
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
	cfg, err := c.sessionConfig("s")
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
		cfg, err := SessionConfig(p.Step)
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
		cfg, err := SessionConfig(step)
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
			if !slices.Contains(Offered(step, append(slices.Clone(policy.PaidTools), policy.FreeTools...)), policy.ToolGuide) {
				t.Errorf("step %s: offered lacks guide", step)
			}
		}
	}
	if slices.Contains(Offered("screening", policy.FreeTools), policy.ToolGuide) {
		t.Error("screening is offered guide")
	}
}
