package cases_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A text that calls a human an operator or a member is the one fault: the
// word where a human stands, asked, waited for or acting; the word for
// software, for a part of a list, inside a name, a path or another word is
// none.
func TestATextThatCallsAHumanAnOperatorIsNamed(t *testing.T) {
	for text, want := range map[string]string{
		"Please ask the factory operator to check runner capacity.": "The text calls a human an operator. Say who should act in plain words: a human, or the name.",
		"Operators decide this.":                                    "The text calls a human an operator. Say who should act in plain words: a human, or the name.",
		"A project member's press merges it.":                       "The text calls a human a member. Say who should act in plain words: a human, or the name.",
		"Ask a human to check runner capacity.":                     "",
		"The cnpg-operator image is behind.":                        "",
		"The call ran on operator/big.":                             "",
		"The remember-me box stays.":                                "",
		"The membership list is unchanged.":                         "",
		"cilium/operator-generic:v1.20.5 is in store.":              "",
		"#5 waits for an operator.":                                 "The text calls a human an operator. Say who should act in plain words: a human, or the name.",
		"It needs a team member to approve the merge.":              "The text calls a human a member. Say who should act in plain words: a human, or the name.",
		"The operator must press Retry.":                            "The text calls a human an operator. Say who should act in plain words: a human, or the name.",
		"The CNPG operator restarted the primary.":                  "",
		"The CNPG operator will restart the primary.":               "",
		"Restart the operator pod.":                                 "",
		"The || operator binds looser than &&.":                     "",
		"Each member of the list is a path.":                        "",
		"The issue asks for a team member page.":                    "",
		"A struct member holds the count.":                          "",
	} {
		if got := cases.HumanWordFault(text); got != want {
			t.Errorf("HumanWordFault(%q) = %q, want %q", text, got, want)
		}
	}
}

// A card's id is a name of the machinery, and its branch's name is not: a
// human who pushes to the branch or reads it needs that name.
func TestFactoryNameLetsABranchNamePass(t *testing.T) {
	for text, want := range map[string]string{
		"Card t-71120245adfc waits.":                                 "t-71120245adfc",
		"Merge factory/t-71120245adfc at c628247.":                   "",
		"Push to factory/t-71120245adfc, the session_cap stop ends.": "session_cap",
		"The card waits.":                                            "",
	} {
		if got := cases.FactoryName(text); got != want {
			t.Errorf("FactoryName(%q) = %q, want %q", text, got, want)
		}
	}
}
