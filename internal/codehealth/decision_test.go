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
	d.Replaces = 3
	want := "# 0007. Imports run  one way: down!\n\nDate: 2026-12-09\nDecided by: a human\nCase: case-9\nReplaces: 0003\n\n## Situation\n\nS.\n\n## Decision\n\nD.\n\n## Rules\n\n- a: b\n"
	if got := codehealth.DecisionFile(d); got != want {
		t.Fatalf("DecisionFile =\n%q\nwant\n%q", got, want)
	}
	d.Case, d.Rules, d.Replaces, d.DecidedBy = "", "", 0, "architect"
	want = "# 0007. Imports run  one way: down!\n\nDate: 2026-12-09\nDecided by: the architect\nCase: none\nReplaces: none\n\n## Situation\n\nS.\n\n## Decision\n\nD.\n\n## Rules\n\nNo rule changed.\n"
	if got := codehealth.DecisionFile(d); got != want {
		t.Fatalf("DecisionFile =\n%q\nwant\n%q", got, want)
	}
}

func TestParseDecisionHeadReadsWhatDecisionFileWrote(t *testing.T) {
	d := decision()
	head := strings.Join(strings.SplitAfter(codehealth.DecisionFile(d), "\n")[:6], "")
	n, title, date, ok := codehealth.ParseDecisionHead(filepath.Base(codehealth.DecisionPath(d)), head)
	if !ok || n != 7 || title != d.Title || !date.Equal(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("ParseDecisionHead = %d %q %v %v", n, title, date, ok)
	}
	for name, tc := range map[string]struct{ name, head string }{
		"a number that differs from the name's": {"0008-x.md", head},
		"a name with no number":                 {"notes.md", head},
		"a title line with no number":           {"0007-x.md", "# Title\n\nDate: 2026-12-09\n"},
		"a date that is no date":                {"0007-x.md", "# 0007. T\n\nDate: soon\n"},
		"no date line":                          {"0007-x.md", "# 0007. T\n"},
		"an empty title":                        {"0007-x.md", "# 0007. \n\nDate: 2026-12-09\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, _, ok := codehealth.ParseDecisionHead(tc.name, tc.head); ok {
				t.Fatalf("ParseDecisionHead(%q) ok, want it refused", tc.name)
			}
		})
	}
}

func TestDecisionValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*codehealth.Decision)
		want   string
	}{
		"valid":                {func(*codehealth.Decision) {}, ""},
		"replaces an earlier":  {func(d *codehealth.Decision) { d.Replaces = 6 }, ""},
		"an architect decides": {func(d *codehealth.Decision) { d.DecidedBy = "architect" }, ""},
		"another decider":      {func(d *codehealth.Decision) { d.DecidedBy = "robot" }, "decided by"},
		"no title":             {func(d *codehealth.Decision) { d.Title = " " }, "title"},
		"no situation":         {func(d *codehealth.Decision) { d.Situation = "" }, "situation"},
		"no decision":          {func(d *codehealth.Decision) { d.Decision = "" }, "decision text"},
		"number 0":             {func(d *codehealth.Decision) { d.Number = 0 }, "number"},
		"replaces itself":      {func(d *codehealth.Decision) { d.Replaces = 7 }, "replaces"},
		"replaces a later one": {func(d *codehealth.Decision) { d.Replaces = 8 }, "replaces"},
		"replaces a negative":  {func(d *codehealth.Decision) { d.Replaces = -1 }, "replaces"},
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
		head := strings.Join(strings.SplitAfter(text, "\n")[:6], "")
		if _, _, _, ok := codehealth.ParseDecisionHead(filepath.Base(f), head); !ok {
			t.Errorf("%s: the first lines do not parse: %q", f, head)
		}
		for _, h := range []string{"\n## Situation\n", "\n## Decision\n", "\n## Rules\n"} {
			if !strings.Contains(text, h) {
				t.Errorf("%s: no heading %q", f, strings.TrimSpace(h))
			}
		}
	}
}
