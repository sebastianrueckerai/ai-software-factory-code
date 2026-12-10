package factoryd

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// TaskQueue is the Temporal task queue factoryd's worker polls.
const TaskQueue = "factory-tasks"

// WorkflowID is a task's workflow id: Temporal refuses a second start for
// the same task, so no application code has to.
func WorkflowID(taskID string) string { return "task-" + taskID }

// Signals the webhook intake delivers to a task's workflow.
const (
	SignalPRMerged         = "pr_merged"
	SignalPRClosed         = "pr_closed"
	SignalChangesRequested = "changes_requested"
	SignalIssueClosed      = "issue_closed"
	// SignalHumanComment is a non-bot comment on the task's issue; it
	// answers an escalation when it is newer than the escalation comment.
	SignalHumanComment = "human_comment"
	// SignalApproved is the console's approve (ApproveMerge), sent after
	// the member's APPROVED review is on the pull request, or with none
	// when the project agent decided (Author ChatUser): the workflow merges
	// as factory-merge.
	SignalApproved = "approved"
	// SignalPosterComment is the issue author's comment when they cannot
	// write the repository: it answers an information request newer than
	// it, never an escalation.
	SignalPosterComment = "poster_comment"
	// SignalAnswerWhole is the console's notice that issue comment Comment,
	// which its answer box posted, is a whole answer: the wait it answers
	// resumes once it took that comment, with no quiet window.
	SignalAnswerWhole = "answer_whole"
	// SignalRollFolded is the roller's notice that newer images were
	// folded into a roll task: it wakes the approval wait and
	// is never a finding.
	SignalRollFolded = "roll_folded"
	// SignalRerunChecks is the console's re-run of a factory pull request
	// card's red checks: the approval wait runs
	// them again on an empty commit and asks again with what they say.
	SignalRerunChecks = "rerun_checks"
	// SignalStaleNudge is the stale sweep's wake-up of a live-status card
	// quiet for the stale window: SignalWithStart starts a workflow that
	// died; a live one has no handler and drops it.
	SignalStaleNudge = "stale_nudge"
	// SignalImageReady is the imager's wake of a card parked on an image:
	// TaskSignal's Image, Refusal and At, the park's
	// created_at, which tells its own park from an earlier one.
	SignalImageReady = "image_ready"
	// SignalToPlan asks a running direct card to go to the planner, its
	// payload a PlanSwitch: the lifecycle takes it before its next session.
	SignalToPlan = "to_plan"
	// SignalCompanionLanded is the chain poller's wake of a card held at
	// its approval on a companion pin: the companion
	// reached its pin, so the gates read again and the merge can go.
	SignalCompanionLanded = "companion_landed"
	// SignalPolicyLoaded is the policy loader's wake of a card waiting on
	// a cap: a new policy version is in force.
	SignalPolicyLoaded = "policy_loaded"
	// SignalProviderRetry is the retry switch's wake of every card holding
	// a provider-limit wait: the gateway's hold cleared, so the next
	// session is the probe.
	SignalProviderRetry = "provider_retry"
	// SignalCaseResolved is Act's notice that the run's case is answered:
	// TaskSignal's Case. A run with no receiver for it drops it.
	SignalCaseResolved = "case_resolved"
	// SignalCaseFaced is the notice of the comment of the human face of the
	// run's case, sent whenever a rung's climb posts it: a trip that rung 1
	// held returned no comment, and for any other the run holds it already
	// and ignores the signal. TaskSignal's Case carries the case id and the
	// comment (versionCaseFaced).
	SignalCaseFaced = "case_faced"
	// SignalHeld is a human's hold of a running card that has no live
	// session: a wait that holds the card's slot ends, and the card parks
	// before its next session.
	SignalHeld = "held"
)

// TaskSignal is a signal's payload: who acted, what they wrote, and on
// which pull request (0 for an issue event). The workflow counts a pull
// request signal only for the pull request it opened itself.
type TaskSignal struct {
	Author  string
	Body    string
	PR      int64
	Comment int64     // the issue comment's id, for human_comment
	At      time.Time // when the comment or review was made; zero for a signal from before dates
	// Revision and Index are the plan question plan_answered answers.
	Revision int
	Index    int
	// Image and Refusal are image_ready's: the image the card waited on,
	// and why it does not run on it ("" when it does).
	Image   string `json:",omitempty"`
	Refusal string `json:",omitempty"`
	// Case is case_resolved's.
	Case *CaseSignal `json:",omitempty"`
}

// CaseSignal is case_resolved's payload: the case, its resolution, who
// resolved it on which rung, and the issue comment that carries the
// answer (0 when none), so the webhook's copy of that comment is not a
// second answer. Again is the case whose question this case asks again
// (its fact asks_again), 0 for none: a run that waits on Again takes this
// case as its own (versionAskedAgainCase).
type CaseSignal struct {
	CaseID  int64
	Rung    int
	By      string
	Res     Resolution
	Comment int64
	Again   int64 `json:",omitempty"`
}

// Activity names, registered by Runner.RegisterActivities.
const (
	ActivityEnsureIssue                 = "EnsureIssue"
	ActivitySetState                    = "SetState"
	ActivitySetGate                     = "SetGate"
	ActivityRunSession                  = "RunSession"
	ActivityAwaitRoom                   = "AwaitRoom"
	ActivityRunningTime                 = "RunningTime"
	ActivityOpenPullRequest             = "OpenPullRequest"
	ActivityCopyUpstreamImages          = "CopyUpstreamImages"
	ActivityWaitChecks                  = "WaitChecks"
	ActivityHeadChecks                  = "HeadChecks"
	ActivityPullRequestMerged           = "PullRequestMerged"
	ActivityRecordStep                  = "RecordStep"
	ActivityRecordNotRun                = "RecordNotRun"
	ActivityFinish                      = "Finish"
	ActivityReconcile                   = "Reconcile"
	ActivityRecordUsage                 = "RecordUsage"
	ActivityReadUsage                   = "ReadUsage"
	ActivitySuccessor                   = "Successor"
	ActivityGatePolicy                  = "GatePolicy"
	ActivityGateMigration               = "GateMigration"
	ActivityGateReproduction            = "GateReproduction"
	ActivityGateCriteria                = "GateCriteria"
	ActivityHoldoutSettlement           = "SettleHoldouts"
	ActivityModelReview                 = "ModelReview"
	ActivityRequestApproval             = "RequestApproval"
	ActivityMerge                       = "Merge"
	ActivityReportMergeFailure          = "ReportMergeFailure"
	ActivityReportMergeRetriesExhausted = "ReportMergeRetriesExhausted"
	ActivityUnjudged                    = "Unjudged"
	ActivityHoldMerge                   = "HoldMerge"
	ActivitySuperviseGate               = "SuperviseGate"
	ActivityDropTrip                    = "DropTrip"
	ActivityAutoMergeNote               = "AutoMergeNote"
	ActivityRequestInfo                 = "RequestInfo"
	ActivityCloseNotReproduced          = "CloseNotReproduced"
	ActivityScreen                      = "Screen"
	ActivityJudgeScreening              = "JudgeScreening"
	ActivityScreenAnswer                = "ScreenAnswer"
	ActivitySizeCard                    = "SizeCard"
	ActivityDecideTrack                 = "DecideTrack"
	ActivityThinIssue                   = "ThinIssue"
	ActivityRunReport                   = "RunReport"
	ActivityRollCommit                  = "RollCommit"
	ActivityRerunChecks                 = "RerunChecks"
	ActivityGateAudit                   = "GateAudit"
	ActivityGateCompanion               = "GateCompanion"
	ActivityTaskConfig                  = "TaskConfig"
	ActivityBranchHead                  = "BranchHead"
	ActivityChangeSet                   = "ChangeSet"
	ActivityAwaitRollout                = "AwaitRollout"
	ActivityProviderWait                = "ProviderWait"
	ActivityAlertPreCheck               = "AlertPreCheck"
	ActivityFunding                     = "Funding"
	ActivitySessionAnswered             = "SessionAnswered"
	ActivityCapResume                   = "CapResume"
	ActivityLimitResume                 = "LimitResume"
	ActivityParkForTool                 = "ParkForTool"
	ActivityImageArrived                = "ImageArrived"
	ActivityLeaveImagePark              = "LeaveImagePark"
	ActivityBecomePlan                  = "BecomePlan"
	ActivityReplanChild                 = "ReplanChild"
	ActivitySupersedeApproval           = "SupersedeApproval"
	ActivityReplanStopped               = "ReplanStopped"
	ActivityProofsAtMain                = "ProofsAtMain"
)

// errTerminal marks an activity error no retry can fix; the workflow fails
// the task with its message.
const errTerminal = "terminal"

// errWipHead types the refusal of a gate asked about an interim commit.
const errWipHead = "wip_head"

func terminalError(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), errTerminal, nil)
}

// errHeadMoved types a gate's refusal of a head the agent moved past it:
// not terminal — the workflow holds the moved head.
const errHeadMoved = "head-moved"

func headMovedError(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), errHeadMoved, nil)
}

// errNothingToRoll types RollCommit's answer that a roll's cut builds main's
// images, every one: the roll ends done, nothing merged (versionRollNothing).
const errNothingToRoll = "nothing-to-roll"

func nothingToRollError(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), errNothingToRoll, nil)
}

// ModelLadder is the one place the model aliases live: every
// task starts on Start; a stronger retry (red checks, a repetition trip)
// climbs to Stronger.
type ModelLadder struct {
	Start    string
	Stronger string
}

// WorkflowConfig is captured into each workflow's history when it starts, so
// a config change on a later deploy never changes a running workflow's
// replay.
type WorkflowConfig struct {
	Models      ModelLadder
	MaxSessions int
	// WallClockCap bounds the agent's working time across all sessions of
	// a task; waiting on checks or on a reviewer does not count.
	WallClockCap time.Duration
	// StrongerAfter is how many returns from the same stage keep the
	// model; the next takes the stronger rung (limits.stronger_after).
	StrongerAfter int
	// PolicyVersion is the configuration version the task started under,
	// whose tree its stages read.
	PolicyVersion int64
	// Stages are the stages the task runs, Task's.
	Stages []policy.Stage
	// Task is TaskConfig's answer; zero before it.
	Task TaskConfig
}

// TaskConfig is what the task's process in its pinned version makes of it:
// the track it runs on, the class and the session mode that choose its
// program, the stages, the merge queue, the dependency wait and the plan
// track's shape.
type TaskConfig struct {
	Process      string
	Track        string
	Class        string
	Session      string
	Stages       []policy.Stage
	Queue        string
	Dependencies *policy.Dependencies
	PlanShape    *policy.PlanShape
	// AgentTime and CheckIn are policy.Document.TimeOf's answer for the
	// task's class, process and project; zero for a run from before this
	// resolution existed, which keeps WorkflowConfig.WallClockCap and the
	// session's own policy limits.
	AgentTime time.Duration
	CheckIn   time.Duration
	// PlanSessionTime is the agent time of each planner session, the plan
	// track's (policy.PlanTrack.SessionTime).
	PlanSessionTime time.Duration
	// ChecksBound is the checks wait's bound for the task's repository
	// (policy.Tree.ChecksBound), which its timeout follows; zero for a run
	// from before versionChecksWait.
	ChecksBound time.Duration
	// ClassModels are the aliases the task's class may call, the version
	// the call pinned; a provider-limit hold reads them at pin 0, the
	// version in force, to learn whether the class's model moved
	// (LimitResume). A run from before the provider-freeze change decodes
	// none, which names no model as moved.
	ClassModels []string `json:",omitempty"`
	// SupervisorTimeout is the pinned limits.supervisor_timeout, which the
	// checks wait's timeout leaves the gate supervisor after its trip.
	SupervisorTimeout time.Duration
	// Stronger: the project's file sets model: stronger and this is a
	// coding card (Session code); the card's first session runs on
	// WorkflowConfig.Models.Stronger instead of Models.Start. A run from
	// before this field existed decodes it false. The planner and report
	// sessions keep their own rung.
	Stronger bool
	// StrongerAfter overrides WorkflowConfig's for the task when above 0:
	// 1 for a medium or large card (roadmap 222, item 5)
	StrongerAfter int
	// NoAudit: the task's project does not switch the audit on,
	// so the audit stage is skipped at its turn and starts nothing
	// beside the checks.
	NoAudit bool
	// Sessions overrides WorkflowConfig.MaxSessions for the task when
	// above 0: groupRevertSessions for a group revert's agent card. A run
	// from before it decodes 0.
	Sessions int
}

// SessionOutcome is how one RunSession attempt ended; the workflow switches
// on it. redirect, retry_stronger and escalate are the supervisor's
// verdicts (architecture 6.6); needs_info is the agent's
// request_info, missing_tool its request_tool.
type SessionOutcome string

const (
	OutcomePushed        SessionOutcome = "pushed"
	OutcomeNoPush        SessionOutcome = "no_push"
	OutcomeRedirect      SessionOutcome = "redirect"
	OutcomeRetryStronger SessionOutcome = "retry_stronger"
	OutcomeEscalate      SessionOutcome = "escalate"
	OutcomeWallClock     SessionOutcome = "wall_clock"
	OutcomeNeedsInfo     SessionOutcome = "needs_info"
	OutcomeMissingTool   SessionOutcome = "missing_tool"
	// OutcomeProviderRefused: the model provider refused the session's
	// first call and every one after; the session never
	// worked, so it is no attempt.
	OutcomeProviderRefused SessionOutcome = "provider_refused"
	// OutcomeDayCap: the gateway refused a model call of the session at
	// the day cap (SessionResult.Capped), which resets when the UTC day
	// turns.
	OutcomeDayCap SessionOutcome = "day_cap"
	// OutcomeNotStarted: the session's pod never left Pending within its
	// start's wait (Summary says on what): no session ran.
	OutcomeNotStarted SessionOutcome = "not_started"
	// OutcomeCheckinHuman: the check-in at the session's start ended on
	// only a human can act (CheckIn carries the reason and its kind); no
	// conversation ran, so the session spent nothing and is no attempt.
	OutcomeCheckinHuman SessionOutcome = "checkin_human"
	// OutcomeCheckinDropped: the check-in dropped every finding against
	// evidence (CheckIn carries the verdicts); the round verifies again
	// instead of buying a session.
	OutcomeCheckinDropped SessionOutcome = "checkin_dropped"
	// OutcomeReplan: the check-in or a person stopped the session for the
	// card's replan (Replan carries the text for the planner); its work is
	// pushed and kept.
	OutcomeReplan SessionOutcome = "replan"
	// OutcomeClosed: the check-in closed the card, because it needs no
	// change (Reason says why); the session changed nothing.
	OutcomeClosed SessionOutcome = "closed"
	// OutcomeHeld: a human's hold stopped the session (Reason says whose
	// and why); its work is pushed and kept, Commit its head.
	OutcomeHeld SessionOutcome = "held"
	// OutcomePlatformKilled: the cluster ended the session (Death names
	// how): no session's own fault.
	OutcomePlatformKilled SessionOutcome = "platform_killed"
)

// closedNoChange opens the reason of a card the check-in closed, because
// it needs no change.
const closedNoChange = "the check-in found nothing to change: "

// StepProviderRefused is the timeline step of a task waiting on the model
// provider after a refused session.
const StepProviderRefused = "provider_refused"

// ProviderWait is a provider_refused session's wait: the provider's
// status and the worker's message. Until and Words carry a named limit's
// reset (versionProviderFreeze): the moment the provider lifts the limit
// and its words, both empty for a refusal the ladder answers.
type ProviderWait struct {
	Status  int
	Reason  string
	Backoff time.Duration
	Until   time.Time `json:",omitzero"`
	Words   string    `json:",omitempty"`
}

// SessionAnswerInput asks whether the session that began at Since got a
// model answer; the rest is its record.
type SessionAnswerInput struct {
	TaskID, SessionID, Model string
	Attempt                  int
	Since                    time.Time
}

// SessionInput is one attempt: StartRef is the commit the worker starts
// from (empty = the task's base SHA).
type SessionInput struct {
	TaskID  string
	Attempt int
	// Sessions is the cap Attempt counts against: the session limit and
	// the attempts human answers granted
	Sessions int
	Model    string
	Findings []string
	// Answers are every human answer to the task's escalations, newest
	// first.
	Answers []string
	// PosterInfo is what the issue's author answered the card's
	// information requests, the answers the screening passed, oldest first.
	PosterInfo []string
	// AnswerComments are the comments PosterInfo came in, whose images
	// the brief describes.
	AnswerComments  []int64 `json:",omitempty"`
	StartRef        string
	ParentSessionID string
	// ParentStop, ParentOutcome and ParentTrip are how the parent session
	// ended: its SessionResult's Summary cut at carryStopBytes, its Outcome
	// and its Trip; the working state copied from its record names them.
	// All "" for a first session.
	ParentStop    string         `json:",omitempty"`
	ParentOutcome SessionOutcome `json:",omitempty"`
	ParentTrip    string         `json:",omitempty"`
	// ParentDeadEnd is the parent's SessionResult.DeadEnd: its todo list
	// comes labelled as the dead end's.
	ParentDeadEnd bool `json:",omitempty"`
	// PolicyVersion is WorkflowConfig.PolicyVersion: the session reads
	// its limits from it; 0 (a workflow from before the pin) reads the
	// version in force.
	PolicyVersion int64
	// AgentTime is the card's whole agent time, its class's sized by the
	// card's size and with what was added to it (versionSessionTime);
	// CheckIn is TaskConfig's. Zero falls back to the pinned policy's
	// limits.
	AgentTime time.Duration
	CheckIn   time.Duration
	// CheckInAsk is the check-in the workflow asks of the session's
	// start; nil: none runs.
	CheckInAsk *CheckInAsk
	// LastGates are the gates of the round that sent the session back to
	// the agent; nil before any round gated. The in-session check-in
	// reads them beside the trip.
	LastGates *GateResults `json:",omitempty"`
	// Handover is the note the session's brief opens with (a mid-session
	// handover); "" for the plain brief.
	Handover string `json:",omitempty"`
	// CheckinExtra is the time the workflow added to the session's activity
	// beside its own, for the check-in that opens it (versionCheckinClock).
	CheckinExtra time.Duration `json:",omitempty"`
	// RoomExtra is the time the workflow added to the session's activity
	// for raises of the card's agent time during the session, 5 sessions'
	// worth (versionRoomWindow). TimeAdded, set with it, is the agent time
	// added to the card's cap when the session was scheduled: a raise past
	// it, one before the session's start too, lengthens the session.
	RoomExtra time.Duration `json:",omitempty"`
	TimeAdded time.Duration `json:",omitempty"`
	// Remaining is the agent time the card had left when the session was
	// scheduled, set with CheckinExtra or RoomExtra, and always under
	// versionRunningClock: the session's own time ends there, less what an
	// earlier attempt's session ran, and the check-in's time and the raises
	// come after it.
	Remaining time.Duration `json:",omitempty"`
	// HoldStop: the run handles OutcomeHeld, so a human's hold stops the
	// session (versionHoldStop); a run from before it leaves the session
	// to its end.
	HoldStop bool `json:",omitempty"`
	// Close: the run handles OutcomeClosed, so the check-in may close a
	// card that needs no change (versionSessionClose).
	Close bool `json:",omitempty"`
	// RoomWaited: the workflow waited for room in its own step before this
	// activity (versionRoomStep), so the session claims that room and fails
	// with errRoomLost when it is gone; a run from before it waits itself.
	RoomWaited bool `json:",omitempty"`
}

type SessionResult struct {
	// Model is the alias the session ended on: the stronger one after an
	// in-session climb (roadmap 222, item 5)
	Model     string
	Outcome   SessionOutcome
	SessionID string
	Commit    string // pushed; for a supervisor stop, the work in progress
	Summary   string
	Findings  []string
	// LastMessage is the agent's last message, cut at maxHandoverMessage, ""
	// when it said none; the next session is told it beside the stop reason.
	LastMessage string
	// Reason is the supervisor's escalation reason with the progress
	// digest's summary, for the issue; Choices the answers the agent
	// offered with its own escalation, Kind the kind of the case an
	// escalate outcome's Reason opens.
	Reason  string
	Choices []string
	// Asked are the typed facts of the agent's escalation or request for
	// information, which its case keeps.
	Asked *AskFacts `json:",omitempty"`
	Kind  CaseKind  `json:",omitempty"`
	// OverBound is the push the card's line bound refused, which a run
	// from before versionTrackOnce replays; nothing sets it now.
	OverBound json.RawMessage `json:",omitempty"`
	// CheckIn is the check-in that ran at the session's start; nil when
	// none ran. The workflow records its steps from it.
	CheckIn *CheckInOutcome `json:",omitempty"`
	// Trip is the TripKind the supervisor stopped the session on, loop for
	// the provider's refusal of repeated calls too, "" for none.
	Trip string
	// DeadEnd: a check-in model judged the session's approach wrong and it
	// stopped on redirect or retry_stronger; a fixed rule's stop is none.
	DeadEnd bool `json:",omitempty"`
	// Status is the provider's HTTP status of a provider_refused session.
	Status int `json:",omitempty"`
	// Until and Words are a named limit's reset and the provider's words
	// (versionProviderFreeze): the hold waits to Until, and zero keeps
	// today's ladder.
	Until time.Time `json:",omitzero"`
	Words string    `json:",omitempty"`
	// StartFailed: the session's pod could not start, on a cause no
	// session fixes (Outcome escalate). No agent ran, so the session took
	// no agent time and made no model call.
	StartFailed bool `json:",omitempty"`
	// Capped is the refusal of the cap that stopped the session, at any cap.
	Capped *CapRefusal `json:",omitempty"`
	// Started is when the session began, its pod's first start for a
	// session reattached after a restart: the since of its answer read.
	Started time.Time `json:",omitzero"`
	// Tool and Need are a missing_tool session's request_tool.
	Tool string `json:",omitempty"`
	Need string `json:",omitempty"`
	// Replan is a replan session's text for the planner (replanText).
	Replan string `json:",omitempty"`
	// Death is how the session's pod ended when it ended without a push or
	// on a stop factoryd did not send, nil for none.
	Death *DeathRecord `json:"death,omitempty"`
}

type PullRequest struct {
	Number int64
	URL    string
}

// RunState is where a task stands when a run starts (Reconcile).
type RunState struct {
	Skip        bool // already done or failed, or a human-lane task: nothing to run
	Status      string
	PR          PullRequest // the task's open pull request, adopted by the run
	Head        string      // its head commit; with no pull request, the task branch's head past the base (versionWipStart)
	Unfinished  bool        // Head is an interim push's work in progress, which no gate judges (versionWipStart)
	Merged      bool        // the task's pull request merged
	PRClosed    bool        // the task's pull request closed without merge
	IssueClosed bool
	// Findings are the trusted change requests signalled after the last
	// session began and never taken up: a run that died between the
	// signal and its next session starts one with them.
	Findings []string
	Usage    TaskUsage // what earlier runs used of the caps and were granted
	// Size is the card's size a run from before versionTrackOnce replays.
	Size string
	// TrackOpen: the card's filer named no track, and the track step
	// decides it before the first session.
	TrackOpen bool
	// Answers are the human's answers to the task's escalations rebuilt
	// from the intake events, newest first, and Question the
	// question of its last escalation, which a healed run asks again with
	// its Choices.
	Answers  []string
	Question string
	Choices  []string
	// InfoRequest is the comment of the task's last information request
	// and InfoRequestedAt its time, PosterInfo the answers to them, oldest
	// first: a healed run waiting on the issue's author
	// waits on, for what is left of the 14 days.
	InfoRequest     int64
	InfoRequestedAt time.Time
	PosterInfo      []string
	AnswerComments  []int64 // the comment of each of PosterInfo
	// InfoAnswered: an answer to the last information request is among
	// PosterInfo already; the healed run resumes without waiting.
	InfoAnswered bool
	// Report: the task is a report session's, no stage.
	Report bool
	// Standing is the issue author's (Task.Standing), for a stage's when.
	Standing string
	// Screening: the human the task waits on answers its screening's
	// suspect verdict; ScreeningAnswered: one did, before the run ended.
	Screening, ScreeningAnswered bool
	// ScreeningPassed: the card's own screening recorded a clear verdict,
	// or a person let its suspect screening run (its alert judged noise).
	ScreeningPassed bool
	// Stronger: a report task that runs on the stronger rung (the
	// screening).
	Stronger bool
	// The stage memory the timeline kept: each stage's
	// returns to the agent, every finding sent there (or to the card at a
	// cap) tagged with stage and round, the model reviews oldest first,
	// and the last round.
	Returns map[string]int
	History []string
	Reviews []Review
	Round   int
	// CheckinVerdicts: every check-in's verdicts in timeline order (plan
	// D), the priors its guards read, rebuilt as the reviews' are.
	CheckinVerdicts []map[string]CheckVerdict
	// Roll: a roll task, whose commit RollCommit writes.
	Roll bool
	// FactoryPR: the task's card of a pull request factoryd opened outside
	// any card's workflow (roadmap 187): its run verifies that pull request,
	// it opens none of its own.
	FactoryPR bool
	// Bump: a card of a run of a routine of pass update (SourceBump), a
	// FactoryPR card: a red check of its pull request runs once more on
	// each head, and still red there it closes the card (bumpRed).
	Bump bool
	// Climbed: a session's findings went to the agent with the stronger
	// rung (retry_stronger).
	Climbed bool
	// DepStarted: a human started the card despite a dependency that ended
	// failed or closed (stepDepsStarted), with the reason.
	DepStarted string
	// Cap is the reason of the task's last escalation when a cap stopped it
	// and the card resumes on its own, CapUntil the turn of that cap's
	// period after the escalation: a healed run waits on.
	// The names of the JSON keys are those of the day cap's wait.
	Cap      string    `json:"DayCap"`
	CapUntil time.Time `json:"DayCapUntil,omitzero"`
	// CapDecision is the decision of the cap Cap waits on (FactCapResumes),
	// "" for none.
	CapDecision string `json:"CapDecision,omitempty"`
	// Ask is the stop the run's last ask is, as its case names it
	// (StopOfCase), none for a card with no ask.
	Ask Stop `json:"Ask"`
	// Source is the task row's arrival (alert-precheck, roadmap 181 item
	// 3.12): an alert card checks its alert still fires before its first
	// model call.
	Source string
	// PlanCard: the task is its key's card in its parent plan
	// (Task.PlanCard), a successor's too, so its cut goes to that plan.
	PlanCard bool
	// Park is the task's latest park on an image (image_parks), nil for
	// none: a healed run of a card in waiting-image waits on in it.
	Park *ImagePark `json:",omitempty"`
	// CheckinMark is the mark of the card's newest check-in stop its cases
	// keep (versionCheckinMark), nil for none.
	CheckinMark *CheckinStopMark `json:",omitempty"`
	// ClosingFinal and ClosingReason are the end a card at closing stored
	// with its move there: the restarted run finishes with it.
	ClosingFinal  string `json:",omitempty"`
	ClosingReason string `json:",omitempty"`
}

// answers are PosterInfo and the comment of each: a state from before
// the comments, which a replay reads, names 0 for each, so the two stay
// aligned.
func (st RunState) answers() ([]string, []int64) {
	return st.PosterInfo, append(slices.Clone(st.AnswerComments), make([]int64, max(0, len(st.PosterInfo)-len(st.AnswerComments)))...)
}

// closingEnd is the end a run restarted at closing finishes with: the one
// stored with the move there, or a failure for a card that stores none.
func (st RunState) closingEnd() (final, reason string) {
	if st.ClosingFinal == "" {
		return "failed", "completion resumed after an interrupted run"
	}
	return st.ClosingFinal, st.ClosingReason
}

// ChecksState is WaitChecks' verdict on the PR head's combined status.
type ChecksState string

const (
	ChecksSuccess ChecksState = "success"
	ChecksFailure ChecksState = "failure"
	ChecksTimeout ChecksState = "timeout"
	// ChecksPending is HeadChecks' answer for a head whose checks have
	// not settled (still running, or none reported yet): not red — the
	// approval stage waits their conclusion out.
	ChecksPending ChecksState = "pending"
	// ChecksNoRun is the checks stage's wait's answer for a head no check
	// reported on within checksNoRunAfter: Forgejo started no run.
	ChecksNoRun ChecksState = "no_run"
	// ChecksMoved is the checks stage's wait's answer once the pull
	// request's head is no longer the head it waits on: Head names it.
	ChecksMoved ChecksState = "moved"
)

type ChecksResult struct {
	State    ChecksState
	Findings []string
	// Failed is each failed check of a failure, as its finding names it.
	Failed []FailedCheck `json:",omitempty"`
	// NoRunner says the checks are pending because no runner took any of
	// their jobs.
	NoRunner bool `json:",omitempty"`
	// Head is the pull request's head a ChecksMoved names.
	Head string `json:",omitempty"`
}

// FailedCheck is one failed check of a head: the status's name, the last
// lines of its job's log, and OnMain when main's head fails the same check.
type FailedCheck struct {
	Name, Tail string
	OnMain     bool `json:",omitempty"`
}

// sessionGrace is how long past its own supervisor deadline a session may
// take to clean up before Temporal times the activity out.
const sessionGrace = 2 * time.Minute

// TaskWorkflow is a task's whole lifecycle (architecture 5.1, 6.5, 6.6):
// attempts, pull request, checks, review signals, final state.
type TaskWorkflow struct {
	// Config is read once, at the start, into the history.
	Config func() WorkflowConfig
}

