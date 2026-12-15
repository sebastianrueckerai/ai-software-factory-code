package textutil_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// A result survives the log: its lines are short, what the program
// printed before it is left, another program's markers are not its own,
// and a log without one says so.
func TestAResultRoundTripsThroughThePodsLog(t *testing.T) {
	type result struct {
		Files map[string]string `json:"files"`
		Gone  []string          `json:"gone"`
	}
	r := result{Files: map[string]string{"go.mod": "module m\n\ntoolchain go1.26.11\n", "upstream-files.txt": strings.Repeat("a line\n", 400)}, Gone: []string{"docs/agents/old.md"}}
	enc, err := textutil.EncodeResult("upstream-bump", r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "upstream-bump: result\n") || !strings.HasSuffix(enc, "\nupstream-bump: end\n") {
		t.Fatalf("the markers: %q", enc)
	}
	for _, l := range strings.Split(enc, "\n") {
		if len(l) > 76 {
			t.Fatalf("a line of %d characters: %q", len(l), l)
		}
	}
	var got result
	if err := textutil.DecodeResult("go: downloading golang.org/x/mod v0.43.0\n"+enc, "upstream-bump", &got); err != nil || !reflect.DeepEqual(got, r) {
		t.Errorf("DecodeResult = %+v, %v; want %+v", got, err, r)
	}
	for _, c := range []struct{ log, name string }{
		{"go: downloading golang.org/x/mod v0.43.0\n" + strings.SplitAfter(enc, "\n")[0], "upstream-bump"},
		{enc, "agentdoc"},
	} {
		if err := textutil.DecodeResult(c.log, c.name, &got); err == nil || err.Error() != "the log holds no result between its marker lines" {
			t.Errorf("%s over %.40q: %v", c.name, c.log, err)
		}
	}
}
