package gates_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Round 2 of a card's review reads what changed since round 1's head, and
// a new finding holds the merge only on a line of that change. A finding
// on code round 1 read is refused with the ways on, and the model's next
// answer lists it as a follow-up.
//
// The review's comment promises the card of the follow-ups where the
// project's process has a direct track.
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
			r := newRig(t, func(tr *policy.Tree) {
				p := tr.Projects["repo"]
				p.Agents, p.Process = policy.AgentsCoder, "maintenance"
				tr.Projects["repo"] = p
			})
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
			if refusal := "findings[0]: fix_lines holds no changed line of fix for this finding. If a line of fix makes the fault, copy that line into fix_lines. If the code was there at " +
				first[:7] + ", move the finding to follow_ups"; len(calls) > 1 && !strings.Contains(calls[1].last, refusal) {
				t.Errorf("the second call lacks %q:\n%s", refusal, calls[1].last)
			}
			if rv.Verdict != tc.verdict || !slices.Equal(rv.Findings, tc.findings) || !slices.Equal(rv.FollowUps, tc.followUps) {
				t.Errorf("review %s, findings %q, follow-ups %q; want %s, %q, %q", rv.Verdict, rv.Findings, rv.FollowUps, tc.verdict, tc.findings, tc.followUps)
			}
			// the round's record names the head its change starts at, which
			// marks its follow-ups for the card after the merge
			if step := r.timelineStep("model_review"); step["since"] != first {
				t.Errorf("the review's step names since %v, want %s", step["since"], first)
			}
			if c := r.comments(); tc.followUps != nil && !strings.Contains(c[0], "\n- Follow-up. It does not hold the merge. After the merge, the factory files all follow-ups as one card.\n\n  "+unclosed) {
				t.Errorf("comments %q, want the follow-up with its card", c)
			}
		})
	}
}

// reReview runs round 2 of the card's review at head, whose round 1 judged
// first, with the model's answers queued.
func reReview(t *testing.T, r *rig, first, head string, answers ...string) (gateresults.Review, []call) {
	t.Helper()
	r.gateway.answer(answers...)
	rv, err := run[gateresults.Review](t, r, stepnames.ActivityModelReview, r.task, r.pull(), head, g8normal(),
		[]gateresults.Review{{Verdict: "approve", Summary: "s", Commit: first}}, 2)
	if err != nil {
		t.Fatal(err)
	}
	return rv, r.gateway.asked()
}

// A fix that takes a file back to main's leaves the pull request's diff,
// and fix still shows it: the line it takes away may hold the merge.
func TestAReReviewSeesAFileTheFixTookBack(t *testing.T) {
	r := newRig(t, nil)
	r.fj.Commit(repoFull, "main", "the limit", map[string]string{"limit.go": "package x\n\nconst limit = 1\n"})
	r.fj.SetBranch(repoFull, "card", r.fj.Branch(repoFull, "main"))
	first := r.fj.Commit(repoFull, "card", "the work", map[string]string{"limit.go": "package x\n\nconst limit = 5\n", "a.go": "package x\n"})
	head := r.fj.Commit(repoFull, "card", "the fix", map[string]string{"limit.go": "package x\n\nconst limit = 1\n"})
	const lost = "limit.go: the limit is 1 again, and the brief asks for 5"
	rv, calls := reReview(t, r, first, head, `{"summary":"s","findings":["`+lost+`"],"fix_lines":[{"finding":0,"line":"const limit = 5"}],"strict_improvement":false}`)
	if len(calls) != 1 || !strings.Contains(calls[0].user, `-const limit = 5\n+const limit = 1`) {
		t.Fatalf("%d calls, the first %.3000s; want one whose fix shows the limit", len(calls), calls[0].user)
	}
	if rv.Verdict != "concerns" || !slices.Equal(rv.Findings, []string{lost}) {
		t.Fatalf("review %+v, want the lost limit to hold the merge", rv)
	}
}

// Each call on a diff in parts reads the whole fix, so a line of one part
// may show the fault it makes in another part's code.
func TestEveryPartOfAReReviewReadsTheWholeFix(t *testing.T) {
	r := newRig(t, nil)
	first := g8bigDiff(t, r)
	head := r.fj.Commit(repoFull, "card", "the fix", map[string]string{"a.go": "package x\n\nconst limit = 1\n"})
	ok := `{"summary":"s","findings":[],"strict_improvement":false}`
	_, calls := reReview(t, r, first, head, ok, ok, ok)
	if len(calls) != 3 {
		t.Fatalf("%d calls, want one a part", len(calls))
	}
	parts := 0
	for i, c := range calls {
		if !strings.Contains(c.user, `"fix":{"since":"`+first+`","diff":"diff --git a/a.go b/a.go`) {
			t.Errorf("call %d lacks the fix", i+1)
		}
		if strings.Contains(c.system, "Raise a fault only when it shows in the code of your part. Other calls read the other parts.") {
			parts++
		}
	}
	if parts != 2 {
		t.Errorf("%d calls are told to stay on their part, want the two later ones", parts)
	}
}

