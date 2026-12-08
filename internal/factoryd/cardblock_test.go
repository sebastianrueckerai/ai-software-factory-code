package factoryd

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestParseCardReadsEveryKeyAndReturnsTheRest(t *testing.T) {
	text := "Fix the rounding.\n\n```card\nsize: medium\nbudget_eur: 3.5\nrung: frontier\nrung_reason: It crosses the money path.\n" +
		"image: go\ncarry_pr: 9\nroadmap_item: 276\nrefile_of: 41\nships: C20\nships_clauses: 3, 1, 3\ndirectories: internal/a, cmd/b\n```\n\nMore text."
	got, rest, err := ParseCard(text)
	if err != nil {
		t.Fatal(err)
	}
	want := CardFields{Size: "medium", BudgetEUR: 3.5, Rung: "frontier", RungReason: "It crosses the money path.", Image: "go", CarryPR: 9,
		RoadmapItem: 276, RefileOf: 41, ShipsRuling: "C20", ShipsClauses: []int{1, 3}, Directories: []string{"internal/a", "cmd/b"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %+v, want %+v", got, want)
	}
	if rest != "Fix the rounding.\n\nMore text." {
		t.Errorf("rest = %q", rest)
	}
}

func TestParseCardNeedsNoBlock(t *testing.T) {
	text := "Size: large\nImage: go\nThe body names internal/factoryd."
	got, rest, err := ParseCard(text)
	if err != nil || !reflect.DeepEqual(got, CardFields{}) || rest != text {
		t.Errorf("got %+v, %q, %v: a line outside the block is prose", got, rest, err)
	}
}

func TestParseCardRefusesWhatItCannotRead(t *testing.T) {
	for _, tc := range []struct{ name, text, state, action string }{
		{"unknown key", "```card\nsizee: small\n```", "the key `sizee`", "the keys are size, budget_eur"},
		{"repeat", "```card\nsize: small\nsize: large\n```", "sets `size` twice", "Keep one line"},
		{"no colon", "```card\nsmall\n```", `the line "small"`, "`key: value`"},
		{"empty value", "```card\nimage:\n```", "`image` has no value", "Give it a value"},
		{"bad budget", "```card\nbudget_eur: 0\n```", `"0"`, "above 0"},
		{"bad number", "```card\ncarry_pr: #9\n```", `"#9"`, "number alone"},
		{"bad clauses", "```card\nships: C1\nships_clauses: 1,x\n```", `"1,x"`, "1-based"},
		{"empty directory", "```card\ndirectories: a,,b\n```", "empty entry", "`dir, dir`"},
		{"never closes", "```card\nsize: small\n", "never closes", "three backticks"},
		{"two blocks", "```card\nsize: small\n```\n\n```card\nrung: cheap\n```", "two card blocks", "Keep one block"},
	} {
		_, _, err := ParseCard(tc.text)
		ce, ok := err.(*CardError)
		if !ok {
			t.Errorf("%s: err = %v, want a CardError", tc.name, err)
			continue
		}
		if !strings.Contains(ce.State, tc.state) || !strings.Contains(ce.Action, tc.action) {
			t.Errorf("%s: state %q action %q, want %q and %q", tc.name, ce.State, ce.Action, tc.state, tc.action)
		}
	}
}

func TestCardFieldsValidate(t *testing.T) {
	pins := map[string]policy.ImagePin{"go": {}, "node": {}}
	for _, tc := range []struct {
		name string
		f    CardFields
		want string
	}{
		{"fine", CardFields{Size: "small", Rung: "cheap", RungReason: "x", Image: "go", RoadmapItem: 1, RefileOf: 2, ShipsRuling: "C20"}, ""},
		{"size", CardFields{Size: "huge"}, `"huge"`},
		{"rung", CardFields{Rung: "big", RungReason: "x"}, "`cheap` or `frontier`"},
		{"rung without reason", CardFields{Rung: "cheap"}, "gives no reason"},
		{"reason without rung", CardFields{RungReason: "x"}, "no rung"},
		{"refile without item", CardFields{RefileOf: 2}, "names none"},
		{"lower case ruling", CardFields{ShipsRuling: "c20"}, "no design decision's id"},
		{"clauses without ruling", CardFields{ShipsClauses: []int{1}}, "no design decision"},
		{"unpinned image", CardFields{Image: "rust"}, "its images are go, node"},
	} {
		err := tc.f.Validate(pins)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	if err := (CardFields{Image: "go"}).Validate(nil); err == nil || !strings.Contains(err.Error(), "pins no sandbox images") {
		t.Errorf("no pins: err = %v", err)
	}
}

func TestCardTextRoundTrips(t *testing.T) {
	f := CardFields{Size: "large", BudgetEUR: 12, RungReason: "", Directories: []string{"a"}, ShipsRuling: "C2", ShipsClauses: []int{2, 4}}
	text := CardText("Body.", f)
	if want := "Body.\n\n```card\nsize: large\nbudget_eur: 12\nships: C2\nships_clauses: 2, 4\ndirectories: a\n```"; text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	got, rest, err := ParseCard(text)
	if err != nil || !reflect.DeepEqual(got, f) || rest != "Body." {
		t.Errorf("got %+v, %q, %v", got, rest, err)
	}
	if CardText("Body.", CardFields{}) != "Body." {
		t.Error("no fields add nothing")
	}
}

func blk(lines ...string) string { return "\n\n```card\n" + strings.Join(lines, "\n") + "\n```" }
