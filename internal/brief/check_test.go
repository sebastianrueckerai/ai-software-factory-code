package brief_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
)

// briefBriefRefs is a project with cards #2100 and #2101, the document
// docs/plan.md with its heading phase-b, docs/board-cards.md with none,
// and two notes.md.
type briefBriefRefs struct{}

func (briefBriefRefs) Issue(n int) (string, string, bool) {
	switch n {
	case 2100:
		return "Narrow the close refusal to plans that hold criteria", "queued", true
	case 2101:
		return "Change two lines in the runner's build files", "waiting-human", true
	}
	return "", "", false
}

func (briefBriefRefs) Files(path string) []string {
	switch path {
	case "docs/plan.md", "docs/board-cards.md":
		return []string{path}
	case "notes.md":
		return []string{"docs/notes.md", "guide/notes.md"}
	}
	return nil
}

func (briefBriefRefs) Heading(file, id string) bool { return file == "docs/plan.md" && id == "phase-b" }

// SeveralAsks stands for the label model: it holds the two texts of the
// table below that name two things.
func (briefBriefRefs) SeveralAsks(text string) bool {
	return text == "Fund it? Park it?" || text == "The plan finished. No test ran. Settle each one."
}

func (briefBriefRefs) Err() error { return nil }

// Three live titles of the board that a brief must not carry.
const (
	briefTitle2101 = "The two reproducible manifests name the proofs trees: the red goes green and the merge records the six verdicts"
	briefTitle2004 = "The three faults end to end: priced, asked, funded"
	briefTitle2100 = "The doClose refusal narrowed to plans that hold criteria: the review finding answered on branch card/2084"
)

var briefAcceptedBrief = brief.Text{Title: "Narrow the close refusal to plans that hold criteria", Why: "So a plan with no criteria closes without a waiver.",
	Summary: "The console refuses to close a plan while criteria are open. This card limits the refusal to plans that hold criteria. A test closes a plan with none and one with two."}

// The brief check refuses a brief of an agent's writing for each defect it
// knows, naming what it found so the writer can correct it, and accepts the
// near misses beside each rule: a quoted error, a fence, a code span, a
// resolvable reference, and a human's own issue, which it never rewrites.
func TestTheBriefCheckRefusesEachDefectAndAcceptsItsNearMiss(t *testing.T) {
	with := func(f func(*brief.Text)) brief.Text {
		b := briefAcceptedBrief
		f(&b)
		return b
	}
	titled := func(title string) brief.Text { return with(func(b *brief.Text) { b.Title = title }) }
	for _, tc := range []struct {
		name  string
		b     brief.Text
		job   brief.Job
		names string // a word of the refusal that names the defect; "" for none
	}{
		{"a title over 70 runes", titled(briefTitle2101), brief.Work, "70"},
		{"an empty title", titled(" "), brief.Work, "title"},
		{"a line number in the text", with(func(b *brief.Text) { b.Body = "Fix the date bug near line 88 of `due.go`." }), brief.Work, "line 88"},
		{"a value of a test named like a line, and the way out", with(func(b *brief.Text) { b.Body = "The parse fails with Line 5 and a reason." }), brief.Work, "quote a value in backticks"},
		{"a #N in the title", titled("Change two lines after #2100 merges"), brief.Work, "#2100"},
		{"a camelCase word in the title", titled(briefTitle2100), brief.Work, "doClose"},
		{"an ask of two questions", titled("Fund it? Park it?"), brief.Ask, "question"},
		{"no why line", with(func(b *brief.Text) { b.Why = "" }), brief.Work, "why"},
		{"no summary", with(func(b *brief.Text) { b.Summary = "" }), brief.Work, "summary"},
		{"a #N that is no card", with(func(b *brief.Text) { b.Summary = "The review finding on #2084 asks for it." }), brief.Work, "#2084"},
		{"a link to no document", with(func(b *brief.Text) { b.Body = "Read [the plan](docs/gone.md) first." }), brief.Work, "docs/gone.md"},
		{"a link to no heading", with(func(b *brief.Text) { b.Summary = "It follows [the goals](docs/board-cards.md#5-goals)." }), brief.Work, "5-goals"},
		{"a label of another document", with(func(b *brief.Text) { b.Summary = "Phase B of the plan narrows the refusal." }), brief.Work, "Phase B"},
		{"a branch in the text", with(func(b *brief.Text) { b.Body = "The work sits on branch card/2084." }), brief.Work, "card/2084"},

		{"the work brief", briefAcceptedBrief, brief.Work, ""},
		{"a line number in a quoted error", with(func(b *brief.Text) {
			b.Body = "The build stops with `due.go:88: undefined: zone`, and the first line of the log names it."
		}), brief.Work, ""},
		{"a log in a fence", with(func(b *brief.Text) {
			b.Body = "The run's log:\n\n```\nFAIL #999 on factory/t-0a1b2c3d4e5f\nsee [x](docs/none.md)\n```\n\nFix it."
		}), brief.Work, ""},
		{"a value of a test in backticks", with(func(b *brief.Text) { b.Body = "The parse fails with `ParseError{Line: 5}` and a reason." }), brief.Work, ""},
		{"code in the text", with(func(b *brief.Text) {
			b.Summary = "It runs `go test -run #999` and keeps `[x](docs/none.md)` as a sample."
		}), brief.Work, ""},
		{"a link to a code file", with(func(b *brief.Text) { b.Body = "Add the index in [store.go](internal/factoryd/store.go)." }), brief.Work, ""},
		{"an ask that is a question", brief.Text{Title: "Add 2.00 EUR to fix the 8 open review findings, or end the card?",
			Why: "It spent 4.00 of 4.00 EUR in 3 sessions."}, brief.Ask, ""},
		{"references that resolve", brief.Text{Title: "Change two lines in the runner's build files", Why: "Agents may not push to workflow folders.",
			Summary: "This part of [Phase B](docs/plan.md#phase-b) needs a human. Wait for #2100 to merge first, then #2101 closes. See [the plan](docs/plan.md).",
			Body:    "The pull request github.com/o/r/pull/5 shows the change."}, brief.Work, ""},
		{"a human's text as written", brief.Text{Title: "Fix the cache", Why: "So the board loads.",
			Body: "Like #2084 did on branch card/2084, see [the plan](docs/gone.md) and fault 3, near line 88."}, brief.HumanIssue, ""},
	} {
		got := brief.Check(tc.b, tc.job, briefBriefRefs{})
		if tc.names == "" {
			if len(got) != 0 {
				t.Errorf("%s: refused %q, want it accepted", tc.name, got)
			}
			continue
		}
		if !slices.ContainsFunc(got, func(l string) bool { return strings.Contains(strings.ToLower(l), strings.ToLower(tc.names)) }) {
			t.Errorf("%s: refused %q, want a line naming %q", tc.name, got, tc.names)
		}
	}
}

