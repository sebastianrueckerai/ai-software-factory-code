package sessionfacts

import "time"

// CheckInGate is the check-in's moment at a gate return: findings came back
// from a round and the next session is not bought yet. Plan E adds the
// in-session and dead-session moments on the same machinery.
const CheckInGate = "gate"

// CheckInSession is the check-in's moment inside a running session: a
// detector tripped and the session's next step is the decision.
const CheckInSession = "session"

// CheckInDead is the check-in's moment before a fresh session: the session
// before it ended without a result and its handover is still unwritten.
const CheckInDead = "dead"

// The check-in's verdict on one finding.
const (
	CheckConfirmed = "confirmed"
	CheckDropped   = "dropped"
	CheckRemark    = "remark"
)

const CheckHandover = "handover"

const (
	CheckSpend       = "spend_above_policy"
	CheckPolicyClass = "change_needs_human_approval"
)

// The reason kinds of a check-in that failed: the factory's own failure,
// not a stop only a human can act on. Its cap on time or calls, or an
// answer it could not give in a readable shape.
const (
	CheckTimeCap    = "checkin_time_cap"
	CheckCallCap    = "checkin_call_cap"
	CheckUnreadable = "checkin_unreadable"
)

// CheckFinding is one finding the check-in judges: its text exactly as the
// review, the session's stop lines or a change request raised it, where it
// came from, and how many earlier check-ins confirmed or dropped it. Its
// place in the ask is its stable short id (findingKey), which the statement
// names beside the text and the answer echoes instead of the wording.
type CheckFinding struct {
	Text           string `json:"text"`
	Source         string `json:"source"`
	PriorConfirmed int    `json:"prior_confirmed,omitempty"`
	PriorDropped   int    `json:"prior_dropped,omitempty"`
	// Group is the id of the earlier finding this one already counts under
	// (see PriorFinding); "" when it counts under none.
	Group string `json:"group,omitempty"`
}

// PriorFinding is an earlier finding the check-ins judged, with every
// verdict given on it and on the findings they named as repeats of it. Its
// id is the finding id (findingID) of its first wording.
type PriorFinding struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Confirmed int    `json:"confirmed,omitempty"`
	Dropped   int    `json:"dropped,omitempty"`
}

// CheckVerdict is the check-in's verdict on one finding, keyed by its text
// on the review beside the adjudications. Evidence is what a drop stands
// on, as code read it, and Why the sentence the check-in gave with it;
// Round is the round of the review the verdict rode.
type CheckVerdict struct {
	State    string `json:"state"`
	Evidence string `json:"evidence,omitempty"`
	Why      string `json:"why,omitempty"`
	Round    int    `json:"round,omitempty"`
	// Repeats is the id of the earlier finding (PriorFinding) the check-in
	// named this one a repeat of.
	Repeats string `json:"repeats,omitempty"`
}

// CheckInRecord is one check-in's record for the timeline: the model under
// its alias, the session and the parent session whose record it read, the
// moment, the sizes of the statement and the tail, every call with its
// result size, a scheduled check-in's stop's failure and the lines of the
// session's record it named, and the cost and duration of the whole
// conversation.
type CheckInRecord struct {
	Model          string        `json:"model"`
	Session        string        `json:"session"`
	ParentSession  string        `json:"parent_session"`
	Moment         string        `json:"moment"`
	StatementBytes int           `json:"statement_bytes"`
	TailBytes      int           `json:"tail_bytes"`
	Calls          []CheckCall   `json:"calls,omitempty"`
	ToolCalls      int           `json:"tool_calls"`
	Decision       string        `json:"decision"`
	ReasonKind     string        `json:"reason_kind"`
	Reason         string        `json:"reason"`
	Guidance       string        `json:"guidance,omitempty"`
	Failure        string        `json:"failure,omitempty"`
	Steps          []int         `json:"steps,omitempty"`
	CostEUR        float64       `json:"cost_eur"`
	Duration       time.Duration `json:"duration"`
}

// CheckCall is one call of the check-in's conversation, a model call or a
// tool's execution, with the size of what came back.
type CheckCall struct {
	Name        string        `json:"name"`
	Args        string        `json:"args,omitempty"`
	ResultBytes int           `json:"result_bytes"`
	Duration    time.Duration `json:"duration"`
}

// The reason kinds of a human ask: only a human can act.
const (
	CheckGoalConflict = "goal_conflict"
	CheckAccess       = "access_factory_lacks"
)

// checkinTimeCapStop is the reason a check-in gave no answer within its
// time (limits.checkin_time): the card stops as at the call cap.
const checkinTimeCapStop = "check-in time cap reached"

// CheckinCapStop is a cap stop's reason: stop, then the cap the check-in
// ran with.
func CheckinCapStop(stop, cap string) string { return stop + " after " + cap }

// CheckinTimeCapStop is the reason of a check-in stopped at its time cap.
func CheckinTimeCapStop(timeCap time.Duration) string {
	return CheckinCapStop(checkinTimeCapStop, timeCap.String())
}

// CheckinRefusedReason opens the reason of a check-in whose every call the
// provider refused.
const CheckinRefusedReason = "check-in calls refused: "

// CheckinFailedKind says kind is a check-in that failed: its time cap, its
// call cap, or an answer unreadable twice.
func CheckinFailedKind(kind string) bool {
	return kind == CheckTimeCap || kind == CheckCallCap || kind == CheckUnreadable
}
