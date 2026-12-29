package sessionfacts

// TripKind names why a session was killed mid-run.
type TripKind string

const (
	TripNoProgress TripKind = "no_progress"
	TripWallClock  TripKind = "wall_clock"
	TripRepetition TripKind = "repetition"
	TripShutdown   TripKind = "shutdown" // not a detector: factoryd is stopping
	// TripAgentEscalation: the agent called escalate,
	// TripAgentInfoRequest request_info and TripAgentToolRequest
	// request_tool; decided already, no supervisor call
	TripAgentEscalation  TripKind = "agent_escalation"
	TripAgentInfoRequest TripKind = "agent_info_request"
	TripAgentToolRequest TripKind = "agent_tool_request"
	// TripAgentCut: the agent called request_cut, TripAgentClose
	// request_close; the check-in judges it
	TripAgentCut   TripKind = "agent_cut"
	TripAgentClose TripKind = "agent_close"
	// TripAgentRevert: the agent called revert_card, and the revert applies;
	// decided already, no supervisor call
	TripAgentRevert TripKind = "agent_revert"
	// TripLoop: loopNudges nudges delivered with no new file content in between
	// (NudgeSent), or the provider's refusal of repeated calls
	// (sessionResult); a redirect, no supervisor call
	TripLoop TripKind = "loop"
	// TripReplan: a person asked for the card's replan, TripHold a human
	// put the card on hold; decided already, no supervisor call
	TripReplan TripKind = "replan"
	TripHold   TripKind = "hold"
)

// Trip is a detector firing: the kind, what it saw, and the session's
// findings so far. A wall-clock trip ends the session; every other trip
// goes to the supervisor model.
type Trip struct {
	Kind     TripKind
	Findings []string
	Detail   string    // what the detector saw, for the supervisor and the record
	Stuck    string    // the stuck rule's line, "" when the rule did not hold
	Key      string    `json:"-"` // which evidence tripped, so a continue resets only that
	Decided  *Decision `json:"-"`
}

// Trace detectors (architecture 6.6): cheap checks over the event stream
// for the trace a circling agent leaves. A trip of any of them, like a
// stall or reading without writing, calls the supervisor model.
const (
	TripSameFailure TripKind = "same_failure"
	TripSameCall    TripKind = "same_call"
	TripFlipFlop    TripKind = "flip_flop"
	TripChurn       TripKind = "churn"
	// TripCheckIn: no detector, the scheduled check-in (SupervisorConfig.CheckIn)
	TripCheckIn TripKind = "check_in"
	// progress detectors, their waits in the policy
	TripNoWrite TripKind = "no_write"
	// TripCheapCap: the start rung's first attempt ran its cap without a
	// push (roadmap 222, item 5)
	TripCheapCap TripKind = "cheap_cap"
	// TripEndedOnCut: the session ended on a model call cut at its
	// output limit
	TripEndedOnCut TripKind = "ended_on_cut"
	// TripSpendNoPush: the session spent its policy share of what the card had left at its start and nothing is pushed
	TripSpendNoPush TripKind = "spend_no_push"
)

// AgentAsks opens an agent escalation's reason, before its question;
// AgentAsksAuthor an information request's.
const (
	AgentAsks       = "The agent asks: "
	AgentAsksAuthor = "The agent asks the issue's author: "
)

// ToInt reads a number from an event detail: float64 after a JSON trip,
// int or int64 when built in process.
func ToInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}
