package digest_test

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

var briefAcceptedBrief = factoryd.BriefText{Title: "Narrow the close refusal to plans that hold criteria", Why: "So a plan with no criteria closes without a waiver.",
	Summary: "The console refuses to close a plan while criteria are open. This card limits the refusal to plans that hold criteria. A test closes a plan with none and one with two."}

func TestTheBriefCheckNamesEachDefectOfABrief(t *testing.T) {
	with := func(f func(*factoryd.BriefText)) factoryd.BriefText {
		b := briefAcceptedBrief
		f(&b)
		return b
	}
	titled := func(title string) factoryd.BriefText { return with(func(b *factoryd.BriefText) { b.Title = title }) }
	const why = "The why line gives the reason in one sentence: who needs this, or which problem it removes."
	const summary = "The summary says what gets built, what it changes and how it is checked, under 600 characters."
	label := func(x string) string {
		return "'" + x + "' names a part of a document. Link it as [words](path#heading), or say what it is."
	}
	for _, tc := range []struct {
		name string
		b    factoryd.BriefText
		job  factoryd.BriefJob
		want string
	}{
		{"a title over 70 runes", titled(briefTitle2101), factoryd.BriefWork, "The title has 111 characters. Keep it under 70."},
		{"a line number in the text", with(func(b *factoryd.BriefText) { b.Body = "Fix the date bug near line 88 of `due.go`." }), factoryd.BriefWork,
			`The text names "line 88". Lines move with a merge. Name the function or the type.`},
		{"a line number after a file in the summary", with(func(b *factoryd.BriefText) { b.Summary = "It fixes the zone read at due.go:88. A test checks it." }), factoryd.BriefWork,
			`The text names "due.go:88". Lines move with a merge. Name the function or the type.`},
		{"a second title over 70 runes", titled(briefTitle2100), factoryd.BriefWork, "The title has 105 characters. Keep it under 70."},
		{"an ask over 110 runes", titled(briefTitle2101), factoryd.BriefAsk, "The ask has 111 characters. Keep it under 110."},
		{"a human's title over 70 runes", titled(briefTitle2101), factoryd.BriefHumanIssue, "The title has 111 characters. Keep it under 70."},
		{"a title on two lines", titled("Narrow the close refusal\nto plans that hold criteria"), factoryd.BriefWork, "The title has 2 lines. Write it on one line."},
		{"an empty title", titled(" "), factoryd.BriefWork, "The title is empty. Write it in 1 to 70 characters."},
		{"a #N in the title", titled("Change two lines after #2100 merges"), factoryd.BriefWork, briefPlainWords("#2100")},
		{"a branch in the title", titled(briefTitle2100), factoryd.BriefWork, briefPlainWords("card/2084")},
		{"a branch in an ask", titled(briefTitle2100), factoryd.BriefAsk, briefPlainWords("card/2084")},
		{"a hex id in the title", titled("Roll 50f5db9 to production"), factoryd.BriefWork, briefPlainWords("50f5db9")},
		{"a backtick in the title", titled("Change two lines in `Dockerfile.runner`"), factoryd.BriefWork, briefPlainWords("`Dockerfile.runner`")},
		{"a camelCase word in the title", titled(briefTitle2100), factoryd.BriefWork, briefPlainWords("doClose")},
		{"a snake_case word in the title", titled("Drop the human_summary column"), factoryd.BriefWork, briefPlainWords("human_summary")},
		{"an ask of two questions", titled("Fund it? Park it?"), factoryd.BriefAsk, "An ask is one question or one instruction."},
		{"an ask after two statements", titled("The plan finished. No test ran. Settle each one."), factoryd.BriefAsk, "An ask is one question or one instruction."},
		{"no why line", with(func(b *factoryd.BriefText) { b.Why = "" }), factoryd.BriefWork, why},
		{"no why line on an ask", factoryd.BriefText{Title: "Fund 2 EUR more, or end the card?"}, factoryd.BriefAsk, why},
		{"a why line of two sentences", with(func(b *factoryd.BriefText) {
			b.Why = "It spent 4.00 of 4.00 EUR in 3 sessions. The last session fixed 2 of 10 findings."
		}), factoryd.BriefWork, why},
		{"a why line over 160 runes", with(func(b *factoryd.BriefText) { b.Why = "So " + strings.Repeat("a", 157) + "." }), factoryd.BriefWork, why},
		{"no summary", with(func(b *factoryd.BriefText) { b.Summary = "" }), factoryd.BriefWork, summary},
		{"a summary over 600 runes", with(func(b *factoryd.BriefText) { b.Summary = strings.Repeat("a", 600) + "." }), factoryd.BriefWork, summary},
		{"a #N that is no card", with(func(b *factoryd.BriefText) { b.Summary = "The review finding on #2084 asks for it." }), factoryd.BriefWork,
			"#2084 is no card or pull request of this project."},
		{"a #N of a human's issue that is no card", factoryd.BriefText{Title: "Fix the cache", Summary: "Like #2084 did."}, factoryd.BriefHumanIssue,
			"#2084 is no card or pull request of this project."},
		{"a link to no heading", with(func(b *factoryd.BriefText) { b.Summary = "It follows [the goals](docs/board-cards.md#5-goals)." }), factoryd.BriefWork,
			"The document docs/board-cards.md has no heading 5-goals."},
		{"a link to no document", with(func(b *factoryd.BriefText) { b.Body = "Read [the plan](docs/gone.md) first." }), factoryd.BriefWork,
			"There is no document docs/gone.md."},
		{"a link that matches two documents", with(func(b *factoryd.BriefText) { b.Body = "Read [the notes](notes.md)." }), factoryd.BriefWork,
			"The link notes.md matches 2 files of the document repository (docs/notes.md, guide/notes.md): name one path from the repository's root."},
		{"Phase B", with(func(b *factoryd.BriefText) { b.Summary = "Phase B of the plan narrows the refusal." }), factoryd.BriefWork, label("Phase B")},
		{"fault N", with(func(b *factoryd.BriefText) { b.Summary = "This answers fault 3." }), factoryd.BriefWork, label("fault 3")},
		{"requirement N", with(func(b *factoryd.BriefText) { b.Why = "So requirement 1b holds." }), factoryd.BriefAsk, label("requirement 1b")},
		{"step N", factoryd.BriefText{Title: "Fix the cache", Summary: "Do step 2 first."}, factoryd.BriefHumanIssue, label("step 2")},
		{"task N", with(func(b *factoryd.BriefText) { b.Summary = "It builds on factoryd.Task 3." }), factoryd.BriefWork, label("Task 3")},
		{"a branch named in the text", with(func(b *factoryd.BriefText) { b.Body = "The work sits on branch card/2084." }), factoryd.BriefWork,
			"The text names the branch card/2084. The factory adds the start line itself. Remove the branch."},
		{"an agent's branch in the summary", with(func(b *factoryd.BriefText) { b.Summary = "Start from factory/t-d9321927378c and test it." }), factoryd.BriefWork,
			"The text names the branch factory/t-d9321927378c. The factory adds the start line itself. Remove the branch."},
		{"a branch in a human's title", titled("Merge branch card/2084"), factoryd.BriefHumanIssue,
			"The text names the branch card/2084. The factory adds the start line itself. Remove the branch."},
		{"a reference after a code span", with(func(b *factoryd.BriefText) { b.Body = "It follows the fix of`the cache`#999 on the board." }), factoryd.BriefWork,
			"#999 is no card or pull request of this project."},
	} {
		if got := factoryd.CheckBrief(tc.b, tc.job, briefBriefRefs{}); !slices.Contains(got, tc.want) {
			t.Errorf("%s: factoryd.CheckBrief = %q, want it to hold %q", tc.name, got, tc.want)
		}
	}
}

