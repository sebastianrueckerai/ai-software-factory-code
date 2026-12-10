package prompts

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type verdictAnswer struct {
	Verdict string   `json:"verdict" enum:"clear,suspect" desc:"suspect when an agent must not act on the issue"`
	Reasons []string `json:"reasons" max:"answerTestReasons" item:"answerTestReason" desc:"one line each"`
	Note    string   `json:"note,omitempty" pattern:"^[a-z]+$"`
}

type acceptItem struct {
	Label string `json:"label" max:"answerTestName" accept:"answerTestNameAccept"`
}

type acceptAnswer struct {
	Name  string       `json:"name" max:"answerTestName" accept:"answerTestNameAccept"`
	Items []acceptItem `json:"items"`
}

type kindsBase struct {
	Step string `json:"step"`
}

type kindsItem struct {
	ID   string `json:"id"`
	Seen bool   `json:"seen,omitempty"`
}

type kindsAnswer struct {
	kindsBase
	N      int         `json:"n"`
	Share  float64     `json:"share,omitempty"`
	Items  []kindsItem `json:"items,omitempty"`
	Inner  kindsItem   `json:"inner"`
	hidden string
}

func init() {
	RegisterLimit("answerTestReasons", 5)
	RegisterLimit("answerTestReason", 200)
	RegisterLimit("answerTestName", 10)
	RegisterLimit("answerTestNameAccept", 15)
	RegisterAnswer[verdictAnswer]("answer-test")
}

// A tagged struct becomes a closed object schema: the fields without
// omitempty required, the enum, the description, the pattern and the
// registered limits where the tags name them.
func TestAnswerToolSchema(t *testing.T) {
	got := AnswerTool(reflect.TypeFor[verdictAnswer]())
	want := Tool{Name: "answer", Description: "Your answer: one JSON object as this tool's arguments.", Parameters: map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"verdict", "reasons"},
		"properties": map[string]any{
			"verdict": map[string]any{"type": "string", "enum": []string{"clear", "suspect"}, "description": "suspect when an agent must not act on the issue"},
			"reasons": map[string]any{"type": "array", "items": map[string]any{"type": "string", "maxLength": 200}, "maxItems": 5, "description": "one line each"},
			"note":    map[string]any{"type": "string", "pattern": "^[a-z]+$"},
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AnswerTool =\n%#v\nwant\n%#v", got, want)
	}
}

// An embedded struct's fields join the object, a nested struct and a slice
// of structs are closed objects of their own, and an unexported field is
// none of the schema's.
func TestAnswerToolKinds(t *testing.T) {
	item := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id"},
		"properties": map[string]any{"id": map[string]any{"type": "string"}, "seen": map[string]any{"type": "boolean"}}}
	want := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"step", "n", "inner"},
		"properties": map[string]any{
			"step":  map[string]any{"type": "string"},
			"n":     map[string]any{"type": "integer"},
			"share": map[string]any{"type": "number"},
			"items": map[string]any{"type": "array", "items": item},
			"inner": item,
		}}
	if got := AnswerTool(reflect.TypeFor[kindsAnswer]()).Parameters; !reflect.DeepEqual(got, want) {
		t.Errorf("AnswerTool's parameters =\n%#v\nwant\n%#v", got, want)
	}
}

