package digest_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// cases.FaceOf is the face of case c on card, with the facts a case carries and those edit adds.
func faceOf(c cases.Case, card kernel.Task, edit func(*cases.Facts)) cardfaces.AskFace {
	f := cases.Facts{CaseFacts: cases.FactsOf(c), Card: card}
	if edit != nil {
		edit(&f)
	}
	return factoryd.FaceOf(c, f)
}

func answerKeys(f cardfaces.AskFace) []string {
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
	promise := cardfaces.PromiseFact{ID: "t_a", Promise: "Rows are counted", Kind: "test", Evidence: "the count test"}
	onPromise := factoryd.OnPromise(cases.Case{Kind: casekinds.CaseMergeApproval}, promise)
	merge := func(facts map[string]any) cases.Case {
		facts["pr_open"], facts["pr"] = true, 9
		return cases.Case{Kind: casekinds.CaseMergeApproval, Facts: facts}
	}
	for _, tt := range []struct {
		name    string
		c       cases.Case
		ask     string
		why     string
		story   cardfaces.Story
		answers []string
	}{
		{"red checks of a human's pull request", merge(map[string]any{"checks": "red"}),
			"The checks of “Count the skipped rows” are red. Send it back to its agent?",
			"It cannot merge until its checks pass.",
			cardfaces.Story{Planned: "This card builds “Count the skipped rows”.", Left: "The checks are red."},
			[]string{cases.ActDenyMerge, cases.ActDenyMerge + "/reject"}},
		{"red checks of the factory's pull request", merge(map[string]any{"checks": "red", "factory": true}),
			"The checks of “Count the skipped rows” are red. Run them again, or close it?",
			"It cannot merge until its checks pass, and no agent works on a pull request the factory opened.",
			cardfaces.Story{Planned: "This card builds “Count the skipped rows”.", Left: "The checks are red."},
			[]string{cases.ActRerunChecks, cases.ActDenyMerge + "/reject"}},
		{"a review with concerns and an audit finding", merge(map[string]any{"review_verdict": "concerns", "review_findings": 2, "audit_findings": 1}),
			"Merge “Count the skipped rows”?",
			"The factory's rules let only a human merge this change.",
			cardfaces.Story{Planned: "This card builds “Count the skipped rows”.", Happened: "The model review raised concerns in 2 findings, and the security audit raised 1 finding."},
			[]string{cases.ActDenyMerge, cases.ActDenyMerge + "/reject"}},
		{"a review with concerns read from JSON", merge(map[string]any{"review_verdict": "concerns", "review_findings": 2.0}),
			"Merge “Count the skipped rows”?",
			"The factory's rules let only a human merge this change.",
			cardfaces.Story{Planned: "This card builds “Count the skipped rows”.", Happened: "The model review raised concerns in 2 findings."},
			[]string{cases.ActDenyMerge, cases.ActDenyMerge + "/reject"}},
		{"a promise of the plan", onPromise,
			"Is this promise met by “Count the skipped rows”?",
			"The pull request merges only once the promise a human judges has a verdict.",
			cardfaces.Story{Planned: "The plan promised: Rows are counted.", Happened: "What to look at: the count test."},
			[]string{cases.ActAnswerCriteria + "/waive"}},
		{"two promises of the plan", factoryd.OnOpen(onPromise, []string{"t_a", "t_b"}, nil, 0),
			"Is this promise met by “Count the skipped rows”?",
			"The pull request merges only once each of the 2 promises a human judges has a verdict.",
			cardfaces.Story{Planned: "The plan promised: Rows are counted.", Happened: "What to look at: the count test."},
			[]string{cases.ActAnswerCriteria + "/waive"}},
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
