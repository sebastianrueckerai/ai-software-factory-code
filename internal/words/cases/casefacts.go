package cases

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// CaseFacts is what the ladder knows about a case when it decides: the
// state of the work, the money, the open findings, the dependencies and
// what the pool still holds. Stored as the case's facts.
type CaseFacts struct {
	// Kind is the kind of the case the facts are weighed for, "" for an
	// answer on no case.
	Kind casekinds.CaseKind `json:"kind,omitempty"`
	// Gate is the activity a gate stop's case names, "" for any other case.
	Gate string `json:"gate,omitempty"`
	// Final is the card's status once it ended, "" while it lives.
	Final          string `json:"final,omitempty"`
	Head           string `json:"head,omitempty"`
	PR             int64  `json:"pr,omitempty"`
	Factory        bool   `json:"factory,omitempty"`         // the pull request is one factoryd opened
	PROpen         bool   `json:"pr_open,omitempty"`         // PR is set and the card neither merged nor ended
	MergeConflict  string `json:"merge_conflict,omitempty"`  // Forgejo's refusal to merge main into Head, while PROpen (standingConflict)
	Checks         string `json:"checks,omitempty"`          // green, red, pending or ""
	ChecksHead     string `json:"checks_head,omitempty"`     // the head Checks reads when not Head: the one whose green the merge queue's cheap turn kept for Head
	ReviewApproved bool   `json:"review_approved,omitempty"` // the newest model_review on Head was reviewed and approved
	RerunOnHead    bool   `json:"rerun_on_head,omitempty"`   // Head's checks ran again, or a rerun made Head
	WaitedOnHead   bool   `json:"waited_on_head,omitempty"`  // a case on Head ran its stopped checks wait again
	NoRunner       bool   `json:"no_runner,omitempty"`       // every check on Head still waits for a runner: none took a job
	Stage          string `json:"stage,omitempty"`           // the gate the card is in
	Attempts       int    `json:"attempts"`
	SessionCap     int    `json:"session_cap"`
	// AgentTimeS is the agent time the card used and AgentTimeCapS its cap,
	// the class's plus what was added, in seconds with their fraction;
	// OwnTimeS is the class's cap alone. SessionLeastS is what a session
	// needs to start, as the run reads it: MinSession, or the card's agent
	// time when shorter. The caps and the least are
	// 0 when the config is unread.
	AgentTimeS    float64 `json:"agent_time_s"`
	AgentTimeCapS float64 `json:"agent_time_cap_s"`
	OwnTimeS      float64 `json:"own_time_s,omitempty"`
	SessionLeastS float64 `json:"session_least_s"`
	// Model is the model the next session runs on, "" when none is known
	// yet: the class's session_model, else the one the run's trip names,
	// else the card's last session's.
	Model      string  `json:"model,omitempty"`
	BudgetEUR  float64 `json:"budget_eur"`
	SpentEUR   float64 `json:"spent_eur"`   // Task.EnforcedSpent()
	LeftEUR    float64 `json:"left_eur"`    // Task.Left()
	ReserveEUR float64 `json:"reserve_eur"` // the gate reserve a session's ceiling holds out of LeftEUR
	FloorEUR   float64 `json:"floor_eur"`   // what the next opening on Model needs, as the run's floor reads it (needOf), else the policy's floor
	// FloorFree: the run's floor funds the next session unweighed, with no
	// price source (funded).
	FloorFree bool `json:"floor_free,omitempty"`
	// CapWait is the cap wait the run's floor would ask before the next
	// session (Funding): the day's, the month's or the project's cap
	// binding before the card's own budget, as its question line
	// (capWaitReason) says when it lifts and what raises it; "" for none.
	CapWait string `json:"cap_wait,omitempty"`
	// CapDecision is the decision of the cap CapWait waits on
	// (policy.Refused*), "" for none.
	CapDecision string `json:"cap_decision,omitempty"`
	// CapTurn is when the cap CapWait names turns, the instant its words
	// name.
	CapTurn    time.Time `json:"cap_turn,omitzero"`
	CeilingEUR float64   `json:"ceiling_eur"`        // the card's own, else CardCeiling
	Findings   []string  `json:"findings,omitempty"` // the finding ids (findingID) Head's newest checks, review and audit raised
	// FindingTexts maps each of Findings to its text.
	FindingTexts map[string]string `json:"finding_texts,omitempty"`
	// FindingOrder lists Findings in the order the gates raised them.
	FindingOrder []string `json:"finding_order,omitempty"`
	// ReviewFindings are those of Findings Head's newest review raised, the
	// findings a human's overrule of the review drops; AuditFindings are
	// those Head's newest audit raised. A money or cap ask leads with them
	// while they stand unresolved (findingsLead).
	ReviewFindings []string `json:"review_findings,omitempty"`
	AuditFindings  []string `json:"audit_findings,omitempty"`
	// AuditConfirmable are those of AuditFindings at a file, the ones a
	// human's confirm_audit covers.
	AuditConfirmable []string `json:"audit_confirmable,omitempty"`
	// FailedTests are the tests the red checks on Head failed, read when
	// Checks is red; HeadCommits are the pull request's commits after the
	// newest session's push, each "<sha8> <author> <subject>".
	FailedTests []gateresults.FailedTest `json:"failed_tests,omitempty"`
	HeadCommits []string                 `json:"head_commits,omitempty"`
	// LastDrawAt is the time of the card's newest draw from the pool when
	// its row recorded the head and the checks then: DrawHead and
	// DrawChecks. A draw from before rows recorded them leaves all three
	// empty, and DrawFindings too.
	LastDrawAt *time.Time `json:"last_draw_at,omitempty"`
	DrawHead   string     `json:"draw_head,omitempty"`
	DrawChecks string     `json:"draw_checks,omitempty"`
	// DrawFindings are the finding ids the newest draw's row recorded,
	// nil when it recorded none, which is not the empty list.
	DrawFindings []string `json:"draw_findings"`
	// DrawFromSessions is the count of sessions the newest draw's row
	// recorded its estimate from, the card's attempts at the draw; 0 for a
	// row that recorded none.
	DrawFromSessions int  `json:"draw_from_sessions,omitempty"`
	PushedSinceDraw  bool `json:"pushed_since_draw,omitempty"`
	// RevisedSinceDraw is set when a planner filed a revision or stored a
	// step's part or a draft's item since the last draw: what a planner's
	// draw buys, as a push does for an agent.
	RevisedSinceDraw bool `json:"revised_since_draw,omitempty"`
	// TimeDraw is the newest draw that raised agent time, the one an agent
	// time stop weighs: a fund or a sessions extend beside it raised
	// nothing that stop names.
	TimeDraw *DrawFacts `json:"time_draw,omitempty"`
	// UnreadGates are the gates (the review, the audit) the card's rows say
	// did not run, which rung 2's merge approval is refused on
	UnreadGates []string `json:"unread_gates,omitempty"`
	// RiskClass is the risk class a merge approval's change has, "" for any
	// other case, and HumanClasses, on a merge approval alone, the classes
	// whose merge the policy keeps with a human (policy.Risk.HumanClasses).
	// Kept is why the change itself keeps a human on its merge, whatever its class.
	RiskClass    string   `json:"risk_class,omitempty"`
	Kept         string   `json:"kept,omitempty"`
	HumanClasses []string `json:"human_classes,omitempty"`
	// HandedUp, on a merge approval alone, is how the factory agent's
	// newest step left it to the human, in the factory's words: it handed
	// it up, did not answer in time, or could not judge it; "" before such
	// a step.
	HandedUp string `json:"handed_up,omitempty"`
	// ApprovedOn, on a merge approval alone, is the earlier case of its
	// pull request and head that rung 2's approve_merge resolved, whose
	// merge did not land; 0 for none.
	ApprovedOn int64 `json:"approved_on,omitempty"`
	// NoIssue: a queued work card the intake never linked to an issue, a plan's row whose issue did not link; a report card has none by design.
	NoIssue bool `json:"no_issue,omitempty"`
	// Report: a report card, whose stops run the report again or end it.
	Report bool `json:"report,omitempty"`
	// Part: the card of a part's move, which only its own run may end.
	Part bool `json:"part,omitempty"`
	// FreezeCard is the open freeze card of the provider freeze that holds
	// the card (freezeCardOf), "" when none does: the retry ends it.
	FreezeCard string `json:"freeze_card,omitempty"`
	// NoFreeze says why no freeze a retry ends holds a card that waits on
	// the provider, or a freeze card itself, and what follows; "" for any
	// other card.
	NoFreeze string `json:"no_freeze,omitempty"`
	// Criteria: the card is the integration or a delta card of a plan whose
	// criteria a human judges on its merge
	Criteria bool `json:"criteria,omitempty"`
	// ApprovalKind is the kind of the approval request a case of a plan's criteria or a merge holds
	ApprovalKind string `json:"approval_kind,omitempty"`
	// Runnable are the promises of a criteria request no verdict judged
	// that a run of the factory checks: a test, an invariant or a
	// judgement whose proof it holds
	Runnable []string `json:"runnable,omitempty"`
	// Settled: every promise a criteria request asks about stands met or
	// dropped as its rows read now; Undelivered: a card of its plan is not
	// delivered yet; ClosesItself: the close check then closes the plan by
	// itself; ClosedCard: a card of its plan ended closed, so the work is
	// enough only with the human's evidence. A request's page carries all
	// four (CardPages).
	Settled      bool `json:"settled,omitempty"`
	Undelivered  bool `json:"undelivered,omitempty"`
	ClosesItself bool `json:"closes_itself,omitempty"`
	ClosedCard   bool `json:"closed_card,omitempty"`
	Pushed       bool `json:"pushed,omitempty"` // a session pushed a branch head
	// BranchRead: the card's branch on the fork was read. BranchHead is its
	// head while main lacks it, "" when the fork holds no branch for the
	// card past its base or main holds its head (workAhead).
	BranchRead   bool      `json:"branch_read,omitempty"`
	BranchHead   string    `json:"branch_head,omitempty"`
	Dependencies []DepFact `json:"dependencies,omitempty"`
	// Waiters counts the cards that wait for this one and have not ended
	Waiters int `json:"waiters,omitempty"`
	// AnswersFor is the rung a refusal lists a stop's answers for
	// (stopAnswers), 0 for the card's whole list
	AnswersFor int    `json:"-"`
	Planner    bool   `json:"planner,omitempty"` // the card is a plan, whose sessions file revisions and push nothing
	Plan       string `json:"plan,omitempty"`    // the plan's task id, for a plan or a plan's card
	// PlanIssue, PlanName and PlanStatus name the plan of a plan's card and
	// Siblings are its other keys' cards (PlanWaits), by issue; all empty
	// for a direct card.
	PlanIssue  int64         `json:"plan_issue,omitempty"`
	PlanName   string        `json:"plan_name,omitempty"`
	PlanStatus string        `json:"plan_status,omitempty"`
	Siblings   []SiblingFact `json:"siblings,omitempty"`
	Running    bool          `json:"running,omitempty"` // a session is live: the card runs and holds a live session row
	// AtHuman: the case waits at the human. A rung's draw on an agent's
	// question then comes from a human's thread, not from a rung working
	// the case by itself.
	AtHuman      bool   `json:"at_human,omitempty"`
	Autonomy     string `json:"autonomy"`
	OpenCriteria int    `json:"open_criteria,omitempty"` // the plan's criteria neither met nor waived, as its Close counts them (PlanOpenCriteria)
	// Hold is the hold that keeps the card from starting, "card #N is " and
	// its line (HoldView), "" for none; PlanHold is the same of a held card
	// of its plan, read through the successors its cards were cut into.
	Hold         string      `json:"hold,omitempty"`
	PlanHold     string      `json:"plan_hold,omitempty"`
	PoolLeft     policy.Draw `json:"pool_left"`
	CardDrawLeft policy.Draw `json:"card_draw_left"`
	Partial      []string    `json:"partial,omitempty"` // the readers that failed, by name; an entry may carry the read's error after the name and ": "
	// Flag and Wait are the monitor flag a monitor case holds and the wait it
	// names; RunGone: the card is live and runs a workflow, and none runs.
	Flag    string `json:"flag,omitempty"`
	Wait    string `json:"wait,omitempty"`
	RunGone bool   `json:"run_gone,omitempty"`
	// Holdouts are the extra promises drop_promise offers to drop, by the row of
	// each (PlanProof.Idx): those the flag proof_cannot_pass names, else
	// the card's OpenHoldouts as the case recorded them when it opened.
	Holdouts []int `json:"holdouts,omitempty"`
	// Returnable are the Holdouts whose tests never went back to the prover:
	// return_test sends back those alone.
	Returnable []int `json:"returnable,omitempty"`
	// OpenHoldouts are, on a plan's integration or delta card, the extra
	// promises whose tests its criteria gate opened and no gate found met.
	OpenHoldouts []int `json:"open_holdouts,omitempty"`
	// NoKeep, on a roll-revert case alone: main or the data of before the
	// change is back, so Keep the change is no answer.
	NoKeep bool `json:"no_keep,omitempty"`
	// Death is the death record of the session before the stop.
	Death *kube.DeathRecord `json:"death,omitempty"`
	// PosterGrant: the issue author's answer to an information request
	// still buys the session it starts (grantPoster).
	PosterGrant bool `json:"poster_grant,omitempty"`
	// LastSession is the card's newest session as a stop's story tells it,
	// nil when the timeline names none.
	LastSession *LastSessionFacts `json:"last_session,omitempty"`
	// DayCapEUR and MonthCapEUR are the factory's spending limits and
	// ProjectCapEUR the project's for the month, as the policy in force
	// sets them (0 for a project with none); SpendShare is the share of
	// what a card had left at a session's start that the session may spend
	// with nothing pushed before a human looks.
	DayCapEUR     float64 `json:"day_cap_eur,omitempty"`
	MonthCapEUR   float64 `json:"month_cap_eur,omitempty"`
	ProjectCapEUR float64 `json:"project_cap_eur,omitempty"`
	SpendShare    float64 `json:"spend_share,omitempty"`
	// MonthLeftEUR is the project's money left this month, as the gateway
	// admits calls against it (policy.ReadFree): the smaller of the
	// project's headroom under its cap and the factory's month headroom.
	MonthLeftEUR float64 `json:"month_left_eur"`

	// weighing: the facts are those a stop's answer list is weighed on,
	// whose refusals list no answers of their own (stopAnswers)
	weighing bool
}

