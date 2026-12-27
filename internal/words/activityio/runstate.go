package activityio

import (
	"fmt"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// RunState is where a task stands when a run starts (Reconcile).
type RunState struct {
	Skip        bool // already done or failed, or a human-lane task: nothing to run
	Status      string
	PR          gateresults.PullRequest // the task's open pull request, adopted by the run
	Head        string                  // its head commit; with no pull request, the task branch's head past the base (versionWipStart)
	Unfinished  bool                    // Head is an interim push's work in progress, which no gate judges (versionWipStart)
	Merged      bool                    // the task's pull request merged
	PRClosed    bool                    // the task's pull request closed without merge
	IssueClosed bool
	// RetryRequest: a failed plan's retry whose last step, the request of
	// its newest revision, failed (plans.StepPlanRetried): the run requests
	// that revision first
	RetryRequest bool
	// Findings are the trusted change requests signalled after the last
	// session began and never taken up: a run that died between the
	// signal and its next session starts one with them.
	Findings []string
	Usage    kernel.TaskUsage // what earlier runs used of the caps and were granted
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
	Reviews []gateresults.Review
	Round   int
	// Roll: a roll task, whose commit RollCommit writes.
	Roll bool
	// FactoryPR: the task's card of a pull request factoryd opened outside
	// any card's workflow (roadmap 187): its run verifies that pull request,
	// it opens none of its own.
	FactoryPR bool
	// Bump: an update card (SourceBump) no session worked on. The run makes
	// its move when it has no pull request yet (bumpMove), a red check of
	// it runs once more on each head, and still red there the findings go to
	// the first session (bumpRed).
	Bump bool
	// Part: the card of a part's move, whose whole run is the move and its
	// judgment.
	Part bool `json:",omitempty"`
	// Climbed: a session's findings went to the agent with the stronger
	// rung (retry_stronger).
	Climbed bool
	// DepStarted: a human started the card despite a dependency that ended
	// failed or closed (plans.StepDepsStarted), with the reason.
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
	Ask cases.Stop `json:"Ask"`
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
	// DisputesAsked are the review findings a human was asked about as
	// disputed, which the run asks no one about again.
	DisputesAsked []string `json:",omitempty"`
	// ClosingFinal and ClosingReason are the end a card at closing stored
	// with its move there: the restarted run finishes with it.
	ClosingFinal  string `json:",omitempty"`
	ClosingReason string `json:",omitempty"`
}

// PosterAnswers are PosterInfo and the comment of each: a state from before
// the comments, which a replay reads, names 0 for each, so the two stay
// aligned.
func (st RunState) PosterAnswers() ([]string, []int64) {
	return st.PosterInfo, append(slices.Clone(st.AnswerComments), make([]int64, max(0, len(st.PosterInfo)-len(st.AnswerComments)))...)
}

// ClosingEnd is the end a run restarted at closing finishes with: the one
// stored with the move there, or a failure for a card that stores none.
func (st RunState) ClosingEnd() (final, reason string) {
	if st.ClosingFinal == "" {
		return "failed", "completion resumed after an interrupted run"
	}
	return st.ClosingFinal, st.ClosingReason
}

// MaxAnswer bounds an answer's body, in bytes, in the list every later
// session gets as the ANSWERS or POSTER_INFO env var (EnvFit and
// MaxCarriedAnswers bound the list); the issue keeps it whole, and the
// console refuses a longer one.
const MaxAnswer = 4000

// AnswerText is one human answer as the sessions get it, tagged with the
// question it answers and its date.
func AnswerText(author, question, body string, at time.Time) string {
	return fmt.Sprintf("%s%s, to %q: %s", Answerer(author), dated(at), textutil.Truncate(question, 300), textutil.Truncate(body, MaxAnswer))
}

// CommentText is a human's comment on the card that answers no question,
// as the session reads it among the answers.
func CommentText(author, body string, at time.Time) string {
	return fmt.Sprintf("%s%s, on the card: %s", Answerer(author), dated(at), textutil.Truncate(body, MaxAnswer))
}

// Answerer names an escalation's answerer to the agent: a person by their
// login, the project agent's own user as what it is, never a human.
func Answerer(author string) string {
	if author == kernel.ChatUser {
		return "the project agent " + kernel.ChatUser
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

// MaxMergeRetries bounds the retries of one approval's merge: with
// MergeRetryAfter, an hour.
const MaxMergeRetries = 6

// MergeRetryAfter is how long a merge that failed (Forgejo unreachable,
// not refusing) waits before the kept approval is tried again.
const MergeRetryAfter = 10 * time.Minute

// ReproActivityTimeout bounds one reproduction attempt: two runs, at the
// base and at the head, each a pod start (an image pull) and the command,
// at most MaxReproTimeout.
const ReproActivityTimeout = 2 * (MaxReproTimeout + 10*time.Minute)

// MaxReproTimeout is the longest reproduction command run.
const MaxReproTimeout = 15 * time.Minute

// ReviewActivityMax bounds one attempt of a review or audit, whatever the
// parts of its diff: the heartbeat finds a lost worker and a cancel reaches
// the calls; the gate watch alerts at the parts' bound (boundByParts),
// fanOutTripMargin before it at the latest.
const ReviewActivityMax = 6 * time.Hour

// ChecksPollMargin is how long the checks wait's poll ends before its
// activity's deadline.
const ChecksPollMargin = time.Minute
