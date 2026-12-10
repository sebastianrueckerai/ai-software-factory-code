package agentdoc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
  supervisor_calls: 6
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

func TestTheLoopRunsTheSixModes(t *testing.T) {
	if got, want := factoryd.AgentDocLoopIDs(), []string{"coding", "screening", "repo-map", "planner", "prover", "message-responder"}; !slices.Equal(got, want) {
		t.Fatalf("factoryd.AgentDocLoopIDs() = %q, want %q", got, want)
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

func TestTheCodingPageShowsThePlatformsLineAfterASessionItEnded(t *testing.T) {
	want := "Your previous session did not fail on its own. The node's memory guard killed its pod on sf-2 at 14:02 UTC. " +
		"Work after the last push, commit abc1234, is lost. That session does not count against the card."
	spans, rec := fakeCapture(t, "coding", loopPolicy(), "Wed Nov 04 2026")
	if !slices.ContainsFunc(spans, func(s agentdoc.Span) bool { return s.Symbol == "GateLines" && s.Text == want }) {
		t.Fatal("no span of GateLines claims the platform's line")
	}
	if !bytes.Contains(rec.Raw, []byte(want)) {
		t.Fatal("the coding request does not hold the platform's line")
	}
	if _, rec := fakeCapture(t, "screening", loopPolicy(), "Wed Nov 04 2026"); bytes.Contains(rec.Raw, []byte("Your previous session did not fail on its own")) {
		t.Fatal("the screening request holds a finding")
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

func TestAgentsFileReachesTheRequestOfAStepWhoseProfileLoadsIt(t *testing.T) {
	for id, want := range map[string]bool{"coding": true, "screening": false} {
		_, rec := fakeCapture(t, id, loopPolicy(), "Wed Nov 04 2026")
		if got := bytes.Contains(rec.Raw, []byte("Rules of this repository")); got != want {
			t.Errorf("%s: the request holds the AGENTS.md text = %v, want %v", id, got, want)
		}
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

func TestWithoutASessionModelTheRunnersBaseModelShows(t *testing.T) {
	yaml := regexp.MustCompile(`(?m)^    session_model: .*\n`).ReplaceAllString(loopPolicyYAML, "")
	if strings.Contains(yaml, "session_model") {
		t.Fatal("a session_model line is left in the fixture policy")
	}
	assertLoopModels(t, loopPolicyFrom(t, yaml), map[string]string{
		"planner": "big", "repo-map": "small", "prover": "small", "screening": "small", "coding": "small", "message-responder": "small"})
}

func TestACodeSessionIgnoresTheClassesSessionModel(t *testing.T) {
	v := loopPolicy()
	coder := v.Document.Classes["coder"]
	coder.SessionModel = policy.Big
	classes := maps.Clone(v.Document.Classes)
	classes["coder"] = coder
	v.Document.Classes = classes
	assertLoopModels(t, v, map[string]string{"coding": "small", "message-responder": "small"})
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

func TestAPluginReplacesABuiltinText(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	bake := repoBake(t)
	if err := os.Remove(filepath.Join(bake, "tool-text", "edit.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bake, "tool-text", "bash.md"), []byte("Run one shell command.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, rec, err := factoryd.AgentDocLoop(context.Background(), "coding", bin, bake, loopPolicy())
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	var body struct {
		Tools []struct {
			Function struct{ Name, Description string } `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(rec.Raw, &body); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, tl := range body.Tools {
		got[tl.Function.Name] = tl.Function.Description
	}
	if got["bash"] != "Run one shell command." {
		t.Errorf("bash's description = %q, want the text of tool-text/bash.md", got["bash"])
	}
	if want := "Performs exact string replacements in files."; !strings.HasPrefix(got["edit"], want) {
		t.Errorf("edit's description = %q, want opencode's own, which opens %q", got["edit"], want)
	}
	if _, ok := got["outline"]; !ok {
		t.Errorf("the wire offers no outline: %v", slices.Collect(maps.Keys(got)))
	}
	b, err := agentdoc.ParseBody(rec.Raw)
	if err != nil {
		t.Fatal(err)
	}
	var system strings.Builder
	for _, m := range b.Messages {
		if m.Role == "system" {
			system.WriteString(loopText(m))
		}
	}
	if !strings.Contains(system.String(), "You are powered by fake/") || strings.Contains(system.String(), "The exact model ID") {
		t.Errorf("the system prompt holds no single model line naming the gateway's model:\n%s", system.String())
	}
}

// Drives the coding after-checkin moment against the pinned opencode binary on the real
// code card. The recorded request ends with the check-in's guidance, every byte of both
// places is claimed, and two runs record the same bytes.
func TestTheCodingAfterCheckinMomentRecordsTheGuidance(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	card, err := factoryd.LoadContextFixture(filepath.Join("..", "..", "cmd", "agentdoc", "testdata", "cards", "code-card.json"))
	if err != nil {
		t.Fatal(err)
	}
	if card.CheckIn == nil || card.CheckIn.Guidance == "" {
		t.Fatal("the code card's check-in holds no guidance")
	}
	v := loopPolicy()
	run := func(t *testing.T) ([]agentdoc.Span, agentdoc.Recorded) {
		t.Helper()
		spans, rec, err := factoryd.AgentDocLoopMoment(context.Background(), "coding", "after-checkin", "guidance", bin, repoBake(t), v, card)
		if err != nil {
			t.Fatalf("capture: %v", err)
		}
		return spans, rec
	}
	spans, rec := run(t)
	b, err := agentdoc.ParseBody(rec.Raw)
	if err != nil {
		t.Fatal(err)
	}
	var lastUser string
	for _, m := range b.Messages {
		if m.Role == "user" {
			lastUser = loopText(m)
		}
	}
	if !strings.HasSuffix(lastUser, card.CheckIn.Guidance) {
		t.Errorf("the recorded call's last user message ends with %q, want the card's guidance", clipRun(lastUser))
	}
	for _, place := range []string{agentdoc.PlaceSystem, agentdoc.PlaceUser} {
		var texts []string
		for _, m := range b.Messages {
			if (place == agentdoc.PlaceSystem) == (m.Role == "system") {
				texts = append(texts, loopText(m)+m.ToolCallText())
			}
		}
		if len(texts) == 0 {
			continue
		}
		joined := strings.Join(texts, "\x00")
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
			if c.Unlabelled && strings.Trim(joined[c.Start:c.End], "\x00") != "" {
				t.Errorf("%s place: %d unlabelled bytes: %q", place, c.End-c.Start, joined[c.Start:c.End])
			}
		}
	}
	_, second := run(t)
	if string(second.Raw) != string(rec.Raw) {
		t.Error("two runs of one commit record different bytes")
	}
}

// clipRun quotes a message's last bytes for a failure line.
func clipRun(s string) string {
	if len(s) > 96 {
		return "…" + s[len(s)-96:]
	}
	return s
}

// TestAgentDocLoopMomentsRecord drives every other loop moment against the
// pinned binary on its card: the recorded request tiles with no
// unlabelled byte and holds the part the moment is named for.
func TestEveryOtherLoopMomentRecordsItsCard(t *testing.T) {
	bin := os.Getenv("OPENCODE_RECORD_BIN")
	if bin == "" {
		t.Skip("OPENCODE_RECORD_BIN not set")
	}
	v := loopPolicy()
	for _, tc := range []struct{ id, moment, push, card string }{
		{"coding", "start", "", "code-card"},
		{"message-responder", "turn", "writer", "code-card"},
		{"planner", "spec", "", "plan-issue"},
		{"screening", "issue", "", "outsider-issue"},
	} {
		t.Run(tc.id+"/"+tc.moment, func(t *testing.T) {
			card, err := factoryd.LoadContextFixture(filepath.Join("..", "..", "cmd", "agentdoc", "testdata", "cards", tc.card+".json"))
			if err != nil {
				t.Fatal(err)
			}
			spans, rec, err := factoryd.AgentDocLoopMoment(context.Background(), tc.id, tc.moment, tc.push, bin, repoBake(t), v, card)
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			b, err := agentdoc.ParseBody(rec.Raw)
			if err != nil {
				t.Fatal(err)
			}
			var user strings.Builder
			for _, place := range []string{agentdoc.PlaceSystem, agentdoc.PlaceUser} {
				var texts []string
				for _, m := range b.Messages {
					if (place == agentdoc.PlaceSystem) == (m.Role == "system") {
						texts = append(texts, loopText(m)+m.ToolCallText())
					}
				}
				if len(texts) == 0 {
					continue
				}
				joined := strings.Join(texts, "\x00")
				if place == agentdoc.PlaceUser {
					user.WriteString(joined)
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
					if c.Unlabelled && strings.Trim(joined[c.Start:c.End], "\x00") != "" {
						t.Errorf("%s place: %d unlabelled bytes: %q", place, c.End-c.Start, joined[c.Start:c.End])
					}
				}
			}
			switch tc.moment {
			case "start":
				if !strings.Contains(user.String(), card.Brief.Text.Title) {
					t.Error("the coding start request holds no byte of the card's brief")
				}
			case "turn":
				if !strings.Contains(user.String(), "A message from fixture-writer, a writer of this project") {
					t.Error("the turn request holds no writer's message")
				}
			case "spec":
				if !strings.Contains(user.String(), "Repository map of the card's directories") {
					t.Error("the spec request holds no repository map")
				}
			case "issue":
				if !strings.Contains(user.String(), "an outside account without write access") {
					t.Error("the issue request holds no outside standing")
				}
			}
		})
	}
}

func TestACaptureRefusesAWorkingTreeWhoseAgentsFileDisagreesWithTheProfile(t *testing.T) {
	for _, tc := range []struct{ id, agents, want string }{
		{"coding", "drop", "the system prompt holds no AGENTS.md"},
		{"screening", "force", "which the step's profile does not load"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			t.Setenv("FAKE_SERVE_AGENTS", tc.agents)
			err := captureError(t, tc.id)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("capture error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAHarnessLeadBeforeTheStandingTextIsItsOwnSpan(t *testing.T) {
	t.Setenv("FAKE_SERVE_LEAD", "You are powered by fake/model.\n")
	spans, _ := fakeCapture(t, "coding", loopPolicy(), "Wed Nov 04 2026")
	if !slices.ContainsFunc(spans, func(s agentdoc.Span) bool {
		return s.Name == "the harness's lead" && s.Text == "You are powered by fake/model.\n" && s.Kind == agentdoc.KindHarness
	}) {
		t.Fatal("no span claims the harness's lead")
	}
}