// ReadWhole says f holds every read a question's face weighs: its limits,
// the card's events and its checks. A face stored on less would lose the
// draw a missing read keeps off it.
func (f CaseFacts) ReadWhole() bool {
	_, read := f.NoSession(false, false)
	return read && !slices.ContainsFunc(f.Partial, func(p string) bool { return p == "events" || p == "checks" })
}

// Said are the instants a refusal on f names (HumanRefusal): the turn of
// the cap it waits on and the time of its last draw.
func (f CaseFacts) Said() kernel.Moments {
	var said kernel.Moments
	if f.CapWait != "" && !f.CapTurn.IsZero() {
		said.Say(f.CapTurn, kernel.LayoutRFC3339)
	}
	if d, _ := weighedDraw(f); !d.At.IsZero() {
		said.Say(d.At, kernel.LayoutClock)
	}
	return said
}

// AtCap is f as the human meets it: a question of the agent's that no
// session can answer is the case of the cap that keeps the session off,
// in the run's order (noSession), one decision at a time. Any other f is
// itself.
func (f CaseFacts) AtCap() CaseFacts {
	if KindRow(f.Kind).Question {
		if k, _ := f.authorGranted().NoSession(false, false); k != "" {
			f.Kind = k
		}
	}
	return f
}

// authorGranted is f with what the issue author's answer to an
// information request buys while the run grants it (PosterGrant): one
// more session, and the agent time a session needs.
func (f CaseFacts) authorGranted() CaseFacts {
	if f.Kind != casekinds.CaseAgentRequestInfo || !f.PosterGrant {
		return f
	}
	if f.SessionCap > 0 {
		f.SessionCap = max(f.SessionCap, f.Attempts+1)
	}
	if f.AgentTimeCapS > 0 {
		f.AgentTimeCapS = max(f.AgentTimeCapS, f.AgentTimeS+f.SessionLeastS)
	}
	return f
}

