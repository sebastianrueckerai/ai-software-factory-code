package sessionfacts

import (
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

const (
	StepImagePull       = "image pull"
	StepContainerConfig = "container config"
	StepImagePin        = "image pin"
	StepBudget          = "budget"
)

// StartFailure is a session that cannot start: the start step that
// failed, the pod's or the worker's, and its text, "start failed: <step>:
// <cause>".
type StartFailure struct {
	Step, Text string `json:"-"`
}

func (f *StartFailure) Error() string { return f.Text }

// Escalation is the failure's escalation reason, then the way on: its
// first line is the card's question row (escalationQuestion), with the
// action. The budget's is the floor's refusal, which names its own way on.
func (f *StartFailure) Escalation(then string) string {
	if f.Step == StepBudget {
		return f.Text
	}
	return StartRefusedReason(f.Step, then, f.Text)
}

// CaseKind is the kind of the case the failure's escalation opens: the
// budget's floor, else other.
func (f *StartFailure) CaseKind() casekinds.CaseKind {
	if f.Step == StepBudget {
		return casekinds.CaseBudgetFloor
	}
	return casekinds.CaseOther
}

// startRefused opens the escalation of a session that cannot start.
const startRefused = "the sandbox cannot start at "

// The ways on a start failure's escalation.
const (
	ThenAnswer   = "then answer to start a session again, or close the card"
	ThenRepro    = "then answer to run the reproduction again, or close the card"
	ThenCriteria = "then answer to run the criteria gate again, or close the card"
)

// StartRefusedReason is the escalation of a session that cannot start at
// step: what fixes it, then the way on, then the failure's text.
func StartRefusedReason(step, then, text string) string {
	act := "fix the cause below"
	switch step {
	case StepImagePull:
		act = "push the worker image or correct its reference"
	case StepContainerConfig:
		act = "correct the sandbox pod's configuration"
	case worker.StepEgressProbe:
		act = "check the task namespace's " + WorkerEgress + " policy, or the pod's uid, against the probe named below"
	case StepImagePin:
		act = "see that " + ImagesPath + " on main declares the image and that its build lands, so the factory pins it"
	}
	return fmt.Sprintf("%s%s, and no session can fix it: %s, %s.\n%s", startRefused, step, act, then, text)
}

// ErrImageNotPinned is ErrImageNotPinned's activity error type: no retry
// pins the image.
const ErrImageNotPinned = "image_not_pinned"

const WorkerEgress = "worker-egress"
