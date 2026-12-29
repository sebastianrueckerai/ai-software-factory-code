package gateresults

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"

// PlanProof is one blind proof of a plan task as plan_proofs stores it: a
// criterion's test (origin criterion, Criterion its id) or a hold-out
// (origin hold-out), a claim with inputs and expected numbers until the
// prover files its test. Idx never changes; Round is the revision that
// added it. Path, Suite, Name and Code are the test, Artifact the file a
// judgement or human proof writes under CHECK_ARTIFACTS. Result is its run
// at main when the prover filed it, a proof* outcome, ProofNoArtifact,
// or ProofTimedOut, a fact the row keeps whatever it is (Means), Output
// what that run showed (proofOutput). Judgment, Blocker, JudgmentReason, Recommendation and Asserts are the review
// model's judgment of the filing (ProofJudgment), "" for none; Asserts, for a test that passed at main
// (PassedAtMain) alone, whether it proves its claim. Repairs counts the
// times the test went back to the prover (InRepair), ReturnNote is the note
// of the ask's answer that sent it, "" for the judgment's. DropReason
// is why a dropped hold-out was dropped. Met: a criteria gate of the
// plan's cards found the hold-out, not dropped, green; the store's read.
type PlanProof struct {
	Idx       int    `json:"idx"`
	Round     int    `json:"round"`
	ID        string `json:"id"`
	Origin    string `json:"origin"`
	Criterion string `json:"criterion"`
	Claim     string `json:"claim"`
	Inputs    string `json:"inputs"`
	Expected  string `json:"expected"`
	State     string `json:"state"`
	Path      string `json:"path"`
	Suite     string `json:"suite"`
	Name      string `json:"name"`
	Code      string `json:"code"`
	Artifact  string `json:"artifact"`
	Result    string `json:"result"`
	Output    string `json:"output"`

	Judgment       string `json:"judgment"`
	Blocker        string `json:"blocker"`
	JudgmentReason string `json:"judgment_reason"`
	Recommendation string `json:"recommendation"`
	Asserts        string `json:"asserts"`
	Repairs        int    `json:"repairs"`
	ReturnNote     string `json:"return_note"`
	DropReason     string `json:"drop_reason"`
	Met            bool   `json:"-"`
}

// AtMain is pp's run at main when the prover filed it, as one sentence a
// human reads; "" for a row with no run.
func (pp PlanProof) AtMain() string {
	if m := pp.Means(); m != "" {
		return "It " + m + "."
	}
	return ""
}

// Means is what pp's result at main says, in the words the proof judgment
// and a human read alike: a test that ran to a verdict there, and a
// judgement's or a human's test that wrote its artifact; "" for a row
// with no run.
func (pp PlanProof) Means() string {
	if pp.Artifact != "" && (pp.Result == ProofFailed || pp.Result == ProofPassed) {
		return "ran to a verdict at main and wrote its artifact"
	}
	return atMainMeans[pp.Result]
}

// PassedAtMain says pp is a test that passed at main and writes no
// artifact: a pass that may prove its claim or assert nothing, which the
// proof judgment's Asserts answers.
func (pp PlanProof) PassedAtMain() bool { return pp.Result == ProofPassed && pp.Artifact == "" }

// atMainMeans says what each result of a run at main means.
var atMainMeans = map[string]string{ // #nosec G101 -- the results of a test run and what each means
	ProofFailed:     "failed at main: the code on main does not yet do what the test asserts",
	ProofPassed:     "passed at main: the code on main already does what the test asserts, or the test asserts nothing",
	ProofMissing:    "did not build or ran no test of its name at main: main lacks code the test calls, as when a later card of its stage adds it, or the test is broken",
	ProofSkipped:    "skipped itself at main",
	ProofNoReport:   "wrote no report at main",
	ProofNoArtifact: "ran at main and wrote no artifact under CHECK_ARTIFACTS",
	ProofTimedOut:   "ran out of time at main before it ended",
}