// withDraw is f with the room r gives beside its action counted: the
// starts and agent time raise the caps, the money the room left to spend,
// so a decision that rides a room is weighed as one record.
func (f CaseFacts) withDraw(r Resolution) CaseFacts {
	room, ok := r.GivenRoom(f)
	if !ok {
		return f
	}
	f.SessionCap += room.Starts
	f.AgentTimeCapS += room.AgentTime.Seconds()
	f.LeftEUR += room.EUR
	return f
}

// ForRung is f for a refusal rung alone reads: the stop's answers it lists
// are those rung may take.
func (f CaseFacts) ForRung(rung int) CaseFacts {
	f.AnswersFor = rung
	return f
}

// SessionLeft is the budget a session may spend, the headroom SessionFunded
// reads: what the card has left less the gate reserve held for its gates.
func (f CaseFacts) SessionLeft() float64 { return policy.SessionHeadroom(f.LeftEUR, f.ReserveEUR) }

// agentTime is f's agent-time cap, what is left of it and what a session
// needs to start.
func (f CaseFacts) agentTime() (limit, left, need time.Duration) {
	limit = Seconds(f.AgentTimeCapS)
	return limit, limit - Seconds(f.AgentTimeS), Seconds(f.SessionLeastS)
}

// Unfunded: what is left for a session is under what its opening needs,
// the gateway's own test of the card's headroom (policy.FitResource),
// where the run's floor weighs it.
func (f CaseFacts) Unfunded() bool { return !f.FloorFree && f.FloorEUR > f.SessionLeft() }

