package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// AuthorStanding is the issue author's standing: telemetry for an
// alert card, writer for an author who could write the repository,
// outside otherwise, "" from before authors were kept — a fold of the
// row's Author, AuthorWriter and Source the session briefs read.
func AuthorStanding(t kernel.Task) string {
	switch {
	case t.Author == "":
		return ""
	case t.Source == kernel.SourceAlert:
		return harness.StandingTelemetry
	case t.AuthorWriter:
		return harness.StandingWriter
	}
	return harness.StandingOutside
}

// kernel.ReportSources are the sources of the report tasks; reportSourcesSQL
// is the same list in SQL.
var (
	reportSourcesSQL = "('" + strings.Join(kernel.ReportSources, "', '") + "')"
)

// maxAgentSummary bounds the agent's last word kept on the task row.
const maxAgentSummary = 2000

// maxHandoverMessage bounds the agent's last message handed to the next session.
const maxHandoverMessage = 2000

// changeRequestKinds are the intake event kinds that ask for changes on
// the task's pull request.
var changeRequestKinds = []string{"pull_request_comment", "pull_request_review_rejected"}

// TaskCallTotals is the count of a task's model calls (audit rows with
// tool = ”) and the sums of their token columns, as the cost and state
// block carries them.
type TaskCallTotals struct {
	Calls                                    int
	PromptTokens, CachedTokens, OutputTokens int
}

