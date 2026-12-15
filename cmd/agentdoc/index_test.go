package main

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// indexFixture answers the smallest row set the index renders from: two
// loop rows sharing the trunk, one direct row sharing a block with them,
// one config row.
func indexFixture() []indexRow {
	shared := "Write plainly. Short sentences."
	return []indexRow{
		{
			agent: Agent{ID: "coding", Family: "A", Job: "Implements the card", Runs: "agent-worker", Loop: true},
			model: "small", purpose: "session", task: "agentdoc-fixture", tools: 29, requestBytes: 49923,
			spans: []agentdoc.Span{
				{Name: "the sandbox facts", Symbol: "sandboxFacts", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "Sandbox: gVisor pod"},
				{Name: "the guide", Symbol: "workGuide", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "Work the card."},
				{Name: "the chat form", Symbol: "writingguide.Form", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: shared},
			},
		},
		{
			agent: Agent{ID: "screening", Family: "A", Job: "Reads an issue", Runs: "agent-worker, report mode", Loop: true},
			model: "small", purpose: "report", task: "agentdoc-fixture", tools: 27, requestBytes: 49811,
			spans: []agentdoc.Span{
				{Name: "the sandbox facts", Symbol: "sandboxFacts", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "Sandbox: gVisor pod"},
				{Name: "the guide", Symbol: "screeningGuide", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "Judge the issue."},
			},
		},
		{
			agent: Agent{ID: "checkin", Family: "B", Job: "Decides continue", Runs: "factoryd"},
			model: "big", purpose: "checkin", task: "t-fixture", tools: 4, requestBytes: 5120,
			spans: []agentdoc.Span{
				{Name: "the chat form", Symbol: "writingguide.Form", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: shared},
			},
		},
	}
}

func TestIndexRendersInventoryMatrixSelfCheck(t *testing.T) {
	md, failures := index(indexFixture(), "deadbeef", "policyhash", "opencode 1.18.32")
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	for _, want := range []string{
		"# The agent context map",
		"`deadbeef`",
		"`policyhash`",
		"`opencode 1.18.32`",
		"unlabelled spans: 0",
		"| agent | model | tools | words | harness | forms | job | tool text |",
		"[coding](coding.md)",
		"`small`",
		"`agentdoc-fixture`",
		"29",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("index lacks %q", want)
		}
	}
	// the duplication matrix names the block both agents carry
	if !strings.Contains(md, "writingguide.Form") || !strings.Contains(md, "[coding](coding.md)") || !strings.Contains(md, "[checkin](checkin.md)") {
		t.Error("the matrix does not name the shared block and both its carriers")
	}
	// the trunk's bullets name the shared parts and drop the guide the
	// modes swap: same slot name, different bytes
	trunk := md[strings.Index(md, "## The one loop"):]
	if !strings.Contains(trunk, "- the sandbox facts — ") || strings.Contains(trunk, "- the guide — ") {
		t.Error("the trunk does not separate the shared parts from the swapped guide")
	}
	if !strings.Contains(md, "```mermaid") || !strings.Contains(md, "coding") {
		t.Error("the mermaid placeholder is missing")
	}
}

// Every agent of the map names the steps its request is built from, or is
// the config page, or sends no text of ours; every step it names is
// registered.
func TestEveryAgentNamesItsSteps(t *testing.T) {
	registered := map[string]bool{}
	for _, r := range prompts.Registered() {
		registered[r.Step] = true
	}
	for _, a := range registry {
		if len(a.Steps) == 0 && !a.NoPrompt {
			t.Errorf("%s names no step: list the profiles its request is built from, or mark it NoPrompt", a.ID)
		}
		for _, step := range a.Steps {
			if !registered[step] {
				t.Errorf("%s names step %s, which no code registers", a.ID, step)
			}
		}
	}
}
