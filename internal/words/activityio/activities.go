// Package activityio holds what the state machine (internal/taskflow) and
// the run engine's Temporal activities pass each other: the activities'
// inputs and results, the signals' payloads, the run's state and its
// configuration. Temporal stores these values in a run's history, so a
// field keeps its name. It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package activityio

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// HeartbeatEvery is how often a long activity reports progress and the
// longest the worker holds a heartbeat back (MaxHeartbeatThrottleInterval):
// a workflow's cancel reaches a running activity in the answer to its next
// heartbeat, so within this. The heartbeat timeout is 2 minutes.
const HeartbeatEvery = 10 * time.Second

// SuccessorInput is the successor a card closes into: the card, the
// findings so far as the card's ask carried them (a packed block of
// lines) and the pull request whose patch it carries.
type SuccessorInput struct {
	TaskID   string
	Findings string
	PR       int64
}

// SuccessorID is the id of card id's successor, so a filing that stopped
// part way finds it.
func SuccessorID(id string) string {
	sum := sha256.Sum256([]byte("successor " + id))
	return "t-" + hex.EncodeToString(sum[:6])
}

// BudgetRefused opens the Why of a task whose remaining budget cannot fund
// a call: an answer would start an attempt whose first call the gateway
// must refuse, so none is granted.
const BudgetRefused = "the remaining budget cannot fund a call"

// Funding is the floor of a session's start (Runner.Funding): Why names the
// refusal, "" when a session is funded; Decision is the cap that refuses
// the attempt (policy.Refused*), "" when the card's own budget does or a
// price could not be read (Unread).
type Funding struct {
	Why      string `json:"why"`
	Decision string `json:"decision,omitempty"`
	Unread   bool   `json:"unread,omitempty"`
}

// Budget says the card's own budget refuses the attempt: a raise of it
// answers, where no raise answers a cap or an unread price.
func (f Funding) Budget() bool { return f.Why != "" && f.Decision == "" && !f.Unread }

// Stop is the stop the refusal asks a human, at no cap, with the findings
// the refused session was to take up as its "- " lines: the budget's floor,
// else a model the floor cannot price, a stop no kind names that keeps the
// unread floor as its fact (floor_unread).
func (f Funding) Stop(findings []string) cases.Stop {
	packed, _ := PackCardLines(slices.Clone(findings))
	if f.Budget() {
		return cases.Stop{Reason: f.Why + packed, Kind: casekinds.CaseBudgetFloor}
	}
	return cases.Stop{Reason: f.Why + packed, Kind: casekinds.CaseOther, Facts: map[string]any{casekinds.FactFloorUnread: true}}
}

// CapCheck is a wait on the cap Decision refused: Turned says its period
// turned, RefusedAt is set by the check before an ask to the refusal it
// would ask about.
type CapCheck struct {
	TaskID, Model, Decision string
	Turned                  bool
	RefusedAt               time.Time `json:",omitzero"`
}

// CapResumed is a wait's verdict: Resume ends it, Settles is when the
// version in force binds at the gateway, if not yet. Why says what ended
// it, and Moments are the instants Why names.
type CapResumed struct {
	Resume  bool
	Settles time.Time      `json:",omitzero"`
	Why     string         `json:",omitempty"`
	Moments kernel.Moments `json:",omitempty"`
}

// OverHoldCall is a model call the gateway booked beyond its hold (COST
// OVER HOLD): its alias, its usage and output limit, its hold and its cost.
type OverHoldCall struct {
	Alias                                    string
	PromptTokens, CachedTokens, OutputTokens int
	OutputLimit                              int
	HoldEUR, CostEUR                         float64
}

// State names the call's tokens, hold and cost and the action that fits:
// an output that ran to its limit wants a shorter one; below it, the
// prompt cost more than its hold, and a smaller context fits.
func (c OverHoldCall) State() string {
	s := fmt.Sprintf("a model call on %s crossed its cost hold: %d prompt tokens (%d cached) and %d output tokens cost %s EUR against a hold of %s EUR. ",
		c.Alias, c.PromptTokens, c.CachedTokens, c.OutputTokens, textutil.EUR(c.CostEUR), textutil.EUR(c.HoldEUR))
	if c.OutputLimit > 0 && c.OutputTokens >= c.OutputLimit {
		return s + fmt.Sprintf("Its output ran to the limit of %d tokens, so a shorter output fits: write the change in smaller pieces", c.OutputLimit)
	}
	return s + "Its prompt cost more than the hold priced, so a smaller context fits: read fewer and smaller files"
}
