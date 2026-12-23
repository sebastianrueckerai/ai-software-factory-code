package cardfaces_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// A digest's answer is named as the small model's, and the lines of its
// code blocks that the file does not hold are counted as its own.
func TestADigestAnswerNamesTheModelAndCountsTheCodeItWrote(t *testing.T) {
	const label = "internal/server/boards.go at main"
	file := "func readJSON(r *http.Request, v any) error {\n\treturn json.NewDecoder(r.Body).Decode(v)\n}\n"
	rewrite := "Here is `readJSON` as it should look:\n```go\nfunc readJSON(r *http.Request, v any) error {\n\tdec := json.NewDecoder(r.Body)\n\tdec.DisallowUnknownFields()\n\treturn dec.Decode(v)\n}\n```"
	if got, want := cardfaces.DigestAnswer(label, file, rewrite),
		"A small model's answer to the ask about internal/server/boards.go at main, not its text: "+rewrite+
			"\n(3 of the 4 lines in its code blocks are not in internal/server/boards.go at main: the model wrote them. Read the lines themselves for the text.)"; got != want {
		t.Errorf("a rewrite:\n got %q\nwant %q", got, want)
	}
	quote := "It decodes the body:\n```\n    return json.NewDecoder(r.Body).Decode(v)\n// ...\n```"
	if got, want := cardfaces.DigestAnswer(label, file, quote),
		"A small model's answer to the ask about internal/server/boards.go at main, not its text: "+quote; got != want {
		t.Errorf("a quote:\n got %q\nwant %q", got, want)
	}
}
