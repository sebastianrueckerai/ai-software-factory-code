package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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
	// needs to start, as the run reads it: minSession, or the card's agent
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
	// RevisedSinceDraw is set when a planner filed a revision since the
	// last draw: what a planner's draw buys, as a push does for an agent.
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
	RiskClass    string   `json:"risk_class,omitempty"`
	HumanClasses []string `json:"human_classes,omitempty"`
	// ApprovedOn, on a merge approval alone, is the earlier case of its
	// pull request and head that rung 2's approve_merge resolved, whose
	// merge did not land; 0 for none.
	ApprovedOn int64 `json:"approved_on,omitempty"`
	// NoIssue: a queued work card the intake never linked to an issue, a plan's row whose issue did not link; a report card has none by design.
	NoIssue bool `json:"no_issue,omitempty"`
	// Report: a report card, whose stops run the report again or end it.
	Report bool `json:"report,omitempty"`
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
	// answersFor is the rung a refusal lists a stop's answers for
	// (stopAnswers), 0 for the card's whole list
	answersFor int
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
	// Holdouts are the extra promises the flag proof_cannot_pass names, by
	// the row of each (PlanProof.Idx): the promises drop_promise drops.
	Holdouts []int `json:"holdouts,omitempty"`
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

// lastSession is the newest of sessions at head, as the timeline's steps
// read it, without its cost; nil for none.
func lastSession(steps []DigestStep, sessions []*DigestSession, head string) *LastSessionFacts {
	if len(sessions) == 0 {
		return nil
	}
	s := sessions[len(sessions)-1]
	out := &LastSessionFacts{Pushed: s.Commit != ""}
	before := ""
	for _, st := range steps {
		switch {
		case st.Kind != "review" && st.Kind != "audit" || st.commit == "":
		case st.commit != head:
			before = st.commit
		case !slices.Contains(out.Judged, st.Kind):
			out.Judged = append(out.Judged, st.Kind)
		}
	}
	if s.Commit != "" && s.Commit == head && before != "" {
		out.Review, out.Audit = newestOfKind(steps, before, "review").Findings, newestOfKind(steps, before, "audit").Findings
	}
	return out
}

// DrawFacts is a draw as the bought-nothing guard weighs it: its time, the
// head, the checks and the findings it recorded, and whether a session
// pushed or a planner filed a revision after it.
type DrawFacts struct {
	At           time.Time `json:"at"`
	Head         string    `json:"head"`
	Checks       string    `json:"checks"`
	Findings     []string  `json:"findings"`
	FromSessions int       `json:"from_sessions,omitempty"`
	Pushed       bool      `json:"pushed,omitempty"`
	Revised      bool      `json:"revised,omitempty"`
}

// SessionLeft is the budget a session may spend, the headroom SessionFunded
// reads: what the card has left less the gate reserve held for its gates.
func (f CaseFacts) SessionLeft() float64 { return policy.SessionHeadroom(f.LeftEUR, f.ReserveEUR) }

// CapWaitKinds are the case kinds of the cap waits, by the cap's decision.
var CapWaitKinds = map[string]casekinds.CaseKind{policy.RefusedDayCap: casekinds.CaseDayCap, policy.RefusedMonthCap: casekinds.CaseMonthCap, policy.RefusedProjectCap: casekinds.CaseProjectCap}

// agentTime is f's agent-time cap, what is left of it and what a session
// needs to start.
func (f CaseFacts) agentTime() (limit, left, need time.Duration) {
	limit = seconds(f.AgentTimeCapS)
	return limit, limit - seconds(f.AgentTimeS), seconds(f.SessionLeastS)
}

// seconds is s seconds to the nanosecond.
func seconds(s float64) time.Duration { return time.Duration(math.Round(s * float64(time.Second))) }

// unfunded: what is left for a session is under what its opening needs,
// the gateway's own test of the card's headroom (policy.FitResource),
// where the run's floor weighs it.
func (f CaseFacts) unfunded() bool { return !f.FloorFree && f.FloorEUR > f.SessionLeft() }