// Store is the durable task and session state. The production implementation
// is Postgres; tests use an in-memory fake.
type Store interface {
	CreateTask(ctx context.Context, t kernel.Task) error
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	// CardBrief is card taskID's brief, as its agent and its face read it
	// (ReadCardBrief).
	CardBrief(ctx context.Context, taskID string) (CardBrief, error)
	// SessionBriefs are the texts card taskID's sessions got, oldest first.
	SessionBriefs(ctx context.Context, taskID string) ([]SessionBrief, error)
	// TransitionTask moves a task to status `to` only from one of the
	// statuses in from; any other current status is an error. Entering done
	// or failed stamps the finish time and leaves the gate; entering a
	// status that is neither final nor merged clears the finish time and
	// the spend settlement (a reopen).
	TransitionTask(ctx context.Context, id string, from []string, to string) error
	// CloseTask is TransitionTask's move to closing, which stores the end
	// the card's run decided, final for reason: a run restarted at closing
	// finishes with it.
	CloseTask(ctx context.Context, id string, from []string, final, reason string) error
	// EndClosed is TransitionTask's move to closed, the one way a card
	// ends closed, which stores reason, why it closed.
	EndClosed(ctx context.Context, id string, from []string, reason string) error
	// MarkStarted moves a queued, waiting-deps, running, in-review,
	// waiting-human, waiting-poster or waiting-image task to running.
	MarkStarted(ctx context.Context, id string) error
	// SetAdmitted stamps task id's admission (admitted_at, once): the
	// moment it took one of its project's work_in_progress slots. The
	// same write clears its queue reason and queue_since. A held card is
	// stamped not: errHeld.
	SetAdmitted(ctx context.Context, id string) error
	// SetCardHold and EndCardHold put a human's hold on a card Holdable
	// names (queued and never admitted, queued to resume, running, or in
	// waiting-deps on an open dependency), and end it (PGStore's).
	SetCardHold(ctx context.Context, id string, h kernel.CardHold) (bool, error)
	EndCardHold(ctx context.Context, id, release string) (bool, error)
	// HeldOn are the cards a hold keeps (Held) until card release ends
	// done or merged.
	HeldOn(ctx context.Context, release string) ([]kernel.Task, error)
	// SetResumeWait parks card id, back from a wait or whose next session
	// pod waits for a node, queued behind the work bound with reason, keeping the time its resumption first waited
	// (ResumedAt, QueueSince). The card holds no slot; MarkStarted ends it.
	// False: the card was in no state to park.
	SetResumeWait(ctx context.Context, id, reason string, now time.Time) (bool, error)
	// ResumeWaiters lists repository's cards waiting queued to resume, the
	// oldest resumption first (resumed_at, then id).
	ResumeWaiters(ctx context.Context, repository string) ([]kernel.Task, error)
	// SetQueueReason records why card id was refused a slot at now, keeping
	// queue_since from the first refusal with a reason of that kind, the
	// count's at any numbers.
	SetQueueReason(ctx context.Context, id, reason string, now time.Time) error
	// ListTasksByStatus lists tasks in status, highest priority first.
	ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error)
	// FreezeCards lists the freeze cards in status, every repository's, in
	// id order.
	FreezeCards(ctx context.Context, status string) ([]kernel.Task, error)
	// CountAdmitted counts repository's cards holding a work slot: running
	// or closing, in review in any gate but the approval's, or queued and
	// already admitted. A card the bound leaves out (Task.Unbound: a roll,
	// a factory pull request, a screening) and human and chat cards hold
	// none. A card that waits on a person (waiting-human, waiting-poster,
	// the approval gate), on a dependency (waiting-deps) or on its image
	// (waiting-image) holds none either: no session runs and no spend
	// accrues, so its slot frees at once (the tool card the image waits on
	// may need it), and the answer, the approval, the dependency or the
	// image that resumes it starts a session only under the bounds
	// (AdmitResume). A card waiting queued to resume holds none.
	CountAdmitted(ctx context.Context, repository string) (int, error)
	// PassedOver is the issue of a card of t's project that the queue
	// started ahead of t while t waited for a slot since since, 0 for none.
	PassedOver(ctx context.Context, t kernel.Task, since time.Time) (int64, error)
	// SlotHolders lists the cards CountAdmitted counts, over every project.
	SlotHolders(ctx context.Context) ([]kernel.Task, error)
	// CountQueue counts repository's queued cards not yet admitted
	// (roadmap 239's queue cap).
	CountQueue(ctx context.Context, repository string) (int, error)
	// ListQueuedByRepository lists repository's queued cards with an
	// issue, in filing
	// order, the oldest first: the order a freed slot admits them in.
	// created_at ties (Forgejo stamps whole seconds) break by issue
	// number, the filing sequence, so a same-second burst keeps its order.
	ListQueuedByRepository(ctx context.Context, repository string) ([]kernel.Task, error)
	// BoardTasks lists repository's live cards, as the console's board
	// reads them (console_store.go).
	BoardTasks(ctx context.Context, repository string) ([]BoardTask, error)
	// RecentlyFinishedTasks lists tasks that finished (done or failed)
	// within the last `within`, on the store's clock, and have no open model
	// hold: a call still streaming books its own cost, and settling it too
	// would book it twice. Tool and resource holds never touch LiteLLM key
	// spend, so they never hold up settlement.
	RecentlyFinishedTasks(ctx context.Context, within time.Duration) ([]string, error)
	// SettleSpend raises the task's booked model spend (its model and
	// settlement rows) to at least reported, LiteLLM's model spend: it books
	// the raise as a settlement row, sets spent_eur to the task's ledger sum
	// and reports whether it booked one.
	SettleSpend(ctx context.Context, id string, reported float64) (bool, error)
	// UnsettledTasks lists tasks that finished at least olderThan ago, on
	// the store's clock, with no open model hold and no final settlement
	// yet.
	UnsettledTasks(ctx context.Context, olderThan time.Duration) ([]string, error)
	// SettleSpendFinal sets the task's booked model spend to reported,
	// LiteLLM's final figure, down as well as up: it books the
	// difference as a settlement row, sets spent_eur to the task's ledger
	// sum, marks the task settled and reports whether it booked a row; a
	// settled task is never listed again.
	SettleSpendFinal(ctx context.Context, id string, reported float64) (bool, error)
	// RecordRefusal keeps why the intake made no card for issue, once per
	// key, and moves its time and hash when it is refused again;
	// IntakeRefusals lists them, the least recently refused first.
	RecordRefusal(ctx context.Context, repository string, issue int64, key, reason, bodySHA string) error
	IntakeRefusals(ctx context.Context, repository string, issue int64) ([]IntakeRefusal, error)
	// TaskByIssue looks up a task by the Forgejo issue mirroring it, for
	// webhook redelivery idempotency, preferring the live card when a
	// re-filed issue holds a final one beside it; false means no task is
	// linked to that issue yet.
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	// TasksByPR lists the tasks linked to pull request pr on repository,
	// newest first: a webhook on a factory pull request resolves the
	// still-open card of its number among them (roadmap 275).
	TasksByPR(ctx context.Context, repository string, pr int64) ([]kernel.Task, error)
	// TasksByRuling lists repository's cards that cite design ruling
	// ruling in their card block, whatever their status: the review gate
	// unions their stated clauses over the ruling's screen after.
	TasksByRuling(ctx context.Context, repository, ruling string) ([]kernel.Task, error)
	// InsertIntakeEvent records e and returns its id; 0 when the same
	// delivery or comment was recorded before.
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	// DeleteIntakeEvent deletes intake row id: a close answer whose close
	// failed (closeCard).
	DeleteIntakeEvent(ctx context.Context, id int64) error
	// SetQuestionInfo replaces the info of the question task's escalation
	// at comment commentID asked.
	SetQuestionInfo(ctx context.Context, taskID string, commentID int64, info string) error
	// SetCaseFace stores the face keys of case caseID on its newest ask,
	// in place of the suggestion the ask held before.
	SetCaseFace(ctx context.Context, caseID int64, keys map[string]any) error
	// SetQuestionProposal puts rung 2's recommendation and its preselected
	// action on the face of case caseID: its question_asked row's
	// recommendation and preselected, and for a case that is no monitor
	// flag's (beside) the card's newest question's recommendation too.
	SetQuestionProposal(ctx context.Context, taskID string, caseID int64, recommendation, by string, preselected map[string]any) error
	// ConfirmFactoryClose marks the task's factory_closed row for issue as
	// finished: its comment posted and its issue closed. A confirmed or
	// missing row is left as it is.
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	// UnconfirmedFactoryCloses lists up to limit factory_closed rows not
	// yet confirmed, oldest first: one of an issue created more than
	// olderThan ago, one of a card with no issue at any age.
	UnconfirmedFactoryCloses(ctx context.Context, olderThan time.Duration, limit int) ([]kernel.IntakeEvent, error)
	// ReleaseHandover deletes the card's hand-over claim, the failed
	// filing's, so a retry can claim it again.
	ReleaseHandover(ctx context.Context, taskID string) error
	// IntakeEvents lists a task's events, oldest first.
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	// AskAnchors are the faces of a task's ask cases that its issue comments
	// answer (askAnchorsOf), oldest comment first.
	AskAnchors(ctx context.Context, taskID string) ([]cases.AskAnchor, error)
	// TouchedByPerson reports whether a person acted on the task: an intake
	// event whose author is neither factoryd nor one of bots, or an answer
	// or park recorded as question_answered.
	TouchedByPerson(ctx context.Context, taskID string, bots ...string) (bool, error)
	// SetSignalled sets whether event id reached the task's workflow and
	// reports whether that changed it: setting true is the claim to signal
	// it, exclusive between the webhook path and the heal pass; setting
	// false releases a claim whose signal failed.
	SetSignalled(ctx context.Context, id int64, signalled bool) (bool, error)
	// UnaddressedChangeRequests lists the signalled change requests no
	// session has started on yet: newer than the task's latest session.
	UnaddressedChangeRequests(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	// SetTaskPR records the pull request a task's workflow opened.
	SetTaskPR(ctx context.Context, id string, number int64) error
	// SetAgentSummary records the agent's last message of its latest
	// pushed session.
	SetAgentSummary(ctx context.Context, id, summary string) error
	// SetAgentRepro records the coding session's file_repro filing; it
	// replaces the earlier one.
	SetAgentRepro(ctx context.Context, id string, repro answers.ReproAnswer) error
	// CapRefusal is the task's newest model call since since the gateway
	// refused at the month's or the project's cap, else at the day's, and
	// whether a model call of the task's agent since was allowed; nil for
	// none. A tool call's worst case is refused while smaller model calls
	// still fit, so it stops no session.
	CapRefusal(ctx context.Context, taskID string, since time.Time) (*plans.CapRefusal, error)
	// BudgetRefused reports whether a model call of the task's agent since
	// was refused at the task's own budget (refused_budget).
	BudgetRefused(ctx context.Context, taskID string, since time.Time) (bool, error)
	// ProviderRefusal is the decision and the reason of the task's agent's
	// first model call since since, ok true, when no later call of the
	// window was allowed: an outage, not a refusal. providerRefusal, at a
	// session's end, is its sole caller.
	ProviderRefusal(ctx context.Context, taskID string, since time.Time) (decision, reason string, ok bool, err error)
	// ModelAnswered reports whether the task's agent got a model answer
	// since since: the gateway booked one of its calls allowed.
	ModelAnswered(ctx context.Context, taskID string, since time.Time) (bool, error)
	// ModelAnsweredSince is when the first model call on alias after since
	// was allowed, on any alias for "", whichever card or purpose made it:
	// the provider answers the alias again. Zero for none.
	ModelAnsweredSince(ctx context.Context, alias string, since time.Time) (time.Time, error)
	// SessionsStartedSince counts the sessions of every card that started
	// after since.
	SessionsStartedSince(ctx context.Context, since time.Time) (int, error)
	// PlatformDeaths are the sessions, CI jobs and gate pods the platform
	// ended since since, newest first.
	PlatformDeaths(ctx context.Context, since time.Time) ([]kube.PodDeath, error)
	// SpendAndCallsBetween is what the task's audit rows in [from, to)
	// hold: a session's cost and calls in the card digest, and whether
	// its agent ran.
	SpendAndCallsBetween(ctx context.Context, taskID string, from, to time.Time) (CallWindow, error)
	// TaskCallTotals is the count of the task's model calls (audit rows
	// with tool = '') and the sums of their token columns: the figures the
	// cost and state block carries.
	TaskCallTotals(ctx context.Context, taskID string) (TaskCallTotals, error)
	// NewestCallAt is the time of the task's newest audit row, whatever
	// its kind, zero when it has none: when a running card last answered,
	// in the card digest.
	NewestCallAt(ctx context.Context, taskID string) (time.Time, error)
	// TaskSpendSince is task id's ledger spend booked at or after since:
	// what one factoryd call cost the task.
	TaskSpendSince(ctx context.Context, id string, since time.Time) (float64, error)
	// Free is the task's own headroom and its outstanding holds, and the
	// free task, day, month and project headroom under r's caps: the
	// figures the gateway fits the task's next call into (policy.ReadFree).
	Free(ctx context.Context, r policy.HoldRequest, at time.Time) (policy.TaskFree, policy.Free, error)
	// CalibrateEstimate is model call r calibrated for an estimate of calls
	// not yet made, and the ref's mean output (policy.CalibrateEstimate).
	CalibrateEstimate(ctx context.Context, r policy.HoldRequest) (policy.HoldRequest, int, error)
	// Opening is how the task's own newest sessions opened on ref
	// (policy.ReadOpening).
	Opening(ctx context.Context, taskID, ref string) (policy.Opening, error)
	// OverHoldCall is the task's agent's newest model call since since
	// that the gateway booked beyond its hold (COST OVER HOLD), nil for
	// none.
	OverHoldCall(ctx context.Context, taskID string, since time.Time) (*activityio.OverHoldCall, error)
	// SetTaskModelAlias moves a running session to alias: the gateway
	// admits the session's calls on it from the next one (the in-session
	// climb, roadmap 222, item 5).
	SetTaskModelAlias(ctx context.Context, id, alias string) error
	// PauseQueue pauses a project's merge queue while main is red
	// (roll_mainfix.go), and answers false when a plan's pause stands and
	// nothing was written; QueuePause reads it, SetQueuePauseRevert names
	// the revert card, ClearQueuePause ends it.
	PauseQueue(ctx context.Context, p cases.QueuePause) (bool, error)
	QueuePause(ctx context.Context, project string) (cases.QueuePause, bool, error)
	// ChainHeadRow reads repository's chain head row, the facts a stall or
	// repair card stands on.
	ChainHeadRow(ctx context.Context, repository string) (sha, status string, ok bool, err error)
	SetQueuePauseRevert(ctx context.Context, project, taskID string) error
	ClearQueuePause(ctx context.Context, project string) error
	// PauseQueueForRevert pauses the queue for a plan's group revert; false
	// when a pause stands. PlanQueuePauses are the pauses that name a plan.
	// ClearRevertPause ends the project's pause only while revertTask is
	// its card: a pause set since the caller read it stays.
	PauseQueueForRevert(ctx context.Context, p cases.QueuePause) (bool, error)
	PlanQueuePauses(ctx context.Context) ([]cases.QueuePause, error)
	ClearRevertPause(ctx context.Context, project, revertTask string) error
	// MarkReverted sets task id's reverted_at to at unless it has one,
	// and reports whether it set it.
	MarkReverted(ctx context.Context, id string, at time.Time) (bool, error)
	// PutLiveSession records a running session's sandbox; a retried
	// RunSession reattaches to it (LiveSession), SetLiveSessionLines
	// keeps how much of the pod's log the loop consumed,
	// SetLiveSessionDeadline, for the owner holding the row, the deadline a
	// raise moved, the agent time added it counts and the budget the
	// session took, SetLiveSessionPod, for the owner too, the pod's UID,
	// its node and the node's boot once it runs, with the moment it ran
	// and the deadline that moment set, SetLiveSessionStopping,
	// for the owner, when factoryd sent its stop, and the session's end
	// deletes it.
	PutLiveSession(ctx context.Context, l sessionfacts.LiveSession) error
	SetLiveSessionLines(ctx context.Context, taskID string, lines int) error
	SetLiveSessionDeadline(ctx context.Context, taskID, owner string, deadline time.Time, added time.Duration, budget float64) error
	SetLiveSessionPod(ctx context.Context, taskID, owner, uid, node, boot string, running, deadline time.Time) error
	SetLiveSessionStopping(ctx context.Context, taskID, owner string, at time.Time) error
	LiveSession(ctx context.Context, taskID string) (sessionfacts.LiveSession, bool, error)
	DeleteLiveSession(ctx context.Context, taskID string) error
	// ReleaseLiveSession deletes the row only while owner holds it and
	// answers whether it did: an attempt that deletes none holds nothing
	// of the session. TakeLiveSession gives the row from owner from to owner
	// to and answers whether it did.
	ReleaseLiveSession(ctx context.Context, taskID, owner string) (bool, error)
	TakeLiveSession(ctx context.Context, taskID, from, to string) (bool, error)
	// CreateHumanCard stores human card t and its ask's question_asked row
	// in one transaction, so no card waits on a human without its ask: a
	// new row; a queued agent card of t's id moved to the human lane; or,
	// with false and no ask written, the card of t's id that is not queued,
	// or for a plan's card the row of its key that exists. It answers the
	// stored card.
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	// StandingQuestion is the human card of repository whose objective
	// holds marker and that still waits, false for none.
	StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error)
	// AddAskLine adds line to the info of card taskID's newest ask from
	// source, once.
	AddAskLine(ctx context.Context, taskID, source, line string) error
	// SwitchToPlan moves direct card id to the plan track with
	// capabilities and without its pull request's number: a card of no
	// plan, not merged, queued, waiting on its dependencies or running.
	// False when no row changed.
	SwitchToPlan(ctx context.Context, id string, capabilities []string) (bool, error)
	// ProjectByRepository is the project row of repository (owner/name).
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
	// SetTaskUsage records what the task has used of its caps.
	SetTaskUsage(ctx context.Context, id string, u kernel.TaskUsage) error
	ResetTaskUsage(ctx context.Context, id string) error
	SetTaskProofLines(ctx context.Context, id string, lines int) error
	// DeliverySeen reports whether a webhook delivery was processed.
	DeliverySeen(ctx context.Context, id string) (bool, error)
	// RecordDelivery marks a webhook delivery processed.
	RecordDelivery(ctx context.Context, id string) error
	// PruneDeliveries forgets processed deliveries older than age.
	PruneDeliveries(ctx context.Context, age time.Duration) error
	InsertSession(ctx context.Context, s kernel.Session) error
	Session(ctx context.Context, id string) (kernel.Session, bool, error)
	// RecentSessions are task taskID's newest n sessions created before
	// before, newest first by created_at.
	RecentSessions(ctx context.Context, taskID string, before time.Time, n int) ([]kernel.Session, error)
	UpdateSession(ctx context.Context, id string, findings []string, restartState []byte) error
	// SetTaskRisk records the risk class GatePolicy gave the task's pull
	// request.
	SetTaskRisk(ctx context.Context, id, class string) error
	// SetTaskMergeCommit records the commit the merge made on the base;
	// the first write stands.
	SetTaskMergeCommit(ctx context.Context, id, commit string) error
	// PutMergeReceipt stores the task's merge receipt (roadmap 66); the
	// first write stands, so a merge path that runs again changes
	// nothing. It reports true only when this call stored the receipt.
	PutMergeReceipt(ctx context.Context, taskID string, receipt MergeReceipt) (bool, error)
	// MergeReceipt is the task's stored receipt; false when it has none.
	MergeReceipt(ctx context.Context, taskID string) (MergeReceipt, bool, error)
	// SetTaskImage records the image task id's sandbox runs on and the
	// registries it reaches, at each sandbox's start.
	SetTaskImage(ctx context.Context, id, digest string, egress []string) error
	// SetTaskImageName sets the project image task id runs on, by name.
	SetTaskImageName(ctx context.Context, id, image string) error
	// SetObjective replaces task id's objective, which the next session's
	// brief reads.
	SetObjective(ctx context.Context, id, objective string) error
	// ImagePark is task's latest park on an image; ParkImage records p as
	// it, parked now, waiting or (a refusal) woken at once; OpenToolCard
	// is the tool card of repository's image target that has not ended or
	// merged.
	ImagePark(ctx context.Context, task string) (activityio.ImagePark, bool, error)
	ParkImage(ctx context.Context, p activityio.ImagePark, waits bool) (activityio.ImagePark, error)
	OpenToolCard(ctx context.Context, repository, target string) (kernel.Task, bool, error)
	// OpenApproval records a pending approval request and returns its id;
	// a merge or plan request denies the task's earlier pending one of its
	// kind (a retry, a new head, a new plan revision) as superseded.
	OpenApproval(ctx context.Context, a kernel.ApprovalRequest) (int64, error)
	// ResolveApprovals decides the task's pending approval requests of
	// kind ("" = every kind): status approved or denied, by whom
	// ("factoryd" for the factory's own decisions) and why.
	ResolveApprovals(ctx context.Context, taskID, kind, status, by, note string) error
	// DecideApproval decides one pending request of kind; ErrNotFound when
	// it is not pending.
	DecideApproval(ctx context.Context, id int64, kind, status, by, note string) error
	// UndecideApproval puts request id back to pending, undecided, for
	// reason: why its decision did not take effect.
	UndecideApproval(ctx context.Context, id int64, reason string) error
	// ReopenApproval puts the task's newest request of kind, pending or
	// approved, back to pending with note: why the approval has not taken
	// effect (a refused or failed merge); a denied one stays denied.
	ReopenApproval(ctx context.Context, taskID, kind, note string) error
	// ApprovalRequests lists the requests in status, oldest first: the
	// console's approval cards.
	ApprovalRequests(ctx context.Context, status string) ([]kernel.ApprovalRequest, error)
	// NewestApproval is the task's newest request of kind, whatever its
	// status; false when it has none.
	NewestApproval(ctx context.Context, taskID, kind string) (kernel.ApprovalRequest, bool, error)
	// SetGate records that the task entered gate at since; a finished
	// task enters none.
	SetGate(ctx context.Context, id, gate string, since time.Time) error
	// InsertAlert records an alert and returns its id; 0 when the task
	// has its screening alert already (one per task).
	InsertAlert(ctx context.Context, a alerts.Alert) (int64, error)
	// ResolveAlert records the gate supervisor's verdict on an open
	// gate_bound alert and merges detail into the alert's.
	ResolveAlert(ctx context.Context, id int64, kind, verdict, by string, detail map[string]any) error
	// JudgeTaskAlerts sets verdict on the task's alert rows of kind that
	// have none.
	JudgeTaskAlerts(ctx context.Context, taskID, kind, verdict, by string) error
	// JudgeOpenTaskAlerts sets verdict on every alert of the task that has
	// none, whatever its kind.
	JudgeOpenTaskAlerts(ctx context.Context, taskID, verdict, by string) error
	// ScreeningLetRun tells whether a person let task taskID run past its
	// suspect screening: its screening alert judged noise.
	ScreeningLetRun(ctx context.Context, taskID string) (bool, error)
	// OpenReportTask creates report task t unless its parent has one of
	// its source, and returns the parent's report task of that source.
	OpenReportTask(ctx context.Context, t kernel.Task) (kernel.Task, error)
	// ReportOf is parent's report task of source.
	ReportOf(ctx context.Context, parent, source string) (kernel.Task, bool, error)
	// TasksByParent is the tasks whose parent is task id, in any status,
	// oldest first.
	TasksByParent(ctx context.Context, id string) ([]kernel.Task, error)
	// PlanCards are the cards plan filed (source plan) that hold their
	// key: a retried card's replacement in its place.
	PlanCards(ctx context.Context, plan string) ([]kernel.Task, error)
	// OpenPlans are repository's open plans: its plan-track cards without
	// a plan_closed event, whatever their status, in filing order.
	OpenPlans(ctx context.Context, repository string) ([]kernel.Task, error)
	// OpenGroups are the groups open on main, by repository, the earliest
	// FirstMerge first, then by plan: the plans with a merged card (a merge
	// commit or a pull_request_merged event) and no plan_closed event.
	OpenGroups(ctx context.Context) (map[string][]gateresults.Group, error)
	// PlansBetweenRounds are the done or closed plan cards without a
	// plan_closed event whose newest revision's outline has parts, by id.
	PlansBetweenRounds(ctx context.Context) ([]string, error)
	// PlansAwaitingCriteria are the plan cards done or failed, the plans
	// the criteria gate can still run for, or closed after a run of the
	// gate on main's head, which may have withdrawn their rows, without a
	// plan_closed event, whose newest revision names criteria and no later
	// round, which filed the integration card of that revision, and whose
	// cards are all final or merged, by id.
	PlansAwaitingCriteria(ctx context.Context) ([]string, error)
	// PlanMerged says whether a card of plan holds an unreverted merge
	// (a merge commit, or a pull_request_merged row): the rule that opens
	// the plan's production group.
	PlanMerged(ctx context.Context, plan string) (bool, error)
	// PlanClosesToFinish are the plan cards whose close recorded
	// plan_closed and is still to finish, by plan id with the closing words
	// (none for a failed card factoryd closed itself): a done card whose
	// person's Close left its issue open, a failed card not yet ended. A
	// row of the last minute is the console's own close in progress: its
	// four Forgejo calls time out at 15 s each, so it has ended well before
	// the sweep takes the row.
	PlanClosesToFinish(ctx context.Context) (map[string]string, error)
	// PlanClosed reports whether plan has its plan_closed event row, the
	// fact OpenGroups reads, and the time of its first.
	PlanClosed(ctx context.Context, plan string) (at time.Time, closed bool, err error)
	// Release is repository's production hold, Release{Repository:
	// repository} when it has no row; Releases are every row, by
	// repository.
	Release(ctx context.Context, repository string) (Release, error)
	Releases(ctx context.Context) ([]Release, error)
	// RecordReleaseAsk records the project CI's ask of /release at, and
	// commit as told held when held.
	RecordReleaseAsk(ctx context.Context, repository, commit string, held bool, at time.Time) error
	// PutReleaseHold is the keeper's write of the clock since, unless one
	// runs, and of the ask asked. It writes only where asked_at is still
	// was and held_since still wasHeld, the values the keeper read, so a
	// Deploy now meanwhile stands, its restarted clock telling it even where
	// asked_at was none; it answers whether it wrote. Zero is none in all
	// four. Only the keeper's Pass calls it.
	PutReleaseHold(ctx context.Context, repository string, since, asked, was, wasHeld time.Time) (bool, error)
	// SetDeployNow releases commit: the clock restarts at since and the
	// last ask is cleared, with ended, the ended hold's fact, in the same
	// transaction (none when zero).
	SetDeployNow(ctx context.Context, repository, commit string, since time.Time, ended kernel.Event) error
	// ClearDeployNow ends the Deploy now window of commit; a newer Deploy
	// now stands.
	ClearDeployNow(ctx context.Context, repository, commit string) error
	// EndReleaseHold is the release: the clock, the last ask and Deploy now
	// cleared, with ended, the hold's fact, in the same transaction (none
	// when zero).
	EndReleaseHold(ctx context.Context, repository string, ended kernel.Event) error
	// ClearToldHeld forgets commit as told held; a newer one stands.
	ClearToldHeld(ctx context.Context, repository, commit string) error
	// FixesMergedSince are repository's fix cards (fixSources) merged
	// after since, by their merge: its pull_request_merged event, else the
	// finish of a card with a merge commit, as OpenGroups reads it.
	FixesMergedSince(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error)
	// SetTaskPlanRevision records the plan revision a task runs against: a
	// card's first session its own, pinned there, a prover's the round it
	// proves.
	SetTaskPlanRevision(ctx context.Context, id string, revision int) error
	// UpdatePlanCardBrief replaces a not-yet-started card's stored brief
	// (Objective), image and rung with card's, its card's of the
	// plan's newest revision.
	UpdatePlanCardBrief(ctx context.Context, id string, card kernel.Task) error
	// AddTaskDeps records that task id waits on each of dependsOn; an
	// edge recorded before stays as it is.
	AddTaskDeps(ctx context.Context, id string, dependsOn []string) error
	// RemoveTaskDeps drops task id's waits on each of dependsOn.
	RemoveTaskDeps(ctx context.Context, id string, dependsOn []string) error
	// ProjectMonthSpend is repository's ledger spend in the UTC month of
	// at, as the gateway's project headroom counts it.
	ProjectMonthSpend(ctx context.Context, repository string, at time.Time) (kernel.ProjectSpend, error)
	// MonthSpend is the whole factory's ledger spend in the UTC month of
	// at, as the month cap counts it.
	MonthSpend(ctx context.Context, at time.Time) (MonthSpend, error)
	// Enforced is the spend the day and month caps count at at, the
	// ledger's with the open holds (policy.LedgerEnforced).
	Enforced(ctx context.Context, at time.Time) (policy.Enforced, error)
	// NewestCapReset is the newest reset of cap, of repository for a
	// project's, in the cap's UTC period of at; nil without one.
	NewestCapReset(ctx context.Context, cap, repository string, at time.Time) (*policy.CapReset, error)
	// OpenDependencies are the cards task id waits on that are not done,
	// each with its status, by issue number.
	OpenDependencies(ctx context.Context, id string) ([]plans.Dependency, error)
	// WaitingDependents are the tasks in waiting-deps that wait on id.
	WaitingDependents(ctx context.Context, id string) ([]string, error)
	// Dependents are the cards that depend on task id, each with its
	// status, by issue number.
	Dependents(ctx context.Context, id string) ([]plans.Dependency, error)
	// Dependencies are the cards task id depends on, each with its
	// status, those not done first.
	Dependencies(ctx context.Context, id string) ([]plans.Dependency, error)
	// ReplaceCard puts card t in the place of card id, in status, in one
	// transaction: id lets go of its plan key, which t holds, if any; t is
	// inserted with every dependency of id, and every task waiting on id
	// waits on t. A retry replaces a failed card, a hand-over a card
	// waiting on a human. False, and nothing changed, when id is no card in
	// status holding t's key (none outside a plan) or t exists already.
	ReplaceCard(ctx context.Context, id, status string, t kernel.Task) (bool, error)
	// CreateSuccessor inserts t, the successor of card id, in one
	// transaction with every dependency of id, and every task waiting on id
	// waits on t.
	CreateSuccessor(ctx context.Context, id string, t kernel.Task) error
	// MoveDependents points every card of plan to that waits on from at to
	// instead, and answers those cards; a card that waits on to already
	// keeps that one edge.
	MoveDependents(ctx context.Context, from, to string) ([]string, error)
	// FundCard raises task id's budget by eur, up to its ceiling, else up
	// to ceiling, and writes e, its card_funded row (PGStore.FundCard).
	FundCard(ctx context.Context, id string, eur, ceiling float64, e kernel.Event) (from, to float64, err error)
	// PoolDrawn is what repository's cards drew from the escalation pool
	// in the UTC month of month, every rung's draws below a human's.
	PoolDrawn(ctx context.Context, repository string, month time.Time) (policy.Draw, error)
	// CardDrawn is what task taskID drew from the pool in its life on
	// rungs 0 and 1, the draws the per-card bound counts.
	CardDrawn(ctx context.Context, taskID string) (policy.Draw, error)
	// DrawCard writes an answer's draw for card taskID when no case ends
	// with it (PGStore.DrawCard), and answers whether it wrote a row.
	DrawCard(ctx context.Context, taskID string, d CaseDraw) (bool, error)
	// AddPlanRevision stores plan as task id's next revision and returns
	// its number; a plan equal to the newest (sha) is that revision.
	AddPlanRevision(ctx context.Context, id string, plan json.RawMessage, sha string) (int, error)
	// SetPlanDraft keeps plan, the planner's refused filing, and the
	// findings it was refused for as task id's one draft, replacing the last.
	SetPlanDraft(ctx context.Context, id string, plan json.RawMessage, findings []string) error
	// DeletePlanDraft drops task id's draft: a filing was accepted.
	DeletePlanDraft(ctx context.Context, id string) error
	// PlanDraft is task id's draft; AddPlanRevision deletes it.
	PlanDraft(ctx context.Context, id string) (PlanDraft, bool, error)
	// CodeMemory is card id's code memory, SetCodeMemory replaces it and
	// AddPlace adds one place, false when it holds answers.MaxPlaces.
	CodeMemory(ctx context.Context, id string) (CodeMemory, bool, error)
	SetCodeMemory(ctx context.Context, id string, m CodeMemory) error
	AddPlace(ctx context.Context, id string, p answers.Place) (bool, error)
	// PlanRevision is revision n of task id's plan, the newest for 0.
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
	// PutPlanQuestions stores revision's questions of plan task id, numbered
	// from 1, unless it has them already, and reports whether it did.
	PutPlanQuestions(ctx context.Context, id string, revision int, qs []plans.PlanQuestion) (bool, error)
	// PutPlanConfirmation appends the confirmation question to revision's
	// questions, after the planner's, kind confirmation, unless it has it
	// already, and returns its index and whether it stored it.
	PutPlanConfirmation(ctx context.Context, id string, revision int, q plans.PlanQuestion) (int, bool, error)
	// PlanConfirmed is the newest of plan task id's revisions whose
	// confirmation question is decided confirm, and whether there is one.
	PlanConfirmed(ctx context.Context, id string) (revision int, ok bool, err error)
	// PlanQuestions are revision's questions of plan task id in order,
	// each with its answer once given.
	PlanQuestions(ctx context.Context, id string, revision int) ([]plans.PlanQuestion, error)
	// AnswerPlanQuestion records by's answer to question idx of revision,
	// the confirmation's decision with its findings, a real question's
	// answer: ErrAnswered when it has one (a confirmation's is its
	// decision), ErrNotFound when there is no such question.
	AnswerPlanQuestion(ctx context.Context, id string, revision, idx int, decision, answer, by string) error
	// AnswerPlanQuestions records by's answers to plan task id's revision
	// in one statement: ErrAnswered when any question has an answer,
	// ErrNotFound when there is no such question; none is stored then.
	AnswerPlanQuestions(ctx context.Context, id string, revision int, answers []PlanAnswer, by string) error
	// OpenPlanQuestions is how many of revision's questions wait: a
	// confirmation until its decision, every other question until its
	// answer.
	OpenPlanQuestions(ctx context.Context, id string, revision int) (int, error)
	// ConfirmationIndex is revision's confirmation question's index, and
	// whether it has one.
	ConfirmationIndex(ctx context.Context, id string, revision int) (int, bool, error)
	// PutPlanCatches stores revision's caught holes of one kind and finder,
	// the recording rule's ledger, unless it has them already, and reports
	// whether it did.
	PutPlanCatches(ctx context.Context, id string, revision int, kind, finder string, details []string) (bool, error)
	// PlanCatches are a plan task's catches, revision, kind and idx order.
	PlanCatches(ctx context.Context, id string) ([]PlanCatch, error)
	// The spec's verdict as data (the spec-intake concept, pieces 7 and
	// 8): verdict rows on the plan's integration card, one per source, and
	// the tasks that carry them.
	PutCriteriaVerdicts(ctx context.Context, taskID, source, by string, rows []gateresults.CriterionVerdict) error
	// PutGateVerdicts writes a gate run's rows of source on card taskID as
	// PutCriteriaVerdicts does, then deletes every row but the approver's
	// of the criteria of drop, in one transaction. A run on card writer's
	// pull request (writer not "") writes nothing once writer ended
	// undelivered (ErrCardEnded), and the end of writer waits for a write.
	PutGateVerdicts(ctx context.Context, writer, taskID, source string, rows []gateresults.CriterionVerdict, drop []string) error
	// ClosePlanWithWaivers writes what prepare decides (a PlanClose) and
	// ends plan's pending criteria asks in one transaction that locks the
	// plan's task row, re-checks it is at rest (ErrNotDonePlan) and not
	// closed (ErrPlanClosed), and runs prepare under the lock.
	ClosePlanWithWaivers(ctx context.Context, plan, by string, prepare func(context.Context) (PlanClose, error)) error
	// DeleteVerdictsButApprover deletes task's rows of criterion from
	// every source but the approver's; none is no error.
	DeleteVerdictsButApprover(ctx context.Context, taskID, criterion string) error
	CriteriaVerdicts(ctx context.Context, taskID string) ([]gateresults.CriterionVerdict, error)
	CriteriaVerdictTasks(ctx context.Context) ([]string, error)
	// The plan's blind proofs (the spec-intake concept, piece 6): a round's
	// hold-out proposals, every row, the undecided count of one round, the
	// human's okay or drop, the sweep of a closing round, the prover's
	// filing with each test's run at main and its store after the session, the review
	// model's judgment of the stored filing, the drop of an extra promise
	// the plan's cards cannot meet, the gate's opening
	// of a stored proof, the open plans whose cards are filed,
	// and the project's past reverts.
	PutPlanProofs(ctx context.Context, id string, round int, proposals []gateresults.PlanProof) (bool, error)
	PlanProofs(ctx context.Context, id string) ([]gateresults.PlanProof, error)
	UndecidedProofs(ctx context.Context, id string, round int) (int, error)
	DecidePlanProof(ctx context.Context, id string, round, idx int, state string) error
	SweepPlanProofs(ctx context.Context, id string) error
	FilePlanProofs(ctx context.Context, id string, filed []gateresults.PlanProof) error
	StorePlanProofs(ctx context.Context, id string) error
	JudgePlanProofs(ctx context.Context, id string, judged []gateresults.PlanProof) error
	DropPlanProof(ctx context.Context, id string, idx int) (bool, error)
	OpenPlanProof(ctx context.Context, id string, idx int) (bool, error)
	PlansOwedProofs(ctx context.Context) ([]string, error)
	PastReverts(ctx context.Context, repository string) ([]string, error)
	// CreatePlanCard inserts plan card t unless its plan has a card of its
	// key, and returns the plan's card of that key.
	CreatePlanCard(ctx context.Context, t kernel.Task) (kernel.Task, error)
	// SetTaskIssue links task id to its issue.
	SetTaskIssue(ctx context.Context, id string, issue int64) error
	// UncommittedRolls and MarkRollsCommitted are a roll task's requests
	// its branch does not carry yet (RollCommit).
	UncommittedRolls(ctx context.Context, taskID string) ([]RollRequest, error)
	// TaskRolls are a roll task's requests, oldest first: a write cuts the
	// branch at the newest run's commit that holds main's files, pins that
	// run's build and carries the requests of that run and the older ones
	// (RollCommit).
	TaskRolls(ctx context.Context, taskID string) ([]RollRequest, error)
	ForgetRollRequest(ctx context.Context, sha string) error
	MarkRollsCommitted(ctx context.Context, taskID string, shas []string, head string) error
	// RollHead is the branch commit RollCommit last wrote for a roll task.
	RollHead(ctx context.Context, taskID string) (string, error)
	// RebaseRolls frees task's roll markings made past the head its branch
	// sits at, and reports whether any request is marked at that head at
	// all (RebaseRolls).
	RebaseRolls(ctx context.Context, taskID, head string) (bool, error)
	// SetTaskSHA sets the commit a task's branch was cut from, its base.
	SetTaskSHA(ctx context.Context, id, sha string) error
	// The merge queue (workflow_queue.go).
	EnterQueue(ctx context.Context, project, taskID string) (QueueSpot, error)
	QueueHead(ctx context.Context, project string) (string, bool, error)
	LeaveQueue(ctx context.Context, taskID string) (project string, left bool, err error)
	MergeQueuePlaces(ctx context.Context) (map[string]activityio.QueuePlace, error)
	WaitingQueueHeads(ctx context.Context) ([]string, error)
	// RoutineRunOfTask and EndRoutineRun end the run of a routine's card
	// when the card ends (taskEnded), and RepointRoutineRun hands the run
	// to the agent card a go files (Runner.Go). BumpRunsInFlight finds the
	// loops of bump runs (healBumpRuns).
	RoutineRunOfTask(ctx context.Context, taskID string) (kernel.RoutineRun, bool, error)
	EndRoutineRun(ctx context.Context, project, routine string, run int, outcome, note, taskID string, issue int64, costEUR float64) error
	RepointRoutineRun(ctx context.Context, taskID, newTaskID string, issue int64) error
	BumpRunsInFlight(ctx context.Context) ([]kernel.RoutineRun, error)
	// Project is the project row of name.
	Project(ctx context.Context, name string) (kernel.Project, bool, error)
	// Record writes an event row: the runner's Timeline records factoryd's
	// own events beside their timeline lines through it.
	Record(ctx context.Context, e kernel.Event) (int64, error)
	// TaskEvents lists task id's events newest first, at most limit.
	TaskEvents(ctx context.Context, id string, limit int) ([]kernel.Event, error)
	// TaskEventsOfKind lists task id's events of kind newest first, at most limit.
	TaskEventsOfKind(ctx context.Context, id, kind string, limit int) ([]kernel.Event, error)
	// AlertByFingerprint is the newest alert row of kind and fingerprint:
	// an alert card's pre-check reads whether its alert still fires.
	AlertByFingerprint(ctx context.Context, kind, fingerprint string) (alerts.Alert, bool, error)
	// The cases of a card (ladder_cases.go): one record per problem, with the
	// steps of the rungs that worked on it.
	OpenCase(ctx context.Context, c cases.Case) (cases.Case, bool, error)
	AppendCaseStep(ctx context.Context, s cases.CaseStep) (int64, error)
	EndCaseStep(ctx context.Context, st cases.CaseStep) error
	// EnsureChatTask is project name's chat task for the month of at, whose
	// budget the project agent's and the rungs' model calls book on.
	EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error)
	// ToHuman moves live case id to the human, the one writer of at_human,
	// once the door passes it (doorRefusal).
	ToHuman(ctx context.Context, id int64) error
	// SetCaseFact sets fact key of live case id to value, or removes it
	// for the empty value.
	SetCaseFact(ctx context.Context, id int64, key, value string) error
	// SetCaseFacts sets each of facts on live case id, whatever its type.
	SetCaseFacts(ctx context.Context, id int64, facts map[string]any) error
	// StartRung1Step appends rung 1's step st on a case of task taskID
	// unless the task's cases hold limit steps of rung 1 already (atLimit),
	// the count and the insert one write.
	StartRung1Step(ctx context.Context, taskID string, limit int, st cases.CaseStep) (id int64, atLimit bool, err error)
	// SetCaseWake sets who owns the next move on case id, the events that
	// end its wait, and when the case-wake pass wakes it if none does.
	SetCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error
	// DueCases lists the live cases whose next_wake_at passed, oldest
	// first.
	DueCases(ctx context.Context, now time.Time, limit int) ([]cases.Case, error)
	// ExpireSteps ends every in-progress step past its due_at as handed
	// up, Found naming the bound its rung did not answer within.
	ExpireSteps(ctx context.Context, now time.Time) ([]cases.CaseStep, error)
	// WaitCaseStep puts in-progress step id on the model provider's wait: no
	// due ends it and its case gets no wake, until RearmCaseSteps.
	WaitCaseStep(ctx context.Context, id int64, found string) error
	// ProviderWaits lists the rung-2 steps in progress of every repository
	// that waits on its model provider, the oldest wait first.
	ProviderWaits(ctx context.Context) ([]WaitingStep, error)
	// RearmCaseSteps ends the wait of steps ids at a new due, an open case's
	// wake with it, and answers the ids it re-armed.
	RearmCaseSteps(ctx context.Context, ids []int64, due time.Time) ([]int64, error)
	// ProviderOutageCards lists the provider outage cards, every
	// repository's in any status, newest first.
	ProviderOutageCards(ctx context.Context) ([]kernel.Task, error)
	// MonitorEvents are the events of kinds past the monitor's cursor and
	// past after, oldest first, at most limit. The first read plants the
	// cursor at the newest event, so no history raises a flag.
	MonitorEvents(ctx context.Context, after int64, kinds []string, limit int) ([]kernel.Event, error)
	// SetMonitorCursor moves the monitor's cursor to eventID, never back.
	SetMonitorCursor(ctx context.Context, eventID int64) error
	// FlaggedEnds lists the ended cards that hold a live monitor flag's
	// case: the sweep reads each, so a flag whose condition cleared with
	// no event left on the card still withdraws.
	FlaggedEnds(ctx context.Context) ([]string, error)
	ResolveCase(ctx context.Context, id int64, r cases.CaseResolution, d *CaseDraw, st *cases.CaseStep, sig *activityio.TaskSignal) error
	// StartRungStep appends a rung's in-progress step and gives the rung
	// the case with its wake at the step's due, in one transaction.
	StartRungStep(ctx context.Context, st cases.CaseStep) (int64, error)
	// PendingCaseSignals lists the case signals no send delivered, pending
	// since before at; SettleCaseSignal ends one when done, or counts a
	// failed send of it.
	PendingCaseSignals(ctx context.Context, at time.Time, limit int) ([]PendingSignal, error)
	SettleCaseSignal(ctx context.Context, caseID int64, name string, done bool) error
	WithdrawCase(ctx context.Context, id int64, reason string) error
	CaseByID(ctx context.Context, id int64) (cases.Case, error)
	OpenCasesOf(ctx context.Context, taskID string) ([]cases.Case, error)
	NewestAskCase(ctx context.Context, taskID string) (cases.Case, error)
	CasesOf(ctx context.Context, taskID string) ([]cases.Case, error)
	CaseSteps(ctx context.Context, caseID int64) ([]cases.CaseStep, error)
	OpenCasesIn(ctx context.Context, repository string) ([]cases.Case, error)
	ReconcileCases(ctx context.Context, repository string) (CaseHealReport, error)
}

