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

// CheckFinding is one finding the check-in's statement lists: its text
// exactly as the review, the session's stop lines or a change request
// raised it, and where it came from.
type CheckFinding struct {
	Text   string `json:"text"`
	Source string `json:"source"`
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

// CheckOutside is the reason kind of a red check whose cause lies outside
// the repository, such as the runner, the cluster or a service the job
// reaches: the factory runs the head's red checks again once, and a human
// decides once they fail again.
const CheckOutside = "outside_repository"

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
