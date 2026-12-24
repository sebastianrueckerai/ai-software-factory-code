package gateresults

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

// A Claim is a review finding's machine-readable assertion: that a name is
// absent (Symbol is a bare identifier), or that a Go test has an outcome at
// a ref (Symbol is the test's name, Package its directory, Ref base or head,
// Outcome pass or fail). Finding indexes the review's findings.
type Claim struct {
	Finding int    `json:"finding" desc:"the index of the finding in findings, from 0"`
	Kind    string `json:"kind" enum:"undefined,uncalled,test" desc:"undefined: the symbol is defined nowhere in the repository. uncalled: it is defined and nothing calls it. test: the finding says a named test passes or fails at the base or at the head"`
	Symbol  string `json:"symbol" desc:"the bare identifier, or for kind test the Go test's name, a subtest as Test/sub"`
	Package string `json:"package,omitempty" desc:"kind test only: the test's package directory, relative to the repository root"`
	Ref     string `json:"ref,omitempty" enum:"base,head" desc:"kind test only"`
	Outcome string `json:"outcome,omitempty" enum:"pass,fail" desc:"kind test only: what the finding says the test does at the ref"`
}

// PendingClaim is a test-outcome claim no run settled, carried on the
// review to the next round: the claim itself and its finding's text,
// the one a re-filed finding is matched by.
type PendingClaim struct {
	Claim   Claim  `json:"claim"`
	Finding string `json:"finding"`
}

// Dropped is a review finding the repository contradicts: dropped by code,
// never given to a session. Evidence is "file:line at head|main: line".
type Dropped struct {
	Finding  string `json:"finding"`
	Kind     string `json:"kind"`
	Symbol   string `json:"symbol"`
	Evidence string `json:"evidence"`
}

// IsPerson tells whether by is a person: the factory's own decisions
// (factoryd, the check-in, the architect, the project agent, the merge
// bot) and the merge rule's (the gate's, the chat's, the auto approver's)
// are facts of the gates, not decisions.
func IsPerson(by string) bool {
	return by != "" && by != kernel.FactoryDecider && by != kernel.CheckinDecider && by != kernel.ArchitectDecider && by != kernel.AgentDecider && by != AutoApprover && by != kernel.ChatUser && by != MergeUser
}