func TestTheBriefCheckAcceptsWhatABriefMayHold(t *testing.T) {
	with := func(f func(*factoryd.BriefText)) factoryd.BriefText {
		b := briefAcceptedBrief
		f(&b)
		return b
	}
	for _, tc := range []struct {
		name string
		b    factoryd.BriefText
		job  factoryd.BriefJob
	}{
		{"the work brief", briefAcceptedBrief, factoryd.BriefWork},
		{"a line number in a quoted error", with(func(b *factoryd.BriefText) {
			b.Body = "The build stops with `due.go:88: undefined: zone`, and the first line of the log names it."
		}), factoryd.BriefWork},
		{"a time and a port", with(func(b *factoryd.BriefText) { b.Body = "The job runs at 12:30 and reads localhost:8080 once." }), factoryd.BriefWork},
		{"a human's issue with a line number", with(func(b *factoryd.BriefText) { b.Body = "It breaks near line 88 of due.go." }), factoryd.BriefHumanIssue},
		{"the pronoun I after task and step", with(func(b *factoryd.BriefText) {
			b.Summary = "This is the task I filed last week. The step I missed was the login."
		}), factoryd.BriefWork},
		{"a body that numbers its own steps", with(func(b *factoryd.BriefText) { b.Body = "Step 1: build X. Step 2: test it." }), factoryd.BriefWork},
		{"a log in a fence", with(func(b *factoryd.BriefText) {
			b.Body = "The run's log:\n\n```\nFAIL #999 on factory/t-0a1b2c3d4e5f\nsee [x](docs/none.md)\n```\n\nFix it."
		}), factoryd.BriefWork},
		{"code in the text", with(func(b *factoryd.BriefText) {
			b.Summary = "It runs `go test -run #999` and keeps `[x](docs/none.md)` as a sample."
		}), factoryd.BriefWork},
		{"a code span between a reference and a number", with(func(b *factoryd.BriefText) { b.Body = "It waits for #2100`x`1 day." }), factoryd.BriefWork},
		{"a code span between a link's words and a bracket", with(func(b *factoryd.BriefText) { b.Body = "It reads [the list]`x`(docs/none.md) once." }), factoryd.BriefWork},
		{"a time in the title", with(func(b *factoryd.BriefText) { b.Title = "Run the backup at 02:00 each night" }), factoryd.BriefWork},
		{"an abbreviation in the why line", with(func(b *factoryd.BriefText) { b.Why = "So the cards show their reason, e.g. in the board." }), factoryd.BriefWork},
		{"a brand in the title", with(func(b *factoryd.BriefText) { b.Title = "Ship the iOS build" }), factoryd.BriefWork},
		{"a slash that is no branch", with(func(b *factoryd.BriefText) { b.Summary = "Keep the branch and/or the tag." }), factoryd.BriefWork},
		{"a link inside the text", with(func(b *factoryd.BriefText) { b.Summary = "It serves [the goals](#2-goals) of the plan." }), factoryd.BriefWork},
		{"links to code and the web", with(func(b *factoryd.BriefText) {
			b.Summary = "It changes [the board](internal/console/board.go) as [the round](https://example.com/round.md) shows."
		}), factoryd.BriefWork},
		{"a link to a code file", with(func(b *factoryd.BriefText) { b.Body = "Add the index in [store.go](internal/factoryd/store.go)." }), factoryd.BriefWork},
		{"a link to a directory", with(func(b *factoryd.BriefText) { b.Body = "The handlers live in [the console](internal/console/)." }), factoryd.BriefWork},
		{"a link to a pull request", with(func(b *factoryd.BriefText) { b.Body = "It finishes [the fix](../pulls/12)." }), factoryd.BriefWork},
		{"a human's text as written", factoryd.BriefText{Title: "Fix the cache", Why: "So the board loads.",
			Body: "Like #2084 did on branch card/2084, see [the plan](docs/gone.md) and fault 3."}, factoryd.BriefHumanIssue},
		{"a count after task", with(func(b *factoryd.BriefText) { b.Summary = "It retries the task 3 times." }), factoryd.BriefWork},
		{"a system named like macOS", with(func(b *factoryd.BriefText) { b.Title = "Ship the macOS build" }), factoryd.BriefWork},
		{"e.g. before a capital", with(func(b *factoryd.BriefText) { b.Why = "So a human sees the reason, e.g. GitHub shows it." }), factoryd.BriefWork},
		{"offer and case as plain words", with(func(b *factoryd.BriefText) {
			b.Summary = "The console offers a retry. In case 2 runs fail, the card waits."
		}), factoryd.BriefWork},
		{"an ask with a statement before it", factoryd.BriefText{Title: "Plan X finished, but no test checked its 5 promises. Settle each one.",
			Why: "The last card closed without a merge, so the plan's tests never ran."}, factoryd.BriefAsk},
		{"an ask that is a question", factoryd.BriefText{Title: "Add 2.00 EUR to fix the 8 open review findings, or end the card?",
			Why: "It spent 4.00 of 4.00 EUR in 3 sessions."}, factoryd.BriefAsk},
		{"a human's own title", factoryd.BriefText{Title: briefTitle2004}, factoryd.BriefHumanIssue},
		{"references that resolve", factoryd.BriefText{Title: "Change two lines in the runner's build files", Why: "Agents may not push to workflow folders.",
			Summary: "This part of [Phase B](docs/plan.md#phase-b) needs a human. Wait for #2100 to merge first, then #2101 closes. See [the plan](docs/plan.md).",
			Body:    "The pull request github.com/o/r/pull/5 shows the change."}, factoryd.BriefWork},
	} {
		if got := factoryd.CheckBrief(tc.b, tc.job, briefBriefRefs{}); len(got) != 0 {
			t.Errorf("%s: factoryd.CheckBrief = %q, want none", tc.name, got)
		}
	}
}

