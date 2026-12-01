package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// flowVersion is the spec process the live tree names, as a fixture: the
// nine stages of factory/processes/spec.yaml, enabled, with their
// on_findings rules. The derivation's topology test needs no live tree.
func flowVersion(t *testing.T) policy.Version {
	t.Helper()
	stage := func(name string, on string) policy.Stage {
		return policy.Stage{Name: name, Enabled: true, OnFindings: on}
	}
	return policy.Version{Commit: "fixture", Tree: policy.Tree{
		Document: policy.Document{Version: 1},
		Processes: map[string]policy.Process{
			"spec": {Stages: []policy.Stage{
				stage(policy.StageScreening, "human"),
				stage(policy.StagePolicy, "fail"),
				stage(policy.StageMigration, "human"),
				stage(policy.StageReproduction, "agent"),
				stage(policy.StageChecks, "agent"),
				stage(policy.StageReview, "agent"),
				stage(policy.StageAudit, "human"),
				stage(policy.StageApproval, "human"),
				stage(policy.StageMerge, "human"),
			}},
		},
	}}
}

func TestFlowDerivesTheSpecProcess(t *testing.T) {
	v := flowVersion(t)
	block, err := flowBlock(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"flowchart TD",
		"stage_screening",
		"stage_policy",
		"stage_migration",
		"stage_reproduction",
		"stage_checks",
		"stage_review",
		"stage_audit",
		"stage_approval",
		"stage_merge",
		"the check tool runs the repository's own checks on the card's head",
		"gate_checkin",
		"gate_criteria",
		"subgraph board_needs_you[\"Needs you\"]",
		"state_running",
		"state_waiting_deps",
		"state_merged",
		"the findings open a card in Needs you",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the flow misses %q", want)
		}
	}
	var chain []string
	for _, line := range strings.Split(block, "\n") {
		if strings.HasPrefix(line, "    next_") {
			chain = append(chain, strings.TrimSpace(line))
		}
	}
	want := []string{
		"next_screening --> stage_policy",
		"next_policy --> stage_migration",
		"next_migration --> stage_reproduction",
		"next_reproduction --> stage_checks",
		"next_checks --> stage_review",
		"next_review --> stage_audit",
		"next_audit --> stage_approval",
		"next_approval --> stage_merge",
	}
	if !slices.Equal(chain, want) {
		t.Errorf("the chain = %q, want the process file's order %q", chain, want)
	}
	var rows []string
	for _, line := range strings.Split(flowLinks(enabledStages(v.Processes["spec"])), "\n")[2:] {
		if cells := strings.Split(line, " | "); len(cells) == 3 {
			rows = append(rows, strings.TrimPrefix(cells[0], "| ")+" "+strings.TrimSuffix(cells[2], " |"))
		}
	}
	if order := []string{
		"screening [screening](agents/screening.md)",
		"policy —",
		"migration —",
		"reproduction —",
		"checks —",
		"review [model-review](agents/model-review.md)",
		"audit [security-audit](agents/security-audit.md)",
		"approval —",
		"merge —",
	}; !slices.Equal(rows, order) {
		t.Errorf("the stage table = %q, want %q", rows, order)
	}
}

func TestFlowRefusesAnUnwordedStage(t *testing.T) {
	withStage := func(s policy.Stage) policy.Version {
		v := flowVersion(t)
		v.Processes = map[string]policy.Process{"spec": {Stages: []policy.Stage{s}}}
		return v
	}
	_, err := flowBlock(withStage(policy.Stage{Name: "onboarding", Enabled: true, OnFindings: "agent"}))
	if err == nil {
		t.Fatal("an unknown stage must refuse loudly")
	}
	if want := "stage \"onboarding\" words no flow: add it to stageWords"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to name %q", err, want)
	}
	_, err = flowBlock(withStage(policy.Stage{Name: policy.StageChecks, Enabled: true, OnFindings: "scream"}))
	if err == nil {
		t.Fatal("an unknown on_findings must refuse loudly")
	}
	if want := "on_findings \"scream\" words no flow"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to name %q", err, want)
	}
}

func TestFlowWriteSplicesBetweenTheMarkers(t *testing.T) {
	v := flowVersion(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "card-flow.md")
	body := "# The card flow\n\n<!-- card-flow:begin -->\n```mermaid\nold bytes\n```\n<!-- card-flow:end -->\n\nHand-written prose stays.\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, page := range []string{"screening.md", "model-review.md"} {
		if err := os.WriteFile(filepath.Join(dir, "agents", page), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := writeFlow(path, v)
	if want := "card-flow.md links agents/security-audit.md, which is not on disk"; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("err = %v, want it to end in %q", err, want)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "security-audit.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFlow(path, v); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(path)
	s := string(out)
	if strings.Contains(s, "old bytes") {
		t.Errorf("the old block survived the splice")
	}
	if !strings.Contains(s, "|\n\nRegenerated at the code repository's root by `go run ./cmd/agentdoc -out <design repo>/docs/agents -flow <design repo>/docs/card-flow.md -policy <infra repo>/factory -opencode <pinned opencode>`; no LLM runs.\n<!-- card-flow:end -->") {
		t.Errorf("the block does not end in the command that regenerates it:\n%s", s)
	}
	if !strings.Contains(s, "```mermaid\nflowchart TD") || !strings.Contains(s, "Hand-written prose stays.") {
		t.Errorf("the splice lost the fence or the prose:\n%s", s)
	}
	first := string(out)
	if err := writeFlow(path, v); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(path)
	if string(again) != first {
		t.Errorf("the second write moved bytes: the flow is not idempotent")
	}
	noMarkers := filepath.Join(dir, "plain.md")
	os.WriteFile(noMarkers, []byte("no markers here\n"), 0o600)
	if err := writeFlow(noMarkers, v); err == nil {
		t.Fatal("a file without the markers must refuse")
	}
}

// The workflow's gates are string literals at their call sites; the flow's
// table must word every one, or a new gate renders as nothing. The test
// pins the table against the literals the workflow names.
func TestFlowWordsEveryGateTheWorkflowNames(t *testing.T) {
	bodies, err := filepath.Glob("../../internal/factoryd/gates*.go")
	if err != nil || len(bodies) == 0 {
		t.Fatalf("the workflow's gate files: %v (%d files)", err, len(bodies))
	}
	for _, body := range append(bodies, "../../internal/factoryd/gatesupervisor.go", "../../internal/factoryd/criteria.go") {
		b, err := os.ReadFile(body)
		if err != nil {
			t.Fatal(err)
		}
		for _, gate := range []string{"check-in", "criteria"} {
			if !strings.Contains(string(b), gate) {
				continue
			}
			if _, ok := gateWords[gate]; !ok {
				t.Errorf("the workflow names the %s gate and gateWords does not word it", gate)
			}
		}
	}
}
