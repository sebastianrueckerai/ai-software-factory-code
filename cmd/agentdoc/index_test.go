package main

import (
	"encoding/json"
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

// rowOf reads a capture's row facts from the wire body itself.
func TestRowOfReadsTheWire(t *testing.T) {
	raw := []byte(`{"model":"small","tools":[{"type":"function","function":{"name":"bash"}}],"messages":[{"role":"user","content":"hi"}]}`)
	row, err := rowOf(Agent{ID: "coding"}, agentdoc.Recorded{Raw: raw, Task: "t-1", Purpose: "session"},
		[]agentdoc.Span{{Name: "the brief", Text: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if row.model != "small" || row.task != "t-1" || row.purpose != "session" || row.tools != 1 || row.requestBytes != len(raw) {
		t.Fatalf("row: %+v", row)
	}
}

// A span two agents share under different names still groups: the matrix
// keys the content, and each carrier names its own part.
func TestIndexMatrixGroupsByTextAcrossAgents(t *testing.T) {
	rows := indexFixture()
	md, failures := index(rows, "deadbeef", "policyhash", "opencode 1.18.32")
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	i := strings.Index(md, "## The duplication matrix")
	if i < 0 {
		t.Fatal("no matrix section")
	}
	section := md[i:]
	if !strings.Contains(section, "[coding](coding.md) — the chat form") || !strings.Contains(section, "[checkin](checkin.md) — the chat form") {
		t.Errorf("the matrix rows do not name agent and part:\n%s", section)
	}
}

// The matrix counts only cross-agent duplication: a block one agent
// carries twice, or two agents' distinct blocks, produce no rows.
func TestIndexMatrixSkipsSingleCarrierBlocks(t *testing.T) {
	rows := []indexRow{
		{agent: Agent{ID: "a", Family: "B"}, spans: []agentdoc.Span{
			{Name: "one", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "same"},
			{Name: "two", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "same"},
		}},
		{agent: Agent{ID: "b", Family: "B"}, spans: []agentdoc.Span{
			{Name: "other", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "different"},
		}},
	}
	md, failures := index(rows, "deadbeef", "policyhash", "opencode 1.18.32")
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	i := strings.Index(md, "## The duplication matrix")
	rest := md[i:]
	if strings.Contains(rest, "`same`") || strings.Contains(rest, "`different`") {
		t.Errorf("single-carrier blocks entered the matrix:\n%s", rest)
	}
}

// The inventory prints each agent's profile and its words by part beside
// the words no profile made and the tools' words, summed into the four columns.
func TestIndexPrintsWordsByPart(t *testing.T) {
	rows := []indexRow{{
		agent: Agent{ID: "fake", Family: "B", Job: "fakes", Runs: "nowhere", Steps: []string{"x"}},
		model: "small", purpose: "review", task: "agentdoc-fixture", requestBytes: 100,
		parts: prompts.Parts{Forms: 20, Chunks: 3, Paragraph: 40, Facts: 7}, harness: 100, toolWords: 50,
		spans: []agentdoc.Span{{Name: "the text", Symbol: "x", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: "text"}},
	}}
	md, failures := index(rows, "deadbeef", "policyhash", "opencode 1.19.6")
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	for _, want := range []string{
		"| agent | model | tools | words | harness | forms | job | tool text |",
		"| [fake](fake.md) | `small` | 0 | 220 | 100 | 20 | 50 | 50 |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("index lacks %q:\n%s", want, md)
		}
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

// A harness agent's words no profile made are its system text and its
// harness's own tools less its standing text; the tool words are the
// gateway's tools'. A direct agent's request is all its builders', and
// every tool on its wire counts as a tool. A tool's words are its
// description's and its parameters' descriptions'.
func TestWireWordsSplitTheHarnessFromTheTools(t *testing.T) {
	b, err := agentdoc.ParseBody([]byte(`{"messages":[{"role":"system","content":"one two three four five"},{"role":"user","content":"six seven"}],` +
		`"tools":[{"type":"function","function":{"name":"bash","description":"runs a command","parameters":{"properties":{"command":{"description":"the command to run"}}}}},` +
		`{"type":"function","function":{"name":"factory-tools_digest","description":"digests a file","parameters":{"properties":{"path":{"description":"the file"}}}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if harness, tools := wireWords(Agent{Loop: true}, b, 2); harness != 10 || tools != 5 {
		t.Errorf("a harness agent's words = %d, %d; want 5 + 7 - 2 = 10 and 5", harness, tools)
	}
	if harness, tools := wireWords(Agent{}, b, 0); harness != 0 || tools != 12 {
		t.Errorf("a direct agent's words = %d, %d; want 0 and 7 + 5 = 12", harness, tools)
	}
}

// The project agent's row counts the tools on the wire and behind
// tool_schema. The fixture's human writes the project and approves
// nothing, so of the 46 core tools retry, approve_merge and answer_criteria
// are not offered: the 43 core tools of the capture's role, tool_schema
// and guide, 45 on the wire. Of the 32 rare tools promote_resource,
// invite, github_export, github_sync, replan, set_pool, set_autonomy,
// routine_write and routine_delete are not: 23 behind.
func TestIndexPrintsToolTiers(t *testing.T) {
	_, _, rec, spans := captureAgent(t, "project-agent")
	row, err := rowOf(*agentByID("project-agent"), rec, spans)
	if err != nil {
		t.Fatal(err)
	}
	if row.tools != 45 || row.behind != 23 {
		t.Fatalf("the row counts %d on the wire and %d behind, want 45 and 23", row.tools, row.behind)
	}
	md, failures := index([]indexRow{row}, "deadbeef", "policyhash", "opencode 1.19.6")
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	if !strings.Contains(md, " | 45 + 23 on request | ") {
		t.Errorf("the index lacks the row's 45 and 23:\n%s", md)
	}
}

// The index splits each agent's bytes into fixed text and example input:
// a fixed span "text" (4 bytes) and a per-card span "the ask" holding
// "hi" give the row's cells and the example parts by name.
func TestIndexSplitsFixedFromExample(t *testing.T) {
	rows := []indexRow{{
		agent: Agent{ID: "fake", Family: "B", Job: "a job", Runs: "factoryd", Moments: []Moment{{File: "start", Card: "code-card"}, {File: "turn", Card: "code-card"}}},
		model: "big", requestBytes: 6, fixed: 4, example: 2,
		spans: []agentdoc.Span{
			{Name: "the rules", Symbol: "(*R).M", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: "text"},
			{Name: "the ask", Symbol: "askConst", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: "hi"},
		},
	}}
	md, failures := index(rows, "localsha", "policyhash", "opencode 1.19.6")
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	if !strings.Contains(md, "| [fake](fake.md) | 4 | 2 | the ask |") {
		t.Errorf("the index holds no fixed/example row for fake:\n%s", md)
	}
	if !strings.Contains(md, "## Fixed text and example input") {
		t.Error("the index holds no fixed/example section")
	}
	if !strings.Contains(md, "- 1 pages. Regenerate at the code repository's root: `go run ./cmd/agentdoc -out <design repo>/docs/agents -flow <design repo>/docs/card-flow.md -policy <infra repo>/factory -opencode <pinned opencode>`; no LLM runs.\n") {
		t.Errorf("the self-check does not state the command that regenerates the map:\n%s", md)
	}
	if !strings.Contains(md, "- 2 whole-request files from 1 cards.") {
		t.Error("the self-check does not count the whole-request files by card")
	}
}

// Each byte counts once, for the innermost span that holds it: the digest's
// message wraps the ask, two bytes of its own and the file, so the ask and
// the wrapper's two bytes are fixed and the file alone is example input.
func TestSplitBytesCountsEachByteOnce(t *testing.T) {
	ask, file := "Summarise this file.", strings.Repeat("f", 168)
	message := ask + "\n\n" + file
	raw, err := json.Marshal(map[string]any{"model": "small", "messages": []map[string]string{{"role": "user", "content": message}}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := agentdoc.ParseBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	spans := []agentdoc.Span{
		{Name: "the digest's message", Symbol: "factoryd.DigestMessage", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: message},
		{Name: "the default ask", Symbol: "factoryd.fileDigestAsk", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: ask},
		{Name: "the file's text", Symbol: "(*Runner).DigestHandler", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: file},
	}
	if fixed, example := splitBytes(Agent{ID: "digest"}, b, spans); fixed != 22 || example != 168 {
		t.Errorf("fixed, example = %d, %d; want 22, 168", fixed, example)
	}
}