// noSession is the stop the run asks at its loop top on f before a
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
func (f CaseFacts) noSession(refund, waiting bool) (asked casekinds.CaseKind, read bool) {
	limit, left, need := f.agentTime()
	switch {
	case !f.Planner && slices.Contains(f.Partial, "floor"):
		return "", false
	case !f.Planner && !waiting && f.CapDecision != "":
		return CapWaitKinds[f.CapDecision], true
	case !f.Planner && f.unfunded():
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

// atCase weighs f for case c: its kind, whether it waits at the human, and
// the gate a gate stop names.
func (f *CaseFacts) atCase(c Case) {
	f.Kind, f.Gate, f.AtHuman = c.Kind, "", c.Status == CaseAtHuman
	f.ApprovalKind, _ = c.Facts["approval_kind"].(string)
	if c.Facts["runnable"] != nil {
		f.Runnable = factsOf(c).Runnable
	}
	f.RiskClass, _ = c.Facts["class"].(string)
	f.Factory, _ = c.Facts["factory"].(bool)
	if f.Death == nil && c.Facts["death"] != nil {
		f.Death = factsOf(c).Death
	}
	if c.Kind == casekinds.CaseGateStop {
		f.Gate, _ = c.Facts["gate"].(string)
	}
	f.Flag, f.Wait = "", ""
	f.Holdouts = nil
	if c.Kind == casekinds.CaseMonitorFlag {
		f.Flag, _ = c.Facts["flag"].(string)
		f.Wait, _ = c.Facts["wait"].(string)
		f.Holdouts = factsOf(c).Holdouts
	}
}

// atCaseOf is atCase with the policy's reading: on a merge approval, the
// classes the policy keeps a human on, read from the policy version the
// class came from (the one the card's run pinned); a version that cannot be
// read is named in Partial and leaves the answer to the human. A plan's
// wait on its failed card lists the card as the case's one dependency, so
// its retry and close apply as a dependent's do.
func (r *ladder) atCaseOf(ctx context.Context, f *CaseFacts, t kernel.Task, c Case) {
	f.atCase(c)
	f.HumanClasses = nil
	if PlanWaitCase(c, t) {
		if d, err := r.depFactOf(ctx, c.StateKey); err != nil {
			f.Partial = append(f.Partial, "dependencies")
		} else {
			f.Dependencies = []DepFact{d}
		}
	}
	if c.Kind != casekinds.CaseMergeApproval {
		return
	}
	r.approvedOn(ctx, f, c)
	pin, _ := sessionfacts.ToInt(c.Facts["policy_version"])
	v, err := r.pinnedVersion(ctx, int64(pin))
	if err != nil {
		f.Partial = append(f.Partial, partialHumanClasses+": "+r.scrub(errMessage(err)))
		return
	}
	f.HumanClasses = v.Document.Risk.HumanClasses()
}

// partialHumanClasses names the read of the classes that keep a human on a
// merge, in CaseFacts.Partial, when the policy version the class came from
// cannot be read.
const partialHumanClasses = "human_classes"

// approvedOn reads f.ApprovedOn for stored merge case c: the newest
// earlier case of its key that rung 2's approve_merge resolved. A case of
// that key opens again only when its merge did not land. A read that
// fails is named in Partial (partialApprovedCases).
func (r *ladder) approvedOn(ctx context.Context, f *CaseFacts, c Case) {
	f.ApprovedOn = 0
	if c.ID == 0 {
		return
	}
	cases, err := r.store.CasesOf(ctx, c.TaskID)
	if err != nil {
		f.Partial = append(f.Partial, partialApprovedCases+": "+r.scrub(errMessage(err)))
		return
	}
	for _, e := range cases {
		if e.ID < c.ID && e.Kind == c.Kind && e.StateKey == c.StateKey && e.Status == CaseResolved && e.Resolution != nil &&
			e.Resolution.By == kernel.ChatUser && e.Resolution.Action == ActApproveMerge {
			f.ApprovedOn = e.ID
		}
	}
}

// partialApprovedCases names the read of a merge's earlier cases, in
// CaseFacts.Partial, when it fails.
const partialApprovedCases = "approved_cases"

// DepFact is one dependency of the card that is not done.
type DepFact struct {
	TaskID   string `json:"task_id"`
	Issue    int64  `json:"issue"`
	Status   string `json:"status"`
	Why      string `json:"why,omitempty"`      // the end reason of an ended one
	Replaced string `json:"replaced,omitempty"` // the replacement's task id, if retried
	RetryOf  string `json:"retry_of,omitempty"` // the failed card an ended one replaced, if it is a retry
	Plan     bool   `json:"plan,omitempty"`     // the dependency is a plan card
	Title    string `json:"title,omitempty"`    // the card's title, read for a plan's wait
	// Since is when an open dependency took its status, or asked its
	// question when it waits on a human; Ask is that question.
	Since *time.Time `json:"since,omitempty"`
	Ask   string     `json:"ask,omitempty"`
}

// SiblingFact is another card of the plan the case's card belongs to.
type SiblingFact struct {
	Issue  int64  `json:"issue"`
	Key    string `json:"key"`
	Status string `json:"status"`
}

// CardFacts are the facts card t's own record holds under policy v, with
// the next session on model, the card's own when "": its pull request,
// stage, sessions, agent time, money and state, and none a reader of its
// events, timeline or checks would add.
func CardFacts(t kernel.Task, v policy.Version, model string) CaseFacts {
	_, project, _ := v.ProjectOf(t.Repository)
	f := CaseFacts{PR: t.PRNumber, PROpen: t.PRNumber > 0 && t.Status != "merged" && !kernel.Final(t.Status), Stage: t.Gate,
		Attempts: t.Usage.Attempts, SessionCap: SessionCap(t, v.Document.Limits.Sessions) + t.Usage.SessionsAdded(),
		AgentTimeS: t.Usage.AgentTime.Seconds(), Model: sessionfacts.SessionModel(v.Document, t, cmp.Or(model, t.ModelAlias)),
		BudgetEUR: t.BudgetEUR, SpentEUR: t.EnforcedSpent(), LeftEUR: t.Left(), ReserveEUR: v.Document.Limits.GateReserve(), CeilingEUR: cmp.Or(t.CeilingEUR, CardCeiling(v.Document, project)),
		Planner: t.Track == policy.TrackPlan, Running: t.Status == "running", Autonomy: project.AutonomyState(), NoIssue: t.IssueNumber == 0 && t.Status == "queued" && !kernel.IsReport(t), Report: kernel.IsReport(t),
		PosterGrant: t.Usage.PosterAttempts < MaxPosterAttempts, DayCapEUR: v.Document.Budget.DayEUR, MonthCapEUR: v.Document.Budget.MonthEUR,
		SpendShare: v.Document.Limits.NoPushShare()}
	if _, eur := v.ProjectCap(t.Repository); !math.IsInf(eur, 1) {
		f.ProjectCapEUR = eur
	}
	if kernel.Final(t.Status) {
		f.Final = t.Status
	}
	if gateresults.InPlan(t) {
		f.Plan = gateresults.GroupOf(t)
	}
	return f
}

// tripFacts reads every fact of card t on head, the head of the card's
// newest gate_head row when head is "", with the next session on model,
// the card's last session's when model is "", and names the readers that
// failed in Partial, their facts left zero. It fails only when ctx ends,
// since facts read past that are no facts.
func (r *ladder) tripFacts(ctx context.Context, t kernel.Task, head, model string) (CaseFacts, error) {
	v := r.cfg.Policy()
	f := CardFacts(t, v, model)
	f.Head = head
	esc := v.EscalationOf(t.Repository)
	var reran []string
	var pushed string
	var newest *DigestSession
	var refused lineMark
	// the readers in order, each after the head the events name
	readers := []factReader{
		{"events", func() error {
			events, err := r.store.TaskEvents(ctx, t.ID, CardDigestEvents)
			if err == nil {
				f.eventFacts(events)
			}
			return err
		}},
		{partialTimeline, func() error {
			tl, err := r.objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
			if err == nil {
				lines, sessions := LineSteps(r.Scrub, tl)
				f.Findings, reran = headFindings(lines, f.Head), rerunHeads(tl)
				f.FindingTexts, f.FindingOrder = headFindingTexts(lines, f.Head, f.Findings)
				review, audit := newestOfKind(lines, f.Head, "review"), newestOfKind(lines, f.Head, "audit")
				f.ReviewFindings, f.AuditFindings, f.AuditConfirmable = review.Findings, audit.Findings, audit.atFile
				pushed = pushedCommit(tl)
				refused = newestLine(tl, StepProviderRefused)
				if f.PROpen {
					f.MergeConflict = standingConflict(tl, f.Head)
				}
				if f.LastSession = lastSession(lines, sessions, f.Head); f.LastSession != nil {
					newest = sessions[len(sessions)-1]
				}
			}
			return err
		}},
		{"last session", func() error {
			if newest == nil {
				return nil
			}
			w, err := r.store.SpendAndCallsBetween(ctx, t.ID, newest.Start, cmp.Or(newest.End, time.Now()))
			f.LastSession.CostEUR, f.LastSession.NotRun = w.EUR, notRunOf(newest, w)
			return err
		}},
		{partialFreeze, func() error {
			var err error
			f.FreezeCard, f.NoFreeze, err = r.freezeCardOf(ctx, t, refused, !slices.Contains(f.Partial, partialTimeline))
			return err
		}},
		{"checks", func() error {
			if f.Head == "" {
				return nil
			}
			res, err := r.HeadChecks(ctx, t.ID, f.Head)
			if err == nil {
				f.Checks, f.NoRunner = checksWord(res.State), res.NoRunner
			}
			if err != nil || f.Checks != "pending" {
				return err
			}
			// an interim commit starts no checks ([skip ci], wipMessage):
			// its checks are none, not pending. A head whose kind cannot be
			// read keeps them pending.
			if repo, err := kernel.SplitRepo(t.Repository); err == nil {
				if wip, _, err := r.wipCommit(ctx, repo, f.Head); err == nil && wip {
					f.Checks = ""
				}
			}
			return nil
		}},
		{"live session", func() error {
			// the card keeps its status while a rung works, so the status
			// alone no longer says a session runs: its live row does
			if !f.Running {
				return nil
			}
			_, live, err := r.store.LiveSession(ctx, t.ID)
			if err == nil {
				f.Running = live
			}
			return err
		}},
		{"checks_log", func() error {
			if f.Checks != "red" || f.Head == "" {
				return nil
			}
			repo, err := kernel.SplitRepo(t.Repository)
			if err != nil {
				return err
			}
			f.FailedTests, _ = r.failedTests(ctx, t, repo, f.Head)
			if len(f.FailedTests) == 0 {
				// every red job with an Actions run names itself, so none listed is a read that failed, or a red status that names no run
				return errors.New("the red checks' log could not be read")
			}
			return nil
		}},
		{"head_commits", func() error {
			if !f.PROpen || f.Head == "" || pushed == "" {
				return nil
			}
			repo, err := kernel.SplitRepo(t.Repository)
			if err != nil {
				return err
			}
			commits, err := r.forgejo.PullCommits(ctx, repo.Owner, repo.Name, t.PRNumber)
			if err != nil {
				return err
			}
			f.HeadCommits = commitsAfter(commits, f.Head, pushed, r.Scrub)
			return nil
		}},
		{"config", func() error { return r.configFacts(ctx, t, &f) }},
		{"floor", func() error { return r.floorFacts(ctx, v, t, model, &f) }},
		{"month", func() error { return r.monthFacts(ctx, v, t, &f) }},
		{"review rows", func() error {
			if !f.PROpen {
				return nil
			}
			_, err := CheckMergeApproval(ctx, r.store, func(context.Context, int64) (policy.Version, bool) { return v, true }, 0, t.ID, kernel.ChatUser)
			var unread *gateresults.UnreviewedMergeError
			if errors.As(err, &unread) {
				f.UnreadGates, err = unread.Stages, nil
			}
			return err
		}},
		{"criteria", func() error {
			if !kernel.IsPlanCard(t) {
				return nil
			}
			rev, ok, err := r.store.PlanRevision(ctx, t.Parent, 0)
			if err != nil || !ok {
				return err
			}
			var p plans.Plan
			if err := json.Unmarshal(rev.Plan, &p); err != nil {
				return err
			}
			f.Criteria = len(p.Criteria) > 0 && CriteriaCard(p, t.PlanKey)
			return nil
		}},
		{"branch", func() (err error) {
			f.BranchHead, err = r.workAhead(ctx, t)
			f.BranchRead = err == nil
			return err
		}},
		{"dependencies", func() (err error) {
			if f.Dependencies, err = r.depFacts(ctx, t.ID); err != nil {
				return err
			}
			waiters, err := r.store.Dependents(ctx, t.ID)
			f.Waiters = LiveDependents(waiters)
			return err
		}},
		{"cases", func() error {
			cases, err := r.store.CasesOf(ctx, t.ID)
			f.RerunOnHead = f.Head != "" && (slices.Contains(reran, f.Head) || (err == nil && slices.ContainsFunc(cases, func(c Case) bool {
				return c.Resolution != nil && c.Resolution.Action == ActRerunChecks && c.Facts["head"] == f.Head
			})))
			f.WaitedOnHead = f.Head != "" && err == nil && slices.ContainsFunc(cases, func(c Case) bool {
				return c.Resolution != nil && c.Resolution.Action == ActWaitChecks && c.Facts["head"] == f.Head
			})
			return err
		}},
		{"open criteria", func() error {
			if f.Plan == "" {
				return nil
			}
			rev, ok, err := r.store.PlanRevision(ctx, f.Plan, 0)
			if err != nil || !ok {
				return err
			}
			var p plans.Plan
			if err := json.Unmarshal(rev.Plan, &p); err != nil {
				return err
			}
			open, err := PlanOpenCriteria(ctx, r.store, f.Plan, p)
			f.OpenCriteria = len(open)
			return err
		}},
		{partialHold, func() (err error) {
			f.Hold, err = r.holdFact(ctx, t)
			return err
		}},
		{partialPlanHold, func() error {
			if f.Plan == "" {
				return nil
			}
			cards, err := PlanWaits(ctx, r.store, f.Plan)
			if err != nil {
				return err
			}
			if i := slices.IndexFunc(cards, kernel.Task.Held); i >= 0 {
				f.PlanHold, err = r.holdFact(ctx, cards[i])
			}
			return err
		}},
		{"siblings", func() error {
			if f.Plan == "" {
				return nil
			}
			plan, ok, err := r.store.Task(ctx, f.Plan)
			if err == nil && !ok {
				err = kernel.ErrNotFound
			}
			if err != nil {
				return err
			}
			cards, err := PlanWaits(ctx, r.store, f.Plan)
			if err != nil {
				return err
			}
			f.PlanIssue, f.PlanName, f.PlanStatus = int64(plan.IssueNumber), plan.PlanName, plan.Status
			for _, c := range cards {
				if c.ID != t.ID {
					f.Siblings = append(f.Siblings, SiblingFact{Issue: int64(c.IssueNumber), Key: c.PlanKey, Status: c.Status})
				}
			}
			slices.SortFunc(f.Siblings, func(a, b SiblingFact) int { return cmp.Compare(a.Issue, b.Issue) })
			return nil
		}},
		{"pool", func() error {
			drawn, err := r.store.PoolDrawn(ctx, t.Repository, time.Now())
			if err == nil {
				f.PoolLeft = esc.Pool.Minus(drawn)
			}
			return err
		}},
		{"card draw", func() error {
			drawn, err := r.store.CardDrawn(ctx, t.ID)
			if err == nil {
				f.CardDrawLeft = esc.CardDraw.Minus(drawn)
			}
			return err
		}},
	}
	err := readFacts(ctx, &f, readers)
	return f, err
}

// factReader is a reader of a card's facts, named in Partial when it
// fails.
type factReader struct {
	name string
	read func() error
}

// readFacts runs readers in order and names each that fails in f's
// Partial. It fails only when ctx ends, since facts read past that are no
// facts.
func readFacts(ctx context.Context, f *CaseFacts, readers []factReader) error {
	for _, rd := range readers {
		if err := ctx.Err(); err != nil {
			return err
		}
		if rd.read() != nil {
			f.Partial = append(f.Partial, rd.name)
		}
	}
	return ctx.Err()
}

// configFacts sets f's agent-time cap, its own cap and the least a
// session needs from card t's config.
func (r *ladder) configFacts(ctx context.Context, t kernel.Task, f *CaseFacts) error {
	tc, err := r.TaskConfig(ctx, t.ID, 0)
	if err != nil {
		return err
	}
	f.AgentTimeCapS, f.OwnTimeS = (tc.AgentTime + t.Usage.TimeAdded()).Seconds(), tc.AgentTime.Seconds()
	f.SessionLeastS = min(minSession, tc.AgentTime).Seconds()
	return nil
}

// floorFacts sets f's floor of card t's next session on model, the card's
// own when "", under v, and the cap wait the run's floor would ask.
func (r *ladder) floorFacts(ctx context.Context, v policy.Version, t kernel.Task, model string, f *CaseFacts) error {
	if r.cfg.Prices == nil {
		f.FloorEUR, f.FloorFree = v.Document.Budget.SessionFloor(f.Model != "" && r.frontier(f.Model)), true
		return nil
	}
	// the model the next session opens on, resolved as the run resolves
	// it; only none at all falls back to the policy's floor
	m := sessionfacts.SessionModel(v.Document, t, cmp.Or(model, t.ModelAlias))
	if m == "" {
		f.FloorEUR = v.Document.Budget.SessionFloor(false)
		return nil
	}
	n, err := r.needOf(ctx, v, t, m, true)
	if err == nil && n.unread != "" {
		err = errors.New(n.unread)
	}
	f.FloorEUR = n.eur
	if err != nil {
		return err
	}
	// the run's own floor, whose caps bind before the card's budget
	floor, err := r.Funding(ctx, t.ID, m)
	if d := floor.Decision; d != "" && err == nil {
		_, state, _ := strings.Cut(floor.Why, "\n")
		f.CapTurn = money.CapTurn(d, time.Now())
		f.CapWait, _, _ = strings.Cut(money.CapWaitReason(d, money.CapFloor(d), state, f.CapTurn), "\n")
		f.CapDecision = d
	}
	return err
}

// monthFacts sets f's MonthLeftEUR from the headroom the gateway admits
// card t's calls against under v.
func (r *ladder) monthFacts(ctx context.Context, v policy.Version, t kernel.Task, f *CaseFacts) error {
	_, free, err := r.store.Free(ctx, capsRequest(v, t), time.Now())
	if err == nil {
		f.MonthLeftEUR = min(free.Project, free.Month)
	}
	return err
}

// eventFacts sets f's head, its review, whether a session pushed, and its
// last draw from the card's events, newest first: the head of the newest
// gate_head row unless f has one, the newest model_review of the head,
// and the newest draw from the pool, when its row recorded the head and
// the checks, with the findings it recorded and whether a session pushed
// after it or a planner filed a revision. A row of no sessions, no agent
// time and no money drew nothing and is no draw. TimeDraw is the newest draw that raised
// agent time, read the same way: the one an agent time stop weighs.
func (f *CaseFacts) eventFacts(events []kernel.Event) {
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
		Revised: slices.ContainsFunc(events[:i], func(e kernel.Event) bool { return e.Kind == kernel.EventPlanRevision })}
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

// headFindingTexts maps each of ids, the finding ids headFindings named for
// head, to its text, and lists them in the order the gates raised them.
func headFindingTexts(steps []DigestStep, head string, ids []string) (map[string]string, []string) {
	if len(ids) == 0 {
		return nil, nil
	}
	var newest []DigestStep
	seen := map[string]bool{}
	for _, s := range slices.Backward(steps) {
		if s.commit == head && !seen[s.Kind] && slices.Contains([]string{"checks", "proofs", "review", "audit"}, s.Kind) {
			seen[s.Kind] = true
			newest = append(newest, s)
		}
	}
	texts, order := map[string]string{}, []string{}
	for _, s := range slices.Backward(newest) {
		for _, text := range s.texts {
			if id := FindingID(text); slices.Contains(ids, id) && texts[id] == "" {
				texts[id] = text
				order = append(order, id)
			}
		}
	}
	return texts, order
}

// pushedCommit is the commit of the newest push the timeline records, ""
// for none.
func pushedCommit(tl []byte) string {
	lines := bytes.Split(tl, []byte("\n"))
	for _, raw := range slices.Backward(lines) {
		var l struct{ Step, Commit string }
		if json.Unmarshal(raw, &l) == nil && l.Step == "pushed" && l.Commit != "" {
			return l.Commit
		}
	}
	return ""
}

// commitsAfter are the commits of the pull request after the newest push,
// oldest first, as "<sha8> <author> <subject>": a list that holds the
// push ends there, one that does not (the push is no longer in the branch)
// lists none. Forgejo lists newest first; one that lists oldest first is
// read as it comes.
func commitsAfter(commits []forge.PRCommit, head, pushed string, scrub *redact.Scrubber) []string {
	if n := len(commits); n > 1 && commits[n-1].SHA == head {
		commits = slices.Clone(commits)
		slices.Reverse(commits)
	}
	i := slices.IndexFunc(commits, func(c forge.PRCommit) bool { return c.SHA == pushed })
	if i <= 0 {
		return nil
	}
	var out []string
	for _, c := range slices.Backward(commits[:i]) {
		out = append(out, scrub.String(fmt.Sprintf("%s %s %s", c.SHA[:min(8, len(c.SHA))], c.Author(), firstLineCut(c.Commit.Message))))
	}
	return out
}

// newestOfKind is head's newest step of kind (review, audit), none before
// one of that kind judged head.
func newestOfKind(steps []DigestStep, head, kind string) DigestStep {
	if head == "" {
		return DigestStep{}
	}
	for _, s := range slices.Backward(steps) {
		if s.commit == head && s.Kind == kind {
			return s
		}
	}
	return DigestStep{}
}

// headFindings are the sorted finding ids that head's newest checks, its
// newest criteria gate run, its newest review and its newest audit
// raised, of the timeline's steps in line order.
func headFindings(steps []DigestStep, head string) []string {
	if head == "" {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, s := range slices.Backward(steps) {
		if s.commit != head || seen[s.Kind] || !slices.Contains([]string{"checks", "proofs", "review", "audit"}, s.Kind) {
			continue
		}
		seen[s.Kind] = true
		ids = append(ids, s.Findings...)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// stepChecksRerun is the timeline's line of a rerun of a head's checks:
// the head it ran again (commit) and the head the rerun made.
const stepChecksRerun = "checks_rerun"

// rerunHeads are the heads timeline tl ran the checks of again and the
// heads those reruns made.
func rerunHeads(tl []byte) []string {
	var heads []string
	for _, raw := range bytes.Split(tl, []byte("\n")) {
		var l struct{ Step, Commit, Head string }
		if json.Unmarshal(raw, &l) == nil && l.Step == stepChecksRerun {
			heads = append(heads, l.Commit, l.Head)
		}
	}
	return heads
}

// stepMergeConflict is the timeline's line of Forgejo's refusal to merge
// main into a head (commit) of the pull request (pr); stepMergeMovedHead
// is the line, the merge gate's own or the synchronize webhook's event,
// of the pull request's head moving to head outside the run.
const (
	stepMergeConflict  = "merge_conflict"
	stepMergeMovedHead = "merge_moved_head"
)

// standingConflict is the refusal of timeline tl's newest merge conflict
// on head, "" for none. A push or a sync of main moves the run's head, so
// none stands on the new one; a head moved outside the run leaves the run
// on head, and the conflict stands no more: a reverify takes the moved
// head through the gates.
func standingConflict(tl []byte, head string) string {
	if head == "" {
		return ""
	}
	for _, raw := range slices.Backward(bytes.Split(tl, []byte("\n"))) {
		var l struct{ Step, Event, Commit, Head, Refusal string }
		if json.Unmarshal(raw, &l) != nil {
			continue
		}
		moved := l.Step == stepMergeMovedHead || l.Step == alerts.StepEvent && l.Event == stepMergeMovedHead
		switch {
		case moved && l.Head != "" && l.Head != head:
			return ""
		case l.Step == stepMergeConflict && l.Commit == head:
			return l.Refusal
		}
	}
	return ""
}

// checksWord is a head's checks state as the facts name it.
func checksWord(s gateresults.ChecksState) string {
	switch s {
	case ChecksSuccess:
		return "green"
	case ChecksFailure:
		return "red"
	}
	return "pending"
}

// CardCeiling is the most the policy lets one card of project be funded
// to: task_max_eur, or the project's own when it is lower.
func CardCeiling(d policy.Document, p policy.ProjectConfig) float64 {
	if p.Budget != nil && p.Budget.TaskMaxEUR > 0 {
		return min(d.Budget.TaskMaxEUR, p.Budget.TaskMaxEUR)
	}
	return d.Budget.TaskMaxEUR
}

// depFacts are card id's dependencies that are not done: an ended one
// with the reason of its task_ended row and the card it replaced when a
// retry filed it, a failed one with its replacement when a retry filed
// one (RetryID). An open one carries its plan mark, its status's start
// and, with a case at the human (a monitor flag's aside, which the card's run
// goes on beside), its problem and when the case opened.
func (r *ladder) depFacts(ctx context.Context, id string) ([]DepFact, error) {
	deps, err := r.store.OpenDependencies(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []DepFact
	for _, d := range deps {
		fact := DepFact{TaskID: d.TaskID, Issue: d.Issue, Status: d.Status}
		if !kernel.Final(d.Status) {
			dep, _, err := r.store.Task(ctx, d.TaskID)
			if err != nil {
				return nil, err
			}
			fact.Plan = dep.Track == policy.TrackPlan
			started, err := r.store.TaskEventsOfKind(ctx, d.TaskID, kernel.EventTaskStatus, 1)
			if err != nil {
				return nil, err
			}
			if len(started) == 1 {
				fact.Since = &started[0].At
			}
			cases, err := r.store.OpenCasesOf(ctx, d.TaskID)
			if err != nil {
				return nil, err
			}
			if i := slices.IndexFunc(cases, func(c Case) bool { return c.Status == CaseAtHuman && c.Kind != casekinds.CaseMonitorFlag }); i >= 0 {
				fact.Ask, fact.Since = r.Scrub.String(textutil.Truncate(cases[i].Problem, 300)), &cases[i].OpenedAt
			}
		} else {
			events, err := r.store.TaskEvents(ctx, d.TaskID, CardDigestEvents)
			if err != nil {
				return nil, err
			}
			if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskEnded }); i >= 0 {
				why, _ := events[i].Detail["reason"].(string)
				fact.Why = r.Scrub.String(why)
			}
			if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventCardCreated }); i >= 0 {
				fact.RetryOf, _ = events[i].Detail["replaces"].(string)
			}
		}
		if d.Status == "failed" {
			_, retried, err := r.store.Task(ctx, plans.RetryID(d.TaskID))
			if err != nil {
				return nil, err
			}
			if retried {
				fact.Replaced = plans.RetryID(d.TaskID)
			}
		}
		out = append(out, fact)
	}
	return out, nil
}

// depFactOf is the failed card id as one dependency fact, read as depFacts
// reads an ended one: the plan's wait's own card.
func (r *ladder) depFactOf(ctx context.Context, id string) (DepFact, error) {
	t, _, err := r.store.Task(ctx, id)
	if err != nil {
		return DepFact{}, err
	}
	fact := DepFact{TaskID: t.ID, Issue: t.IssueNumber, Status: t.Status, Title: brief.CardTitle(t)}
	events, err := r.store.TaskEvents(ctx, id, CardDigestEvents)
	if err != nil {
		return DepFact{}, err
	}
	if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskEnded }); i >= 0 {
		why, _ := events[i].Detail["reason"].(string)
		fact.Why = r.Scrub.String(why)
	}
	if t.Status == "failed" {
		if _, retried, err := r.store.Task(ctx, plans.RetryID(id)); err != nil {
			return DepFact{}, err
		} else if retried {
			fact.Replaced = plans.RetryID(id)
		}
	}
	return fact, nil
}

