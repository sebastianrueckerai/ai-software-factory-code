package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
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

// Rot fails the page: a symbol that resolves nowhere, a registered place that
// never crossed the wire, a span the wire no longer carries, and bytes no span
// claims, which the page also marks.
func TestPageFailsOnRot(t *testing.T) {
	_, syms := writeFixtureModule(t)
	rec, spans := pageFixture()
	if _, failures := page(pageAgent(), "deadbeef", "policyhash", syms, rec, spans); len(failures) != 0 {
		t.Fatalf("the fixture page fails: %v", failures)
	}
	for name, rot := range map[string]func(rec *agentdoc.Recorded, spans []agentdoc.Span){
		"symbol resolves nowhere": func(_ *agentdoc.Recorded, spans []agentdoc.Span) { spans[0].Symbol = "(*Gone).Moved" },
		"place never crossed the wire": func(rec *agentdoc.Recorded, _ []agentdoc.Span) {
			rec.Raw = []byte(`{"model":"big","messages":[{"role":"user","content":"USER-B"}],"tools":[{"type":"function","function":{"name":"hammer","description":"it hits","parameters":{"type":"object"}}}]}`)
		},
		"span off the wire": func(_ *agentdoc.Recorded, spans []agentdoc.Span) { spans[1].Text = "USER-C" },
	} {
		rec, spans := pageFixture()
		rot(&rec, spans)
		if _, failures := page(pageAgent(), "deadbeef", "policyhash", syms, rec, spans); len(failures) == 0 {
			t.Errorf("%s: no failure", name)
		}
	}
	rec, spans = pageFixture()
	spans[1].Text = "USER" // the trailing -B stays unclaimed
	md, failures := page(pageAgent(), "deadbeef", "policyhash", syms, rec, spans)
	if !strings.Contains(strings.Join(failures, "\n"), "unlabelled") || !strings.Contains(md, "unlabelled") {
		t.Fatalf("unlabelled bytes: failures %v, want them named and marked on the page", failures)
	}
}

// Every registered step's fixture prompt stays within its profile's budget_words, so a
// prompt grows only with its budget in the same commit.
func TestEveryStepFitsItsBudget(t *testing.T) {
	for _, r := range prompts.Registered() {
		p, err := prompts.Build(r.Step, r.Fixture)
		if err != nil {
			t.Fatalf("step %s: %v", r.Step, err)
		}
		if profile, _ := prompts.ProfileOf(r.Step, policy.StepChange{}); p.Parts().Total() > profile.BudgetWords {
			t.Errorf("step %s: its fixture prompt holds %d words, over budget_words %d", r.Step, p.Parts().Total(), profile.BudgetWords)
		}
	}
}

// Every agent's real capture crosses the fake gateway and renders its page against this
// repository's symbols. Every name in backticks in an agent's prompt is a tool, a field or a
// value of that agent's request, as the code that builds it defines it, and the page refuses any
// other name, and its tools stay within the budget_tool_words of its steps. The naming call's page carries its builder, its permalink, its fixture and its raw twin.
func TestEveryPromptNameIsOnTheWire(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	syms, err := loadSymbols(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range registry {
		if a.Capture == nil {
			continue
		}
		g := agentdoc.NewGateway(a.Answer(a.ID))
		spans, err := a.Capture(context.Background(), a.ID, g.URL, captureVersion, nil)
		recs := g.Bodies()
		g.Close()
		// the capture's policy sets no label bound, so a Label step asks
		// no label
		want := 1
		if a.LastCall {
			want = 2
		}
		if err != nil || len(recs) != want {
			t.Errorf("%s: capture %v, %d calls on the wire; want %d", a.ID, err, len(recs), want)
			continue
		}
		rec := recs[want-1]
		md, failures := page(a, "localsha", "policyhash", syms, rec, spans)
		if len(failures) != 0 {
			t.Errorf("%s: %v", a.ID, failures)
		}
		if b, err := agentdoc.ParseBody(rec.Raw); err == nil {
			_, words := wireWords(a, b, 0)
			for _, step := range a.Steps {
				if p, _ := prompts.ProfileOf(step, policy.StepChange{}); p.BudgetToolWords > 0 && words > p.BudgetToolWords {
					t.Errorf("%s: its tools hold %d words, over budget_tool_words %d of step %s", a.ID, words, p.BudgetToolWords, step)
				}
			}
		}
		if a.ID != "title" {
			continue
		}
		for _, want := range []string{"factoryd.TitlePrompt", "(*Console).nameThread", "the thread's first message", "Set the staging budget to 40 euros.", "raw/title.json"} {
			if !strings.Contains(md, want) {
				t.Errorf("the title page lacks %q", want)
			}
		}
	}
}