// storeBase is what every part's store holds: the pool, the event bus and
// the seal key, with the SQL of the kernel's tables. PGStore is the sum of
// the parts' stores over one base.
type storeBase struct {
	db  *sql.DB
	bus *EventBus
	// TryLockCase takes the lock Act holds while it answers a case, which the heal
	// takes before it ends one, and answers false when Act holds it; main sets it
	// from the Runner. Nil takes none.
	TryLockCase func(id int64) (unlock func(), ok bool)
	// sealKey is the key the mirror tokens are sealed under, the console
	// session key (CONSOLE_SESSION_KEY), set once by SetSealKey before
	// factoryd serves; nil: no mirror token may be written or read. It
	// sits behind an atomic pointer, so SetSealKey's write never races a
	// seal's or an open's read of it.
	sealKey atomic.Pointer[[]byte]
}

// PGStore is the Postgres task store, pgx/v5 in stdlib mode: the base's
// store and every part's store over it, so a caller that holds the sum
// reaches every method through the embedded stores. A part's own code holds
// its store alone.
type PGStore struct {
	*storeBase
	*askStore
	*cardStore
	*chainStore
	*mirrorStore
	*gatesStore
	*intakeStore
	*kube.KubeStore
	*ladderStore
	*metrics.MetricsStore
	*planningStore
	*policyStore
	*projectsStore
	*proofsStore
	*rollStore
	*sessionStore
	*workflowStore
	*consoleStore
	*digestStore
}

var _ kube.ClusterStore = (*PGStore)(nil)

// newPGStore sums every part's store over base.
func newPGStore(base *storeBase) *PGStore {
	s := &PGStore{storeBase: base}
	s.askStore = &askStore{storeBase: base}
	s.cardStore = &cardStore{storeBase: base}
	s.chainStore = &chainStore{storeBase: base}
	s.mirrorStore = &mirrorStore{storeBase: base}
	s.gatesStore = &gatesStore{storeBase: base}
	s.intakeStore = &intakeStore{storeBase: base}
	s.KubeStore = kube.NewKubeStore(base.db)
	s.ladderStore = &ladderStore{storeBase: base}
	s.MetricsStore = metrics.NewMetricsStore(base.db)
	s.planningStore = &planningStore{storeBase: base}
	s.policyStore = &policyStore{storeBase: base}
	s.projectsStore = &projectsStore{storeBase: base}
	s.proofsStore = &proofsStore{storeBase: base}
	s.rollStore = &rollStore{storeBase: base}
	s.sessionStore = &sessionStore{storeBase: base}
	s.workflowStore = &workflowStore{storeBase: base}
	s.consoleStore = &consoleStore{storeBase: base, chainStore: s.chainStore, workflowStore: s.workflowStore}
	s.digestStore = &digestStore{storeBase: base, planningStore: s.planningStore, workflowStore: s.workflowStore}
	return s
}

// SetSealKey sets the key the mirror tokens are sealed at rest with:
// the console session key (CONSOLE_SESSION_KEY), which factoryd reads
// beside the console (roadmap 273). factoryd's mains call it once at
// boot, before any store call, and it is safe beside one.
func (s *storeBase) SetSealKey(key []byte) {
	k := slices.Clone(key)
	s.sealKey.Store(&k)
}

// sealKeyBytes is the seal key SetSealKey set, nil while none was set.
// The mirror token's seal and open are its callers; the atomic load
// keeps their read safe beside a boot-time store of the key.
func (s *storeBase) sealKeyBytes() []byte {
	if k := s.sealKey.Load(); k != nil {
		return *k
	}
	return nil
}

// SetBus wires the event bus: Record publishes every row through it so
// the console's stream can fan out without polling the table. factoryd's
// main is its sole caller, once at boot before serving.
func (s *storeBase) SetBus(b *EventBus) { s.bus = b }

// OpenStore opens the task store and applies pending migrations on boot:
// factoryd's three mains (main, register, remove-project) call it. An
// empty databaseURL makes pgx assemble the connection from the PG* vars;
// a failed migrate closes the pool and answers the migrate error alone.
func OpenStore(ctx context.Context, databaseURL string) (*PGStore, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, err
	}
	s := newPGStore(&storeBase{db: db})
	if err := schema.Migrate(ctx, db); err != nil {
		db.Close() // #nosec G104 -- already returning the migrate error; the close error would only mask it
		return nil, err
	}
	return s, nil
}

// OpenStoreReadOnly opens the task store for reading alone: no migration
// runs and every session of the pool is read-only, so a write or a schema
// change fails at the database. It serves the commands that read a
// database they must not change.
func OpenStoreReadOnly(ctx context.Context, databaseURL string) (*PGStore, error) {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["default_transaction_read_only"] = "on"
	db := stdlib.OpenDB(*cfg)
	if err := db.PingContext(ctx); err != nil {
		db.Close() // #nosec G104 -- already returning the ping error
		return nil, err
	}
	return newPGStore(&storeBase{db: db}), nil
}

// toJSON marshals v for a jsonb column, passing a []byte v through as it
// lies. Only this file's writers call it — insertTask's and SwitchToPlan's
// capabilities, the session findings and restart state; a marshal failure
// fails the caller's write before any SQL runs.
func toJSON(v any) ([]byte, error) {
	if b, ok := v.([]byte); ok {
		return b, nil
	}
	return json.Marshal(v)
}

// fromJSON reads a jsonb column as a string slice: empty (NULL or "")
// answers none. The two scanners scanTask and scanSession are its
// callers; a column that will not unmarshal fails their read.
func fromJSON(b []byte) ([]string, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateTask inserts t as a new row, with no conflict clause: a second
// insert of the same id errors at the base. Its callers file agent cards
// (an issue webhook, the API's FileTask, a successor); a human card goes
// through CreateHumanCard. insertTask's one-card-per-issue guard runs first.
func (s *storeBase) CreateTask(ctx context.Context, t kernel.Task) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	if err := InsertTask(ctx, tx, t, ""); err != nil {
		return err
	}
	return tx.Commit()
}

// InsertTask, the package helper, inserts t through db, onConflict the
// insert's conflict clause, so the pool's writers and a retry's
// transaction (ReplaceCard) reuse it. An issue a live card of the
// same repository still holds is refused, naming the holder (roadmap 298).
func InsertTask(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, t kernel.Task, onConflict string) error {
	// One card per issue (roadmap 298): a second task still live on the
	// same issue number of the same repository is refused, naming the card
	// that holds the issue. Identity only — likeness is never judged.
	if t.IssueNumber != 0 {
		var holderID, holderStatus string
		err := db.QueryRowContext(ctx, `SELECT id, status FROM tasks
			WHERE repository = $1 AND issue_number = $2 AND id <> $3 AND status <> ALL($4)
			ORDER BY created_at LIMIT 1`, t.Repository, t.IssueNumber, t.ID, cases.FinalStatuses).
			Scan(&holderID, &holderStatus)
		switch {
		case err == nil:
			return &Refusal{Kind: RefusalIssue, Holder: holderID, Status: holderStatus, IssueNo: t.IssueNumber, Repository: t.Repository}
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	// One card per roadmap item: any card of the repository citing the
	// item holds it, open or done, and a second filing is refused, naming
	// the holder. A closed or failed card the filing names as its refile
	// (`refile_of`) frees the item, and the filing takes it over.
	refile := alerts.CardOf(t.Objective).RefileOf
	if t.RoadmapItem != 0 {
		var holder kernel.Task
		err := db.QueryRowContext(ctx, `SELECT id, status, COALESCE(issue_number, 0) FROM tasks
			WHERE repository = $1 AND roadmap_item = $2 AND id <> $3 AND NOT roadmap_released AND NOT `+refiledCard("$4")+`
			ORDER BY created_at LIMIT 1`, t.Repository, t.RoadmapItem, t.ID, refile).
			Scan(&holder.ID, &holder.Status, &holder.IssueNumber)
		switch {
		case err == nil:
			return &Refusal{Kind: RefusalRoadmap, Holder: holder.ID, Status: holder.Status, HolderIssue: holder.IssueNumber, Item: t.RoadmapItem, Repository: t.Repository}
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	caps, err := toJSON(t.RequiredCapabilities)
	if err != nil {
		return err
	}
	ships := []byte("[]")
	if len(t.ShipsClauses) > 0 {
		if ships, err = json.Marshal(t.ShipsClauses); err != nil {
			return err
		}
	}
	var created *time.Time
	if !t.CreatedAt.IsZero() {
		created = &t.CreatedAt
	}
	// an agent task starts in intake, since the work was asked for; a task
	// inserted already ended carries its finish time in the same statement
	// (roadmap 271): the tasks_final_finished_at check refuses one without
	q := `INSERT INTO tasks (id, priority, required_capabilities, risk_class, budget_eur, spent_eur, status,
		                    objective, repository, sha, repro_base, kind, issue_number, source, repro_command, created_at, gate, gate_since,
		                    author, author_writer, parent_task, track, process, plan_key, alert_fingerprint, rung, track_open, pr_number, carry_pr, ships_ruling, ships_clauses, image, finished_at, roadmap_item, raised_sessions, raised_time_s, ceiling_eur,
		                    why, summary, brief_unchecked, chat_filed, tool_image, plan_revision, moments)
	 VALUES ($1, $2, $3::jsonb, $4, $5, $6, $7, $8, $9, $10, NULLIF($11, ''), $12, $13, $14, $15, COALESCE($16, now()),
         CASE WHEN $12 = 'agent' THEN $17 ELSE '' END,
         CASE WHEN $12 = 'agent' THEN COALESCE($16, now()) END, $18, $19, NULLIF($20, ''),
         NULLIF($21, ''), NULLIF($22, ''), NULLIF($23, ''), NULLIF($24, ''), $25, $26, $27, $31, $28, $29::jsonb, $30,
         CASE WHEN $7 IN ('done', 'failed', 'closed', 'merged') THEN COALESCE($16, now()) END, $32, $33, $34, NULLIF($35::numeric, 0),
         $36, $37, $38, $39, NULLIF($40, ''), $41, $42::jsonb)
	 ` + onConflict // #nosec G202 -- onConflict is one of insertTask's constant clauses
	_, err = db.ExecContext(ctx, q,
		t.ID, t.Priority, caps, t.RiskClass, t.BudgetEUR, t.SpentEUR, t.Status,
		t.Objective, t.Repository, t.SHA, t.ReproBase, defaultKind(t.Kind), t.IssueNumber, t.Source, t.ReproCommand, created, gateresults.GateIntake,
		t.Author, t.AuthorWriter, t.Parent, t.Track, t.Process, t.PlanKey, t.AlertFingerprint, t.Rung, t.TrackOpen, t.PRNumber, t.ShipsRuling, ships, t.Image, t.CarryPR, t.RoadmapItem,
		t.Usage.RaisedSessions, int64(t.Usage.RaisedTime/time.Second), t.CeilingEUR,
		t.Why, t.Summary, t.BriefUnchecked, t.ChatFiled, t.ToolImage, t.PlanRevision, MomentsJSON(t.Moments))
	if err != nil || t.RoadmapItem == 0 || refile == 0 {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE tasks SET roadmap_released = true
		WHERE repository = $1 AND roadmap_item = $2 AND id <> $3 AND `+refiledCard("$4"), t.Repository, t.RoadmapItem, t.ID, refile)
	return err
}

// refiledCard is the condition on a tasks row, with the refiled issue's
// number as placeholder n, that the row is a closed or failed card of
// that issue.
func refiledCard(n string) string {
	return `(status IN ('closed', 'failed') AND ` + n + ` > 0 AND COALESCE(issue_number, 0) = ` + n + `)`
}

// InsertTask, the PGStore method, runs the package's InsertTask on the
// pool: CreateTask, OpenReportTask, EnsureChatTask and CreatePlanCard
// pass their conflict clauses through it.
func (s *storeBase) InsertTask(ctx context.Context, t kernel.Task, onConflict string) error {
	return InsertTask(ctx, s.db, t, onConflict)
}

// RoadmapHolder names the card of repository that builds roadmap item —
// the check insertTask enforces — so the filing refuses before an issue
// is posted: the card's id, status and issue; false when no card holds it.
func (s *storeBase) RoadmapHolder(ctx context.Context, repository string, item int, refile int64) (kernel.Task, bool, error) {
	var holder kernel.Task
	err := s.db.QueryRowContext(ctx, `SELECT id, status, COALESCE(issue_number, 0) FROM tasks
		WHERE repository = $1 AND roadmap_item = $2 AND NOT roadmap_released AND NOT `+refiledCard("$3")+`
		ORDER BY created_at LIMIT 1`, repository, item, refile).Scan(&holder.ID, &holder.Status, &holder.IssueNumber)
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.Task{}, false, nil
	}
	if err != nil {
		return kernel.Task{}, false, err
	}
	return holder, true, nil
}

// OpenReportTask inserts report task t unless its parent has one of its
// source — the partial unique conflict clause — and answers the parent's
// report task of that source. openReport, the screening and prover
// sessions' opener, is its sole caller; a re-read that finds none errors.
// The clause names the index's predicate, kernel.ReportSources.
func (s *storeBase) OpenReportTask(ctx context.Context, t kernel.Task) (kernel.Task, error) {
	if err := s.InsertTask(ctx, t, `ON CONFLICT (parent_task, source) WHERE parent_task IS NOT NULL AND source IN ('screening', 'sizing', 'prover') DO NOTHING`); err != nil {
		return kernel.Task{}, err
	}
	got, ok, err := s.ReportOf(ctx, t.Parent, t.Source)
	if err == nil && !ok {
		err = fmt.Errorf("report task of %s (%s) not found after its insert", t.Parent, t.Source)
	}
	return got, err
}

// ReportOf is parent's report task of source: OpenReportTask re-reads
// its insert through it, and the store tests probe it. The partial
// unique index holds one report task per parent and source, so the read
// answers one row or none.
func (s *storeBase) ReportOf(ctx context.Context, parent, source string) (kernel.Task, bool, error) {
	return s.oneTask(ctx, `parent_task = $1 AND source = $2`, parent, source)
}

// PlanCards are the cards plan filed (source plan) that hold their key,
// ordered by id, so a retried card's replacement sits in its place. The
// plan's verdict, rounds and replan passes are its callers.
func (s *storeBase) PlanCards(ctx context.Context, plan string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE parent_task = $1 AND source = $2 AND plan_key IS NOT NULL ORDER BY id`, plan, kernel.SourcePlan)
}

// PlanDelivered says whether every card plan filed is delivered — done,
// merged or closed, or cut into a successor that is (PlanDelivered).
func (s *storeBase) PlanDelivered(ctx context.Context, plan string) (bool, kernel.Task, error) {
	return PlanDelivered(ctx, s, plan)
}

// HeldPlanCards are the repository's plan cards waiting on a human's
// approval, a successor that carries a plan card's key among them, the
// cards a landed companion pin can wake.
func (s *storeBase) HeldPlanCards(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 AND parent_task IS NOT NULL
		AND (source = $2 OR source = $3 AND plan_key IS NOT NULL) AND status = $4 AND gate = $5 ORDER BY id`,
		repository, kernel.SourcePlan, kernel.SourceSuccessor, "waiting-human", gateresults.GateApproval)
}

// SetPlanName records plan id's short name; the naming pass is its sole
// writer. The write stands as given: the read of the open plans' names,
// not the schema, carries the name's uniqueness.
func (s *storeBase) SetPlanName(ctx context.Context, id, name string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET plan_name = NULLIF($2, '') WHERE id = $1`, id, name)
	return OneRow(res, err, "task "+id)
}

func (s *storeBase) OpenPlans(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks
		WHERE repository = $1 AND track = 'plan'
			AND NOT EXISTS (SELECT 1 FROM events WHERE task_id = tasks.id AND kind = 'plan_closed')
		ORDER BY created_at, issue_number, id`, repository)
}

// OpenPlanNames are the names project's open plans hold (OpenPlans),
// every one but excludeID's, the plan the naming pass is naming: what a
// new name must not repeat.
func (s *storeBase) OpenPlanNames(ctx context.Context, projectID, excludeID string) ([]string, error) {
	plans, err := s.OpenPlans(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range plans {
		if p.ID != excludeID && p.PlanName != "" {
			out = append(out, p.PlanName)
		}
	}
	return out, nil
}

// SetTaskPlanRevision records the plan revision task id runs against: a
// card's at its start, where the guard pins it (roadmap 291), and a
// prover's at each round it proves (proveAgain).
func (s *storeBase) SetTaskPlanRevision(ctx context.Context, id string, revision int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET plan_revision = $2 WHERE id = $1 AND (plan_revision = 0 OR source = $3)`,
		id, revision, kernel.SourceProver)
	return err
}

// SetTaskImage records the image digest task id's sandbox ran on and
// the registries it reached, at each sandbox's start. setupNamespace is
// its sole caller; OneRow answers ErrNotFound when the task has no row.
func (s *storeBase) SetTaskImage(ctx context.Context, id, digest string, egress []string) error {
	b, err := json.Marshal(append([]string{}, egress...))
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET image_digest = $2, image_egress = $3::jsonb WHERE id = $1`, id, digest, b)
	return OneRow(res, err, "task "+id)
}

// UpdatePlanCardBrief replaces a not-yet-started card's stored brief
// (Objective, its why line, summary and unchecked mark), image and rung
// with card's, its card's of the plan's newest revision (roadmap
// 291); restartChildren is its sole caller. The UPDATE guards nothing: it
// stamps whatever row id names.
func (s *storeBase) UpdatePlanCardBrief(ctx context.Context, id string, card kernel.Task) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET objective = $2, image = $3, rung = $4, why = $5, summary = $6, brief_unchecked = $7 WHERE id = $1`,
		id, card.Objective, card.Image, card.Rung, card.Why, card.Summary, card.BriefUnchecked)
	return err
}

// defaultKind answers kind, "agent" for "": the task row's kind is
// never empty. insertTask is its sole caller, at the insert's kind value.
func defaultKind(kind string) string {
	if kind == "" {
		return "agent"
	}
	return kind
}

// scanTask scans one TaskColumns row into a Task: oneTask and the task
// lists scan through it here, the console's two reads in console_store.
// The row must carry TaskColumns' shape — COALESCE keeps the nullable
// ends empty strings, and fromJSON's columns must unmarshal.
func scanTask(scan func(dest ...any) error) (kernel.Task, error) {
	var t kernel.Task
	var caps, ships, egress, moments []byte
	var hold kernel.CardHold
	var holdAt *time.Time
	if err := scan(&t.ID, &t.Priority, &caps, &t.RiskClass, &t.BudgetEUR, &t.SpentEUR, &t.HeldEUR, &t.Status,
		&t.Objective, &t.Repository, &t.SHA, &t.ReproBase, &t.Kind, &t.IssueNumber, &t.Source, &t.PRNumber, &t.CarryPR,
		&t.Usage.AgentTime, &t.Usage.Attempts, &t.Usage.ExtraTime, &t.Usage.RetryTime, &t.Usage.ExtraAttempts, &t.Usage.PosterAttempts, &t.Usage.LastUncounted, &t.ReproCommand, &t.Usage.ProofLines, &t.Usage.RaisedSessions, &t.Usage.RaisedTime, &t.CeilingEUR,
		&t.CreatedAt, &t.FinishedAt, &t.Gate, &t.GateSince, &t.Author, &t.AuthorWriter, &t.AgentSummary, &t.Parent,
		&t.ModelAlias, &t.RevertedAt, &t.Track, &t.Process, &t.PlanKey, &t.PlanName, &t.Why, &t.Summary, &t.BriefUnchecked, &t.ChatFiled, &t.ToolImage, &t.Accent,
		&t.GitHubPR, &t.GitHubPRURL, &t.GitHubPRState, &t.AlertFingerprint, &t.AdmittedAt, &t.Rung, &t.TrackOpen, &t.PlanRevision, &t.ShipsRuling, &ships, &t.MergeCommit,
		&t.Image, &t.ImageDigest, &egress, &t.RoadmapItem, &t.QueueReason, &t.QueueSince, &t.ResumedAt, &t.ClosingFinal, &t.ClosingReason,
		&holdAt, &hold.By, &hold.Reason, &hold.Release, &moments, &t.AgentRepro.Command, &t.AgentRepro.InTest, &t.AgentRepro.NotReproduced); err != nil {
		return kernel.Task{}, err
	}
	if len(moments) > 0 {
		if err := json.Unmarshal(moments, &t.Moments); err != nil {
			return kernel.Task{}, fmt.Errorf("moments: %w", err)
		}
	}
	if holdAt != nil {
		hold.At = *holdAt
		t.Hold = &hold
	}
	var err error
	if t.RequiredCapabilities, err = fromJSON(caps); err != nil {
		return kernel.Task{}, fmt.Errorf("required_capabilities: %w", err)
	}
	if t.ImageEgress, err = fromJSON(egress); err != nil {
		return kernel.Task{}, fmt.Errorf("image_egress: %w", err)
	}
	if len(t.ImageEgress) == 0 {
		t.ImageEgress = nil // "[]" reads as a sandbox that reaches no registry, or none ran yet
	}
	if len(ships) > 0 {
		if err := json.Unmarshal(ships, &t.ShipsClauses); err != nil {
			return kernel.Task{}, fmt.Errorf("ships_clauses: %w", err)
		}
		if len(t.ShipsClauses) == 0 {
			t.ShipsClauses = nil // "[]" reads as the card states no clause
		}
	}
	return t, nil
}

// oneTask reads the first task WHERE where, its tail carrying any ORDER
// BY (the chain-poll's does) — every key point read in store.go (Task,
// TaskByIssue, …), the routine's, the roll's, a plan's and the
// chain-poll's. No row answers ok false; a key the table does not bind
// (a unique key) is what makes the one row the right one, and where it
// does not (TaskByIssue) the tail's order picks it.
func (s *storeBase) oneTask(ctx context.Context, where string, args ...any) (kernel.Task, bool, error) {
	t, err := scanTask(s.db.QueryRowContext(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE `+where, args...).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.Task{}, false, nil
	}
	if err != nil {
		return kernel.Task{}, false, err
	}
	return t, true, nil
}

// Task reads task id's row; no row answers ok false. The console (its
// board, chat, wake and actions), the gateway's tool surface, the merge
// and poster queues, the sweep and the handout read cards through it.
func (s *storeBase) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	return s.oneTask(ctx, `id = $1`, id)
}

// TaskStatuses reads many cards' statuses at once, keyed by id: a card
// with no row gets no entry. The console's chat facts read a board of
// cards in one round with it, and the board reads the statuses of the
// cards past Done's pages that hold a case.
func (s *storeBase) TaskStatuses(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, status FROM tasks WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	return out, rows.Err()
}

// ParentEnds reads, keyed by id, the end time of each card's parent
// that is in a final state: a card with no parent, or one whose parent
// still runs, gets no entry.
func (s *storeBase) ParentEnds(ctx context.Context, ids []string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, p.finished_at FROM tasks c JOIN tasks p ON p.id = c.parent_task
		WHERE c.id = ANY($1) AND p.status = ANY($2) AND p.finished_at IS NOT NULL`, ids, cases.FinalStatuses)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// TaskByIssue is repository's card on issue issueNumber; no row answers
// ok false. The intake's webhooks, the month cap's count and the
// console's chat byTaskID read it. (repository, issue_number) is unique
// among live cards only — insertTask's guard holds one at a time — so a
// re-filed issue can hold a final card beside the live one: the live
// card answers, and among final ones the newest.
func (s *storeBase) TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error) {
	return s.oneTask(ctx, `repository = $1 AND issue_number = $2
		ORDER BY status IN ('done', 'failed', 'closed'), created_at DESC, id DESC`, repository, issueNumber)
}

// IssueCardOrder orders the cards of one issue as TaskByIssue picks among
// them: a live card first, then the newest, then the greater id.
func IssueCardOrder(a, b kernel.Task) int {
	if fa, fb := kernel.Final(a.Status), kernel.Final(b.Status); fa != fb {
		if fa {
			return 1
		}
		return -1
	}
	return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(b.ID, a.ID))
}

// TasksByPR lists repository's cards on pull request number, newest
// first — several can link one pull request: unlike TaskByIssue no
// index binds (repository, pr_number) to one row. The template update's
// cardByPR and cardDue, and the intake's taskOfHead, read them.
func (s *storeBase) TasksByPR(ctx context.Context, repository string, pr int64) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 AND pr_number = $2 ORDER BY created_at DESC, id DESC`, repository, pr)
}

// TasksByRuling lists repository's cards that cite design ruling ruling
// in their card block, oldest first, whatever their status: the review
// gate (design.go) unions their stated clauses over the ruling's screen
// after; ships_ruling carries the ruling verbatim, empty for none.
func (s *storeBase) TasksByRuling(ctx context.Context, repository, ruling string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 AND ships_ruling = $2 ORDER BY created_at, id`, repository, ruling)
}

