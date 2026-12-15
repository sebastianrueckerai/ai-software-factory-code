package prompts

import (
	"reflect"
	"strings"
	"testing"
)

type verdictAnswer struct {
	Verdict string       `json:"verdict" enum:"clear,suspect" desc:"suspect when an agent must not act on the issue"`
	Reasons []string     `json:"reasons" max:"answerTestReasons" item:"answerTestReason" desc:"one line each"`
	Items   []verdictRef `json:"items,omitempty"`
}

type verdictRef struct {
	ID string `json:"id"`
}

func init() {
	RegisterLimit("answerTestReasons", 5)
	RegisterLimit("answerTestReason", 200)
	RegisterAnswer[verdictAnswer]("answer-test")
}

func lines(faults []Fault) []string {
	out := []string{}
	for _, f := range faults {
		out = append(out, f.Line)
	}
	return out
}

// A model's answer is refused for each field that breaks its schema, one
// fault per field; values at their cap and a tenth over still pass.
func TestCheckNamesEachFault(t *testing.T) {
	tool := AnswerTool(reflect.TypeFor[verdictAnswer]())
	for name, c := range map[string]struct {
		args string
		want []string
	}{
		"fits":           {`{"verdict":"clear","reasons":["x","` + strings.Repeat("a", 220) + `","x","x","x"]}`, []string{}},
		"an enum miss":   {`{"verdict":"maybe","reasons":[]}`, []string{"verdict: maybe is not one of clear, suspect"}},
		"blank":          {`{"verdict":"  ","reasons":["x"]}`, []string{"verdict: empty"}},
		"unknown":        {`{"verdict":"clear","reasons":["x"],"extra":1}`, []string{`unknown field "extra"`}},
		"six items":      {`{"verdict":"clear","reasons":["a","b","c","d","e","f"]}`, []string{"reasons: 6 items, at most 5"}},
		"a long item":    {`{"verdict":"clear","reasons":["` + strings.Repeat("a", 221) + `"]}`, []string{"reasons[0]: 221 characters, at most 200"}},
		"a nested fault": {`{"verdict":"clear","reasons":["x"],"items":[{"id":""}]}`, []string{"items[0].id: empty"}},
		"two faults":     {`{"verdict":3}`, []string{"reasons: empty", "verdict: not a string"}},
	} {
		_, faults, _ := tool.Check([]byte(c.args), false)
		if got := lines(faults); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: faults = %q, want %q", name, got, c.want)
		}
	}
}

// Check repairs what needs no second model call: an unknown key one letter
// from the one missing key, and with cut a text past its cap, cut at a word
// boundary. 50 words of 4 letters cut at 200 keep the first 40.
func TestCheckRepairsWithoutAModel(t *testing.T) {
	tool := AnswerTool(reflect.TypeFor[verdictAnswer]())
	fixed, faults, repairs := tool.Check([]byte(`{"verdict":"clear","reasones":["no link"]}`), false)
	if len(faults) != 0 || string(fixed) != `{"reasons":["no link"],"verdict":"clear"}` || len(repairs) != 1 {
		t.Errorf("rename = %s, %q, %q; want reasons with no fault", fixed, lines(faults), repairs)
	}
	args := `{"verdict":"clear","reasons":["` + strings.Repeat("word ", 50) + `"]}`
	fixed, faults, repairs = tool.Check([]byte(args), true)
	if want := `{"reasons":["` + strings.TrimSpace(strings.Repeat("word ", 40)) + `"],"verdict":"clear"}`; len(faults) != 0 || string(fixed) != want || len(repairs) != 1 {
		t.Errorf("cut = %s, %q, %q; want the first 40 words", fixed, lines(faults), repairs)
	}
	if _, faults, _ := tool.Check([]byte(args), false); len(faults) != 1 || !faults[0].Long {
		t.Errorf("no cut: faults = %+v, want one long text", faults)
	}
}
