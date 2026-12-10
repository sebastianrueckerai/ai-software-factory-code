package agentdoc

import (
	"path/filepath"
	"strings"
	"testing"
)

// The walk reads none of its own package: its lists name model paths as
// data, which would make the walk a transport of its own. Every site comes
// with the transport the walk reached it from.
func TestModelCallsReadNoneOfTheWalk(t *testing.T) {
	root := filepath.Join("..", "..")
	g, err := readCallGraph(root)
	if err != nil {
		t.Fatal(err)
	}
	for fn := range g.requests {
		if strings.HasPrefix(fn, "agentdoc.") {
			t.Errorf("the walk read %s of its own package", fn)
		}
	}
	sites, err := ModelCalls(root)
	if err != nil {
		t.Fatal(err)
	}
	for fn, want := range map[string]string{
		"factoryd.(*flow).RunSession":          "factoryd.(*session).runSession",
		"factoryd.(*messenger).MessageSession": "factoryd.(*messenger).messageWorker",
		"factoryd.(*Namer).Name":               "factoryd.postChat",
	} {
		if got := sites[fn].Via; got != want {
			t.Errorf("%s comes via %q, want %q", fn, got, want)
		}
	}
}

// A generic function's instantiation is a call of the function: the walk
// reads the typed ChatAnswer[T] as a caller of answerWith.
func TestModelCallsFollowAGenericCall(t *testing.T) {
	g, err := readCallGraph(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range g.callers["answerWith"] {
		if c.fn == "factoryd.ChatAnswer" {
			return
		}
	}
	t.Errorf("the walk reads no call of answerWith from factoryd.ChatAnswer: %v", g.callers["answerWith"])
}

// A part of the engine calls another part's method through the embedded
// runnerBase, as Go promotes it: the walk follows that call.
func TestModelCallsFollowAMethodThatAnEmbeddedTypePromotes(t *testing.T) {
	g, err := readCallGraph(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if !g.promotes("factoryd", "flow", "session") {
		t.Fatalf("flow does not reach session's methods: flow embeds %v, runnerBase embeds %v", g.embeds["factoryd.flow"], g.embeds["factoryd.runnerBase"])
	}
	if g.promotes("factoryd", "session", "Forgejo") {
		t.Error("session reaches Forgejo's methods, which no struct of it embeds")
	}
}
