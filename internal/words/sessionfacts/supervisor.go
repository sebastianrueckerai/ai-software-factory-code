package sessionfacts

import (
	"encoding/json"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// Supervision (architecture 6.6) answers a detector trip in code first:
// a message into the session, a redirect when a message or nudge cannot
// be delivered or the session loops, retry_stronger (the workflow's next
// ladder rung) at the cheap cap. What code cannot answer, the check-in
// conversation decides; the actions below are the shared vocabulary.
type SupervisorAction string

const (
	ActionContinue      SupervisorAction = "continue"
	ActionMessage       SupervisorAction = "message"
	ActionEscalate      SupervisorAction = "escalate"
	ActionRedirect      SupervisorAction = "redirect"
	ActionRetryStronger SupervisorAction = "retry_stronger"
	// ActionReplan stops the session, its work pushed and kept, and the
	// planner cuts the card's remaining work into smaller cards.
	ActionReplan SupervisorAction = "replan"
	// ActionHold stops the session, its work pushed and kept, and the card
	// waits in Queued until its hold ends.
	ActionHold SupervisorAction = "hold"
	// ActionClose stops the session, which changed nothing, and the card
	// ends closed, because it needs no change.
	ActionClose SupervisorAction = "close"
	// ActionRevert stops the session, and the card's branch takes the revert of
	// the merge Decision.Merge in place of the session's work.
	ActionRevert SupervisorAction = "revert"
)

const ActionWait SupervisorAction = "wait" // extend the run's bound once by its own length

type Decision struct {
	Action   SupervisorAction `json:"action"`
	Guidance string           `json:"guidance,omitempty"`
	Reason   string           `json:"reason,omitempty"`
	// Choices are the answers the agent offered with its own escalation,
	// Tool and Need its request_tool's; never fields of the supervisor
	// model's answer.
	Choices    []string `json:"-"`
	Tool, Need string   `json:"-"`
	// Merge is the merge commit that a revert_card takes off main.
	Merge string `json:"-"`
	// Asked are the typed facts of the agent's escalation or request for
	// information.
	Asked *casekinds.AskFacts `json:"-"`
	// Judged: a check-in model chose this action on the trip (a stuck
	// trip's handover), not a fixed rule or a fallback.
	Judged bool `json:"-"`
}

// CostState is the deterministic cost and state block factoryd injects into
// its supervisor inputs: the task row's settled figures (budget, spent,
// remaining), its model calls and their tokens from the audit table, and
// the task's status. factoryd assembles it from its store, never from the
// agent.
type CostState struct {
	BudgetEUR    float64 `json:"budget_eur"`
	SpentEUR     float64 `json:"spent_eur"`
	HeldEUR      float64 `json:"held_eur,omitempty"`
	RemainingEUR float64 `json:"remaining_eur"`
	ReserveEUR   float64 `json:"reserve_eur,omitempty"`
	Calls        int     `json:"calls"`
	PromptTokens int     `json:"prompt_tokens"`
	CachedTokens int     `json:"cached_tokens"`
	OutputTokens int     `json:"output_tokens"`
	State        string  `json:"state"`
}

// Line renders the cost and state block as the one JSON object every
// supervisor input carries it as.
func (c CostState) Line() string {
	b, _ := json.Marshal(c) // #nosec G104 -- plain numbers and a status word
	return string(b)
}

// TripReport is the detector's side of the check-in's input.
type TripReport struct {
	Detector TripKind `json:"detector"`
	Detail   string   `json:"detail"`
	Stuck    string   `json:"stuck,omitempty"`
	// Climbs: a handover on a stuck trip moves the work to the stronger
	// model (the session is not on it yet)
	Climbs bool `json:"climbs,omitempty"`
}
