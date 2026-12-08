package agentdoc

import (
	"slices"
	"testing"
)

// A name in backticks in a step's own text is known when the request
// carries it: a tool, by its bare name behind opencode's prefix too, a property of a tool's schema, an enum value, or a
// key of a JSON message. A quoted example line, code with a space, a dot
// or a slash, and a span no step text builds are not names.
func TestUnknownNames(t *testing.T) {
	b, err := ParseBody([]byte(`{"model":"m","messages":[
		{"role":"system","content":"x"},
		{"role":"user","content":"{\"case\":{\"money_left\":1},\"steps\":[{\"actor\":\"a\"}]}"}],
		"tools":[{"type":"function","function":{"name":"answer","parameters":{"type":"object",
			"properties":{"decision":{"type":"string","enum":["continue","hand_up"]},
			"verdicts":{"type":"array","items":{"type":"object","properties":{"verdict":{"type":"string"}}}}}}}},
		{"type":"function","function":{"name":"gates","parameters":{"type":"object","properties":{}}}},
		{"type":"function","function":{"name":"factory-tools_file_proofs","parameters":{"type":"object","properties":{}}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	spans := []Span{
		{Symbol: "prompts.Build", Text: "Call `gates` and `file_proofs`. Give `decision`: `continue` or `hand_up`, a `verdict` in `verdicts`.\n" +
			"Read `money_left` of `case` and `actor` of `steps`. Run `go test ./...` on `internal/x.go`.\n" +
			"Write `handover` and `reason`, then `handover` again.\n> `wake` is an example."},
		{Symbol: "factoryd.checkinStatement", Text: "`stranger`"},
	}
	got := UnknownNames(b, spans)
	if want := []string{"handover", "reason"}; !slices.Equal(got, want) {
		t.Errorf("unknown names = %q, want %q", got, want)
	}
}