// TasksByParent is the tasks whose parent is task id, in any status.
func (s *storeBase) TasksByParent(ctx context.Context, id string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE parent_task = $1 ORDER BY created_at, id`, id)
}

// InsertIntakeEvent inserts e; a whole-column retry answers id 0, no
// row, no error. The intake's delivery dedup (delivery_id, comment_id)
// rides the ON CONFLICT DO NOTHING. The intake recorder's every event,
// the question, escalation and hand-over paths call it.
func (s *storeBase) InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error) {
	var asked []byte
	if e.Asked != nil {
		var err error
		if asked, err = json.Marshal(e.Asked); err != nil {
			return 0, err
		}
	}
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO intake_events (task_id, kind, author, body, delivery_id, comment_id, trusted, signalled, asked)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING RETURNING id`,
		e.TaskID, e.Kind, e.Author, e.Body, e.DeliveryID, e.CommentID, e.Trusted, e.Signalled, asked).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *storeBase) DeleteIntakeEvent(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM intake_events WHERE id = $1`, id)
	return err
}

func (s *storeBase) SetQuestionInfo(ctx context.Context, taskID string, commentID int64, info string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE events SET detail = jsonb_set(detail, '{info}', to_jsonb($3::text))
		WHERE id = (SELECT id FROM events WHERE task_id = $1 AND kind = $4 AND detail->>'comment' = $2 ORDER BY id DESC LIMIT 1)`,
		taskID, strconv.FormatInt(commentID, 10), info, kernel.EventQuestionAsked)
	return err
}

// AskInfoSQL rewrites the info ($2) of card $1's newest ask of kind $3
// from source $4, the moments it names ($5) joining the row's. An info
// that is the stored one writes nothing.
const AskInfoSQL = `UPDATE events SET detail = jsonb_set(detail, '{info}', to_jsonb($2::text)) ||
		CASE WHEN $5::jsonb IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('moments',
			(SELECT jsonb_agg(DISTINCT m) FROM jsonb_array_elements(COALESCE(detail->'moments', '[]'::jsonb) || $5::jsonb) m)) END
		WHERE id = (SELECT id FROM events WHERE task_id = $1 AND kind = $3 AND detail->>'source' = $4 ORDER BY id DESC LIMIT 1)
			AND detail->>'info' IS DISTINCT FROM $2::text`

// SetAskInfo rewrites the info of card taskID's newest ask from source:
// its own question_asked row, which the opened card reads, and
// not a proposal's row beside it.
func (s *storeBase) SetAskInfo(ctx context.Context, taskID, source, info string) error {
	_, err := s.db.ExecContext(ctx, AskInfoSQL, taskID, info, kernel.EventQuestionAsked, source, nil)
	return err
}

// AddAskLine adds line, a paragraph, to the info of card taskID's newest
// ask from source, once: an info that holds it already writes nothing.
func (s *storeBase) AddAskLine(ctx context.Context, taskID, source, line string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE events SET detail = jsonb_set(detail, '{info}', to_jsonb(COALESCE(detail->>'info', '') || E'\n\n' || $2::text))
		WHERE id = (SELECT id FROM events WHERE task_id = $1 AND kind = $3 AND detail->>'source' = $4 ORDER BY id DESC LIMIT 1)
			AND strpos(COALESCE(detail->>'info', ''), $2::text) = 0`, taskID, line, kernel.EventQuestionAsked, source)
	return err
}

// caseFaceSQL stores face keys $2 on the newest ask row of case $1
// ($3 the ask's kind), its pick dropped for the face's own.
const caseFaceSQL = `UPDATE events SET detail = (detail - 'preselected' - 'recommended_by' - 'recommendation' - 'unweighed') || $2::jsonb
		WHERE id = (SELECT e.id FROM events e JOIN cases c ON c.id = $1 AND e.task_id = c.task_id AND e.kind = $3
		    AND e.detail->>'case_id' = c.id::text ORDER BY e.id DESC LIMIT 1)`

func (s *storeBase) SetCaseFace(ctx context.Context, caseID int64, keys map[string]any) error {
	k, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, caseFaceSQL, caseID, k, kernel.EventQuestionAsked)
	return err
}

func (s *storeBase) SetQuestionProposal(ctx context.Context, taskID string, caseID int64, recommendation, by string, preselected map[string]any) error {
	pre, err := json.Marshal(preselected)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE events SET detail = detail || jsonb_build_object('recommendation', $2::text, 'recommended_by', $6::text, 'preselected', $3::jsonb)
		WHERE id = (SELECT id FROM events WHERE task_id = $1 AND kind = $4
			AND detail->>'case_id' = $5::text ORDER BY id DESC LIMIT 1)`,
		taskID, recommendation, pre, kernel.EventQuestionAsked, strconv.FormatInt(caseID, 10), by); err != nil {
		return err
	}
	return tx.Commit()
}

// ConfirmFactoryClose marks task's card-closed comment confirmed: the
// comment's issue number rides comment_id, so one UPDATE can touch no
// other row. The intake's HealFactoryClose and the escalation's
// factory-close answer call it; already-confirmed rows stay as they lie.
func (s *storeBase) ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE intake_events SET confirmed_at = now() WHERE task_id = $1 AND kind = $2 AND comment_id = $3 AND confirmed_at IS NULL`,
		taskID, cases.IntakeFactoryClosed, issue)
	return err
}

// UnconfirmedFactoryCloses lists up to limit unconfirmed card-closed
// rows, oldest first: one of an issue once unconfirmed for olderThan (on
// the store's clock), the wait for Forgejo's webhook of the close, and one
// of a card with no issue (comment_id 0), which no webhook confirms, at
// any age. HealFactoryCloses, the temporal heal pass that answers them, is
// its sole caller. No row of a freeze card is listed: its closes are its
// watcher's (UnconfirmedFreezeCloses), and its record off its issue
// (comment_id 0) is the card's earlier end, not the close of a card with
// no issue.
func (s *storeBase) UnconfirmedFactoryCloses(ctx context.Context, olderThan time.Duration, limit int) ([]kernel.IntakeEvent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+IntakeColumns+`
		 FROM intake_events WHERE kind = $1 AND confirmed_at IS NULL AND (comment_id = 0 OR created_at < now() - $2 * interval '1 second')
		   AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = intake_events.task_id AND t.source = $4)
		 ORDER BY id LIMIT $3`, cases.IntakeFactoryClosed, olderThan.Seconds(), limit, kernel.SourceFreezeCard)
	return ScanIntakeEvents(rows, err)
}

// ReleaseHandover deletes the card's hand-over claim, the failed filing's,
// so a retry can claim it again. Go (planning_deps.go) is its sole caller; a task with no claim deletes nothing and still succeeds.
func (s *storeBase) ReleaseHandover(ctx context.Context, taskID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM intake_events WHERE task_id = $1 AND kind = 'handover'`, taskID)
	return err
}

// TouchedByPerson reports whether anyone but factoryd and the named bots
// touched the card: an intake event of another author, or a question
// factoryd answered. reproBase, the alert intake's human-report gate
// (roadmap 194), is its sole caller.
func (s *storeBase) TouchedByPerson(ctx context.Context, taskID string, bots ...string) (bool, error) {
	var touched bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM intake_events WHERE task_id = $1 AND author <> ALL($2))
		     OR EXISTS (SELECT 1 FROM events WHERE task_id = $1 AND kind = $3)`,
		taskID, append([]string{kernel.FactoryDecider}, bots...), kernel.EventQuestionAnswered).Scan(&touched)
	return touched, err
}

// IntakeColumns are the intake_events columns the reads select, in scan
// order.
const IntakeColumns = `id, task_id, kind, author, body, created_at, delivery_id, comment_id, trusted, signalled, asked`

// IntakeEvents are task's intake rows in arrival order (id). The
// runner's session guide and reconcile, the intake's own resolvers, the
// roll, replan and chain-poll passes read them — the same stream that
// fed a session re-reads whole on a retry.
func (s *storeBase) IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+IntakeColumns+` FROM intake_events WHERE task_id = $1 ORDER BY id`, taskID)
	return ScanIntakeEvents(rows, err)
}

// UnaddressedChangeRequests are task's signalled change requests newer
// than its newest session — what arrived while no session ran. The
// runner's reconcile (RunState) is its sole caller; '-infinity' covers
// a card no session has run on yet.
func (s *storeBase) UnaddressedChangeRequests(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+IntakeColumns+`
		 FROM intake_events WHERE task_id = $1 AND signalled AND kind = ANY($2)
		 AND created_at > COALESCE((SELECT max(created_at) FROM sessions WHERE task_id = $1), '-infinity')
		 ORDER BY id`, taskID, changeRequestKinds)
	return ScanIntakeEvents(rows, err)
}

// ScanIntakeEvents scans the rows of an IntakeColumns read: the three
// intake-event reads here scan through it. The row must carry
// IntakeColumns' shape.
func ScanIntakeEvents(rows *sql.Rows, err error) ([]kernel.IntakeEvent, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kernel.IntakeEvent
	for rows.Next() {
		var e kernel.IntakeEvent
		var asked []byte
		if err := rows.Scan(&e.ID, &e.TaskID, &e.Kind, &e.Author, &e.Body, &e.CreatedAt, &e.DeliveryID, &e.CommentID, &e.Trusted, &e.Signalled, &asked); err != nil {
			return nil, err
		}
		if asked != nil {
			e.Asked = new(casekinds.AskFacts)
			if err := json.Unmarshal(asked, e.Asked); err != nil {
				return nil, fmt.Errorf("intake event %d: asked: %w", e.ID, err)
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetSignalled sets intake event id's signalled flag — true when the
// runner files the card's signal, false when it releases it — under a
// row lock, and answers whether the flag changed. signalEvent is its
// sole caller; an unknown id is an error, not ok false.
func (s *storeBase) SetSignalled(ctx context.Context, id int64, signalled bool) (bool, error) {
	var changed bool
	err := s.db.QueryRowContext(ctx,
		`WITH before AS (SELECT signalled FROM intake_events WHERE id = $1 FOR UPDATE)
		 UPDATE intake_events e SET signalled = $2 FROM before WHERE e.id = $1 RETURNING before.signalled <> $2`,
		id, signalled).Scan(&changed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("intake event %d: no such row", id)
	}
	return changed, err
}

// SetTaskPR links pull request number to task id. OpenPullRequest, when
// the poster opens the pull request, and RollCommit, when a hand-rolled
// commit names its own, call it; OneRow answers ErrNotFound for an
// unknown task.
func (s *storeBase) SetTaskPR(ctx context.Context, id string, number int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET pr_number = $2 WHERE id = $1`, id, number)
	return OneRow(res, err, "task "+id)
}

// SetTaskUsage overwrites task id's usage counters with the snapshot u,
// the workflow's own: the console's raises (RaisedSessions,
// RaisedTime) and the proof lines it leaves as they stand. RunSession's
// RecordUsage writes it. OneRow answers ErrNotFound for an unknown task.
func (s *storeBase) SetTaskUsage(ctx context.Context, id string, u kernel.TaskUsage) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET agent_time_ns = $2, attempts = $3, extra_time_ns = $4, extra_attempts = $5, poster_attempts = $6,
		last_uncounted = $7, retry_time_ns = $8 WHERE id = $1`,
		id, int64(u.AgentTime), u.Attempts, int64(u.ExtraTime), u.ExtraAttempts, u.PosterAttempts, u.LastUncounted, int64(u.RetryTime))
	return OneRow(res, err, "task "+id)
}

// ResetTaskUsage zeroes every usage counter of task id and the console's
// raised sessions and agent time: BecomePlan and a replan's reopen start
// the card over.
func (s *storeBase) ResetTaskUsage(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET agent_time_ns = 0, attempts = 0, extra_time_ns = 0, extra_attempts = 0, poster_attempts = 0,
		last_uncounted = false, retry_time_ns = 0, proof_lines = 0, raised_sessions = 0, raised_time_s = 0 WHERE id = $1`, id)
	return OneRow(res, err, "task "+id)
}

// SetTaskProofLines sets task id's proof lines (TaskUsage.ProofLines).
// OneRow answers ErrNotFound for an unknown task.
func (s *storeBase) SetTaskProofLines(ctx context.Context, id string, lines int) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET proof_lines = $2 WHERE id = $1`, id, lines)
	return OneRow(res, err, "task "+id)
}

// SwitchToPlan moves a still-startable direct card (not of a plan, nor
// the successor that carries a plan card's key, unmerged) to the plan
// track — capabilities set, pr_number cleared — and answers whether it
// moved. BecomePlan, at the to-plan gate, is its sole caller; a card the
// guard refuses stays direct, false, no error.
func (s *storeBase) SwitchToPlan(ctx context.Context, id string, capabilities []string) (bool, error) {
	caps, err := toJSON(capabilities)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET track = 'plan', required_capabilities = $2::jsonb, pr_number = 0
		WHERE id = $1 AND track = 'direct' AND source <> 'plan' AND plan_key IS NULL AND merge_commit = '' AND status IN ('queued', 'waiting-deps', 'running')`, id, caps)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetTaskSHA records the working tree head the session builds on.
// startRef, at a session's start, and RollCommit, when a hand-rolled
// commit names its own, call it; OneRow answers ErrNotFound for an
// unknown task.
func (s *storeBase) SetTaskSHA(ctx context.Context, id, sha string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET sha = $2 WHERE id = $1`, id, sha)
	return OneRow(res, err, "task "+id)
}

// CapRefusal is the card's newest cap refusal since since — a month,
// project or day cap, the day cap first of equals — with whether an
// allowed model call lies at or after it. RunSession's end and the
// report session's end read it; none in window answers nil.
func (s *storeBase) CapRefusal(ctx context.Context, taskID string, since time.Time) (*plans.CapRefusal, error) {
	var r plans.CapRefusal
	err := s.db.QueryRowContext(ctx,
		`SELECT decision, reason, ts,
		        EXISTS (SELECT 1 FROM audit WHERE task_id = $1 AND kind = $6 AND tool = '' AND decision = 'allowed' AND ts >= $5)
		 FROM audit WHERE task_id = $1 AND tool = '' AND decision IN ($2, $3, $4) AND ts >= $5
		 ORDER BY decision = $4, ts DESC, id DESC LIMIT 1`,
		taskID, policy.RefusedMonthCap, policy.RefusedProjectCap, policy.RefusedDayCap, since, gateway.AuditKindAgent).Scan(&r.Decision, &r.Reason, &r.At, &r.Allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// BudgetRefused reports whether the gateway refused a model call of the
// card for budget since since. RunSession, weighing a budget refusal
// against a session it may still reuse, is its sole caller.
func (s *storeBase) BudgetRefused(ctx context.Context, taskID string, since time.Time) (bool, error) {
	var refused bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM audit WHERE task_id = $1 AND kind = $2 AND tool = '' AND decision = $3 AND ts >= $4)`,
		taskID, gateway.AuditKindAgent, policy.RefusedBudget, since).Scan(&refused)
	return refused, err
}

// ProviderRefusal is the first model call's decision and reason since
// since, ok true, when no later call of the window was allowed: an outage,
// not a refusal. providerRefusal, at a session's end, is its sole caller.
func (s *storeBase) ProviderRefusal(ctx context.Context, taskID string, since time.Time) (decision, reason string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`WITH calls AS (SELECT id, ts, decision, reason FROM audit WHERE task_id = $1 AND kind = $2 AND tool = '' AND ts >= $3)
		 SELECT decision, reason FROM (SELECT decision, reason FROM calls ORDER BY ts, id LIMIT 1) first
		 WHERE decision IN ('error_upstream', 'refused_provider_limit') AND NOT EXISTS (SELECT 1 FROM calls WHERE decision = 'allowed')`,
		taskID, gateway.AuditKindAgent, since).Scan(&decision, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return decision, reason, err == nil, err
}

// ModelAnswered reports whether a model call of the card was allowed
// since since. SessionAnswered, telling a session that ran from a
// session that never reached the model, is its sole caller.
func (s *storeBase) ModelAnswered(ctx context.Context, taskID string, since time.Time) (bool, error) {
	var answered bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM audit WHERE task_id = $1 AND kind = $2 AND tool = '' AND decision = 'allowed' AND ts >= $3)`,
		taskID, gateway.AuditKindAgent, since).Scan(&answered)
	return answered, err
}

// ModelAnsweredSince is when the gateway first allowed a model call on
// alias, on any alias for "", after since, whichever card or purpose made
// it; zero for none.
func (s *storeBase) ModelAnsweredSince(ctx context.Context, alias string, since time.Time) (time.Time, error) {
	var at sql.NullTime
	err := s.db.QueryRowContext(ctx,
		`SELECT min(ts) FROM audit WHERE ($1 = '' OR model_alias = $1) AND tool = '' AND decision = 'allowed' AND ts > $2`,
		alias, since).Scan(&at)
	return at.Time, err
}

// CallWindow is what a task's audit rows in a window hold: the calls'
// costs and their count, whatever their kind, the agent's model calls
// the gateway allowed, and its decision on the first agent model call it
// refused, "" for none. A call its caller left is no refusal.
type CallWindow struct {
	EUR      float64
	Calls    int
	Answered int
	Refused  string
}

// SpendAndCallsBetween is the task's CallWindow over [from, to), in one
// scan; a row without a cost adds to the counts alone.
func (s *storeBase) SpendAndCallsBetween(ctx context.Context, taskID string, from, to time.Time) (CallWindow, error) {
	var w CallWindow
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(call_cost_eur), 0)::float8, count(*),
			count(*) FILTER (WHERE kind = $4 AND tool = '' AND decision = 'allowed'),
			COALESCE((array_agg(decision ORDER BY ts) FILTER (WHERE kind = $4 AND tool = '' AND decision NOT IN ('allowed', 'client_canceled')))[1], '')
		 FROM audit WHERE task_id = $1 AND ts >= $2 AND ts < $3`,
		taskID, from, to, gateway.AuditKindAgent).Scan(&w.EUR, &w.Calls, &w.Answered, &w.Refused)
	return w, err
}

