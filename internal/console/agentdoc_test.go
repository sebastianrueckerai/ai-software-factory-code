package console

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// agentDocConsolePolicy is the fixture policy: its defaults name the
// chat's classes (the project agent on big, the vision looks on vision)
// and no project block overrides them.
func agentDocConsolePolicy() policy.Version {
	return policy.Version{Commit: "fixture", Tree: policy.Tree{Document: policy.Document{Version: 1}}}
}

// Every console agent drives the real code against the fake gateway, and every span it
// registers appears in the request that crossed the wire: the one call, or a case wake's last
// call after its first. The capture is proven, not assumed.
func TestAgentDocConsoleCapturesEveryConsoleAgent(t *testing.T) {
	for _, id := range AgentDocConsoleIDs() {
		t.Run(id, func(t *testing.T) {
			g := agentdoc.NewGateway(AgentDocConsoleAnswer(id))
			defer g.Close()
			spans, err := AgentDocConsole(context.Background(), id, g.URL, agentDocConsolePolicy(), nil)
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			want := 1
			if id == AgentDocLastCall {
				want = 2
			}
			recs := g.Bodies()
			if len(recs) != want {
				t.Fatalf("%d calls cross the wire, want %d", len(recs), want)
			}
			rec := recs[want-1]
			b, err := agentdoc.ParseBody(rec.Raw)
			if err != nil {
				t.Fatal(err)
			}
			if len(spans) == 0 {
				t.Fatal("no spans registered")
			}
			var decoded strings.Builder
			for _, m := range b.Messages {
				decoded.WriteString(m.Content)
				for _, p := range m.Parts {
					decoded.WriteString(p.Text)
					decoded.WriteString(p.ImageURL)
				}
			}
			for _, sp := range spans {
				if !strings.Contains(decoded.String(), sp.Text) && !strings.Contains(string(rec.Raw), sp.Text) {
					t.Errorf("span %s (%s) is not in the captured request", sp.Name, sp.Symbol)
				}
			}
		})
	}
}