// NoSession is the stop the run asks at its loop top on f before a
// session, "" when one fits, in the run's order: the cap wait of a cap that
// binds before the card's budget, unless the stop waits on a cap itself
// (waiting), the budget floor when the card's money no longer funds a
// session's opening (a plan's loop reads neither), the session cap once
// the attempts reached it, the agent-time cap when less is left than a
// session needs, which a plan's loop does not read: each planner session
// has its own time. A
// reply that buys back what the stopped session took (refund) leaves the
// money alone to weigh. read is false when a limit weighed is unread,
// which fits none.
func (f CaseFacts) NoSession(refund, waiting bool) (asked casekinds.CaseKind, read bool) {
	limit, left, need := f.agentTime()
	switch {
	case !f.Planner && slices.Contains(f.Partial, "floor"):
		return "", false
	case !f.Planner && !waiting && f.CapDecision != "":
		return CapWaitKinds[f.CapDecision], true
	case !f.Planner && f.Unfunded():
		return casekinds.CaseBudgetFloor, true
	case refund:
		return "", true
	case f.SessionCap <= 0 || limit <= 0 || need <= 0:
		return "", false
	case f.Attempts >= f.SessionCap:
		return casekinds.CaseSessionCap, true
	case left < need && !f.Planner:
		return casekinds.CaseAgentTimeCap, true
	}
	return "", true
}

