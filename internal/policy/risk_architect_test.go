package policy_test

import (
	"reflect"
	"strings"
	"testing"
)

const architectClasses = "{name: forbidden, outcome: forbidden}, {name: architecture, outcome: architect}, {name: normal, outcome: auto}"

func architectDoc(classes string) string {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	return base + "risk: {classes: [" + classes + `], rules: [{class: forbidden, paths: [".forgejo/**"]}, {class: architecture, paths: ["architecture/**"]}], default: normal}` + "\n" + rest
}

func TestArchitectOutcomeLeavesItsPathsOutOfTheClass(t *testing.T) {
	d, err := Parse([]byte(architectDoc(architectClasses)))
	if err != nil {
		t.Fatal(err)
	}
	changed := []string{"architecture/layers.json", "README.md", ".forgejo/x"}
	if got, want := d.Risk.ArchitectPaths(changed), []string{"architecture/layers.json"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ArchitectPaths = %v, want %v", got, want)
	}
	if c := d.Risk.Classify(changed, 0); c.Class.Name != "forbidden" || !reflect.DeepEqual(c.Paths, []string{".forgejo/x"}) {
		t.Fatalf("mixed change: %+v, want forbidden by .forgejo/x", c)
	}
	if c := d.Risk.Classify([]string{"architecture/layers.json", "architecture/decisions/0001-x.md"}, 0); c.Class.Name != "normal" || len(c.Paths) != 0 {
		t.Fatalf("only architecture paths: %+v, want the default class and no paths", c)
	}
	if got := d.Risk.ArchitectPaths([]string{"README.md"}); len(got) != 0 {
		t.Fatalf("ArchitectPaths(README.md) = %v, want none", got)
	}
}

func TestArchitectOutcomeValidates(t *testing.T) {
	if _, err := Parse([]byte(architectDoc(architectClasses))); err != nil {
		t.Fatalf("Parse: %v, want it accepted", err)
	}
	if _, err := Parse([]byte(architectDoc(strings.Replace(architectClasses, "outcome: architect", "outcome: architects", 1)))); err == nil || !strings.Contains(err.Error(), `has outcome "architects"`) {
		t.Fatalf("unknown outcome: error = %v, want it refused", err)
	}
	d := strings.Replace(architectDoc(architectClasses), "default: normal", "default: architecture", 1)
	if _, err := Parse([]byte(d)); err == nil || !strings.Contains(err.Error(), "must take every other path") {
		t.Fatalf("architect default: error = %v, want it refused", err)
	}
}
