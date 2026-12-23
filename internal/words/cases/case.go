// Package cases holds the vocabulary of a case, the problem a card stopped
// on: the case and its facts, the action table with each action's
// refusals, the answers a human or a rung may give, the ask, and the room
// of sessions, time and money an answer may draw. It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package cases

import (
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// Case is one problem on a card, from its opening to its end. Follows is
// the case it comes after, 0 for none; CommentID is the comment of its newest
// face, read from its face steps, 0 for none. OwnerRung is the rung that
// owns its next move: 0 on an open opening, 3 on one at the human. WakeOn
// are the events that end its wait, and NextWakeAt is when the case-wake
// pass wakes it if none does, nil for never; an opener gives it.
// SetCaseWake sets all three.
type Case struct {
	ID         int64
	TaskID     string
	Repository string
	Kind       casekinds.CaseKind
	StateKey   string
	Status     string
	Problem    string
	Facts      map[string]any
	Money      *CaseMoney
	CommentID  int64
	Follows    int64
	OpenedAt   time.Time
	ResolvedAt *time.Time
	Resolution *CaseResolution
	OwnerRung  int
	NextWakeAt *time.Time
	WakeOn     []string
	// Edit is the card editor's text of the case, nil until it wrote one;
	// EditError marks an editor that failed.
	Edit      *CardEdit
	EditError string
}

// Case statuses. An open or at_human case is live: a task has at most one
// live case per kind and state key.
const (
	CaseOpen      = "open"
	CaseAtHuman   = "at_human"
	CaseResolved  = "resolved"
	CaseWithdrawn = "withdrawn"
)

// CaseLiveStatuses are a live case's statuses, the predicate of the
// cases_open_key index.
const CaseLiveStatuses = `('open', 'at_human')`

// CaseLive is the SQL test for a live case in a query on cases alone.
const CaseLive = `status IN ` + CaseLiveStatuses

// CardEdit is the card editor's text of a case. Effects holds the effect
// sentence of each choice by the choice's value. AskAt is the time of the
// ask the editor read: a newer ask makes the edit stale.
type CardEdit struct {
	Headline string            `json:"headline"`
	Summary  string            `json:"summary"`
	Effects  map[string]string `json:"effects,omitempty"`
	Detail   string            `json:"detail,omitempty"`
	AskAt    time.Time         `json:"ask_at,omitzero"`
}

// CaseMoney is the money a case is about: the budget of kind, what is
// spent of it and what one more session buys.
type CaseMoney struct {
	Kind      string  `json:"kind"`
	BudgetEUR float64 `json:"budget_eur"`
	SpentEUR  float64 `json:"spent_eur"`
	Buys      string  `json:"buys,omitempty"`
}

// CaseResolution is how a case ended: who ended it, on which rung, with
// which action and why.
type CaseResolution struct {
	By     string         `json:"by"`
	Rung   int            `json:"rung"`
	Action string         `json:"action"`
	Args   map[string]any `json:"args,omitempty"`
	Reason string         `json:"reason,omitempty"`
}

// CaseRead is one tool call a step read through.
type CaseRead struct {
	Tool  string `json:"tool"`
	Args  string `json:"args,omitempty"`
	Bytes int    `json:"bytes"`
}

// CaseAction is one action a step took.
type CaseAction struct {
	Action string         `json:"action"`
	Args   map[string]any `json:"args,omitempty"`
	Room   *RoomAsk       `json:"room,omitempty"`
	Result string         `json:"result,omitempty"`
}

// Preselected is the action as the question_asked row carries it for the
// face to preselect.
func (a CaseAction) Preselected() map[string]any {
	return map[string]any{"action": a.Action, "args": a.Args, "room": a.Room}
}

// CaseState is what the store holds of a case a run waits on: the comment
// of its face, 0 while it has none, and whether the case ended.
type CaseState struct {
	Comment int64 `json:"comment"`
	Ended   bool  `json:"ended"`
}

// WithdrawnRow is the detail of the question_withdrawn row that records
// the factory's close of case c at the human for reason: the case, its
// face's question and, when the reason names a time, the moments said
// holds for it.
func WithdrawnRow(c Case, reason string, said kernel.Moments) map[string]any {
	row := map[string]any{"case_id": c.ID, "case_kind": string(c.Kind), "reason": reason}
	if q := textutil.Truncate(CaseQuestion(c), 300); q != "" {
		row["question"] = q
	}
	if m := said.In(reason); len(m) > 0 {
		row["moments"] = m
	}
	return row
}

// AnsweredOnCard reports whether an answer on the card ends a case of
// kind k: every kind but those with OwnAnswer, whose own answers end them.
func AnsweredOnCard(k casekinds.CaseKind) bool { return !KindRow(k).OwnAnswer }

var FinalStatuses = manual.FinalStatuses

// DonePlanFlags are the monitor flags a done plan opens a case for: its
// cards build on, and a promise of the plan with no test, with none the
// prover could write, or with one the cards cannot make pass fails the
// plan's last card after its sessions are paid. Each takes the plan's
// replan although the plan is done (EndedAlso).
var DonePlanFlags = []string{"proof_cannot_pass", "prover_refused_thrice", "proofs_missing"}

// MinSession is the least agent time a session starts with, or the whole
// agent time when that is shorter: pod start and the first build take one
// to two minutes.
const MinSession = 5 * time.Minute

// AnswerSlice is the agent time an answer leaves the next session under
// the cap: a quarter of it, never under the 5 minutes a session needs to
// start, never over the cap itself.
func AnswerSlice(cap time.Duration) time.Duration {
	return max(cap/4, min(MinSession, cap))
}

// EscalationQuestion is an escalation reason's first line. An agent's
// question rides typed beside its reason (AskFacts), and its readers take
// that.
func EscalationQuestion(reason string) string {
	q, _, _ := strings.Cut(reason, "\n")
	return q
}

// CaseKinds are every kind a case is opened as, in the order casekinds
// declares them.
func CaseKinds() []casekinds.CaseKind {
	return []casekinds.CaseKind{
		casekinds.CaseSessionCap, casekinds.CaseAgentTimeCap, casekinds.CaseBudgetFloor, casekinds.CaseDayCap, casekinds.CaseMonthCap, casekinds.CaseFactoryMonthCap, casekinds.CaseProjectCap,
		casekinds.CaseCheckinHuman, casekinds.CaseCheckinShare, casekinds.CaseCheckinFailed, casekinds.CaseGateStop, casekinds.CaseFindingsRepeated,
		casekinds.CaseDependencyClosed, casekinds.CaseDependencyFailed, casekinds.CaseWaitExpired, casekinds.CasePodNeverStarted, casekinds.CaseProviderRefused,
		casekinds.CaseNoAnswer, casekinds.CaseContentFilter, casekinds.CaseImageWait, casekinds.CaseScreeningSuspect, casekinds.CaseAgentEscalate,
		casekinds.CaseAgentRequestInfo, casekinds.CasePlanQuestion, casekinds.CasePlanConfirmation, casekinds.CaseMergeApproval, casekinds.CaseHumanCard,
		casekinds.CaseOther, casekinds.CaseMonitorFlag, casekinds.CaseJudgmentBudget, casekinds.CasePolicyClass, casekinds.CaseRedMain, casekinds.CaseRollHeld,
		casekinds.CaseConfigRefused, casekinds.CasePlanCriteria, casekinds.CasePlanHeld, casekinds.CaseProviderFreeze, casekinds.CasePlatformFault, casekinds.CasePlatformDeaths,
		casekinds.CaseProviderOutage, casekinds.CaseWakeReply, casekinds.CaseArchitecture, casekinds.CaseRollRevert,
	}
}

// PlanWaitCase says case c is the case of plan t's wait on its failed card
// (ownFailedCard): it sits beside the plan, which no run holds.
func PlanWaitCase(c Case, t kernel.Task) bool {
	return c.Kind == casekinds.CaseDependencyFailed && t.Track == policy.TrackPlan
}
