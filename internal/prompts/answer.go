package prompts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// AnswerToolName is the forced answer tool's name.
const AnswerToolName = "answer"

// answerDescription is every answer tool's description: what the step
// answers is its fields'.
const answerDescription = "Your answer: one JSON object as this tool's arguments."

var answers struct {
	limits map[string]int
	types  map[string]answerType
}

type answerType struct {
	want reflect.Type
	tool Tool
}

// RegisterLimit names a bound the parser also uses, so a schema and its
// parser share one constant. It panics on a duplicate name.
func RegisterLimit(name string, n int) {
	registry.Lock()
	defer registry.Unlock()
	if _, ok := answers.limits[name]; ok {
		panic("prompts: limit " + name + " is registered twice")
	}
	if answers.limits == nil {
		answers.limits = map[string]int{}
	}
	answers.limits[name] = n
}

// RegisterAnswer names a struct type as a step's answer, as a profile's
// answer field does. It panics on a duplicate name, a type AnswerTool
// refuses, or a Faults method that is not func(any) []Fault, which the
// answer's check would pass over.
func RegisterAnswer[T any](name string) {
	if m, ok := reflect.TypeFor[T]().MethodByName("Faults"); ok && m.Type != reflect.TypeFor[func(T, any) []Fault]() {
		panic("prompts: answer " + name + " has Faults of type " + m.Type.String() + ", not func(any) []Fault")
	}
	tool := AnswerTool(reflect.TypeFor[T]())
	registry.Lock()
	defer registry.Unlock()
	if _, ok := answers.types[name]; ok {
		panic("prompts: answer " + name + " is registered twice")
	}
	if answers.types == nil {
		answers.types = map[string]answerType{}
	}
	answers.types[name] = answerType{reflect.TypeFor[T](), tool}
}

// answerOf is the registered answer type name names.
func answerOf(name string) (answerType, bool) {
	registry.Lock()
	defer registry.Unlock()
	a, ok := answers.types[name]
	return a, ok
}

// AnswerTool derives the forced answer tool of struct type t. It panics on a
// pointer, map, interface or untagged exported field. Fields are required unless omitempty.
//
//	json:"name,omitempty"  the property name, and optional
//	desc:"..."             the property's description
//	line:"title"           the description, a card line of writingguide: title, why, summary, brief or rung
//	enum:"a,b"             a closed string set
//	max:"limit"            string: maxLength, slice: maxItems, the registered limit's value
//	accept:"limit"         string with max: the most characters Check passes as it is, in
//	                       place of Slack(max); the schema the model sees keeps max
//	item:"limit"           slice of string: maxLength of each element
//	pattern:"re"           string: the regular expression it matches
func AnswerTool(t reflect.Type) Tool {
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("prompts: answer type %s is no struct", t))
	}
	accept := map[string]int{}
	tool := Tool{Name: AnswerToolName, Description: answerDescription, Parameters: objectSchema(t, t.String(), "", accept)}
	if len(accept) > 0 {
		tool.accept = accept
	}
	return tool
}

// objectSchema is struct type t's object schema at property path path
// (WithEnum's form), each accept tag recorded in accept; where names t in a
// panic.
func objectSchema(t reflect.Type, where, path string, accept map[string]int) map[string]any {
	props := map[string]any{}
	var required []string
	var fields func(t reflect.Type)
	fields = func(t reflect.Type) {
		for i := range t.NumField() {
			f := t.Field(i)
			tag, tagged := f.Tag.Lookup("json")
			switch {
			case f.Anonymous && !tagged && f.Type.Kind() == reflect.Struct:
				fields(f.Type)
				continue
			case !f.IsExported() || tag == "-":
				continue
			case !tagged:
				panic(fmt.Sprintf("prompts: answer type %s field %s has no json tag", where, f.Name))
			}
			name, opts, _ := strings.Cut(tag, ",")
			if name == "" {
				panic(fmt.Sprintf("prompts: answer type %s field %s names no property in its json tag", where, f.Name))
			}
			props[name] = fieldSchema(f, where+"."+f.Name, at(path, name), accept)
			if !slices.Contains(strings.Split(opts, ","), "omitempty") {
				required = append(required, name)
			}
		}
	}
	fields(t)
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// fieldSchema is field f's schema under its tags; where names it in a panic.
func fieldSchema(f reflect.StructField, where, path string, accept map[string]int) map[string]any {
	s := valueSchema(f.Type, where, path, accept)
	if d := f.Tag.Get("desc"); d != "" {
		s["description"] = d
	}
	if l := f.Tag.Get("line"); l != "" {
		line, ok := cardLines[l]
		if !ok {
			panic(fmt.Sprintf("prompts: answer type %s names card line %s, which writingguide lacks", where, l))
		}
		s["description"] = line
	}
	target := s
	if f.Type.Kind() == reflect.Slice {
		target = s["items"].(map[string]any)
	}
	if e, ok := f.Tag.Lookup("enum"); ok {
		if target["type"] != "string" {
			panic(fmt.Sprintf("prompts: answer type %s: enum on a %s", where, f.Type))
		}
		target["enum"] = strings.Split(e, ",")
	}
	if m := f.Tag.Get("max"); m != "" {
		switch f.Type.Kind() {
		case reflect.String:
			s["maxLength"] = limit(m, where)
		case reflect.Slice:
			s["maxItems"] = limit(m, where)
		default:
			panic(fmt.Sprintf("prompts: answer type %s: max on a %s", where, f.Type))
		}
	}
	if m := f.Tag.Get("item"); m != "" {
		if f.Type.Kind() != reflect.Slice || f.Type.Elem().Kind() != reflect.String {
			panic(fmt.Sprintf("prompts: answer type %s: item on a %s, not a slice of string", where, f.Type))
		}
		target["maxLength"] = limit(m, where)
	}
	if p := f.Tag.Get("pattern"); p != "" {
		if f.Type.Kind() != reflect.String {
			panic(fmt.Sprintf("prompts: answer type %s: pattern on a %s", where, f.Type))
		}
		s["pattern"] = regexp.MustCompile(p).String()
	}
	if a := f.Tag.Get("accept"); a != "" {
		if s["maxLength"] == nil {
			panic(fmt.Sprintf("prompts: answer type %s: accept on a %s without max", where, f.Type))
		}
		accept[path] = limit(a, where)
	}
	return s
}

// cardLines are the card lines a line tag names.
var cardLines = map[string]string{"title": writingguide.TitleLine, "why": writingguide.WhyLine,
	"summary": writingguide.SummaryLine, "brief": writingguide.CardBriefLine, "rung": writingguide.RungLine}

// valueSchema is the schema of a value of type t at path; where names it in a panic.
func valueSchema(t reflect.Type, where, path string, accept map[string]int) map[string]any {
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": valueSchema(t.Elem(), where, path, accept)}
	case reflect.Struct:
		return objectSchema(t, where, path, accept)
	}
	panic(fmt.Sprintf("prompts: answer type %s is a %s, which a schema cannot close", where, t.Kind()))
}

