package codehealth_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

// SwitchOff adds the plan root under each rule of off and leaves the rest
// of the file as it was; a file without off gets it last.
func TestSwitchOff(t *testing.T) {
	for name, c := range map[string]struct {
		file  string
		rules []string
		want  string
	}{
		"a file without off": {"{\n  \"engine\": \"internal/factoryd\",\n  \"counted\": [\"Runner\"]\n}\n", []string{"structure/engine-importers"},
			"{\n  \"engine\": \"internal/factoryd\",\n  \"counted\": [\"Runner\"],\n  \"off\": {\n    \"structure/engine-importers\": [\n      \"t-plan\"\n    ]\n  }\n}\n"},
		"an empty off": {"{\n  \"counted\": [\"Runner\", \"PGStore\"],\n  \"off\": {}\n}\n", []string{"all"},
			"{\n  \"counted\": [\"Runner\", \"PGStore\"],\n  \"off\": {\n    \"all\": [\n      \"t-plan\"\n    ]\n  }\n}\n"},
		"another plan holds a rule": {"{\"off\": {\"structure/pg-name\": [\"t-other\"]}, \"words\": \"internal/words\"}", []string{"structure/pg-name", "structure/kernel-imports"},
			"{\"off\": {\n    \"structure/kernel-imports\": [\n      \"t-plan\"\n    ],\n    \"structure/pg-name\": [\n      \"t-other\",\n      \"t-plan\"\n    ]\n  }, \"words\": \"internal/words\"}"},
		"the plan holds the rule already": {"{\"off\": {\"all\": [\"t-plan\"]}}", []string{"all"}, "{\"off\": {\n    \"all\": [\n      \"t-plan\"\n    ]\n  }}"},
		"an empty object":                 {"{}", []string{"all"}, "{\n  \"off\": {\n    \"all\": [\n      \"t-plan\"\n    ]\n  }\n}"},
		"no file":                         {"", []string{"all"}, "{\n  \"off\": {\n    \"all\": [\n      \"t-plan\"\n    ]\n  }\n}\n"},
	} {
		got, err := codehealth.SwitchOff([]byte(c.file), "t-plan", c.rules)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: SwitchOff = %v\n%s\nwant\n%s", name, err, got, c.want)
		}
	}
	if _, err := codehealth.SwitchOff([]byte("[1]"), "t-plan", []string{"all"}); err == nil {
		t.Error("a file that is no object: no error")
	}
	off, err := codehealth.RulesOff([]byte(`{"off": {"structure/a": ["t-1", "t-2"], "all": ["t-2"], "structure/b": []}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := codehealth.HeldBy(off, "t-2"); !reflect.DeepEqual(got, []string{"all", "structure/a"}) {
		t.Errorf("HeldBy = %q", got)
	}
}

// In a rule file that holds its rules, SwitchOff changes the value of off
// alone: RulesOff reads the switch, and no other key changed.
func TestSwitchOffLeavesTheRulesAsTheyWere(t *testing.T) {
	head := "{\n  \"groups\": {\"engine\": [\"internal/factoryd\"], \"off\": [\"internal/off\"]},\n  \"rules\": {\n" +
		"    \"structure/engine-importers\": {\"record\": 1, \"except\": [\"engine\"], \"not\": [\"engine\"], \"says\": \"only the engine imports the engine\", \"action\": \"Move it.\"},\n" +
		"    \"structure/pg-name\": {\"record\": 2}\n  },\n  \"off\": "
	tail := ",\n  \"counted\": [\"Runner\"]\n}\n"
	file := head + "{}" + tail
	got, err := codehealth.SwitchOff([]byte(file), "t-plan", []string{"structure/engine-importers"})
	if want := head + "{\n    \"structure/engine-importers\": [\n      \"t-plan\"\n    ]\n  }" + tail; err != nil || string(got) != want {
		t.Fatalf("SwitchOff = %v\n%s\nwant\n%s", err, got, want)
	}
	off, err := codehealth.RulesOff(got)
	if err != nil || !reflect.DeepEqual(off, map[string][]string{"structure/engine-importers": {"t-plan"}}) {
		t.Errorf("RulesOff = %v, %v", off, err)
	}
	if changed := codehealth.OtherKeysChanged([]byte(file), got); len(changed) != 0 {
		t.Errorf("OtherKeysChanged = %q, want none", changed)
	}
	if changed := codehealth.OtherKeysChanged([]byte(file), []byte(strings.Replace(string(got), `"record": 2`, `"record": 3`, 1))); !reflect.DeepEqual(changed, []string{"rules"}) {
		t.Errorf("OtherKeysChanged after a rule's change = %q, want rules", changed)
	}
}

// SwitchOn removes the plan root from every list of off and a key whose
// list is then empty, and leaves the rest of the file as it was: a file
// whose off holds the root nowhere stays byte for byte.
func TestSwitchOn(t *testing.T) {
	for name, c := range map[string]struct{ file, want string }{
		"another plan shares a rule": {"{\"engine\": \"x\", \"off\": {\"structure/a\": [\"t-plan\", \"t-other\"], \"all\": [\"t-plan\"]}, \"groups\": []}",
			"{\"engine\": \"x\", \"off\": {\n    \"structure/a\": [\n      \"t-other\"\n    ]\n  }, \"groups\": []}"},
		"the plan held the only rule": {"{\"off\": {\"all\": [\"t-plan\"]}}", "{\"off\": {}}"},
		"the plan holds nothing":      {"{\"off\": {\"structure/a\": [\"t-other\"]}}", "{\"off\": {\"structure/a\": [\"t-other\"]}}"},
		"a file without off":          {"{\"engine\": \"x\"}\n", "{\"engine\": \"x\"}\n"},
		"no file":                     {"", ""},
	} {
		got, err := codehealth.SwitchOn([]byte(c.file), "t-plan")
		if err != nil || string(got) != c.want {
			t.Errorf("%s: SwitchOn = %v\n%s\nwant\n%s", name, err, got, c.want)
		}
	}
	if _, err := codehealth.SwitchOn([]byte("[1]"), "t-plan"); err == nil {
		t.Error("a file that is no object: no error")
	}
}