// AtCase weighs f for case c: its kind, whether it waits at the human, and
// the gate a gate stop names.
func (f *CaseFacts) AtCase(c Case) {
	f.Kind, f.Gate, f.AtHuman = c.Kind, "", c.Status == CaseAtHuman
	f.ApprovalKind, _ = c.Facts["approval_kind"].(string)
	if c.Facts["runnable"] != nil {
		f.Runnable = RawFactsOf(c).Runnable
	}
	f.RiskClass, _ = c.Facts["class"].(string)
	f.Kept, _ = c.Facts["kept"].(string)
	f.Factory, _ = c.Facts["factory"].(bool)
	f.NoKeep, _ = c.Facts[FactNoKeep].(bool)
	if f.Death == nil && c.Facts["death"] != nil {
		f.Death = RawFactsOf(c).Death
	}
	if c.Kind == casekinds.CaseGateStop {
		f.Gate, _ = c.Facts["gate"].(string)
	}
	f.Flag, f.Wait = "", ""
	// the ask names the promises its record holds, which a human's press
	// of the drop posts
	f.Holdouts, f.Returnable = nil, nil
	if c.Facts["open_holdouts"] != nil {
		f.Holdouts = RawFactsOf(c).OpenHoldouts
	}
	if c.Kind == casekinds.CaseMonitorFlag {
		f.Flag, _ = c.Facts["flag"].(string)
		f.Wait, _ = c.Facts["wait"].(string)
		raw := RawFactsOf(c)
		f.Holdouts, f.Returnable = raw.Holdouts, raw.Returnable
	}
}