// limit is the registered limit name names.
func limit(name, where string) int {
	registry.Lock()
	defer registry.Unlock()
	n, ok := answers.limits[name]
	if !ok {
		panic(fmt.Sprintf("prompts: answer type %s names limit %s, which no RegisterLimit named", where, name))
	}
	return n
}

// WithEnum returns a copy with the closed set of field replaced, for a set
// that depends on the call (the check-in's decisions). field is a property
// path, items' properties by a dot ("findings.verdict"). An empty set drops
// the field, which no value could fill. It panics on a field the schema
// lacks.
func (t Tool) WithEnum(field string, values []string) Tool {
	t.Parameters = clone(t.Parameters).(map[string]any)
	parent, s := t.Parameters, t.Parameters
	path := strings.Split(field, ".")
	for i, name := range path {
		if s["type"] == "array" {
			s = s["items"].(map[string]any)
		}
		props, _ := s["properties"].(map[string]any)
		next, ok := props[name].(map[string]any)
		if !ok {
			panic(fmt.Sprintf("prompts: answer tool has no field %s", field))
		}
		if i < len(path)-1 {
			s = next
			continue
		}
		parent, s = s, next
	}
	last := path[len(path)-1]
	if len(values) == 0 {
		delete(parent["properties"].(map[string]any), last)
		if required, ok := parent["required"].([]string); ok {
			parent["required"] = slices.DeleteFunc(required, func(n string) bool { return n == last })
		}
		return t
	}
	if s["type"] == "array" {
		s = s["items"].(map[string]any)
	}
	s["enum"] = slices.Clone(values)
	return t
}

// clone copies the maps and slices of a schema value, so a copy's edit
// leaves the original whole.
func clone(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := maps.Clone(x)
		for k, e := range out {
			out[k] = clone(e)
		}
		return out
	case []any:
		out := slices.Clone(x)
		for i, e := range out {
			out[i] = clone(e)
		}
		return out
	case []string:
		return slices.Clone(x)
	}
	return v
}

// Slack is the most characters or items a value capped at n holds and
// still passes as it is: a tenth over the cap.
func Slack(n int) int { return n + n/10 }

// Fault is one refusal line of an answer; Long marks a text past its
// cap, the one fault a cut fixes. Field is the path of the one text a
// fault of form lies in, which a narrow call rewrites alone, "" for a
// fault of the answer; Facts are what that call needs, beside the text,
// to keep its meaning.
type Fault struct {
	Line  string
	Long  bool
	Field string
	Facts map[string]any
}

// Check reads args, the arguments a model answered t with, against t's
// schema: every required field present and a required text not blank,
// every enum, maxLength and maxItems kept up to Slack (a text up to its
// accept bound where its field has one), no field the schema lacks. An
// optional field left empty is absent. An unknown key one
// letter from exactly one missing required key is taken as that key.
// With cut, a text past its bound is cut at its cap (cutWords) instead of
// a fault. It returns the arguments with those repairs, one
// fault per line and one line per repair.
func (t Tool) Check(args []byte, cut bool) ([]byte, []Fault, []string) {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return args, []Fault{{Line: "not one JSON object: " + err.Error()}}, nil
	}
	if dec.More() {
		return args, []Fault{{Line: "not one JSON object: text after it"}}, nil
	}
	c := &checker{cut: cut, accept: t.accept}
	c.object("", t.Parameters, v)
	fixed, err := json.Marshal(v)
	if err != nil {
		return args, []Fault{{Line: "not one JSON object: " + err.Error()}}, nil
	}
	return fixed, c.faults, c.repairs
}

