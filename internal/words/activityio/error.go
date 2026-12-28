package activityio

import (
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// TerminalErrType marks an activity error no retry can fix; the workflow
// fails the task with its message.
const TerminalErrType = "terminal"

// TerminalError is an activity error no retry can fix, with the message
// format makes of args: the workflow fails the task with it.
func TerminalError(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), TerminalErrType, nil)
}

// PauseHeldErrType marks the error of an activity whose pod the pause of a part's
// move held back: no attempt helps before the pause ended.
const PauseHeldErrType = "part_pause"

// OwnTries is how many attempts activity has for a failure of its own, 0 for
// as many as its retry policy allows: an attempt is a pod or a model call, and
// the policy's further ones are for a part of the cluster that is away.
func OwnTries(activity string) int32 {
	switch activity {
	case stepnames.ActivityScreen, stepnames.ActivityGateReproduction, stepnames.ActivityGateCriteria, stepnames.ActivityProofsAtMain, stepnames.ActivityRunFiledProofs:
		return 2
	case stepnames.ActivityModelReview, stepnames.ActivityGateAudit, stepnames.ActivitySuperviseGate, stepnames.ActivityScreenAnswer,
		stepnames.ActivityDecideTrack, stepnames.ActivitySizeCard, stepnames.ActivityThinIssue, plans.ActivityRequestPlan:
		return 3
	}
	return 0
}

// ErrWipHead types the refusal of a gate asked about an interim commit.
const ErrWipHead = "wip_head"

// ErrHeadMoved types a gate's refusal of a head the agent moved past it:
// not terminal — the workflow holds the moved head.
const ErrHeadMoved = "head-moved"

// ErrNothingToRoll types RollCommit's answer that a roll's cut builds main's
// images, every one: the roll ends done, nothing merged (versionRollNothing).
const ErrNothingToRoll = "nothing-to-roll"

// IsTerminal reports whether err is an activity error no retry can fix
// (TerminalError).
func IsTerminal(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == TerminalErrType
}

func IsWipHead(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == ErrWipHead
}

func IsHeadMoved(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == ErrHeadMoved
}

// ErrDrawRefused types a draw's refusal past a bound (an empty pool): the
// grant it was to record buys nothing and the card asks a human.
const ErrDrawRefused = "draw-refused"

func ErrMessage(err error) string {
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		return app.Message()
	}
	return err.Error()
}

// ChangeRequested phrases a reviewer's change request as a finding, the
// same way from a signal and from Reconcile so the two coincide.
func ChangeRequested(author, body string, at time.Time) string {
	return "reviewer " + author + " requested changes" + dated(at) + ": " + body
}

// NotReproducedClose is the comment, and the task's final reason, of an
// information request no one answered within InfoWait.
const NotReproducedClose = "not reproducible, no answer in 14 days"