// EventFacts sets f's head, its review, whether a session pushed, and its
// last draw from the card's events, newest first: the head of the newest
// gate_head row unless f has one, the newest model_review of the head,
// and the newest draw from the pool, when its row recorded the head and
// the checks, with the findings it recorded and whether a session pushed
// after it or a planner filed a revision or stored a part. A row of no sessions, no agent
// time and no money drew nothing and is no draw. TimeDraw is the newest draw that raised
// agent time, read the same way: the one an agent time stop weighs.
func (f *CaseFacts) EventFacts(events []kernel.Event) {
	word := func(e kernel.Event, k string) string { s, _ := e.Detail[k].(string); return s }
	pushed := func(e kernel.Event) bool { return e.Kind == kernel.EventSessionPushed }
	f.Pushed = slices.ContainsFunc(events, pushed)
	if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventGateHead }); i >= 0 && f.Head == "" {
		f.Head = word(events[i], "head")
	}
	if i := slices.IndexFunc(events, func(e kernel.Event) bool {
		return e.Kind == kernel.EventModelReview && f.Head != "" && word(e, "commit") == f.Head
	}); i >= 0 {
		reviewed, _ := events[i].Detail["reviewed"].(bool)
		f.ReviewApproved = reviewed && word(events[i], "verdict") == "approve"
	}
	drawn := func(timeOnly bool) int {
		return slices.IndexFunc(events, func(e kernel.Event) bool {
			sessions, _ := sessionfacts.ToInt(e.Detail["sessions"])
			seconds, _ := sessionfacts.ToInt(e.Detail["agent_time_s"])
			eur, _ := e.Detail["amount_eur"].(float64)
			return (e.Kind == kernel.EventCardFunded || e.Kind == kernel.EventCardExtended) && e.Detail["pool"] == true &&
				(seconds != 0 || !timeOnly && (sessions != 0 || eur != 0))
		})
	}
	if d := drawFactsAt(events, drawn(false), pushed); d != nil {
		f.LastDrawAt, f.DrawHead, f.DrawChecks, f.DrawFindings, f.DrawFromSessions = &d.At, d.Head, d.Checks, d.Findings, d.FromSessions
		f.PushedSinceDraw, f.RevisedSinceDraw = d.Pushed, d.Revised
	}
	f.TimeDraw = drawFactsAt(events, drawn(true), pushed)
}

// LastSessionFacts is what the card's newest session cost, whether it
// pushed, the gates ("review", "audit") that judged the card's head, and,
// when the session pushed that head, the review and the audit findings on
// the head it started from. NotRun is why its agent never ran (notRunOf),
// "" when it ran.
type LastSessionFacts struct {
	CostEUR float64  `json:"cost_eur"`
	Pushed  bool     `json:"pushed,omitempty"`
	Judged  []string `json:"judged,omitempty"`
	Review  []string `json:"review,omitempty"`
	Audit   []string `json:"audit,omitempty"`
	NotRun  string   `json:"not_run,omitempty"`
}

// DrawFacts is a draw as the bought-nothing guard weighs it: its time, the
// head, the checks and the findings it recorded, and whether a session
// pushed or a planner filed a revision, a step's part or a draft's item
// after it.
type DrawFacts struct {
	At           time.Time `json:"at"`
	Head         string    `json:"head"`
	Checks       string    `json:"checks"`
	Findings     []string  `json:"findings"`
	FromSessions int       `json:"from_sessions,omitempty"`
	Pushed       bool      `json:"pushed,omitempty"`
	Revised      bool      `json:"revised,omitempty"`
}

// CapWaitKinds are the case kinds of the cap waits, by the cap's decision.
var CapWaitKinds = map[string]casekinds.CaseKind{policy.RefusedDayCap: casekinds.CaseDayCap, policy.RefusedMonthCap: casekinds.CaseMonthCap, policy.RefusedProjectCap: casekinds.CaseProjectCap}

// Seconds is s seconds to the nanosecond.
func Seconds(s float64) time.Duration { return time.Duration(math.Round(s * float64(time.Second))) }

// KeepsHuman says the policy keeps a human on the merge of f's change,
// whatever the autonomy: its risk class is one of HumanClasses, or the change
// itself keeps one (Kept).
func (f CaseFacts) KeepsHuman() bool {
	return f.Kept != "" || slices.Contains(f.HumanClasses, f.RiskClass)
}

// PartialHumanClasses names the read of the classes that keep a human on a
// merge, in CaseFacts.Partial, when the policy version the class came from
// cannot be read.
const PartialHumanClasses = "human_classes"

// PartialApprovedCases names the read of a merge's earlier cases, in
// CaseFacts.Partial, when it fails.
const PartialApprovedCases = "approved_cases"

// DepFact is one dependency of the card that is not merged or done.
type DepFact struct {
	TaskID   string `json:"task_id"`
	Issue    int64  `json:"issue"`
	Status   string `json:"status"`
	Why      string `json:"why,omitempty"`      // the end reason of an ended one
	Replaced string `json:"replaced,omitempty"` // the replacement's task id, if retried
	RetryOf  string `json:"retry_of,omitempty"` // the failed card an ended one replaced, if it is a retry
	Retried  bool   `json:"retried,omitempty"`  // a plan started again in place before (plans.StepPlanRetried)
	Plan     bool   `json:"plan,omitempty"`     // the dependency is a plan card
	Title    string `json:"title,omitempty"`    // the card's title, read for a plan's wait
	// Since is when an open dependency took its status, or asked its
	// question when it waits on a human; Ask is that question.
	Since *time.Time `json:"since,omitempty"`
	Ask   string     `json:"ask,omitempty"`
}

