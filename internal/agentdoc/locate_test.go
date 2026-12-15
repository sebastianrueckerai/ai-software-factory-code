package agentdoc

import (
	"testing"
)

// A span nobody can locate, or one that matches twice, is the map rotting:
// Locate reports it instead of guessing.
func TestLocateNamesEveryUnclaimedByte(t *testing.T) {
	spans := []Span{
		{Name: "guide", Symbol: "factoryd.workGuide", Kind: "builder", Text: "How to work: reproduce first.\n"},
		{Name: "tools line", Symbol: "factoryd.toolsLine", Kind: "builder", Text: "Factory tools: the MCP server factory-tools."},
	}
	s := "How to work: reproduce first.\nFactory tools: the MCP server factory-tools."
	claims, err := Locate(s, spans)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 2 {
		t.Fatalf("two spans, got %d claims", len(claims))
	}
	for _, c := range claims {
		if c.Unlabelled {
			t.Errorf("claim %q left unlabelled", c.Name)
		}
		if s[c.Start:c.End] != c.Text {
			t.Errorf("claim %q offsets do not hold its text", c.Name)
		}
	}
}

func TestLocateMarksLeftoversUnlabelled(t *testing.T) {
	spans := []Span{{Name: "guide", Symbol: "factoryd.workGuide", Kind: "builder", Text: "How to work: reproduce first."}}
	s := "How to work: reproduce first.\nand then some words nobody claims"
	claims, err := Locate(s, spans)
	if err != nil {
		t.Fatal(err)
	}
	var unlabelled []Claim
	for _, c := range claims {
		if c.Unlabelled {
			unlabelled = append(unlabelled, c)
		}
	}
	if len(unlabelled) != 1 || unlabelled[0].Text != "\nand then some words nobody claims" {
		t.Fatalf("the leftover is one unlabelled claim, got %v", unlabelled)
	}
}

func TestLocateRefusesAnAbsentSpan(t *testing.T) {
	spans := []Span{{Name: "guide", Symbol: "factoryd.workGuide", Kind: "builder", Text: "not in the string"}}
	if _, err := Locate("something else", spans); err == nil {
		t.Fatal("an absent span must be an error")
	}
}

func TestLocateRefusesAnAmbiguousSpan(t *testing.T) {
	text := "twice"
	spans := []Span{{Name: "guide", Symbol: "factoryd.workGuide", Kind: "builder", Text: text}}
	if _, err := Locate(text+" middle "+text, spans); err == nil {
		t.Fatal("a span matching twice must be an error")
	}
}

// Nested provenance: a shared block inside a larger builder stays a claim of
// its own, nested under its parent, so the duplication matrix can hash it.
func TestLocateNestsASharedBlockInsideItsParent(t *testing.T) {
	shared := "the chat form text"
	spans := []Span{
		{Name: "statement", Symbol: "factoryd.checkinStatement", Kind: "builder", Text: "head\n" + shared + "\ntail"},
		{Name: "chat form", Symbol: "writingguide.Form", Kind: "builder", Text: shared},
	}
	claims, err := Locate("head\n"+shared+"\ntail", spans)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims[0].Name != "statement" {
		t.Fatalf("one top claim, got %v", claims)
	}
	if len(claims[0].Within) != 1 || claims[0].Within[0].Name != "chat form" {
		t.Fatalf("the form nests inside the statement, got %v", claims[0].Within)
	}
}
