package agentdoc_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
)

// Every byte of a request is claimed by a span or marked unlabelled, a
// shared block inside a larger one nests under it, and a span nobody can
// place, or one that matches twice, is the map rotting: Locate refuses it
// instead of guessing.
func TestLocate(t *testing.T) {
	shared := "the chat form text"
	spans := []agentdoc.Span{
		{Name: "statement", Symbol: "factoryd.checkinStatement", Kind: "builder", Text: "head\n" + shared + "\ntail"},
		{Name: "chat form", Symbol: "writingguide.Form", Kind: "builder", Text: shared},
		{Name: "tools line", Symbol: "factoryd.toolsLine", Kind: "builder", Text: "Factory tools: factory-tools."},
	}
	s := "head\n" + shared + "\ntail\nFactory tools: factory-tools.\nwords nobody claims"
	claims, err := agentdoc.Locate(s, spans)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range claims {
		if s[c.Start:c.End] != c.Text {
			t.Errorf("claim %q: offsets %d:%d do not hold its text", c.Name, c.Start, c.End)
		}
		if c.Unlabelled {
			got = append(got, "unlabelled "+c.Text)
		} else {
			got = append(got, c.Name)
		}
	}
	want := []string{"statement", "unlabelled \n", "tools line", "unlabelled \nwords nobody claims"}
	if len(got) != len(want) {
		t.Fatalf("claims = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("claim %d = %q, want %q", i, got[i], want[i])
		}
	}
	if len(claims[0].Within) != 1 || claims[0].Within[0].Name != "chat form" {
		t.Errorf("the form nests inside the statement, got %v", claims[0].Within)
	}
	for name, s := range map[string]string{"absent": "something else", "twice": shared + " " + shared} {
		if _, err := agentdoc.Locate(s, spans[1:2]); err == nil {
			t.Errorf("%s span: Locate = nil, want the refusal", name)
		}
	}
}
