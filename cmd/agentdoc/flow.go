package main

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The card flow is generated: the words live in this file's tables, the
// topology in the code. A stage the policy names but the tables do not
// word is a loud failure, not a silent gap; that failure, and only it,
// is the one card the writing guide's free hand may answer.

// stageWords words the pipeline's stages for the flow. Every name in
// policy.StageNames must appear here.
var stageWords = map[string]string{
	policy.StageChecks:       "the check tool runs the repository's own checks on the card's head",
	policy.StageScreening:    "the intake screen reads an outsider issue before any session runs",
	policy.StageReproduction: "a session tries to reproduce the issue before code moves",
	policy.StagePolicy:       "the policy step reads the change against the project's rules",
	policy.StageMigration:    "the migration step finds schema moves before review",
	policy.StageReview:       "the review model judges the diff against the brief",
	policy.StageAudit:        "the audit step reads the reviewed head for a fixed security checklist",
	policy.StageApproval:     "the approval stage holds the merge for the human",
	policy.StageMerge:        "the merge queue folds the card into main, one pull request at a time",
}

// gateWords words the two gates that are not stages. A gate the workflow
// names and this table lacks fails the test that pins them.
var gateWords = map[string]string{
	"check-in": "the check-in gate closes a session's turn: its supervisor judges the session's own report over the card's facts",
	"criteria": "the criteria gate runs the prover's tests on the integration card, blind, and its verdict alone opens or keeps them",
}

// findingWords words the stage findings' outcomes.
var findingWords = map[string]string{
	"agent": "the findings go to the next session, which continues",
	"human": "the findings open a card in Needs you",
	"fail":  "the card fails",
}

// flowBlock derives the card flow's mermaid from the policy tree and the
// code's own lists: the process's enabled stages in StageNames order, the
// board's columns with their states, the two gates. No LLM.
func flowBlock(v policy.Version) (string, error) {
	var b strings.Builder
	b.WriteString("flowchart TD\n")

	proc, ok := v.Processes["spec"]
	if !ok {
		return "", fmt.Errorf("flow: the tree names no spec process: %v", sortedProcessNames(v))
	}
	stages := enabledStages(proc)
	for _, s := range stages {
		w, ok := stageWords[s.Name]
		if !ok {
			return "", fmt.Errorf("flow: stage %q words no flow: add it to stageWords", s.Name)
		}
		fmt.Fprintf(&b, "    stage_%s[\"%s\"]\n", s.Name, w)
		if fw, ok := findingWords[s.OnFindings]; !ok {
			return "", fmt.Errorf("flow: on_findings %q words no flow: add it to findingWords", s.OnFindings)
		} else {
			fmt.Fprintf(&b, "    stage_%s -->|\"%s\"| next_%s\n", s.Name, fw, s.Name)
		}
	}
	for i, s := range stages {
		if i+1 < len(stages) {
			fmt.Fprintf(&b, "    next_%s --> stage_%s\n", s.Name, stages[i+1].Name)
		}
	}
	if _, ok := gateWords["check-in"]; !ok {
		return "", fmt.Errorf("flow: the check-in gate words no flow")
	}
	fmt.Fprintf(&b, "    gate_checkin{\"%s\"}\n", gateWords["check-in"])
	fmt.Fprintf(&b, "    gate_checkin --> stage_checks\n")
	if _, ok := gateWords["criteria"]; !ok {
		return "", fmt.Errorf("flow: the criteria gate words no flow")
	}
	fmt.Fprintf(&b, "    gate_criteria{\"%s\"}\n", gateWords["criteria"])
	fmt.Fprintf(&b, "    stage_merge -.->|\"a plan closes when its criteria gate says so\"| gate_criteria\n")

	titles, cols := console.BoardColumns()
	for _, col := range titles {
		fmt.Fprintf(&b, "    subgraph board_%s[\"%s\"]\n", boardID(col), col)
		states := cols[col]
		sort.Strings(states)
		for _, st := range states {
			fmt.Fprintf(&b, "        state_%s[\"%s\"]\n", boardID(st), st)
		}
		b.WriteString("    end\n")
	}
	return b.String(), nil
}

// enabledStages returns the process's enabled stages in StageNames order.
func enabledStages(p policy.Process) []policy.Stage {
	byName := map[string]policy.Stage{}
	for _, s := range p.Stages {
		if s.Enabled {
			byName[s.Name] = s
		}
	}
	var out []policy.Stage
	for _, name := range policy.StageNames {
		if s, ok := byName[name]; ok {
			out = append(out, s)
		}
	}
	if len(out) != len(byName) {
		var unknown []string
		for name := range byName {
			unknown = append(unknown, name)
		}
		sort.Strings(unknown)
		panic(fmt.Sprintf("flow: process stages outside StageNames: %v", unknown)) // unreachable: the policy's strict decode refuses unknown names
	}
	return out
}

func sortedProcessNames(v policy.Version) []string {
	var names []string
	for name := range v.Processes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// flowLinks is the generated table that links the flow down: each
// enabled stage to the agent page that runs it, when the registry holds
// one, and every page links its whole-request files itself.
func flowLinks() string {
	var b strings.Builder
	b.WriteString("| stage | its words in the flow | the agent page that runs it |\n|---|---|---|\n")
	for _, name := range policy.StageNames {
		w, ok := stageWords[name]
		if !ok {
			continue
		}
		link := "—"
		for _, a := range registry {
			if a.ID == name || slices.Contains(a.Steps, name) {
				link = fmt.Sprintf("[%s](agents/%s.md)", a.ID, a.ID)
				break
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", name, w, link)
	}
	return b.String()
}

func boardID(col string) string {
	return strings.ReplaceAll(strings.ToLower(strings.ReplaceAll(col, " ", "-")), "-", "_")
}

// writeFlow splices the generated block between the markers of the flow
// file, failing loudly when the markers are absent: a file without them
// cannot hold a regenerated block.
func writeFlow(path string, v policy.Version) error {
	block, err := flowBlock(v)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- -flow is the operator's own file; the flow writes only where the operator pointed it
	if err != nil {
		return err
	}
	const begin = "<!-- card-flow:begin -->"
	const end = "<!-- card-flow:end -->"
	i := strings.Index(string(raw), begin)
	j := strings.Index(string(raw), end)
	if i < 0 || j < 0 || j < i {
		return fmt.Errorf("flow: %s holds no %s..%s markers", path, begin, end)
	}
	out := string(raw)[:i+len(begin)] + "\n```mermaid\n" + block + "```\n\n" + flowLinks() + string(raw)[j:]
	return os.WriteFile(path, []byte(out), 0o600) // #nosec G703 -- -flow is the operator's own file; the flow writes only where the operator pointed it
}

// flowStageRefusal runs the stage-wording check over one stage, so the
// tests can hold the loud refusal without a whole tree.
func flowStageRefusal(s policy.Stage) (string, error) {
	var b strings.Builder
	if w, ok := stageWords[s.Name]; !ok {
		return "", fmt.Errorf("flow: stage %q words no flow: add it to stageWords", s.Name)
	} else {
		fmt.Fprintf(&b, "    stage_%s[\"%s\"]\n", s.Name, w)
	}
	if fw, ok := findingWords[s.OnFindings]; !ok {
		return "", fmt.Errorf("flow: on_findings %q words no flow: add it to findingWords", s.OnFindings)
	} else {
		fmt.Fprintf(&b, "    stage_%s -->|\"%s\"| next_%s\n", s.Name, fw, s.Name)
	}
	return b.String(), nil
}
