package codehealth_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

func decision() codehealth.Decision {
	return codehealth.Decision{Number: 7, Title: "Imports run  one way: down!", Date: time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC),
		DecidedBy: "human", Situation: "S.", Decision: "D."}
}

func TestDecisionPath(t *testing.T) {
	d := decision()
	if got, want := codehealth.DecisionPath(d), "architecture/decisions/0007-imports-run-one-way-down.md"; got != want {
		t.Fatalf("DecisionPath = %q, want %q", got, want)
	}
	d.Number, d.Title = 12, "  --Äb"+strings.Repeat("x", 80)
	// "b" then 80 x make 81 characters, cut to 60
	if got, want := codehealth.DecisionPath(d), "architecture/decisions/0012-b"+strings.Repeat("x", 59)+".md"; got != want {
		t.Fatalf("DecisionPath = %q, want %q", got, want)
	}
	d.Title = strings.Repeat("a", 59) + " b"
	if got, want := codehealth.DecisionPath(d), "architecture/decisions/0012-"+strings.Repeat("a", 59)+".md"; got != want {
		t.Fatalf("a cut that ends on a hyphen: DecisionPath = %q, want %q", got, want)
	}
}

func TestDecisionFile(t *testing.T) {
	d := decision()
	d.Case, d.Rules = "case-9", "- a: b"
	want := "# 0007. Imports run  one way: down!\n\nDate: 2026-12-09\nDecided by: a human\nCase: case-9\n\n## Situation\n\nS.\n\n## Decision\n\nD.\n\n## Rules\n\n- a: b\n"
	if got := codehealth.DecisionFile(d); got != want {
		t.Fatalf("DecisionFile =\n%q\nwant\n%q", got, want)
	}
	d.Case, d.Rules, d.DecidedBy = "", "", "architect"
	want = "# 0007. Imports run  one way: down!\n\nDate: 2026-12-09\nDecided by: the architect\nCase: none\n\n## Situation\n\nS.\n\n## Decision\n\nD.\n\n## Rules\n\nNo rule changed.\n"
	if got := codehealth.DecisionFile(d); got != want {
		t.Fatalf("DecisionFile =\n%q\nwant\n%q", got, want)
	}
	d.Number = 0
	want = "# NNNN. Imports run  one way: down!\n\nDate: 2026-12-09\nDecided by: the architect\nCase: none\n\n## Situation\n\nS.\n\n## Decision\n\nD.\n\n## Rules\n\nNo rule changed.\n"
	if got := codehealth.DecisionFile(d); got != want {
		t.Fatalf("a record with no number yet: DecisionFile =\n%q\nwant\n%q", got, want)
	}
}

func TestDecisionValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*codehealth.Decision)
		want   string
	}{
		"valid":                {func(*codehealth.Decision) {}, ""},
		"an architect decides": {func(d *codehealth.Decision) { d.DecidedBy = "architect" }, ""},
		"another decider":      {func(d *codehealth.Decision) { d.DecidedBy = "robot" }, "decided by"},
		"no title":             {func(d *codehealth.Decision) { d.Title = " " }, "title"},
		"no situation":         {func(d *codehealth.Decision) { d.Situation = "" }, "situation"},
		"no decision":          {func(d *codehealth.Decision) { d.Decision = "" }, "decision text"},
		"number 0":             {func(d *codehealth.Decision) { d.Number = 0 }, "number"},
	} {
		t.Run(name, func(t *testing.T) {
			d := decision()
			tc.change(&d)
			err := d.Validate()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Validate = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTheRecordsOnDiskAreWellFormed(t *testing.T) {
	files, err := filepath.Glob("../../architecture/decisions/*.md")
	if err != nil || len(files) < 3 {
		t.Fatalf("records = %v, %v, want at least three", files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if want := "# " + filepath.Base(f)[:4] + ". "; !strings.HasPrefix(text, want) {
			t.Errorf("%s: the first line does not start with %q", f, want)
		}
		for _, h := range []string{"\n## Situation\n", "\n## Decision\n", "\n## Rules\n"} {
			if !strings.Contains(text, h) {
				t.Errorf("%s: no heading %q", f, strings.TrimSpace(h))
			}
		}
	}
}
