package agentdoc_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// agentDocPolicy is the fixture policy: the coder class names every
// factoryd alias, the supervisor timeout is short. It stands for the
// infra policy.yaml the tool pins; aliases on pages come from it.
func agentDocPolicy() policy.Version {
	return policy.Version{
		Commit: "fixture",
		Tree: policy.Tree{Document: policy.Document{
			Version: 1,
			Classes: map[string]policy.Class{"coder": {
				ReviewModel: "big", SupervisorModel: "big", AuditModel: "big", CheckinModel: "big", VisionModel: "vision",
			}},
			Limits: policy.Limits{SupervisorTimeout: 10 * time.Second},
		}},
	}
}

// agentDocSections are a body's messages as the page locates them: each
// message's text, its parts' texts and images in order when it sent parts.
func agentDocSections(b agentdoc.Body) []string {
	var out []string
	for _, m := range b.Messages {
		text := m.Content
		for _, p := range m.Parts {
			text += p.Text + p.ImageURL
		}
		out = append(out, text)
	}
	return out
}

// Every direct agent drives the real client against the fake gateway. Every span it
// registers appears in the request that crossed the wire, and its messages tile with no
// unlabeled byte.
func TestAgentDocDirectCapturesEveryDirectAgent(t *testing.T) {
	toolsByID := map[string]bool{}
	for _, id := range factoryd.AgentDocDirectIDs() {
		toolsByID[id] = id != "digest" && id != "image-look"
	}
	for _, id := range factoryd.AgentDocDirectIDs() {
		t.Run(id, func(t *testing.T) {
			g := agentdoc.NewGateway(factoryd.AgentDocDirectAnswer(id))
			defer g.Close()
			spans, err := factoryd.AgentDocDirect(context.Background(), id, g.URL, agentDocPolicy(), nil)
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			recs := g.Bodies()
			if len(recs) != 1 {
				t.Fatalf("one call crosses the wire, got %d", len(recs))
			}
			b, err := agentdoc.ParseBody(recs[0].Raw)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(b.Tools) > 0; got != toolsByID[id] {
				t.Fatalf("tools on the wire: %v, want %v", got, toolsByID[id])
			}
			if len(spans) == 0 {
				t.Fatal("no spans registered")
			}
			if toolsByID[id] {
				for _, tool := range b.Tools {
					found := false
					for _, sp := range spans {
						found = found || sp.Name == "tool "+tool.Name
					}
					if !found {
						t.Errorf("the request carries tool %q with no span", tool.Name)
					}
				}
			}
			sections := agentDocSections(b)
			decoded := strings.Join(sections, "")
			for _, sp := range spans {
				if !strings.Contains(decoded, sp.Text) && !strings.Contains(string(recs[0].Raw), sp.Text) {
					t.Errorf("span %s (%s) is not in the captured request", sp.Name, sp.Symbol)
				}
			}
			for i, m := range b.Messages {
				place := agentdoc.PlaceUser
				if m.Role == "system" {
					place = agentdoc.PlaceSystem
				}
				var placeSpans []agentdoc.Span
				for _, sp := range spans {
					if sp.Place == place {
						placeSpans = append(placeSpans, sp)
					}
				}
				claims, err := agentdoc.Locate(sections[i], placeSpans)
				if err != nil {
					t.Fatalf("%s message: %v", m.Role, err)
				}
				for _, c := range claims {
					if c.Unlabelled {
						t.Errorf("%s message: %d unlabelled bytes %q", m.Role, c.End-c.Start, c.Text)
					}
				}
			}
		})
	}
}

// Each capture sends what its real assembly sends. Rung 1's statement opens with its problem
// and closes with the calls left and the due time, the namer asks on the plan's facts, and the
// digest and look carry their doors' default asks and no system prompt.
func TestAgentDocDirectMessages(t *testing.T) {
	type message struct{ role, prefix, suffix string }
	for id, want := range map[string]struct {
		messages []message
		tools    []string
	}{
		"case-checkin": {messages: []message{{role: "system", prefix: testPrompt(t, "case-checkin", nil).Text(), suffix: "Write the reasons for a human who did not follow the card."},
			{role: "user", prefix: "The review keeps raising findings on this card. How should it go on?\n",
				suffix: "\nCalls left 20; your answer is due within 28m30s."}},
			tools: []string{"transcript_search", "transcript_read", "card_facts", "card_step", "gates", "read_file", "grep", "cluster_facts", "manual", "answer"}},
		"plan-namer": {messages: []message{{role: "system", prefix: testPrompt(t, "plan-namer", "").Text(), suffix: ""},
			{role: "user", prefix: `"Issue title: Count the skipped rows\nSpec outcome: The counter counts every row the query returns, skipped ones included.\nSummary: One card fixes the counter; one criterion proves it.\nAlready taken by other open plans: Nightly report"`}}, tools: []string{"answer"}},
		"digest": {messages: []message{{role: "user",
			prefix: "Summarise this file.\n\n# The nightly job\n\nThe job counts the day's rows and writes the report at 02:00 UTC.\nA batch that fails is requeued once, and a second failure pages the human on call.\n"}}},
		"image-look": {messages: []message{{role: "user", prefix: "Describe this image.data:image/png;base64,iVBORw0KGgo"}}},
		"follow-liveness": {messages: []message{{role: "system", prefix: "Answer ok, as the input says."},
			{role: "user", prefix: `{"say":"ok"}`}}, tools: []string{"answer"}},
	} {
		t.Run(id, func(t *testing.T) {
			g := agentdoc.NewGateway(factoryd.AgentDocDirectAnswer(id))
			defer g.Close()
			if _, err := factoryd.AgentDocDirect(context.Background(), id, g.URL, agentDocPolicy(), nil); err != nil {
				t.Fatalf("capture: %v", err)
			}
			b, err := agentdoc.ParseBody(g.Bodies()[0].Raw)
			if err != nil {
				t.Fatal(err)
			}
			sections := agentDocSections(b)
			if len(b.Messages) != len(want.messages) {
				t.Fatalf("%d messages, want %d: %q", len(b.Messages), len(want.messages), sections)
			}
			for i, w := range want.messages {
				m, text := b.Messages[i], sections[i]
				if m.Role != w.role || !strings.HasPrefix(text, w.prefix) || !strings.HasSuffix(text, w.suffix) {
					t.Errorf("message %d is %s %q, want %s from %q to %q", i, m.Role, text, w.role, w.prefix, w.suffix)
				}
			}
			var tools []string
			for _, tl := range b.Tools {
				tools = append(tools, tl.Name)
			}
			if !slices.Equal(tools, want.tools) {
				t.Errorf("tools = %q, want %q", tools, want.tools)
			}
		})
	}
}

func testPrompt(t testing.TB, step string, facts any) prompts.Prompt {
	t.Helper()
	p, err := prompts.Build(step, facts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
