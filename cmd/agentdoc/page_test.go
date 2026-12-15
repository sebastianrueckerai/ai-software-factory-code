package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
)

// pageFixture is one captured request, hand-built: a system message a
// builder made, a user message of fixture data, one offered tool.
func pageFixture() (agentdoc.Recorded, []agentdoc.Span) {
	raw := `{"model":"big","stream":true,"max_tokens":16,"messages":[` +
		`{"role":"system","content":"SYS-A"},{"role":"user","content":"USER-B"}],` +
		`"tools":[{"type":"function","function":{"name":"hammer","description":"it hits","parameters":{"type":"object"}}}]}`
	tool := `{"type":"function","function":{"name":"hammer","description":"it hits","parameters":{"type":"object"}}}`
	return agentdoc.Recorded{Raw: []byte(raw), Task: "t-fixture", Purpose: "operator"},
		[]agentdoc.Span{
			{Name: "the rules", Symbol: "(*R).M", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: "SYS-A"},
			{Name: "the ask", Symbol: "askConst", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, Text: "USER-B"},
			{Name: "tool hammer", Symbol: "(*R).offered", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceTools, Text: tool},
		}
}

func pageAgent() Agent {
	return Agent{ID: "wired", Pkg: "internal/fixture", Family: "test", Job: "a job line", Runs: "somewhere in the factory"}
}

func TestPageRendersProvenancePerPart(t *testing.T) {
	_, syms := writeFixtureModule(t)
	rec, spans := pageFixture()
	md, failures := page(pageAgent(), "deadbeef", "policyhash", syms, rec, spans)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	for _, want := range []string{
		"**Fixture task, not live data.**",
		"`(*R).M`",
		"blob/deadbeef/internal/fixture/a.go#L10",
		"```text\nSYS-A\n```",
		"`askConst`",
		"USER-B",
		"### hammer",
		"it hits",
		"raw/wired.json",
		"`t-fixture`",
		"`operator`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// Rot fails the page: a span the wire no longer carries, a symbol that resolves nowhere, a
// registered place that never crossed the wire.
func TestPageFailsOnRot(t *testing.T) {
	_, syms := writeFixtureModule(t)
	for name, rot := range map[string]func(rec *agentdoc.Recorded, spans []agentdoc.Span){
		"symbol resolves nowhere": func(_ *agentdoc.Recorded, spans []agentdoc.Span) { spans[0].Symbol = "(*Gone).Moved" },
		"place never crossed the wire": func(rec *agentdoc.Recorded, _ []agentdoc.Span) {
			rec.Raw = []byte(`{"model":"big","messages":[{"role":"user","content":"USER-B"}],"tools":[{"type":"function","function":{"name":"hammer","description":"it hits","parameters":{"type":"object"}}}]}`)
		},
	} {
		rec, spans := pageFixture()
		rot(&rec, spans)
		if _, failures := page(pageAgent(), "deadbeef", "policyhash", syms, rec, spans); len(failures) == 0 {
			t.Errorf("%s: no failure", name)
		}
	}
}

func TestPageFailsOnUnlabelledBytes(t *testing.T) {
	_, syms := writeFixtureModule(t)
	rec, spans := pageFixture()
	spans[1].Text = "USER" // the trailing -B stays unclaimed
	md, failures := page(pageAgent(), "deadbeef", "policyhash", syms, rec, spans)
	if len(failures) == 0 {
		t.Fatal("unlabelled bytes produced no failure")
	}
	if !strings.Contains(strings.Join(failures, "\n"), "unlabelled") {
		t.Fatalf("failures do not name the unlabelled bytes: %v", failures)
	}
	if !strings.Contains(md, "unlabelled") {
		t.Fatal("the page does not mark the unlabelled bytes")
	}
}

// A later request carries the turns before it, and each turn is spanned where it sits. A tool
// call is the wire's own JSON, and the renderer's separator between messages is no wire byte
// and claims no provenance.
func TestPageLocatesSpansAcrossMessages(t *testing.T) {
	_, syms := writeFixtureModule(t)
	tool := `{"type":"function","function":{"name":"hammer","description":"it hits","parameters":{"type":"object"}}}`
	call := `{"index":0,"id":"call_1","type":"function","function":{"name":"bash","arguments":"{}"}}`
	raw := `{"model":"big","stream":true,"max_tokens":16,"messages":[` +
		`{"role":"system","content":"SYS-A"},{"role":"user","content":"USER-A"},` +
		`{"role":"assistant","content":"","tool_calls":[` + call + `]},{"role":"tool","content":"TOOL-R"},` +
		`{"role":"user","content":"USER-B"}],` +
		`"tools":[` + tool + `]}`
	rec := agentdoc.Recorded{Raw: []byte(raw), Task: "t-fixture", Purpose: "operator"}
	spans := []agentdoc.Span{
		{Name: "the rules", Symbol: "(*R).M", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: "SYS-A"},
		{Name: "the brief", Symbol: "(*R).M", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "USER-A"},
		{Name: "the scripted tool call", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, Text: call},
		{Name: "the scripted tool result", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, Text: "TOOL-R"},
		{Name: "the message", Symbol: "(*R).offered", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: "USER-B"},
		{Name: "tool hammer", Symbol: "(*R).offered", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceTools, Text: tool},
	}
	md, failures := page(pageAgent(), "deadbeef", "policyhash", syms, rec, spans)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	for _, want := range []string{"USER-A", `"name":"bash"`, "TOOL-R", "USER-B"} {
		if !strings.Contains(md, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// captureAgent runs agent id's real capture against the fake gateway and
// renders its page against this repository's symbols.
func captureAgent(t *testing.T, id string) (string, []string, agentdoc.Recorded, []agentdoc.Span) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	syms, err := loadSymbols(root)
	if err != nil {
		t.Fatal(err)
	}
	a := agentByID(id)
	if a == nil {
		t.Fatalf("no agent %s in the registry", id)
	}
	g := agentdoc.NewGateway(a.Answer(a.ID))
	defer g.Close()
	spans, err := a.Capture(context.Background(), id, g.URL, captureVersion, nil)
	if err != nil {
		t.Fatal(err)
	}
	recs := g.Bodies()
	if len(recs) != 1 {
		t.Fatalf("one call crosses the wire, got %d", len(recs))
	}
	md, failures := page(*a, "localsha", "policyhash", syms, recs[0], spans)
	return md, failures, recs[0], spans
}

// Every name in backticks in an agent's prompt is a tool, a field or a value of that agent's
// request, as the code that builds it defines it. The page refuses any other name.
func TestEveryPromptNameIsOnTheWire(t *testing.T) {
	for _, a := range registry {
		if a.Capture == nil {
			continue
		}
		if _, failures, _, _ := captureAgent(t, a.ID); len(failures) != 0 {
			t.Errorf("%s: %v", a.ID, failures)
		}
	}
}
