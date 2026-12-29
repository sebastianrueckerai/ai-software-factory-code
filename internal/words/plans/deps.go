package plans

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// Dependency is a card another waits on, with its status. DeliveredBy,
// set at a plan's filing only, is the issue of the successor that
// delivered the card's work: the dependency is met and no edge stands.
// Replan, on a closed one, is the replan of its plan that stopped it.
type Dependency struct {
	TaskID      string
	Issue       int64
	Key         string // its plan key
	Status      string
	DeliveredBy int64
	Replan      *DepReplan `json:",omitempty"`
}

// DepReplan is the replan of plan #Plan that stopped a dependency:
// Revision 0 while its planner has not filed the revision, which may carry
// the dependency's work on, else the revision that filed with no card that
// does. Asks: the plan waits on a human, whose answer is the plan's ask.
type DepReplan struct {
	Plan     int64
	Revision int
	Asks     bool `json:",omitempty"`
}

// RevisionWaitLine opens the line of a card that waits for the revision of
// a replan that stopped its dependency (RevisionWait).
const RevisionWaitLine = "waits for the revision of plan #"

// RevisionWait is the line of a card whose dependencies deps wait for a
// pending replan's revision, "" for none: each plan's revision and the
// cards it may replace, and the plan's ask where it waits on a human.
func RevisionWait(deps []Dependency) string {
	var parts []string
	for _, d := range deps {
		if d.Replan == nil || d.Replan.Revision > 0 {
			continue
		}
		part := fmt.Sprintf("%d that replaces #%d", d.Replan.Plan, d.Issue)
		if d.Replan.Asks {
			part += fmt.Sprintf(", and plan #%d waits on a human's answer to its ask", d.Replan.Plan)
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return ""
	}
	return RevisionWaitLine + strings.Join(parts, "; the revision of plan #")
}

// DepState is where a card's dependencies stand: Ended, one that ended
// closed and no pending replan carries on; else Waiting, the open ones' issues ascending, a Failed one's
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

// RefileID is the id of the card that files card id's work again after a revert
// took it off main.
func RefileID(id string) string {
	sum := sha256.Sum256([]byte("refile " + id))
	return "t-" + hex.EncodeToString(sum[:6])
}