// JudgedLine is pp's judgment as a human reads it beside the proof: the
// judgment, and the fact the review model found when it judged that the
// cards cannot make the test pass or that the test asserts nothing; ""
// for none.
func (pp PlanProof) JudgedLine() string {
	if pp.Judgment != JudgmentCannotPass && pp.Asserts != AssertsNothing {
		return pp.Judged()
	}
	return pp.Judged() + " " + textutil.Sentence(pp.JudgmentReason)
}

// Judged is pp's judgment as a human reads it, with its answer for a test
// that passed at main when that is nothing; "" for none.
func (pp PlanProof) Judged() string {
	s := ""
	switch pp.Judgment {
	case JudgmentCanPass:
		s = "The review model judged that the plan's cards can make it pass."
	case JudgmentCannotPass:
		s = "The review model judged that the plan's cards cannot make it pass, because " + blockerWords[pp.Blocker] + "."
	case JudgmentUnclear:
		s = "The review model could not judge whether the plan's cards can make it pass."
	}
	if pp.Asserts == AssertsNothing {
		s += " It judged that the test would pass whatever the code did."
	}
	return s
}

// The answers of Asserts: the test fails on code that breaks its claim,
// or it would pass whatever the code did.
const (
	AssertsClaim   = "claim"
	AssertsNothing = "nothing"
)

// InRepair says pp's test went back to the prover, which owes
// it again: the row keeps the test's path and the judgment until the
// prover files it.
func (pp PlanProof) InRepair() bool { return pp.State == ProofOkayed && pp.Repairs > 0 }

// The plan proof states: a hold-out proposal waits for the human's okay
// or drop; okayed is a hold-out kept, or a proof in repair, a claim without
// a test until the prover files one; filed is a test the prover filed, until a run at main
// after its session stores it or sends it back; stored runs at the
// criteria gate; opened is one whose test is public.
const (
	ProofProposed = "proposed"
	ProofOkayed   = "okayed"
	ProofDropped  = "dropped"
	ProofFiled    = "filed"
	ProofStored   = "stored"
	ProofOpened   = "opened"
)

// The plan proof origins: a criterion of the plan, or a hold-out.
const (
	ProofOriginCriterion = "criterion"
	ProofOriginHoldout   = "hold-out"
)

// HoldoutGateResult is one hold-out a criteria gate reported red or
// unrunnable at the card's head, as a workflow history may hold it; its
// evidence is one line of the run.
type HoldoutGateResult struct {
	Idx      int    `json:"idx"`
	ID       string `json:"id"`
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence"`
}

// HoldoutSettlement is what settling the gate's red hold-outs came to,
// as the workflow reads it: Ask an escalation for the human whose answer
// runs the gate again; Findings route the card back to a session; else
// the hold-outs are settled and the gate runs again.
type HoldoutSettlement struct {
	Ask      string   `json:",omitempty"`
	Findings []string `json:",omitempty"`
	Settled  bool
}

// The judgments and the blockers of a cannot_pass.
const (
	JudgmentCanPass    = "can_pass"
	JudgmentCannotPass = "cannot_pass"
	JudgmentUnclear    = "unclear"

	BlockerOutside     = "outside_the_plan"
	BlockerContradicts = "contradicts_the_plan"
	BlockerBrokenTest  = "broken_test"
	BlockerBeyond      = "beyond_the_claim"
)

// blockerWords say what stands in the way of a cannot_pass.
var blockerWords = map[string]string{
	BlockerOutside:     "it needs a change in code that no card of the plan changes",
	BlockerContradicts: "a card of the plan makes its claim false",
	BlockerBrokenTest:  "the test fails before it checks its claim",
	BlockerBeyond:      "the test checks more than its claim says",
}

// ProofsAtMain is the proofs of a plan card's cited criteria run at main's head after a session ended without a push.
type ProofsAtMain struct {
	Waits    string   `json:",omitempty"` // why they cannot run yet: main is red
	Head     string   `json:",omitempty"`
	Met      bool     `json:",omitempty"`
	Reason   string   `json:",omitempty"` // the done close's reason
	Findings []string `json:",omitempty"` // the next session's: the criteria not met, by id alone
}