// An edit is checked on the fields it sets: a card filed before the rules,
// its title 111 characters long, takes a why line and a summary; a new
// title, or a reference in the field the edit sets, is checked.
func TestAnEditIsCheckedOnTheFieldsItSets(t *testing.T) {
	old := factoryd.BriefText{Title: briefTitle2101, Why: "So a plan closes.", Summary: "The summary."}
	edit := factoryd.BriefText{Why: "So the proofs run on the merge.", Summary: "Two manifests name the proofs trees. A test builds both."}
	b := factoryd.BriefText{Title: old.Title, Why: edit.Why, Summary: edit.Summary}
	if got := factoryd.CheckEdit(b, edit, factoryd.BriefWork, briefBriefRefs{}); len(got) != 0 {
		t.Fatalf("a why line and a summary under an old title: factoryd.CheckEdit = %q, want none", got)
	}
	edit.Title, b.Title = briefTitle2100, briefTitle2100
	if got := factoryd.CheckEdit(b, edit, factoryd.BriefWork, briefBriefRefs{}); !slices.Contains(got, briefPlainWords("card/2084")) {
		t.Fatalf("a new title: factoryd.CheckEdit = %q, want its branch refused", got)
	}
	edit = factoryd.BriefText{Summary: "It waits for #2084."}
	b = factoryd.BriefText{Title: briefTitle2101, Summary: edit.Summary}
	if got := factoryd.CheckEdit(b, edit, factoryd.BriefWork, briefBriefRefs{}); !slices.Equal(got, []string{"#2084 is no card or pull request of this project."}) {
		t.Fatalf("a summary with a reference: factoryd.CheckEdit = %q, want the reference refused alone", got)
	}
}

