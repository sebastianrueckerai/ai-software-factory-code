package gateresults

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"

// StepThinIssue is the timeline step of a card's thin-issue check: thin,
// who answered (model) at the label's p, and its line (reason).
const StepThinIssue = "thin_issue"

// StepTrack is the timeline step of the track step: the track a card
// whose filer named none goes on, direct or plan, and who decided it.
const StepTrack = "track"

// StepSizing is the step a run from before versionTrackOnce records.
const StepSizing = "sizing"

// TrackResult is the track step's answer to the workflow: the switch of a
// card the step puts on the plan track, nil when the card stays direct.
type TrackResult struct {
	ToPlan *plans.PlanSwitch
}
