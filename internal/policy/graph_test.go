package policy_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A process graph is refused when a node reaches neither done nor a human
// card, a cycle has no cap, or an edge names no node; the fix passes.
func TestGraphCheck(t *testing.T) {
	ready := policy.Node{ID: "ready", Name: "track direct"}
	session, checks := policy.Node{ID: "session", Name: "coder session"}, policy.Node{ID: "checks", Name: "stage checks"}
	done := policy.Node{ID: "done", Name: "done", Kind: policy.NodeDone}
	loop := []policy.Edge{{From: "session", To: "checks", Next: true}, {From: "checks", To: "session", Label: "findings"}, {From: "checks", To: "done", Next: true}}
	capped := append([]policy.Edge(nil), loop...)
	capped[1].Capped = true
	for name, tc := range map[string]struct {
		g    policy.Graph
		want string
	}{
		"dead end":     {policy.Graph{Nodes: []policy.Node{ready, done}}, "from track direct no path reaches done or a human card"},
		"way out":      {policy.Graph{Nodes: []policy.Node{ready, done}, Edges: []policy.Edge{{From: "ready", To: "done", Next: true}}}, ""},
		"uncapped":     {policy.Graph{Nodes: []policy.Node{session, checks, done}, Edges: loop}, "the cycle coder session -> stage checks -> coder session has no cap"},
		"capped":       {policy.Graph{Nodes: []policy.Node{session, checks, done}, Edges: capped}, ""},
		"edge to none": {policy.Graph{Nodes: []policy.Node{ready, done}, Edges: []policy.Edge{{From: "ready", To: "done", Next: true}, {From: "ready", To: "queue"}}}, `an edge names "queue", which is no node`},
	} {
		tc.g.Process = "x"
		err := tc.g.Check()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || err.Error() != "processes/x.yaml: graph: "+tc.want) {
			t.Errorf("%s: Check = %v, want %q", name, err, tc.want)
		}
	}
}
