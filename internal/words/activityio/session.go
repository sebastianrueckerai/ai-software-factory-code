package activityio

import (
	"encoding/json"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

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
	// ended: its SessionResult's Summary cut at sessionfacts.CarryStopBytes, its Outcome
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
	CheckInAsk *gateresults.CheckInAsk
	// LastGates are the gates of the round that sent the session back to
	// the agent; nil before any round gated. The in-session check-in
	// reads them beside the trip.
	LastGates *gateresults.GateResults `json:",omitempty"`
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
	// with sessionfacts.ErrRoomLost when it is gone; a run from before it waits itself.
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
	Asked *casekinds.AskFacts `json:",omitempty"`
	Kind  casekinds.CaseKind  `json:",omitempty"`
	// OverBound is the push the card's line bound refused, which a run
	// from before versionTrackOnce replays; nothing sets it now.
	OverBound json.RawMessage `json:",omitempty"`
	// CheckIn is the check-in that ran at the session's start; nil when
	// none ran. The workflow records its steps from it.
	CheckIn *gateresults.CheckInOutcome `json:",omitempty"`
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
	Capped *plans.CapRefusal `json:",omitempty"`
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
	Death *kube.DeathRecord `json:"death,omitempty"`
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
	// OutcomeCheckinDropped: a check-in dropped every finding and the round
	// verified again instead of buying a session. No check-in answers so
	// any more; a history that carries it replays through the workflow.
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

// SessionAnswerInput asks whether the session that began at Since got a
// model answer; the rest is its record.
type SessionAnswerInput struct {
	TaskID, SessionID, Model string
	Attempt                  int
	Since                    time.Time
}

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

// SessionGrace is how long past its own supervisor deadline a session may
// take to clean up before Temporal times the activity out.
const SessionGrace = 2 * time.Minute

// MaxPosterAttempts caps the attempts the issue author's answers buy.
const MaxPosterAttempts = 2

// InfoWait is how long an information request waits for the issue
// author's answer before the issue closes as not reproducible.
const InfoWait = 14 * 24 * time.Hour

// PosterText is one answer of the issue's author as the sessions get it.
func PosterText(author, body string) string {
	return author + ": " + textutil.Truncate(body, MaxAnswer)
}