func (w TaskWorkflow) Run(ctx workflow.Context, taskID string) (string, error) {
	var cfg WorkflowConfig
	if err := workflow.SideEffect(ctx, func(workflow.Context) any { return w.Config() }).Get(&cfg); err != nil {
		return "", err
	}
	// short activities (Reconcile, SetState, OpenPullRequest, Escalate,
	// ...) talk to Postgres, Forgejo or the cluster; an outage of any of
	// them is retried with capped backoff for up to a day, like finish
	short := workflow.WithActivityOptions(ctx, finishOptions())
	run := taskRun{ctx: ctx, short: short, cfg: cfg, taskID: taskID}
	run.lastRoundFindings = workflow.GetVersion(ctx, "last-round-findings", workflow.DefaultVersion, versionLastRoundFindings)
	run.checkinClock = workflow.GetVersion(ctx, "checkin-clock", workflow.DefaultVersion, versionCheckinClock)
	run.sessionKill = workflow.GetVersion(ctx, "session-kill", workflow.DefaultVersion, versionSessionKill)
	// its value is unused; both bounds at the version, so a history from
	// before the cases change is refused with the version error
	workflow.GetVersion(ctx, "cases", versionCases, versionCases)
	run.auditDraw = workflow.GetVersion(ctx, "audit-draw", workflow.DefaultVersion, versionAuditDraw)
	run.agentDraw = workflow.GetVersion(ctx, "agent-draw", workflow.DefaultVersion, versionAgentDraw)
	run.caseQueue = workflow.GetVersion(ctx, "case-queue", workflow.DefaultVersion, versionCaseQueue)
	run.queueWaits = workflow.GetVersion(ctx, "queue-waits", workflow.DefaultVersion, versionQueueWaits)
	run.checksWait = workflow.GetVersion(ctx, "checks-wait", workflow.DefaultVersion, versionChecksWait)
	run.upstreamCopy = workflow.GetVersion(ctx, "upstream-copy", workflow.DefaultVersion, versionUpstreamPass)
	workflow.GetVersion(ctx, "checkin-judgment", versionCheckinJudgment, versionCheckinJudgment)
	run.surge = workflow.GetVersion(ctx, "surge-resume", workflow.DefaultVersion, versionSurgeResume)
	run.wipStart = workflow.GetVersion(ctx, "wip-start", workflow.DefaultVersion, versionWipStart)
	run.autoMovedHead = workflow.GetVersion(ctx, "auto-moved-head", workflow.DefaultVersion, versionAutoMovedHead)
	run.checkinDecision = workflow.GetVersion(ctx, "checkin-decision", workflow.DefaultVersion, versionCheckinDecision)
	run.providerFreeze = workflow.GetVersion(ctx, "provider-freeze", workflow.DefaultVersion, versionProviderFreeze)
	run.noTypedSuccessor = workflow.GetVersion(ctx, "no-typed-successor", workflow.DefaultVersion, versionNoTypedSuccessor)
	run.retryPressDrop = workflow.GetVersion(ctx, "retry-press-drop", workflow.DefaultVersion, versionRetryPressDrop)
	run.humanWaitQueue = workflow.GetVersion(ctx, "human-wait-queue", workflow.DefaultVersion, versionHumanWaitQueue)
	run.roomWindow = workflow.GetVersion(ctx, "room-window", workflow.DefaultVersion, versionRoomWindow)
	run.holdStop = workflow.GetVersion(ctx, "hold-stop", workflow.DefaultVersion, versionHoldStop)
	run.sessionClose = workflow.GetVersion(ctx, "session-close", workflow.DefaultVersion, versionSessionClose)
	run.runningClock = workflow.GetVersion(ctx, "running-clock", workflow.DefaultVersion, versionRunningClock)
	run.roomStep = workflow.GetVersion(ctx, "room-step", workflow.DefaultVersion, versionRoomStep)
	run.factoryPRUnbound = workflow.GetVersion(ctx, "factory-pr-unbound", workflow.DefaultVersion, versionFactoryPRUnbound)
	run.checksFollow = workflow.GetVersion(ctx, "checks-follow", workflow.DefaultVersion, versionChecksFollow)
	run.trackOnce = workflow.GetVersion(ctx, "track-once", workflow.DefaultVersion, versionTrackOnce)
	run.planSessionTime = workflow.GetVersion(ctx, "plan-session-time", workflow.DefaultVersion, versionPlanSessionTime)
	// their values are unused; both bounds at the drained version, so only a
	// history that carries the marker runs on
	workflow.GetVersion(ctx, "typed-ask", versionTypedAsk, versionTypedAsk)
	workflow.GetVersion(ctx, "blind-proofs", 1, 1)
	final, err := run.program()
	run.endTrips()
	drainSignals(ctx)
	return final, err
}

// program runs the task's program, chosen by its class's session mode: code
// the lifecycle, report the lifecycle's write-up (report), plan the plan
// loop.
func (t *taskRun) program() (string, error) {
	var tc TaskConfig
	if err := workflow.ExecuteActivity(t.short, ActivityTaskConfig, t.taskID, t.cfg.PolicyVersion).Get(t.ctx, &tc); err != nil {
		return t.finish("failed", "task config: "+errMessage(err))
	}
	t.cfg.Task, t.cfg.Stages = tc, tc.Stages
	if tc.AgentTime != 0 {
		t.cfg.WallClockCap = tc.AgentTime
	}
	if tc.Sessions != 0 {
		t.cfg.MaxSessions = tc.Sessions
	}
	switch tc.Session {
	case policy.SessionCode, policy.SessionReport:
		return t.lifecycle()
	case policy.SessionPlan:
		return t.planLoop()
	}
	return t.finish("failed", fmt.Sprintf("session %s is not built yet", tc.Session))
}

// isReport tells a report task's run by its session mode.
func (t *taskRun) isReport() bool {
	return t.cfg.Task.Session == policy.SessionReport
}

// drainSignals drops the signals still pending when the run has decided
// (the bot merge's own pr_merged, the issue's close): they change nothing
// now. ReceiveAsync adds no command, so replay is unaffected.
func drainSignals(ctx workflow.Context) {
	for _, name := range []string{SignalPRMerged, SignalPRClosed, SignalChangesRequested, SignalIssueClosed, SignalHumanComment, SignalApproved, SignalGateBound, SignalPosterComment, SignalRollFolded, SignalDepEnded, SignalQueueTurn,
		SignalSlotFree, SignalPlanAnswered, SignalAnswerWhole, SignalImageReady, SignalToPlan, SignalCompanionLanded, SignalPolicyLoaded, SignalCaseResolved, SignalCaseFaced,
		SignalHeld, SignalProviderRetry, SignalStaleNudge} {
		for workflow.GetSignalChannel(ctx, name).ReceiveAsync(nil) {
		}
	}
}

// Workflow versions. A running workflow can wait days for its reviewer, so
// every change to the command sequence TaskWorkflow issues must be gated
// with workflow.GetVersion: add a version constant, branch on it, and keep
// the old branch until no workflow started before the change is still
// running (temporal workflow list --query 'ExecutionStatus="Running"').
const (
	// versionCases (change id "cases"): every stop opens its case through
	// OpenTrip, whose rung 0 may resolve it in place, and the wait takes the
	// case's resolution from case_resolved, a plain comment being a
	// continue. The run acts on it after the wait: a successor closes the
	// card into one, a handover sets the model, and a re-verification takes
	// the head through the gates with no session. A draw is the row's, so
	// an answer buys no session or agent time of its own, at a cap or after
	// a session, in the card loop and the plan loop alike, and the loop
	// reads the caps again. A wait that ends on its
	// own withdraws its case, and a dependency that failed with no
	// replacement is a trip. Its minimum is this version: a history from
	// before is refused with the version error.
	versionCases workflow.Version = 1
	// versionQueueWaits (change id "queue-waits"): a card in a project's
	// merge queue leaves it when its approval waits for a human, and an
	// approval takes a turn again before the merge: main merged in, the
	// merge on the approval when main's new commits share no file with the
	// pull request, else the checks on the new head and a new request. A
	// run from before holds its entry through the approval wait and the
	// merge.
	versionQueueWaits workflow.Version = 1
	// versionHumanWaitQueue (change id "human-wait-queue"): every wait for
	// a human leaves the merge queue, a gate's stop as the approval's, and
	// every merge happens at a turn the card holds: a merge after such a
	// wait takes the turn again first (holdTurn), and a gate that asked
	// during the turn's checks takes a new turn before the approval. A run
	// from before holds its turn through a gate's wait, and its approval
	// takes a turn at each approval.
	versionHumanWaitQueue workflow.Version = 1
	// versionChecksWait (change id "checks-wait"): the checks wait's own
	// activity timeout follows its bound, the waits row waits.checks, so
	// the wait outlives it by the supervisor's whole budget. A run from
	// before keeps its recorded 45m + 1m options.
	versionChecksWait workflow.Version = 1
	// versionSurgeResume (change id "surge-resume"): a card back from a
	// wait starts its session through the work bound, AdmitResume: while
	// the bound has room, else it waits queued. A run from before resumes at the bound at once.
	versionSurgeResume workflow.Version = 1
	// versionCheckinClock (change id "checkin-clock"): the time a session's
	// check-in took is no agent time of the card, and a session that opens
	// with a check-in gets the longest check-in a policy allows on top of
	// its own time (SessionInput.CheckinExtra). Read where a session's time
	// is counted and its activity is scheduled. A run from before counts
	// the check-in's time and gives the session no more.
	versionCheckinClock workflow.Version = 1
	// versionSessionKill (change id "session-kill"): a session's death
	// record rides the card's next stops, as a fact of their cases. Read
	// where a session's result is taken. A run from before carries none.
	versionSessionKill workflow.Version = 1
	// versionAuditDraw (change id "audit-draw"): the audit's gap verdict
	// at a cap — the hold-out settlement's findings, which name no writer —
	// buys its session as the factory's own draw, rung 0 against the pool,
	// refused once the pool is empty, when the card asks a human instead.
	// Read where such a verdict buys a session or time. A run from before
	// buys it ungated.
	versionAuditDraw workflow.Version = 1
	// versionAgentDraw (change id "agent-draw"): a change request at a cap
	// that no person wrote, the project agent's REQUEST_CHANGES review as
	// factory-chat, buys its session as rung 2's draw against the pool,
	// refused once the pool is empty, when the grant goes back and the card
	// asks a human, as the audit's draw does. A person's change request
	// keeps the rung 3 draw. Read where such a request buys a session or
	// time. A run from before draws every writer's request at rung 3,
	// unbounded.
	versionAgentDraw workflow.Version = 1
	// versionCaseQueue (change id "case-queue"): a case_resolved of a
	// case the run does not wait on, as a beside question the review
	// asked beside the checks, answered while the run waits on another
	// case (a session cap, a gate's stop), is kept per case and taken
	// when a wait comes to that case — the repeat guard holds the case
	// for its stop — applied as one taken live, its answer counted once.
	// A run from before drops it, and the comment's words alone answer
	// the question.
	versionCaseQueue workflow.Version = 1
	// versionUpstreamCopy (change id "upstream-copy"): before the pull
	// request of a verified head opens, or its stages wait when a factory
	// pull request is open already, what the head adds to the build inputs
	// (CopyUpstreamImages) is copied into the store, so the pull request's
	// image build finds it there; a line the copy cannot make goes to the
	// card as a finding and the run goes on. A run from before copies
	// nothing.
	versionUpstreamCopy workflow.Version = 1
	// versionUpstreamPass (change id "upstream-copy"): the upstream pass
	// (CopyUpstreamHeads) copies the head of every open pull request, so
	// the run makes no copy call.
	versionUpstreamPass workflow.Version = 2
	// versionCheckinJudgment (change id "checkin-judgment"): the check-in
	// moments of a session pay from the project's chat task, the judgment
	// budget, and no card stops for its own check-in share. Its minimum is
	// the version: only a history that carries the marker runs on.
	versionCheckinJudgment workflow.Version = 1
	// versionSizedLeast (change id "sized-least"): the agent time a session
	// needs to start is minSession, or the card's whole agent time when
	// shorter, as the card's size sets it, so a small card whose class gives
	// under 10 minutes starts its first session. Read where it differs from
	// the class's unsized time. A run from before reads that, and such a
	// card asks the agent-time cap before its first session.
	versionSizedLeast workflow.Version = 1
	// versionCardHold (change id "card-hold"): a card in its dependency wait
	// that a human holds (DepState.Hold) stays in the wait with no
	// dependency open, until the hold ends. Read where the wait would end. A
	// run from before starts the card once no dependency is open.
	versionCardHold workflow.Version = 1
	// versionSessionTime (change id "session-time"): a session's own agent
	// time (SessionInput.AgentTime) is the card's whole agent time, sized
	// and with what was added to it, so a session ends at the card's cap
	// and its wall_clock stop is that cap. Read where it differs from the
	// class's unsized time. A run from before gives a session the class's
	// time, at which a large or an extended card's session stops with time
	// of the card left.
	versionSessionTime workflow.Version = 1
	// versionTripModel (change id "trip-model"): a trip of a run that reads
	// a session's opening floor (the lifecycle's, a report's) carries the
	// model its next session opens on, so the stop's facts weigh the floor
	// of that model, a retry_stronger's the stronger rung's. Read where a
	// trip opens. A run from before carries none, and the facts weigh the
	// card's last session's model.
	versionTripModel workflow.Version = 1
	// versionLastRoundFindings (change id "last-round-findings"): at the
	// last round a stage's findings meant for the agent go back to the loop,
	// whose session cap trips a case the rungs judge, as at any earlier
	// round; a red head at the last round no longer opens an approval. Read
	// where findings meet the last round. A run from before puts them on the
	// approval card as capped.
	versionLastRoundFindings workflow.Version = 1
	// versionCaseVerdicts (change id "case-verdicts"): the verdicts a rung
	// gave on a case's findings, which its resolution carries, join the
	// run's check-in verdicts when the resolution is taken, as a session's
	// check-in's do: the next review reads a dropped finding as dropped.
	// Read where a resolution carrying verdicts is taken. A run from before
	// takes none.
	versionCaseVerdicts workflow.Version = 1
	// versionCheckinPriors (change id "checkin-priors"): a finding's priors
	// are counted by its finding id, the key the review's findings carry,
	// so a re-raise that differs in case or white space still counts. Read
	// where the check-in's ask is built. A run from before counts by exact
	// text.
	versionCheckinPriors workflow.Version = 1
	// versionCaseFaced (change id "case-faced"): the run learns the comment
	// of a face from the case_faced signal and counts the human's replies
	// after it as it does after a trip's own comment. Read where the
	// signal is taken with a comment (takeFaced), never at the start of a
	// wait, so a run that waited on a case before the change takes it as
	// well. No history from before holds such a signal.
	versionCaseFaced workflow.Version = 1
	// versionEnsureIssueClose (change id "ensure-issue-close"): a close that
	// is pending when the run's issue step refuses its card, a row that
	// never got an issue, ends the card as the close decides it, not
	// failed. Read where that step fails. A run from before ends it failed.
	versionEnsureIssueClose workflow.Version = 1
	// versionRollNothing (change id "roll-nothing"): a RollCommit that
	// answers nothing to roll, its cut's build main's pins in every image,
	// ends the roll done with that reason and no rollout wait, nothing
	// having merged. Read where RollCommit fails. A run from before ends it
	// failed.
	versionRollNothing workflow.Version = 1
	// versionRollRevert (change id "roll-revert"): a rollout the wall-clock
	// cap passes unconfirmed, and one a watch time finds failing, is
	// reverted by a pull request, and the roll ends failed naming it. Read
	// where the rollout wait answers. A run from before ends it failed
	// without a revert and watches nothing.
	versionRollRevert workflow.Version = 1
	// versionChecksFollow (change id "checks-follow"): the checks stage's
	// wait answers a head no check reported on within checksNoRunAfter
	// (ChecksNoRun), which the stage fires once more with an empty commit,
	// and a pull request whose head moved (ChecksMoved), which the stage
	// takes as a moved head (movedPast). Read where the stage calls
	// WaitChecks. A run from before waits on its head to the bound.
	versionChecksFollow workflow.Version = 1
	// versionTrackOnce (change id "track-once"): the filer decides a
	// card's track, the track step (DecideTrack) decides it for a card
	// filed with none, and the card size is gone with its agent time, its
	// push rule and its merge gate check. A run from before replays its
	// sizing (ActivitySizeCard) and its size's agent time, and its session
	// or gate refused over the line bound as it was.
	versionTrackOnce workflow.Version = 1
	// versionPlanSessionTime (change id "plan-session-time"): each session
	// of a planning run gets the plan track's session time, and the card's
	// remaining agent time cuts none of them; the run's window holds
	// policy.PlanRunSessions of them. A run from before shares the card's
	// remaining agent time among its sessions.
	versionPlanSessionTime workflow.Version = 1
	// versionFoldBeforeMerge (change id "fold-before-merge"): a roll reads
	// the images folded into it before each merge, on the merge rule auto
	// as at a human's approval, and cuts again instead of merging the head
	// its gates judged. Read in mergeAtTurn. A run from before merges that
	// head and leaves the fold to the next roll.
	versionFoldBeforeMerge workflow.Version = 1
	// versionApprovalReverify (change id "approval-reverify"): the approval
	// wait takes the answer "Check the work again" (ActReverify) and runs
	// the gates again from the first stage on its head. Read in
	// awaitApproval. A run from before leaves the answer unread.
	versionApprovalReverify workflow.Version = 1
	// versionSessionClose (change id "session-close"): a session asks its
	// check-in to offer close (SessionInput.Close), and a session the
	// check-in closes ends the card closed (OutcomeClosed). A run from
	// before offers no close.
	versionSessionClose workflow.Version = 1
	// versionCaseHeld (change id "case-held"): a wait on a case whose face
	// it does not know keeps each reply newer than every question, after it
	// read the face from the store (CaseState), so a lost or late case_faced
	// costs nothing once a human replies; the kept replies are taken once
	// the face is known, and filed or recorded when the wait ends. A wait
	// that ends with no answer of its case ends the case (a change request,
	// the run's end, the switch to the planner), and so does a gate beside
	// the checks whose ask rung 1 holds when the head goes back or the run
	// ends: no rung faces a stop the run left. A resolution that carries no
	// comment keys its answer by its case, so the next one's is no copy of
	// it. Read where each first runs (caseHeld): a run from before reads it
	// first where a wait on a case ended, and keeps its case after its
	// waits.
	versionCaseHeld workflow.Version = 1
	// versionPlanCaseHeld (change id "plan-case-held"): the plan loop's wait
	// that ends with no answer of its case (a writer's comment, the plan's
	// questions answered, the cap's own end, the run's end) ends the case,
	// as awaitAnswer's does: no rung faces a stop the loop left. Read where
	// such a wait ended (leavePlanWait). A run from before keeps the case.
	versionPlanCaseHeld workflow.Version = 1
	// versionCheckinMark (change id "checkin-mark"): a check-in stop's mark
	// rides its trip into its case's facts, and a new run starts from the
	// mark of the card's newest check-in stop case, so a stop repeated after
	// a restart is asked as the run that stopped first would ask it. Read
	// where a stop's mark is kept and where a restored one is taken. A run
	// from before keeps the mark in its memory alone.
	versionCheckinMark workflow.Version = 1
	// versionWipStart (change id "wip-start"): a session that pushed and
	// ended without a verdict (no_push, redirect, retry_stronger,
	// provider_refused, day_cap) hands its head to the next
	// session as its start, and a healed card with no pull request starts
	// its first session from the branch's head. A run from before starts
	// each from the base.
	versionWipStart workflow.Version = 1
	// versionClosingIntent (change id "closing-intent", read only by a
	// report card restarted at closing): the card finishes with the end
	// stored with its move to closing. A run from before runs the report,
	// whose move to running the closing card refuses.
	versionClosingIntent workflow.Version = 1
	// versionReportEscalate (change id "report-escalate", read at a report
	// run's gate escalation): the gate supervisor's stop asks the human,
	// whose answer runs the report again. A run from before fails the card
	// with the escalation.
	versionReportEscalate workflow.Version = 1
	// versionReportOpenStop (change id "report-open-stop", read only by a
	// report card restarted while its stop's case is open): the run waits
	// on that case and runs the report once it resolves, or at a cap's own
	// end. A run from before runs the report at once.
	versionReportOpenStop workflow.Version = 1
	// versionAutoMovedHead (change id "auto-moved-head"): a head that moved
	// past its gates, whoever moved it (the merge gate's update, the merge
	// queue's sync, a push), merges after its checks alone only when its
	// change set equals the one stored when the gates passed (ChangeSet,
	// movedPast); any other goes through every gate again, on every merge
	// rule and every path that merges. The gates pass only when every stage
	// passed on one head: a head the checks' re-run finds before then with
	// another change set, and one the review or the audit finds the pull
	// request on, starts every stage again from the first, and so does a
	// head the policy gate finds. Every restart counts toward
	// maxHeadHolds over the run (hold); past it the card waits for a human
	// instead of failing. Before, the merge rule auto asked a human to
	// approve the old head, the approval rule asked again with the old
	// head's verdicts, the queue's sync took any head as main's merge, the
	// checks' re-run kept any head it found for the stages left, and the
	// policy gate's hold ran only the checks and the policy gate on it.
	versionAutoMovedHead workflow.Version = 1
	// versionCheckinDecision (change id "checkin-decision"): the check-in's
	// moments answer with the rungs' action names — a message folded into
	// a continue that carries its guidance, the human ask became hand_up
	// and the dropped-all reverify — so the run reads a moment's decision
	// at one place (momentDecision). A run from before the change carries
	// the old names, whose handover — the one decision the run acts on —
	// kept its value, so its steps record the same.
	versionCheckinDecision workflow.Version = 1
	// versionProviderFreeze (change id "provider-freeze"): a session the
	// provider refused with a named reset holds a provider-limit wait to
	// the reset instead of walking the retry ladder — no ladder climb, no
	// attempt, no session-cap burn, and no count toward the six-refusal
	// escalation. A run from before the change replays the ladder as it
	// was, and a refusal with no reset keeps it.
	versionProviderFreeze workflow.Version = 1
	// versionNoTypedSuccessor (change id "no-typed-successor"): a typed
	// answer that names the successor exit continues the card; the
	// successor is an answer of the case's face. A run from before closes
	// the card into its successor on that answer, as it did.
	versionNoTypedSuccessor workflow.Version = 1
	// versionRetryPressDrop (change id "retry-press-drop"): a session's
	// start drops the retry switch's presses signalled before it, whose
	// probe that session is, so none is left to end a later provider-limit
	// wait at once. A run from before keeps them for its next wait.
	versionRetryPressDrop workflow.Version = 1
	// versionSuccessorReplansItsPlan (change id
	// "successor-replans-its-plan", read at the cut of a plan card's
	// successor): the successor goes back to its plan through ReplanChild,
	// as the plan card it carries on would, and ends closed. A run from
	// before turns the successor plan-track.
	versionSuccessorReplansItsPlan workflow.Version = 1
	// versionSuccessorIsItsKeysCard (change id
	// "successor-is-its-keys-card", read by a plan card's successor at its
	// merge press and at a session that pushed nothing): the successor is
	// its key's card, so its press runs the criteria gate again as the
	// card's does, and a session of it that pushed nothing runs its proofs
	// at main. A run from before merges on the press and goes on to its
	// next session.
	versionSuccessorIsItsKeysCard workflow.Version = 1
	// versionPlanAnswerGrant (change id "plan-answer-grant", read after a
	// plan loop's wait on a revision's answers that a person ended, at the
	// session cap or out of agent time): the person's answer buys the
	// planner session it asks for as their grant (recordGrant), one more
	// session at the session cap, else the agent time. A wait an ask opened
	// grants nothing. A run from before asks the cap, the answer waiting for
	// a draw.
	versionPlanAnswerGrant workflow.Version = 1
	// versionAskedAgainCase (change id "asked-again-case", read by
	// askedAgainCase where a wait takes a case_faced (takeFaced) or a
	// case_resolved (awaitAnswer, planResolution) of a case that is not the
	// wait's own but whose Again is): the case that asks the wait's question again, as the heal pass
	// opens one, becomes the wait's case, its face the escalation and its
	// resolution the answer. A run from before takes such a face as another
	// case's and queues or drops such a resolution.
	versionAskedAgainCase workflow.Version = 1
	// versionRoomWindow (change id "room-window"): a session's activity
	// window, the planner's too, holds 5 sessions' worth of headroom past
	// the card's agent time left (SessionInput.RoomExtra), so a raise of
	// the card's agent time lengthens the running session; and the run's
	// own grant gives the starts and the agent time the card lacks for one
	// more session's worth at its own average session (SessionRoom), a
	// grant of time alone up to that average. Read where a session is
	// scheduled and where the run grants. A run from before schedules a
	// session with its time left alone, and grants an attempt at the
	// session cap, else agent time, up to a quarter of the card's.
	versionRoomWindow workflow.Version = 1
	// versionHoldStop (change id "hold-stop"): a session carries HoldStop,
	// so a human's hold stops it (OutcomeHeld), which runs no gate: the
	// run gives the session's room back (refund), its push is the next
	// start, and the loop's top parks the card (awaitSlot). The waits a
	// running card holds its slot in, the provider's backoff and its
	// freeze, end on the hold's SignalHeld, and awaitSlot drops the presses
	// no wait read. A held stop counts toward no ask of sessions with no
	// model answer. A run from before runs each session to its end.
	versionHoldStop workflow.Version = 1
	// versionRunningClock (change id "running-clock"): a session's activity,
	// the planner's too, passes the card's agent time left (Remaining,
	// RunPlan's remaining), which its sessions share by the time each ran
	// from its pod running; its window holds sessionWaitBound past it for
	// the waits for a node, for the pods' start and between retries, which
	// spend none of it (the wait for a node is a step of its own from
	// versionRoomStep); and the card is charged the running time the
	// activity's sessions recorded (sessionCharge), the same after a failed
	// activity. A run from before charges the wall time since the
	// activity's schedule.
	versionRunningClock workflow.Version = 1
	// versionRoomStep (change id "room-step"): the wait for a node's room is
	// a step of its own, ActivityAwaitRoom, before each session activity
	// (runSession), so no clock of the card runs in it: the activity's
	// window and bound start when the room is held, and its agent time at
	// its pod. The activity claims the room the step held and fails with
	// errRoomLost when it is gone. A run from before it waits inside the
	// activity.
	versionRoomStep workflow.Version = 1
	// versionThinIssue (change id "thin-issue"): a fresh card a person or
	// the chat filed takes the thin-issue check before its track step, a thin
	// issue's author is asked what a reproduction needs before any session
	// (askThin), and the answer is screened before the track step reads it. A
	// run from before sizes the card at once.
	versionThinIssue workflow.Version = 1
	// versionPlanAnswers (change id "planner-screens-answers"): the plan loop screens
	// the author's answers before its first planner run, the run's own or,
	// in a run that holds none, the healed state's, so the planner reads
	// the passed ones in every path. A run from before gives it what the
	// run passed.
	versionPlanAnswers workflow.Version = 1
	// versionFactoryPRUnbound (change id "factory-pr-unbound"): the card of
	// every pull request factoryd opened, a follow move's and a bump's
	// too, takes no person's replan in its waits. A run from before takes
	// one on a follow card.
	versionFactoryPRUnbound workflow.Version = 1
	// versionExplore (change id "explore", read before a run's first
	// coding session): a direct card without a code memory runs the
	// exploration step first (ActivityExplore). A run from before codes at
	// once.
	versionExplore workflow.Version = 1
	// versionGateAsked (change id "gate-asked", read at the gate
	// supervisor's escalation): the stop's reason holds the diagnosis, and
	// the recommendation and the answer ride as typed facts (GateAsked). A
	// run from before writes them as lines of the reason, as its history
	// holds them, and its case shows no suggestion.
	versionGateAsked workflow.Version = 1
	// versionTypedAsk (change id "typed-ask"): drained, a run reads its
	// state as the code wrote it: the floor's refusal as Funding, and a
	// started-again run's last ask as the kind and the facts of its case
	// (RunState.Ask).
	versionTypedAsk workflow.Version = 1
	// versionBesideCase (change id "beside-case", read where a case's
	// resolution meets an ask beside the checks that holds the case): the
	// resolution answers every such ask, as the store keeps one live case
	// for the stops of one head. A run from before waits for the case's
	// resolution once more at each further ask.
	versionBesideCase workflow.Version = 1
)

// keysCard tells whether the run's card is its key's card in its plan: a
// card the plan filed, or its successor (versionSuccessorIsItsKeysCard).
// It goes last in a branch's condition, so a history that never reaches
// the branch records no marker.
func (t *taskRun) keysCard() bool {
	return t.source == SourcePlan || t.planCard &&
		workflow.GetVersion(t.ctx, "successor-is-its-keys-card", workflow.DefaultVersion, versionSuccessorIsItsKeysCard) >= versionSuccessorIsItsKeysCard
}

// askedAgainCase tells whether case c, not the case the run waits on, asks
// that case's question again, as its Again names it, and so becomes the
// wait's case (versionAskedAgainCase). It goes last in a branch's
// condition, so a history whose signals carry no Again records no marker.
func (t *taskRun) askedAgainCase(c *CaseSignal) bool {
	return t.caseID != 0 && c.CaseID != t.caseID && c.Again == t.caseID &&
		workflow.GetVersion(t.ctx, "asked-again-case", workflow.DefaultVersion, versionAskedAgainCase) >= versionAskedAgainCase
}

