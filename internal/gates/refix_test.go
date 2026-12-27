package gates_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Round 2 of a card's review reads what changed since round 1's head, and
// a new finding holds the merge only on a line of that change. A finding
// on code round 1 read is refused with the ways on, and the model's next
// answer lists it as a follow-up.
func TestAReReviewHoldsOnlyWhatTheFixChanges(t *testing.T) {
	const (
		label    = "parser.go: the label ends at the first |"
		unclosed = "parser.go: an unclosed subgraph names a line past the end"
		quoted   = "parser.go: a label with no closing quote panics"
		seen     = `p.err(len(p.lines), "no end line")`
		changed  = `label = rest[1:closing]`
		before   = "package board\n\nfunc parse() {\n\t" + seen + "\n}\n\nfunc edge() {\n\tlabel = rest[:bar]\n}\n"
		after    = "package board\n\nfunc parse() {\n\t" + seen + "\n}\n\nfunc edge() {\n\t" + changed + "\n}\n"
	)
	id := carddigest.FindingID(label)
	answer := func(findings, more string) string {
		return `{"summary":"s","findings":[` + findings + `],` + more + `"strict_improvement":false,"last_findings":[{"id":"` + id + `","verdict":"withdrawn"}]}`
	}
	onSeen := answer(`"`+unclosed+`"`, `"fix_lines":[{"finding":0,"line":"p.err(len(p.lines), \"no end line\")"}],`)
	for _, tc := range []struct {
		name, verdict       string
		answers             []string
		findings, followUps []string
	}{
		{"a fault of the code round 1 read", "approve", []string{onSeen, answer("", `"follow_ups":["`+unclosed+`"],`)}, nil, []string{unclosed}},
		{"a fault the fix makes", "concerns", []string{answer(`"`+quoted+`"`, `"fix_lines":[{"finding":0,"line":"+\t`+changed+`"}],`)}, []string{quoted}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			first := r.fj.Commit(repoFull, "card", "the parser", map[string]string{"parser.go": before})
			head := r.fj.Commit(repoFull, "card", "the fix", map[string]string{"parser.go": after})
			round1 := gateresults.Review{Verdict: "concerns", Summary: "s", Findings: []string{label}, Commit: first}
			r.gateway.answer(tc.answers...)
			rv, err := run[gateresults.Review](t, r, stepnames.ActivityModelReview, r.task, r.pull(), head, g8normal(), []gateresults.Review{round1}, 2)
			if err != nil {
				t.Fatal(err)
			}
			calls := r.gateway.asked()
			if len(calls) != len(tc.answers) {
				t.Fatalf("%d calls, want %d; review %+v", len(calls), len(tc.answers), rv)
			}
			if want := `"fix":{"since":"` + first + `","diff":"diff --git a/parser.go b/parser.go`; !strings.Contains(calls[0].user, want) || !strings.Contains(calls[0].user, `-\tlabel = rest[:bar]\n+\t`+changed) {
				t.Errorf("round 2's input lacks the fix:\n%s", calls[0].user)
			}
			if refusal := "findings[0]: fix_lines quotes no line for it that fix adds or removes. If a line of fix makes the fault, copy that line into fix_lines. If the code was there at " +
				first[:7] + ", move the finding to follow_ups"; len(calls) > 1 && !strings.Contains(calls[1].last, refusal) {
				t.Errorf("the second call lacks %q:\n%s", refusal, calls[1].last)
			}
			if rv.Verdict != tc.verdict || !slices.Equal(rv.Findings, tc.findings) || !slices.Equal(rv.FollowUps, tc.followUps) {
				t.Errorf("review %s, findings %q, follow-ups %q; want %s, %q, %q", rv.Verdict, rv.Findings, rv.FollowUps, tc.verdict, tc.findings, tc.followUps)
			}
		})
	}
}