// FactsAtCase are the facts Act judges case c of card t on: the card's facts
// read now, at the case's head and model, with the case's kind. c may be the
// zero Case, an answer with none.
func (r *ladder) FactsAtCase(ctx context.Context, t kernel.Task, c Case) (CaseFacts, error) {
	head, _ := c.Facts["head"].(string)
	model, _ := c.Facts["model"].(string)
	f, err := r.tripFacts(ctx, t, head, model)
	if err != nil {
		return CaseFacts{}, err
	}
	r.atCaseOf(ctx, &f, t, c)
	f.RunGone = r.runGone(ctx, t)
	return f, nil
}

// runGoneStatuses are the statuses of a card whose workflow runs.
var runGoneStatuses = []string{"running", "in-review", "waiting-human", "waiting-deps"}

// runGone reports whether card t is live and runs a workflow of which none
// runs. A workflow that cannot be read is unknown: false, the error logged,
// and nothing else is told of it.
func (r *ladder) runGone(ctx context.Context, t kernel.Task) bool {
	if r.cfg.Workflows == nil || t.Kind == "human" || t.Kind == kernel.KindChat || !slices.Contains(runGoneStatuses, t.Status) {
		return false
	}
	alive, err := r.cfg.Workflows.Alive(ctx, t.ID)
	if err != nil {
		log.Printf("task %s: is its workflow alive: %s", t.ID, r.scrub(err.Error()))
		return false
	}
	return !alive
}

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

