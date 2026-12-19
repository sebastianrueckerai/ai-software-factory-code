package codehealth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// OffKey is the key of a rule file that switches structure rules off:
// each key a rule's name or all, each value the plan roots that hold it
// off.
const OffKey = "off"

// RulesOff is the object off of rule file b; none for a file without it.
func RulesOff(b []byte) (map[string][]string, error) {
	var f struct {
		Off map[string][]string `json:"off"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("the rule file: %w", err)
	}
	return f.Off, nil
}

// RuleNames are the names of the rules of rule file b, sorted. A file
// without the object rules is an error.
func RuleNames(b []byte) ([]string, error) {
	var f struct {
		Rules map[string]json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Rules == nil {
		return nil, errors.New("it holds no object rules")
	}
	return slices.Sorted(maps.Keys(f.Rules)), nil
}

// HeldBy are the rules of off that root holds off, sorted.
func HeldBy(off map[string][]string, root string) []string {
	var out []string
	for rule, roots := range off {
		if slices.Contains(roots, root) {
			out = append(out, rule)
		}
	}
	slices.Sort(out)
	return out
}

// SwitchOff is rule file b with root added under each of rules in its
// object off, the rest of the file as it was. A file without off gets it
// as its last key; an empty file is one object with off alone.
func SwitchOff(b []byte, root string, rules []string) ([]byte, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		b = []byte("{}\n")
	}
	off, err := RulesOff(b)
	if err != nil {
		return nil, err
	}
	if off == nil {
		off = map[string][]string{}
	}
	for _, rule := range rules {
		if !slices.Contains(off[rule], root) {
			off[rule] = append(off[rule], root)
		}
	}
	value, err := json.MarshalIndent(off, "  ", "  ")
	if err != nil {
		return nil, err
	}
	start, end, err := offSpan(b)
	if err != nil {
		return nil, err
	}
	if start < 0 {
		// no key off: it goes in before the object's closing brace
		last := bytes.LastIndexByte(b, '}')
		head := bytes.TrimRight(b[:last], " \t\r\n")
		sep := ",\n  "
		if bytes.HasSuffix(head, []byte("{")) {
			sep = "\n  "
		}
		return slices.Concat(head, []byte(sep+`"`+OffKey+`": `), value, []byte("\n"), b[last:]), nil
	}
	return slices.Concat(b[:start], value, b[end:]), nil
}

// SwitchOn is rule file b with root removed from every list of its object
// off, and a key whose list is then empty removed, the rest of the file
// as it was. A file whose off holds root nowhere comes back as it was.
func SwitchOn(b []byte, root string) ([]byte, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return b, nil
	}
	off, err := RulesOff(b)
	if err != nil {
		return nil, err
	}
	if len(HeldBy(off, root)) == 0 {
		return b, nil
	}
	for rule, roots := range off {
		if off[rule] = slices.DeleteFunc(roots, func(r string) bool { return r == root }); len(off[rule]) == 0 {
			delete(off, rule)
		}
	}
	value, err := json.MarshalIndent(off, "  ", "  ")
	if err != nil {
		return nil, err
	}
	start, end, err := offSpan(b)
	if err != nil {
		return nil, err
	}
	return slices.Concat(b[:start], value, b[end:]), nil
}

// offSpan is where the value of the top-level key off sits in b, -1 for a
// file without it.
func offSpan(b []byte) (start, end int, err error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return 0, 0, errors.New("the rule file is no JSON object")
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, 0, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return 0, 0, err
		}
		if key == OffKey {
			end := int(dec.InputOffset())
			return end - len(raw), end, nil
		}
	}
	if _, err := dec.Token(); err != nil && err != io.EOF {
		return 0, 0, err
	}
	return -1, -1, nil
}

// Hold is one entry of off: a plan root that holds a rule off.
type Hold struct{ Rule, Root string }

// OffChange is what head does to the object off of base: the holds it adds
// and those it removes, by rule and root.
func OffChange(base, head map[string][]string) (added, removed []Hold) {
	diff := func(a, b map[string][]string) []Hold {
		var out []Hold
		for _, rule := range slices.Sorted(maps.Keys(a)) {
			for _, root := range a[rule] {
				if !slices.Contains(b[rule], root) {
					out = append(out, Hold{rule, root})
				}
			}
		}
		return out
	}
	return diff(head, base), diff(base, head)
}

// OtherKeysChanged are the top-level keys besides off whose values head
// changes from base, sorted: keys a file lacks count as changed.
func OtherKeysChanged(base, head []byte) []string {
	keys := func(b []byte) map[string]string {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(b, &m)
		out := map[string]string{}
		for k, v := range m {
			var c bytes.Buffer
			if json.Compact(&c, v) == nil {
				out[k] = c.String()
			}
		}
		delete(out, OffKey)
		return out
	}
	a, b := keys(base), keys(head)
	var out []string
	for k := range a {
		if b[k] != a[k] {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
