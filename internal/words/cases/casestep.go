package cases

import "time"

// CaseStep is one rung's work on a case: what it read, what it found,
// what it did, what it decided and on what grounds, and what it cost.
// DueAt is when its rung must have answered, nil for no bound.
type CaseStep struct {
	ID        int64
	CaseID    int64
	Rung      int
	Actor     string
	StartedAt time.Time
	EndedAt   *time.Time
	Read      []CaseRead
	Found     string
	Did       []CaseAction
	Decision  string
	Grounds   string
	// Reason is the reason of a hand-up at full auto (factoryd.HandUpReasons),
	// "" for none
	Reason  string
	CostEUR float64
	Outcome string
	DueAt   *time.Time
	// CommentID is the issue comment of the face this step put, 0 on any
	// other step: each face of an ask case is an anchor its comments answer.
	CommentID int64
}

// Case step outcomes.
const (
	StepInProgress = "in_progress"
	StepResolved   = "resolved"
	StepHandedUp   = "handed_up"
	StepWithdrawn  = "withdrawn"
)