// budgetRefused opens the card of a task whose remaining budget cannot
// fund a call: an answer would start an attempt whose first
// call the gateway must refuse, so none is granted.
const BudgetRefused = "the remaining budget cannot fund a call"

// BudgetRefusal reports whether why, a refusal of SessionFunded, is one
// a raise of the budget answers: a cap and a model
// that cannot be priced refuse too, and no raise helps there.
func BudgetRefusal(why string) bool { return strings.HasPrefix(why, BudgetRefused) }

// providerRefusals is how many sessions in a row the provider may refuse
// before a human hears of it, with providerRefused opening the reason.
const (
	providerRefusals = 6
	providerRefused  = "the model provider refused the first call of "
)

// ProviderBackoff is the wait after the nth refusal of the model provider in
// a row: 2 minutes, doubling, at most 30. A card waits it between its
// sessions, the project agent between the calls of its turn.
func ProviderBackoff(n int) time.Duration {
	return min(2*time.Minute<<min(n-1, 4), 30*time.Minute)
}

// minSession is the least agent time a session starts with, or the whole
// agent time when that is shorter: pod start and the first build take one
// to two minutes.
const minSession = 5 * time.Minute

// MaxPosterAttempts caps the attempts the issue author's answers buy.
const MaxPosterAttempts = 2

// infoWait is how long an information request waits for the issue
// author's answer before the issue closes as not reproducible.
const infoWait = 14 * 24 * time.Hour

// answerQuiet and answerMax bound an answer in parts:
// an answer longer than MaxAnswer travels as several comments.
const (
	answerQuiet = 30 * time.Second
	answerMax   = 3 * time.Minute
)

// CheckinStopMark is a check-in stop's state: what a repeated stop
// compares itself against. Tip is the branch's head at the stop: the
// session's own push, else the head it started from. RaisedSessions is
// the console's raise of the sessions; Granted says the stop's answer bought a restart that pushed nothing.
type CheckinStopMark struct {
	Kind, Tip      string
	RaisedSessions int
	Granted        bool
}

// FactCheckinMark is the fact a check-in stop's case keeps its mark under
// (versionCheckinMark).
const FactCheckinMark = "checkin_mark"

type taskRun struct {
	ctx, short        workflow.Context
	cfg               WorkflowConfig
	taskID            string
	lastRoundFindings workflow.Version
	syncedHead        string   // the head the merge queue's last sync made
	judged            []string // the heads a verification took up
	gateFindings      bool     // findings wait for the check-in of the next session (plan D); not rebuilt by Reconcile
	deadFrom          string   // the session that ended without a push and without a check-in (plan E); not rebuilt by Reconcile
	lastGates         GateResults
	checkinVerdicts   []map[string]CheckVerdict // every check-in's verdicts, the priors the guards read
	screened          int                       // how many of posterInfo passed the screening, or need none
	providerFreeze    workflow.Version          // versionProviderFreeze: the provider-limit hold to a named reset
	noTypedSuccessor  workflow.Version          // versionNoTypedSuccessor: a typed successor answer continues
	retryPressDrop    workflow.Version          // versionRetryPressDrop: a session's start drops the presses before it
	// checkedHead is the head whose checks hold for the synced head the
	// cheap turn merges; "" when the merged head's own
	// checks ran
	checkedHead  string
	checkinClock workflow.Version // a session's check-in is no agent time (versionCheckinClock)
	sessionKill  workflow.Version // a death record rides the next stops as a fact (versionSessionKill)
	death        *DeathRecord     // the last session's death record (versionSessionKill)
	floorModel   *string          // the model the next session opens on, whose floor the run reads and a trip carries (versionTripModel)
	// lastCheckinStop is the last check-in stop's mark, what a repeat
	// compares against; zero keeps a run from before
	// the change silent
	lastCheckinStop CheckinStopMark
	// tripMark is the mark the next trip carries into its case's facts
	// (versionCheckinMark), nil for none
	tripMark          *CheckinStopMark
	checkinStop       string           // the check-in spend stop the next trip is (CheckinStop*), "" for any other
	askFacts          *AskFacts        // the typed facts of the next ask, which its case keeps; nil for none
	autoMovedHead     workflow.Version // a moved head merges on its checks only with the gated change set, else every gate (versionAutoMovedHead)
	gatedChange       string           // the change set of the head the gates passed (versionAutoMovedHead)
	heldHeads         []string         // the heads the gates restarted on since the count of holds started, in order (versionAutoMovedHead)
	pastGates         bool             // this pass's gates passed, so a head a re-run of the checks finds is decided by movedPast
	upstreamCopy      workflow.Version // what a verified head adds to the build inputs is copied first (versionUpstreamCopy)
	wipStart          workflow.Version // a dead session's pushed head, and a healed branch's, is the next start (versionWipStart)
	checkinDecision   workflow.Version // the moments' answers come on the rungs' action names (versionCheckinDecision)
	copiedHeads       []string         // the heads whose lines were copied this run, once each
	holds             int              // heads adopted this run
	head              string           // the head the running verification's last stage ran on, which verify returns: the head the loop knows between verifications, which a trip carries
	replanBy          string           // the pending replan's person
	replanNote        string           // the pending replan's note
	planRefused       string           // why the last switch to the plan track was refused (switchToPlan)
	screening         bool             // the card's screening has not passed: no wait takes a replan (screen, screeningWait)
	switched          *programEnd      // the run's end once the card switched to the plan track, which finish returns (switchToPlan)
	gateRuns          map[string]int   // the long gates' runs so far, by activity
	agentTimeBase     time.Duration    // the class's agent time, which the size scales (sizeAgentTime)
	pendingPods       int              // sessions in a row whose pod never started
	unanswered        int              // steps in a row whose session got no model answer
	platformDeaths    []DeathRecord    // the deaths of the sessions in a row the platform ended
	pr                PullRequest
	approvalRequested time.Time      // the current approval request's time
	answers           []string       // the human's answers, newest first
	escalation        int64          // the escalation comment human answers must be newer than
	infoRequest       int64          // the information request comment the author's answers must be newer than
	posterInfo        []string       // the author's answers, oldest first
	answerComments    []int64        // the comment of each of posterInfo
	standing          string         // the issue author's, for a stage's when
	lastRound         bool           // the session that pushed the commit in the stages is the task's last
	round             int            // the stages' pass, from 1
	returns           map[string]int // how often each stage sent findings to the agent
	history           []string       // every finding sent to the agent, tagged with its stage and round
	reviews           []Review       // the model reviews so far, oldest first
	source            string         // the task row's arrival
	planCard          bool           // the task is its key's card in its parent plan (RunState.PlanCard)
	rolling           bool           // a roll task's run: a fold wakes the approval wait
	orphanPR          bool           // the card of a pull request factoryd opened outside a card's workflow: verify opens none
	bump              bool           // a bump card (RunState.Bump)
	bumpRerun         string         // the head the bump card's last re-run of its red checks made
	redHead           string         // the last head whose checks failed
	rerunHead         string         // the head the last RerunChecks made
	// beside are the gates scheduled beside the checks wait, in their
	// stages' order
	beside []*besideRun
	// drops are the DropTrip calls endTrips joins
	drops []workflow.Future
	// answerKeys name each answer this run took, the head of answers,
	// those Reconcile rebuilt following them (insertAnswer); anchors are
	// the escalations and information requests this run asked (answerOf)
	answerKeys []answerKey
	anchors    []anchor
	// planTaken are the answer comments the plan loop took (versionCases):
	// the other copy of one, the webhook's or its case's, is no second
	// answer
	planTaken []int64
	// cases: every stop is a case, and the wait takes its resolution
	// (versionCases). caseID is the case the run waits on, 0 for none.
	// resolution is the one the last wait took, which the waits' callers
	// take (takeResolution). stopFindings are the check-in stop's work
	// state, which a successor chosen at its wait carries. reverify and
	// rerun make the loop take the head through the gates with no session,
	// its checks run again first. nextModel is the model a handover at a
	// gate's wait chose for the next session, "" for none
	auditDraw       workflow.Version
	agentDraw       workflow.Version
	caseQueue       workflow.Version
	caseID          int64
	resolution      *Resolution
	stopFindings    string
	reverify, rerun bool
	nextModel       string
	// resolvedQueue holds the resolutions case_resolved carried for cases
	// this run does not wait on, by their case's id, taken when a wait
	// comes to the case (versionCaseQueue)
	resolvedQueue map[int64]queuedCase
	// inCaseWait: awaitAnswer waits on caseID; kept are the replies it
	// read while it knew no face comment (versionCaseHeld)
	inCaseWait bool
	kept       []TaskSignal
	// changesBy is the writer of the newest drain's change requests, whose
	// session a change request at the cap draws (versionCases): the newest
	// person among them, else the newest writer (drainChanges)
	changesBy string
	// checksWait: the checks wait's own timeout follows its bound
	// (versionChecksWait)
	checksWait workflow.Version
	// checksFollow: the checks stage follows a head with no run or a moved
	// head (versionChecksFollow)
	checksFollow workflow.Version
	// trackOnce: the track decided once, no card size (versionTrackOnce)
	trackOnce workflow.Version
	// planSessionTime: each planning session its own time
	// (versionPlanSessionTime)
	planSessionTime workflow.Version
	// refiredHead is the head the last re-fire of a head with no run made
	// (versionChecksFollow): a second head with no run ends the card
	refiredHead string
	// surge: a resumed card's session passes the work bound
	// (versionSurgeResume)
	surge workflow.Version
	// waitEnded is when the wait of a human ended, the time a resumed card
	// queues by for a slot (versionSurgeResume)
	waitEnded time.Time
	// queueWaits: the approval wait is out of the merge queue
	// (versionQueueWaits)
	queueWaits workflow.Version
	// humanWaitQueue: every wait for a human leaves the merge queue
	// (versionHumanWaitQueue). inTurn: the card holds its project's turn;
	// turnLost: it left the queue for a human, and its merge takes the
	// turn again first (holdTurn)
	humanWaitQueue   workflow.Version
	inTurn, turnLost bool
	// asked is the newest merge ask's input, askedCard the card's lines it
	// held before AutoMerge's, which regate's ask again carries
	asked     ApprovalInput
	askedCard []string
	// roomWindow: a session's window holds raise headroom, and a grant is
	// a session's worth at the card's average (versionRoomWindow)
	roomWindow workflow.Version
	// holdStop: a human's hold stops the session and ends the waits a
	// running card holds its slot in (versionHoldStop)
	holdStop workflow.Version
	// sessionClose: the check-in may close a card that needs no change
	// (versionSessionClose)
	sessionClose workflow.Version
	// runningClock: a session's agent time runs from its pod running, and
	// the card is charged what its sessions ran (versionRunningClock)
	runningClock workflow.Version
	// roomStep: the wait for room is its own step (versionRoomStep)
	roomStep workflow.Version
	// factoryPRUnbound: no factory pull request's card takes a replan
	// (versionFactoryPRUnbound)
	factoryPRUnbound workflow.Version
}

// verdict is how one pushed commit ended: a final state, or the findings
// (and ladder rung) the next attempt starts with.
type verdict struct {
	final, reason string
	findings      []string
	stronger      bool
	// escalate is the gate supervisor's reason for a human as the stop that
	// asks it, with the typed facts of its question (Asked); cancel is the
	// supervisor's cancel of the activity (final failed)
	escalate  Stop
	cancelled bool
	// requested: the findings are a writer's change request, or the
	// hold-out settlement's of a run from before; by is that writer, ""
	// for the settlement's
	requested bool
	by        string
	// moved: the head the gates judged was moved past them; its findings
	// (the moved head's checks) are the checks stage's
	moved bool
	// restage: the merge found the queue head's checks red, and its
	// turn takes it again
	restage bool
	// rerun: a human asked to run a factory pull request's red checks
	// again
	rerun bool
	// reask: a refused switch to the plan track voided the approval
	// request, which is asked again
	reask bool
	// recheck: a companion reached its pin while the approval waited, so
	// the gates read again from the first stage before any merge
	recheck bool
	// head: the head verify's stages ended on, its commit or one a stage
	// adopted past it (taskRun.head)
	head string
	// conflict: the findings are Forgejo's refusal to merge main into the
	// pull request
	conflict bool
	// synced: the turn an approval took merged in main's commits, which
	// change a file of the pull request; head is the head the sync made
	// (versionQueueWaits)
	synced bool
	// wip: the head is an interim push's, which no gate judged; findings
	// is the fact the next session works from, which no check-in judges
	// (versionWipStart)
	wip bool
	// retake: a human answered the merge's stop, whose wait left the
	// merge queue: the merge takes the turn again before it runs again
	// (versionHumanWaitQueue)
	retake bool
}

