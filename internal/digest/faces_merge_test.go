package digest_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// faceOf is the face of case c on card, with the facts a case carries and those edit adds.
func faceOf(c factoryd.Case, card kernel.Task, edit func(*factoryd.Facts)) factoryd.AskFace {
	f := factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: card}
	if edit != nil {
		edit(&f)
	}
	return factoryd.FaceOf(c, f)
}

func answerKeys(f factoryd.AskFace) []string {
	var out []string
	for _, a := range f.Answers {
		out = append(out, a.Key())
	}
	return out
}

var countRows = kernel.Task{ID: "t1", Kind: "agent", IssueNumber: 5, Objective: "Count the skipped rows\n\nbody"}

// A merge approval asks what its checks and its pull request's author allow: a card whose checks are
// red goes back to its agent, a factory pull request runs its checks again, a promise page asks
// about its promise, and a review with concerns leaves only a denial.
func TestAMergeApprovalAsksWhatItsChecksAndItsPullRequestAllow(t *testing.T) {
	promise := factoryd.PromiseFact{ID: "t_a", Promise: "Rows are counted", Kind: "test", Evidence: "the count test"}
	onPromise := factoryd.OnPromise(factoryd.Case{Kind: factoryd.CaseMergeApproval}, promise)
	merge := func(facts map[string]any) factoryd.Case {
		facts["pr_open"], facts["pr"] = true, 9
		return factoryd.Case{Kind: factoryd.CaseMergeApproval, Facts: facts}
	}
	for _, tt := range []struct {
		name    string
		c       factoryd.Case
		ask     string
		why     string
		story   factoryd.Story
		answers []string
	}{
		{"red checks of a human's pull request", merge(map[string]any{"checks": "red"}),
			"The checks of “Count the skipped rows” are red. Send it back to its agent?",
			"It cannot merge until its checks pass.",
			factoryd.Story{Planned: "This card builds “Count the skipped rows”.", Left: "The checks are red."},
			[]string{factoryd.ActDenyMerge, factoryd.ActDenyMerge + "/reject"}},
		{"red checks of the factory's pull request", merge(map[string]any{"checks": "red", "factory": true}),
			"The checks of “Count the skipped rows” are red. Run them again, or close it?",
			"It cannot merge until its checks pass, and no agent works on a pull request the factory opened.",
			factoryd.Story{Planned: "This card builds “Count the skipped rows”.", Left: "The checks are red."},
			[]string{factoryd.ActRerunChecks, factoryd.ActDenyMerge + "/reject"}},
		{"a review with concerns and an audit finding", merge(map[string]any{"review_verdict": "concerns", "review_findings": 2, "audit_findings": 1}),
			"Merge “Count the skipped rows”?",
			"The factory's rules let only a human merge this change.",
			factoryd.Story{Planned: "This card builds “Count the skipped rows”.", Happened: "The model review raised concerns in 2 findings, and the security audit raised 1 finding."},
			[]string{factoryd.ActDenyMerge, factoryd.ActDenyMerge + "/reject"}},
		{"a review with concerns read from JSON", merge(map[string]any{"review_verdict": "concerns", "review_findings": 2.0}),
			"Merge “Count the skipped rows”?",
			"The factory's rules let only a human merge this change.",
			factoryd.Story{Planned: "This card builds “Count the skipped rows”.", Happened: "The model review raised concerns in 2 findings."},
			[]string{factoryd.ActDenyMerge, factoryd.ActDenyMerge + "/reject"}},
		{"a promise of the plan", onPromise,
			"Is this promise met by “Count the skipped rows”?",
			"The pull request merges only once the promise a human judges has a verdict.",
			factoryd.Story{Planned: "The plan promised: Rows are counted.", Happened: "What to look at: the count test."},
			[]string{factoryd.ActAnswerCriteria + "/waive"}},
		{"two promises of the plan", factoryd.OnOpen(onPromise, []string{"t_a", "t_b"}, nil, 0),
			"Is this promise met by “Count the skipped rows”?",
			"The pull request merges only once each of the 2 promises a human judges has a verdict.",
			factoryd.Story{Planned: "The plan promised: Rows are counted.", Happened: "What to look at: the count test."},
			[]string{factoryd.ActAnswerCriteria + "/waive"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := faceOf(tt.c, countRows, nil)
			if got.Ask != tt.ask || got.Why != tt.why || got.Story != tt.story || !slices.Equal(answerKeys(got), tt.answers) {
				t.Errorf("face = ask %q why %q story %+v answers %v\nwant ask %q why %q story %+v answers %v",
					got.Ask, got.Why, got.Story, answerKeys(got), tt.ask, tt.why, tt.story, tt.answers)
			}
		})
	}
}

// A plan's criteria request, settled or open, says what it holds back: the plan's production deploys
// until each of its open promises has a verdict.
func TestACriteriaRequestSaysWhatItHoldsBackUntilItsPromisesAreSettled(t *testing.T) {
	p := factoryd.PromiseFact{ID: "t_a", Promise: "Rows are counted", Kind: "test"}
	gap := func(open ...string) factoryd.Case {
		return factoryd.OnOpen(factoryd.OnPromise(factoryd.Case{Kind: factoryd.CaseKind(factoryd.ApprovalResource)}, p), open, nil, 3)
	}
	for _, tt := range []struct {
		open []string
		why  string
	}{
		{[]string{"t_a"}, "Until this promise is settled, the plan stays open and holds production deploys."},
		{[]string{"t_a", "t_b"}, "Until both are settled, the plan stays open and holds production deploys."},
		{[]string{"t_a", "t_b", "t_c"}, "Until all 3 are settled, the plan stays open and holds production deploys."},
	} {
		got := faceOf(gap(tt.open...), countRows, func(f *factoryd.Facts) { f.ApprovalKind = factoryd.ApprovalCriteria })
		if got.Why != tt.why {
			t.Errorf("%d open: why = %q, want %q", len(tt.open), got.Why, tt.why)
		}
	}
}
