package activityio

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"

const (
	ChecksSuccess gateresults.ChecksState = "success"
	ChecksFailure gateresults.ChecksState = "failure"
	ChecksTimeout gateresults.ChecksState = "timeout"
	// ChecksPending is HeadChecks' answer for a head whose checks have
	// not settled (still running, or none reported yet): not red — the
	// approval stage waits their conclusion out.
	ChecksPending gateresults.ChecksState = "pending"
	// ChecksNoRun is the checks stage's wait's answer for a head no check
	// reported on within checksNoRunAfter: Forgejo started no run.
	ChecksNoRun gateresults.ChecksState = "no_run"
	// ChecksMoved is the checks stage's wait's answer once the pull
	// request's head is no longer the head it waits on: Head names it.
	ChecksMoved gateresults.ChecksState = "moved"
	// ChecksHeld is the checks wait's answer when the pause of a part's move
	// held the checks back, or a job that ended without a verdict runs again:
	// the wait starts again with its whole time.
	ChecksHeld gateresults.ChecksState = "held"
	// ChecksMainRed is the checks stage's wait's answer for a head that fails
	// only what a red main fails too: the wait starts again, and once main is
	// green the head merges main in before its checks run again.
	ChecksMainRed gateresults.ChecksState = "main_red"
)

type ChecksResult struct {
	State    gateresults.ChecksState
	Findings []string
	// Failed is each Failed check of a failure, as its finding names it.
	Failed []FailedCheck `json:",omitempty"`
	// NoRunner says the checks are pending because no runner took any of
	// their jobs.
	NoRunner bool `json:",omitempty"`
	// Head is the pull request's head a ChecksMoved names.
	Head string `json:",omitempty"`
}

// FailedCheck is one failed check of a head: the status's name, the last
// lines of its job's log, and OnMain when main's head fails the same check.
type FailedCheck struct {
	Name, Tail string
	OnMain     bool `json:",omitempty"`
}