func (t *taskRun) lifecycle() (string, error) {
	t.agentTimeBase = t.cfg.WallClockCap
	if err := workflow.ExecuteActivity(t.short, ActivityEnsureIssue, t.taskID).Get(t.ctx, nil); err != nil {
		if workflow.GetVersion(t.ctx, "ensure-issue-close", workflow.DefaultVersion, versionEnsureIssueClose) >= versionEnsureIssueClose {
			if final, reason, ok := t.decided(); ok {
				return t.finish(final, reason)
			}
		}
		return t.finish("failed", "ensure issue: "+errMessage(err))
	}
	model := t.cfg.Models.Start
	if t.cfg.Task.Stronger {
		model = t.cfg.Models.Stronger
	}
	t.floorModel = &model
	// findings come from outside the sessions (a verification, a human, the
	// issue's author); own are the newest unpushed session's own lines,
	// which replace an earlier session's. sources names where each of
	// findings came from — the verification, the changes a human or
	// reviewer asked for — for the check-in's ask.
	var findings, own []string
	var sources []string
	var handoverNote string // a mid-session check-in's note, riding the next ask-less brief (plan E)
	var wipLine string      // the newest interim head's refusal among findings (versionWipStart)
	var explored bool       // the run asked for the exploration step (versionExplore)
	setFindings := func(fs []string, from string) {
		findings, sources = fs, slices.Repeat([]string{from}, len(fs))
	}
	addFindings := func(fs []string, from string) {
		findings, sources = append(findings, fs...), append(sources, slices.Repeat([]string{from}, len(fs))...)
	}
	// parent is the last session that left a record; parentStop,
	// parentOutcome and parentTrip say how it ended, for its working state
	startRef, parent := "", ""
	var parentStop, parentTrip string
	var parentOutcome SessionOutcome
	var parentDeadEnd bool
	var u TaskUsage
	reason := "no session produced a result"
	refusals := 0 // provider_refused sessions in a row
	// least is the agent time a session needs to start:
	// minSession, or the card's whole agent time when shorter, as a run
	// from before versionTrackOnce's size sets it (versionSizedLeast); a
	// run from before that reads the class's agent time
	unsized := min(minSession, t.cfg.WallClockCap)
	least := func() time.Duration {
		sized := min(minSession, t.cfg.WallClockCap)
		if sized != unsized && workflow.GetVersion(t.ctx, "sized-least", workflow.DefaultVersion, versionSizedLeast) >= versionSizedLeast {
			return sized
		}
		return unsized
	}
	// apply takes a verification's findings for the next session. A
	// writer's change request with no session left is the human's answer:
	// it buys the session, answered, and what it bought is the writer's
	// draw against the pool: on rung 3 for a person (recordGrant), on rung
	// 2 for the project agent (recordAgentDraw, versionAgentDraw), refused
	// once the pool is empty
	apply := func(v verdict) (answered bool) {
		if v.wip {
			// what the next session was told stays beside the fact, which
			// replaces an earlier interim head's
			if i := slices.Index(findings, wipLine); wipLine != "" && i >= 0 {
				findings = slices.Clone(findings)
				findings[i] = v.findings[0]
			} else {
				addFindings(v.findings, "review")
			}
			wipLine, reason = v.findings[0], v.reason
			return false
		}
		if v.stronger {
			model = t.cfg.Models.Stronger
		}
		from := "review"
		if v.requested {
			from = "changes"
		}
		setFindings(v.findings, from)
		if len(v.findings) > 0 && !v.conflict {
			t.gateFindings = true
		}
		own, reason = nil, v.reason
		if v.requested &&
			(u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() || t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime < least()) {
			before := u
			t.capGrant(&u)
			draw := policy.Draw{Sessions: u.ExtraAttempts - before.ExtraAttempts, AgentTime: u.ExtraTime - before.ExtraTime}
			refused := false
			switch {
			case v.by != "" && (isPerson(v.by) || t.agentDraw < versionAgentDraw):
				t.recordGrant(v.by, draw, u)
			case v.by != "":
				refused = !t.recordAgentDraw(v.by, draw, u)
			case t.auditDraw >= versionAuditDraw:
				refused = !t.recordAuditDraw(draw, u)
			}
			if refused {
				// the pool (or the card) is empty: the grant goes back and
				// the card asks a human
				u = before
				t.recordUsage(u)
				return false
			}
			return true
		}
		return false
	}
	// refund is an attempt, or agent time alone after a session that took
	// no number (u.LastUncounted): what a park on an image gives back for
	// the session that asked for its tool, and a hold for the session it
	// stopped
	refund := func() {
		if u.LastUncounted {
			t.grantTime(&u)
			return
		}
		t.grant(&u)
	}
	// buy is what an answer after a session buys: refund's. A draw is the
	// row's: the slice after a session that took no number alone stays the
	// run's
	buy := func() {
		if u.LastUncounted {
			refund()
		}
	}
	// took acts on the resolution the last wait took (versionCases): a
	// successor closes the card into one with the check-in stop's work
	// state, a close waits for the issue's close Act made, a handover sets
	// the next session's model, a re-verification takes the head through
	// the gates at the loop's top. The rest need nothing more: the raises
	// are the row's, the note is in t.answers
	took := func() (final, why string) {
		res, findings := t.takeResolution(), t.stopFindings
		t.stopFindings = ""
		if res == nil {
			return "", ""
		}
		switch res.Action {
		case ActSuccessor:
			return t.closeIntoSuccessor(findings)
		case ActClose:
			return t.awaitClose()
		case ActHandover:
			model = t.handoverModel(model, res.Args)
		case ActReverify, ActRouteApproval, ActRerunChecks, ActConfirmAudit:
			t.reverify, t.rerun = true, res.Action == ActRerunChecks
		}
		return "", ""
	}
	// held ends every wait for a human of this loop: the task's final state
	// when the wait decided one, else the console's raises are read from
	// the row, the change requests that answered
	// it join the next session's findings (the human's comments are in
	// t.answers) and its resolution is taken (versionCases)
	held := func(final, why string, answer []string) (string, string) {
		t.waitEnded = workflow.Now(t.ctx)
		if final == "" {
			t.readRaise(&u)
			addFindings(answer, "changes")
			if len(answer) > 0 {
				t.gateFindings = true
			}
			return took()
		}
		return final, why
	}
	// unanswered is how many sessions in a row got no model answer;
	// at unansweredSessions of them askUnanswered
	// asks a human, whose answer buys agent time, and counts again
	unanswered := 0
	askUnanswered := func() (final, why string) {
		if unanswered < unansweredSessions {
			return "", ""
		}
		ask := NoAnswerReason(unanswered, reason)
		unanswered = 0
		if final, why := held(t.awaitHuman(ask, nil)); final != "" {
			return final, why
		}
		buy()
		return "", ""
	}
	// verifyAtCap takes the branch's head past the base through verify
	// when no verification judged it: head "" for none.
	verifyAtCap := func() (head string, v verdict, answered bool) {
		if err := workflow.ExecuteActivity(t.short, ActivityBranchHead, t.taskID).Get(t.ctx, &head); err != nil {
			return "", verdict{final: "failed", reason: "branch head: " + errMessage(err)}, false
		}
		if head == "" || slices.Contains(t.judged, head) || head == t.rerunHead || head == t.syncedHead {
			return head, verdict{}, false
		}
		// the cap card, not the approval card, takes the findings
		t.lastRound, startRef = false, head
		if v = t.verify(head); v.final == "" {
			startRef = t.adopted(v, head)
			answered = apply(v)
		}
		return head, v, answered
	}
	// timeCap is the agent-time cap: findings on its head go
	// to the cap card, whose answer buys time. The card asks with or without
	// a head: an extend draws the time.
	timeCap := func() (final, why string) {
		_, v, answered := verifyAtCap()
		switch {
		case v.final != "":
			return v.final, v.reason
		case answered:
			return "", ""
		}
		capHead := t.timeCapHead()
		if u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() {
			capHead = t.capHead()
		}
		if final, why := held(t.awaitHuman(t.sessionCapCard(capHead, reason, slices.Concat(findings, own)), nil)); final != "" {
			return final, why
		}
		return "", ""
	}
	var st RunState
	if err := workflow.ExecuteActivity(t.short, ActivityReconcile, t.taskID).Get(t.ctx, &st); err != nil {
		return t.finish("failed", "reconcile: "+errMessage(err))
	}
	u = st.Usage
	if t.wipStart < versionWipStart && st.PR.Number == 0 {
		st.Head = ""
	}
	if t.trackOnce < versionTrackOnce {
		t.sizeAgentTime(st.Size)
	}
	t.answers = st.Answers
	t.posterInfo, t.answerComments = st.answers()
	t.infoRequest = st.InfoRequest
	t.standing, t.source, t.planCard = st.Standing, st.Source, st.PlanCard
	t.orphanPR = st.FactoryPR && st.PR.Number != 0
	t.bump = st.Bump
	if st.PR.Number != 0 && (t.wipStart < versionWipStart || !st.Unfinished) {
		t.judged = append(t.judged, st.Head)
	}
	t.returns, t.history, t.reviews, t.round = st.Returns, st.History, st.Reviews, st.Round
	t.checkinVerdicts = st.CheckinVerdicts
	if st.CheckinMark != nil && t.marksKept() {
		// the repeat guard goes on from the stop the card's cases keep
		t.lastCheckinStop = *st.CheckinMark
	}
	// a person's replan pending at the start of a card with work: a
	// reopened final card switches before its closed pull request ends
	// it. A merge not yet recorded on the row, a closed issue and the
	// screening's wait take none; a fresh card takes it at the loop
	// top, after its screening and its track step.
	if t.replans() && (u.Attempts > 0 || st.PR.Number != 0 || st.PRClosed) &&
		!st.Skip && !st.Merged && !st.IssueClosed && !st.Screening && st.Status != "closing" {
		if sw, step, ok := t.takeToPlan(); ok {
			if final, why, done := t.switchFromWait(sw, step, st.Status); done {
				return t.finish(final, why)
			}
		}
	}
	// a fresh card's whole time before its screening passed is the
	// screening's: no wait takes a replan
	t.screening = u.Attempts == 0 && st.PR.Number == 0 && !st.ScreeningPassed && t.screens()
	if t.waitsForDependencies(st, u) {
		final, why, answer := t.awaitDependencies(st)
		if final != "" {
			return t.finish(final, why)
		}
		// the card starts: the first session's path below
		setFindings(answer, "changes")
		st.Status = "queued"
	}
	// alert-precheck (roadmap 181, Stage 18 item 3.12): an alert card
	// whose alert no longer fires closes itself before its first model
	// call; a transient burst files no work. A dependency wait that ran
	// here is over: only a card that would start or resume work checks.
	if st.Source == SourceAlert && !st.Skip && !st.Merged &&
		!st.IssueClosed && !st.PRClosed && !st.Roll && st.Status != "closing" &&
		st.Status != "waiting-human" && st.Status != "waiting-poster" && st.Status != "waiting-image" && st.PR.Number == 0 {
		var firing bool
		if err := workflow.ExecuteActivity(t.short, ActivityAlertPreCheck, t.taskID).Get(t.ctx, &firing); err != nil {
			return t.finish("failed", "alert pre-check: "+errMessage(err))
		}
		if !firing {
			return t.finish("failed", alertNoLongerFires)
		}
	}
	if t.climbed(st.Climbed) {
		model = t.cfg.Models.Stronger
	}
	// the stop the run's last ask is, as its case names it (RunState.Ask)
	ask := st.Ask
	switch {
	case st.Skip:
		return st.Status, nil
	case st.Status == "closing" && t.isReport() &&
		workflow.GetVersion(t.ctx, "closing-intent", workflow.DefaultVersion, versionClosingIntent) >= versionClosingIntent:
		return t.finish(st.closingEnd())
	case t.isReport() && st.Question != "" &&
		workflow.GetVersion(t.ctx, "report-open-stop", workflow.DefaultVersion, versionReportOpenStop) >= versionReportOpenStop:
		var final, why string
		if st.Cap != "" {
			// the cap's wait, its own end included
			d := st.CapDecision
			final, why, _ = t.awaitCapWait(capWaitStop(d, st.Cap), &capWait{until: st.CapUntil, model: t.reportModel(st.Stronger), decision: d, restored: true})
		} else {
			final, why, _ = t.awaitHumanAgain(st.Question, st.Choices)
		}
		if final != "" {
			return t.finish(final, why)
		}
		return t.report(st.Stronger, 0)
	case t.isReport():
		return t.report(st.Stronger, 0)
	case st.Merged:
		// a healed run of a roll whose pull request merged waits its
		// rollout like a run that merged it: the
		// wait needs the pull request and the roll's marks
		if st.Roll {
			t.pr, t.rolling = st.PR, true
		}
		return t.finish("done", "pull request merged")
	case st.Status == "closing":
		return t.finish(st.closingEnd())
	case st.IssueClosed:
		return t.finish(t.closedWithoutMerge(), ReasonIssueClosed+" without merge")
	case st.PRClosed:
		return t.finish("failed", "pull request closed without merge")
	case st.Roll:
		t.pr = st.PR
		return t.roll(st.Head)
	case st.FactoryPR:
		// a card for a pull request factoryd opened outside any card's
		// workflow (roadmap 187) has no session work in any state: its
		// work is the pull request linked to it, so one without it
		// (FileFactoryPRTask files none) fails
		if st.PR.Number == 0 {
			return t.finish("failed", "factory pull request: none is linked to the card")
		}
		t.pr = st.PR
		return t.factoryPR(st.Head)
	case st.Status == "waiting-human" && st.Screening:
		// the screening's human, asked again; the answer runs the next
		// session, whose rebuilt answers are screened again. One who
		// answered before the run ended is not asked again: the answer,
		// in the rebuilt ones, judges the screening
		t.pr, startRef = st.PR, st.Head
		wait := func() (string, string, []string) { return t.awaitHumanAgain(st.Question, nil) }
		if st.ScreeningAnswered {
			wait = func() (string, string, []string) { return "", "", nil }
		}
		final, why, answer := t.screeningWait(wait)
		if final == "" {
			final, why = took()
		}
		if final != "" {
			return t.finish(final, why)
		}
		setFindings(answer, "changes")
	case st.Status == "waiting-human" && st.Cap != "":
		// the cap's wait, its own end included
		t.pr, startRef = st.PR, st.Head
		d := st.CapDecision
		final, why, answer := t.awaitCapWait(capWaitStop(d, st.Cap), &capWait{until: st.CapUntil, model: model, decision: d, restored: true})
		if final == "" {
			final, why = took()
		}
		if final != "" {
			return t.finish(final, why)
		}
		setFindings(answer, "changes")
	case st.Park != nil &&
		(st.Status == "waiting-image" || st.Status == "waiting-human" && ask.Kind == CaseImageWait):
		// a card parked on its image waits on, asked again where it asked
		t.pr, startRef = st.PR, st.Head
		asked := ""
		if st.Status == "waiting-human" {
			asked = st.Question
		}
		final, why, answer, notes := t.awaitImage(*st.Park, st.Park.CreatedAt, asked)
		if final, why := held(final, why, answer); final != "" {
			return t.finish(final, why)
		}
		addFindings(notes, "image")
		if st.Park.Tool != "" {
			refund()
		}
	case st.Status == "waiting-human":
		t.pr, startRef = st.PR, st.Head
		final, why, answer := t.awaitHumanAgain(st.Question, st.Choices)
		if final == "" {
			final, why = took()
		}
		if final != "" {
			return t.finish(final, why)
		}
		t.readRaise(&u)
		setFindings(answer, "changes")
		switch {
		case t.reverify:
			// the loop's top takes the head through the gates
		case ask.served():
			// the live loop answers these waits with the next
			// session alone
		case ask.spend():
			stop := checkinStop{spend: true, callCap: ask.callCapped()}
			if _, verify := t.checkinAnswer(&u, stop, st.PR.Number != 0, "", st.Head); !verify {
				buy()
				break
			}
			// a head the agent moved past the gates is held, not died
			// on
			t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
			v := t.resumeVerify(&st.Head)
			startRef = st.Head
			if v.final != "" {
				return t.finish(v.final, v.reason)
			}
			apply(v)
		case st.PR.Number != 0 && ask.verifies():
			// a gate's answer verifies again, as the live gate does:
			// here from the first stage, change requests back to the
			// agent. A head the agent moved past the gates is held,
			// not died on
			if len(answer) > 0 {
				apply(verdict{findings: answer, reason: "changes requested", requested: true, by: t.changesBy})
				break
			}
			t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
			v := t.resumeVerify(&st.Head)
			startRef = st.Head
			if v.final != "" {
				return t.finish(v.final, v.reason)
			}
			apply(v)
		case ask.screenStop():
			// the screening gate's stop: its answer runs the screening
			// again below, as the live gate's does, and buys no session
		default:
			buy()
		}
	case st.Status == "waiting-poster":
		t.pr, startRef = st.PR, st.Head
		// an answer signalled before this run is in st.PosterInfo, and
		// its buffered signal is not counted twice: the run goes on
		if !st.InfoAnswered {
			final, why, answer := t.waitPoster(st.InfoRequestedAt)
			if final != "" {
				return t.finish(final, why)
			}
			setFindings(answer, "changes")
		}
		// a card asked before its first session spent none: the answer
		// buys none
		if u.Attempts > 0 {
			t.grantPoster(&u)
		}
	case t.wipStart >= versionWipStart && st.PR.Number != 0 && st.Unfinished:
		// the pull request's head is a session's interim push: the work
		// goes on from it in a session, not to the gates
		t.pr, startRef = st.PR, st.Head
		setFindings(append(slices.Clone(st.Findings), "the pull request's head is a session's work in progress, which ended unfinished: continue from the branch as it is"), "changes")
	case st.PR.Number != 0 && len(st.Findings) > 0:
		// the reviewer asked for changes on the pushed head and no
		// session took them up: start one
		t.pr, startRef = st.PR, st.Head
		setFindings(st.Findings, "changes")
	case st.PR.Number != 0:
		// the task's work is pushed and in review: verify it, no new session
		t.pr = st.PR
		t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
		v := t.verify(st.Head)
		if v.final != "" {
			return t.finish(v.final, v.reason)
		}
		startRef = t.adopted(v, st.Head)
		apply(v)
	case u.Attempts == 0 && (!st.ScreeningPassed):
		final, why, more := t.screen()
		if final != "" {
			return t.finish(final, why)
		}
		addFindings(more, "changes")
	}
	if t.wipStart >= versionWipStart && st.PR.Number == 0 {
		startRef = cmp.Or(startRef, st.Head)
	}
	if t.screening {
		// a healed fresh card answered a wait before its screening
		// passed: it is screened now, as a live one before its first
		// session
		final, why, more := t.screen()
		if final != "" {
			return t.finish(final, why)
		}
		addFindings(more, "changes")
	}
	if u.Attempts == 0 && st.PR.Number == 0 && slices.Contains(issueSources, st.Source) &&
		workflow.GetVersion(t.ctx, "thin-issue", workflow.DefaultVersion, versionThinIssue) >= versionThinIssue {
		if st.InfoRequest == 0 {
			if final, why := held(t.askThin()); final != "" {
				return t.finish(final, why)
			}
		}
		// an outsider's answer is screened before the track step or the planner
		// reads it
		if final, why := held(t.screenAnswers()); final != "" {
			return t.finish(final, why)
		}
	}
	if fresh := u.Attempts == 0 && st.PR.Number == 0 && t.cfg.Task.PlanShape != nil; fresh && (t.trackOnce < versionTrackOnce && slices.Contains(issueSources, st.Source) || st.TrackOpen) {
		var final, why string
		var more []string
		var toPlan *PlanSwitch
		if t.trackOnce < versionTrackOnce {
			final, why, more, toPlan = t.size()
		} else {
			final, why, toPlan = t.decideTrack()
		}
		if final != "" {
			return t.finish(final, why)
		}
		addFindings(more, "changes")
		if toPlan != nil {
			// running: the plan loop reads a waiting-human row as its own
			// healed wait, and an answered screening leaves the row there
			sw := *toPlan
			if asked, _, ok := t.takeToPlan(); ok {
				sw = sw.and(asked)
			}
			if final, why, done := t.switchFromWait(sw, ReplanStep{}, "running"); done {
				return t.finish(final, why)
			}
		}
	}
	for {
		t.readRaise(&u)
		if t.nextModel != "" {
			model, t.nextModel = t.nextModel, ""
		}
		if startRef != "" {
			// the head a trip of this pass stops at
			t.head = startRef
		}
		if t.reverify {
			// an answer took the head through the gates again, with no
			// session: its checks first when it ran them again
			// (versionCases)
			head := cmp.Or(startRef, t.head)
			t.reverify = false
			if t.rerun {
				t.rerun = false
				if err := workflow.ExecuteActivity(t.short, ActivityRerunChecks, t.taskID, head).Get(t.ctx, &head); err != nil {
					return t.finish("failed", "re-run the checks: "+errMessage(err))
				}
				t.rerunHead = head
			}
			if head != "" {
				t.lastRound = u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded()
				v := t.verify(head)
				if v.final != "" {
					return t.finish(v.final, v.reason)
				}
				startRef = t.adopted(v, head)
				apply(v)
				continue
			}
		}
		attempt := u.Attempts + 1
		// the session is refused before it starts: no session, no key,
		// no failure round, and the card says why an answer will not run
		if floor := t.unfunded(model); floor.Why != "" {
			if d := floor.Decision; d != "" {
				// a spent cap resets on its own: the cap's wait, not a
				// human's, and no session ran
				_, state, _ := strings.Cut(floor.Why, "\n")
				until := CapTurn(d, workflow.Now(t.ctx))
				if final, end := held(t.awaitCapWait(capWaitStop(d, CapWaitReason(d, capFloor(d), state, until)), &capWait{until: until, model: model, decision: d})); final != "" {
					return t.finish(final, end)
				}
				continue
			}
			if final, end := held(t.awaitHuman(floor.Stop(), nil)); final != "" {
				return t.finish(final, end)
			}
			continue
		}
		if attempt > t.cfg.MaxSessions+u.SessionsAdded() {
			answered := false
			var v verdict
			if _, v, answered = verifyAtCap(); v.final != "" {
				return t.finish(v.final, v.reason)
			}
			if !answered {
				if final, why := held(t.awaitHuman(t.sessionCapCard(t.capHead(), reason, slices.Concat(findings, own)), nil)); final != "" {
					return t.finish(final, why)
				}
				// a draw is the row's: the loop's top reads the cap again
				continue
			}
		}
		if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		for _, f := range t.drainChanges() {
			if !slices.Contains(findings, f) {
				addFindings([]string{f}, "changes")
				t.gateFindings = true
			}
		}
		remaining := t.cfg.WallClockCap + u.TimeAdded() - u.AgentTime
		if remaining < least() {
			if final, why := timeCap(); final != "" {
				return t.finish(final, why)
			}
			// a draw is the row's: the loop's top reads the time again
			continue
		}
		if remaining <= 0 {
			return t.finish("failed", "wall-clock cap reached")
		}
		// the screening is no wait: the card queues by the answer's time
		answered := t.waitEnded
		if final, why := held(t.screenAnswers()); final != "" {
			return t.finish(final, why)
		}
		if !answered.IsZero() {
			t.waitEnded = answered
		}
		if t.reverify {
			continue
		}
		if t.surge >= versionSurgeResume {
			if final, why := t.awaitSlot(); final != "" {
				return t.finish(final, why)
			}
		}
		if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return t.finish("failed", "set running: "+errMessage(err))
		}
		// only here is the card running, a status BecomePlan accepts: a
		// to_plan that waited behind a person's wait is not refused
		if sw, step, ok := t.takeToPlan(); ok {
			if final, switched, err := t.replanToPlan(step, sw); switched {
				return final, err
			}
		}
		// a second to_plan, pending behind one refused, goes before the
		// session as well
		if sw, step, ok := t.takeToPlan(); ok {
			if final, switched, err := t.replanToPlan(step, sw); switched {
				return final, err
			}
		}
		if !explored && workflow.GetVersion(t.ctx, "explore", workflow.DefaultVersion, versionExplore) >= versionExplore {
			explored = true
			began := workflow.Now(t.ctx)
			var ran bool
			// no room step first: most cards need no exploration, and the one
			// that runs takes its room in the activity
			v, decided, err := t.race(t.sessionOptions(remaining+sessionWaitBound), &ran, ActivityExplore, t.taskID, model, t.cfg.PolicyVersion, remaining)
			if decided && v.final != "" {
				final, why, _ := closedBeforeStart(v.final, v.reason)
				return t.finish(final, why)
			}
			if isTerminal(err) {
				return t.finish("failed", "exploration: "+errMessage(err))
			}
			// the exploration helps the coding session and decides nothing:
			// a session that filed no memory, or failed, leaves the coding
			// to read the code itself
			if ran || decided {
				u.AgentTime += t.sessionCharge(began, 0)
				t.recordUsage(u)
				continue
			}
		}
		began := workflow.Now(t.ctx)
		var res SessionResult
		agentTime := t.cfg.Task.AgentTime
		if card := t.cfg.WallClockCap + u.TimeAdded(); card != agentTime &&
			workflow.GetVersion(t.ctx, "session-time", workflow.DefaultVersion, versionSessionTime) >= versionSessionTime {
			agentTime = card
		}
		info, comments := t.passedAnswers()
		in := SessionInput{
			TaskID: t.taskID, Attempt: attempt, Sessions: t.cfg.MaxSessions + u.SessionsAdded(), Model: model,
			Findings: slices.Concat(findings, own), Answers: t.answers, PosterInfo: info, AnswerComments: comments, StartRef: startRef, ParentSessionID: parent,
			ParentStop: parentStop, ParentOutcome: parentOutcome, ParentTrip: parentTrip, ParentDeadEnd: parentDeadEnd,
			PolicyVersion: t.cfg.PolicyVersion, AgentTime: agentTime, CheckIn: t.cfg.Task.CheckIn, HoldStop: t.holdStop >= versionHoldStop,
			Close: t.sessionClose >= versionSessionClose,
		}
		checkinPending := (t.gateFindings || t.deadFrom != "") && t.cfg.Task.CheckIn > 0
		var gates *GateResults
		if len(t.reviews) > 0 {
			g := t.lastGates
			gates = &g
		}
		in.LastGates = gates
		window := remaining
		if t.runningClock >= versionRunningClock {
			in.Remaining = remaining
			window += sessionWaitBound
		}
		in.RoomWaited = t.roomStep >= versionRoomStep
		if t.roomWindow >= versionRoomWindow {
			in.RoomExtra, in.TimeAdded, in.Remaining = t.roomExtra(u), u.TimeAdded(), remaining
			window += in.RoomExtra
		}
		if checkinPending {
			if t.checkinClock >= versionCheckinClock {
				in.CheckinExtra, in.Remaining = policy.MaxCheckinTime, remaining
				window += in.CheckinExtra
			}
			switch {
			case t.gateFindings:
				in.CheckInAsk = t.checkinAsk(parent, slices.Concat(findings, own),
					append(slices.Clone(sources), slices.Repeat([]string{"session"}, len(own))...), t.lastGates)
			default:
				in.CheckInAsk = t.deadAsk(reason, gates)
			}
		} else {
			in.Handover = handoverNote
		}
		t.dropRetryPresses()
		v, decided, err := t.runSession(t.sessionOptions(window), &res, ActivityRunSession, in)
		t.gateFindings, t.deadFrom, handoverNote = false, "", ""
		if !decided && imageNotPinned(err) {
			// no sandbox started: no attempt, no agent time, the same input
			// once the image is pinned
			final, why, answer, notes := t.parkOnImage("", "")
			if final, why := held(final, why, answer); final != "" {
				return t.finish(final, why)
			}
			addFindings(notes, "image")
			continue
		}
		if err == nil && !decided && res.Outcome == OutcomeNotStarted {
			// no agent ran: no attempt, no agent time, the same input after
			if ask := t.notStarted(res.Summary); ask.Reason != "" {
				if final, why := held(t.awaitHuman(ask, nil)); final != "" {
					return t.finish(final, why)
				}
			}
			continue
		}
		t.pendingPods = 0
		platformKilled := err == nil && !decided && res.Outcome == OutcomePlatformKilled
		if !platformKilled {
			t.platformDeaths = nil
		}
		if t.wipStart >= versionWipStart && err == nil && !decided && res.Commit != "" {
			switch res.Outcome {
			case OutcomeNoPush, OutcomeRedirect, OutcomeRetryStronger, OutcomeProviderRefused, OutcomePlatformKilled, OutcomeDayCap, OutcomeWallClock, OutcomeHeld:
				startRef = res.Commit
				if res.Outcome == OutcomeProviderRefused || res.Outcome == OutcomePlatformKilled {
					parent, parentStop, parentOutcome, parentTrip, parentDeadEnd = res.SessionID, textutil.Truncate(res.Summary, carryStopBytes), res.Outcome, res.Trip, res.DeadEnd
				}
			}
		}
		if err == nil && !decided && res.Outcome == OutcomeProviderRefused {
			if ask := t.providerRefused(&refusals, ProviderWait{Status: res.Status, Reason: res.Reason, Until: res.Until, Words: res.Words}, model); ask.Reason != "" {
				if final, why := held(t.awaitHuman(ask, nil)); final != "" {
					return t.finish(final, why)
				}
			}
			continue
		}
		if platformKilled {
			// the platform ended the session: no attempt, no agent time, no
			// step to the stronger model; the next starts at once on the
			// session's model, told what ended this one. A check-in that ran
			// in it is recorded, though the platform's end wins.
			t.providerAnswered(&refusals, nil)
			if res.Model != "" {
				model = res.Model
			}
			if t.sessionKill >= versionSessionKill {
				t.death = res.Death
			}
			t.takeCheckin(res)
			if ask := t.platformDied(res.Death); ask.Reason != "" {
				if final, why := held(t.awaitHuman(ask, nil)); final != "" {
					return t.finish(final, why)
				}
			}
			own = nil
			if res.Death != nil {
				own = res.Death.Lines
			}
			continue
		}
		// a month's or a project's cap takes the day cap's path, before
		// the escalation its outcome is
		capped := err == nil && !decided && res.Capped != nil

		if capped && !res.Capped.Allowed {
			// refused at its first call: no attempt, the same input after
			if final, why := held(t.awaitCap(*res.Capped, model)); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		if !res.StartFailed {
			t.providerAnswered(&refusals, err)
			u.AgentTime += t.sessionCharge(began, t.checkinTime(res))
		}
		u.LastUncounted = !t.sessionAnswered(res, began, attempt, model)
		switch {
		case !u.LastUncounted:
			u.Attempts, unanswered = attempt, 0
		case res.Outcome != OutcomeHeld:
			// a hold's stop is a human's, not the model's silence
			unanswered++
		}
		t.recordUsage(u)
		if decided && v.escalate.Reason != "" {
			// a human's answer to a stopped session buys the next one
			t.askFacts = v.escalate.Asked
			if final, why := held(t.awaitHuman(v.escalate, nil)); final != "" {
				return t.finish(final, why)
			}
			buy()
			continue
		}
		if decided {
			return t.finish(v.final, v.reason)
		}
		// under the running clock the card's agent time decides the cap at
		// the loop's top: an activity out of its window waited, and fails
		if isWallClockTimeout(err) && t.runningClock < versionRunningClock {
			reason = "wall-clock cap reached"
			if final, why := timeCap(); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		if isTerminal(err) {
			return t.finish("failed", "session: "+errMessage(err))
		}
		last := attempt >= t.cfg.MaxSessions+u.SessionsAdded()
		if err != nil {
			reason = "session failed: " + errMessage(err)
			if final, why := askUnanswered(); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		ran := res.Outcome == OutcomeCheckinHuman && res.CheckIn != nil && res.CheckIn.Record != nil && res.CheckIn.Record.Moment == CheckInSession
		if !res.StartFailed && (res.Outcome != OutcomeCheckinHuman && res.Outcome != OutcomeCheckinDropped ||
			ran) {
			parent, parentStop, parentOutcome, parentTrip, parentDeadEnd = res.SessionID, textutil.Truncate(res.Summary, carryStopBytes), res.Outcome, res.Trip, res.DeadEnd
		}
		if res.Model != "" {
			model = res.Model
		}
		reason = res.Summary
		if t.sessionKill >= versionSessionKill {
			t.death = res.Death
		}
		t.takeCheckin(res)
		// a session that ends without a push hands on the findings it was
		// given with its own lines: the next one may be the first to act on
		// them, and an earlier session's lines are stale. One that never
		// started has no lines of its own; a pushed one's commit goes to
		// verification, whose apply drops them.
		midNote := res.CheckIn != nil && res.CheckIn.Record != nil && res.CheckIn.Record.Moment == CheckInSession
		if !res.StartFailed {
			own = res.Findings
			if !checkinPending && !midNote {
				// the check-in read these; its judgment replaces them
				own = slices.Concat(own, t.handoverLines(res))
			}
			if res.Death != nil {
				// the pod's end came after any check-in: its lines always pass
				own = slices.Concat(own, res.Death.Lines)
			}
			if res.CheckIn == nil {
				// the check-in did not run: the round ended dead, and its
				// stop reason asks the next session's check-in (plan E)
				switch res.Outcome {
				case OutcomeNoPush, OutcomeRedirect, OutcomeRetryStronger, OutcomeWallClock:
					t.deadFrom = res.SessionID
				case OutcomeDayCap:
					if res.Capped == nil || res.Capped.Allowed {
						t.deadFrom = res.SessionID
					}
				case OutcomeEscalate:
					if capped {
						// a month's or a project's cap stopped a session
						// that made calls, as the day's does
						t.deadFrom = res.SessionID
					}
				}
			} else if midNote {
				handoverNote = res.CheckIn.Handover
			}
		}
		if res.Outcome == OutcomeNoPush && t.keysCard() {
			var atMain ProofsAtMain
			if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, reproOptions()), ActivityProofsAtMain, t.taskID).Get(t.ctx, &atMain); err != nil {
				workflow.GetLogger(t.ctx).Warn("proofs at main", "task", t.taskID, "error", err)
			}
			if atMain.Met && !midNote {
				// a round its session-moment check-in judged is not closed
				// PR-less on proofs at main: the check-in read the card's
				// pull request facts and the changeless-round rule, and its
				// handover runs the round on to the push and the merge
				// press the criteria gate runs at. The met close is the
				// fallback for a round that ended without its check-in.
				return t.finish("done", atMain.Reason)
			}
			own = append(own, atMain.Findings...)
		}
		if capped {
			// it made calls before the cap refused one: an attempt
			if final, why := held(t.awaitCap(*res.Capped, model)); final != "" {
				return t.finish(final, why)
			}
			continue
		}
		switch res.Outcome {
		case OutcomeWallClock:
			if final, why := timeCap(); final != "" {
				return t.finish(final, why)
			}
			continue
		case OutcomeRetryStronger:
			// at the top rung this is a redirect: Stronger stays Stronger
			model = t.cfg.Models.Stronger
			t.sessionReturn(res, attempt, last)
			if final, why := askUnanswered(); final != "" {
				return t.finish(final, why)
			}
			continue
		case OutcomeCheckinHuman:
			var moment string
			if res.CheckIn.Record != nil {
				moment = res.CheckIn.Record.Moment
			}
			// the work state rides the ask when no judgment ran, so the
			// card's question holds the findings and the review verdict
			ask := CheckinReason(cmp.Or(res.CheckIn.ReasonKind, cmp.Or(moment, "gate")), res.Reason, res.CheckIn.Cap, res.CheckIn.Findings, res.CheckIn.Review)
			mark := CheckinStopMark{Kind: res.CheckIn.ReasonKind, Tip: cmp.Or(res.Commit, startRef),
				RaisedSessions: u.RaisedSessions}
			if prev := t.lastCheckinStop; stopFamily(prev.Kind) == stopFamily(mark.Kind) {
				if again := RepeatAsk(prev, mark); again.Reason != "" {
					ask = again
				}
			}
			t.lastCheckinStop = mark
			if t.marksKept() {
				t.tripMark = &mark
			}
			t.stopFindings = workStateLines(res.CheckIn.Findings, res.CheckIn.Review)
			t.head = cmp.Or(res.Commit, startRef, t.head)
			t.checkinStop = checkinStopOf(res)
			if final, why := held(t.awaitHuman(ask, nil)); final != "" {
				return t.finish(final, why)
			}
			if t.reverify {
				// the session's push is the head the answer takes through
				// the gates
				startRef = cmp.Or(res.Commit, startRef)
				continue
			}
			if t.noTypedSuccessor < versionNoTypedSuccessor && len(t.answers) > 0 && strings.Contains(t.answers[0], ": Close into a successor") {
				return t.finish(t.closeIntoSuccessor(workStateLines(res.CheckIn.Findings, res.CheckIn.Review)))
			}
			spend := checkinSpendKind(res.CheckIn.ReasonKind)
			stop := checkinStop{spend: spend,
				callCap: spend && checkinStopOf(res) != ""}
			var verify bool
			if startRef, verify = t.checkinAnswer(&u, stop, t.pr.Number != 0 && startRef != "", res.Commit, startRef); verify {
				// verified below, as a dropped check-in's head is
				res.Commit = startRef
				break
			}
			buy()
			continue
		case OutcomeCheckinDropped:
			// every finding dropped with evidence: the head verifies again
			// below on the drop record, and only the re-review's own approve
			// merges; a finding it re-raises comes back as checkin_human
			// through the runner's re-raise guard. The check-in's pod pushed
			// nothing: the head it judged is startRef.
			res.Commit = startRef
		case OutcomeNoPush, OutcomeRedirect, OutcomeProviderRefused, OutcomeDayCap, OutcomeNotStarted:
			if t.sessionReturn(res, attempt, last) {
				model = t.cfg.Models.Stronger
			}
			if t.trackOnce < versionTrackOnce && res.Outcome == OutcomeNoPush && res.OverBound != nil {
				// the merge of main cannot fit the card's line bound: the
				// card closes into a successor that starts from main's tip
				// and carries the patch and the findings
				packed, _ := packCardLines(slices.Clone(res.Findings))
				return t.finish(t.closeIntoSuccessor(packed))
			}
			if final, why := askUnanswered(); final != "" {
				return t.finish(final, why)
			}
			continue
		case OutcomeMissingTool:
			final, why, answer, notes := t.parkOnImage(res.Tool, res.Need)
			if final, why := held(final, why, answer); final != "" {
				return t.finish(final, why)
			}
			addFindings(notes, "image")
			refund()
			continue
		case OutcomeNeedsInfo, OutcomeEscalate:
			t.askFacts = res.Asked
			if res.Outcome == OutcomeNeedsInfo {
				if final, why := held(t.awaitPoster(res.Reason)); final != "" {
					return t.finish(final, why)
				}
				t.grantPoster(&u)
				continue
			}
			// a run from before request_info takes it as an escalation
			if final, why := held(t.awaitHuman(Stop{Reason: res.Reason, Kind: res.Kind}, res.Choices)); final != "" {
				return t.finish(final, why)
			}
			buy()
			continue
		case OutcomeReplan:
			final, ask, done, err := t.replanCut(res)
			if done {
				return final, err
			}
			if final, why := held(t.awaitHuman(Stop{Reason: ask, Kind: CaseOther}, nil)); final != "" {
				return t.finish(final, why)
			}
			buy()
			continue
		case OutcomeHeld:
			refund()
			continue
		case OutcomeClosed:
			return t.finish("closed", closedNoChange+res.Reason)
		}
		startRef = res.Commit
		if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		t.lastRound = last
		v = t.verify(res.Commit)
		if v.final != "" {
			return t.finish(v.final, v.reason)
		}
		startRef = t.adopted(v, res.Commit)
		apply(v)
	}
}

// providerRefused takes a session the provider refused: behind the
// provider-freeze gate a refusal with a named reset holds the card to the
// reset (waitOnLimit), with no ladder climb, no attempt, no session-cap
// burn and no count toward the six-refusal escalation; else the task
// walks the ladder, or at the providerRefusals-th refusal in a row ask is
// what to ask a human, and the count starts again.
func (t *taskRun) providerRefused(refusals *int, w ProviderWait, model string) (ask Stop) {
	if t.providerFreeze >= versionProviderFreeze && !w.Until.IsZero() {
		workflow.GetLogger(t.ctx).Info("the model provider refused with a named reset; the task holds to it", "task", t.taskID, "status", w.Status, "until", w.Until)
		t.waitOnLimit(w, model)
		return Stop{}
	}
	*refusals++
	if *refusals == 1 {
		workflow.GetLogger(t.ctx).Info("the model provider refused a session's first call; the task waits on it", "task", t.taskID, "status", w.Status, "reason", w.Reason)
	}
	if *refusals < providerRefusals {
		w.Backoff = ProviderBackoff(*refusals)
		t.waitOnProvider(w)
		return Stop{}
	}
	ask = ProviderRefusedReason(*refusals, w.Status, w.Reason)
	*refusals = 0
	return ask
}

// ProviderRefusedReason is the ask of a card the provider refused n
// sessions in a row, the last with status and reason.
func ProviderRefusedReason(n, status int, reason string) Stop {
	return Stop{Reason: fmt.Sprintf(providerRefused+"%d sessions in a row (status %d): %s", n, status, reason), Kind: CaseProviderRefused,
		Facts: map[string]any{FactInARow: n}}
}

// NoAnswerReason is the ask of a card whose n sessions in a row got no
// model answer, the last one stopping on last.
func NoAnswerReason(n int, last string) Stop {
	return Stop{Reason: fmt.Sprintf(noModelAnswer+"%d sessions in a row ended without one and took no number of the session cap. "+
		"Find what kept the model from answering (the gateway, the provider or the session's pod), then answer to start the next session. The last stop: %s",
		n, last), Kind: CaseNoAnswer, Facts: map[string]any{FactInARow: n}}
}

// podWaits is how many sessions in a row may find their pod never
// started before the card asks a human.
const podWaits = 3

// unansweredSessions is how many sessions in a row may get no model answer
// before the card asks a human, with noModelAnswer opening the question.
const (
	unansweredSessions = 3
	noModelAnswer      = "No session got a model answer: "
)

// podNeverStarted opens the question of a card whose pods never started.
const podNeverStarted = "No node started the session's pod: "

// platformDeathsAsk is how many sessions in a row the platform may end
// before the card asks, with platformEnded opening the question.
const (
	platformDeathsAsk = 3
	platformEnded     = "The platform ended the card's last sessions: "
)

// PlatformEndedReason is the ask of a card whose last sessions the platform
// ended, deaths their records in order: when, on which node and how each
// ended.
func PlatformEndedReason(deaths []DeathRecord) Stop {
	var b strings.Builder
	fmt.Fprintf(&b, platformEnded+"%d in a row.", len(deaths))
	for _, d := range deaths {
		on := ""
		if d.Node != "" {
			on = " on " + d.Node
		}
		fmt.Fprintf(&b, " At %s UTC%s, %s.", clock(d.At), on, d.Short())
	}
	return Stop{Reason: b.String(), Kind: CasePlatformFault, Facts: map[string]any{FactInARow: len(deaths)}}
}

// handoverLines are what the next session is told beside a session's stop
// lines when that ended without a push: the commit its branch holds and
// whether the gates judged it, and the agent's last message. The check-in
// agent's handover note replaces them.
func (t *taskRun) handoverLines(res SessionResult) []string {
	var lines []string
	if res.Commit != "" {
		judged := "the gates have not judged it"
		if slices.Contains(t.judged, res.Commit) {
			judged = "the gates have judged it"
		}
		lines = append(lines, fmt.Sprintf("the branch holds %s; %s", res.Commit, judged))
	}
	if res.LastMessage != "" {
		lines = append(lines, lastMessageLine+res.LastMessage)
	}
	return lines
}

// lastMessageLine opens the handover line of the agent's last message,
// which the brief fences as untrusted (briefText).
const lastMessageLine = "the agent's last message: "

// findingsTail closes a rework brief's findings block: the disputes and the
// one line per finding the session ends with. The rework brief and the
// agentdoc loop's span share it, so the span never drifts from the wire.
const findingsTail = "Check each finding against the code before you change anything: a finding can be wrong. Dispute one with the file and the command output. Look for the same fault in other places. Your last message must hold one line per finding above: fixed, disputed with the reason, or open."

// checkinAsk is what the next session's check-in answers (plan D): the
// findings waiting on it, each with where it came from and the priors its
// guards read, the last review's verdict, and the gates that raised them.
// parent: the session whose work the findings judge.
func (t *taskRun) checkinAsk(parent string, findings, sources []string, g GateResults) *CheckInAsk {
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: parent, Gates: &g}
	byID := workflow.GetVersion(t.ctx, "checkin-priors", workflow.DefaultVersion, versionCheckinPriors) >= versionCheckinPriors
	var groups map[string]*PriorFinding
	var alias map[string]string
	if byID {
		ask.Priors, groups, alias = t.priorFindings()
	}
	for i, f := range findings {
		c := CheckFinding{Text: f}
		if i < len(sources) {
			c.Source = sources[i]
		}
		if byID {
			c.Group = canonicalFinding(alias, FindingID(f))
			if p := groups[c.Group]; p != nil {
				c.PriorConfirmed, c.PriorDropped = p.Confirmed, p.Dropped
			} else {
				c.Group = ""
			}
		} else {
			for _, verdicts := range t.checkinVerdicts {
				switch verdicts[f].State {
				case CheckConfirmed:
					c.PriorConfirmed++
				case CheckDropped:
					c.PriorDropped++
				}
			}
		}
		ask.Findings = append(ask.Findings, c)
	}
	if vs := lastVerdict(t.reviews); vs != nil {
		ask.Review = &vs[0]
	}
	return ask
}

// maxPriorFindings bounds the earlier findings a statement lists: the most
// recently judged ones.
const maxPriorFindings = 20

// canonicalFinding is the id a finding counts under: the earlier finding a
// check-in named it a repeat of, followed to the first, else its own id.
func canonicalFinding(alias map[string]string, id string) string {
	for range len(alias) + 1 {
		next, ok := alias[id]
		if !ok || next == id {
			break
		}
		id = next
	}
	return id
}

