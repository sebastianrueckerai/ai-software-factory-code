package plans

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Dependency is a card another waits on, with its status. DeliveredBy,
// set at a plan's filing only, is the issue of the successor that
// delivered the card's work: the dependency is met and no edge stands.
type Dependency struct {
	TaskID      string
	Issue       int64
	Key         string // its plan key
	Status      string
	DeliveredBy int64
}

// DepState is where a card's dependencies stand: Ended, one that ended
// closed; else Waiting, the open ones' issues ascending, a Failed one's
// included until it is retried; neither: the card starts. Failed is the
// first that failed and has no replacement (RetryID) yet. Hold is the
// line of a human's hold, which keeps the card waiting whatever its
// dependencies, none of them asked.
type DepState struct {
	Waiting []int64
	Ended   *Dependency
	Failed  *Dependency
	Hold    string
}

const DepFailed = "A dependency failed: "

// FailedRequest opens the end reason of a plan whose request of its stored
// revision failed: a retry of the plan requests that revision again.
const FailedRequest = "request plan: "

// StepPlanRetried is a failed plan's retry on its timeline: by whom, and
// request when its last step was the request of its newest revision. A
// final step after it closes it.
const StepPlanRetried = "plan_retried"

// DepName names dependency d by its issue and its plan key.
func DepName(d Dependency) string {
	name := fmt.Sprintf("#%d", d.Issue)
	if d.Key != "" {
		name += " (" + d.Key + ")"
	}
	return name
}

// StepDepsStarted is the timeline step of a human's answer that starts a
// card despite a dependency that ended closed; its reason is the card's
// first finding.
const StepDepsStarted = "dependencies_started"

// RetryID is the id of failed card id's replacement, so a retry that
// stopped part way finds it.
func RetryID(id string) string {
	sum := sha256.Sum256([]byte("retry " + id))
	return "t-" + hex.EncodeToString(sum[:6])
}