// TaskCallTotals is the count of the task's model calls (audit rows with
// tool = ”) and the sums of their token columns, in one scan; the cost and
// state block reads them for the supervisor inputs.
func (s *storeBase) TaskCallTotals(ctx context.Context, taskID string) (TaskCallTotals, error) {
	var t TaskCallTotals
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*), COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(output_tokens), 0)
		 FROM audit WHERE task_id = $1 AND tool = ''`,
		taskID).Scan(&t.Calls, &t.PromptTokens, &t.CachedTokens, &t.OutputTokens)
	return t, err
}

// NewestCallAt is the time of the task's newest audit row, zero when it
// has none.
func (s *storeBase) NewestCallAt(ctx context.Context, taskID string) (time.Time, error) {
	var at sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT max(ts) FROM audit WHERE task_id = $1`, taskID).Scan(&at)
	return at.Time, err
}

// MonthSpend is the variable spend over the ledger in the UTC calendar month of at, standing
// lines left out, as the gateway's month headroom counts it: from the month's newest reset, which
// it reads too, beside the whole month's. The reason and time are the newest refused_month_cap of
// a model call since; freeze.MonthAlarm.Check and the question facts of a card stopped at the cap read
// it, for only a model call finds the cap spent: a reservation or a tool call may be refused while
// euros remain.
func (s *storeBase) MonthSpend(ctx context.Context, at time.Time) (MonthSpend, error) {
	var m MonthSpend
	var reason sql.NullString
	var refusedAt sql.NullTime
	r := policy.CapReset{Cap: policy.CapMonth}
	err := s.db.QueryRowContext(ctx,
		`SELECT to_char($2::timestamptz AT TIME ZONE 'UTC', 'YYYY-MM'),
		        `+policy.MonthSpentSQL("$2::timestamptz")+`::float8,
		        `+policy.MonthAllSQL("$2::timestamptz")+`::float8,
		        r.reason, r.ts,
		        COALESCE(n.id, 0), COALESCE(n.at, 'epoch'), COALESCE(n.login, ''), COALESCE(n.before_eur, 0)
		   FROM (SELECT 1) one
		   LEFT JOIN LATERAL (SELECT reason, ts FROM audit WHERE decision = $1 AND tool = ''
		                    AND ts >= `+policy.CapCountStartSQL(policy.CapMonth, "''", "$2::timestamptz")+`
		                    AND ts < (date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC') + interval '1 month') AT TIME ZONE 'UTC'
		                  ORDER BY ts DESC, id DESC LIMIT 1) r ON true
		   LEFT JOIN LATERAL (`+policy.NewestResetSQL(policy.CapMonth, "''", "$2::timestamptz")+`) n ON true`,
		policy.RefusedMonthCap, at).Scan(&m.Month, &m.EUR, &m.AllEUR, &reason, &refusedAt, &r.ID, &r.At, &r.Login, &r.BeforeEUR)
	if err != nil {
		return MonthSpend{}, err
	}
	m.Refusal, m.RefusedAt = reason.String, refusedAt.Time
	if r.ID != 0 {
		m.Reset = &r
	}
	return m, nil
}

// SetTaskModelAlias sets the model the gateway routes the card's model
// calls to. climb, the rung ladder's step, is its sole caller — each
// step writes the alias it moves to, and the fall back to the base.
func (s *storeBase) SetTaskModelAlias(ctx context.Context, id, alias string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET model_alias = $2 WHERE id = $1`, id, alias)
	return err
}

// SetAgentSummary sets the summary the session's end leaves on the
// card. RunSession's end, the report session's end and the roller's
// file write it; OneRow answers ErrNotFound for an unknown task.
func (s *storeBase) SetAgentSummary(ctx context.Context, id, summary string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET agent_summary = $2 WHERE id = $1`, id, summary)
	return OneRow(res, err, "task "+id)
}

func (s *storeBase) SetAgentRepro(ctx context.Context, id string, repro answers.ReproAnswer) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET agent_repro_command = $2, agent_repro_in_test = $3, agent_not_reproduced = $4 WHERE id = $1`,
		id, repro.Command, repro.InTest, repro.NotReproduced)
	return OneRow(res, err, "task "+id)
}

// SetBrief stores task id's why line, summary and unchecked mark. The
// console's card edit is its sole caller; OneRow answers ErrNotFound for
// an unknown task.
func (s *storeBase) SetBrief(ctx context.Context, id, why, summary string, unchecked bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET why = $2, summary = $3, brief_unchecked = $4 WHERE id = $1`, id, why, summary, unchecked)
	return OneRow(res, err, "task "+id)
}

// SetObjective replaces task id's objective, which the next session's
// brief reads. putOnToolCard (a tool-park card's objective) and the
// console's card edit call it; OneRow answers ErrNotFound.
func (s *storeBase) SetObjective(ctx context.Context, id, objective string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET objective = $2 WHERE id = $1`, id, objective)
	return OneRow(res, err, "task "+id)
}

// RaiseTaskBudget raises task id's budget_eur by eur in one transaction
// (roadmap 210: the console's Fund action) and answers the budget before
// and after the raise, the one statement both doing the raise and reading
// what the audit row carries.
func (s *storeBase) RaiseTaskBudget(ctx context.Context, id string, eur float64) (from, to float64, err error) {
	err = s.db.QueryRowContext(ctx,
		`UPDATE tasks SET budget_eur = budget_eur + $2 WHERE id = $1
		 RETURNING (budget_eur - $2::numeric)::float8, budget_eur::float8`,
		id, eur).Scan(&from, &to)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, kernel.ErrNotFound
	}
	return from, to, err
}

// CardCapError is a fund's refusal past the card's ceiling: Budget is what
// the card held when the raise met it.
type CardCapError struct{ Budget float64 }

// Error is CardCapError's message, the ceiling's refusal of a raise; the
// console's fund answer prints it whole.
func (e *CardCapError) Error() string {
	return fmt.Sprintf("the card holds %s EUR and the raise passes its cap", textutil.EUR(e.Budget))
}

// commitRows runs write in one transaction and publishes the rows it
// wrote once the transaction commits.
func (s *storeBase) commitRows(ctx context.Context, write func(tx *sql.Tx) ([]kernel.Event, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	rows, err := write(tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, e := range rows {
		s.Publish(e)
	}
	return nil
}

// FundCard raises task id's budget by eur and writes e, its card_funded
// row, in one transaction. The bound is the UPDATE's predicate, so
// parallel raises never pass it (CardCapError): the card's own ceiling,
// else ceiling, the caller's policy cap, 0 for none. No task:
// ErrNotFound.
func (s *storeBase) FundCard(ctx context.Context, id string, eur, ceiling float64, e kernel.Event) (from, to float64, err error) {
	err = s.commitRows(ctx, func(tx *sql.Tx) ([]kernel.Event, error) {
		var stored kernel.Event
		from, to, stored, err = s.fundCard(ctx, tx, id, eur, ceiling, e)
		return []kernel.Event{stored}, err
	})
	if err != nil {
		return 0, 0, err
	}
	return from, to, nil
}

// fundCard is FundCard inside tx, which the caller commits before it
// publishes stored. ceiling is the policy's, 0 for none: the card's own
// ceiling, once set, takes its place.
func (s *storeBase) fundCard(ctx context.Context, tx *sql.Tx, id string, eur, ceiling float64, e kernel.Event) (from, to float64, stored kernel.Event, err error) {
	// a NULL bound, no ceiling at all, holds no raise back
	err = tx.QueryRowContext(ctx,
		`UPDATE tasks SET budget_eur = budget_eur + $2 WHERE id = $1
		   AND (round(budget_eur * 100) + $4::bigint <= COALESCE(round(ceiling_eur * 100), NULLIF($3::bigint, 0))) IS NOT FALSE
		 RETURNING (budget_eur - $2::numeric)::float8, budget_eur::float8`,
		id, eur, kernel.Cents(ceiling), kernel.Cents(eur)).Scan(&from, &to)
	if errors.Is(err, sql.ErrNoRows) {
		var held float64
		if err := tx.QueryRowContext(ctx, `SELECT budget_eur::float8 FROM tasks WHERE id = $1`, id).Scan(&held); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, 0, kernel.Event{}, kernel.ErrNotFound
			}
			return 0, 0, kernel.Event{}, err
		}
		return 0, 0, kernel.Event{}, &CardCapError{Budget: held}
	}
	if err != nil {
		return 0, 0, kernel.Event{}, err
	}
	detail := map[string]any{}
	maps.Copy(detail, e.Detail)
	detail["from_eur"], detail["to_eur"], detail["amount_eur"] = from, to, eur
	e.Detail = detail
	if stored, _, err = s.InsertEventTx(ctx, tx, e); err != nil {
		return 0, 0, kernel.Event{}, err
	}
	return from, to, stored, nil
}

// extendCard raises task id's caps by d (its sessions, its agent time
// and its budget) and writes e, its card_extended row, inside tx, which
// the caller commits before it publishes stored. With runGrants the row
// records d's sessions and agent time, which the card's run grants
// itself, and the caps take neither. No task: ErrNotFound.
func (s *storeBase) extendCard(ctx context.Context, tx *sql.Tx, id string, d policy.Draw, runGrants bool, e kernel.Event) (from, to float64, stored kernel.Event, err error) {
	seconds := int64(d.AgentTime / time.Second)
	sessions, raised := d.Sessions, seconds
	if runGrants {
		sessions, raised = 0, 0
	}
	err = tx.QueryRowContext(ctx,
		`UPDATE tasks SET raised_sessions = raised_sessions + $2, raised_time_s = raised_time_s + $3,
			   budget_eur = budget_eur + $4
		 WHERE id = $1
		 RETURNING (budget_eur - $4::numeric)::float8, budget_eur::float8`,
		id, sessions, raised, d.EUR).Scan(&from, &to)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, kernel.Event{}, kernel.ErrNotFound
	}
	if err != nil {
		return 0, 0, kernel.Event{}, err
	}
	detail := map[string]any{}
	maps.Copy(detail, e.Detail)
	detail["sessions"], detail["agent_time_s"] = d.Sessions, seconds
	detail["amount_eur"], detail["from_eur"], detail["to_eur"] = d.EUR, from, to
	e.Detail = detail
	if stored, _, err = s.InsertEventTx(ctx, tx, e); err != nil {
		return 0, 0, kernel.Event{}, err
	}
	return from, to, stored, nil
}

// raiseCeiling raises task taskID's ceiling by eur inside tx, from its own
// ceiling, else from policyCeiling, so two raises side by side both
// count, and writes e as its card_funded row of 0 EUR naming the new
// ceiling. A raise of no whole cent above zero is refused. No task:
// ErrNotFound.
func (s *storeBase) raiseCeiling(ctx context.Context, tx *sql.Tx, taskID string, eur, policyCeiling float64, e kernel.Event) (stored kernel.Event, err error) {
	if math.IsNaN(eur) || math.IsInf(eur, 0) || kernel.Cents(eur) <= 0 {
		return kernel.Event{}, fmt.Errorf("a raise of the ceiling by %v EUR is no amount above zero: raise it by at least 0.01 EUR", eur)
	}
	var ceiling, budget float64
	err = tx.QueryRowContext(ctx, `UPDATE tasks SET ceiling_eur = COALESCE(ceiling_eur, $3) + $2 WHERE id = $1
		RETURNING ceiling_eur::float8, budget_eur::float8, repository, issue_number`,
		taskID, eur, policyCeiling).Scan(&ceiling, &budget, &e.Repository, &e.IssueNumber)
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.Event{}, kernel.ErrNotFound
	}
	if err != nil {
		return kernel.Event{}, err
	}
	detail := map[string]any{}
	maps.Copy(detail, e.Detail)
	detail["ceiling_eur"], detail["amount_eur"], detail["from_eur"], detail["to_eur"] = ceiling, 0.0, budget, budget
	e.TaskID, e.Kind, e.Detail = taskID, kernel.EventCardFunded, detail
	stored, _, err = s.InsertEventTx(ctx, tx, e)
	return stored, err
}

// DrawCard writes draw d for card taskID when no case ends with it, in
// one transaction (drawCase), and answers whether it wrote a row: a draw
// whose identity key a row holds already, a retry's after the commit,
// writes none.
func (s *storeBase) DrawCard(ctx context.Context, taskID string, d CaseDraw) (bool, error) {
	var wrote bool
	err := s.commitRows(ctx, func(tx *sql.Tx) ([]kernel.Event, error) {
		rows, err := s.drawCase(ctx, tx, taskID, d)
		wrote = len(rows) > 0
		return rows, err
	})
	return wrote && err == nil, err
}

// drawFits takes the project's pool lock for tx, so draws on one project
// are weighed one at a time, and refuses d of card taskID past its rung's
// bounds as cases.DrawWithin does: on rungs 0 and 1 d against what CardBound
// leaves past the card's rows of those rungs, on rungs 0 to 2 against what
// Pool leaves past the month's pool rows, a raise of the ceiling included,
// each part on its own: a part the human drew past its bound refuses only
// a draw that asks for some of it, and a draw of nothing fits. The human's draw takes the lock and is refused nothing. A
// draw whose identity key a row holds already, a retry's after its commit,
// writes no row and is refused nothing: its own row stands in the pool.
func (s *storeBase) drawFits(ctx context.Context, tx *sql.Tx, taskID string, d CaseDraw) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('pool:' || $1::text))`, d.Event.Repository); err != nil {
		return err
	}
	if d.Event.IdentityKey != "" {
		var stands bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE identity_key = $1)`, d.Event.IdentityKey).Scan(&stands); err != nil || stands {
			return err
		}
	}
	var cardLeft, poolLeft policy.Draw
	if d.Rung <= 1 {
		drawn, err := cardDrawn(ctx, tx, taskID)
		if err != nil {
			return err
		}
		cardLeft = d.CardBound.Minus(drawn)
	}
	if d.Rung <= 2 {
		drawn, err := poolDrawn(ctx, tx, d.Event.Repository, time.Now())
		if err != nil {
			return err
		}
		poolLeft = d.Pool.Minus(drawn)
	}
	if e := cases.NewDrawBound(d.Rung, d.amount(), d.Below, cardLeft, poolLeft); e != nil {
		return e
	}
	return nil
}

// drawn sums the draws of the event rows e where picks.
func drawn(ctx context.Context, q rowQuerier, where string, args ...any) (policy.Draw, error) {
	var d policy.Draw
	var seconds int64
	err := q.QueryRowContext(ctx,
		`SELECT COALESCE(sum((detail->>'sessions')::int), 0), COALESCE(sum((detail->>'agent_time_s')::bigint), 0),
		        COALESCE(sum((detail->>'amount_eur')::numeric), 0)::float8
		 FROM events e WHERE `+where, args...).Scan(&d.Sessions, &seconds, &d.EUR)
	d.AgentTime = time.Duration(seconds) * time.Second
	return d, err
}

// PoolDrawn is what repository's cards drew from the escalation pool in
// the UTC calendar month of month, on every rung below a human's, since a
// human's newest reset of the pool in that month.
func (s *storeBase) PoolDrawn(ctx context.Context, repository string, month time.Time) (policy.Draw, error) {
	return poolDrawn(ctx, s.db, repository, month)
}

func poolDrawn(ctx context.Context, q rowQuerier, repository string, month time.Time) (policy.Draw, error) {
	return drawn(ctx, q, policy.PoolCountedSQL("$1", "$2::timestamptz"), repository, month)
}

// CardDrawn is what task taskID drew from the pool in its life on rungs 0
// and 1, the draws its per-card bound counts. The rung is compared as
// text: a card_created row's rung is a model rung's name.
func (s *storeBase) CardDrawn(ctx context.Context, taskID string) (policy.Draw, error) {
	return cardDrawn(ctx, s.db, taskID)
}

func cardDrawn(ctx context.Context, q rowQuerier, taskID string) (policy.Draw, error) {
	return drawn(ctx, q, policy.PoolDrawsSQL+` AND e.task_id = $1 AND e.detail->>'rung' IN ('0', '1')`, taskID)
}

// SetTaskAccent sets task id's accent colour; "" removes it (NULL). The
// console's set-accent action is its sole caller; the value is one of
// Accents or nothing, checked before the write.
func (s *storeBase) SetTaskAccent(ctx context.Context, id, accent string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET accent = NULLIF($2, '') WHERE id = $1`, id, accent)
	return OneRow(res, err, "task "+id)
}

// CreateHumanCard stores human card t and its ask's question_asked row in
// one transaction: a failure leaves neither, and the caller's own retry (the
// activity's, the webhook's redelivery, the heal pass) files both. The card
// takes the status its source files in (HumanCardStatus). A card of t's id
// that is a queued agent card moves to the human lane (kind human, that
// status, its track, process and gate cleared); one that is not queued
// answers itself and false, with no ask written; a plan's card whose key
// already has its row answers that row and false, with no second ask.
// Otherwise it inserts t.
func (s *storeBase) CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error) {
	t.Kind, t.Status = "human", cases.HumanCardStatus(t.Source)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return kernel.Task{}, false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var have bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1)`, t.ID).Scan(&have); err != nil {
		return kernel.Task{}, false, err
	}
	var status []kernel.Event
	switch {
	case have:
		moved := false
		if status, moved, err = ChangeStatusOn(ctx, tx, `kind = 'human', status = $2, gate = '', gate_since = NULL, track = NULL, process = NULL,
			hold_at = NULL, hold_by = '', hold_reason = '', hold_release = NULL`,
			`id = $1 AND kind = 'agent' AND status = 'queued'`, t.ID, t.Status); err != nil {
			return kernel.Task{}, false, err
		}
		if !moved {
			got, _, err := s.oneTask(ctx, `id = $1`, t.ID)
			return got, false, err
		}
	case t.Source == kernel.SourcePlan:
		var held string
		err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE parent_task = $1 AND source = $2 AND plan_key = $3`, t.Parent, kernel.SourcePlan, t.PlanKey).Scan(&held)
		if err == nil {
			got, _, err := s.oneTask(ctx, `id = $1`, held)
			return got, false, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return kernel.Task{}, false, err
		}
		if err := InsertTask(ctx, tx, t, ""); err != nil {
			return kernel.Task{}, false, err
		}
	default:
		if err := InsertTask(ctx, tx, t, ""); err != nil {
			return kernel.Task{}, false, err
		}
	}
	row, inserted, err := s.InsertEventTx(ctx, tx, ask.Event(t))
	if err != nil {
		return kernel.Task{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return kernel.Task{}, false, err
	}
	if inserted {
		s.Publish(row)
	}
	s.RecordStatus(ctx, status)
	return t, true, nil
}

// DeliverySeen reports whether webhook delivery id was recorded. The
// intake's webhook entry is its sole caller: a seen delivery is not
// handled twice.
func (s *storeBase) DeliverySeen(ctx context.Context, id string) (bool, error) {
	var seen bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM webhook_deliveries WHERE id = $1)`, id).Scan(&seen)
	return seen, err
}

// RecordDelivery records webhook delivery id seen; ON CONFLICT DO
// NOTHING makes the re-handle a no-op. The intake's webhook entry, after
// a delivery passes, is its sole caller.
func (s *storeBase) RecordDelivery(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO webhook_deliveries (id) VALUES ($1) ON CONFLICT DO NOTHING`, id)
	return err
}