// priorFindings groups every check-in's verdicts by the finding they judged:
// a verdict counts under its finding id, or under the id of the finding it
// repeats. A check-in's verdicts on one finding count once. It returns the
// maxPriorFindings groups judged most recently, newest first, all groups by
// id, and the aliases that made them.
func (t *taskRun) priorFindings() (list []PriorFinding, groups map[string]*PriorFinding, alias map[string]string) {
	groups, alias = map[string]*PriorFinding{}, map[string]string{}
	var order []string
	for _, verdicts := range t.checkinVerdicts {
		for _, text := range slices.Sorted(maps.Keys(verdicts)) {
			if id := FindingID(text); verdicts[text].Repeats != "" && verdicts[text].Repeats != id {
				alias[id] = verdicts[text].Repeats
			}
		}
	}
	for _, verdicts := range t.checkinVerdicts {
		counted := map[string]bool{}
		for _, text := range slices.Sorted(maps.Keys(verdicts)) {
			id := canonicalFinding(alias, FindingID(text))
			p := groups[id]
			if p == nil {
				p = &PriorFinding{ID: id, Text: text}
				groups[id] = p
			}
			if counted[id] {
				continue
			}
			counted[id] = true
			order = append(slices.DeleteFunc(order, func(o string) bool { return o == id }), id)
			switch verdicts[text].State {
			case CheckConfirmed:
				p.Confirmed++
			case CheckDropped:
				p.Dropped++
			}
		}
	}
	slices.Reverse(order)
	for _, id := range order[:min(len(order), maxPriorFindings)] {
		list = append(list, *groups[id])
	}
	return list, groups, alias
}

// deadAsk is the dead moment's ask (plan E): no findings wait, the stop
// reason is what the last session stopped on, and the handover is the ask.
func (t *taskRun) deadAsk(stop string, gates *GateResults) *CheckInAsk {
	return &CheckInAsk{Moment: CheckInDead, ParentSession: t.deadFrom, Stop: stop, Gates: gates}
}

// takeCheckin records the check-in a session ran, if any, and keeps its
// verdicts for the rounds after.
func (t *taskRun) takeCheckin(res SessionResult) {
	if res.CheckIn == nil {
		return
	}
	t.recordCheckin(res)
	if len(res.CheckIn.Verdicts) > 0 {
		t.checkinVerdicts = append(t.checkinVerdicts, res.CheckIn.Verdicts)
		if len(t.reviews) > 0 {
			t.reviews[len(t.reviews)-1].Verdicts = res.CheckIn.Verdicts
		}
	}
}

// recordCheckin keeps a check-in on the timeline beside the review it
// judged, and its handover note as its own step: a new run rebuilds the
// reviews' verdicts from the checkin steps (Reconcile).
func (t *taskRun) recordCheckin(res SessionResult) {
	ck := res.CheckIn
	detail := map[string]any{
		"round": len(t.reviews), "decision": t.momentDecision(ck), "reason_kind": ck.ReasonKind, "reason": ck.Reason,
	}
	if len(ck.Verdicts) > 0 {
		detail["verdicts"] = ck.Verdicts
	}
	if ck.Record != nil {
		detail["record"] = ck.Record
	}
	if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "checkin", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record check-in", "error", err)
	}
	if t.momentDecision(ck) != CheckHandover {
		return
	}
	handover := map[string]any{"handover": ck.Handover, "session": res.SessionID}
	if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "handover", handover).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record handover", "error", err)
	}
}

// momentDecision is the one place the run reads a moment's decision, on
// the rungs' action names behind the checkin-decision change id. A run
// from before the change carries the moments' own names — human,
// dropped_all, message — which fold onto hand_up, reverify and a continue
// that carries its guidance; the handover, the one decision the run acts
// on, kept its name and value on both sides, so a history from before
// replays the same steps.
func (t *taskRun) momentDecision(ck *CheckInOutcome) string {
	if t.checkinDecision >= versionCheckinDecision {
		return ck.Decision
	}
	switch ck.Decision {
	case "human":
		return RungHandUp
	case "dropped_all":
		return ActReverify
	case "message":
		return ActContinue
	}
	return ck.Decision
}

// notStarted takes a session whose pod never left Pending, why its
// summary, which names what the pod waited on: the next
// session starts at once, or at the podWaits-th in a row ask is what to
// ask a human, and the count starts again.
func (t *taskRun) notStarted(why string) (ask Stop) {
	t.pendingPods++
	workflow.GetLogger(t.ctx).Info("a session's pod never started; the next starts at once", "task", t.taskID, "in_a_row", t.pendingPods, "why", why)
	if t.pendingPods < podWaits {
		return Stop{}
	}
	t.pendingPods = 0
	return PodNeverStartedReason(podWaits, why)
}

// noAnswer counts a step whose session got no model answer: at the
// unansweredSessions-th in a row ask is what to ask a human, naming the
// last stop, and the row starts again. The session loop counts its own.
func (t *taskRun) noAnswer(last string) (ask Stop) {
	t.unanswered++
	workflow.GetLogger(t.ctx).Info("a step's session got no model answer; the next starts at once", "task", t.taskID, "in_a_row", t.unanswered, "stop", last)
	if t.unanswered < unansweredSessions {
		return Stop{}
	}
	t.unanswered = 0
	return NoAnswerReason(unansweredSessions, last)
}

// platformDied keeps the record of a session the platform ended: at the
// platformDeathsAsk-th in a row ask is what to ask a human, naming each,
// and the row starts again.
func (t *taskRun) platformDied(death *DeathRecord) (ask Stop) {
	var d DeathRecord
	if death != nil {
		d = *death
	}
	t.platformDeaths = append(t.platformDeaths, d)
	workflow.GetLogger(t.ctx).Info("the platform ended a session; the next starts at once", "task", t.taskID, "in_a_row", len(t.platformDeaths), "how", d.Short())
	if len(t.platformDeaths) < platformDeathsAsk {
		return Stop{}
	}
	ask = PlatformEndedReason(t.platformDeaths)
	t.platformDeaths = nil
	return ask
}

// PodNeverStartedReason is the ask of a card whose pod never started in n
// sessions in a row, the last wait why.
func PodNeverStartedReason(n int, why string) Stop {
	return Stop{Reason: fmt.Sprintf(podNeverStarted+"%d sessions in a row waited for it, and no agent ran. Free what it waits on (a node's cpu, "+
		"memory or ephemeral storage, or the registry of its image), then answer to start the next session. The last wait: %s", n, why), Kind: CasePodNeverStarted,
		Facts: map[string]any{FactInARow: n}}
}

// providerAnswered ends the refusals in a row after a session that made
// calls: one that ended, or ran into the wall clock.
func (t *taskRun) providerAnswered(refusals *int, err error) {
	if *refusals > 0 && (err == nil || isWallClockTimeout(err)) {
		workflow.GetLogger(t.ctx).Info("the model provider answers again", "task", t.taskID, "refusals", *refusals)
		*refusals = 0
	}
}

// waitOnProvider records the wait, which puts the task in gate provider,
// and waits it out unless a terminal signal or a human's hold comes first.
func (t *taskRun) waitOnProvider(w ProviderWait) {
	if err := workflow.ExecuteActivity(t.short, ActivityProviderWait, t.taskID, w).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the provider wait", "task", t.taskID, "error", err)
	}
	timerCtx, cancel := workflow.WithCancel(t.ctx)
	defer cancel()
	sel := workflow.NewSelector(t.ctx)
	for _, n := range []string{SignalPRMerged, SignalPRClosed, SignalIssueClosed} {
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
	}
	sel.AddFuture(workflow.NewTimer(timerCtx, w.Backoff), func(workflow.Future) {})
	if t.holdStop >= versionHoldStop {
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalHeld), func(workflow.ReceiveChannel, bool) { t.dropHolds() })
	}
	sel.Select(t.ctx)
}

// dropHolds drops the hold presses signalled so far (versionHoldStop).
func (t *taskRun) dropHolds() {
	if t.holdStop < versionHoldStop {
		return
	}
	for workflow.GetSignalChannel(t.ctx, SignalHeld).ReceiveAsync(nil) {
	}
}

// dropRetryPresses drops the retry switch's presses signalled before a
// session starts (versionRetryPressDrop): that session is their probe.
func (t *taskRun) dropRetryPresses() {
	if t.retryPressDrop < versionRetryPressDrop {
		return
	}
	for workflow.GetSignalChannel(t.ctx, SignalProviderRetry).ReceiveAsync(nil) {
	}
}

// waitOnLimit freezes the card to a named limit's reset
// (versionProviderFreeze) in awaitCapWait's shape: the provider_refused
// event carries the reset as BackoffS, the seconds from the event to the
// reset, so the digest reads the card's retry due; a Temporal timer to the
// reset races the policy load wake, which ends the freeze early only when
// the version in force moved the class's model off it (LimitResume), and a
// later wake that did not keeps the timer to the reset; the retry switch's
// wake (SignalProviderRetry) ends the freeze at once, and so do an answer
// on the card — a human comment, which the next session carries as its
// note (takeHoldComments) — the human's hold of the card (SignalHeld),
// which the loop's top parks, and the signals that decide the task, which
// the loop takes after the freeze. At the reset the next session starts,
// and its first call is the probe.
func (t *taskRun) waitOnLimit(w ProviderWait, model string) {
	w.Backoff = w.Until.Sub(workflow.Now(t.ctx))
	if err := workflow.ExecuteActivity(t.short, ActivityProviderWait, t.taskID, w).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the provider wait", "task", t.taskID, "error", err)
	}
	for workflow.Now(t.ctx).Before(w.Until) {
		timerCtx, cancel := workflow.WithCancel(t.ctx)
		timer := workflow.NewTimer(timerCtx, w.Until.Sub(workflow.Now(t.ctx)))
		moved, woken := false, false
		sel := workflow.NewSelector(t.ctx)
		sel.AddFuture(timer, func(workflow.Future) { woken = true })
		for _, n := range []string{SignalPRMerged, SignalPRClosed, SignalIssueClosed, SignalChangesRequested} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) { woken = true })
		}
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalProviderRetry), func(workflow.ReceiveChannel, bool) {
			// the retry switch cleared the gateway's hold: drop the
			// presses signalled while the hold ended
			for workflow.GetSignalChannel(t.ctx, SignalProviderRetry).ReceiveAsync(nil) {
			}
			woken = true
		})
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalHumanComment), func(workflow.ReceiveChannel, bool) {
			woken = t.takeHoldComments(w.Words) || woken
		})
		if t.holdStop >= versionHoldStop {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalHeld), func(workflow.ReceiveChannel, bool) {
				t.dropHolds()
				woken = true
			})
		}
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalPolicyLoaded), func(workflow.ReceiveChannel, bool) {
			// the wake ends the wait only when the class's model moved;
			// drop the loads signalled while the check ran
			if err := workflow.ExecuteActivity(t.short, ActivityLimitResume, t.taskID, model).Get(t.ctx, &moved); err != nil {
				workflow.GetLogger(t.ctx).Warn("read the class's model", "task", t.taskID, "error", err)
			}
			for workflow.GetSignalChannel(t.ctx, SignalPolicyLoaded).ReceiveAsync(nil) {
			}
		})
		sel.Select(t.ctx)
		cancel()
		if moved || woken {
			return
		}
	}
}

// takeHoldComments takes the human comments a provider freeze woke on, in
// awaitAnswer's shape, and reports whether one is the freeze's answer,
// which ends it: a comment that answers a question the card asked files
// under it (fileAnswer); a comment the last ask stands over answers
// nothing here until it is newer (counted); a newer one — any, when no
// ask stands — is the freeze's answer, tagged with the provider's words,
// which the next session carries.
func (t *taskRun) takeHoldComments(words string) (heard bool) {
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalHumanComment).ReceiveAsync(&sig) {
		switch {
		case t.fileAnswer(sig, t.escalation):
		case t.escalation != 0 && !t.counted(SignalHumanComment, sig):
			// older than the last ask: it answered another wait's question
		default:
			t.insertAnswer(answerKey{escalation: t.escalation, comment: sig.Comment}, answerText(sig.Author, words, sig.Body, sig.At))
			heard = true
		}
		sig = TaskSignal{}
	}
	return heard
}

// roll runs a roll task from head, its open pull request's head ("" for
// none): each round RollCommit writes what the branch lacks and the head
// goes through verify. Change requests pending before a round are taken
// by its RollCommit; findings on a head it leaves as it is end the task.
func (t *taskRun) roll(head string) (string, error) {
	t.rolling = true
	var last verdict
	for {
		if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		t.drainFolds()
		last.findings = append(last.findings, t.drainChanges()...)
		if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return t.finish("failed", "set running: "+errMessage(err))
		}
		var next string
		if err := workflow.ExecuteActivity(t.short, ActivityRollCommit, t.taskID).Get(t.ctx, &next); err != nil {
			if workflow.GetVersion(t.ctx, "roll-nothing", workflow.DefaultVersion, versionRollNothing) >= versionRollNothing && isNothingToRoll(err) {
				t.rolling = false // nothing merged: no rollout to wait for
				return t.finish("done", errMessage(err))
			}
			return t.finish("failed", "roll commit: "+errMessage(err))
		}
		if next == head && len(last.findings) > 0 {
			reason := last.reason
			if reason == "" {
				reason = "changes requested"
			}
			return t.finish("failed", "roll: "+reason+": "+strings.Join(last.findings, "; "))
		}
		head = next
		if last = t.verify(head); last.final != "" {
			return t.finish(last.final, last.reason)
		}
		head = t.adopted(last, head)
	}
}

// factoryPR runs a card for a pull request factoryd opened outside any
// card's workflow (roadmap 187) from the head of the pull request linked
// to it: like a roll's run it holds no session and takes the gates from
// running (set running, then verify sets in-review and runs the stages).
// Unlike a roll it runs no RollCommit — nothing writes its branch, the
// pull request exists already — and no agent answers its findings: they go
// to the human's approval, and a human's change
// request ends the task where a roll's next round would write what it asks:
// it closes the card and its pull request with the human's words,
// as Finish closes a closed card's issue
// (verify opens no pull request: the linked one is taken, t.orphanPR).
func (t *taskRun) factoryPR(head string) (string, error) {
	if final, why, ok := t.decided(); ok {
		return t.finish(final, why)
	}
	if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
		return t.finish("failed", "set running: "+errMessage(err))
	}
	last := t.verify(head)
	if last.final != "" {
		return t.finish(last.final, last.reason)
	}
	if last.requested && t.factoryActions() {
		return t.finish("closed", factoryPRClosed+": "+strings.Join(last.findings, "; "))
	}
	reason := last.reason
	if reason == "" {
		reason = "changes requested"
	}
	return t.finish("failed", "factory pull request: "+reason+": "+strings.Join(last.findings, "; "))
}

// factoryPRClosed heads the reason of a factory pull request card a change
// request closed.
const factoryPRClosed = "no agent answers a change request on a pull request the factory opened, so it closes"

// factoryActions: the card's approval offers what fits a factory pull
// request's head.
func (t *taskRun) factoryActions() bool {
	return t.orphanPR
}

// drainReruns takes the pending re-runs of the checks and reports whether
// one counts.
func (t *taskRun) drainReruns() bool {
	rerun := false
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalRerunChecks).ReceiveAsync(&sig) {
		rerun = t.counted(SignalRerunChecks, sig) || rerun
	}
	return rerun
}

// drainCompanions takes a pending companion_landed:
// the poller sent it because every pin the card carries reads met, so the
// gates read again from the first stage.
func (t *taskRun) drainCompanions() bool {
	var sig TaskSignal
	return workflow.GetSignalChannel(t.ctx, SignalCompanionLanded).ReceiveAsync(&sig)
}

// drainFolds takes the pending roll_folded signals; RollCommit writes what
// they announce.
func (t *taskRun) drainFolds() bool {
	folded := false
	for workflow.GetSignalChannel(t.ctx, SignalRollFolded).ReceiveAsync(nil) {
		folded = true
	}
	return folded
}

// climbed: an earlier run left the task on the stronger rung, by a
// retry_stronger (stronger) or a return past StrongerAfter.
//
// strongerAfter is the task's: its config's when set, else the policy's.
func (t *taskRun) strongerAfter() int {
	if t.cfg.Task.StrongerAfter > 0 {
		return t.cfg.Task.StrongerAfter
	}
	return t.cfg.StrongerAfter
}

func (t *taskRun) climbed(stronger bool) bool {
	for _, n := range t.returns {
		if n > t.strongerAfter() {
			return true
		}
	}
	return stronger
}

// unfunded is the floor of the next session on model: no refusal when a
// session is funded, else the refusal, with the cap that refuses it
// (Funding). A failed read is no refusal: the per-call hold still guards
// the money. It reads the caps in force, so the policy loads signalled
// before it are dropped (drainLoads).
func (t *taskRun) unfunded(model string) Funding {
	t.drainLoads()
	var f Funding
	if err := workflow.ExecuteActivity(t.short, ActivityFunding, t.taskID, model).Get(t.ctx, &f); err != nil {
		workflow.GetLogger(t.ctx).Warn("read the attempt's funding", "task", t.taskID, "error", err)
		return Funding{}
	}
	return f
}

// sessionAnswered reports whether the session that started on model got a
// model answer, and records its start. The read runs
// from the session's own start when its result carries one, which for a
// session reattached after a restart lies before began. A failed read
// counts the session: a broken ledger must not loosen the cap.
func (t *taskRun) sessionAnswered(res SessionResult, began time.Time, attempt int, model string) bool {
	var ok bool
	in := SessionAnswerInput{TaskID: t.taskID, SessionID: res.SessionID, Model: model, Attempt: attempt, Since: cmp.Or(res.Started, began)}
	if err := workflow.ExecuteActivity(t.short, ActivitySessionAnswered, in).Get(t.ctx, &ok); err != nil {
		workflow.GetLogger(t.ctx).Warn("read whether the session got an answer", "task", t.taskID, "error", err)
		return true
	}
	return ok
}

// grant is what a human answer buys; only a human raises a limit: the
// starts and the agent time the card lacks for one more session's worth
// (versionRoomWindow), else one more attempt and grantTime's agent time.
func (t *taskRun) grant(u *TaskUsage) {
	if t.roomWindow >= versionRoomWindow {
		_, starts, add := SessionRoom(t.cfg.MaxSessions+u.SessionsAdded()-u.Attempts, t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime,
			t.sessionWorth(*u), math.MaxInt, 1)
		u.ExtraAttempts += starts
		u.ExtraTime += add
		t.recordUsage(*u)
		return
	}
	u.ExtraAttempts++
	t.grantTime(u)
}

// capGrant is what an answer at a cap buys: grant's, and in a run from
// before the room window an attempt only at the session cap, else the
// agent time alone.
func (t *taskRun) capGrant(u *TaskUsage) {
	if t.roomWindow < versionRoomWindow && u.Attempts < t.cfg.MaxSessions+u.SessionsAdded() {
		t.grantTime(u)
		return
	}
	t.grant(u)
}

// RepeatAsk is the stop a check-in stop with mark asks instead of its
// own when it repeats the stop with prev, none (an empty reason) for none:
// the restart's unchanged head when prev's answer bought one, else the
// deadlock's when the branch's head and the card's sessions the console
// raised are unchanged. A failed check-in's repeat keeps its kind, any
// other's asks under spend.
func RepeatAsk(prev, mark CheckinStopMark) Stop {
	if prev.Tip == "" || prev.Tip != mark.Tip {
		return Stop{}
	}
	same := prev.RaisedSessions == mark.RaisedSessions
	sha := ShortSHA(mark.Tip)
	kind := CheckSpend
	if checkinFailedKind(mark.Kind) {
		kind = mark.Kind
	}
	label := "check-in: " + kind + ": "
	switch {
	case prev.Granted:
		return checkinCase(kind, false, label+fmt.Sprintf("The restart produced no new commit — the head is still %s. What should the agent do?", sha))
	case same && !checkinFailedKind(mark.Kind):
		return checkinCase(kind, true, label+fmt.Sprintf("%s: the head %s and the card's limits are unchanged since the last stop. Give the card more room, overrule the review, end the card, or leave it waiting.", DeadlockAskMark, sha))
	}
	return Stop{}
}

// checkinStop is a check-in stop as its answer reads it: under spend, and
// of those the call cap or the time cap reached.
type checkinStop struct{ spend, callCap bool }

// checkinAnswer takes a human's answer to a check-in stop whose session
// started from head and pushed pushed, "" for nothing. from is the head
// the card goes on from: the session's own push.
// verify: the answer verifies from again instead of buying the session,
// as a spend stop's does with the pull request open;
// the call cap's and the time cap's buys the session.
func (t *taskRun) checkinAnswer(u *TaskUsage, s checkinStop, open bool, pushed, head string) (from string, verify bool) {
	head = cmp.Or(pushed, head)
	switch {
	case s.callCap:
		t.lastCheckinStop.Granted = true
	case s.spend && open:
		return head, true
	}
	return head, false
}

// checkinTime is the time res's start check-in took, which is no agent time
// of the card (versionCheckinClock): the check-in is the factory's own work,
// and a mid-session one runs inside the session's own clock.
func (t *taskRun) checkinTime(res SessionResult) time.Duration {
	if t.checkinClock < versionCheckinClock || res.CheckIn == nil || res.CheckIn.Record == nil || res.CheckIn.Record.Moment == CheckInSession {
		return 0
	}
	return res.CheckIn.Record.Duration
}

// checkinStopOf is the cap the check-in of res stopped at (CheckinStop*),
// the kind of its own outcome, "" for any other stop.
func checkinStopOf(res SessionResult) string {
	if res.CheckIn == nil {
		return ""
	}
	switch res.CheckIn.ReasonKind {
	case CheckCallCap:
		return CheckinStopCallCap
	case CheckTimeCap:
		return CheckinStopTimeCap
	}
	return ""
}

// marksKept: the run takes the checkin-mark change (versionCheckinMark),
// read where a check-in stop's mark is kept or a restored one is taken.
func (t *taskRun) marksKept() bool {
	return workflow.GetVersion(t.ctx, "checkin-mark", workflow.DefaultVersion, versionCheckinMark) >= versionCheckinMark
}

// grantTime is an answer's agent time: when less than sessionWorth of
// agent time is left, the difference, so the attempt is not born at the
// cap; in whole minutes, as grant's (versionRoomWindow).
func (t *taskRun) grantTime(u *TaskUsage) {
	if left, slice := t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime, t.sessionWorth(*u); left < slice {
		add := slice - left
		if t.roomWindow >= versionRoomWindow {
			add = wholeMinutes(add)
		}
		u.ExtraTime += add
	}
	t.recordUsage(*u)
}

// sessionWorth is the agent time an answer leaves the next session: the
// card's session's worth by u (EstimateTime, versionRoomWindow), else a
// quarter of the resolved agent time, never under the 5 minutes a session
// needs to start.
func (t *taskRun) sessionWorth(u TaskUsage) time.Duration {
	if t.roomWindow >= versionRoomWindow {
		return EstimateTime(u.AgentTime, u.Attempts, t.cfg.WallClockCap)
	}
	return AnswerSlice(t.cfg.WallClockCap)
}

// roomExtra is the raise headroom a session's window holds past the card's
// agent time left: MaxRoomSessions of its sessions' worth by u.
func (t *taskRun) roomExtra(u TaskUsage) time.Duration {
	return MaxRoomSessions * t.sessionWorth(u)
}

// AnswerSlice is the agent time an answer leaves the next session under
// the cap: a quarter of it, never under the 5 minutes a session needs to
// start, never over the cap itself.
func AnswerSlice(cap time.Duration) time.Duration {
	return max(cap/4, min(minSession, cap))
}

// sizeAgentTime is the agent time a run from before versionTrackOnce
// replays: the class's time halved for a small card, raised by half for
// a large one.
func (t *taskRun) sizeAgentTime(size string) {
	switch size {
	case "small":
		t.cfg.WallClockCap = t.agentTimeBase / 2
	case "medium":
		t.cfg.WallClockCap = t.agentTimeBase
	case "large":
		t.cfg.WallClockCap = t.agentTimeBase + t.agentTimeBase/2
	}
}

// grantPoster is grant for an answer to an information request, up to
// MaxPosterAttempts per task.
func (t *taskRun) grantPoster(u *TaskUsage) {
	if u.PosterAttempts >= MaxPosterAttempts {
		return
	}
	u.PosterAttempts++
	t.grant(u)
}

// recordGrant records grant d the run made on by's answer, u the usage
// after it, as by's draw against the pool (versionCases), once (grantKey).
// The grant stands when the row fails, as the usage's does.
func (t *taskRun) recordGrant(by string, d policy.Draw, u TaskUsage) {
	key := GrantKey(workflow.GetInfo(t.ctx).WorkflowExecution.RunID, u)
	if err := workflow.ExecuteActivity(t.short, ActivityRecordGrant, t.taskID, by, d, key).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the grant's draw", "task", t.taskID, "error", err)
	}
}

// recordAuditDraw records grant d, which no writer's answer bought (the
// audit's gap verdict at a cap), u the usage after it, as the factory's
// own draw, rung 0 against the pool (versionAuditDraw), once (grantKey).
// The grant stands when the row fails, as the usage's does; a refused
// draw (an empty pool) returns false: it buys nothing and the card asks
// a human.
func (t *taskRun) recordAuditDraw(d policy.Draw, u TaskUsage) bool {
	key := GrantKey(workflow.GetInfo(t.ctx).WorkflowExecution.RunID, u)
	if err := workflow.ExecuteActivity(t.short, ActivityAuditDraw, t.taskID, d, key).Get(t.ctx, nil); err != nil {
		if drawRefused(err) {
			return false
		}
		workflow.GetLogger(t.ctx).Warn("record the audit's draw", "task", t.taskID, "error", err)
	}
	return true
}

// recordAgentDraw records grant d, which the project agent's change request
// at the cap bought (by, no person), u the usage after it, as rung 2's draw
// against the pool (versionAgentDraw), once (grantKey). The grant stands
// when the row fails, as the usage's does; a refused draw (an empty pool)
// returns false: it buys nothing and the card asks a human.
func (t *taskRun) recordAgentDraw(by string, d policy.Draw, u TaskUsage) bool {
	key := GrantKey(workflow.GetInfo(t.ctx).WorkflowExecution.RunID, u)
	if err := workflow.ExecuteActivity(t.short, ActivityAgentDraw, t.taskID, by, d, key).Get(t.ctx, nil); err != nil {
		if drawRefused(err) {
			return false
		}
		workflow.GetLogger(t.ctx).Warn("record the agent's draw", "task", t.taskID, "error", err)
	}
	return true
}

// GrantKey is the identity of a grant of the run runID, u the usage after
// it: the run and the grant's own counters, which every grant raises, so
// two grants at one attempt are two rows and a retry of one meets its own.
func GrantKey(runID string, u TaskUsage) string {
	return IdentityKey(EventCardExtended, runID, strconv.Itoa(u.ExtraAttempts), u.ExtraTime.String())
}

// recordUsage puts the usage on the task row for the next run; the row is
// bookkeeping, so a failure (the workflow cancelled mid-retry) is logged,
// not the task's end.
func (t *taskRun) recordUsage(u TaskUsage) {
	if err := workflow.ExecuteActivity(t.short, ActivityRecordUsage, t.taskID, u).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record usage", "task", t.taskID, "error", err)
	}
}

// readUsage reads the caps the task's row holds (ActivityReadUsage): the
// answer wake reloads them, so a raise the console's Extend made while the
// card waited survives the wake's own grant. A
// failure keeps the usage the run holds.
func (t *taskRun) readUsage(held TaskUsage) TaskUsage {
	var u TaskUsage
	if err := workflow.ExecuteActivity(t.short, ActivityReadUsage, t.taskID).Get(t.ctx, &u); err != nil {
		workflow.GetLogger(t.ctx).Warn("read usage", "task", t.taskID, "error", err)
		return held
	}
	return u
}

// readRaise takes the console's raises from the row into u:
// the sessions and agent time an Extend
// added, which the workflow never writes, so the row's numbers are the
// truth and the rest of u stays the run's own.
func (t *taskRun) readRaise(u *TaskUsage) {
	row := t.readUsage(*u)
	u.RaisedSessions, u.RaisedTime = row.RaisedSessions, row.RaisedTime
}

// verify takes a pushed commit through its pull request, the checks and
// the review wait. A card for a pull request factoryd opened outside any
// card's workflow (roadmap 187) has that pull request already: with
// RunState's FactoryPR set, verify skips OpenPullRequest and takes the
// head straight to the stages.
func (t *taskRun) verify(commit string) (v verdict) {
	t.judged = append(t.judged, commit)
	t.head = commit
	defer func() { v.head = t.head }()
	if t.orphanPR {
		if err := t.copyUpstream(commit); err != nil {
			return verdict{final: "failed", reason: "copy the upstream inputs: " + errMessage(err)}
		}
		if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
			return verdict{final: "failed", reason: "set in-review: " + errMessage(err)}
		}
		return t.stages(commit)
	}
	if err := t.copyUpstream(commit); err != nil {
		return verdict{final: "failed", reason: "copy the upstream inputs: " + errMessage(err)}
	}
	if err := workflow.ExecuteActivity(t.short, ActivityOpenPullRequest, t.taskID, commit).Get(t.ctx, &t.pr); err != nil {
		if t.wipStart >= versionWipStart && isWipHead(err) {
			// an interim head is no finished work and no gate judged it: a
			// session goes on from it
			t.judged = t.judged[:len(t.judged)-1]
			return verdict{wip: true, findings: []string{"the branch's head " + commit + " is a session's work in progress, which no gate judges: continue from it and finish the work"}, reason: "work in progress"}
		}
		return verdict{final: "failed", reason: "open pull request: " + errMessage(err)}
	}
	if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
		return verdict{final: "failed", reason: "set in-review: " + errMessage(err)}
	}
	return t.stages(commit)
}

