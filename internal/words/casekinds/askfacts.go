package casekinds

import "slices"

// AskFacts are the typed facts of a question to a human, kept on its case
// under FactAsked from the call to the card's face: an agent's question,
// why and recommendation with the number of the choice it picks, or what
// it tried and needs on a request for information, and the gate
// supervisor's recommendation with the answer it names. No reader takes
// them from a reason's prose.
type AskFacts struct {
	Question       string `json:"question,omitempty"`
	Why            string `json:"why,omitempty"`
	Recommendation string `json:"recommendation,omitempty"`
	// Choice is the number from 1 of the case's choice the agent picks, 0
	// for none.
	Choice int    `json:"choice,omitempty"`
	Tried  string `json:"tried,omitempty"`
	Needs  string `json:"needs,omitempty"`
	// Answer is the answer key the gate supervisor's decision names.
	Answer string `json:"answer,omitempty"`
	// Unchecked names the fields that passed the door unchecked on the
	// agent's last try, and the face marks each of them: the question, or
	// a request for information's needs.
	Unchecked []string `json:"unchecked,omitempty"`
}

// PassedUnchecked says whether field passed the door unchecked on the agent's
// last try.
func (a AskFacts) PassedUnchecked(field string) bool { return slices.Contains(a.Unchecked, field) }
