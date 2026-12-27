// Package sessionfacts holds the facts of an agent session: its start and
// pace, the trips that stop it, its check-ins, the findings it carries and
// the death of its pod. It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package sessionfacts

import (
	"errors"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// SessionModel is the model a plan or report session of t runs on under
// d: the session_model of t's class under model's opencode
// provider, else model.
func SessionModel(d policy.Document, t kernel.Task, model string) string {
	m := d.SessionModel(t.RequiredCapabilities)
	if m == "" {
		return model
	}
	return policy.OnAlias(model, m)
}

// LiveSession is a running session's sandbox: the pod a factoryd that
// restarts reattaches to (roadmap 222, item 2), the token its message port
// takes, the deadline the session keeps, and how many of the pod's log
// lines the session loop consumed, so the reattached loop reads on from
// there.
type LiveSession struct {
	TaskID, SessionID, Namespace, Pod, MessageToken string
	// Owner names the RunSession attempt that runs the session: a retry
	// that reattaches takes the row over, and the attempt it replaced,
	// which Temporal may have timed out while its goroutine still runs,
	// leaves the pod, the namespace and the credentials alone.
	Owner string
	// Activity is the RunSession activity the session belongs to, its
	// workflow run and activity id, the same across the activity's retries:
	// only that activity reattaches to the pod and reads its result.
	Activity            string
	StartedAt, Deadline time.Time
	Lines               int
	// SpentAtStart is the card's enforced spend when the session started;
	// nil where it could not be read.
	SpentAtStart *float64
	// TimeAdded is the agent time added to the card's cap that Deadline
	// counts, BudgetEUR the card's budget the session last took; nil in a
	// row an older factoryd wrote.
	TimeAdded *time.Duration
	BudgetEUR *float64
	// PodUID, Node and BootID name the pod, the node it sits on and that
	// node's boot at the session's start; empty where they were not read.
	PodUID, Node, BootID string
	// StoppingAt is when factoryd sent its stop to the pod, nil before.
	StoppingAt *time.Time
	// RunningAt is when the session's agent time began: its pod running,
	// moved past a start check-in; nil while the pod is Pending.
	RunningAt *time.Time
	// Briefed: the pod has its brief, or takes none any more.
	Briefed bool
}

// ErrNoLiveSession: the task has no session running in this factoryd.
var ErrNoLiveSession = errors.New("the task has no running session")

// ErrNoSessionYet: the task has run no session, so none follows one.
var ErrNoSessionYet = errors.New("the task has run no session")

// TaskBranch is task t's branch on the bot's fork.
func TaskBranch(t kernel.Task) string { return "factory/" + t.ID }