// resumeVerify is a resumed run's answer-verify: verify from the first
// stage and, where the gates refuse a head the agent moved past them,
// adopt the branch's head and verify it instead, its checks waited on,
// the same hold the normal gate path holds, bounded by maxHeadHolds. head
// is the head the answer re-entered the gate on; it takes the head the run
// adopted.
func (t *taskRun) resumeVerify(head *string) verdict {
	v := t.verify(*head)
	for v.final != "" && v.moved && (t.holds < maxHeadHolds || t.autoMovedHead >= versionAutoMovedHead) {
		var branch string
		if err := workflow.ExecuteActivity(t.short, ActivityBranchHead, t.taskID).Get(t.ctx, &branch); err != nil {
			return verdict{final: "failed", reason: "read the branch head: " + errMessage(err)}
		}
		if branch == "" || branch == *head {
			break // a raced read: the gate's refusal stands
		}
		*head = branch
		if t.autoMovedHead >= versionAutoMovedHead {
			v = t.judgeAgain(branch)
			continue
		}
		t.holds++
		v = t.verify(branch)
	}
	*head = t.adopted(v, *head)
	return v
}

// adopted is the head a verification of commit ended on (verdict.head):
// one a stage adopted past commit, judged as commit was;
// commit when none did, or in a run from before.
func (t *taskRun) adopted(v verdict, commit string) string {
	if v.head == "" || v.head == commit {
		return commit
	}
	t.judged = append(t.judged, v.head)
	return v.head
}

// autoMerge merges on the project's merge rule auto, at a turn the card
// holds (holdTurn, mergeAtTurn): the note on the timeline naming the head
// the turn merges, then the gate's approval naming met and the merge as
// factory-merge. done with the task's verdict, or why it did not go
// through: the card then. A person's replan that waited behind the gates
// goes first: the card goes to the planner, or, on a refused switch,
// merges.
func (t *taskRun) autoMerge(commit string, g GateResults, rv Review, met []string) (v verdict, done bool, failed string) {
	if t.replans() {
		if sw, step, ok := t.takeToPlan(); ok {
			if final, why, switched := t.switchFromWait(sw, step, "in-review"); switched {
				return verdict{final: final, reason: why}, true, ""
			}
		}
	}
	commit, v, stop := t.holdTurn(commit)
	if stop {
		return v, true, ""
	}
	if err := workflow.ExecuteActivity(t.short, ActivityAutoMergeNote, t.taskID, t.pr.Number, commit, g, rv).Get(t.ctx, nil); err != nil {
		return verdict{}, false, "the auto merge's note failed: " + errMessage(err)
	}
	var res MergeResult
	v, decided, err := t.mergeAtTurn(&commit, &res, AutoApprover, met)
	switch {
	case decided:
		return v, true, ""
	case err != nil:
		return verdict{}, false, "the auto merge failed: " + errMessage(err)
	case res.Merged && res.By != "":
		return verdict{final: "done", reason: "pull request merged by " + res.By}, true, ""
	case res.Merged:
		return verdict{final: "done", reason: "pull request merged by factory-merge on the merge rule auto"}, true, ""
	case res.MovedHead && t.autoMovedHead >= versionAutoMovedHead:
		return verdict{moved: true, reason: res.Refusal}, true, ""
	case res.Conflict:
		return conflictVerdict(res.Refusal), true, ""
	case res.RedHead && t.restageable():
		return verdict{restage: true, reason: res.Refusal}, true, ""
	case res.RedHead:
		return verdict{}, false, res.Refusal
	case res.Refusal != "":
		return verdict{}, false, "Forgejo refused the auto merge: " + res.Refusal
	}
	return verdict{}, false, "the auto merge failed: " + res.Failed
}

// awaitApproval blocks, at no cost, until a terminal signal decides the
// task, a reviewer requests changes, a member re-runs a factory pull
// request's checks, a person's replan sends a
// direct card to the planner, or an approval merges the
// pull request as factory-merge. A queued card waits out of its merge
// queue, and an approval takes a turn first (versionQueueWaits): a head
// the turn moved merges on the approval when main's new commits share no
// file with the pull request (the cheap turn), else it goes back to
// approve as synced. A failed merge keeps the turn through its retries,
// and a new approval wait leaves the queue again. An approval over
// findings the card showed adjudicates them. A merge
// Forgejo refuses keeps the wait, but a queue head's red checks take it
// back through its turn while re-runs are left;
// one that fails otherwise keeps the approval and is tried again after
// mergeRetryAfter. A press on a plan's integration
// card runs the criteria gate again for its own criteria and holds for a
// human's (regate), the gate's stand kept in g, whose AutoMerge met rides
// the merge. An answer "Check the work again" runs the gates again
// (versionApprovalReverify).
func (t *taskRun) awaitApproval(commit string, g GateResults, covered []string) verdict {
	reverify := workflow.GetVersion(t.ctx, "approval-reverify", workflow.DefaultVersion, versionApprovalReverify) >= versionApprovalReverify
	approver := ""
	var retry workflow.Future
	var cancelRetry workflow.CancelFunc
	failures := 0 // failed retries of the current approval's merge
	for {
		retried := false
		sel := workflow.NewSelector(t.ctx)
		for _, n := range []string{SignalPRMerged, SignalPRClosed, SignalIssueClosed, SignalChangesRequested, SignalApproved} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		if t.rolling {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalRollFolded), func(workflow.ReceiveChannel, bool) {})
		}
		if t.factoryActions() {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalRerunChecks), func(workflow.ReceiveChannel, bool) {})
		}
		if t.replans() {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalToPlan), func(workflow.ReceiveChannel, bool) {})
		}
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalCompanionLanded), func(workflow.ReceiveChannel, bool) {})
		if reverify {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, SignalCaseResolved), func(workflow.ReceiveChannel, bool) {})
		}
		if retry != nil {
			sel.AddFuture(retry, func(workflow.Future) { retried = true })
		}
		sel.Select(t.ctx)
		if final, why, ok := t.decided(); ok {
			return verdict{final: final, reason: why}
		}
		if findings := t.drainChanges(); len(findings) > 0 {
			return verdict{findings: findings, reason: "changes requested", requested: true, by: t.changesBy}
		}
		if t.rolling && t.drainFolds() {
			return verdict{reason: "newer images folded in"}
		}
		if t.factoryActions() && t.drainReruns() {
			return verdict{rerun: true, reason: "the checks run again"}
		}
		if t.drainCompanions() {
			return verdict{recheck: true, reason: "a companion reached its pin"}
		}
		if reverify && t.drainReverify() {
			return verdict{recheck: true, reason: "a human asked to check the work again"}
		}
		if t.replans() {
			if sw, step, ok := t.takeToPlan(); ok {
				if final, why, done := t.switchFromWait(sw, step, "in-review"); done {
					return verdict{final: final, reason: why}
				}
				return verdict{reask: true, reason: "the switch to the planner was refused"}
			}
		}
		var sig TaskSignal
		signalled := false
		for workflow.GetSignalChannel(t.ctx, SignalApproved).ReceiveAsync(&sig) {
			if t.counted(SignalApproved, sig) {
				approver, signalled = sig.Author, true
			}
		}
		if approver == "" || !signalled && !retried {
			continue
		}
		// a newer approval replaces a pending retry: its timer goes, and
		// its merge gets a fresh retry count
		if cancelRetry != nil && !retried {
			cancelRetry()
		}
		if signalled {
			failures = 0
			t.adjudicate(covered, sig)
		}
		cancelRetry = nil
		retry = nil
		if signalled && t.keysCard() {
			var stand *CriteriaStand
			v, stop, held, stand := t.regate(commit, g, approver)
			if stand != nil {
				g.Criteria = stand
			}
			if stop {
				return v
			}
			if held {
				approver = ""
				t.approvalRequested = workflow.Now(t.ctx)
				continue
			}
		}
		if t.humanWaitQueue < versionHumanWaitQueue {
			// a run from before takes a turn at each approval
			t.turnLost = signalled && t.waitsOutOfQueue()
		}
		var met []string
		if g.Criteria != nil {
			_, met, _ = AutoMerge(g, t.newestReview(), t.source)
		}
		var res MergeResult
		v, decided, err := t.mergeAtTurn(&commit, &res, approver, met)
		if decided {
			return v
		}
		if err != nil {
			workflow.GetLogger(t.ctx).Warn("merge", "task", t.taskID, "error", err)
			if err := workflow.ExecuteActivity(t.short, ActivityReportMergeFailure, t.taskID, t.pr.Number, commit, approver, errMessage(err)).Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("report merge failure", "task", t.taskID, "error", err)
			}
			res = MergeResult{Failed: errMessage(err)}
		}
		switch {
		case res.Merged && res.By != "":
			return verdict{final: "done", reason: "pull request merged by " + res.By}
		case res.Merged:
			return verdict{final: "done", reason: "pull request merged by factory-merge after " + approver + "'s approval"}
		case res.Failed != "" && failures >= maxMergeRetries:
			if err := workflow.ExecuteActivity(t.short, ActivityReportMergeRetriesExhausted, t.taskID, t.pr.Number, commit, approver).Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("report merge retries exhausted", "task", t.taskID, "error", err)
			}
			approver = ""
			t.approvalRequested = workflow.Now(t.ctx)
			if t.waitsOutOfQueue() {
				t.leaveForHuman(approvalWaitLeft)
			}
		case res.Failed != "":
			failures++
			timerCtx, cancel := workflow.WithCancel(t.ctx)
			retry, cancelRetry = workflow.NewTimer(timerCtx, mergeRetryAfter), cancel
		case res.MovedHead:
			// Merge voided the granted approval for the moved head
			return verdict{moved: true, reason: res.Refusal}
		case res.Conflict:
			return conflictVerdict(res.Refusal)
		case res.RedHead && t.restageable():
			return verdict{restage: true, reason: res.Refusal}
		default:
			// refused: a new approval wait
			approver = ""
			t.approvalRequested = workflow.Now(t.ctx)
			if t.waitsOutOfQueue() {
				t.leaveForHuman(approvalWaitLeft)
			}
		}
	}
}

// regate runs the gate again, on a press that would merge a plan's
// integration card, for its never-judged criteria, and holds for a
// human's; stand is the gate's stand after its run again, nil when it did
// not run. The gate's findings go where approval's do: stop sends them
// back to the agent; at the cap a new merge ask carries them, since the
// press decided the old one, and held answers. Its card lines, which no
// session settles, ride a new ask too, held. A criterion still without a
// row holds the merge (HoldMerge), held too. Neither lets the merge go. A
// failed first read of the criteria leaves the decision to the merge's
// guard.
func (t *taskRun) regate(commit string, g GateResults, approver string) (v verdict, stop, held bool, stand *CriteriaStand) {
	var never Unjudged
	if err := workflow.ExecuteActivity(t.short, ActivityUnjudged, t.taskID).Get(t.ctx, &never); err != nil {
		workflow.GetLogger(t.ctx).Warn("unjudged criteria", "task", t.taskID, "error", err)
		return verdict{}, false, false, nil
	}
	if len(never.Gate) > 0 {
		var res CriteriaResult
		v, decided, err := t.criteria(&res, commit)
		if err != nil {
			return verdict{final: "failed", reason: "criteria gate: " + errMessage(err)}, true, false, nil
		}
		if decided {
			return v, true, false, nil
		}
		stand, g.Criteria = res.Stand, res.Stand
		var capped, card []string
		if len(res.Findings) > 0 {
			if v, stop := t.onFindings(criteriaStage, g, res.Findings, &capped, &card); stop {
				return v, true, false, stand
			}
		}
		var lines []string
		if len(capped) > 0 {
			lines = slices.Concat(capped, t.history, card)
		}
		if lines = append(lines, res.Card...); len(lines) > 0 {
			if err := t.askAgain(commit, g, lines); err != nil {
				return verdict{final: "failed", reason: "request approval: " + errMessage(err)}, true, false, stand
			}
			held = true
			if len(capped) > 0 {
				return verdict{}, false, true, stand
			}
		}
		never = Unjudged{}
		if err := workflow.ExecuteActivity(t.short, ActivityUnjudged, t.taskID).Get(t.ctx, &never); err != nil {
			workflow.GetLogger(t.ctx).Warn("unjudged criteria", "task", t.taskID, "error", err)
			return verdict{}, false, held, stand
		}
	}
	if len(never.Gate) == 0 && len(never.Human) == 0 {
		return verdict{}, false, held, stand
	}
	if err := workflow.ExecuteActivity(t.short, ActivityHoldMerge, t.taskID, t.pr.Number, commit, approver).Get(t.ctx, nil); err != nil {
		// the press decided the request, so a hold that failed leaves the
		// card waiting with no ask to press: the log names it
		workflow.GetLogger(t.ctx).Error("hold the merge: the ask may be off the human's surface", "task", t.taskID, "error", err)
	}
	return verdict{}, false, true, stand
}

// askAgain files the merge ask on commit again, the press having decided
// the last one: lines first, then the last ask's card lines, then why
// AutoMerge on g leaves the merge to a human, with the last ask's reviews,
// as approve asks. An approval sent before it is none of it.
func (t *taskRun) askAgain(commit string, g GateResults, lines []string) error {
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalApproved).ReceiveAsync(&sig) {
		t.recordIgnored(SignalApproved, sig, "sent before this approval request")
	}
	card := slices.Clone(lines)
	for _, l := range t.askedCard {
		card = appendNew(card, l)
	}
	in := t.asked
	in.Commit, in.Gates, in.WhyHuman = commit, g, slices.Clone(card)
	_, _, unmet := AutoMerge(g, in.Review, t.source)
	for _, l := range unmet {
		in.WhyHuman = appendNew(in.WhyHuman, l)
	}
	if err := workflow.ExecuteActivity(t.short, ActivityRequestApproval, t.taskID, in).Get(t.ctx, nil); err != nil {
		return err
	}
	t.asked, t.askedCard = in, card
	return nil
}

// newestReview is the run's newest model review, none before the first.
func (t *taskRun) newestReview() Review {
	if len(t.reviews) == 0 {
		return Review{}
	}
	return t.reviews[len(t.reviews)-1]
}

// mergeArgs are Merge's arguments: the checked head, and met, the
// conditions the merge gate found on the merge rule auto.
func (t *taskRun) mergeArgs(commit, approver string, met []string) []any {
	return []any{t.taskID, t.pr.Number, commit, approver, t.checkedHead, met}
}

// mergeAtTurn runs Merge into res at a turn the card holds: holdTurn
// before it, and again after a human answered the merge's stop, which
// left the queue (verdict.retake); commit becomes the head the turn
// merges. decided: v is the task's, the turn's or the merge's. A roll
// that newer images were folded into merges nothing: the roll loop cuts
// again (versionFoldBeforeMerge).
func (t *taskRun) mergeAtTurn(commit *string, res *MergeResult, approver string, met []string) (verdict, bool, error) {
	for {
		head, v, stop := t.holdTurn(*commit)
		if stop {
			return v, true, nil
		}
		*commit = head
		if t.rolling && workflow.GetVersion(t.ctx, "fold-before-merge", workflow.DefaultVersion, versionFoldBeforeMerge) >= versionFoldBeforeMerge && t.drainFolds() {
			return verdict{reason: "newer images folded in"}, true, nil
		}
		v, decided, err := t.gateActivity(false, mergeOptions(), res, ActivityMerge, t.mergeArgs(head, approver, met)...)
		if decided || err != nil || !v.retake {
			return v, decided, err
		}
	}
}

// maxMergeRetries bounds the retries of one approval's merge: with
// mergeRetryAfter, an hour.
const maxMergeRetries = 6

// mergeRetryAfter is how long a merge that failed (Forgejo unreachable,
// not refusing) waits before the kept approval is tried again.
const mergeRetryAfter = 10 * time.Minute

// mergeWaitBound is how long a merge refused with 405 "Please try again
// later" (Forgejo's check of the head still running) waits in all, in
// maxMergeWaits sleeps, each followed by a read of the pull request. It
// is not yet sized from a measurement of production's check time: the
// value is a guess.
var mergeWaitBound = 10 * time.Second

// maxMergeWaits is the number of those sleeps.
const maxMergeWaits = 5

// conflictVerdict sends a pull request that no longer merges into main
// back to the agent. The worker bases its commit on the main commit the
// merge brings in, so main's changes, .forgejo/ among them, stay main's.
func conflictVerdict(refusal string) verdict {
	return verdict{reason: "the pull request no longer merges into main", conflict: true, findings: []string{
		"the pull request no longer merges into main: main moved under it (Forgejo: " + refusal + "). " +
			"Merge main into the branch with `git merge origin/main` (the clone's origin/main is main at this session's start), " +
			"resolve every conflict keeping both main's changes and this task's, run the tests of the packages you touched, and end the session. " +
			"Do not rebase, and leave .forgejo/ as the merge brings it from main."}}
}

// mergeOptions: a merge is retried a few times; its last attempt reports
// the failure (timeline, comment) instead of failing, and the workflow
// tries again later with the same approval.
func mergeOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    2 * time.Minute,
		ScheduleToCloseTimeout: 20 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumInterval:        time.Minute,
			MaximumAttempts:        mergeAttempts,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

const mergeAttempts = 5

// recordIgnored records a received signal that does not count.
func (t *taskRun) recordIgnored(name string, sig TaskSignal, why string) {
	detail := map[string]any{"signal": name, "author": sig.Author, "pr": sig.PR, "ignored": why}
	if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
}

// reproOptions: the reproduction activity heartbeats while its pod runs;
// a dead factoryd's attempt is retried once on the next.
func reproOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    reproActivityTimeout,
		ScheduleToCloseTimeout: 2*reproActivityTimeout + time.Minute,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumAttempts:        2,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

// reproActivityTimeout bounds one reproduction attempt: two runs, at the
// base and at the head, each a pod start (an image pull) and the command,
// at most MaxReproTimeout.
const reproActivityTimeout = 2 * (MaxReproTimeout + 10*time.Minute)

// MaxReproTimeout is the longest reproduction command run.
const MaxReproTimeout = 15 * time.Minute

// requestPlanOptions: asking for a plan also proposes its hold-outs, one
// review model call; it heartbeats while the call runs.
func requestPlanOptions() workflow.ActivityOptions {
	budget := policy.ReviewParts*policy.MaxSupervisorTimeout + 10*time.Minute
	return workflow.ActivityOptions{
		HeartbeatTimeout:       2 * time.Minute,
		StartToCloseTimeout:    budget,
		ScheduleToCloseTimeout: 2 * budget,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumAttempts:        3,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

// reviewActivityMax bounds one attempt of a review or audit, whatever the
// parts of its diff: the heartbeat finds a lost worker and a cancel reaches
// the calls; the gate watch alerts at the parts' bound (boundByParts),
// fanOutTripMargin before it at the latest.
const reviewActivityMax = 6 * time.Hour

// fanOutOptions: one review or audit makes a call for each part of its
// diff; it heartbeats.
func fanOutOptions() workflow.ActivityOptions {
	o := reviewOptions()
	o.StartToCloseTimeout, o.ScheduleToCloseTimeout = reviewActivityMax, 3*reviewActivityMax
	return o
}

// reviewOptions: the gate supervisor's call and a screening answer's,
// bounded as a review of policy.ReviewParts calls of the longest
// supervisor_timeout was; they heartbeat, so a cancel reaches the call.
func reviewOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		HeartbeatTimeout:       2 * time.Minute,
		StartToCloseTimeout:    policy.ReviewParts*policy.MaxSupervisorTimeout + 2*time.Minute,
		ScheduleToCloseTimeout: 3*policy.ReviewParts*policy.MaxSupervisorTimeout + 10*time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumAttempts:        3,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

// race runs a long activity. It races the terminal signals: when one
// decides the task, the activity is cancelled (RunSession then deletes
// its pod and namespace and revokes its credentials; the workflow waits
// for that) and the decision returned. It takes the gate supervisor's
// trips too.
func (t *taskRun) race(opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	return t.watch(true, opts, out, activity, args...)
}

// gateActivity runs a long gate's activity: WaitChecks, GateReproduction
// and ModelReview race the terminal signals (terminal), Merge does not.
// It takes the gate supervisor's trips, and a human's answer to its escalation runs the gate again with the same
// arguments (a merge keeps its approval); a change request sent meanwhile
// goes back to the agent. A merge whose wait left the merge queue returns
// on the answer instead, undecided with retake: its caller takes the turn
// again (mergeAtTurn).
func (t *taskRun) gateActivity(terminal bool, opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	for {
		var v verdict
		var decided bool
		var err error
		if terminal {
			v, decided, err = t.race(opts, out, activity, args...)
		} else {
			v, decided, err = t.watch(false, opts, out, activity, args...)
		}
		if !decided || v.escalate.Reason == "" {
			return v, decided, err
		}
		t.askFacts = v.escalate.Asked
		if v, stop := t.gateEscalated(v.escalate); stop {
			return v, true, nil
		}
		if activity == ActivityMerge && t.turnLost {
			return verdict{retake: true}, false, nil
		}
	}
}

// reproduction runs the reproduction gate on commit into out: a sandbox
// that could not start asks the human (its start escalation), and the
// answer runs the gate again, as gateEscalated's.
func (t *taskRun) reproduction(out *ReproResult, commit string) (verdict, bool, error) {
	for {
		*out = ReproResult{}
		v, decided, err := t.gateActivity(true, reproOptions(), out, ActivityGateReproduction, t.taskID, t.pr.Number, commit)
		if decided || err != nil || out.Escalate == "" {
			return v, decided, err
		}
		if v, stop := t.gateEscalated(Stop{Reason: out.Escalate, Kind: CaseOther, Facts: map[string]any{"gate": ActivityGateReproduction}}); stop {
			return v, true, nil
		}
	}
}

// criteria runs the criteria gate on commit into out: a sandbox that
// could not start asks the human (its start escalation), and the answer
// runs the gate again, as gateEscalated's. A hold-out red or unrunnable
// at the head goes to the settlement activity before the gate's verdict
// stands: its escalation or its findings decide the card, anything else
// runs the gate again.
func (t *taskRun) criteria(out *CriteriaResult, commit string) (verdict, bool, error) {
	for {
		*out = CriteriaResult{}
		v, decided, err := t.gateActivity(true, reproOptions(), out, ActivityGateCriteria, t.taskID, t.pr.Number, commit, t.checkedHead)
		if err != nil {
			return v, decided, err
		}
		if decided {
			return v, true, nil
		}
		if out.Escalate != "" {
			if v, stop := t.gateEscalated(Stop{Reason: out.Escalate, Kind: CaseOther}); stop {
				return v, true, nil
			}
			continue
		}
		if len(out.Holdouts) == 0 {
			return v, decided, nil
		}
		var res HoldoutSettlement
		// SettleHoldouts, which only a history that recorded hold-out reds
		// calls, settles at once: a short activity's options bound it
		v, decided, err = t.gateActivity(true, finishOptions(), &res, ActivityHoldoutSettlement, t.taskID, t.cfg.PolicyVersion, t.pr.Number, commit, out.Holdouts)
		if err != nil {
			return v, decided, err
		}
		if decided {
			return v, true, nil
		}
		switch {
		case res.Ask != "":
			if v, stop := t.gateEscalated(Stop{Reason: res.Ask, Kind: CaseOther}); stop {
				return v, true, nil
			}
		case len(res.Findings) > 0:
			return verdict{findings: res.Findings, reason: "the hold-out settlement has findings", requested: true}, true, nil
		}
		continue // settled, or the answer said run it again: the gate runs again
	}
}

// gateEscalated waits on the human a gate supervisor's escalation asks:
// stop with the task's verdict when the answer decides it (a close, or a
// change request back to the agent), else the task is in review again and
// the gate runs again.
func (t *taskRun) gateEscalated(s Stop) (verdict, bool) {
	return t.gateAnswered(t.awaitHuman(s, nil))
}

// gateAnswered goes on from the human's answer to a gate's escalation, as
// gateEscalated describes. A successor chosen there
// closes the card into one, a close waits for the issue's close,
// rerun_checks runs the head's checks again and takes the head the rerun
// made through the gates, and a handover sets the next session's model
// before the gate runs again.
func (t *taskRun) gateAnswered(final, why string, changes []string) (verdict, bool) {
	res := t.takeResolution()
	switch {
	case final != "":
		return verdict{final: final, reason: why}, true
	case len(changes) > 0:
		return verdict{findings: changes, reason: "changes requested", requested: true, by: t.changesBy}, true
	case res != nil && res.Action == ActSuccessor:
		final, why := t.closeIntoSuccessor("")
		return verdict{final: final, reason: why}, true
	case res != nil && res.Action == ActClose:
		final, why := t.awaitClose()
		return verdict{final: final, reason: why}, true
	case res != nil && res.Action == ActRerunChecks:
		head := t.head
		if err := workflow.ExecuteActivity(t.short, ActivityRerunChecks, t.taskID, head).Get(t.ctx, &head); err != nil {
			return verdict{final: "failed", reason: "re-run the checks: " + errMessage(err)}, true
		}
		t.rerunHead = head
		// the gates beside the old head's checks stop: the new head's
		// checks wait runs its own
		t.cancelBeside(checksFailed)
		return t.verify(head), true
	case res != nil && res.Action == ActHandover:
		t.nextModel = t.handoverModel("", res.Args)
	}
	if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
		return verdict{final: "failed", reason: "set in-review: " + errMessage(err)}, true
	}
	return verdict{}, false
}

// watch runs the activity until it returns, a terminal signal decides the
// task (terminal), or the gate supervisor stops it. decided: the verdict
// is the task's, the activity cancelled and waited for.
func (t *taskRun) watch(terminal bool, opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	// trips of runs that ended before this one: none is its own; a
	// gate beside the checks wait keeps its own, the rest are dropped
	var trip GateTrip
	for workflow.GetSignalChannel(t.ctx, SignalGateBound).ReceiveAsync(&trip) {
		t.keepTrip(trip)
	}
	return t.watchRuns(terminal, t.startGate(opts, activity, args...), out)
}

// startGate schedules a long gate's activity, which a cancel waits for.
// The run's activity id is the activity's name and the run's number among
// its runs, which the run's trips carry.
func (t *taskRun) startGate(opts workflow.ActivityOptions, activity string, args ...any) *gateRun {
	ctx, cancel := workflow.WithCancel(t.ctx)
	opts.WaitForCancellation = true
	if t.gateRuns == nil {
		t.gateRuns = map[string]int{}
	}
	t.gateRuns[activity]++
	opts.ActivityID = fmt.Sprintf("%s-%d", activity, t.gateRuns[activity])
	return &gateRun{activity: activity, opts: opts, args: args, cancel: cancel,
		future: workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, opts), activity, args...)}
}

// watchRuns waits for run as watch describes, the gate supervisor's trips
// of run taken, those kept for it first: run and each gate still running
// beside the checks wait have their own supervision, a trip asked about
// when it comes in its run's own supervisor call, so no run's trip waits
// for another run's answer. A
// beside gate's wait and retry act on it at once and its cancel ends the
// task, as run's do; its escalation asks the human at once while run goes
// on (askBeside). A beside gate's answer that comes after its call ended
// changes nothing, as run's.
func (t *taskRun) watchRuns(terminal bool, run *gateRun, out any) (verdict, bool, error) {
	trips := workflow.GetSignalChannel(t.ctx, SignalGateBound)
	for {
		runs := []*gateRun{run}
		for _, f := range t.beside {
			if f.gateRun != run && f.asked.Reason == "" && !f.future.IsReady() {
				runs = append(runs, f.gateRun)
			}
		}
		done, kept := false, false
		var answered *gateRun
		sel := workflow.NewSelector(t.ctx)
		sel.AddFuture(run.future, func(workflow.Future) { done = true })
		if terminal {
			for _, n := range []string{SignalPRMerged, SignalPRClosed, SignalIssueClosed} {
				sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
			}
		}
		for _, r := range runs {
			if r.asking != nil {
				sel.AddFuture(r.asking, func(workflow.Future) { answered = r })
			}
			kept = kept || r.asking == nil && len(r.trips) > 0
		}
		if kept {
			// a trip kept for a run is taken at once
			sel.AddDefault(func() {})
		} else {
			sel.AddReceive(trips, func(workflow.ReceiveChannel, bool) {})
		}
		sel.Select(t.ctx)
		if done {
			return verdict{}, false, run.future.Get(t.ctx, out)
		}
		if terminal {
			if final, reason, ok := t.decided(); ok {
				run.cancel()
				_ = run.future.Get(t.ctx, nil)
				return verdict{final: final, reason: reason}, true, nil
			}
		}
		if answered != nil {
			d := t.gateAnswer(answered.asking)
			answered.asking = nil
			if answered != run && answered.future.IsReady() {
				continue
			}
			v, stop := t.actOnGate(answered.trip, d, answered)
			if stop && answered != run && v.escalate.Reason != "" {
				t.askFacts = v.escalate.Asked
				v, stop = t.askBeside(answered, v.escalate)
			}
			if stop {
				run.cancel()
				_ = run.future.Get(t.ctx, nil)
				return v, true, nil
			}
			continue
		}
		for _, r := range runs {
			if r.asking == nil && len(r.trips) > 0 {
				r.trip, r.trips = r.trips[0], r.trips[1:]
				r.asking = t.askGate(r.trip, r)
			}
		}
		var trip GateTrip
		for trips.ReceiveAsync(&trip) {
			i := slices.IndexFunc(runs, func(r *gateRun) bool { return r.owns(trip) })
			switch {
			case i < 0:
				t.keepTrip(trip)
			case runs[i].asking != nil:
				runs[i].trips = append(runs[i].trips, trip)
			default:
				runs[i].trip, runs[i].asking = trip, t.askGate(trip, runs[i])
			}
		}
	}
}

