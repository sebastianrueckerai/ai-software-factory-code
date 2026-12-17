package kernel

import "time"

// RoutineRun is one run of a routine, written when it begins and ended
// when its card ends.
type RoutineRun struct {
	Project, Routine string
	Run              int
	Due              time.Time
	Started          time.Time
	Ended            time.Time // zero while the card is open
	Trigger          string    // cron, merges, configuration-version, push-main, run-now
	TaskID           string
	Issue            int64
	Outcome          string // filed, held, skipped, no change, reported, gone, merged, closed, failed, done
	Note             string
	CostEUR          float64
	// LoopWorkflowID and LoopRunID name the workflow execution that runs
	// the loop of a bump run (bumpLoop), "" for a run that files none.
	LoopWorkflowID, LoopRunID string
}
