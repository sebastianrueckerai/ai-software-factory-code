package cases_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// On the merge ask of a pull request the factory opened, rung 2 may only
// re-run the red checks when the class keeps a human, and when the classes
// that keep one could not be read; any other rung, an agent's pull request
// and a class that keeps none are no such ask.
func TestRung2OnlyRerunsAFactoryPullRequestAHumanMayKeep(t *testing.T) {
	const keeps = "class policy keeps a human on the merge of a pull request the factory opened, so `rerun_checks` on its red checks, once per head, is the factory agent's one action on it: hand it up (`hand_up`) with the answer you recommend"
	const unread = "the classes that keep a human on a merge could not be read, and class policy may keep one on this pull request the factory opened, so `rerun_checks` on its red checks, once per head, is the factory agent's one action on it: hand it up (`hand_up`) with the answer you recommend"
	merge := func(edit func(*cases.CaseFacts)) cases.CaseFacts {
		f := cases.CaseFacts{Kind: casekinds.CaseMergeApproval, Factory: true, RiskClass: "policy", HumanClasses: []string{"runner", "policy"}}
		if edit != nil {
			edit(&f)
		}
		return f
	}
	for _, tc := range []struct {
		name   string
		f      cases.CaseFacts
		rung   int
		action string
		want   string
	}{
		{"a denial", merge(nil), 2, cases.ActDenyMerge, keeps},
		{"a close", merge(nil), 2, cases.ActClose, keeps},
		{"the re-run", merge(nil), 2, cases.ActRerunChecks, ""},
		{"the human's denial", merge(nil), 3, cases.ActDenyMerge, ""},
		{"an agent's pull request", merge(func(f *cases.CaseFacts) { f.Factory = false }), 2, cases.ActDenyMerge, ""},
		{"a class that keeps no human", merge(func(f *cases.CaseFacts) { f.RiskClass = "normal" }), 2, cases.ActDenyMerge, ""},
		{"classes not read", merge(func(f *cases.CaseFacts) {
			f.HumanClasses, f.Partial = nil, []string{cases.PartialHumanClasses + ": no policy version 7"}
		}), 2, cases.ActDenyMerge, unread},
	} {
		if got := cases.FactoryMergeRefusal(tc.f, tc.rung, tc.action); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