// gateRun is one run of a long gate's activity: the call, the trips kept
// for it while the workflow awaited another activity (a gate beside the
// checks wait) or while its supervisor call ran, that call on trip
// (watchRuns), and what it used of the gate supervisor.
type gateRun struct {
	activity        string
	opts            workflow.ActivityOptions
	args            []any
	future          workflow.Future
	cancel          workflow.CancelFunc
	trips           []GateTrip
	asking          workflow.Future
	trip            GateTrip
	waited, retried bool
}

// owns: trip is one of the run's, by the activity id the run has,
// else by the activity's name.
func (r *gateRun) owns(trip GateTrip) bool {
	if r.opts.ActivityID != "" {
		return trip.ActivityID == r.opts.ActivityID
	}
	return trip.Activity == r.activity
}

// dropTrips resolves the gate_bound alert of each trip no run takes:
// its run ended before the gate supervisor took
// it. The calls run beside the workflow, so a store that does not answer
// holds no wait; endTrips joins them. A run from before the change
// leaves the alerts open.
func (t *taskRun) dropTrips(trips ...GateTrip) {
	for _, trip := range trips {
		t.drops = append(t.drops, workflow.ExecuteActivity(t.short, ActivityDropTrip, t.taskID, trip))
	}
}

// endTrips drops the trips no run took, their runs ended with the task,
// and waits for every drop, so none is abandoned with the workflow.
func (t *taskRun) endTrips() {
	for {
		var trip GateTrip
		for workflow.GetSignalChannel(t.ctx, SignalGateBound).ReceiveAsync(&trip) {
			t.dropTrips(trip)
		}
		if len(t.drops) == 0 {
			return
		}
		for _, f := range t.drops {
			if err := f.Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("resolve a dropped trip's alert", "task", t.taskID, "error", err)
			}
		}
		t.drops = nil
	}
}

// askGate starts SuperviseGate on one trip of the running activity.
func (t *taskRun) askGate(trip GateTrip, run *gateRun) workflow.Future {
	// a session's wait would trip again past its own start-to-close, and
	// so would any wait whose doubled bound outlasts the attempt (a merge:
	// 2 x 90 s against 2 min; the checks wait from versionChecksWait on,
	// whose poll ends a minute after the first trip's supervisor budget, so
	// a second wait could not run, offers none);
	// a retry on the last attempt would fail the activity
	maxAttempts := run.opts.RetryPolicy.MaximumAttempts
	in := GateSupervision{Trip: trip, Input: run.args, CanWait: !run.waited && trip.Activity != ActivityRunSession && 2*trip.Bound < run.opts.StartToCloseTimeout &&
		!(trip.Activity == ActivityWaitChecks && t.checksWait >= versionChecksWait),
		CanRetry: !run.retried && (maxAttempts == 0 || trip.Attempt < maxAttempts), PolicyVersion: t.cfg.PolicyVersion}
	return workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, reviewOptions()), ActivitySuperviseGate, t.taskID, in)
}

// GateStopped opens the gate supervisor's escalation.
const GateStopped = "The gate supervisor stopped "

// gateAnswer waits for SuperviseGate's decision; a failed call escalates.
func (t *taskRun) gateAnswer(ask workflow.Future) GateDecision {
	var d GateDecision
	if err := ask.Get(t.ctx, &d); err != nil {
		return GateDecision{Action: ActionEscalate, Diagnosis: "the gate supervisor failed: " + errMessage(err),
			Recommendation: "look at the activity and its alert yourself"}
	}
	return d
}

// CheckinReason is the stop of a check-in that stopped for a human: its
// kind, its reason and the work state, the findings and the review's
// verdict; capStop is the check-in spend stop it is (checkinStopOf).
// CheckinReason is the stop of a check-in of kind that asks reason, at the
// time cap when cap is the time cap's, with the work state of findings and
// review.
func CheckinReason(kind, reason string, cap time.Duration, findings []CheckFinding, review *Review) Stop {
	s := checkinCase(kind, false, "check-in: "+kind+": "+reason+workStateLines(findings, review))
	if s.Kind == CaseCheckinFailed && kind != CheckUnreadable {
		s.Facts[FactAtCap] = true
	}
	if cap > 0 {
		s.Facts[FactCap] = cap.String()
	}
	return s
}

// checkinCase is the stop of a check-in of kind that asks reason: a failed
// check-in's, a spend stop's at capStop (checkinStopOf) as the cap's
// failure, the deadlock's of a repeat, the budget's share, a policy
// class's, else a check-in's that hands the card up.
func checkinCase(kind string, deadlock bool, reason string) Stop {
	s := Stop{Reason: reason, Kind: CaseCheckinHuman, Facts: map[string]any{"reason_kind": kind}}
	switch {
	case checkinFailedKind(kind):
		s.Kind = CaseCheckinFailed
	case deadlock:
		s.Kind, s.Facts = CaseFindingsRepeated, nil
	case kind == CheckSpend:
		s.Kind, s.Facts = CaseCheckinShare, nil
	case kind == CheckPolicyClass:
		s.Kind = CasePolicyClass
	}
	return s
}

// GateStopReason is the gate supervisor's escalation of trip, decided as d.
// The supervisor's words stand on one line each, so every line opening is
// the code's.
func GateStopReason(trip GateTrip, d GateDecision) Stop {
	reason := fmt.Sprintf(GateStopped+"%s (attempt %d) past its bound of %s: %s", trip.Activity, trip.Attempt, trip.Bound,
		strings.ReplaceAll(d.Diagnosis, "\n", " "))
	return Stop{Reason: reason, Kind: CaseGateStop,
		Facts: map[string]any{"gate": trip.Activity, FactAttempt: int(trip.Attempt), FactBound: trip.Bound.String(), FactDiagnosis: strings.ReplaceAll(d.Diagnosis, "\n", " ")}}
}

// gateStop is the gate supervisor's stop of trip decided as d, the refused
// review's when the newest review of the head refused it with findings: its
// face then offers to overrule the review.
func (t *taskRun) gateStop(trip GateTrip, d GateDecision) Stop {
	s := GateStopReason(trip, d)
	if t.reviewRefused() {
		s.Facts[FactReviewRefused] = true
	}
	return s
}

// reviewRefused says the newest model review of the head refused it with
// findings.
func (t *taskRun) reviewRefused() bool {
	if len(t.reviews) == 0 {
		return false
	}
	last := t.reviews[len(t.reviews)-1]
	return (last.Commit == "" || last.Commit == t.head) && last.Verdict == "concerns" && len(last.Findings) > 0
}

// GateAsked are the typed facts of the gate supervisor's escalation d: its
// recommendation and the answer it names, which the stop's case keeps.
func GateAsked(d GateDecision) *AskFacts {
	if d.Recommendation == "" && d.Answer == "" {
		return nil
	}
	return &AskFacts{Recommendation: d.Recommendation, Answer: d.Answer}
}

// actOnGate takes the decision on the still running activity: stop with
// the task's verdict on cancel and escalate.
func (t *taskRun) actOnGate(trip GateTrip, d GateDecision, run *gateRun) (verdict, bool) {
	switch d.Action {
	case ActionWait:
		run.waited = true
	case ActionRetry:
		run.retried = true
	case ActionCancel:
		return verdict{final: "failed", reason: "the gate supervisor cancelled " + trip.Activity + ": " + d.Diagnosis, cancelled: true}, true
	case ActionEscalate:
		if workflow.GetVersion(t.ctx, "gate-asked", workflow.DefaultVersion, versionGateAsked) < versionGateAsked {
			// a run from before the change keeps the recommendation and the
			// answer as lines of the reason, as its history holds them
			s := t.gateStop(trip, d)
			if d.Recommendation != "" {
				s.Reason += "\nRecommendation: " + strings.ReplaceAll(d.Recommendation, "\n", " ")
			}
			if d.Answer != "" {
				s.Reason += "\nAnswer: " + d.Answer
			}
			return verdict{escalate: s}, true
		}
		s := t.gateStop(trip, d)
		s.Asked = GateAsked(d)
		return verdict{escalate: s}, true
	}
	return verdict{}, false
}

// sessionWaitBound is the time a session's activity holds past the card's
// agent time for what spends none of it (versionRunningClock): the waits
// for its pods to start and between its retries (the wait for a node is a
// step of its own from versionRoomStep). A longer wait shortens the session's own time, and one past the window ends the
// activity, a failed session that costs what its sessions ran.
const sessionWaitBound = time.Hour

// awaitRoomOptions: the room wait is no session and no gate, so it has no
// window and no bound; it heartbeats, and a factoryd that dies mid-wait
// misses them and the wait starts again.
func awaitRoomOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout: 30 * 24 * time.Hour,
		HeartbeatTimeout:    2 * time.Minute,
		RetryPolicy:         &temporal.RetryPolicy{InitialInterval: 10 * time.Second, MaximumInterval: time.Minute},
	}
}

// runSession runs a session activity (RunSession, RunPlan, RunReport) as
// race does. From versionRoomStep it first waits for room in a step of its
// own, and waits again when the activity found its room gone.
func (t *taskRun) runSession(opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	if t.roomStep < versionRoomStep {
		return t.race(opts, out, activity, args...)
	}
	for {
		if v, decided, err := t.race(awaitRoomOptions(), nil, ActivityAwaitRoom, t.taskID); decided || err != nil {
			return v, decided, err
		}
		v, decided, err := t.race(opts, out, activity, args...)
		if !decided && roomLost(err) {
			continue
		}
		return v, decided, err
	}
}

// sessionCharge is the agent time the session activity scheduled at began
// costs the card: under versionRunningClock the time its sessions ran from
// their pods running (ActivityRunningTime), the same after a failed
// activity, none when it cannot be read; before it the wall time since
// began, less checkin, a start check-in's time.
func (t *taskRun) sessionCharge(began time.Time, checkin time.Duration) time.Duration {
	if t.runningClock < versionRunningClock {
		return workflow.Now(t.ctx).Sub(began) - checkin
	}
	var ran time.Duration
	if err := workflow.ExecuteActivity(t.short, ActivityRunningTime, t.taskID, began).Get(t.ctx, &ran); err != nil {
		workflow.GetLogger(t.ctx).Warn("running time", "task", t.taskID, "error", err)
	}
	return ran
}

// sessionOptions: the RunSession activity heartbeats; a factoryd that dies
// mid-session misses heartbeats, and Temporal retries the attempt on the
// next worker, which resumes from the dead session's heartbeat. Retries
// share one schedule-to-close budget: the task's remaining agent time.
func (t *taskRun) sessionOptions(remaining time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    remaining + sessionGrace,
		ScheduleToCloseTimeout: remaining + sessionGrace,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: 10 * time.Second,
			// every factoryd restart costs the session one attempt (a detach
			// and a reattach, roadmap 222, item 2)
			MaximumAttempts:        10,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

// copyUpstreamTimeout is how long one copy of the build inputs may run.
const copyUpstreamTimeout = 30 * time.Minute

// copyUpstream copies what commit adds to the build inputs into the store,
// at versionUpstreamCopy alone; a line the copy cannot make is the card's
// finding, and the run goes on.
func (t *taskRun) copyUpstream(commit string) error {
	if t.upstreamCopy != versionUpstreamCopy || slices.Contains(t.copiedHeads, commit) {
		return nil
	}
	ctx := workflow.WithActivityOptions(t.ctx, workflow.ActivityOptions{
		StartToCloseTimeout: copyUpstreamTimeout,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumAttempts:        3,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	})
	var findings []string
	if err := workflow.ExecuteActivity(ctx, ActivityCopyUpstreamImages, t.taskID, commit).Get(ctx, &findings); err != nil {
		return err
	}
	t.copiedHeads = append(t.copiedHeads, commit)
	if len(findings) > 0 {
		t.recordFindings("upstream-copy", "card", 0, findings)
		t.remember("upstream-copy", 0, findings)
	}
	return nil
}

// checksPollMargin is how long the checks wait's poll ends before its
// activity's deadline.
const checksPollMargin = time.Minute

// legacyChecksTimeout is the checks wait's limit for a run from before
// versionChecksWait.
const legacyChecksTimeout = 45 * time.Minute

// checksBound is how long the checks wait runs before the gate watch trips:
// the bound of the card's project (waits.checks, policy.Tree.ChecksBound);
// a run from before versionChecksWait keeps 45m.
func (t *taskRun) checksBound() time.Duration {
	if t.checksWait < versionChecksWait {
		return legacyChecksTimeout
	}
	return cmp.Or(t.cfg.Task.ChecksBound, policy.DefaultWaits.Checks)
}

// checksOptions: the checks wait outlives its bound by the gate
// supervisor's whole budget, so the trip at the bound is the one stop path
// (versionChecksWait): its start-to-close is the bound, a minute of the
// supervisor's reads (bundleReads), the pinned supervisor_timeout and two
// minutes; its poll ends one minute before that. A run from before keeps
// its recorded 45m + 1m.
func (t *taskRun) checksOptions() workflow.ActivityOptions {
	timeout := t.checksBound() + checksPollMargin
	if t.checksWait >= versionChecksWait {
		timeout += bundleReads + cmp.Or(t.cfg.Task.SupervisorTimeout, policy.MaxSupervisorTimeout) + time.Minute
	}
	return workflow.ActivityOptions{
		StartToCloseTimeout:    timeout,
		ScheduleToCloseTimeout: timeout,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumAttempts:        5,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

// decided drains the terminal signals without blocking and reports the
// decision they make, if any. It runs before every attempt, before a pull
// request is opened and after the checks, so a merge or a rejection is
// never overridden by another attempt.
func (t *taskRun) decided() (final, reason string, ok bool) {
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalPRMerged).ReceiveAsync(&sig) {
		if final, reason, ok := t.decide(SignalPRMerged, sig); ok {
			return final, reason, true
		}
	}
	for workflow.GetSignalChannel(t.ctx, SignalPRClosed).ReceiveAsync(&sig) {
		if final, reason, ok := t.decide(SignalPRClosed, sig); ok {
			return final, reason, true
		}
	}
	if workflow.GetSignalChannel(t.ctx, SignalIssueClosed).ReceiveAsync(&sig) {
		return t.decide(SignalIssueClosed, sig)
	}
	return "", "", false
}

// decide is the verdict one received terminal signal makes, counted as
// decided counts it: ok false when it does not count (another pull
// request's event). An issue's close always decides, by whether its pull
// request merged.
func (t *taskRun) decide(name string, sig TaskSignal) (final, reason string, ok bool) {
	switch name {
	case SignalPRMerged:
		if t.counted(name, sig) {
			return "done", "pull request merged", true
		}
	case SignalPRClosed:
		if t.counted(name, sig) {
			return "failed", "pull request closed without merge", true
		}
	case SignalIssueClosed:
		t.counted(name, sig)
		final, reason, _ := t.issueClosed()
		return final, reason, true
	}
	return "", "", false
}

// changeRequested phrases a reviewer's change request as a finding, the
// same way from a signal and from Reconcile so the two coincide.
func changeRequested(author, body string, at time.Time) string {
	return "reviewer " + author + " requested changes" + dated(at) + ": " + body
}

// drainChanges coalesces every pending change request (one review with
// many comments sends many) into one findings list for one attempt. Its
// writer (changesBy) is the newest person among them, else the newest
// writer: a person's request drained with the project agent's keeps its
// rung 3 draw at a cap.
func (t *taskRun) drainChanges() []string {
	var out []string
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalChangesRequested).ReceiveAsync(&sig) {
		if t.counted(SignalChangesRequested, sig) {
			out = append(out, changeRequested(sig.Author, sig.Body, sig.At))
			if len(out) == 1 || isPerson(sig.Author) || !isPerson(t.changesBy) {
				t.changesBy = sig.Author
			}
		}
	}
	return out
}

// awaitDecision blocks, at no cost, until a terminal signal decides the
// task or a reviewer requests changes.
func (t *taskRun) awaitDecision() (final, reason string, findings []string) {
	for {
		sel := workflow.NewSelector(t.ctx)
		for _, n := range []string{SignalPRMerged, SignalPRClosed, SignalIssueClosed, SignalChangesRequested} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		sel.Select(t.ctx)
		if final, reason, ok := t.decided(); ok {
			return final, reason, nil
		}
		if findings := t.drainChanges(); len(findings) > 0 {
			return "", "", findings
		}
	}
}

// awaitClose waits for the issue's close a close resolution made
// (versionCases): Act closed the issue before it resolved the case, and
// the run ends on its issue_closed. A change request that comes first
// changes nothing on a closing card.
func (t *taskRun) awaitClose() (final, why string) {
	for {
		if final, why, _ := t.awaitDecision(); final != "" {
			return final, why
		}
	}
}

// awaitHuman escalates the task with stop s and the agent's choices, if any, and
// blocks, at no cost, until a human answers on the issue (a comment newer
// than the escalation and the rest of its burst, or a change request on
// the task's PR) or a terminal signal decides the task. answer is the
// change requests; the human's answers go to t.answers,
// or into answer before it, each tagged with the escalation's question,
// its first line, as Reconcile tags it (answersFrom).
func (t *taskRun) awaitHuman(s Stop, choices []string) (final, why string, answer []string) {
	return t.awaitHumanUntil(s, choices, nil)
}

// awaitHumanAgain is awaitHuman of a healed run that asks question again
// (healedReason), the one Reconcile read as the last asked; its answers
// answer question, as Reconcile tags them.
func (t *taskRun) awaitHumanAgain(question string, choices []string) (final, why string, answer []string) {
	question = cmp.Or(question, EscalationQuestion(HealedReason))
	if err := t.ask(restartStop, question, choices); err != nil {
		return "failed", escalateFailed + errMessage(err), nil
	}
	return t.awaitAnswer(question, nil)
}

// waitEnd ends a wait for a human on its own, with no answer: a cap's
// own end (capWait) or an image's arrival (imageReady). name says what
// ended it, and said are the instants name names.
type waitEnd interface {
	start(t *taskRun)
	add(sel workflow.Selector)
	over() bool
	stop()
	name() string
	said() Moments
}

// awaitHumanUntil is awaitHuman that also ends, with no answer, when end
// does, and nil never does. A stop rung 0
// resolved waits for nothing (versionCases).
func (t *taskRun) awaitHumanUntil(s Stop, choices []string, end waitEnd) (final, why string, answer []string) {
	question := EscalationQuestion(s.Reason)
	if t.askFacts != nil && t.askFacts.Question != "" {
		question = t.askFacts.Question
	}
	if err := t.ask(s, question, choices); err != nil {
		return "failed", escalateFailed + errMessage(err), nil
	}
	if t.resolution != nil {
		return "", "", nil
	}
	return t.awaitAnswer(question, end)
}

// queuedCase is a case_resolved this run took for a case it did not wait
// on (versionCaseQueue): its signal, and when the answer came.
type queuedCase struct {
	signal CaseSignal
	at     time.Time
}

// queueResolved keeps c, the answer of a case the run does not wait on,
// for the wait that comes to the case (versionCaseQueue).
func (t *taskRun) queueResolved(c CaseSignal, at time.Time) {
	if t.caseQueue < versionCaseQueue {
		return
	}
	if t.resolvedQueue == nil {
		t.resolvedQueue = map[int64]queuedCase{}
	}
	t.resolvedQueue[c.CaseID] = queuedCase{signal: c, at: at}
}

// drainReverify reads the answers that came during the approval wait
// (versionApprovalReverify): true when one asks to check the work again
// (ActReverify). Another answer waits for the wait that comes to its case.
func (t *taskRun) drainReverify() bool {
	again := false
	var done TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalCaseResolved).ReceiveAsync(&done) {
		if c := done.Case; c != nil && c.CaseID != 0 {
			t.answerBeside(c.CaseID, c.Res)
			if c.Res.Action == ActReverify {
				again = true
			} else {
				t.queueResolved(*c, done.At)
			}
		}
		done = TaskSignal{}
	}
	return again
}

// ask escalates the task with stop s, whose reason asks question, and the
// agent's choices, if any: only comments newer than its comment answer
// it (answerOf). The stop opens its case (OpenTrip). The
// resolution of one rung 0 resolved is the run's, and no one was asked,
// else the run waits on the case and its ask's comment. At versionCaseQueue
// a wait that comes to a case whose answer came while the run waited on
// another takes it at once, as one taken live. A card at its turn that
// waits for the human leaves the merge queue (versionHumanWaitQueue); a
// stop answered at once is no wait, and the card keeps its turn.
func (t *taskRun) ask(s Stop, question string, choices []string) error {
	t.resolution, t.caseID = nil, 0
	var out TripOutcome
	in := s.Input()
	if t.askFacts != nil {
		in.Asked, t.askFacts = t.askFacts, nil
	}
	in.TaskID, in.Choices, in.Head, in.CheckinStop, in.Death = t.taskID, choices, t.head, t.checkinStop, t.death
	if t.floorModel != nil && workflow.GetVersion(t.ctx, "trip-model", workflow.DefaultVersion, versionTripModel) >= versionTripModel {
		in.Model = *t.floorModel
	}
	t.checkinStop = ""
	if t.tripMark != nil {
		if in.Extra == nil {
			in.Extra = map[string]any{}
		}
		in.Extra[FactCheckinMark], t.tripMark = *t.tripMark, nil
	}
	if err := workflow.ExecuteActivity(t.short, ActivityOpenTrip, in).Get(t.ctx, &out); err != nil {
		return err
	}
	if out.Resolution != nil {
		t.resolution = out.Resolution
		return nil
	}
	t.caseID, t.escalation = out.CaseID, out.Comment
	t.anchors = append(t.anchors, anchor{comment: t.escalation, question: question})
	if q, ok := t.resolvedQueue[out.CaseID]; ok && t.caseQueue >= versionCaseQueue {
		// the answer came while the run waited on another case: this wait
		// takes it at once, as one taken live (versionCaseQueue)
		delete(t.resolvedQueue, out.CaseID)
		res := q.signal.Res
		t.resolution = &res
		if note := strings.TrimSpace(res.Note); note != "" || q.signal.Comment != 0 {
			t.insertAnswer(t.resolutionKey(q.signal.CaseID, q.signal.Comment), answerText(q.signal.By, question, cmp.Or(note, res.Sentence()), q.at))
		}
	}
	if t.resolution == nil && t.inTurn && t.humanWaitQueue >= versionHumanWaitQueue {
		t.leaveForHuman(humanWaitLeft)
	}
	return nil
}

// newestAnchor is the comment of the newest question the run asked.
func (t *taskRun) newestAnchor() int64 {
	var newest int64
	for _, a := range t.anchors {
		if !a.request {
			newest = max(newest, a.comment)
		}
	}
	return newest
}

// takeFaced takes a case_faced signal (versionCaseFaced, read where the
// signal is taken, so a run that waited on a case before the change takes
// it as well): the comment of a face posted after the trip returned
// becomes the escalation the wait counts replies after, and the comment of
// the gate beside the checks whose ask the case is. The face of the case
// that asks the wait's question again makes that case the wait's
// (versionAskedAgainCase). It answers whether the wait's own case was
// faced.
func (t *taskRun) takeFaced(sig TaskSignal, question string, stopped ...*besideRun) bool {
	c := sig.Case
	if c == nil || c.Comment == 0 || workflow.GetVersion(t.ctx, "case-faced", workflow.DefaultVersion, versionCaseFaced) < versionCaseFaced {
		return false
	}
	for _, f := range slices.Concat(t.beside, stopped) {
		if f.caseID == c.CaseID && f.comment == 0 {
			f.comment = c.Comment
			t.anchors = append(t.anchors, anchor{comment: c.Comment, question: EscalationQuestion(f.asked.Reason)})
		}
	}
	if t.askedAgainCase(c) {
		t.caseID = c.CaseID
	}
	if t.caseID == 0 || c.CaseID != t.caseID || c.Comment <= t.escalation {
		return false
	}
	t.escalation = c.Comment
	t.anchors = append(t.anchors, anchor{comment: c.Comment, question: question})
	return true
}

// takeResolution is the resolution the last wait took, which it clears:
// nil for none.
func (t *taskRun) takeResolution() *Resolution {
	res := t.resolution
	t.resolution = nil
	if res != nil && len(res.Verdicts) > 0 && workflow.GetVersion(t.ctx, "case-verdicts", workflow.DefaultVersion, versionCaseVerdicts) >= versionCaseVerdicts {
		t.checkinVerdicts = append(t.checkinVerdicts, res.Verdicts)
		if len(t.reviews) > 0 {
			t.reviews[len(t.reviews)-1].Verdicts = res.Verdicts
		}
	}
	return res
}

// handoverModel is the model a handover's args name against model, the
// session's: the stronger rung's, the cheap rung's, or model itself.
func (t *taskRun) handoverModel(model string, args map[string]any) string {
	switch args["model"] {
	case "stronger":
		return t.cfg.Models.Stronger
	case "cheaper":
		return t.cfg.Models.Start
	}
	return model
}

// awaitAnswer is awaitHumanUntil's wait for the answer to the escalation
// asked last, which asked question. A person's replan of a direct coding
// card ends it with the switch to the planner. The case's resolution
// (case_resolved) ends it at once, as does that of the case that asks its
// question again, which becomes the wait's (versionAskedAgainCase), its
// note an answer under the comment that carries it, so the webhook's copy
// of that comment is no second answer. A plain comment is a continue with
// it as the note, and a wait that ends on its own withdraws its case.
func (t *taskRun) awaitAnswer(question string, end waitEnd) (final, why string, answer []string) {
	if end != nil {
		end.start(t)
		defer end.stop()
	}
	wake := []string{SignalPRMerged, SignalPRClosed, SignalIssueClosed, SignalChangesRequested, SignalHumanComment, SignalCaseResolved, SignalCaseFaced}
	t.inCaseWait, t.kept = true, nil
	defer t.leaveWait("")
	replans := t.replans()
	if replans {
		wake = append(wake, SignalToPlan)
	}
	// resolved: a case_resolved of the wait's case came (versionCases)
	resolved := false
	pass := func() (heard []int64, stop bool) {
		if final, why, stop = t.decided(); stop {
			return nil, true
		}
		// before the comments: a switch records those that came with it
		// as written before it
		if replans {
			if sw, step, ok := t.takeToPlan(); ok {
				if final, why, stop = t.switchFromWait(sw, step, "waiting-human"); stop {
					return nil, true
				}
			}
		}
		var shown TaskSignal
		var replay []TaskSignal
		for workflow.GetSignalChannel(t.ctx, SignalCaseFaced).ReceiveAsync(&shown) {
			if t.takeFaced(shown, question) {
				replay, t.kept = append(replay, t.kept...), nil
			}
			shown = TaskSignal{}
		}
		var done TaskSignal
		for workflow.GetSignalChannel(t.ctx, SignalCaseResolved).ReceiveAsync(&done) {
			if c := done.Case; c != nil && c.CaseID != 0 {
				t.answerBeside(c.CaseID, c.Res)
			}
			switch c := done.Case; {
			case c != nil && t.caseID != 0 && (c.CaseID == t.caseID || t.askedAgainCase(c)):
				t.caseID = c.CaseID
				res := c.Res
				t.resolution, resolved = &res, true
				if note := strings.TrimSpace(res.Note); note != "" || c.Comment != 0 {
					t.insertAnswer(t.resolutionKey(c.CaseID, c.Comment), answerText(c.By, question, cmp.Or(note, res.Sentence()), done.At))
				}
				heard = append(heard, c.Comment)
			case c != nil && c.CaseID != 0:
				t.queueResolved(*c, done.At)
			}
			done = TaskSignal{}
		}
		var take func(sig TaskSignal)
		take = func(sig TaskSignal) {
			if t.caseID != 0 && t.escalation == 0 && sig.Comment > t.newestAnchor() && t.caseHeld() {
				// the face's comment is unknown, and this reply is newer than
				// every question asked: it may answer the face, which the
				// store holds when its signal is late or lost
				switch face := t.caseState(); {
				case face.Comment != 0:
					if t.takeFaced(TaskSignal{Author: FactoryDecider, Comment: face.Comment, Case: &CaseSignal{CaseID: t.caseID, Rung: 3, By: FactoryDecider, Comment: face.Comment}}, question) {
						kept := t.kept
						t.kept = nil
						for _, e := range kept {
							take(e)
						}
					}
				case face.Ended:
					// no face comes: the replies kept for one go now
					t.fileKept()
				default:
					t.kept = append(t.kept, sig)
					return
				}
			}
			if t.fileAnswer(sig, t.escalation) {
				return
			}
			if !t.counted(SignalHumanComment, sig) {
				return
			}
			if slices.Contains(t.answerKeys, answerKey{escalation: t.escalation, comment: sig.Comment}) {
				return // the webhook's copy of a resolution's comment
			}
			if t.resolution == nil {
				t.resolution = &Resolution{Action: ActContinue, Note: sig.Body}
			}
			heard = append(heard, sig.Comment)
			t.insertAnswer(answerKey{escalation: t.escalation, comment: sig.Comment}, answerText(sig.Author, question, sig.Body, sig.At))
			return
		}
		for _, sig := range replay {
			take(sig)
		}
		var sig TaskSignal
		for workflow.GetSignalChannel(t.ctx, SignalHumanComment).ReceiveAsync(&sig) {
			take(sig)
		}
		answer = append(answer, t.drainChanges()...)
		return heard, false
	}
	for {
		sel := workflow.NewSelector(t.ctx)
		for _, n := range wake {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		if end != nil {
			end.add(sel)
		}
		sel.Select(t.ctx)
		heard, stop := pass()
		if stop {
			t.leaveWait("the run ended: " + why)
			return final, why, nil
		}
		if resolved {
			return "", "", answer
		}
		if len(heard) > 0 && t.awaitBurst(wake, pass, heard) {
			return final, why, nil
		}
		if len(heard) > 0 || len(answer) > 0 || end != nil && end.over() {
			switch {
			case len(heard) > 0:
			case len(answer) == 0:
				t.endCase(end.name(), end.said())
			default:
				t.leaveWait("reviewer " + t.changesBy + " requested changes")
			}
			return "", "", answer
		}
	}
}

// resolutionKey is the answer key of case caseID's resolution, carried by
// comment: one that carries none names its case (versionCaseHeld), so the
// answer of a later case with none, as rung 1's, is not taken for a copy.
func (t *taskRun) resolutionKey(caseID, comment int64) answerKey {
	k := answerKey{escalation: t.escalation, comment: comment}
	if comment == 0 && t.caseHeld() {
		k.caseID = caseID
	}
	return k
}

// caseHeld reports whether the run is at versionCaseHeld.
func (t *taskRun) caseHeld() bool {
	return workflow.GetVersion(t.ctx, "case-held", workflow.DefaultVersion, versionCaseHeld) >= versionCaseHeld
}

// caseState reads the face of the case the run waits on from the store
// (versionCaseHeld); none when the read fails.
func (t *taskRun) caseState() CaseState {
	var face CaseState
	if err := workflow.ExecuteActivity(t.short, ActivityCaseState, t.caseID).Get(t.ctx, &face); err != nil {
		workflow.GetLogger(t.ctx).Warn("read the case's face", "task", t.taskID, "case", t.caseID, "error", err)
	}
	return face
}

// fileKept files each reply kept for a face that did not come under the
// question it answers, or records it as no answer.
func (t *taskRun) fileKept() {
	kept := t.kept
	t.kept = nil
	for _, sig := range kept {
		if !(t.fileAnswer(sig, t.escalation)) {
			t.counted(SignalHumanComment, sig)
		}
	}
}

// leaveWait leaves the wait on a case awaitAnswer is in: the replies kept
// for a face are filed, and for why, what moved the run on with no answer
// of the case, the case ends (versionCaseHeld). "" ends no case.
func (t *taskRun) leaveWait(why string) {
	if !t.inCaseWait {
		return
	}
	t.inCaseWait = false
	t.fileKept()
	if why != "" && t.caseID != 0 && t.caseHeld() {
		t.endCase(why, nil)
	}
}

// endCase withdraws the case the run waits on for reason, whose instants
// said holds (versionCases). A reason that names no instant passes none,
// so its input reads as the inputs recorded before reasons named any.
func (t *taskRun) endCase(reason string, said Moments) {
	args := []any{t.caseID, reason}
	if len(said) > 0 {
		args = append(args, said)
	}
	if err := workflow.ExecuteActivity(t.short, ActivityEndCase, args...).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("end the case", "task", t.taskID, "case", t.caseID, "error", err)
	}
}

