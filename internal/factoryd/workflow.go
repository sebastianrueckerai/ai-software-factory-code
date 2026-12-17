package factoryd

import (
	"fmt"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// TaskQueue is the Temporal task queue factoryd's worker polls.
const TaskQueue = "factory-tasks"

func headMovedError(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), activityio.ErrHeadMoved, nil)
}

func nothingToRollError(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), activityio.ErrNothingToRoll, nil)
}

// StepProviderRefused is the timeline step of a task waiting on the model
// provider after a refused session.
const StepProviderRefused = "provider_refused"

// budgetRefused opens the card of a task whose remaining budget cannot
// fund a call: an answer would start an attempt whose first
// call the gateway must refuse, so none is granted.
const BudgetRefused = "the remaining budget cannot fund a call"

// AsklessReason is what the heal pass asks again of a card that waits for
// a human with no live ask.
const AsklessReason = "the task waited for a human with no question open; the question above still stands."
