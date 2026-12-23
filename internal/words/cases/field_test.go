package cases_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A text that calls a human an operator or a member, as a word, is the one
// fault; the word inside a name or a path, or inside another word, is none.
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
	} {
		if got := cases.HumanWordFault(text); got != want {
			t.Errorf("HumanWordFault(%q) = %q, want %q", text, got, want)
		}
	}
}
