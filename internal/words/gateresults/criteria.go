package gateresults

// CriteriaResult is GateCriteria's verdict: Skipped names why the gate did
// not run (no plan filed, or a card of the plan that is neither its
// integration card nor a delta card); Findings are the criteria not met
// and the proofs opened, for the builder; Card are the lines no session
// can settle, a criterion the prover never proved and a plan without
// criteria, for the human's card; Escalate is the start escalation of a
// sandbox that could not start, or the wait on the plan's prover
// (proofsNotStored), whose answer runs the gate again.
type CriteriaResult struct {
	Skipped  string   `json:",omitempty"`
	Findings []string `json:",omitempty"`
	Escalate string   `json:",omitempty"`
	// Holdouts is read by the workflow; the gate leaves it empty, since
	// no audit settles a hold-out.
	Holdouts []HoldoutGateResult `json:",omitempty"`
	Stand    *CriteriaStand      `json:",omitempty"` // the plan's criteria after this run's rows; nil when the gate skipped or the plan names no criteria
	Card     []string            `json:",omitempty"`
	// Pending: an invariant's required checks were still running, so it
	// holds no row and a later run reads them again.
	Pending bool `json:",omitempty"`
	// Carried, on a plan card that is not its stage's integration card, are
	// the ids of the criteria whose tests the card carries and the run ran
	// on its head (CarriedDue's list as the gate read it).
	Carried []string `json:",omitempty"`
}

const ProofNoArtifact = "no artifact" // a judgement or human proof's run that wrote no artifact under its name

// GateProof is one run as the gate_criteria timeline line records it: a
// criterion's, or an opened hold-out's by its own id.
type GateProof struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Suite   string `json:"suite,omitempty"`
	Name    string `json:"name,omitempty"`
	Outcome string `json:"outcome"`           // a proof* constant; "" for a run with no outcome
	NotRun  bool   `json:"not_run,omitempty"` // no run of the test started: its file is not at the head, or the pod did not reach it
	Met     bool   `json:"met"`
	Line    string `json:"line"`
	Message string `json:"message,omitempty"` // at most maxProofMessage; of a NotFound one the last line the run said
	State   string `json:"state,omitempty"`   // proofBlind or proofOpen
	Path    string `json:"path,omitempty"`    // a proof's file
	Holdout bool   `json:"holdout,omitempty"` // an opened hold-out, by its own id
	Changed bool   `json:"changed,omitempty"` // an opened proof whose file at the head is not the plan's test, by the pull request's own change
	// Contents are a Changed proof's two contents the gate compared, the
	// plan's test's and its file's at the head, each the first 12 hex of
	// its sha256: "test..head"
	Contents string `json:"contents,omitempty"`
	// NotFound: the suite's runner ran to its end and held no test of the
	// name; a run that failed, as on a suite that does not build, is none
	NotFound bool `json:"not_found,omitempty"`
	// Artifact is a judgement or human proof's artifact, by name, when
	// its run wrote it as text
	Artifact string `json:"artifact,omitempty"`
}