// PruneDeliveries drops delivery stamps older than age, keeping the
// delivery table a dedup window, not a log. HealPass, the temporal
// heal pass, is its sole caller.
func (s *storeBase) PruneDeliveries(ctx context.Context, age time.Duration) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM webhook_deliveries WHERE received_at < now() - make_interval(secs => $1)`, age.Seconds())
	return err
}

// CloudResources is the cloud resource registry on the same database:
// factoryd's mains hand it to the cloud commissioners, the retention
// pass and the resource tools.
func (s *storeBase) CloudResources() cloudres.PG { return cloudres.PG{DB: s.db} }

// Close releases the database connection pool. factoryd's mains defer
// it at boot, after OpenStore and a failed migration too.
func (s *storeBase) Close() error {
	return s.db.Close()
}

// Ping checks database connectivity for readiness probing: factoryd's
// health endpoint is its sole caller.
func (s *storeBase) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// TransitionSet and TransitionWhere are TransitionTask's update: $1 the
// task, $2 the status it moves to, $3 the statuses it may move from. A
// card that moves back from a final status (a reopen) is unfinished and
// unsettled again, and any move ends a wait to resume: the card is no
// resumed waiter, and its reason and time go with the wait. A card that
// ends takes its hold with it.
const (
	TransitionSet = `status = $2,
		 finished_at = CASE WHEN $2 IN ('done', 'failed', 'closed', 'merged') THEN now() ELSE NULL END,
		 hold_at = CASE WHEN $2 IN ('done', 'failed', 'closed') THEN NULL ELSE hold_at END,
		 hold_by = CASE WHEN $2 IN ('done', 'failed', 'closed') THEN '' ELSE hold_by END,
		 hold_reason = CASE WHEN $2 IN ('done', 'failed', 'closed') THEN '' ELSE hold_reason END,
		 hold_release = CASE WHEN $2 IN ('done', 'failed', 'closed') THEN NULL ELSE hold_release END,
		 settled_at = CASE WHEN $2 IN ('done', 'failed', 'closed') THEN settled_at ELSE NULL END,
		 gate = CASE WHEN $2 IN ('done', 'failed', 'closed') THEN '' ELSE gate END,
		 gate_since = CASE WHEN $2 IN ('done', 'failed', 'closed') THEN NULL ELSE gate_since END,
		 queue_reason = CASE WHEN resumed_at IS NOT NULL THEN '' ELSE queue_reason END,
		 queue_since = CASE WHEN resumed_at IS NOT NULL THEN NULL ELSE queue_since END,
		 resumed_at = NULL`
	TransitionWhere = `id = $1 AND status = ANY($3)`
)

// TransitionTask moves task id from one of from to to, and answers
// ErrNotFound — wrapped with the from list — when the card is not in
// from. The runner's SetState and every status change of the gates, the
// queues, the intake's ends and the heal passes call it. A card ends
// closed through EndClosed alone, which stores why.
func (s *storeBase) TransitionTask(ctx context.Context, id string, from []string, to string) error {
	if to == "closed" {
		return fmt.Errorf("task %s: a card ends closed through EndClosed, which stores why it closed", id)
	}
	changed, err := s.changeStatus(ctx, TransitionSet, TransitionWhere, id, to, from)
	if err == nil && !changed {
		err = fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("%w (not in %v, cannot move to %s)", err, from, to)
	}
	return nil
}

// EndClosed moves task id from one of from to closed, as TransitionTask
// moves it, and stores reason, why it closed, as its closing reason.
func (s *storeBase) EndClosed(ctx context.Context, id string, from []string, reason string) error {
	changed, err := s.changeStatus(ctx, TransitionSet+`, closing_reason = $4`, TransitionWhere, id, "closed", from, reason)
	if err == nil && !changed {
		err = fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("%w (not in %v, cannot move to closed)", err, from)
	}
	return nil
}

// CloseTask moves task id from one of from to closing, as TransitionTask
// does, and stores final and reason with the move.
func (s *storeBase) CloseTask(ctx context.Context, id string, from []string, final, reason string) error {
	changed, err := s.changeStatus(ctx, TransitionSet+`, closing_final = $4, closing_reason = $5`, TransitionWhere, id, "closing", from, final, reason)
	if err == nil && !changed {
		err = fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("%w (not in %v, cannot move to closing)", err, from)
	}
	return nil
}

// SetGate sets a live card's gate (the review, the audit, …) and the
// since it entered it; a final card keeps its last gate — the WHERE
// refuses done, failed and closed. SetState, the merge queue, the gate
// watchers and the gates' approval paths call it.
func (s *storeBase) SetGate(ctx context.Context, id, gate string, since time.Time) error {
	_, err := s.changeStatus(ctx, `gate = $2, gate_since = $3`,
		`id = $1 AND status NOT IN ('done', 'failed', 'closed')`, id, gate, since)
	return err
}

// MarkStarted moves a startable card — queued, held, in review,
// waiting-human and the like — to running. A card back from a wait takes
// its slot again by its status, over the bound, and keeps its first
// admission. SetState, on a move to running or a queued card's move to
// in review, and AdmitResume's grant are its callers; a card outside the
// startable set answers ErrNotFound.
func (s *storeBase) MarkStarted(ctx context.Context, id string) error {
	changed, err := s.changeStatus(ctx, `status = 'running', resumed_at = NULL, queue_reason = '', queue_since = NULL`,
		`id = $1 AND status IN ('queued', 'waiting-deps', 'running', 'in-review', 'waiting-human', 'waiting-poster', 'waiting-image')`, id)
	if err == nil && !changed {
		err = fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	return err
}

// SetAdmitted stamps the card admitted at now, once — a card already
// stamped keeps its first stamp — and clears its queue reason in the same
// write, so no refusal lands between the two. A card a hold took since
// admit read it is stamped not: errHeld. admit, the bound's admission
// pass, is its sole caller.
func (s *storeBase) SetAdmitted(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET admitted_at = now(), queue_reason = '', queue_since = NULL WHERE id = $1 AND admitted_at IS NULL AND hold_at IS NULL`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	var held bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1 AND admitted_at IS NULL AND hold_at IS NOT NULL)`, id).Scan(&held); err != nil || !held {
		return err
	}
	return errHeld
}

// SetCardHold puts hold h on card id: a bound agent card queued and never
// admitted, queued after a run, or running, none of them a plan's own
// planning run, or in waiting-deps on a dependency that has not ended. A
// hold it holds already is replaced.
// False: the card is in no such state.
func (s *storeBase) SetCardHold(ctx context.Context, id string, h kernel.CardHold) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET hold_at = $2, hold_by = $3, hold_reason = $4, hold_release = NULLIF($5, '')
		WHERE id = $1 AND `+boundCards+` AND (status = 'queued' AND admitted_at IS NULL AND resumed_at IS NULL
		OR status = 'queued' AND resumed_at IS NOT NULL AND track <> 'plan'
		OR status = 'running' AND track <> 'plan'
		OR status = 'waiting-deps' AND EXISTS (SELECT 1 FROM task_deps d JOIN tasks x ON x.id = d.depends_on
			WHERE d.task_id = $1 AND x.status NOT IN ('done', 'failed', 'closed')))`, id, h.At, h.By, h.Reason, h.Release) // #nosec G202 -- boundCards is built from constants
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// EndCardHold ends card id's hold while it holds the card (Held): any
// hold for release "", else only one whose release card is release.
// False: no such hold holds it.
func (s *storeBase) EndCardHold(ctx context.Context, id, release string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET hold_at = NULL, hold_by = '', hold_reason = '', hold_release = NULL
		WHERE id = $1 AND hold_at IS NOT NULL AND status <> ALL($3) AND ($2 = '' OR hold_release = $2)`, id, release, cases.FinalStatuses)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *storeBase) HeldOn(ctx context.Context, release string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE hold_release = $1 AND hold_at IS NOT NULL AND status <> ALL($2) ORDER BY id`, release, cases.FinalStatuses)
}

// SetResumeWait is the store's: a parked card, or one already waiting to
// resume, or a running one a hold stops or whose next session pod waits for
// a node (reason a NodeWaitReason line), goes queued with its reason, its first wait's time kept. A queued
// card that never resumed (admitted, its workflow not yet running) takes
// none.
func (s *storeBase) SetResumeWait(ctx context.Context, id, reason string, now time.Time) (bool, error) {
	return s.changeStatus(ctx, `status = 'queued', resumed_at = COALESCE(resumed_at, $3::timestamptz), queue_reason = $2, queue_since = COALESCE(resumed_at, $3::timestamptz)`,
		`id = $1 AND (status IN ('waiting-deps', 'in-review', 'waiting-human', 'waiting-poster', 'waiting-image') OR status = 'queued' AND resumed_at IS NOT NULL OR status = 'running' AND (hold_at IS NOT NULL OR starts_with($2, $4)))`, id, reason, now, sessionfacts.NodeWaitReason)
}

// ResumeWaiters lists repository's bound cards waiting queued to resume,
// the oldest resumption first; repository "" lists every project's.
func (s *storeBase) ResumeWaiters(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+`
		FROM tasks WHERE ($1 = '' OR repository = $1) AND `+boundCards+` AND status = 'queued' AND resumed_at IS NOT NULL
		ORDER BY resumed_at, id`, repository) // #nosec G202 -- boundCards is built from constants
}

// SetQueueReason writes reason on card id, with now as queue_since when
// the reason is of a new kind: the count's at new numbers keeps the time
// of its first refusal with a reason of that kind, the count's at any
// numbers. A refusal that repeats the stored reason writes nothing, so
// the minute's admissions keep the first time. An admitted card takes
// none: a refusal read before another admission took the card must not
// mark it, since nothing clears it after.
func (s *storeBase) SetQueueReason(ctx context.Context, id, reason string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET queue_reason = $2, queue_since = CASE
		WHEN starts_with(queue_reason, $4) AND starts_with($2, $4) THEN queue_since ELSE $3::timestamptz END
		WHERE id = $1 AND queue_reason <> $2 AND admitted_at IS NULL`, id, reason, now, kernel.WorkBoundReason)
	return err
}

// PassedOver is the issue of the first slot card of card t's project
// admitted after since, when its wait for a slot began, that the queue
// puts after t: one filed later, or any when t is a resumed card, which
// the queue serves first; 0 for none.
func (s *storeBase) PassedOver(ctx context.Context, t kernel.Task, since time.Time) (int64, error) {
	var issue int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT issue_number FROM tasks WHERE repository = $1 AND id <> $2 AND `+slotCards+` AND admitted_at > $3
		AND ($4 OR (created_at, issue_number, id) > ($5, $6, $2)) ORDER BY admitted_at LIMIT 1), 0)`,
		t.Repository, t.ID, since, t.ResumedAt != nil, t.CreatedAt, t.IssueNumber).Scan(&issue) // #nosec G202 -- slotCards is built from constants
	return issue, err
}

// CountAdmitted counts repository's bound cards (repository "": every
// project's) that hold a work slot:
// running or closing, in review in any gate but the approval's, or
// queued with an admission stamp (holdsSlot is the same rule for one
// card). A card waiting on a dependency or on a human's approval holds
// none. admit, the bound's entry, is its sole caller; unbound cards (a
// roll, a factory pull request) never count.
func (s *storeBase) CountAdmitted(ctx context.Context, repository string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE ($1 = '' OR repository = $1) AND `+holdsSlotSQL, repository, gateresults.GateApproval).Scan(&n) // #nosec G202 -- holdsSlotSQL is built from constants
	return n, err
}

func (s *storeBase) SlotHolders(ctx context.Context) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE ($1 = '' OR repository = $1) AND `+holdsSlotSQL+` ORDER BY created_at, id`, "", gateresults.GateApproval) // #nosec G202 -- the columns and holdsSlotSQL are built from constants
}

// holdsSlotSQL is HoldsSlot as a condition, with the approval gate as $2.
var holdsSlotSQL = slotCards + `
	AND (status IN ('running', 'closing')
		OR (status = 'in-review' AND gate <> $2)
		OR (status = 'queued' AND admitted_at IS NOT NULL AND resumed_at IS NULL))`

// ListQueuedByRepository lists repository's bound queued cards in filing
// order, the oldest first: created_at, then issue number (Forgejo stamps
// whole seconds, the number keeps a same-second burst's order), then id.
// A card with no issue, half filed by a plan (its row first, its issue
// last), waits for its issue: it holds no slot. pullQueued, the bound's
// admission pass, is its sole caller.
func (s *storeBase) ListQueuedByRepository(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+`
		FROM tasks WHERE repository = $1 AND `+boundCards+` AND status = 'queued' AND issue_number > 0 AND resumed_at IS NULL
		ORDER BY created_at, issue_number, id`, repository) // #nosec G202 -- boundCards is built from constants
}

// changeStatus updates the one task $1 names, SET set WHERE where, and records the
// task_status event — status and gate after it, by factoryd — so the console's stream
// carries it; no row matched answers false. TransitionTask, MarkStarted, SetGate and
// the heal's lane moves call it; a no-change update records nothing, a failed record never fails it.
func (s *storeBase) changeStatus(ctx context.Context, set, where string, args ...any) (bool, error) {
	events, changed, err := ChangeStatusOn(ctx, s.db, set, where, args...)
	s.RecordStatus(ctx, events)
	return changed, err
}

// ChangeStatusOn is changeStatus's update on q, a transaction or the
// pool; intake_alerts.go's escalation close runs it in one. It answers the
// events to record, the status move unless the update changed neither
// status nor gate, and the end of a hold the move took with it, to a
// final status or to the human lane; and whether where matched a row.
func ChangeStatusOn(ctx context.Context, q rowQuerier, set, where string, args ...any) ([]kernel.Event, bool, error) {
	e := kernel.Event{Kind: kernel.EventTaskStatus, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd}
	var status, gate, wasStatus, wasGate, wasHold string
	var holdEnded bool
	err := q.QueryRowContext(ctx, `UPDATE tasks SET `+set+`
		FROM (SELECT status AS was_status, gate AS was_gate, hold_at IS NOT NULL AS was_held, hold_reason AS was_hold FROM tasks WHERE id = $1 FOR UPDATE) was
		WHERE `+where+` RETURNING id, repository, issue_number, status, gate, was_status, was_gate, was_held AND hold_at IS NULL, was_hold`, args...).
		Scan(&e.TaskID, &e.Repository, &e.IssueNumber, &status, &gate, &wasStatus, &wasGate, &holdEnded, &wasHold)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out []kernel.Event
	if status != wasStatus || gate != wasGate {
		e.Detail = map[string]any{"status": status, "gate": gate}
		out = append(out, e)
	}
	if holdEnded {
		out = append(out, kernel.Event{Kind: kernel.EventCardHoldEnded, TaskID: e.TaskID, Repository: e.Repository, IssueNumber: e.IssueNumber,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"reason": wasHold, "card_status": status}})
	}
	return out, true, nil
}

// RecordStatus writes ChangeStatusOn's events through Record. A failed
// write is logged, never returned: the status change stands.
func (s *storeBase) RecordStatus(ctx context.Context, events []kernel.Event) {
	for _, e := range events {
		if _, err := s.Record(ctx, e); err != nil {
			log.Printf("task %s: event %s: %v", e.TaskID, e.Kind, err)
		}
	}
}

// ListTasksByStatus lists every card in status, highest priority first,
// then id: the heal pass's sweeps and stale scans, the schema sync's
// close pass, the merge queue's review and the answer path's
// waiting-human scan read it.
func (s *storeBase) ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE status = $1 ORDER BY priority DESC, id`, status)
}

// QueryTasks runs query — which selects TaskColumns — and scans its rows:
// every task-list read here and in the other store files (revert,
// release, project, mirror, chainpoll, toolpark) goes through it. No
// rows answer nil, not an empty slice.
func (s *storeBase) QueryTasks(ctx context.Context, query string, args ...any) ([]kernel.Task, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []kernel.Task
	for rows.Next() {
		t, err := scanTask(rows.Scan)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// RecentlyFinishedTasks lists tasks that finished within the last
// within, on the store's clock, with no open model hold — a call still
// streaming books its own cost — oldest finish first. Completion's
// settle pass is its sole caller.
func (s *storeBase) RecentlyFinishedTasks(ctx context.Context, within time.Duration) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM tasks WHERE status IN ('done', 'failed', 'closed') AND finished_at > now() - make_interval(secs => $1)
		 AND NOT EXISTS (SELECT 1 FROM holds WHERE holds.task_id = tasks.id AND holds.kind = $2)
		 ORDER BY finished_at`, within.Seconds(), policy.KindModel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// settleEpsilon is the smallest raise settlement books.
const settleEpsilon = 1e-9

// SettleSpend raises the task's booked model spend to at least reported: under a row
// lock the raise over its model and settlement rows — never against spent_eur, which
// carries tool rows — is booked as a litellm settlement row and spent_eur follows the
// ledger. Completion's settle pass is its sole caller; below a nano-euro, nothing.
func (s *storeBase) SettleSpend(ctx context.Context, id string, reported float64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, id).Scan(new(int))
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	if err != nil {
		return false, err
	}
	var booked float64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(sum(eur), 0)::float8 FROM ledger WHERE task_id = $1 AND kind IN ($2, $3)`,
		id, policy.KindModel, policy.KindSettlement).Scan(&booked); err != nil {
		return false, err
	}
	// below a nano-euro the two sums differ by float noise only
	if reported-booked < settleEpsilon {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur) VALUES ($1, $2, 'litellm', $3)`,
		id, policy.KindSettlement, reported-booked); err != nil {
		return false, err
	}
	if err := spendFromLedger(ctx, tx, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// UnsettledTasks lists tasks that finished at least olderThan ago, on
// the store's clock, still without a final settlement and no open model
// hold, oldest finish first. Completion's settle pass is its sole caller.
func (s *storeBase) UnsettledTasks(ctx context.Context, olderThan time.Duration) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM tasks WHERE status IN ('done', 'failed', 'closed') AND settled_at IS NULL
		 AND finished_at <= now() - make_interval(secs => $1)
		 AND NOT EXISTS (SELECT 1 FROM holds WHERE holds.task_id = tasks.id AND holds.kind = $2)
		 ORDER BY finished_at`, olderThan.Seconds(), policy.KindModel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SettleSpendFinal sets the task's booked model spend to reported, down
// as well as up: under a row lock only an unsettled task
// gets, the delta both ways is booked on the task's own finish day and
// the task marked settled. Completion's settle pass is its sole caller.
func (s *storeBase) SettleSpendFinal(ctx context.Context, id string, reported float64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	var finished time.Time
	err = tx.QueryRowContext(ctx, `SELECT finished_at FROM tasks WHERE id = $1 AND settled_at IS NULL FOR UPDATE`, id).Scan(&finished)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	if err != nil {
		return false, err
	}
	var booked float64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(sum(eur), 0)::float8 FROM ledger WHERE task_id = $1 AND kind IN ($2, $3)`,
		id, policy.KindModel, policy.KindSettlement).Scan(&booked); err != nil {
		return false, err
	}
	delta := reported - booked
	changed := delta >= settleEpsilon || delta <= -settleEpsilon
	if changed {
		// on the task's own UTC day, so the day cap of that day is what was charged
		if _, err := tx.ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ($1, $2::date, $3, 'litellm-final', $4)`,
			id, finished.UTC(), policy.KindSettlement, delta); err != nil {
			return false, err
		}
		if err := spendFromLedger(ctx, tx, id); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET settled_at = now() WHERE id = $1`, id); err != nil {
		return false, err
	}
	return changed, tx.Commit()
}

// spendFromLedger sets the task's spent_eur to the sum of its ledger
// rows: the two settles write it beside every booking. On a task whose
// spend predates the ledger, spent_eur holds spend with no row, and a
// settlement delta added to it would count it twice.
func spendFromLedger(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET spent_eur = (SELECT COALESCE(sum(eur), 0) FROM ledger WHERE task_id = $1) WHERE id = $1`, id)
	return err
}

// OneRow turns an UPDATE's result into ErrNotFound when no row changed:
// the single-row writers here and in the other store files call it.
// A statement that matched no row is the only failure it adds.
func OneRow(res sql.Result, err error, what string) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%s: %w", what, kernel.ErrNotFound)
	}
	return nil
}

// InsertSession inserts session s, makes its model the task's ModelAlias
// and clears the task's file_repro filing, in one statement: a filing
// belongs to the session that made it. NewSessionRecorder, at a session's
// start, is its sole caller; a session factoryd adopts after a restart
// inserts no row and keeps its filing. A fresh session's restart state is
// "{}", never NULL (the column refuses it).
func (s *storeBase) InsertSession(ctx context.Context, sess kernel.Session) error {
	findings, err := toJSON(sess.Findings)
	if err != nil {
		return err
	}
	restart, err := toJSON(sess.RestartState)
	if err != nil {
		return err
	}
	if restart == nil {
		restart = []byte("{}") // NOT NULL column; a fresh session has no restart state
	}
	var created any
	if sess.CreatedAt.IsZero() {
		created = nil
	} else {
		created = sess.CreatedAt
	}
	_, err = s.db.ExecContext(ctx,
		`WITH s AS (INSERT INTO sessions (id, task_id, parent_session_id, findings, restart_state, created_at, model)
		            VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, COALESCE($6, now()), $7))
		 UPDATE tasks SET model_alias = $7, agent_repro_command = '', agent_repro_in_test = false, agent_not_reproduced = '' WHERE id = $2`,
		sess.ID, sess.TaskID, sess.ParentSessionID, findings, restart, created, sess.Model)
	return err
}

const sessionColumns = `id, task_id, parent_session_id, findings, restart_state, created_at`

// scanSession scans one sessionColumns row into a Session: the Session
// and RecentSessions reads call it. Empty findings answer none; the
// restart state passes through as it lies, {} or a blob.
func scanSession(row interface{ Scan(...any) error }) (kernel.Session, error) {
	var sess kernel.Session
	var findings, restart []byte
	if err := row.Scan(&sess.ID, &sess.TaskID, &sess.ParentSessionID, &findings, &restart, &sess.CreatedAt); err != nil {
		return kernel.Session{}, err
	}
	var err error
	if sess.Findings, err = fromJSON(findings); err != nil {
		return kernel.Session{}, fmt.Errorf("findings: %w", err)
	}
	sess.RestartState = restart
	return sess, nil
}

// Session reads session id of a task, ok false when there is none. The
// gateway's cloud commissioning tool is its sole caller: it names the
// session on the reservation row.
func (s *storeBase) Session(ctx context.Context, id string) (kernel.Session, bool, error) {
	sess, err := scanSession(s.db.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM sessions WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.Session{}, false, nil
	}
	if err != nil {
		return kernel.Session{}, false, err
	}
	return sess, true, nil
}

// RecentSessions are task taskID's newest n sessions created strictly
// before before, newest first. The runner's lastToolRefusal and a
// replan's oldCardText read them.
func (s *storeBase) RecentSessions(ctx context.Context, taskID string, before time.Time, n int) ([]kernel.Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sessionColumns+` FROM sessions WHERE task_id = $1 AND created_at < $2 ORDER BY created_at DESC LIMIT $3`,
		taskID, before, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kernel.Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// UpdateSession overwrites session id's findings and restart state with
// the recorder's snapshot. SessionRecorder's Snapshot is its sole
// caller; OneRow answers ErrNotFound when the session has no row.
func (s *storeBase) UpdateSession(ctx context.Context, id string, findings []string, restartState []byte) error {
	fb, err := toJSON(findings)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET findings = $2::jsonb, restart_state = $3::jsonb WHERE id = $1`,
		id, fb, restartState)
	return OneRow(res, err, "session "+id)
}

// SetTaskRisk records the risk class GatePolicy gave the task's pull
// request; GatePolicy itself is the sole caller. OneRow answers
// ErrNotFound when the task has no row.
func (s *storeBase) SetTaskRisk(ctx context.Context, id, class string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET risk_class = $2 WHERE id = $1`, id, class)
	return OneRow(res, err, "task "+id)
}

// SetTaskMergeCommit records the commit the merge made on the base; the first write
// stands (WHERE merge_commit is empty), so a repeat — the merge queue, the merge
// webhook and cardMerged may pass a merged card twice — changes nothing and reports
// no error. A zero-row update with no task earns a log line, not silence.
func (s *storeBase) SetTaskMergeCommit(ctx context.Context, id, commit string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET merge_commit = $2 WHERE id = $1 AND merge_commit = ''`, id, commit)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var exists bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id = $1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			log.Printf("task %s: merge commit %s dropped, no such task", id, commit)
		}
	}
	return nil
}

// supersededNote is the decision note of a request a newer one of its
// kind replaced.
const supersededNote = "superseded by a newer request"