func briefPlainWords(x string) string {
	return `The title names "` + x + `". A title uses plain words. Move "` + x + `" to the text.`
}

// briefCountingRefs counts the issue lookups of briefBriefRefs.
type briefCountingRefs struct {
	briefBriefRefs
	asked map[int]int
}

func (r briefCountingRefs) Issue(n int) (string, string, bool) {
	r.asked[n]++
	return r.briefBriefRefs.Issue(n)
}

// A fault named in two fields is one refusal, and each number is looked
// up once.
func TestAFaultNamedInTwoFieldsIsOneRefusalAndOneLookup(t *testing.T) {
	b := briefAcceptedBrief
	b.Summary, b.Body = "It answers #2084 after #2100.", "See #2084 and #2100."
	refs := briefCountingRefs{asked: map[int]int{}}
	if got := factoryd.CheckBrief(b, factoryd.BriefWork, refs); !slices.Equal(got, []string{"#2084 is no card or pull request of this project."}) {
		t.Fatalf("CheckBrief = %q", got)
	}
	if want := map[int]int{2084: 1, 2100: 1}; !maps.Equal(refs.asked, want) {
		t.Fatalf("lookups %v, want %v", refs.asked, want)
	}
}

// briefFailedRefs is briefBriefRefs whose read of a reference failed.
type briefFailedRefs struct {
	briefBriefRefs
	err error
}

