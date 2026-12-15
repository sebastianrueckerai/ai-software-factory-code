package prompts

import (
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

// testWriting is the forms line and chat, L and H.
var testWriting = writing{Form: func(name string) (string, bool) {
	text, ok := map[string]string{"line": "L", "chat": "H"}[name]
	return text, ok
}}

const validProfile = `step: x
purpose: review
reader: human
forms: [line]
chunks: [c]
paragraph: p
facts: test-join
answer: answer-test
tools:
  builtin: []
  gateway: []
  chat: []
agents_md: false
budget_words: 10
`

func init() {
	RegisterFacts("test-join", func(string) (string, error) { return "F", nil })
}

// A session carries the forms, the chunks and the paragraph as its system
// prompt and the facts as its first turn; a direct call sends both, in that
// order. The profile's answer gives the Prompt its forced tool, and facts of
// the wrong type are refused.
func TestBuildJoinsInFixedOrder(t *testing.T) {
	c, err := load(fstest.MapFS{
		"profiles/x.yaml": {Data: []byte(validProfile)},
		"chunks/c.md":     {Data: []byte("C\n")},
		"steps/p.md":      {Data: []byte("P\n")},
	}, testWriting)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.build("x", "facts")
	if err != nil {
		t.Fatal(err)
	}
	if p.Standing() != "L\n\nC\n\nP" || p.Facts() != "F" || p.Text() != "L\n\nC\n\nP\n\nF" {
		t.Errorf("Standing, Facts, Text = %q, %q, %q; want L C P, F, L C P F", p.Standing(), p.Facts(), p.Text())
	}
	if tool, ok := p.Answer(); !ok || tool.Name != AnswerToolName || p.AnswerType() != reflect.TypeFor[verdictAnswer]() {
		t.Errorf("Answer = %v, %v and AnswerType %v, want the verdict answer", tool, ok, p.AnswerType())
	}
	if _, err := c.build("x", 5); err == nil || !strings.Contains(err.Error(), "int") {
		t.Errorf("build with int facts = %v, want the type refused", err)
	}
}