// capUntil is when cap refusal c resets on its own, at the turn of its
// period: the UTC day's at the day cap, the UTC month's at the month's and
// the project's.
func (t *taskRun) capUntil(c CapRefusal) time.Time {
	return CapTurn(c.Decision, c.At)
}

// CapRefusalReason is a card's escalation of cap refusal c: a wait that
// ends on its own at the turn of its period says when (CapWaitReason), one
// only a human ends asks (capRefused).
func CapRefusalReason(c CapRefusal) Stop {
	until := CapTurn(c.Decision, c.At)
	s := capStop(c.Decision, capRefused(c.Refusal))
	if !until.IsZero() {
		s = capWaitStop(c.Decision, CapWaitReason(c.Decision, capGateway(c.Decision), c.Reason, until))
	}
	s.Facts[FactCapAtCall] = true
	return s
}

// capAsk is the question about cap refusal c of a session on model and
// the wait that ends on its own (nil: only a human ends it). An empty
// reason asks nothing: the cap's period turned, or the check before the ask (CapResume with RefusedAt), which drops the policy loads
// signalled before it (drainLoads), finds the cap lifted by a version the
// refusal came before; a check that fails asks. That check also says when
// the version in force binds at the gateway, which brings the wait's
// first check soon (settles).
func (t *taskRun) capAsk(c CapRefusal, model string) (s Stop, w *capWait) {
	until := t.capUntil(c)
	if until.IsZero() {
		return CapRefusalReason(c), nil
	}
	if !workflow.Now(t.ctx).Before(until) {
		return Stop{}, nil
	}
	w = &capWait{until: until, model: model, decision: c.Decision}
	t.drainLoads()
	var res CapResumed
	in := CapCheck{TaskID: t.taskID, Model: model, Decision: c.Decision, RefusedAt: c.At}
	if err := workflow.ExecuteActivity(t.short, ActivityCapResume, in).Get(t.ctx, &res); err != nil {
		workflow.GetLogger(t.ctx).Warn("cap check before the ask", "task", t.taskID, "cap", c.Decision, "error", err)
	} else if res.Resume {
		return Stop{}, nil
	}
	w.settles = res.Settles
	return CapRefusalReason(c), w
}

// awaitCap escalates a session the gateway refused at cap c, unless
// capAsk asks nothing, and waits for a human or the wait's own end.
func (t *taskRun) awaitCap(c CapRefusal, model string) (final, why string, answer []string) {
	s, w := t.capAsk(c, model)
	switch {
	case s.Reason == "":
		return "", "", nil
	case w == nil:
		return t.awaitHuman(s, nil)
	}
	return t.awaitCapWait(s, w)
}

// awaitCapWait escalates a card a cap stopped with reason and waits for
// an answer or w's own end; a period that turned at w.until already waits
// for nothing.
func (t *taskRun) awaitCapWait(s Stop, w *capWait) (final, why string, answer []string) {
	if !workflow.Now(t.ctx).Before(w.until) {
		return "", "", nil
	}
	return t.awaitHumanUntil(s, nil, w)
}

// drainLoads drops the policy loads signalled so far, right before a read
// of the cap in force: the wait that follows the read
// wakes on later ones alone.
func (t *taskRun) drainLoads() {
	for workflow.GetSignalChannel(t.ctx, SignalPolicyLoaded).ReceiveAsync(nil) {
	}
}

// dayCheck is how often a wait on the day cap reads the day's free
// headroom: before the UTC day turns it frees only as outstanding holds
// settle or a human raises budget.day_eur, both seen within it, and a
// day's wait takes at most 288 checks into the run's history.
const dayCheck = 5 * time.Minute

// monthCheck is how often a wait on the month's or the project's cap
// checks: a 31-day wait at dayCheck would write about
// 8,900 checks into one run's history against Temporal's limit of 51,200
// events; hourly writes at most 744.
const monthCheck = time.Hour

// settleRetry is the least time before the next check after one that
// found the version in force not yet binding: the runner's clock may lag
// the workflow's.
const settleRetry = 10 * time.Second

// capWait is a wait on a cap: it ends on its own at until,
// the turn of the cap's period, or at a check, every dayCheck at the day
// cap and every monthCheck at the month's and the project's, that finds
// the cap no longer binds a session's start on model (CapResume). A
// policy load wakes it (SignalPolicyLoaded): its next check comes
// gateway.PolicyTTL later, once the gateway enforces the loaded version.
// A nil wait never ends on its own.
type capWait struct {
	until    time.Time
	model    string
	decision string    // the cap that refused
	settles  time.Time // when the version in force binds at the gateway, by the last check: the next check comes soon
	restored bool      // a healed run's wait, whose first check runs at once
	t        *taskRun
	ctx      workflow.Context
	cancel   workflow.CancelFunc
	// next is the next check's timer, which disarm cancels,
	// or the check that runs (checking); turned: that
	// check is the period's turn's; woken: a policy load came while it ran
	next                    workflow.Future
	disarm                  workflow.CancelFunc
	checking, turned, woken bool
	ended                   bool
	// why and words are what the check that ended the wait said
	why   string
	words Moments
}

// start arms the wait's first check; a restored wait
// checks at once, which reads the cap in force, so the policy loads
// signalled before it are dropped.
func (d *capWait) start(t *taskRun) {
	if d == nil {
		return
	}
	d.t = t
	d.ctx, d.cancel = workflow.WithCancel(t.ctx)
	if d.restored {
		t.drainLoads()
		d.check()
		return
	}
	d.arm(d.every())
}

// every is the time between the wait's checks.
func (d *capWait) every() time.Duration {
	if d.decision == policy.RefusedDayCap {
		return dayCheck
	}
	return monthCheck
}

// arm sets the timer of the next check, after, at the period's turn at
// the latest. A settles bounds it too, settleRetry at
// the least, and the timer replaces the last under its own context, which
// a wake cancels (cancelling a timer that fired issues no command).
func (d *capWait) arm(after time.Duration) {
	d.checking = false
	now := workflow.Now(d.ctx)
	if !d.settles.IsZero() {
		after = min(after, max(d.settles.Sub(now), settleRetry))
	}
	after = min(after, d.until.Sub(now))
	if d.disarm != nil {
		d.disarm()
	}
	var timer workflow.Context
	timer, d.disarm = workflow.WithCancel(d.ctx)
	d.next = workflow.NewTimer(timer, after)
}

// check runs the wait's check, the turn's once the period turned.
func (d *capWait) check() {
	d.checking, d.turned = true, !workflow.Now(d.ctx).Before(d.until)
	opts := workflow.WithActivityOptions(d.ctx, finishOptions())
	d.next = workflow.ExecuteActivity(opts, ActivityCapResume, CapCheck{TaskID: d.t.taskID, Model: d.model, Decision: d.decision, Turned: d.turned})
}

// resumed reads check f: whether it ends the wait. One that failed waits
// on; settles becomes the check's, set when it found the version in force
// not yet binding at the gateway.
func (d *capWait) resumed(f workflow.Future) bool {
	var res CapResumed
	if err := f.Get(d.ctx, &res); err != nil {
		workflow.GetLogger(d.ctx).Warn("cap check", "task", d.t.taskID, "cap", d.decision, "error", err)
	}
	d.settles = res.Settles
	if res.Resume {
		d.why, d.words = res.Why, res.Moments
	}
	return res.Resume
}

// add makes sel wake on the wait's next step: a timer starts a check; a
// check that finds the cap no longer binding, or the turn's, ends the
// wait, and any other arms the next. A policy load wakes it too: the next check comes gateway.PolicyTTL after the wake, or after
// the check that runs; a burst of loads is one wake.
func (d *capWait) add(sel workflow.Selector) {
	if d == nil || d.ended {
		return
	}
	sel.AddFuture(d.next, func(f workflow.Future) {
		if !d.checking {
			d.check()
			return
		}
		if d.ended = d.resumed(f) || d.turned; d.ended {
			return
		}
		after := d.every()
		if d.woken {
			d.woken, after = false, gateway.PolicyTTL
		}
		d.arm(after)
	})
	sel.AddReceive(workflow.GetSignalChannel(d.ctx, SignalPolicyLoaded), func(c workflow.ReceiveChannel, _ bool) {
		for c.ReceiveAsync(nil) {
		}
		if d.checking {
			d.woken = true
			return
		}
		d.arm(gateway.PolicyTTL)
	})
}

// over says the wait ended on its own.
func (d *capWait) over() bool { return d != nil && d.ended }

// name is what ended the wait, as its check said it: a turn whose check
// failed names the turn, and a check recorded before checks said why
// names the cap that no longer binds.
func (d *capWait) name() string {
	o := capOpenings[d.decision]
	switch {
	case d.why != "":
		return d.why
	case d.turned:
		return "the UTC " + o.period + " turned"
	}
	return "the " + o.name + " no longer binds a session"
}

func (d *capWait) said() Moments { return d.words }

// stop cancels the wait's timer and its running check.
func (d *capWait) stop() {
	if d != nil && d.cancel != nil {
		d.cancel()
	}
}

// awaitBurst holds a wait whose pass took heard, the first comments of an
// answer, until the answering party has posted nothing for answerQuiet,
// at the latest answerMax after them, so an answer in parts lands whole;
// once the wait took the comment the console names whole
// (SignalAnswerWhole) it resumes at once. wake are the wait's signals;
// pass takes what a wake brought and returns the comments that answer,
// or stop when it ended the wait otherwise, which awaitBurst reports.
func (t *taskRun) awaitBurst(wake []string, pass func() (heard []int64, stop bool), heard []int64) bool {
	end := workflow.Now(t.ctx).Add(answerMax)
	timerCtx, cancel := workflow.WithCancel(t.ctx)
	defer func() { cancel() }()
	quiet := workflow.NewTimer(timerCtx, answerQuiet)
	var whole int64
	for {
		closed := false
		sel := workflow.NewSelector(t.ctx)
		for _, n := range append([]string{SignalAnswerWhole}, wake...) {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		sel.AddFuture(quiet, func(workflow.Future) { closed = true })
		sel.Select(t.ctx)
		var sig TaskSignal
		for workflow.GetSignalChannel(t.ctx, SignalAnswerWhole).ReceiveAsync(&sig) {
			whole = max(whole, sig.Comment)
		}
		more, stop := pass()
		heard = append(heard, more...)
		if stop || closed || slices.Contains(heard, whole) {
			return stop
		}
		if len(more) > 0 {
			cancel()
			timerCtx, cancel = workflow.WithCancel(t.ctx)
			quiet = workflow.NewTimer(timerCtx, min(answerQuiet, end.Sub(workflow.Now(t.ctx))))
		}
	}
}

// awaitPoster asks the issue's author for what the agent needs (reason:
// the agent's information request) and waits for the answer.
func (t *taskRun) awaitPoster(reason string) (final, why string, changes []string) {
	args := []any{t.taskID, reason}
	if t.askFacts != nil {
		// a request from before the typed facts schedules the inputs it
		// always did
		args = append(args, t.askFacts)
	}
	t.askFacts = nil
	if err := workflow.ExecuteActivity(t.short, ActivityRequestInfo, args...).Get(t.ctx, &t.infoRequest); err != nil {
		return "failed", "request information: " + errMessage(err), nil
	}
	t.anchors = append(t.anchors, anchor{comment: t.infoRequest, request: true, question: reason})
	return t.waitPoster(workflow.Now(t.ctx))
}

// waitPoster blocks, at no cost, until the issue's author (or a writer)
// comments after the information request of since (and the burst that
// comment opens is over), a reviewer asks for changes, a terminal signal
// decides the task, a person's replan sends a direct card to the planner,
// or infoWait after since passes: then the issue closes
// as not reproducible and the task ends closed. An answer goes to
// t.posterInfo; changes are the change requests.
func (t *taskRun) waitPoster(since time.Time) (final, why string, changes []string) {
	timerCtx, cancel := workflow.WithCancel(t.ctx)
	defer cancel()
	var expiry workflow.Future
	if left := infoWait - workflow.Now(t.ctx).Sub(since); left > 0 {
		expiry = workflow.NewTimer(timerCtx, left)
	}
	wake := []string{SignalPRMerged, SignalPRClosed, SignalIssueClosed, SignalChangesRequested, SignalHumanComment, SignalPosterComment}
	replans := t.replans()
	if replans {
		wake = append(wake, SignalToPlan)
	}
	pass := func() (heard []int64, stop bool) {
		if final, why, stop = t.decided(); stop {
			return nil, true
		}
		if replans {
			if sw, step, ok := t.takeToPlan(); ok {
				if final, why, stop = t.switchFromWait(sw, step, "waiting-poster"); stop {
					return nil, true
				}
			}
		}
		for _, n := range []string{SignalHumanComment, SignalPosterComment} {
			var sig TaskSignal
			for workflow.GetSignalChannel(t.ctx, n).ReceiveAsync(&sig) {
				if t.answersInfoRequest(n, sig) {
					heard = append(heard, sig.Comment)
					t.posterInfo, t.answerComments = append(t.posterInfo, posterText(sig.Author, sig.Body)), append(t.answerComments, sig.Comment)
				}
			}
		}
		changes = append(changes, t.drainChanges()...)
		return heard, false
	}
	for {
		expired := expiry == nil
		if !expired {
			sel := workflow.NewSelector(t.ctx)
			for _, n := range wake {
				sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
			}
			sel.AddFuture(expiry, func(workflow.Future) { expired = true })
			sel.Select(t.ctx)
		}
		heard, stop := pass()
		if stop || len(heard) > 0 && t.awaitBurst(wake, pass, heard) {
			return final, why, nil
		}
		if len(heard) > 0 || len(changes) > 0 {
			return "", "", changes
		}
		if expired {
			if err := workflow.ExecuteActivity(t.short, ActivityCloseNotReproduced, t.taskID).Get(t.ctx, nil); err != nil {
				return "failed", "close as not reproducible: " + errMessage(err), nil
			}
			return "closed", notReproducedClose, nil
		}
	}
}

// notReproducedClose is the comment, and the task's final reason, of an
// information request no one answered within infoWait.
const notReproducedClose = "not reproducible, no answer in 14 days"

// answersInfoRequest records a comment signal received while waiting on
// the issue's author and reports whether it answers the request: newer
// than its comment.
func (t *taskRun) answersInfoRequest(name string, sig TaskSignal) bool {
	counts := t.infoRequest != 0 && sig.Comment > t.infoRequest
	detail := map[string]any{"signal": name, "author": sig.Author, "comment": sig.Comment}
	if !counts {
		detail["ignored"] = "older than the information request"
	}
	if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
	return counts
}

// posterText is one answer of the issue's author as the sessions get it.
func posterText(author, body string) string {
	return author + ": " + textutil.Truncate(body, MaxAnswer)
}

// counted records a received signal on the timeline and reports whether it
// counts: an issue event always, a pull request event only for the pull
// request this workflow opened (a hand-opened PR on the task branch is not
// the task's).
func (t *taskRun) counted(name string, sig TaskSignal) bool {
	counts := name == SignalIssueClosed || (t.pr.Number != 0 && sig.PR == t.pr.Number)
	detail := map[string]any{"signal": name, "author": sig.Author, "pr": sig.PR}
	if !counts {
		detail["ignored"] = "not the task's pull request"
	}
	// every counted signal but a human comment ends the approval wait
	// (only an approval wait sets approvalRequested): its step carries
	// the wait's start, once
	if counts && name != SignalHumanComment && !t.approvalRequested.IsZero() {
		detail["started"] = rfc3339(t.approvalRequested)
		t.approvalRequested = time.Time{}
	}
	if name == SignalHumanComment {
		counts = t.escalation != 0 && sig.Comment > t.escalation
		detail = map[string]any{"signal": name, "author": sig.Author, "comment": sig.Comment}
		if !counts {
			detail["ignored"] = "older than the escalation"
		}
	}
	if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
	return counts
}

// issueClosed tells a merge, which closes the issue through "Closes #N",
// from a plain close.
func (t *taskRun) issueClosed() (final, reason string, findings []string) {
	if t.pr.Number == 0 {
		return "closed", ReasonIssueClosed + " without merge", nil
	}
	var merged bool
	if err := workflow.ExecuteActivity(t.short, ActivityPullRequestMerged, t.taskID, t.pr.Number).Get(t.ctx, &merged); err != nil {
		return "failed", ReasonIssueClosed + ReasonMergeUnknown + errMessage(err), nil
	}
	if merged {
		return "done", "pull request merged", nil
	}
	return t.closedWithoutMerge(), ReasonIssueClosed + " without merge", nil
}

// closedWithoutMerge is the final state of a task whose issue a human
// closed without a merge.
func (t *taskRun) closedWithoutMerge() string {
	return "closed"
}

// finish is the one exit of every path: a roll's done waits its rollout,
// then the one Finish activity every path shares, which decides the
// card's state. It retries for a day (backoff capped at five minutes). A
// Finish still failing then fails the workflow; the heal pass starts a
// new run, which reconciles the task and decides it again (one found
// closing is finished at once), so no task is left running or closing
// with its credentials live.

// closeIntoSuccessor files the card's successor with the findings so far
// (a packed block of lines) and is the card's end, which its callers
// finish: closed, the successor named by its issue in its reason, as the
// successor carries its work and no retry of it makes sense; failed when
// the filing failed.
func (t *taskRun) closeIntoSuccessor(findings string) (final, reason string) {
	var succ string
	in := SuccessorInput{TaskID: t.taskID, Findings: findings, PR: t.pr.Number}
	if err := workflow.ExecuteActivity(t.short, ActivitySuccessor, in).Get(t.ctx, &succ); err != nil {
		return "failed", "close into the successor: " + errMessage(err)
	}
	return "closed", "cut into successor " + succ
}

func (t *taskRun) finish(final, reason string) (string, error) {
	if t.switched != nil {
		// the plan program finished the card; a wait it ran in returns here
		return t.switched.final, t.switched.err
	}
	if final == "done" && t.rolling {
		final, reason = t.awaitRollout(reason)
	}
	ctx := workflow.WithActivityOptions(t.ctx, finishOptions())
	if err := workflow.ExecuteActivity(ctx, ActivityFinish, t.taskID, final, reason).Get(t.ctx, nil); err != nil {
		return "", err
	}
	return final, nil
}

// awaitRollout is a roll's last wait: after its merge the run waits until
// the rollout is confirmed (every image the merge changed runs on its
// Deployment and is available), then watches the smoke checks and the
// alerts for the settling time, and finishes done naming what went live. A
// rollout the task's wall-clock cap passes unconfirmed, and one the watch
// finds failing, is reverted (revertRoll). An error the wait cannot outlive
// ends it done with the merge's reason: the merge went through, and no
// retry of the wait changes that.
func (t *taskRun) awaitRollout(reason string) (final, why string) {
	ctx := workflow.WithActivityOptions(t.ctx, rolloutWaitOptions(t.cfg.WallClockCap))
	var res RolloutResult
	if err := workflow.ExecuteActivity(ctx, ActivityAwaitRollout, t.taskID, t.pr.Number, t.cfg.WallClockCap).Get(t.ctx, &res); err != nil {
		workflow.GetLogger(t.ctx).Warn("await rollout", "task", t.taskID, "error", err)
		return "done", reason
	}
	reverts := workflow.GetVersion(t.ctx, "roll-revert", workflow.DefaultVersion, versionRollRevert) >= versionRollRevert
	switch {
	case !res.Confirmed && !reverts:
		return "failed", reason + "; rollout not confirmed within the wall-clock cap"
	case !res.Confirmed:
		return t.revertRoll(reason, "the rollout is not confirmed within the wall-clock cap")
	case len(res.Live) == 0:
		return "done", reason + "; rollout confirmed: the merge changed no image"
	}
	live := reason + "; rollout live: " + strings.Join(res.Live, ", ")
	if !reverts {
		return "done", live
	}
	var watched RollWatched
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, watchRollOptions()), ActivityWatchRoll, t.taskID, workflow.Now(t.ctx), rolloutSettle).Get(t.ctx, &watched); err != nil {
		workflow.GetLogger(t.ctx).Warn("watch roll", "task", t.taskID, "error", err)
		return "done", live
	}
	if watched.Why != "" {
		return t.revertRoll(live, watched.Why)
	}
	return "done", live + "; no smoke check or alert failed in the " + rolloutSettle.String() + " after it"
}

// revertRoll takes the merged roll back by a pull request, waits for the
// previous images to run again, and ends the roll failed in words that name
// what failed, what was done and what is left for a human.
func (t *taskRun) revertRoll(reason, why string) (string, string) {
	said := reason + "; " + why
	var rev RollReverted
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, followOptions(followWaitTimeout(), 0)), ActivityRevertRoll, t.taskID, t.pr.Number, why).Get(t.ctx, &rev); err != nil {
		return "failed", said + "; the revert did not run: " + failureWords(err) + ". Revert the roll's merge on main by hand."
	}
	if rev.Why != "" && rev.PR != 0 {
		return "failed", fmt.Sprintf("%s; pull request #%d reverts it and did not merge: %s. Merge it once it can, or revert the roll's merge on main by hand.", said, rev.PR, rev.Why)
	}
	if rev.Why != "" {
		return "failed", said + "; the revert did not merge: " + rev.Why + ". Revert the roll's merge on main by hand."
	}
	var back RolloutResult
	ctx := workflow.WithActivityOptions(t.ctx, rolloutWaitOptions(rolloutCap))
	if err := workflow.ExecuteActivity(ctx, ActivityAwaitRollout, t.taskID, rev.PR, rolloutCap).Get(t.ctx, &back); err != nil || !back.Confirmed {
		return "failed", fmt.Sprintf("%s; pull request #%d reverted it, and the previous images do not run within %s. Look at the Deployments of the factory namespace.", said, rev.PR, rolloutCap)
	}
	return "failed", fmt.Sprintf("%s; pull request #%d reverted it, and the previous images run again. The change rolls again with the next push to main.", said, rev.PR)
}

// watchRollOptions bound the watch time: its window and the slack, with a
// heartbeat each poll.
func watchRollOptions() workflow.ActivityOptions {
	return followOptions(rolloutSettle+rollWaitSlack, time.Minute)
}

// rolloutWaitOptions bound a roll's rollout wait by the task's
// wall-clock cap and rollWaitSlack; it heartbeats every poll, and a
// factoryd that stops (the rollout's own restart) has the next one
// retry it.
func rolloutWaitOptions(bound time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout: bound + rollWaitSlack,
		HeartbeatTimeout:    time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumInterval:        time.Minute,
			MaximumAttempts:        10,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

// finishOptions are the short activities' options: MaximumAttempts 0 is
// unlimited within the day the schedule-to-close allows; a terminal error
// (a Forgejo refusal among them) ends the retries sooner.
func finishOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    2 * time.Minute,
		ScheduleToCloseTimeout: 24 * time.Hour,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        5 * time.Second,
			MaximumInterval:        5 * time.Minute,
			MaximumAttempts:        0,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

// changeSetOptions bound the read of a change set to 3 attempts within a
// minute: a Forgejo that fails longer leaves the change set unread, so the
// head goes through the gates instead of holding the run.
func changeSetOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    20 * time.Second,
		ScheduleToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        2 * time.Second,
			BackoffCoefficient:     2,
			MaximumAttempts:        3,
			NonRetryableErrorTypes: []string{errTerminal},
		},
	}
}

func errMessage(err error) string {
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		return app.Message()
	}
	return err.Error()
}

// isWallClockTimeout is a RunSession attempt that ran out of the task's
// agent time, as opposed to one whose worker stopped heartbeating.
func isWallClockTimeout(err error) bool {
	var timeout *temporal.TimeoutError
	if !errors.As(err, &timeout) {
		return false
	}
	switch timeout.TimeoutType() {
	case enumspb.TIMEOUT_TYPE_START_TO_CLOSE, enumspb.TIMEOUT_TYPE_SCHEDULE_TO_CLOSE:
		return true
	}
	return false
}

func isTerminal(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == errTerminal
}

func isWipHead(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == errWipHead
}

func isNothingToRoll(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == errNothingToRoll
}

func isHeadMoved(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == errHeadMoved
}

// ErrDrawRefused types a draw's refusal past a bound (an empty pool): the
// grant it was to record buys nothing and the card asks a human.
const ErrDrawRefused = "draw-refused"

func drawRefused(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == ErrDrawRefused
}

// imageNotPinned is a RunSession that refused its card's image as one with
// no pin in force (ErrImageNotPinned).
func imageNotPinned(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == errImageNotPinned
}

// escalateFailed opens the final reason of a task whose escalation failed:
// no human decided.
const escalateFailed = "escalate: "

// HealedReason is what a healed run waiting for a human asks again.
const HealedReason = "factoryd restarted while the task waited for a human; the question above still stands."

// AsklessReason is what the heal pass asks again of a card that waits for
// a human with no live ask.
const AsklessReason = "the task waited for a human with no question open; the question above still stands."

// MaxAnswer bounds an answer's body, in bytes, in the list every later
// session gets as the ANSWERS or POSTER_INFO env var (envFit and
// maxCarriedAnswers bound the list); the issue keeps it whole, and the
// console refuses a longer one.
const MaxAnswer = 4000

// EscalationQuestion is an escalation reason's first line. An agent's
// question rides typed beside its reason (AskFacts), and its readers take
// that.
func EscalationQuestion(reason string) string {
	q, _, _ := strings.Cut(reason, "\n")
	return q
}

// answerText is one human answer as the sessions get it, tagged with the
// question it answers and its date.
func answerText(author, question, body string, at time.Time) string {
	return fmt.Sprintf("%s%s, to %q: %s", answerer(author), dated(at), textutil.Truncate(question, 300), textutil.Truncate(body, MaxAnswer))
}

// answerer names an escalation's answerer to the agent: a person by their
// login, the project agent's own user as what it is, never a human.
func answerer(author string) string {
	if author == ChatUser {
		return "the project agent " + ChatUser
	}
	return author
}

// dated is " (YYYY-MM-DD)" in UTC, "" for no time.
func dated(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return " (" + at.UTC().Format("2006-01-02") + ")"
}