// OpenApproval records approval request a and answers its id, in one
// transaction that first denies the task's pending request of a merge or
// plan kind as superseded (a retry, a new head, a new revision), and
// resolves a superseded merge request's case.
// RequestApproval, RequestPlan and the verdict's gap question call it.
func (s *storeBase) OpenApproval(ctx context.Context, a kernel.ApprovalRequest) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	if a.Kind == kernel.ApprovalMerge || a.Kind == kernel.ApprovalPlan {
		if _, err := tx.ExecContext(ctx,
			`UPDATE approval_requests SET status = 'denied', decided_by = $2, decided_at = now(), decision_note = $4
			 WHERE task_id = $1 AND kind = $3 AND status = 'pending'`, a.TaskID, kernel.FactoryDecider, a.Kind, supersededNote); err != nil {
			return 0, err
		}
	}
	if a.Kind == kernel.ApprovalMerge {
		if err := endRequestCase(ctx, tx, a.TaskID, kernel.ApprovalMerge, "denied", kernel.FactoryDecider, supersededNote); err != nil {
			return 0, err
		}
	}
	spec := a.Spec
	if spec == nil {
		spec = json.RawMessage(`{}`)
	}
	var id int64
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO approval_requests (kind, task_id, project, pr_number, spec, reason, monthly_eur)
		 VALUES ($1, $2, $3, NULLIF($4, 0), $5::jsonb, $6, $7) RETURNING id`,
		a.Kind, a.TaskID, a.Project, a.PRNumber, []byte(spec), a.Reason, a.MonthlyEUR).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// ResolveApprovals decides the task's pending requests of kind ("" =
// every kind) — status, by whom, why — and ends the case of a merge or a
// plan's criteria request it decided; with none decided it ends no case. The gates' merges and refusals, the plan's
// denials, a switch to plan and the verdict's criteria grants call it;
// nothing pending is a no-op, no error.
func (s *storeBase) ResolveApprovals(ctx context.Context, taskID, kind, status, by, note string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var merges, criteria int
	if err := tx.QueryRowContext(ctx,
		`WITH decided AS (
		     UPDATE approval_requests SET status = $3, decided_by = $4, decided_at = now(), decision_note = $5
		     WHERE task_id = $1 AND ($2 = '' OR kind = $2) AND status = 'pending' RETURNING kind
		 )
		 SELECT count(*) FILTER (WHERE kind = $6), count(*) FILTER (WHERE kind = ANY($7::text[])) FROM decided`,
		taskID, kind, status, by, note, kernel.ApprovalMerge, criteriaKinds).Scan(&merges, &criteria); err != nil {
		return err
	}
	if merges > 0 {
		if err := endRequestCase(ctx, tx, taskID, kernel.ApprovalMerge, status, by, note); err != nil {
			return err
		}
	}
	if criteria > 0 {
		if err := endRequestCase(ctx, tx, taskID, kernel.ApprovalCriteria, status, by, note); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UndecideApproval puts request id back to pending, undecided, and puts
// the merge case its decision ended back at the human with reason. The
// gates' decide-and-signal path is its sole caller, undoing its decision
// when the signal fails; it decides no guard — any row goes back.
func (s *storeBase) UndecideApproval(ctx context.Context, id int64, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	if _, err := tx.ExecContext(ctx, `UPDATE approval_requests SET status = 'pending', decided_by = '', decided_at = NULL, decision_note = ''
		WHERE id = $1`, id); err != nil {
		return err
	}
	if err := reopenMergeCase(ctx, tx, id, reason); err != nil {
		return err
	}
	return tx.Commit()
}

// ReopenApproval puts the task's newest request of kind, pending or
// approved, back to pending with note — why the approval has not taken
// effect (a refused or failed merge) — and a merge request's case with
// it; a denied one stays denied. The gates' merge refusal note is its
// sole caller.
func (s *storeBase) ReopenApproval(ctx context.Context, taskID, kind, note string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var id int64
	err = tx.QueryRowContext(ctx, `UPDATE approval_requests SET status = 'pending', decided_by = '', decided_at = NULL, decision_note = $3
		WHERE id = (SELECT max(id) FROM approval_requests WHERE task_id = $1 AND kind = $2) AND status <> 'denied' RETURNING id`,
		taskID, kind, note).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := openRequestCase(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DecideApproval decides one pending approval request of kind, and a
// merge request's case with it: a human's approve or deny in the
// console, or the gates' decide-and-signal pass. ErrNotFound when no
// such request is pending; a criteria request's denial by anyone but a
// person is ErrNotPerson.
func (s *storeBase) DecideApproval(ctx context.Context, id int64, kind, status, by, note string) error {
	if status == "denied" && slices.Contains(criteriaKinds, kind) && !gateresults.IsPerson(by) {
		return ErrNotPerson
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var taskID string
	err = tx.QueryRowContext(ctx,
		`UPDATE approval_requests SET status = $3, decided_by = $4, decided_at = now(), decision_note = $5
		 WHERE id = $1 AND kind = $2 AND status = 'pending' RETURNING task_id`, id, kind, status, by, note).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("pending %s approval request %d: %w", kind, id, kernel.ErrNotFound)
	}
	if err != nil {
		return err
	}
	if !CaseLeftToAct(ctx) {
		if err := endRequestCase(ctx, tx, taskID, kind, status, by, note); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ApprovalRequests lists the requests in status, oldest first (by id):
// the console's board, chat and answer pages and factoryd's senders,
// gates and plan passes read them. Rows are read whole, spec included.
func (s *storeBase) ApprovalRequests(ctx context.Context, status string) ([]kernel.ApprovalRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+approvalColumns+` FROM approval_requests WHERE status = $1 ORDER BY id`, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kernel.ApprovalRequest
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// NewestApproval is task taskID's newest request of kind, whatever its
// status; false when it has none. The merge hold reads the request a
// press decided.
func (s *storeBase) NewestApproval(ctx context.Context, taskID, kind string) (kernel.ApprovalRequest, bool, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalColumns+` FROM approval_requests
		WHERE task_id = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, taskID, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.ApprovalRequest{}, false, nil
	}
	return a, err == nil, err
}

// approvalColumns are an approval request's columns, in scanApproval's
// order.
const approvalColumns = `id, kind, task_id, project, COALESCE(pr_number, 0), spec, reason, monthly_eur::float8,
	status, decided_by, decided_at, decision_note, created_at`

// scanApproval reads one row of approvalColumns.
func scanApproval(row interface{ Scan(...any) error }) (kernel.ApprovalRequest, error) {
	var a kernel.ApprovalRequest
	var spec []byte
	err := row.Scan(&a.ID, &a.Kind, &a.TaskID, &a.Project, &a.PRNumber, &spec, &a.Reason, &a.MonthlyEUR,
		&a.Status, &a.DecidedBy, &a.DecidedAt, &a.DecisionNote, &a.CreatedAt)
	a.Spec = spec
	return a, err
}

// RollRecorded reports whether a roll of sha on image is recorded. The
// roll watcher's judge, before it measures a deployment's changes, is
// its sole caller; the EXISTS read answers false for an unseen pair.
func (s *storeBase) RollRecorded(ctx context.Context, sha, image string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rolls WHERE sha = $1 AND image = $2)`, sha, image).Scan(&found)
	return found, err
}

// RecordRoll records r and answers whether it wrote a row: the (sha,
// image) conflict clause makes a re-measured roll one row. The roll
// watcher's measure is its sole caller.
func (s *storeBase) RecordRoll(ctx context.Context, r Roll) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO rolls (sha, image, deployment, pushed_at, applied_at, live_at) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (sha, image) DO NOTHING`, r.SHA, r.Image, r.Deployment, r.PushedAt, r.AppliedAt, r.LiveAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeployedCommit is the commit of deployment's newest recorded roll: the
// tree its digest pins last rolled from, the one live when an alert on it
// fires (roadmap 194). reproBase, the alert intake, is its sole caller;
// ok false when no roll of it is recorded.
func (s *storeBase) DeployedCommit(ctx context.Context, deployment string) (string, bool, error) {
	var sha string
	err := s.db.QueryRowContext(ctx,
		`SELECT sha FROM rolls WHERE deployment = $1 ORDER BY live_at DESC, applied_at DESC, pushed_at DESC, sha LIMIT 1`,
		deployment).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return sha, true, nil
}

// CountQueue counts repository's queued cards not yet admitted (roadmap
// 239's queue cap): a card past its start counts in no queue, whatever
// its wait. QueueRefusal, the ready check, and the roadmap refill call it.
func (s *storeBase) CountQueue(ctx context.Context, repository string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*) FROM tasks
		WHERE repository = $1 AND `+boundCards+`
			AND status = 'queued' AND admitted_at IS NULL`, repository).Scan(&n) // #nosec G202 -- boundCards is built from constants
	return n, err
}

// OverHoldCall is the task's newest model call since since that the
// gateway booked beyond its hold (COST OVER HOLD), nil for none.
// RunSession's end and the report session's end read it, for the share
// the card's budget must carry.
func (s *storeBase) OverHoldCall(ctx context.Context, taskID string, since time.Time) (*activityio.OverHoldCall, error) {
	var c activityio.OverHoldCall
	err := s.db.QueryRowContext(ctx,
		`SELECT model_alias, prompt_tokens, cached_tokens, output_tokens, COALESCE(output_limit, 0), COALESCE(hold_eur, 0)::float8, COALESCE(call_cost_eur, 0)::float8
		 FROM audit WHERE task_id = $1 AND kind = $2 AND tool = '' AND over_hold <> '' AND ts >= $3 ORDER BY ts DESC, id DESC LIMIT 1`,
		taskID, gateway.AuditKindAgent, since).Scan(&c.Alias, &c.PromptTokens, &c.CachedTokens, &c.OutputTokens, &c.OutputLimit, &c.HoldEUR, &c.CostEUR)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// SourceFaceSQL writes face $2 with its moments $4 on card $1 of source $3.
const SourceFaceSQL = `UPDATE tasks SET objective = $2, moments = $4::jsonb WHERE id = $1 AND source = $3`

// EnsureChatTask is project name's chat task for the month of at, filed
// running with budget the first time: a later call that month raises the
// task's budget to budget when the policy's rose, and never lowers it, so
// a fund above the policy stays. An earlier month's task still running
// closes (finished now) as its month ended, so the settlement pass
// settles it and the gateway takes no more of its calls. The projects
// row's created_at is the registration's start.
func (s *storeBase) EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error) {
	var registered time.Time
	if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM projects WHERE name = $1`, name).Scan(&registered); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return kernel.Task{}, err
	}
	t := kernel.Task{ID: ChatTaskID(name, registered, at), Kind: kernel.KindChat, Status: "running", BudgetEUR: budget, Repository: repository,
		RequiredCapabilities: []string{policy.ClassChat},
		Objective:            "the project agent's chat of " + name + " in " + at.UTC().Format("2006-01"), Source: kernel.SourceChat}
	if err := s.InsertTask(ctx, t, `ON CONFLICT (id) DO UPDATE SET budget_eur = EXCLUDED.budget_eur WHERE tasks.budget_eur < EXCLUDED.budget_eur`); err != nil {
		return kernel.Task{}, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = 'closed', finished_at = now(), closing_reason = 'its month ended'
		WHERE kind = $1 AND repository = $2 AND id <> $3 AND status = 'running'`, kernel.KindChat, repository, t.ID); err != nil {
		return kernel.Task{}, err
	}
	got, ok, err := s.Task(ctx, t.ID)
	if err == nil && !ok {
		err = fmt.Errorf("chat task %s not found after its insert", t.ID)
	}
	return got, err
}

// ProjectMonthSpend is repository's spend over the ledger in the UTC month
// of at, as the gateway's project headroom counts it.
func (s *storeBase) ProjectMonthSpend(ctx context.Context, repository string, at time.Time) (kernel.ProjectSpend, error) {
	var p kernel.ProjectSpend
	r := policy.CapReset{Cap: policy.CapProject, Repository: repository}
	counted := policy.CountedSQL(policy.CapProject, "$1", "$2::timestamptz", "t.finished_at")
	err := s.db.QueryRowContext(ctx, `SELECT s.eur, s.chat, s.whole,
		EXISTS (SELECT 1 FROM audit a JOIN tasks r ON r.id = a.task_id
			WHERE a.decision = $4 AND r.repository = $1 AND a.ts >= `+policy.CapCountStartSQL(policy.CapProject, "$1", "$2::timestamptz")+`),
		COALESCE(n.id, 0), COALESCE(n.at, 'epoch'), COALESCE(n.login, ''), COALESCE(n.before_eur, 0)
		FROM (SELECT COALESCE(sum(l.eur) FILTER (WHERE `+counted+`), 0)::float8 AS eur,
				COALESCE(sum(l.eur) FILTER (WHERE t.kind = $3 AND `+counted+`), 0)::float8 AS chat,
				COALESCE(sum(l.eur), 0)::float8 AS whole
			FROM ledger l JOIN tasks t ON t.id = l.task_id
			WHERE t.repository = $1 AND l.day >= date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC')::date
			AND l.day < (date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC') + interval '1 month')::date) s
		LEFT JOIN LATERAL (`+policy.NewestResetSQL(policy.CapProject, "$1", "$2::timestamptz")+`) n ON true`,
		repository, at, kernel.KindChat, policy.RefusedProjectCap).Scan(&p.EUR, &p.ChatEUR, &p.AllEUR, &p.Hit, &r.ID, &r.At, &r.Login, &r.BeforeEUR)
	if err != nil {
		return kernel.ProjectSpend{}, err
	}
	if r.ID != 0 {
		p.Reset = &r
	}
	return p, nil
}

// TaskSpendSince is task id's ledger spend booked at or after since.
func (s *storeBase) TaskSpendSince(ctx context.Context, id string, since time.Time) (float64, error) {
	var eur float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(sum(eur), 0)::float8 FROM ledger WHERE task_id = $1 AND created_at >= $2`,
		id, since).Scan(&eur)
	return eur, err
}

// OpenCase inserts c unless an open or at_human case with the same
// task, kind and state key exists; then it returns that case and false,
// and changes nothing on it. The case opens open, owned by rung 0 and due
// at c.NextWakeAt; any other status is refused, for only the door
// (ToHuman) moves a case to the human.
func (s *storeBase) OpenCase(ctx context.Context, c cases.Case) (cases.Case, bool, error) {
	return openCase(ctx, s.db, c)
}

// AppendCaseStep inserts step st of its case and answers its id. StartedAt
// is the store's now; an empty Outcome is in_progress; a nil DueAt bounds
// nothing.
func (s *storeBase) AppendCaseStep(ctx context.Context, st cases.CaseStep) (int64, error) {
	return appendCaseStep(ctx, s.db, st)
}

// EndCaseStep ends in-progress step st.ID with st.Outcome and what the
// step found, did, decided and cost; a nil st.Read keeps the list the step
// began with. ErrNotFound when no such step is in progress, as after its
// case ended.
func (s *storeBase) EndCaseStep(ctx context.Context, st cases.CaseStep) error {
	if st.Outcome == cases.StepInProgress {
		return errors.New("EndCaseStep ends a step as resolved, handed_up or withdrawn, not in_progress")
	}
	did, err := toJSON(kernel.NonNil(st.Did))
	if err != nil {
		return err
	}
	var read any
	if st.Read != nil {
		if read, err = toJSON(st.Read); err != nil {
			return err
		}
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE case_steps SET outcome = $2, found = $3, did = $4::jsonb, decision = $5, grounds = $6, cost_eur = $7, read = COALESCE($9::jsonb, read), ended_at = now()
		 WHERE id = $1 AND outcome = $8`,
		st.ID, st.Outcome, st.Found, did, st.Decision, st.Grounds, st.CostEUR, cases.StepInProgress, read)
	return OneRow(res, err, fmt.Sprintf("case step %d in progress", st.ID))
}

// AddRungCost adds eur to the cost of case caseID's newest step of rung, the
// turn's spend once the turn that ended it is over.
func (s *storeBase) AddRungCost(ctx context.Context, caseID int64, rung int, eur float64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE case_steps SET cost_eur = cost_eur + $3
		WHERE id = (SELECT max(id) FROM case_steps WHERE case_id = $1 AND rung = $2)`, caseID, rung, eur)
	return OneRow(res, err, fmt.Sprintf("a step of rung %d on case %d", rung, caseID))
}

// ToHuman moves live case id to the human, the one writer of at_human:
// owned by rung 3 with no wake, once doorRefusal passes it. A case at the
// human already stays as it is. ErrNotFound when the case is not live.
func (s *storeBase) ToHuman(ctx context.Context, id int64) error {
	return toHuman(ctx, s.db, id)
}

func (s *storeBase) SetCaseFact(ctx context.Context, id int64, key, value string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE cases SET facts = CASE WHEN $3::text = '' THEN facts - $2::text
		ELSE jsonb_set(facts, ARRAY[$2::text], to_jsonb($3::text)) END WHERE id = $1 AND `+cases.CaseLive, id, key, value)
	return OneRow(res, err, fmt.Sprintf("live case %d", id))
}

func (s *storeBase) SetCaseFacts(ctx context.Context, id int64, facts map[string]any) error {
	b, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE cases SET facts = facts || $2::jsonb WHERE id = $1 AND `+cases.CaseLive, id, string(b))
	return OneRow(res, err, fmt.Sprintf("live case %d", id))
}

func (s *storeBase) StartRung1Step(ctx context.Context, taskID string, limit int, st cases.CaseStep) (int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var locked string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id = $1 FOR NO KEY UPDATE`, taskID).Scan(&locked); err != nil {
		return 0, false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM case_steps s JOIN cases c ON c.id = s.case_id WHERE c.task_id = $1 AND s.rung = 1`, taskID).Scan(&n); err != nil {
		return 0, false, err
	}
	if n >= limit {
		return 0, true, nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE cases SET owner_rung = $2, wake_on = '{}', next_wake_at = $3 WHERE id = $1 AND `+cases.CaseLive, st.CaseID, st.Rung, st.DueAt)
	if err := OneRow(res, err, fmt.Sprintf("live case %d", st.CaseID)); err != nil {
		return 0, false, err
	}
	id, err := appendCaseStep(ctx, tx, st)
	if err != nil {
		return 0, false, err
	}
	return id, false, tx.Commit()
}

// StartRungStep appends st, the in-progress step of a rung that works on its
// case until st.DueAt, in one transaction with the case's owner and wake: an
// open case's owner is that rung with its wake at the due, so no step holds
// an open case the case-wake pass would not wake; a case at the human stays
// owned by rung 3 with no wake, its answer its end, and the due bounds the
// step alone (ExpireSteps). ErrNotFound when the case is not live.
func (s *storeBase) StartRungStep(ctx context.Context, st cases.CaseStep) (int64, error) {
	var id int64
	err := s.commitRows(ctx, func(tx *sql.Tx) ([]kernel.Event, error) {
		res, err := tx.ExecContext(ctx, `UPDATE cases SET owner_rung = CASE WHEN status = $4 THEN $2 ELSE owner_rung END,
			wake_on = CASE WHEN status = $4 THEN '{}' ELSE wake_on END, next_wake_at = CASE WHEN status = $4 THEN $3 ELSE next_wake_at END
			WHERE id = $1 AND `+cases.CaseLive, st.CaseID, st.Rung, st.DueAt, cases.CaseOpen)
		if err := OneRow(res, err, fmt.Sprintf("live case %d", st.CaseID)); err != nil {
			return nil, err
		}
		id, err = appendCaseStep(ctx, tx, st)
		return nil, err
	})
	return id, err
}

// PendingCaseSignals lists the case signals pending since before at, the
// oldest first, at most limit, with their cards' status and kind.
func (s *storeBase) PendingCaseSignals(ctx context.Context, at time.Time, limit int) ([]PendingSignal, error) {
	return queryAll(ctx, s.db, `SELECT p.case_id, p.task_id, p.signal, p.payload, p.tries, t.status, t.kind
		FROM case_signals p JOIN tasks t ON t.id = p.task_id WHERE p.pending_since < $1 ORDER BY p.pending_since, p.case_id LIMIT $2`,
		[]any{at, limit}, func(row rowScanner) (p PendingSignal, err error) {
			var payload []byte
			if err := row.Scan(&p.CaseID, &p.TaskID, &p.Name, &payload, &p.Tries, &p.Status, &p.Kind); err != nil {
				return p, err
			}
			return p, json.Unmarshal(payload, &p.Signal)
		})
}

// SettleCaseSignal ends case caseID's pending signal name when done, and
// else counts a failed send of it. No such row is no error.
func (s *storeBase) SettleCaseSignal(ctx context.Context, caseID int64, name string, done bool) error {
	q := `UPDATE case_signals SET tries = tries + 1 WHERE case_id = $1 AND signal = $2`
	if done {
		q = `DELETE FROM case_signals WHERE case_id = $1 AND signal = $2`
	}
	_, err := s.db.ExecContext(ctx, q, caseID, name)
	return err
}

// SetCaseWake sets who owns the next move on live case id, the events that
// end its wait, and when the case-wake pass wakes it if none does; a nil at clears
// the wake. ErrNotFound when the case is not live.
func (s *storeBase) SetCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE cases SET owner_rung = $2, wake_on = $3, next_wake_at = $4 WHERE id = $1 AND `+cases.CaseLive,
		id, rung, kernel.NonNil(on), at)
	return OneRow(res, err, fmt.Sprintf("live case %d", id))
}

// DueCases are the live cases whose wake is at or before now, the oldest
// wake first, at most limit.
func (s *storeBase) DueCases(ctx context.Context, now time.Time, limit int) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE `+cases.CaseLive+` AND next_wake_at <= $1 ORDER BY next_wake_at, id LIMIT $2`, now, limit)
}

// ExpireSteps hands up every in-progress step whose due_at is before now,
// its Found naming the bound its rung did not answer within after what it
// found before, or what its rung took since, and answers them, oldest
// first.
func (s *storeBase) ExpireSteps(ctx context.Context, now time.Time) ([]cases.CaseStep, error) {
	// the constant outcome lets the partial index case_steps_due serve
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.rung, s.started_at, s.due_at, s.found,
		COALESCE((SELECT r.decision FROM case_steps r WHERE r.case_id = s.case_id AND r.rung = s.rung AND r.id > s.id AND r.outcome = '`+cases.StepResolved+`'
			ORDER BY r.id DESC LIMIT 1), '')
		FROM case_steps s WHERE s.outcome = '`+cases.StepInProgress+`' AND s.due_at < $1`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	var found []string
	for rows.Next() {
		var id int64
		var rung int
		var started, due time.Time
		var before, took string
		if err := rows.Scan(&id, &rung, &started, &due, &before, &took); err != nil {
			return nil, err
		}
		ids, found = append(ids, id), append(found, stepExpired(before, rung, took, started, due))
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return nil, err
	}
	// a step its rung ended since the read keeps its own end
	return s.caseSteps(ctx,
		`WITH ended AS (
		     UPDATE case_steps c SET outcome = $3, found = e.found, ended_at = now()
		     FROM unnest($1::bigint[], $2::text[]) AS e(id, found)
		     WHERE c.id = e.id AND c.outcome = $4
		     RETURNING c.*
		 )
		 SELECT `+caseStepColumns+` FROM ended ORDER BY id`, ids, found, cases.StepHandedUp, cases.StepInProgress)
}

