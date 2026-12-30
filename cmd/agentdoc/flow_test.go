package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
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
			"spec": {Dependencies: &policy.Dependencies{WaitUntil: "merged"}, Stages: []policy.Stage{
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
		if strings.HasPrefix(line, "    stage_") && strings.Contains(line, " --> stage_") {
			chain = append(chain, strings.TrimSpace(line))
		}
	}
	want := []string{
		"stage_screening --> stage_policy",
		"stage_policy --> stage_migration",
		"stage_migration --> stage_reproduction",
		"stage_reproduction --> stage_checks",
		"stage_checks --> stage_review",
		"stage_review --> stage_audit",
		"stage_audit --> stage_approval",
		"stage_approval --> stage_merge",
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

// constants are the string constants under dir, by name, whose name matches.
func constants(t *testing.T, dir string, name *regexp.Regexp, skip ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && slices.Contains(skip, d.Name()) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, id := range spec.Names {
				if i >= len(spec.Values) || !name.MatchString(id.Name) {
					continue
				}
				if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					out[id.Name] = v
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("no constant %s under %s", name, dir)
	}
	return out
}

func TestFlowDrawsEveryCardSourceAndWait(t *testing.T) {
	block, err := flowBlock(flowVersion())
	if err != nil {
		t.Fatal(err)
	}
	drawn := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^    src_\w+\["[^":]*: ([^"]*)"\]$`).FindAllStringSubmatch(block, -1) {
		for _, s := range strings.Split(m[1], ", ") {
			drawn[s] = true
		}
	}
	source := regexp.MustCompile(`^Source[A-Z]`)
	for _, dir := range []string{"../../internal/kernel", "../../internal/policy"} {
		for name, v := range constants(t, dir, source) {
			if !drawn[v] {
				t.Errorf("card source %s %q is not drawn: add it to cardSources", name, v)
			}
		}
	}
	// internal/policy's Queue constants are the values of merge.queue
	for name, v := range constants(t, "../../internal", regexp.MustCompile(`^Queue.|Wait(Reason|Line|Mark)$`), "policy") {
		if !strings.Contains(block, v) {
			t.Errorf("wait %s %q is not drawn: add it to queueWaits", name, v)
		}
	}
	for name, gate := range constants(t, "../../internal/manual", regexp.MustCompile(`^Gate[A-Z]`)) {
		if m := manual.GateMeaning(gate); strings.HasPrefix(m, "waits") && !strings.Contains(block, m) {
			t.Errorf("the wait of gate %s %q is not drawn", name, m)
		}
	}
	for _, st := range manual.Statuses {
		if !strings.Contains(block, `["`+st+`"]`) {
			t.Errorf("status %q is in no board column of the flow", st)
		}
		if strings.HasPrefix(st, "waiting-") && !strings.Contains(block, `["`+st+": ") {
			t.Errorf("the wait %q is not drawn: add it to statusWaits", st)
		}
	}
}