// WaitSentence is what the card waits on in dependency d, which waits on a
// human's answer or holds its status since a time, as the face of f says it.
func (d DepFact) WaitSentence(f Facts) string {
	what := "card"
	if d.Plan {
		what = "plan"
	}
	s := fmt.Sprintf("The card waits on %s #%d, which is %s", what, d.Issue, d.Status)
	if d.Ask != "" {
		s = fmt.Sprintf("The card waits on %s #%d, which waits on a human to answer %q", what, d.Issue, d.Ask)
	}
	if d.Since != nil {
		s += " since " + f.Say(*d.Since, kernel.LayoutStamp)
	}
	return s + "."
}

// SiblingFact is another card of the plan the case's card belongs to.
type SiblingFact struct {
	Issue  int64  `json:"issue"`
	Key    string `json:"key"`
	Status string `json:"status"`
}

// drawFactsAt reads the draw at events[i], nil when i is none or its row
// recorded no head and checks.
func drawFactsAt(events []kernel.Event, i int, pushed func(kernel.Event) bool) *DrawFacts {
	if i < 0 {
		return nil
	}
	head, hasHead := events[i].Detail["head"].(string)
	checks, hasChecks := events[i].Detail["checks"].(string)
	if !hasHead || !hasChecks {
		return nil
	}
	from, _ := sessionfacts.ToInt(events[i].Detail["from_sessions"])
	d := &DrawFacts{At: events[i].At, Head: head, Checks: checks, FromSessions: from, Pushed: slices.ContainsFunc(events[:i], pushed),
		Revised: slices.ContainsFunc(events[:i], func(e kernel.Event) bool {
			return e.Kind == kernel.EventPlanRevision || e.Kind == kernel.EventPlanPart || e.Kind == kernel.EventPlanItem
		})}
	switch ids := events[i].Detail["findings"].(type) {
	case []string:
		d.Findings = append([]string{}, ids...)
	case []any:
		d.Findings = []string{}
		for _, id := range ids {
			if s, ok := id.(string); ok {
				d.Findings = append(d.Findings, s)
			}
		}
	}
	slices.Sort(d.Findings)
	return d
}

// StepMergeConflict is the timeline's line of Forgejo's refusal to merge
// main into a head (commit) of the pull request (pr); StepMergeMovedHead
// is the line, the merge gate's own or the synchronize webhook's event,
// of the pull request's head moving to head outside the run.
const (
	StepMergeConflict  = "merge_conflict"
	StepMergeMovedHead = "merge_moved_head"
)

// MinutesWord says a duration in whole minutes, as a card's reader counts
// agent time: whole hours in hours, and one under a minute in seconds.
func MinutesWord(d time.Duration) string {
	if d < time.Minute {
		return textutil.Plural(int(d.Round(time.Second)/time.Second), "second", "seconds")
	}
	m := int(d.Round(time.Minute) / time.Minute)
	if m%60 == 0 {
		return textutil.Plural(m/60, "hour", "hours")
	}
	return textutil.Plural(m, "minute", "minutes")
}

// fundFor is the raise in EUR, rounded up to a cent, that lifts a session
// ceiling of left, which is negative once the gates spent into the
// reserve, to need; 0 when the ceiling already covers it. Both are read at
// the micro-euro, as the admission compares them.
func fundFor(need, left float64) float64 {
	if left >= need {
		return 0
	}
	return math.Ceil(policy.RoundMicro(need-left)*100-1e-6) / 100
}

// FactsOf is case c's facts, as its record holds them.
func FactsOf(c Case) CaseFacts {
	f := RawFactsOf(c)
	f.AtCase(c)
	return f
}

// RawFactsOf is case c's facts; a fact of the wrong type stays zero: unread.
func RawFactsOf(c Case) CaseFacts {
	var f CaseFacts
	if b, err := json.Marshal(c.Facts); err == nil {
		_ = json.Unmarshal(b, &f)
	}
	return f
}
