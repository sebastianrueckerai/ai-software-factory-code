package gateresults

import (
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// CheckInAsk is what the workflow hands the session's activity: the moment
// the check-in runs at, the findings to judge, and the review and the gates
// that raised them. ParentSession is the session whose record the check-in
// reads: its pod copy sits at /workspace/.factory/sessions/<ParentSession>.jsonl.
type CheckInAsk struct {
	Moment        string
	ParentSession string
	Findings      []sessionfacts.CheckFinding
	// Priors are the earlier findings a finding may name as repeated.
	Priors   []sessionfacts.PriorFinding `json:",omitempty"`
	Review   *Review
	Gates    *GateResults
	Trip     *sessionfacts.TripReport `json:",omitempty"`
	Messages []string                 `json:",omitempty"`
	Stop     string                   `json:",omitempty"`
	// Replan: the session's card can be cut (cuttable), so the decision
	// replan is offered
	Replan bool `json:",omitempty"`
	// Close: code measures that the session changed nothing and its card
	// can close (closeOffered), so the decision close is offered
	Close bool `json:",omitempty"`
	// PR is the card's pull request and its gate facts (checkinPRFacts):
	// nil when the card holds none. The statement names them, and the
	// standing rule that the gate's trigger stays owed even on a
	// changeless round.
	PR        *CheckInPRFacts         `json:",omitempty"`
	Pace      *sessionfacts.Pace      `json:"-"`
	CostState *sessionfacts.CostState `json:"-"`
	// Conflict is Forgejo's refusal to merge main into the head the
	// session starts on (standingConflict): while it stands no reverify is
	// offered, which would take the head into the same refusal.
	Conflict string `json:"-"`
}

// CheckInOutcome is the check-in's answer: the decision, the reason and its
// kind when only a human can act, the handover note for the next session's
// brief, the verdicts by finding text, the remarks that blocked nothing,
// and the conversation's own record.
type CheckInOutcome struct {
	Decision   string
	ReasonKind string
	// Cap is the time a check-in stopped at had (its time cap), 0 for any
	// other stop.
	Cap      time.Duration `json:"cap,omitempty"`
	Reason   string
	Guidance string `json:",omitempty"`
	Handover string
	Verdicts map[string]sessionfacts.CheckVerdict
	Remarks  []string                    `json:",omitempty"`
	Record   *sessionfacts.CheckInRecord `json:",omitempty"`
	// Findings and Review are the work state a stop carries when no
	// judgment ran: the ask's findings and the last review verdict, so a
	// fabricated stop names the work, not the spend alone
	Findings []sessionfacts.CheckFinding `json:",omitempty"`
	Review   *Review                     `json:",omitempty"`
}

// CheckInPRFacts is the card's pull request as the check-in's ask names
// it: the number, its checks state, and whether it is the plan's
// criteria-gate trigger.
type CheckInPRFacts struct {
	Number      int64
	Checks      ChecksState
	GateTrigger bool
}

// GateLine names pr as the plan's criteria-gate trigger and the gate its
// merge press runs, the fact a replan's reader takes from code: "" for no
// pull request, or one that is not the trigger.
func (pr *CheckInPRFacts) GateLine() string {
	if pr == nil || !pr.GateTrigger {
		return ""
	}
	return fmt.Sprintf("The card's pull request #%d is the plan's criteria-gate trigger: its merge press runs the plan's criteria gate on its head.", pr.Number)
}