// ResolveCase ends live case id by r, withdrawn when r withdraws it,
// else resolved, its in-progress steps with it, and in the same
// transaction writes draw d for the case's card and appends step st (nil
// for none). A case the webhook's copy of r's answer comment
// (r.Args["comment"]) resolved first as a plain answer is resolved again
// by r. A step st that names an in-progress step (ID set) is that step
// ended with st's content, not a second step. sig, nil for none, is the
// case_resolved the card's run is told, pending until a send delivers it.
// A case that ended otherwise is ErrCaseEnded, no case ErrNotFound.
func (s *storeBase) ResolveCase(ctx context.Context, id int64, r cases.CaseResolution, d *CaseDraw, st *cases.CaseStep, sig *activityio.TaskSignal) error {
	comment, _ := sessionfacts.ToInt(r.Args["comment"])
	status, outcome := cases.CaseResolved, cases.StepResolved
	if r.Action == cases.ActWithdraw {
		status, outcome = cases.CaseWithdrawn, cases.StepWithdrawn
	}
	return s.commitRows(ctx, func(tx *sql.Tx) ([]kernel.Event, error) {
		taskID, err := endCase(ctx, tx, id, status, outcome, r, int64(comment))
		if errors.Is(err, kernel.ErrNotFound) {
			c, cerr := scanCase(tx.QueryRowContext(ctx, `SELECT `+CasesColumns+` FROM cases WHERE id = $1`, id))
			if errors.Is(cerr, sql.ErrNoRows) {
				return nil, fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
			}
			if cerr != nil {
				return nil, cerr
			}
			return nil, ErrCaseEnded{Case: c}
		}
		if err != nil {
			return nil, err
		}
		var rows []kernel.Event
		if d != nil {
			if rows, err = s.drawCase(ctx, tx, taskID, *d); err != nil {
				return nil, err
			}
		}
		if sig != nil {
			if err := pendCaseSignal(ctx, tx, id, taskID, stepnames.SignalCaseResolved, *sig); err != nil {
				return nil, err
			}
		}
		if st != nil {
			step := *st
			step.CaseID = id
			if step.ID != 0 {
				if err := endOwnStep(ctx, tx, step); err != nil {
					return nil, err
				}
			} else if _, err := appendCaseStep(ctx, tx, step); err != nil {
				return nil, err
			}
		}
		return rows, nil
	})
}

// drawCase writes d for card taskID inside tx once its rung's bounds fit
// it (drawFits), the raise first, and answers the rows it wrote: a row its
// identity dropped (ID 0) is no row to publish.
func (s *storeBase) drawCase(ctx context.Context, tx *sql.Tx, taskID string, d CaseDraw) ([]kernel.Event, error) {
	if err := s.drawFits(ctx, tx, taskID, d); err != nil {
		return nil, err
	}
	ceiling, extend, fund := d.rows()
	var rows []kernel.Event
	wrote := func(stored kernel.Event) {
		if stored.ID != 0 {
			rows = append(rows, stored)
		}
	}
	if d.Raise != 0 {
		stored, err := s.raiseCeiling(ctx, tx, taskID, d.Raise, d.PolicyCeiling, ceiling)
		if err != nil {
			return nil, err
		}
		wrote(stored)
	}
	if !d.Extend.IsZero() {
		_, _, stored, err := s.extendCard(ctx, tx, taskID, d.Extend, d.RunGrants, extend)
		if err != nil {
			return nil, err
		}
		wrote(stored)
	}
	if d.FundEUR > 0 {
		_, _, stored, err := s.fundCard(ctx, tx, taskID, d.FundEUR, d.PolicyCeiling, fund)
		if err != nil {
			return nil, err
		}
		wrote(stored)
	}
	return rows, nil
}

// WithdrawCase ends live case id as withdrawn by the factory for reason,
// and its in-progress steps with it; ErrNotFound when the case is not
// live.
func (s *storeBase) WithdrawCase(ctx context.Context, id int64, reason string) error {
	return withdrawCase(ctx, s.db, id, reason)
}

// CaseByID is case id; ErrNotFound when there is none.
func (s *storeBase) CaseByID(ctx context.Context, id int64) (cases.Case, error) {
	c, err := scanCase(s.db.QueryRowContext(ctx, `SELECT `+CasesColumns+` FROM cases WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return cases.Case{}, fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
	}
	return c, err
}

// OpenCasesOf are the open and at_human cases of task taskID, oldest
// first.
func (s *storeBase) OpenCasesOf(ctx context.Context, taskID string) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE task_id = $1 AND `+cases.CaseLive+` ORDER BY id`, taskID)
}

// CasesOf are every case of task taskID, oldest first.
func (s *storeBase) CasesOf(ctx context.Context, taskID string) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE task_id = $1 ORDER BY id`, taskID)
}

// OpenCasesIn are the open and at_human cases of repository, oldest
// first.
func (s *storeBase) OpenCasesIn(ctx context.Context, repository string) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE repository = $1 AND `+cases.CaseLive+` ORDER BY id`, repository)
}

// OpenCasesOfKinds are the open and at_human cases of kinds in every
// repository whose card has not ended, oldest first.
func (s *storeBase) OpenCasesOfKinds(ctx context.Context, kinds ...casekinds.CaseKind) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases c WHERE `+cases.CaseLive+` AND kind = ANY($1::text[])
		AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = c.task_id AND t.status = ANY($2)) ORDER BY id`, kindNames(kinds), cases.FinalStatuses)
}

// QueryCases are the cases rows query selects, its columns CasesColumns.
func (s *storeBase) QueryCases(ctx context.Context, query string, args ...any) ([]cases.Case, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cases.Case
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CaseSteps are the steps of case caseID, oldest first.
func (s *storeBase) CaseSteps(ctx context.Context, caseID int64) ([]cases.CaseStep, error) {
	return s.caseSteps(ctx, `SELECT `+caseStepColumns+` FROM case_steps WHERE case_id = $1 ORDER BY id`, caseID)
}

func (s *storeBase) caseSteps(ctx context.Context, query string, args ...any) ([]cases.CaseStep, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cases.CaseStep
	for rows.Next() {
		var st cases.CaseStep
		var read, did []byte
		if err := rows.Scan(&st.ID, &st.CaseID, &st.Rung, &st.Actor, &st.StartedAt, &st.EndedAt, &read, &st.Found, &did,
			&st.Decision, &st.Grounds, &st.CostEUR, &st.Outcome, &st.DueAt, &st.CommentID); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(read, &st.Read); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(did, &st.Did); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// casesFromEvent writes, inside the transaction tx that inserted event e,
// what e does to its card's cases: an ask opens a case or appends a step
// to it, an answer resolves the case it names or else the card's newest
// live ask, a withdrawal withdraws it, a plan answer resolves its
// question's case, a merge request opens its merge case, and a plan's
// close ends its held ask.
func (s *storeBase) casesFromEvent(ctx context.Context, tx *sql.Tx, e kernel.Event) error {
	if e.TaskID == "" {
		return nil
	}
	switch e.Kind {
	case kernel.EventQuestionAsked:
		_, err := askCase(ctx, tx, e)
		return err
	case kernel.EventQuestionAnswered, kernel.EventSessionGranted:
		// a grant is the console's answer at a session cap, as
		// question_answered is the webhook's: one row per answer comment.
		// Act's row names the case it resolved itself.
		comment, _ := sessionfacts.ToInt(e.Detail["comment"])
		id, named := sessionfacts.ToInt(e.Detail["case_id"])
		if named {
			if mine, err := taskCase(ctx, tx, id, e.TaskID); !mine {
				return err
			}
		} else {
			ask, err := answeredAsk(ctx, tx, e.TaskID, int64(comment))
			if ask == 0 {
				return err
			}
			id = int(ask)
		}
		answer, _ := e.Detail["answer"].(string)
		action, _ := e.Detail["action"].(string)
		// a reply alone starts none: a question_answered row that names
		// no action is the webhook's copy of a comment on the card's
		// issue, so it ends no live ask of a reply-alone kind. The event
		// stands as the recorded comment; a grant is itself the action
		// and refuses nothing.
		if e.Kind == kernel.EventQuestionAnswered && action == "" {
			alone, err := replyAloneAsk(ctx, tx, int64(id))
			if err != nil || alone {
				return err
			}
		}
		return caseEnded(resolveCase(ctx, tx, int64(id), cases.CaseResolution{By: e.Actor, Rung: caseRung(e.Actor), Action: cmp.Or(action, CaseAnswer),
			Args: map[string]any{"answer": answer, "comment": comment}}))
	case kernel.EventQuestionWithdrawn:
		// a row that names its case withdraws that one, a monitor's beside
		// the card's own ask, else the card's newest ask
		reason, _ := e.Detail["reason"].(string)
		if id, _ := sessionfacts.ToInt(e.Detail["case_id"]); id != 0 {
			if mine, err := taskCase(ctx, tx, id, e.TaskID); !mine {
				return err
			}
			return caseEnded(withdrawCase(ctx, tx, int64(id), reason))
		}
		c, err := newestAskCase(ctx, tx, e.TaskID)
		if c.ID == 0 {
			return err
		}
		return caseEnded(withdrawCase(ctx, tx, c.ID, reason))
	case kernel.EventPlanQuestionAnswered:
		return resolvePlanCase(ctx, tx, e)
	case kernel.EventPlanClosed:
		return endHoldCase(ctx, tx, e)
	case kernel.EventApprovalRequested:
		id, _ := sessionfacts.ToInt(e.Detail["approval"])
		_, err := openRequestCase(ctx, tx, int64(id))
		return err
	}
	return nil
}

// NewestAskCase is task taskID's newest live case an answer on the card
// ends, the zero Case for none (newestAskCase): the one read the trips,
// Act and the console find a card's live ask by.
func (s *storeBase) NewestAskCase(ctx context.Context, taskID string) (cases.Case, error) {
	return newestAskCase(ctx, s.db, taskID)
}

// ReconcileCases ends repository's live cases the events writer cannot
// reach, and opens a case for each pending merge request it missed. The heal pass runs
// it once a minute.
func (s *storeBase) ReconcileCases(ctx context.Context, repository string) (CaseHealReport, error) {
	var r CaseHealReport
	// a card's end denies its pending merge request: one the end missed
	// would wait on a card no page asks for
	denied, err := s.db.ExecContext(ctx, `UPDATE approval_requests a SET status = 'denied', decided_by = $3, decided_at = now(),
		decision_note = 'the card ended ' || t.status FROM tasks t
		WHERE t.id = a.task_id AND t.repository = $1 AND a.kind = $2 AND a.status = 'pending' AND t.status IN ('done', 'failed', 'closed')`,
		repository, kernel.ApprovalMerge, kernel.FactoryDecider)
	if err != nil {
		return r, err
	}
	n, err := denied.RowsAffected()
	if err != nil {
		return r, err
	}
	r.Denied = int(n)
	// first, so a decided merge on an ended card reads as decided
	if r.Resolved, r.Withdrawn, err = s.endDecidedMergeCases(ctx, repository); err != nil {
		return r, err
	}
	// a monitor flag's case on an ended card asks its issue closed: the
	// monitor withdraws it once the issue closes or the flag no longer holds.
	// A plan at rest owns its wait on a failed card: its close check ends
	// that case (ownFailedCard). A closed plan's ask to close it stands on
	// its closed card: the plan's close ends it
	ended, err := s.withdrawCases(ctx, false, `SELECT c.id, 'card ended ' || t.status FROM cases c JOIN tasks t ON t.id = c.task_id
		WHERE c.repository = $1 AND c.status IN `+cases.CaseLiveStatuses+` AND t.status IN ('done', 'failed', 'closed') AND c.kind NOT IN ($2, $3, $6)
		AND NOT (c.kind = $4 AND t.track = $5)`,
		repository, casekinds.CaseMonitorFlag, casekinds.CasePlanCriteria, casekinds.CaseDependencyFailed, policy.TrackPlan, casekinds.CasePlanHeld)
	if err != nil {
		return r, err
	}
	replaced, err := s.withdrawCases(ctx, false, `SELECT c.id, 'plan revision ' || p.revision || ' replaced it'
		FROM cases c JOIN LATERAL (SELECT max(revision) AS revision FROM plan_revisions WHERE task_id = c.task_id) p ON true
		WHERE c.repository = $1 AND c.status IN `+cases.CaseLiveStatuses+` AND c.kind IN ($2, $3) AND (c.facts->>'revision')::int < p.revision`,
		repository, casekinds.CasePlanQuestion, casekinds.CasePlanConfirmation)
	if err != nil {
		return r, err
	}
	r.Withdrawn += ended + replaced
	// a merge waits while its card is in review, a plan question is asked
	// while its planner runs and a monitor flag's case sits beside the
	// card's run: each has its own end. A trip opens its
	// case while the card still runs and moves the card only with its
	// face, so a case goes once it has its face (at the human with its
	// comment, or with none on a card with no issue) or once it sat past
	// the ten minutes a face takes at most, unless a rung below the human
	// owns it with a wake on a card a run still holds: the case-wake pass
	// faces it at the wake, and a face that fails keeps the wake for the
	// next pass. A rung 2 step that waits on the model provider holds its
	// case with no wake (WaitCaseStep), and the outage pass gives it back,
	// so its case stays while a run holds the card. The run ends the case of a wait it leaves. A merged card
	// takes no face, so its case goes as any other
	if r.Moved, err = s.withdrawCases(ctx, true, `SELECT c.id, 'the card moved on to ' || t.status FROM cases c JOIN tasks t ON t.id = c.task_id
		WHERE c.repository = $1 AND c.status IN `+cases.CaseLiveStatuses+` AND c.kind NOT IN ($2, $3, $4, $6, $7)
		AND t.status IN ('running', 'in-review', 'queued', 'waiting-deps', 'waiting-image', 'merged')
		AND NOT (c.owner_rung < 3 AND c.next_wake_at IS NOT NULL AND t.status <> 'merged')
		AND NOT (t.status <> 'merged' AND EXISTS (SELECT 1 FROM case_steps s WHERE s.case_id = c.id AND s.outcome = $8 AND s.waiting_since IS NOT NULL))
		AND (c.status = $5 AND (case_face_comment(c.id) <> 0 OR t.issue_number = 0) OR c.opened_at < now() - interval '10 minutes')`,
		repository, casekinds.CaseMergeApproval, casekinds.CasePlanQuestion, casekinds.CasePlanConfirmation, cases.CaseAtHuman, casekinds.CaseMonitorFlag, casekinds.CasePlanCriteria, cases.StepInProgress); err != nil {
		return r, err
	}
	r.Opened, err = s.openMissedMerges(ctx, repository)
	return r, err
}

// endDecidedMergeCases ends repository's live merge cases whose request
// is no longer pending by its decision, and counts how they ended.
func (s *storeBase) endDecidedMergeCases(ctx context.Context, repository string) (resolved, withdrawn int, err error) {
	type decision struct {
		id               int64
		kind             casekinds.CaseKind
		status, by, note string
	}
	ds, err := queryAll(ctx, s.db, `SELECT c.id, c.kind, a.status, a.decided_by, a.decision_note
		FROM cases c JOIN approval_requests a ON a.id = (c.facts->>'approval')::bigint
		WHERE c.repository = $1 AND c.kind IN ($2, $3) AND c.status IN `+cases.CaseLiveStatuses+` AND a.status <> 'pending'`,
		[]any{repository, casekinds.CaseMergeApproval, casekinds.CasePlanCriteria}, func(row rowScanner) (d decision, err error) {
			return d, row.Scan(&d.id, &d.kind, &d.status, &d.by, &d.note)
		})
	if err != nil {
		return 0, 0, err
	}
	for _, d := range ds {
		ended, err := s.endDecidedCase(ctx, d.id, d.kind, d.status, d.by, d.note)
		switch {
		case errors.Is(err, kernel.ErrNotFound), ended == "":
		case err != nil:
			return resolved, withdrawn, err
		case ended == cases.CaseWithdrawn:
			withdrawn++
		default:
			resolved++
		}
	}
	return resolved, withdrawn, nil
}

// endDecidedCase ends case id by its request's decision under the lock Act
// holds while it answers the case. A case Act is answering is Act's to end:
// the heal skips it ("") and the next pass takes it.
func (s *storeBase) endDecidedCase(ctx context.Context, id int64, kind casekinds.CaseKind, status, by, note string) (string, error) {
	if s.TryLockCase != nil {
		unlock, ok := s.TryLockCase(id)
		if !ok {
			return "", nil
		}
		defer unlock()
	}
	return decideRequestCase(ctx, s.db, id, kind, status, by, note)
}

// withdrawCases withdraws each live case query answers, for the reason
// it answers beside the case's id, and counts the cases it withdrew. With
// recorded, a case at the human is withdrawn by the question_withdrawn row
// that records the close, which the events writer ends it by.
func (s *storeBase) withdrawCases(ctx context.Context, recorded bool, query string, args ...any) (int, error) {
	type withdrawal struct {
		id     int64
		reason string
	}
	ws, err := queryAll(ctx, s.db, query, args, func(row rowScanner) (w withdrawal, err error) {
		return w, row.Scan(&w.id, &w.reason)
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, w := range ws {
		end := func() error { return withdrawCase(ctx, s.db, w.id, w.reason) }
		if recorded {
			end = func() error { return s.withdrawRecorded(ctx, w.id, w.reason) }
		}
		switch err := end(); {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return n, err
		default:
			n++
		}
	}
	return n, nil
}

// withdrawRecorded withdraws live case id for reason: by the
// question_withdrawn row that records the close when the case is at the
// human, else with no row, for no human was asked.
func (s *storeBase) withdrawRecorded(ctx context.Context, id int64, reason string) error {
	c, err := s.CaseByID(ctx, id)
	if err != nil {
		return err
	}
	if c.Status != cases.CaseAtHuman {
		return withdrawCase(ctx, s.db, id, reason)
	}
	t, ok, err := s.Task(ctx, c.TaskID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("case %d: no task %s: %w", id, c.TaskID, kernel.ErrNotFound)
	}
	_, err = s.Record(ctx, kernel.Event{Repository: c.Repository, TaskID: c.TaskID, IssueNumber: t.IssueNumber, Kind: kernel.EventQuestionWithdrawn,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: cases.WithdrawnRow(c, reason, nil)})
	return err
}

// openMissedMerges opens the merge case of each of repository's pending
// merge requests whose card has no live merge case, a request older than
// the cases table among them, and counts the cases it opened. A request
// younger than a minute is left to its approval_requested row, written
// after it; a request whose case a confirmation resolved stays pending until
// the criteria pass and is left as it is; an ended card's is denied before
// this runs.
func (s *storeBase) openMissedMerges(ctx context.Context, repository string) (int, error) {
	ids, err := queryAll(ctx, s.db, `SELECT a.id FROM approval_requests a JOIN tasks t ON t.id = a.task_id
		WHERE t.repository = $1 AND a.kind IN ($2, $3, $4) AND a.status = 'pending' AND a.created_at < now() - interval '1 minute'
		AND (a.kind <> $2 OR t.status NOT IN ('done', 'failed', 'closed'))
		AND NOT EXISTS (SELECT 1 FROM cases c WHERE c.task_id = a.task_id AND c.kind IN ($5, $6) AND (c.status IN `+cases.CaseLiveStatuses+` OR c.status = $7 AND c.resolution->>'action' = $8)
		    AND (c.facts->>'approval')::bigint = a.id)`,
		[]any{repository, kernel.ApprovalMerge, kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun, casekinds.CaseMergeApproval, casekinds.CasePlanCriteria, cases.CaseResolved, cases.ActConfirmCriteria}, func(row rowScanner) (id int64, err error) {
			return id, row.Scan(&id)
		})
	if err != nil {
		return 0, err
	}
	return openEach(ctx, s.db, ids, func(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
		return openRequestCase(ctx, tx, id)
	})
}

// MonitorEvents are the events of kinds past the monitor's cursor and past
// after, oldest first, at most limit. The first read plants the cursor at
// the newest event, so no history raises a flag.
func (s *storeBase) MonitorEvents(ctx context.Context, after int64, kinds []string, limit int) ([]kernel.Event, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO monitor_cursor (event_id) SELECT coalesce(max(id), 0) FROM events
		ON CONFLICT DO NOTHING`); err != nil {
		return nil, err
	}
	return s.QueryEvents(ctx, `SELECT `+EventColumns+` FROM events WHERE id > greatest($1, (SELECT event_id FROM monitor_cursor))
		AND kind = ANY($2) ORDER BY id LIMIT $3`, after, kinds, limit)
}

// SetMonitorCursor moves the monitor's cursor to eventID, never back.
func (s *storeBase) SetMonitorCursor(ctx context.Context, eventID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE monitor_cursor SET event_id = greatest(event_id, $1)`, eventID)
	return err
}

// FlaggedEnds are the ids of the ended cards that hold a live monitor
// flag's case, distinct, and no chat card's: the sweep reads each, so a
// flag whose condition cleared with no event left on the card — its
// issue closed on the forge with no row — still withdraws.
func (s *storeBase) FlaggedEnds(ctx context.Context) ([]string, error) {
	return queryAll(ctx, s.db, `SELECT c.task_id FROM cases c JOIN tasks t ON t.id = c.task_id
		WHERE c.kind = $1 AND c.status IN `+cases.CaseLiveStatuses+` AND t.status = ANY($2) AND t.kind <> $3
		GROUP BY c.task_id ORDER BY c.task_id`,
		[]any{casekinds.CaseMonitorFlag, cases.FinalStatuses, kernel.KindChat}, func(row rowScanner) (id string, err error) {
			return id, row.Scan(&id)
		})
}

// Notes is repository's scratchpad, empty before its first write.
func (s *storeBase) Notes(ctx context.Context, repository string) (Notes, error) {
	var n Notes
	err := s.db.QueryRowContext(ctx, `SELECT content, updated_at, updated_by FROM chat_notes WHERE repository = $1`, repository).
		Scan(&n.Content, &n.At, &n.By)
	if errors.Is(err, sql.ErrNoRows) {
		return Notes{}, nil
	}
	return n, err
}

// PutNotes replaces repository's scratchpad with content as login, when
// the scratchpad still hashes to base: false, and nothing written, when
// another write came between.
func (s *storeBase) PutNotes(ctx context.Context, repository, login, content, base string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	// the row first, so two first writes queue on its lock
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_notes (repository, content, updated_by) VALUES ($1, '', '')
		ON CONFLICT (repository) DO NOTHING`, repository); err != nil {
		return false, err
	}
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT content FROM chat_notes WHERE repository = $1 FOR UPDATE`, repository).Scan(&current); err != nil {
		return false, err
	}
	if ContentHash(current) != base {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chat_notes SET content = $2, updated_at = now(), updated_by = $3 WHERE repository = $1`,
		repository, content, login); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
