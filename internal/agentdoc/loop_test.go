package agentdoc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const loopPolicyYAML = `# yaml-language-server: $schema=schema/policy.schema.json
version: 1
budget:
  task_default_eur: 5
  plan_eur: 5
  task_max_eur: 15
  day_eur: 100
  month_eur: 600
  session_floor_cheap_eur: 0.30
  session_floor_frontier_eur: 0.60
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
chat:
  monthly_eur: 30
  model: premium
limits:
  sessions: 3
  agent_time: 2h
  check_in: 45m
  supervisor_timeout: 6m
  stronger_after: 3
  steps: 1500
classes:
  coder:
    session: code
    models: [small, big]
    review_model: premium
    supervisor_model: big
    audit_model: big
    checkin_model: big
    vision_model: vision
    tools:
      escalate: {}
      request_info: {}
      delegate: {}
      request_tool: {}
      request_cut: {}
      manual: {}
  analyzer:
    session: report
    models: [small, big]
    supervisor_model: big
    vision_model: vision
    tools:
      escalate: {}
      request_info: {}
      file_screening: {}
      manual: {}
  planner:
    session: plan
    models: [small, big, premium]
    session_model: premium
    supervisor_model: big
    review_model: big
    time: {agent_time: 30m, check_in: 0s}
    tools:
      escalate: {}
      file_spec: {}
      file_criteria: {}
      file_cards: {}
      file_replan: {}
      file_revert: {}
      file_map: {}
      manual: {}
  prover:
    session: report
    models: [small, big]
    session_model: big
    supervisor_model: big
    time: {agent_time: 190m, check_in: 0s}
    tools:
      file_proofs: {}
      escalate: {}
      manual: {}
prices:
  max_output_tokens:
    small: 24576
    big: 24576
    premium: 24576
    vision: 4096
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: auto}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: high, paths: ["k8s/**", "**/go.mod", "**/go.sum", "**/AGENTS.md"]}
  default: normal
  large_lines: 1000
envelope_default:
  monthly_eur: 10
  server_types: [cx23, cx33]
  max_count: 2
  max_lease_hours: 4
  volume_max_gb: 20
`

func loopPolicy() policy.Version { return loopPolicyFrom(nil, loopPolicyYAML) }

func loopPolicyFrom(t *testing.T, yaml string) policy.Version {
	tree, err := factoryd.CheckTree(map[string][]byte{"policy.yaml": []byte(yaml)},
		factoryd.ModelLadder{Start: "factory/" + policy.Small, Stronger: "factory/" + policy.Big}.Aliases())
	if err != nil {
		if t == nil {
			panic(err)
		}
		t.Fatal(err)
	}
	return policy.Version{Commit: "fixture", Tree: tree}
}

func assertLoopModels(t *testing.T, v policy.Version, want map[string]string) {
	t.Helper()
	for id, model := range want {
		_, rec := fakeCapture(t, id, v, "Wed Nov 04 2026")
		b, err := agentdoc.ParseBody(rec.Raw)
		if err != nil {
			t.Fatal(err)
		}
		if b.Model != model {
			t.Errorf("%s: the page names model %q, want %q", id, b.Model, model)
		}
	}
}

// The responder's own turn is a writer's message the fake server never delivers; the pinned
// binary's moment record holds it.
func TestACaptureOfEveryModeTilesItsUserTurn(t *testing.T) {
	v := loopPolicy()
	for _, id := range slices.DeleteFunc(factoryd.AgentDocLoopIDs(), func(id string) bool { return id == "message-responder" }) {
		t.Run(id, func(t *testing.T) {
			spans, rec := fakeCapture(t, id, v, "Wed Nov 04 2026")
			b, err := agentdoc.ParseBody(rec.Raw)
			if err != nil {
				t.Fatal(err)
			}
			var texts []string
			for _, m := range b.Messages {
				if m.Role != "system" {
					texts = append(texts, loopText(m)+m.ToolCallText())
				}
			}
			joined := strings.Join(texts, "\x00")
			var userSpans []agentdoc.Span
			for _, sp := range spans {
				if sp.Place == agentdoc.PlaceUser {
					userSpans = append(userSpans, sp)
				}
			}
			claims, err := agentdoc.Locate(joined, userSpans)
			if err != nil {
				t.Fatalf("locate: %v", err)
			}
			for _, c := range claims {
				if c.Unlabelled && strings.Trim(joined[c.Start:c.End], "\x00") != "" {
					t.Errorf("%d unlabelled bytes: %q", c.End-c.Start, joined[c.Start:c.End])
				}
			}
		})
	}
}