// checker walks an answer against its schema.
type checker struct {
	cut     bool
	accept  map[string]int
	faults  []Fault
	repairs []string
}

func (c *checker) fault(format string, a ...any) {
	c.faults = append(c.faults, Fault{Line: fmt.Sprintf(format, a...)})
}

// object checks obj against object schema s at path.
func (c *checker) object(path string, s map[string]any, obj map[string]any) {
	props, _ := s["properties"].(map[string]any)
	required, _ := s["required"].([]string)
	var missing []string
	for _, name := range required {
		if obj[name] == nil {
			missing = append(missing, name)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		if _, ok := props[key]; ok {
			continue
		}
		near := slices.DeleteFunc(slices.Clone(missing), func(m string) bool { return !oneEdit(key, m) })
		if len(near) != 1 {
			c.fault("unknown field %q", at(path, key))
			continue
		}
		obj[near[0]] = obj[key]
		delete(obj, key)
		missing = slices.DeleteFunc(missing, func(m string) bool { return m == near[0] })
		c.repairs = append(c.repairs, at(path, key)+" renamed to "+at(path, near[0]))
	}
	for _, name := range slices.Sorted(maps.Keys(props)) {
		v, req := obj[name], slices.Contains(required, name)
		switch {
		case v == nil && req:
			c.fault("%s: empty", at(path, name))
		case v == nil || !req && empty(v):
		default:
			obj[name] = c.value(at(path, name), props[name].(map[string]any), v)
		}
	}
}

// value checks v against schema s at path and returns it, cut when the
// checker cuts.
func (c *checker) value(path string, s map[string]any, v any) any {
	switch s["type"] {
	case "string":
		str, ok := v.(string)
		switch {
		case !ok:
			c.fault("%s: not a string", path)
		case strings.TrimSpace(str) == "":
			c.fault("%s: empty", path)
		case s["enum"] != nil && !slices.Contains(s["enum"].([]string), str):
			c.fault("%s: %s is not one of %s", path, str, strings.Join(s["enum"].([]string), ", "))
		case s["pattern"] != nil && !regexp.MustCompile(s["pattern"].(string)).MatchString(str):
			c.fault("%s: %q does not match %s", path, str, s["pattern"])
		case s["maxLength"] != nil:
			limit := s["maxLength"].(int)
			bound := Slack(limit)
			if a, ok := c.accept[index.ReplaceAllString(path, "")]; ok {
				bound = a
			}
			if n := utf8.RuneCountInString(str); n > bound {
				if c.cut {
					c.repairs = append(c.repairs, fmt.Sprintf("%s cut at %d characters", path, limit))
					return cutWords(str, limit)
				}
				c.faults = append(c.faults, Fault{Line: fmt.Sprintf("%s: %d characters, at most %d", path, n, limit), Long: true, Field: path})
			}
		}
	case "array":
		list, ok := v.([]any)
		if !ok {
			c.fault("%s: not a list", path)
			return v
		}
		if limit, ok := s["maxItems"].(int); ok && len(list) > Slack(limit) {
			c.fault("%s: %d items, at most %d", path, len(list), limit)
		}
		for i, e := range list {
			list[i] = c.value(fmt.Sprintf("%s[%d]", path, i), s["items"].(map[string]any), e)
		}
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			c.fault("%s: not an object", path)
			return v
		}
		c.object(path, s, obj)
	case "integer":
		if n, ok := v.(json.Number); !ok || strings.ContainsAny(string(n), ".eE") {
			c.fault("%s: not an integer", path)
		}
	case "number":
		if _, ok := v.(json.Number); !ok {
			c.fault("%s: not a number", path)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			c.fault("%s: not true or false", path)
		}
	}
	return v
}

// index is a list index in a checked value's path, which accept's paths lack.
var index = regexp.MustCompile(`\[\d+\]`)

// at is key's path under path.
func at(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// empty: v is an empty text or list.
func empty(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	}
	return false
}

// oneEdit: a and b differ by at most one letter added, dropped or changed.
func oneEdit(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	switch {
	case i == len(a):
		return true
	case len(a) == len(b):
		return a[i+1:] == b[i+1:]
	}
	return a[i:] == b[i+1:]
}

// cutWords is s, trimmed, cut to at most n characters: at its last word
// boundary in the cap's second half, else at n.
func cutWords(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	cut := n
	for i := n; i > n/2; i-- {
		if unicode.IsSpace(r[i]) {
			cut = i
			break
		}
	}
	return strings.TrimRightFunc(string(r[:cut]), unicode.IsSpace)
}
