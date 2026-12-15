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
func flowVersion() policy.Version {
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
	v := flowVersion()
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
		"gate_checkin",
		"gate_criteria",
		"state_running",
		"state_waiting_deps",
		"state_merged",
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

func TestFlowWriteSplicesBetweenTheMarkers(t *testing.T) {
	v := flowVersion()
	dir := t.TempDir()
	path := filepath.Join(dir, "card-flow.md")
	body := "# The card flow\n\n<!-- card-flow:begin -->\n```mermaid\nold bytes\n```\n<!-- card-flow:end -->\n\nHand-written prose stays.\n"
	writeFile(t, dir, "card-flow.md", body)
	for _, page := range []string{"screening.md", "model-review.md"} {
		writeFile(t, dir, filepath.Join("agents", page), "x")
	}
	err := writeFlow(path, v)
	if want := "card-flow.md links agents/security-audit.md, which is not on disk"; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("err = %v, want it to end in %q", err, want)
	}
	writeFile(t, dir, filepath.Join("agents", "security-audit.md"), "x")
	if err := writeFlow(path, v); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(path)
	s := string(out)
	if strings.Contains(s, "old bytes") {
		t.Errorf("the old block survived the splice")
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
	writeFile(t, dir, "plain.md", "no markers here\n")
	if err := writeFlow(filepath.Join(dir, "plain.md"), v); err == nil {
		t.Fatal("a file without the markers must refuse")
	}
}