// briefFailedRefs is briefBriefRefs whose read of a reference failed.
type briefFailedRefs struct {
	briefBriefRefs
	err error
}

func (r briefFailedRefs) Err() error { return r.err }

// The door refuses a writer's brief with brief.Check's lines until its third try, which files it
// unchecked. A read that failed fails the tries before the last and marks the last, and a title
// no issue carries is refused on every try.
func TestTheDoorFilesAnUncheckedBriefOnItsThirdTry(t *testing.T) {
	type verdict struct {
		unchecked bool
		refused   []string
		err       error
	}
	admit := func(b brief.Text, refs brief.RefResolver, try int) verdict {
		unchecked, refused, err := brief.Admit(b, brief.Work, refs, try)
		return verdict{unchecked, refused, err}
	}
	bad := brief.Text{Title: briefTitle2100}
	read := errors.New("forgejo: 502")
	untitled := briefAcceptedBrief
	untitled.Title = ""
	long := briefAcceptedBrief
	long.Title = strings.Repeat("Narrow it ", 26)
	for _, tc := range []struct {
		name string
		got  verdict
		want verdict
	}{
		{"the first try", admit(bad, briefBriefRefs{}, 1), verdict{refused: brief.Check(bad, brief.Work, briefBriefRefs{})}},
		{"the third try", admit(bad, briefBriefRefs{}, brief.Tries), verdict{unchecked: true}},
		{"the accepted brief", admit(briefAcceptedBrief, briefBriefRefs{}, 1), verdict{}},
		{"a failed read", admit(briefAcceptedBrief, briefFailedRefs{err: read}, 2), verdict{err: read}},
		{"a failed read on the third try", admit(briefAcceptedBrief, briefFailedRefs{err: read}, brief.Tries), verdict{unchecked: true}},
		{"no title on the third try", admit(untitled, briefBriefRefs{}, brief.Tries), verdict{refused: []string{"The title is empty. Write it in 1 to 70 characters."}}},
		{"a title of 260 characters on the third try", admit(long, briefBriefRefs{}, brief.Tries), verdict{refused: brief.Check(long, brief.Work, briefBriefRefs{})}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, tc.got, tc.want)
		}
	}
}
