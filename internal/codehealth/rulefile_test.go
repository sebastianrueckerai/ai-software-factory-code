package codehealth_test

import (
	"reflect"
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