// freezeCardOf is the freeze card of the provider freeze that holds card
// t, while its hold stands (FreezeCardHolds): t itself when it is one,
// else, while t waits on the provider-limit wait — its newest
// provider_refused line, refused, names a reset still ahead, which the
// undated ladder's never does — the card of the class the policy holds t
// under, its own repository's first; "" when no freeze holds t.
func (r *ladder) freezeCardOf(ctx context.Context, t kernel.Task, refused lineMark, read bool) (card, none string, err error) {
	if t.Source == kernel.SourceFreezeCard {
		if !FreezeCardHolds(t) {
			return "", FreezeEnded(t), nil
		}
		return t.ID, "", nil
	}
	if t.Status != "running" || t.Gate != gateresults.GateProvider || !read {
		return "", "", nil // an unread timeline is actRefusal's to name
	}
	due, now := refused.Time.Add(refused.backoff()), time.Now()
	switch {
	case refused.Time.IsZero():
		return "", "the card waits on the provider, but its timeline records no provider refusal, so retry cannot tell a freeze from the ladder's backoff: " +
			"its wait ends by itself, or Retry now on its class's open freeze card ends a freeze", nil
	case refused.backoff() <= ladderBackoffMax:
		when := "by itself"
		if due.After(now) {
			when += " at " + alerts.Stamp(due)
		}
		return "", fmt.Sprintf("no provider freeze holds the card: its newest provider refusal named no reset beyond the ladder's longest backoff of %s, so its next session starts %s, and retry ends no freeze there",
			MinutesWord(ladderBackoffMax), when), nil
	case !now.Before(due):
		return "", fmt.Sprintf("no provider freeze holds the card any more: the reset %s its provider limit named passed, so its next session starts by itself, and retry has no freeze to end", alerts.Stamp(due)), nil
	}
	v := r.cfg.Policy()
	class, _ := v.Document.ProviderLimitOf(t.RequiredCapabilities)
	if class == "" {
		return "", "", nil
	}
	cards, err := OpenFreezeCards(ctx, r.store, class)
	if err != nil {
		return "", "", err
	}
	ownFirst := func(cards []kernel.Task) kernel.Task {
		if i := slices.IndexFunc(cards, func(c kernel.Task) bool { return c.Repository == t.Repository }); i >= 0 {
			return cards[i]
		}
		return cards[0]
	}
	holding := slices.DeleteFunc(slices.Clone(cards), func(c kernel.Task) bool { return !FreezeCardHolds(c) })
	switch {
	case len(holding) > 0:
		return ownFirst(holding).ID, "", nil
	case len(cards) > 0:
		return "", FreezeEnded(ownFirst(cards)), nil
	}
	return "", fmt.Sprintf("the card waits to the provider limit's reset %s, and no freeze card of the %s class stands open to end the freeze sooner: the card starts by itself at the reset",
		alerts.Stamp(due), class), nil
}