func loopText(m agentdoc.Message) string {
	if m.Parts == nil {
		return m.Content
	}
	var sb strings.Builder
	for _, p := range m.Parts {
		sb.WriteString(p.Text)
	}
	return sb.String()
}

func userTurn(t *testing.T, id string) string {
	t.Helper()
	_, rec := fakeCapture(t, id, loopPolicy(), "Wed Nov 04 2026")
	b, err := agentdoc.ParseBody(rec.Raw)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range b.Messages {
		if m.Role == "user" {
			texts = append(texts, loopText(m))
		}
	}
	return strings.Join(texts, "\n")
}

func TestACodingSessionNamesItsAttemptAndAReportSessionDoesNot(t *testing.T) {
	if got := userTurn(t, "coding"); !strings.Contains(got, "; session 2 of the 3 ") {
		t.Errorf("the coding facts name no attempt: %q", got)
	}
	if got := userTurn(t, "screening"); strings.Contains(got, "session 2") {
		t.Errorf("the screening facts name an attempt: %q", got)
	}
}

func TestACaptureIsTheSameBytesOnAnotherDay(t *testing.T) {
	v := loopPolicy()
	spansA, recA := fakeCapture(t, "coding", v, "Wed Nov 04 2026")
	spansB, recB := fakeCapture(t, "coding", v, "Thu Nov 12 2026")
	if !bytes.Equal(recA.Raw, recB.Raw) {
		t.Fatalf("the recorded bodies differ:\n%s\n%s", recA.Raw, recB.Raw)
	}
	if !reflect.DeepEqual(spansA, spansB) {
		t.Fatal("the spans differ between two captures")
	}
	for _, leak := range []string{"agentdoc-loop-", "Nov 04", "Nov 12"} {
		if bytes.Contains(recA.Raw, []byte(leak)) {
			t.Errorf("the body still carries %q", leak)
		}
	}
	if !bytes.Contains(recA.Raw, []byte("Working directory: /workspace\\n")) || !bytes.Contains(recA.Raw, []byte("Today's date: the day of the run\\n")) {
		t.Errorf("the masks are missing from %s", recA.Raw)
	}
}

func TestTheModelThePolicyGivesIsOnThePage(t *testing.T) {
	yaml := strings.Replace(loopPolicyYAML, "session_model: premium", "session_model: small", 1)
	if yaml == loopPolicyYAML {
		t.Fatal("the fixture policy has no premium session_model to replace")
	}
	assertLoopModels(t, loopPolicyFrom(t, yaml), map[string]string{
		"planner": "small", "repo-map": "small", "prover": "big", "screening": "small", "coding": "small", "message-responder": "small"})
}

func TestABakeTakesItsPackagesFromTheBakedHome(t *testing.T) {
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bake, root := t.TempDir(), t.TempDir()
	write(filepath.Join(bake, "node_modules", "@opencode-ai", "plugin", "package.json"), "pkg")
	write(filepath.Join(bake, "package.json"), "manifest")
	write(filepath.Join(bake, "plugins", "old.ts"), "old")
	write(filepath.Join(bake, "tool-text", "old.md"), "old")
	write(filepath.Join(root, "opencode-plugin", "plugins", "new.ts"), "new")
	write(filepath.Join(root, "internal", "prompts", "tools", "edit.md"), "edit")
	t.Setenv("OPENCODE_BAKE", bake)
	dir := filepath.Join(t.TempDir(), "opencode")
	if err := factoryd.AgentDocBake(root, dir); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"node_modules/@opencode-ai/plugin/package.json", "package.json", "plugins/new.ts", "tool-text/edit.md"}
	if !slices.Equal(got, want) {
		t.Errorf("bake = %v, want %v", got, want)
	}
}

