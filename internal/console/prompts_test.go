package console

import (
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// directSteps are the steps that call a model with a system text.
var directSteps = []string{
	"checkin-gate", "checkin-session", "checkin-dead", "case-checkin", "card-editor",
	"model-review", "model-review-part", "security-audit", "security-audit-part",
	"gate-supervisor", "delta-planner", "holdout-proposer", "judgement", "answer-screener", "plan-namer",
	"follow-liveness", "project-agent", "title", "compact", "research",
}

// Every direct step has a profile, a renderer and a fixture it builds on.
func TestProfileForEveryDirectStep(t *testing.T) {
	profiles := map[string]bool{}
	for _, p := range prompts.Profiles() {
		profiles[p.Step] = true
	}
	fixtures := map[string]any{}
	for _, r := range prompts.Registered() {
		fixtures[r.Step] = r.Fixture
	}
	for _, step := range directSteps {
		fixture, ok := fixtures[step]
		switch {
		case !profiles[step]:
			t.Errorf("step %s has no profile", step)
		case !ok || fixture == nil:
			t.Errorf("step %s has no fixture: register it with prompts.RegisterStep", step)
		default:
			if _, err := prompts.Build(step, fixture); err != nil {
				t.Errorf("step %s: %v", step, err)
			}
		}
	}
}

// Every step's fixture prompt stays within its profile's budget.
func TestBudgets(t *testing.T) {
	for step, words := range fixtureWords(t) {
		if budget := budgetOf(t, step); words > budget {
			t.Errorf("step %s: its fixture prompt holds %d words, over its budget of %d", step, words, budget)
		}
	}
}

// fixtureWords are the words of each registered step's fixture prompt.
func fixtureWords(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, r := range prompts.Registered() {
		p, err := prompts.Build(r.Step, r.Fixture)
		if err != nil {
			t.Fatalf("step %s: %v", r.Step, err)
		}
		out[r.Step] = p.Parts().Total()
	}
	return out
}

func budgetOf(t *testing.T, step string) int {
	t.Helper()
	for _, p := range prompts.Profiles() {
		if p.Step == step {
			return p.BudgetWords
		}
	}
	t.Fatalf("step %s has no profile", step)
	return 0
}

// sessionProfiles are the profiles of the seven session steps, by step.
func sessionProfiles(t *testing.T) map[string]prompts.Profile {
	t.Helper()
	out := map[string]prompts.Profile{}
	for _, p := range prompts.Profiles() {
		if len(p.Tools.Builtin) > 0 {
			out[p.Step] = p
		}
	}
	if want := []string{"coding", "coding-card", "planner-cards", "planner-criteria", "planner-replan", "planner-revert", "planner-spec", "prover", "repo-map", "screening"}; !slices.Equal(slices.Sorted(maps.Keys(out)), want) {
		t.Fatalf("the session steps are %q, want %q", slices.Sorted(maps.Keys(out)), want)
	}
	return out
}

// Each session step keeps the harness tools its job uses. The coder has all nine, the prover no
// todo list, check or code map, the planner and the exploration step the code tools without a
// shell, and screening three.
func TestSessionToolSets(t *testing.T) {
	planner := []string{"glob", "grep", "outline", "read", "uses"}
	want := map[string][]string{
		"coding":       {"bash", "check", "edit", "glob", "grep", "outline", "read", "todowrite", "uses"},
		"coding-card":  {"bash", "check", "edit", "glob", "grep", "outline", "read", "todowrite", "uses"},
		"prover":       {"bash", "edit", "glob", "grep", "read"},
		"planner-spec": planner, "planner-criteria": planner, "planner-cards": planner, "planner-replan": planner, "planner-revert": planner,
		"repo-map":  planner,
		"screening": {"glob", "grep", "read"},
	}
	for step, p := range sessionProfiles(t) {
		if got := slices.Sorted(slices.Values(p.Tools.Builtin)); !slices.Equal(got, want[step]) {
			t.Errorf("step %s: tools.builtin = %q, want %q", step, got, want[step])
		}
	}
}

// The steps that only read cannot write: screening, the planner and the
// map step have no edit, and screening and the map step, which read text
// an outsider wrote, no shell.
func TestReadOnlyStepsCannotWrite(t *testing.T) {
	profiles := sessionProfiles(t)
	for _, step := range []string{"screening", "planner-spec", "planner-criteria", "planner-cards", "planner-replan", "planner-revert", "repo-map"} {
		if slices.Contains(profiles[step].Tools.Builtin, "edit") {
			t.Errorf("step %s keeps edit", step)
		}
	}
	for _, step := range []string{"screening", "repo-map"} {
		if slices.Contains(profiles[step].Tools.Builtin, "bash") {
			t.Errorf("step %s keeps bash", step)
		}
	}
}

// stepClasses are the policy classes each session step runs as: the
// exploration step runs on a plan card and on a direct card filed from an
// issue.
var stepClasses = map[string][]string{
	"coding": {"coder"}, "coding-card": {"coder"}, "prover": {policy.ClassProver},
	"planner-spec": {"planner"}, "planner-criteria": {"planner"}, "planner-cards": {"planner"}, "planner-replan": {"planner"}, "planner-revert": {"planner"},
	"repo-map": {"planner", "coder"}, "screening": {"analyzer"},
}

// shippedClassTools are the gateway tools of the session classes in the
// infra repository's factory/policy.yaml.
var shippedClassTools = map[string][]string{
	"coder": {"analyze_image", "cloud_prices", "commission_server", "delegate", "deployment_health", "digest", "escalate", "fal_run", "file_map", "file_repro", "list_resources",
		"manual", "release_resource", "remember", "replicate_predict", "request_close", "request_cut", "request_info", "request_tool", "resource_request_status", "ssh_certificate",
		"web_scrape", "web_search"},
	"analyzer":         {"analyze_image", "deployment_health", "digest", "escalate", "file_screening", "manual", "request_info", "web_scrape", "web_search"},
	"planner":          {"analyze_image", "digest", "escalate", "file_cards", "file_criteria", "file_map", "file_replan", "file_revert", "file_spec", "manual", "remember", "web_scrape", "web_search"},
	policy.ClassProver: {"file_proofs", "manual"},
}

// shippedDocument is a policy whose session classes list the shipped tools.
func shippedDocument() policy.Document {
	d := policy.Document{Classes: map[string]policy.Class{}}
	for class, tools := range shippedClassTools {
		caps := map[string]policy.ToolCap{}
		for _, tool := range tools {
			caps[tool] = policy.ToolCap{}
		}
		d.Classes[class] = policy.Class{Tools: caps}
	}
	return d
}

// The copy above holds the infra repository's lists: with INFRA_FACTORY_DIR
// set to its factory/ directory, each session class lists no tool the copy
// lacks. The copy may hold a tool infra does not list yet, since a new tool
// lands in the code first and in infra after the code's roll, when the
// running factoryd knows it.
func TestShippedClassToolsAreTheCopy(t *testing.T) {
	dir := os.Getenv("INFRA_FACTORY_DIR")
	if dir == "" {
		t.Skip("INFRA_FACTORY_DIR unset")
	}
	files, err := policy.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	for class, copied := range shippedClassTools {
		for _, tool := range slices.Sorted(maps.Keys(tree.Document.Classes[class].Tools)) {
			if !slices.Contains(copied, tool) {
				t.Errorf("class %s: the infra repository lists %q, which the copy %q lacks", class, tool, copied)
			}
		}
	}
}

// Each session step is offered the gateway tools its job uses: the coder
// fourteen, a planner step seven with remember, the revert step six, the
// prover two, the exploration step three, and screening a look at an
// image, its filing and the manual.
func TestSessionGatewaySets(t *testing.T) {
	coder := []string{"analyze_image", "delegate", "deployment_health", "digest", "escalate", "file_repro", "manual", "remember", "request_close", "request_cut", "request_info", "request_tool", "web_scrape", "web_search"}
	want := map[string][]string{
		"coding": coder, "coding-card": coder,
		"planner-spec":     {"analyze_image", "digest", "file_spec", "manual", "remember", "web_scrape", "web_search"},
		"planner-criteria": {"analyze_image", "digest", "file_criteria", "manual", "remember", "web_scrape", "web_search"},
		"planner-cards":    {"analyze_image", "digest", "file_cards", "manual", "remember", "web_scrape", "web_search"},
		"planner-replan":   {"analyze_image", "digest", "file_replan", "manual", "remember", "web_scrape", "web_search"},
		"planner-revert":   {"analyze_image", "digest", "file_revert", "manual", "web_scrape", "web_search"},
		"prover":           {"file_proofs", "manual"},
		"repo-map":         {"digest", "file_map", "manual"},
		"screening":        {"analyze_image", "file_screening", "manual"},
	}
	for step, p := range sessionProfiles(t) {
		if got := slices.Sorted(slices.Values(p.Tools.Gateway)); !slices.Equal(got, want[step]) {
			t.Errorf("step %s: tools.gateway = %q, want %q", step, got, want[step])
		}
	}
}

// The harness offers what the brief names: the gateway tools a session's
// config leaves undenied, within its shipped class, are Offered's list.
func TestOfferedMatchesTheHarness(t *testing.T) {
	d := shippedDocument()
	for step := range sessionProfiles(t) {
		cfg, err := prompts.SessionConfig(step, policy.StepChange{})
		if err != nil {
			t.Fatalf("step %s: %v", step, err)
		}
		permission := cfg["permission"].(map[string]any)
		for _, class := range stepClasses[step] {
			allowed := d.Tools([]string{class}, false)
			var undenied []string
			for _, tool := range allowed {
				if permission["factory-tools_"+tool] != "deny" {
					undenied = append(undenied, tool)
				}
			}
			if got := prompts.Offered(step, allowed, policy.StepChange{}); !slices.Equal(got, undenied) || len(got) == 0 {
				t.Errorf("step %s as %s: Offered = %q, the harness leaves %q", step, class, got, undenied)
			}
		}
	}
}

// noPromptCalls are the model calls that send no text of ours: the
// function that makes the call, which call, and why.
var noPromptCalls = func() []struct{ Call, What, Why string } {
	const consoleTool = "a tool result for the project agent, which the console shows inside the tool block of the chat"
	const sessionTool = "a tool result for the session that called the tool, which a human sees only inside that call's tool block"
	calls := []struct{ Call, What, Why string }{
		{"console.(*turn).lookImage", "the look at an image the human attached", consoleTool},
		{"console.(*turn).summarizeAttachment", "the digest of an attachment", consoleTool},
		{"console.(*turn).withDigest", "the digest of a read", consoleTool},
		{"factoryd.(*digest).DigestHandler", "the digest tool's summary", sessionTool},
		{"factoryd.(*upkeep).ImageLookHandler", "the analyze_image tool's look", sessionTool},
		{"factoryd.(*upkeep).describeImage", "the look at an image of the card's issue",
			"a look as the analyze_image tool's, one sentence of ask beside the image, whose answer the session's brief quotes as information"},
		{"gateway.(*Server).digest", "the digest tool's call", sessionTool},
		{"gateway.(*Server).analyzeImage", "the analyze_image tool's call", sessionTool},
		{"gateway.(*Server).replicate", "the replicate_predict tool's run of a hosted model", sessionTool},
		{"gateway.(*Server).fal", "the fal_run tool's run of a hosted model", sessionTool},
	}
	for _, capture := range []string{"factoryd.agentDocAudit", "factoryd.agentDocDelta",
		"factoryd.agentDocGateSupervisor", "factoryd.agentDocJudgement", "factoryd.agentDocReview",
		"console.AgentDocConsoleMoment"} {
		calls = append(calls, struct{ Call, What, Why string }{capture, "the agent map's capture",
			"a capture of a step against a fake gateway, whose answer no one reads"})
	}
	return calls
}()

// Every model call is a step's, whose prompt its profile builds, or one
// that sends no text of ours; no list names a function the walk does not
// reach.
func TestStepsHoldEveryModelCall(t *testing.T) {
	sites, err := agentdoc.ModelCalls("../..")
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, r := range prompts.Registered() {
		for _, c := range r.Calls {
			held[c] = true
			if _, ok := sites[c]; !ok {
				t.Errorf("step %s names %s, which makes no model call", r.Step, c)
			}
		}
	}
	for _, a := range noPromptCalls {
		held[a.Call] = true
		if _, ok := sites[a.Call]; !ok {
			t.Errorf("noPromptCalls holds %s for %s, which makes no model call (its reason: %s)", a.Call, a.What, a.Why)
		}
	}
	for _, c := range slices.Sorted(maps.Keys(sites)) {
		if !held[c] {
			t.Errorf("%s makes a model call at %s: register its step with prompts.RegisterStep and write its profile, add it to noPromptCalls with why it sends no text of ours, "+
				"or to agentdoc's carriers when it hands its caller's prompt on", c, sites[c].Pos)
		}
	}
}

// Every profile is a registered step and every registered step has a
// profile.
func TestEveryProfileHasAStep(t *testing.T) {
	registered := map[string]bool{}
	for _, r := range prompts.Registered() {
		registered[r.Step] = true
	}
	profiles := map[string]bool{}
	for _, p := range prompts.Profiles() {
		profiles[p.Step] = true
		if !registered[p.Step] {
			t.Errorf("profile %s has no registered step: call prompts.RegisterStep beside its call", p.Step)
		}
	}
	for step := range registered {
		if !profiles[step] {
			t.Errorf("step %s has no profile: write internal/prompts/profiles/%s.yaml", step, step)
		}
	}
}