// A re-review judges the whole diff as a first round does when it cannot
// read the head the last one judged, or when the change since is over the
// review's part size: a finding needs no line of a fix, and holds.
func TestAReReviewWithNoReadableFixJudgesTheWholeDiff(t *testing.T) {
	const fault = "x.go: the count starts at 1"
	for _, tc := range []struct {
		name  string
		first func(t *testing.T, r *rig) (first, head string)
		calls int
	}{
		{"an unreadable head", func(t *testing.T, r *rig) (string, string) {
			return strings.Repeat("0", 39) + "1", r.fj.Commit(repoFull, "card", "the work", map[string]string{"y.go": "package x\n"})
		}, 1},
		{"a change over the part size", func(t *testing.T, r *rig) (string, string) {
			first := r.fj.Commit(repoFull, "card", "the work", map[string]string{"y.go": "package x\n"})
			return first, g8bigDiff(t, r)
		}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			first, head := tc.first(t, r)
			answers := []string{`{"summary":"s","findings":["` + fault + `"],"strict_improvement":false}`}
			for range tc.calls - 1 {
				answers = append(answers, `{"summary":"s","findings":[],"strict_improvement":false}`)
			}
			rv, calls := reReview(t, r, first, head, answers...)
			if len(calls) != tc.calls || strings.Contains(calls[0].user, `"fix":`) {
				t.Fatalf("%d calls, fix in the first %v; want %d without it", len(calls), strings.Contains(calls[0].user, `"fix":`), tc.calls)
			}
			if rv.Verdict != "concerns" || !slices.Equal(rv.Findings, []string{fault}) || rv.Since != "" {
				t.Fatalf("review %+v, want the finding to hold and no since", rv)
			}
		})
	}
}

// A first round names every fault it finds, twenty at one answer here: a
// fault it leaves out holds no later round.
func TestAFirstReviewMayNameMoreThanTenFaults(t *testing.T) {
	r := newRig(t, nil)
	head := r.fj.Commit(repoFull, "card", "the work", map[string]string{"y.go": "package x\n"})
	var faults []string
	for i := range 20 {
		faults = append(faults, fmt.Sprintf("y.go: fault %d", i+1))
	}
	r.gateway.answer(`{"summary":"s","findings":["` + strings.Join(faults, `","`) + `"],"strict_improvement":false}`)
	rv, err := run[gateresults.Review](t, r, stepnames.ActivityModelReview, r.task, r.pull(), head, g8normal(), []gateresults.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.gateway.asked()) != 1 || !slices.Equal(rv.Findings, faults) {
		t.Fatalf("%d calls, findings %q; want the twenty at the first answer", len(r.gateway.asked()), rv.Findings)
	}
}

// The comment promises a card of the follow-ups only where the merge files
// one. In a project with no direct track, and when the project cannot be
// read, it promises none, and the paid review stands.
func TestALaterReviewPromisesNoCardWhereNoneIsFiled(t *testing.T) {
	const late = "a.go: the old limit is 5"
	for _, unread := range []bool{false, true} {
		r := newRig(t, func(tr *policy.Tree) {
			if unread {
				p := tr.Projects["repo"]
				p.Agents, p.Process = policy.AgentsCoder, "maintenance"
				tr.Projects["repo"] = p
			}
		})
		first := r.fj.Commit(repoFull, "card", "the work", map[string]string{"a.go": "package x\n\nconst limit = 5\n"})
		head := r.fj.Commit(repoFull, "card", "the fix", map[string]string{"b.go": "package x\n"})
		if unread {
			away := func(from, to string) {
				if _, err := r.pg.DB().ExecContext(context.Background(), `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
					t.Fatal(err)
				}
			}
			away("projects", "projects_away")
			t.Cleanup(func() { away("projects_away", "projects") })
		}
		rv, calls := reReview(t, r, first, head, `{"summary":"s","findings":[],"follow_ups":["`+late+`"],"strict_improvement":false}`)
		if len(calls) != 1 || rv.Verdict != "approve" {
			t.Fatalf("unread %v: %d calls, review %+v; want the one review to stand", unread, len(calls), rv)
		}
		if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], "\n- Follow-up. It does not hold the merge.\n\n  "+late) {
			t.Errorf("unread %v: comments %q, want the follow-up with no card", unread, c)
		}
	}
}
