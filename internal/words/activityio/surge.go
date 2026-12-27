package activityio

import "time"

// ResumeSlot is AdmitResume's answer: Granted when the card holds a slot (a
// grant has moved it to running), else Ahead resumed cards come before it.
type ResumeSlot struct {
	Granted bool
	Ahead   int
}

// RunningRun is a TaskWorkflow run that runs: its task and its run id.
type RunningRun struct{ TaskID, RunID string }

// RoutineRunInput is one run of a routine: the project's name ("" for the
// factory's own routines) and the routine's. A run of an update routine
// that the scan starts names the units it moves, and Found, what the scan
// found, which its card and pull request say first.
type RoutineRunInput struct {
	Project, Routine string
	Trigger          string    // cron, merges, configuration-version, push-main, run-now, scan
	Due              time.Time // the scheduled time, the scan's for a scan, or now for the others
	Units            []string  `json:",omitempty"`
	// Needs are the fixed versions of what the scan found, by unit, each
	// "<package> <version>".
	Needs map[string][]string `json:",omitempty"`
	Found string              `json:",omitempty"`
}
