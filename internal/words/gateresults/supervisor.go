package gateresults

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The gate supervisor's actions on a machine gate past its bound;
// escalate is the session supervisor's.
const (
	ActionRetry  sessionfacts.SupervisorAction = "retry"  // stop the attempt; the retry policy runs it again
	ActionCancel sessionfacts.SupervisorAction = "cancel" // fail the task with the diagnosis
)

// GateSupervision is one trip handed to SuperviseGate: the run's input and
// what it may still do (one wait and one retry per run).
type GateSupervision struct {
	Trip     GateTrip
	Input    []any
	CanWait  bool
	CanRetry bool
	// PolicyVersion is the version the task started under, whose
	// supervisor_timeout bounds the call; 0 reads the current one.
	PolicyVersion int64
}

func (g GateSupervision) Allowed() []sessionfacts.SupervisorAction {
	var out []sessionfacts.SupervisorAction
	if g.CanWait {
		out = append(out, sessionfacts.ActionWait)
	}
	if g.CanRetry {
		out = append(out, ActionRetry)
	}
	return append(out, ActionCancel, sessionfacts.ActionEscalate)
}

// GateDecision is the supervisor's answer; no action when the attempt had
// ended before it looked (attemptEnded).
type GateDecision struct {
	Action         sessionfacts.SupervisorAction `json:"action"`
	Diagnosis      string                        `json:"diagnosis"`
	Recommendation string                        `json:"recommendation,omitempty"`
	// Answer is the key of the human's answer the supervisor recommends, one
	// the stop's face can hold (GateStopAnswers); empty for none.
	Answer string `json:"answer,omitempty"`
}

// Verdict is the decision's verdict on its trip's alert: no action (the
// attempt ended without one) is noise, like a wait.
func (d GateDecision) Verdict() string {
	if d.Action == "" {
		return alerts.VerdictNoise
	}
	return alerts.TripVerdict(d.Action)
}

// Detail is the decision as its alert's detail.
func (d GateDecision) Detail() map[string]any {
	return map[string]any{"action": string(d.Action), "diagnosis": d.Diagnosis, "recommendation": d.Recommendation, "answer": d.Answer}
}

const BundleReads = time.Minute

// ActivityWithdrawQuestion withdraws a question a gate beside the checks
// asked.
const ActivityWithdrawQuestion = "WithdrawQuestion"
