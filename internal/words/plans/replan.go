package plans

import "time"

// StepReplan is the timeline step of a replan, on the plan card or on the
// direct card that goes to the planner: it is pending until the planner
// files its revision (replanned), the switch is refused (to_plan_refused),
// or the revert it waits for with off_main cannot start (off_main_failed).
const StepReplan = "replan"

// ReplanStep is the replan step's detail. Card is the card whose work goes
// back (the cut card, or a direct card replanned as itself), Stops the
// cards the replan stops, OffMain that the plan's merged cards come off
// main first (the revert's end sends the plan to its planner), Revision
// the plan's newest revision at the ask (0: none), Stage the stage a
// stage turn cuts ("" for any other replan, which revises the running
// one), Time when the step was written.
type ReplanStep struct {
	Origin   string    `json:"origin"`
	By       string    `json:"by,omitempty"`
	Comment  string    `json:"comment,omitempty"`
	Card     string    `json:"card,omitempty"`
	Work     string    `json:"work,omitempty"`
	Stops    []string  `json:"stops,omitempty"`
	OffMain  bool      `json:"off_main,omitempty"`
	Revision int       `json:"revision"`
	Stage    string    `json:"stage,omitempty"`
	Time     time.Time `json:"time"`
}

// ReplanChildResult is ReplanChild's answer: the child's closing reason,
// or Refused, which names the plan's state and the fitting action.
type ReplanChildResult struct{ Reason, Refused string }

// ReplanWait is ReplanStopped's answer: Stopped when the planner may run,
// else Open the stopped cards whose work still runs (stoppable); By and
// Comment are the person's name and note of their replan, or of the one a
// cut took.
type ReplanWait struct {
	Stopped     bool
	Open        []string
	By, Comment string
}

// ErrNoReplan refuses a person's Replan: it names the state of the card or
// its plan and the fitting action.
type ErrNoReplan string

func (e ErrNoReplan) Error() string { return string(e) }
