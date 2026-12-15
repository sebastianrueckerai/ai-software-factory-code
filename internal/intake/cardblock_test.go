package intake_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// refusalBlock is a card block of lines, after a blank line.
func refusalBlock(lines ...string) string {
	return "\n\n```card\n" + strings.Join(lines, "\n") + "\n```"
}

func TestALineOutsideTheCardBlockIsProse(t *testing.T) {
	text := "Rung: cheap\nImage: go\nThe body names internal/factoryd."
	got, rest, err := factoryd.ParseCard(text)
	if err != nil || !reflect.DeepEqual(got, factoryd.CardFields{}) || rest != text {
		t.Errorf("got %+v, %q, %v: a line outside the block is prose", got, rest, err)
	}
}

func TestParseCardRefusesWhatItCannotReadNamingStateAndAction(t *testing.T) {
	for _, tc := range []struct{ name, text, state, action string }{
		{"unknown key", "```card\nsizee: small\n```", "the key `sizee`", "the keys are budget_eur, rung"},
		{"repeat", "```card\nrung: cheap\nrung: frontier\n```", "sets `rung` twice", "Keep one line"},
		{"no colon", "```card\nsmall\n```", `the line "small"`, "`key: value`"},
		{"empty value", "```card\nimage:\n```", "`image` has no value", "Give it a value"},
		{"bad budget", "```card\nbudget_eur: 0\n```", `"0"`, "above 0"},
		{"bad number", "```card\ncarry_pr: #9\n```", `"#9"`, "number alone"},
		{"bad clauses", "```card\nships: C1\nships_clauses: 1,x\n```", `"1,x"`, "1-based"},
		{"empty directory", "```card\ndirectories: a,,b\n```", "empty entry", "`dir, dir`"},
		{"never closes", "```card\nrung: cheap\n", "never closes", "three backticks"},
		{"two blocks", "```card\nrung: cheap\n```\n\n```card\nrung: cheap\n```", "two card blocks", "Keep one block"},
	} {
		_, _, err := factoryd.ParseCard(tc.text)
		ce, ok := err.(*factoryd.CardError)
		if !ok {
			t.Errorf("%s: err = %v, want a CardError", tc.name, err)
			continue
		}
		if !strings.Contains(ce.State, tc.state) || !strings.Contains(ce.Action, tc.action) {
			t.Errorf("%s: state %q action %q, want %q and %q", tc.name, ce.State, ce.Action, tc.state, tc.action)
		}
		if factoryd.CardOf(tc.text).Rung != "" {
			t.Errorf("%s: CardOf of a text that does not parse has fields", tc.name)
		}
	}
}

func TestValidateRefusesAFieldNoCardTakes(t *testing.T) {
	pins := map[string]policy.ImagePin{"go": {}, "node": {}}
	for _, tc := range []struct {
		name string
		f    factoryd.CardFields
		want string
	}{
		{"fine", factoryd.CardFields{Rung: "cheap", RungReason: "x", Image: "go", RoadmapItem: 1, RefileOf: 2, ShipsRuling: "C20"}, ""},
		{"rung", factoryd.CardFields{Rung: "big", RungReason: "x"}, "`cheap` or `frontier`"},
		{"rung without reason", factoryd.CardFields{Rung: "cheap"}, "gives no reason"},
		{"reason without rung", factoryd.CardFields{RungReason: "x"}, "no rung"},
		{"refile without item", factoryd.CardFields{RefileOf: 2}, "names none"},
		{"lower case ruling", factoryd.CardFields{ShipsRuling: "c20"}, "no design decision's id"},
		{"clauses without ruling", factoryd.CardFields{ShipsClauses: []int{1}}, "no design decision"},
		{"unpinned image", factoryd.CardFields{Image: "rust"}, "its images are go, node"},
	} {
		err := tc.f.Validate(pins)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	if err := (factoryd.CardFields{Image: "go"}).Validate(nil); err == nil || !strings.Contains(err.Error(), "pins no sandbox images") {
		t.Errorf("no pins: err = %v", err)
	}
}