// Drives every mode's capture against the pinned opencode binary with a scripted model
// and the gateway's real tool list. The chosen request tiles with no unlabelled byte, the
// mode's gateway tool is on the wire, and every built-in tool carries its prompts text.
func TestEveryModeRecordedOnThePinnedBinaryTilesAndOffersItsTool(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	v := loopPolicy()
	for _, id := range factoryd.AgentDocLoopIDs() {
		t.Run(id, func(t *testing.T) {
			spans, rec, err := factoryd.AgentDocLoop(context.Background(), id, bin, repoBake(t), v)
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			b, err := agentdoc.ParseBody(rec.Raw)
			if err != nil {
				t.Fatal(err)
			}
			if unknown := agentdoc.UnknownNames(b, spans); len(unknown) > 0 {
				t.Errorf("%s: the prompt names %q, which no tool, field or value of its request is", id, unknown)
			}
			textOf := func(m agentdoc.Message) string {
				if m.Parts == nil {
					return m.Content + m.ToolCallText()
				}
				var sb strings.Builder
				for _, p := range m.Parts {
					sb.WriteString(p.Text)
				}
				return sb.String() + m.ToolCallText()
			}
			var userText string
			for _, place := range []string{agentdoc.PlaceSystem, agentdoc.PlaceUser} {
				var texts []string
				for _, m := range b.Messages {
					if (place == agentdoc.PlaceSystem) != (m.Role == "system") {
						continue
					}
					texts = append(texts, textOf(m))
				}
				if len(texts) == 0 {
					continue
				}
				joined := strings.Join(texts, "\x00")
				if place == agentdoc.PlaceUser {
					userText = joined
				}
				if place == agentdoc.PlaceSystem {
					// the baked plugin folds the harness's two model sentences
					// into the one naming the exact model the gateway serves
					if !strings.Contains(joined, "You are powered by fake/") {
						t.Errorf("%s: the system prompt holds no model line naming the gateway's model", id)
					}
					if strings.Contains(joined, "The exact model ID") {
						t.Errorf("%s: the system prompt still names the exact model ID", id)
					}
				}
				var placeSpans []agentdoc.Span
				for _, sp := range spans {
					if sp.Place == place {
						placeSpans = append(placeSpans, sp)
					}
				}
				claims, err := agentdoc.Locate(joined, placeSpans)
				if err != nil {
					t.Fatalf("%s place: %v", place, err)
				}
				for _, c := range claims {
					// the \x00 between messages is the join's own byte, not a
					// wire one: the renderer skips it the same way
					if strings.Trim(joined[c.Start:c.End], "\x00") == "" {
						continue
					}
					if c.Unlabelled {
						t.Errorf("%s place: %d unlabelled bytes: %q", place, c.End-c.Start, joined[c.Start:c.End])
					}
				}
			}
			var names []string
			for _, tl := range b.Tools {
				names = append(names, tl.Name)
			}
			want := "factory-tools_escalate"
			switch id {
			case "repo-map":
				want = "factory-tools_file_map"
			case "planner":
				want = "factory-tools_file_replan"
			case "prover":
				want = "factory-tools_file_proofs"
			case "screening":
				want = "factory-tools_file_screening"
			}
			if !slices.Contains(names, want) {
				t.Errorf("%s: the wire offers no %s: %v", id, want, names)
			}
			if slices.Contains([]string{"coding", "planner", "repo-map"}, id) && !slices.Contains(names, "outline") {
				t.Errorf("%s: the wire offers no outline: %v", id, names)
			}
			for _, tl := range b.Tools {
				if strings.HasPrefix(tl.Name, "factory-tools_") {
					continue
				}
				text, err := os.ReadFile(filepath.Join("..", "prompts", "tools", tl.Name+".md"))
				if err != nil {
					t.Errorf("%s: built-in %s has no text of ours: %v", id, tl.Name, err)
					continue
				}
				var tool struct {
					Function struct {
						Description string
						Parameters  struct{ Required []string }
					} `json:"function"`
				}
				if err := json.Unmarshal(tl.Raw, &tool); err != nil || tool.Function.Description != strings.TrimSpace(string(text)) {
					t.Errorf("%s: built-in %s's description = %q, want internal/prompts/tools/%s.md", id, tl.Name, tool.Function.Description, tl.Name)
				}
				if first, ok := map[string]string{"outline": "path", "uses": "symbol"}[tl.Name]; ok && !slices.Equal(tool.Function.Parameters.Required, []string{first}) {
					t.Errorf("%s: %s requires %q, want %s alone", id, tl.Name, tool.Function.Parameters.Required, first)
				}
			}
			if id == "message-responder" && !strings.Contains(userText, "A message from fixture-writer, a writer of this project") {
				t.Error("the responder's captured call holds no writer's message")
			}
		})
	}
}

// clipRun quotes a message's last bytes for a failure line.
