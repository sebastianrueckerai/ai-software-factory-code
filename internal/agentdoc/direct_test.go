package agentdoc_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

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
