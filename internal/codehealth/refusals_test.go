package codehealth_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

func refusal(rule, text string) codehealth.StructureRefusal {
	return codehealth.StructureRefusal{Rule: rule, Text: text}
}

// A refusal is the line of a structure rule and the indented lines of its
// places that follow it.
func TestStructureRefusalsReadsTheRuleProgramsLines(t *testing.T) {
	long := "structure/r: " + strings.Repeat("x", 600)
	wide := "structure/r: " + strings.Repeat("é", 300)
	for name, c := range map[string]struct {
		out  string
		want []codehealth.StructureRefusal
	}{
		"plain line":  {"ok\nstructure/engine-importers: cmd/x imports internal/factoryd\nFAIL\n", []codehealth.StructureRefusal{refusal("structure/engine-importers", "structure/engine-importers: cmd/x imports internal/factoryd")}},
		"CI stamp":    {"2026-12-18T10:00:00.1234567Z structure/layers2: a imports b\r\n", []codehealth.StructureRefusal{refusal("structure/layers2", "structure/layers2: a imports b")}},
		"colour":      {"\x1b[31mstructure/x-y: bad\x1b[0m\n", []codehealth.StructureRefusal{refusal("structure/x-y", "structure/x-y: bad")}},
		"doubled":     {"structure/a: one\nstructure/a: one\nstructure/a: two\n", []codehealth.StructureRefusal{refusal("structure/a", "structure/a: one"), refusal("structure/a", "structure/a: two")}},
		"only a word": {"structure/engine-importers passed\nsee structure/a: b\nstructure/a:b\nStructure/a: c\n", nil},
		"none":        {"", nil},
		"cut":         {long, []codehealth.StructureRefusal{refusal("structure/r", long[:500])}},
		"cut by rune": {wide, []codehealth.StructureRefusal{refusal("structure/r", wide[:499])}},
		"places": {"ok\nstructure/a: s (decision 0001). Act.\n  p imports q\n  r imports s\nfailed: layers\n  later\n",
			[]codehealth.StructureRefusal{refusal("structure/a", "structure/a: s (decision 0001). Act.\n  p imports q\n  r imports s")}},
		"places with CI stamps": {"2026-12-18T10:00:00.1Z structure/a: s\r\n2026-12-18T10:00:00.2Z   p imports q\r\n",
			[]codehealth.StructureRefusal{refusal("structure/a", "structure/a: s\n  p imports q")}},
		"places of two rules": {"structure/a: s\n  p\nstructure/b: t\n  q\n  r\n",
			[]codehealth.StructureRefusal{refusal("structure/a", "structure/a: s\n  p"), refusal("structure/b", "structure/b: t\n  q\n  r")}},
		"places of another rule": {"  stray\nrule/exact-model-name: x\n  a.go:3 names \"y\"\nstructure/a: s\n  p\n",
			[]codehealth.StructureRefusal{refusal("structure/a", "structure/a: s\n  p")}},
		"a refusal twice": {"structure/a: s\n  p\nstructure/a: s\n  p\nstructure/a: s\n  q\n",
			[]codehealth.StructureRefusal{refusal("structure/a", "structure/a: s\n  p"), refusal("structure/a", "structure/a: s\n  q")}},
		"places cut": {"structure/r: s\n  " + strings.Repeat("x", 600), []codehealth.StructureRefusal{refusal("structure/r", ("structure/r: s\n  " + strings.Repeat("x", 600))[:500])}},
	} {
		if got := codehealth.StructureRefusals(c.out); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	if !utf8.ValidString(codehealth.StructureRefusals(wide)[0].Text) {
		t.Error("the cut text is not valid UTF-8")
	}
}

// The refusals of a session are those of its last check, one for each rule:
// a later check that passes leaves none, and a later check that fails
// leaves its own.
func TestSessionRefusalsAreThoseOfTheLastCheck(t *testing.T) {
	var s codehealth.SessionRefusals
	s.Check("structure/a: first\nstructure/b: only\nstructure/a: again", true)
	want := []codehealth.StructureRefusal{refusal("structure/a", "structure/a: first"), refusal("structure/b", "structure/b: only")}
	if got := s.Refusals(); !reflect.DeepEqual(got, want) {
		t.Errorf("after one failed check: got %q, want %q", got, want)
	}
	s.Check("", false)
	if got := s.Refusals(); len(got) != 0 {
		t.Errorf("after a check that passed: got %q, want none", got)
	}
	s.Check("structure/b: only", true)
	s.Check("structure/a: second", true)
	want = []codehealth.StructureRefusal{refusal("structure/a", "structure/a: second")}
	if got := s.Refusals(); !reflect.DeepEqual(got, want) {
		t.Errorf("after two failed checks: got %q, want %q", got, want)
	}
}

// t1 meets a and b in its first session, a again in its second, and a in CI at c1 (twice read) and c2: a has 2 session
// rows and 2 CI rows, so 2 attempts ended with it refused, and b 1.
// t2 meets a once. A row of Nov 30 and a row of another repository stay out of the window.
func TestRefusalsAreCountedForTheTaskAndForTheRule(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	a, b := refusal("structure/a", "structure/a: x"), refusal("structure/b", "structure/b: y")
	add := func(task, repo, source, commit string, d int, rs ...codehealth.StructureRefusal) {
		t.Helper()
		if err := s.AddRefusals(ctx, task, repo, source, commit, at(12, d), rs); err != nil {
			t.Fatal(err)
		}
	}
	add("t1", "sf/code", "session", "", 10, a, b)
	add("t1", "sf/code", "session", "", 11, a)
	add("t1", "sf/code", "ci", "c1", 12, a)
	add("t1", "sf/code", "ci", "c1", 12, a)
	add("t1", "sf/code", "ci", "c2", 13, a)
	add("t2", "sf/code", "session", "", 14, a)
	add("t3", "sf/other", "session", "", 14, a)
	if err := s.AddRefusals(ctx, "t4", "sf/code", "session", "", at(11, 30), []codehealth.StructureRefusal{b}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		task, rule string
		want       int
	}{{"t1", a.Rule, 2}, {"t1", b.Rule, 1}, {"t2", a.Rule, 1}, {"t2", b.Rule, 0}} {
		if n, err := s.RefusalCount(ctx, c.task, c.rule); err != nil || n != c.want {
			t.Errorf("%s %s: %d, %v, want %d", c.task, c.rule, n, err, c.want)
		}
	}
	got, err := s.RefusalsByRule(ctx, "sf/code", winFrom, winTo)
	want := []codehealth.RuleCount{{Rule: a.Rule, Cards: 2, Refusals: 5}, {Rule: b.Rule, Cards: 1, Refusals: 1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("by rule: %+v, %v, want %+v", got, err, want)
	}
}

func TestStatsDetailOfTheWholeRepositoryNamesTheRefusedRules(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	for i, task := range []string{"t1", "t2", "t3"} {
		if err := s.AddRefusals(ctx, task, "sf/code", "session", "", at(12, 3+i), []codehealth.StructureRefusal{refusal("structure/a", "structure/a: x")}); err != nil {
			t.Fatal(err)
		}
	}
	wantStats(t, s, ".", true, ".: 62 changes in 6 commits in 28 days\nrefused cards in 28 days: structure/a 3")
	if v, _ := stats(t, s, "sf/code", "a/x.go", true); strings.Contains(v, "refused") {
		t.Errorf("a file's detail names the rules: %s", v)
	}
}

// t1 meets b, then a with four texts (x twice): its rules are b then a,
// and the newest three distinct texts of a are y, x, w in the order met.
func TestATasksRulesAndItsNewestRefusalTexts(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	add := func(d int, rs ...codehealth.StructureRefusal) {
		t.Helper()
		if err := s.AddRefusals(ctx, "t1", "sf/code", "session", "", at(12, d), rs); err != nil {
			t.Fatal(err)
		}
	}
	add(1, refusal("structure/b", "structure/b: b"))
	add(2, refusal("structure/a", "structure/a: v"))
	add(3, refusal("structure/a", "structure/a: x"))
	add(4, refusal("structure/a", "structure/a: y"))
	add(5, refusal("structure/a", "structure/a: x"))
	add(6, refusal("structure/a", "structure/a: w"))
	if got, err := s.TaskRules(ctx, "t1"); err != nil || !reflect.DeepEqual(got, []string{"structure/b", "structure/a"}) {
		t.Errorf("rules: %q, %v", got, err)
	}
	want := []string{"structure/a: y", "structure/a: x", "structure/a: w"}
	if got, err := s.RefusalTexts(ctx, "t1", "structure/a", 3); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("texts: %q, %v, want %q", got, err, want)
	}
	if got, err := s.RefusalTexts(ctx, "t2", "structure/a", 3); err != nil || len(got) != 0 {
		t.Errorf("another task's texts: %q, %v", got, err)
	}
}

// The lines of several refusals of one rule: its line once and each place
// once, in the order they come.
func TestRefusalLinesNameEachLineOnce(t *testing.T) {
	got := codehealth.RefusalLines([]string{"structure/a: s\n  p\n  q", "structure/a: s\n  q\n  r", "structure/a: t\n  p"})
	if want := []string{"structure/a: s", "  p", "  q", "  r", "structure/a: t"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RefusalLines = %q, want %q", got, want)
	}
}
