package kernel

import (
	"encoding/json"
	"time"
)

// Approval kinds: a task's pull request through its gates, a commissioning
// request (cloudres files these), a planner's plan.
const (
	ApprovalMerge    = "merge"
	ApprovalResource = "resource"
	// ApprovalPlan is a plan revision that waits for its open questions'
	// answers (Spec a PlanSpec).
	ApprovalPlan = "plan"
	// ApprovalCriteria is a plan's gap question (the spec-intake concept,
	// pieces 7 and 8): every card of it ended with a criterion still open;
	// the approver grants one more bounded card or waives (Spec a
	// CriteriaSpec).
	ApprovalCriteria = "criteria"
	// ApprovalCriteriaRerun is a plan every card of which ended with
	// criteria no verdict row holds, a review that never judged them: the approver
	// grants one more bounded card, waives, or confirms the delivered cards
	// (Spec a CriteriaSpec).
	ApprovalCriteriaRerun = "criteria_rerun"
)

// RequestSuperseded is the status of a request the factory closed because
// a newer request or a new attempt replaced it.
const RequestSuperseded = "superseded"

// ApprovalRequest is a decision the factory waits on a human for:
// kind merge is a task's pull request through its gates (Spec a
// MergeSpec), kind resource a commissioning request (Task 53). Status:
// pending, approved, denied (a refusal) or superseded (replaced by a newer
// request or a new attempt: nobody refused it).
type ApprovalRequest struct {
	ID           int64
	Kind         string
	TaskID       string
	Project      string // owner/name
	PRNumber     int64  // 0 (null) for a resource
	Spec         json.RawMessage
	Reason       string
	MonthlyEUR   *float64
	Status       string
	DecidedBy    string
	DecidedAt    *time.Time
	DecisionNote string
	CreatedAt    time.Time
}