func (r briefFailedRefs) Err() error { return r.err }

// The door refuses a writer's brief with factoryd.CheckBrief's lines until its third try, which files it
// unchecked. A read that failed fails the tries before the last and marks the last, and a title
// no issue carries is refused on every try.
func TestTheDoorFilesAnUncheckedBriefOnItsThirdTry(t *testing.T) {
	type verdict struct {
		unchecked bool
		refused   []string
		err       error
	}
	admit := func(b factoryd.BriefText, refs factoryd.RefResolver, try int) verdict {
		unchecked, refused, err := factoryd.AdmitBrief(b, factoryd.BriefWork, refs, try)
		return verdict{unchecked, refused, err}
	}
	bad := factoryd.BriefText{Title: briefTitle2100}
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
		{"the first try", admit(bad, briefBriefRefs{}, 1), verdict{refused: factoryd.CheckBrief(bad, factoryd.BriefWork, briefBriefRefs{})}},
		{"the second try", admit(bad, briefBriefRefs{}, 2), verdict{refused: factoryd.CheckBrief(bad, factoryd.BriefWork, briefBriefRefs{})}},
		{"the third try", admit(bad, briefBriefRefs{}, factoryd.BriefTries), verdict{unchecked: true}},
		{"the accepted brief", admit(briefAcceptedBrief, briefBriefRefs{}, 1), verdict{}},
		{"a failed read", admit(briefAcceptedBrief, briefFailedRefs{err: read}, 2), verdict{err: read}},
		{"a failed read on the third try", admit(briefAcceptedBrief, briefFailedRefs{err: read}, factoryd.BriefTries), verdict{unchecked: true}},
		{"no title on the third try", admit(untitled, briefBriefRefs{}, factoryd.BriefTries), verdict{refused: []string{"The title is empty. Write it in 1 to 70 characters."}}},
		{"a title of 260 characters on the third try", admit(long, briefBriefRefs{}, factoryd.BriefTries), verdict{refused: factoryd.CheckBrief(long, factoryd.BriefWork, briefBriefRefs{})}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, tc.got, tc.want)
		}
	}
}

func TestTheJobOfABriefFollowsItsSourceAndKind(t *testing.T) {
	for _, tc := range []struct {
		t    kernel.Task
		want factoryd.BriefJob
	}{
		{kernel.Task{Source: factoryd.SourceWebhook}, factoryd.BriefHumanIssue},
		{kernel.Task{Source: factoryd.SourceAPI}, factoryd.BriefHumanIssue},
		{kernel.Task{Source: factoryd.SourceWebhook, Author: "sebastian", ChatFiled: true}, factoryd.BriefWork},
		{kernel.Task{Source: factoryd.SourceWebhook, Author: "sebastian", ChatFiled: true, Kind: "human"}, factoryd.BriefAsk},
		{kernel.Task{Source: factoryd.SourceWebhook, Author: "sebastian"}, factoryd.BriefHumanIssue},
		{kernel.Task{Source: factoryd.SourceWebhook, Kind: "human"}, factoryd.BriefHumanIssue},
		{kernel.Task{Source: factoryd.SourcePlan, Kind: "human"}, factoryd.BriefAsk},
		{kernel.Task{Source: factoryd.SourcePlan}, factoryd.BriefWork},
		{kernel.Task{Source: factoryd.SourceRoll}, factoryd.BriefWork},
	} {
		if got := factoryd.BriefJobOf(tc.t); got != tc.want {
			t.Errorf("BriefJobOf(%s, %s) = %d, want %d", tc.t.Source, tc.t.Kind, got, tc.want)
		}
	}
}

// briefLiveBrief is card #2100's live title with the accepted why line and summary: the door refuses the title alone.
var briefLiveBrief = factoryd.BriefText{Title: briefTitle2100, Why: briefAcceptedBrief.Why, Summary: briefAcceptedBrief.Summary}