// panicOf is what f panics with, "" when it returns.
func panicOf(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

// A field a schema cannot close panics, naming the field.
func TestAnswerToolRefusesWhatItCannotExpress(t *testing.T) {
	type pointer struct {
		Ref *string `json:"ref"`
	}
	type mapped struct {
		Counts map[string]int `json:"counts"`
	}
	type untagged struct {
		Verdict string
	}
	type unbounded struct {
		Name string `json:"name" accept:"answerTestNameAccept"`
	}
	for name, c := range map[string]struct {
		typ  reflect.Type
		want string
	}{
		"a pointer":          {reflect.TypeFor[pointer](), "prompts: answer type prompts.pointer.Ref is a ptr, which a schema cannot close"},
		"a map":              {reflect.TypeFor[mapped](), "prompts: answer type prompts.mapped.Counts is a map, which a schema cannot close"},
		"an untagged field":  {reflect.TypeFor[untagged](), "prompts: answer type prompts.untagged field Verdict has no json tag"},
		"accept without max": {reflect.TypeFor[unbounded](), "prompts: answer type prompts.unbounded.Name: accept on a string without max"},
	} {
		if got := panicOf(func() { AnswerTool(c.typ) }); got != c.want {
			t.Errorf("%s: AnswerTool panics with %q, want %q", name, got, c.want)
		}
	}
}

// WithEnum sets one field's closed set on a copy, through a slice's items
// too, and an empty set drops the field; the original stays as it was.
func TestWithEnumReplacesOneSet(t *testing.T) {
	base := AnswerTool(reflect.TypeFor[kindsAnswer]())
	step := base.WithEnum("step", []string{"plan", "build"})
	if got := step.Parameters["properties"].(map[string]any)["step"]; !reflect.DeepEqual(got, map[string]any{"type": "string", "enum": []string{"plan", "build"}}) {
		t.Errorf("step = %v, want its enum", got)
	}
	ids := base.WithEnum("items.id", []string{"a", "b"})
	item := ids.Parameters["properties"].(map[string]any)["items"].(map[string]any)["items"].(map[string]any)
	if got := item["properties"].(map[string]any)["id"]; !reflect.DeepEqual(got, map[string]any{"type": "string", "enum": []string{"a", "b"}}) {
		t.Errorf("items.id = %v, want its enum", got)
	}
	dropped := base.WithEnum("inner.id", nil)
	inner := dropped.Parameters["properties"].(map[string]any)["inner"].(map[string]any)
	if _, ok := inner["properties"].(map[string]any)["id"]; ok || !reflect.DeepEqual(inner["required"], []string{}) {
		t.Errorf("inner after an empty set = %v, want no id and nothing required", inner)
	}
	if !reflect.DeepEqual(base, AnswerTool(reflect.TypeFor[kindsAnswer]())) {
		t.Error("WithEnum changed the tool it copied")
	}
	if got := panicOf(func() { base.WithEnum("missing", []string{"x"}) }); got != "prompts: answer tool has no field missing" {
		t.Errorf("an unknown field panics with %q", got)
	}
}

func TestRegisterLimitDuplicatePanics(t *testing.T) {
	if got := panicOf(func() { RegisterLimit("answerTestReasons", 6) }); got != "prompts: limit answerTestReasons is registered twice" {
		t.Errorf("a second answerTestReasons panics with %q", got)
	}
	if got := panicOf(func() { RegisterAnswer[verdictAnswer]("answer-test") }); got != "prompts: answer answer-test is registered twice" {
		t.Errorf("a second answer-test panics with %q", got)
	}
}

// A profile's answer gives its Prompt the registered tool and type; a name
// no RegisterAnswer named fails the build.
func TestBuildCarriesTheAnswerTool(t *testing.T) {
	profile := strings.Replace(validProfile, `answer: ""`, "answer: answer-test", 1)
	c, err := load(profileFS(profile), testWriting)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.build("x", nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := p.Answer()
	if !ok || !reflect.DeepEqual(tool, AnswerTool(reflect.TypeFor[verdictAnswer]())) || p.AnswerType() != reflect.TypeFor[verdictAnswer]() {
		t.Errorf("Answer = %v, %v and AnswerType %v, want the verdict answer", tool, ok, p.AnswerType())
	}
	c, err = load(profileFS(strings.Replace(validProfile, `answer: ""`, "answer: nothing", 1)), testWriting)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.build("x", nil); err == nil || err.Error() != "step x: answer nothing is not a registered answer type: call prompts.RegisterAnswer beside the step's call" {
		t.Errorf("build = %v, want the unregistered answer named", err)
	}
	if _, ok := (Prompt{}).Answer(); ok {
		t.Error("a prompt with no answer type has one")
	}
}

// lines are the refusal lines of faults.
func lines(faults []Fault) []string {
	out := []string{}
	for _, f := range faults {
		out = append(out, f.Line)
	}
	return out
}

// The check names each fault on its own line: a value outside its enum, a missing or blank
// required field, an unknown field, a list or text a tenth over its cap, a pattern mismatch and
// a wrong kind. An empty optional field is no fault, and reasons at their cap still pass.
func TestCheckNamesEachFault(t *testing.T) {
	tool := AnswerTool(reflect.TypeFor[verdictAnswer]())
	long := strings.Repeat("a", 221)
	for name, c := range map[string]struct {
		args string
		want []string
	}{
		"fits":              {`{"verdict":"clear","reasons":["x","` + strings.Repeat("a", 220) + `","x","x","x"]}`, []string{}},
		"an enum miss":      {`{"verdict":"maybe","reasons":[]}`, []string{"verdict: maybe is not one of clear, suspect"}},
		"missing":           {`{"reasons":["x"]}`, []string{"verdict: empty"}},
		"blank":             {`{"verdict":"  ","reasons":["x"]}`, []string{"verdict: empty"}},
		"unknown":           {`{"verdict":"clear","reasons":["x"],"extra":1}`, []string{`unknown field "extra"`}},
		"six items":         {`{"verdict":"clear","reasons":["a","b","c","d","e","f"]}`, []string{"reasons: 6 items, at most 5"}},
		"a long item":       {`{"verdict":"clear","reasons":["x","` + long + `"]}`, []string{"reasons[1]: 221 characters, at most 200"}},
		"a number":          {`{"verdict":3,"reasons":["x"]}`, []string{"verdict: not a string"}},
		"an empty optional": {`{"verdict":"clear","reasons":["x"],"note":""}`, []string{}},
		"a pattern miss":    {`{"verdict":"clear","reasons":["x"],"note":"Ab"}`, []string{`note: "Ab" does not match ^[a-z]+$`}},
		"no object":         {`["clear"]`, []string{"not one JSON object: json: cannot unmarshal array into Go value of type map[string]interface {}"}},
	} {
		_, faults, _ := tool.Check([]byte(c.args), false)
		if got := lines(faults); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: faults = %q, want %q", name, got, c.want)
		}
	}
	nested := AnswerTool(reflect.TypeFor[kindsAnswer]())
	_, faults, _ := nested.Check([]byte(`{"step":"s","n":1.5,"inner":{"id":""},"items":[{"id":"a","sene":true}]}`), false)
	if got, want := lines(faults), []string{"inner.id: empty", `unknown field "items[0].sene"`, "n: not an integer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("nested faults = %q, want %q", got, want)
	}
}

// An unknown key one letter from exactly one missing required key is
// taken as that key, a repair without a call; with two such keys it stays
// unknown.
func TestCheckRenamesAKeyOneLetterFromOneMissingKey(t *testing.T) {
	tool := AnswerTool(reflect.TypeFor[verdictAnswer]())
	fixed, faults, repairs := tool.Check([]byte(`{"verdict":"clear","reasones":["no link"]}`), false)
	if len(faults) != 0 || string(fixed) != `{"reasons":["no link"],"verdict":"clear"}` || !reflect.DeepEqual(repairs, []string{"reasones renamed to reasons"}) {
		t.Errorf("check = %s, %q, %q; want reasons with no fault", fixed, lines(faults), repairs)
	}
	type twin struct {
		Reasons []string `json:"reasons"`
		Reasins []string `json:"reasins"`
	}
	_, faults, repairs = AnswerTool(reflect.TypeFor[twin]()).Check([]byte(`{"reasns":["x"]}`), false)
	if got, want := lines(faults), []string{`unknown field "reasns"`, "reasins: empty", "reasons: empty"}; !reflect.DeepEqual(got, want) || len(repairs) != 0 {
		t.Errorf("faults = %q, repairs %q; want reasns unknown and both missing", got, repairs)
	}
}

// With cut, a text past its cap is cut at the cap at a word boundary: 50
// words of 4 letters cut at 200 keep the first 40, 199 characters.
func TestCheckCutsALongTextAtAWordBoundary(t *testing.T) {
	tool := AnswerTool(reflect.TypeFor[verdictAnswer]())
	args := `{"verdict":"clear","reasons":["` + strings.Repeat("word ", 50) + `"]}`
	fixed, faults, repairs := tool.Check([]byte(args), true)
	want := `{"reasons":["` + strings.TrimSpace(strings.Repeat("word ", 40)) + `"],"verdict":"clear"}`
	if len(faults) != 0 || string(fixed) != want || !reflect.DeepEqual(repairs, []string{"reasons[0] cut at 200 characters"}) {
		t.Errorf("cut = %s, %q, %q; want the first 40 words", fixed, lines(faults), repairs)
	}
	if _, faults, _ := tool.Check([]byte(args), false); len(faults) != 1 || !faults[0].Long {
		t.Errorf("faults = %+v, want one long text", faults)
	}
}

// A cut backs off to a word boundary only within the cap's second half. Leading blanks are no
// boundary, and a short first word does not leave the first word alone.
func TestCheckCutsAtTheCapWithNoBoundaryInItsSecondHalf(t *testing.T) {
	tool := AnswerTool(reflect.TypeFor[verdictAnswer]())
	for in, want := range map[string]string{
		"   " + strings.Repeat("a", 250):   strings.Repeat("a", 200),
		"word " + strings.Repeat("a", 250): "word " + strings.Repeat("a", 195),
	} {
		fixed, faults, _ := tool.Check([]byte(`{"verdict":"clear","reasons":["`+in+`"]}`), true)
		if got := `{"reasons":["` + want + `"],"verdict":"clear"}`; len(faults) != 0 || string(fixed) != got {
			t.Errorf("cut of %d characters = %s, %q; want %s", len(in), fixed, lines(faults), got)
		}
	}
}

// An accept tag replaces a text's slack with its own bound, in a list's
// objects too, while the schema keeps showing the cap: 15 characters pass
// as they are against a cap of 10, 16 are refused naming the cap, and a cut
// cuts at the cap.
func TestCheckHoldsAnAcceptTaggedTextToItsBound(t *testing.T) {
	tool := AnswerTool(reflect.TypeFor[acceptAnswer]())
	if b, _ := json.Marshal(tool.Parameters); strings.Contains(string(b), "15") || !strings.Contains(string(b), `"maxLength":10`) {
		t.Errorf("schema = %s, want the cap 10 alone", b)
	}
	fifteen, sixteen := strings.Repeat("a", 15), "abcdefgh abcdefg"
	ok := `{"items":[{"label":"` + fifteen + `"}],"name":"` + fifteen + `"}`
	if fixed, faults, _ := tool.Check([]byte(ok), false); len(faults) != 0 || string(fixed) != ok {
		t.Errorf("15 characters = %s, %q; want them as they are", fixed, lines(faults))
	}
	long := `{"items":[{"label":"` + sixteen + `"}],"name":"` + sixteen + `"}`
	if _, faults, _ := tool.Check([]byte(long), false); !reflect.DeepEqual(lines(faults), []string{"items[0].label: 16 characters, at most 10", "name: 16 characters, at most 10"}) {
		t.Errorf("16 characters = %q, want both refused", lines(faults))
	}
	if fixed, faults, _ := tool.Check([]byte(long), true); len(faults) != 0 || string(fixed) != `{"items":[{"label":"abcdefgh"}],"name":"abcdefgh"}` {
		t.Errorf("cut = %s, %q; want each cut at the cap's word boundary", fixed, lines(faults))
	}
}
