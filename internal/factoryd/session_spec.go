package factoryd

import (
	"cmp"
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// readable is the repositories the session's read token covers: its task
// repository, extra, the document repository when there is one, and each
// sandbox companion (a pin-only companion stays out: no clone, no read).
func (s sessionSpec) readable(extra ...kernel.Repo) []kernel.Repo {
	repos := append([]kernel.Repo{s.repo}, extra...)
	if s.docs != (kernel.Repo{}) {
		repos = append(repos, s.docs)
	}
	for _, c := range s.companions {
		if c.Sandbox {
			owner, name, _ := strings.Cut(c.Repository, "/")
			repos = append(repos, kernel.Repo{Owner: owner, Name: name})
		}
	}
	return repos
}

// sessionSpec is what one worker pod runs: its identity, the chain it
// continues, and where it starts.
type sessionSpec struct {
	id string
	// reviewFindings are the card's open review findings by id, which the
	// brief names in brackets for answer_finding (ReviewFindingsOf)
	reviewFindings map[string]string
	// placed ends the promise of room for the session's pod once the pod
	// is scheduled; nil for a session that took none
	placed func()
	// node is the node the pod is pinned to, the one its room was taken
	// on; "" leaves it to the scheduler; need is the room taken there
	node string
	need kube.PodNeed
	// cordoned lets the pod run on node while it is cordoned
	cordoned bool
	// owner is the RunSession attempt that runs the session
	// (LiveSession.Owner), activity the activity it is an attempt of
	// (LiveSession.Activity)
	owner, activity string
	parent          string
	// parentStop, parentOutcome and parentTrip are how the parent ended:
	// its stop reason and its trip, which the copied working state names,
	// and its outcome, which it names too and which decides whether one is
	// copied
	parentStop    string
	parentOutcome activityio.SessionOutcome
	parentTrip    string
	// parentDeadEnd: a check-in model judged the parent's approach wrong
	parentDeadEnd bool
	findings      []string
	answers       []string
	posterInfo    []string
	model         string
	startRef      string
	// base is the task's base commit: a session resumed from pushed work in
	// progress starts past it
	base string
	// interimStart: startRef is an interim push's head, no push of the
	// work the supervisor's detectors credit
	interimStart bool
	// startWip: startRef itself is an interim commit, no finished work
	startWip bool
	repo     kernel.Repo
	// landed is what the session's interim pushes landed, shared by every
	// copy of the spec: a reattach reads it from the branch
	// (reattachStart). nil, as a spec built for one push holds it, reads as
	// none.
	landed *wipTip
	// docs is the project's document repository (chat.doc_repo), which the
	// session reads at /workspace/docs; the zero Repo when it has none
	docs kernel.Repo
	// companions are the project's declared companions: a sandbox one the
	// session also reads, cloned to /workspace/companions/<name>
	companions []policy.Companion
	// cache is the project's cache claim in the task namespace
	cache string
	// image is what the session's project image holds; nil for the
	// factory's image
	image *imagegen.Manifest
	// policy is the task's pinned version's: its limits and detectors
	policy policy.Document
	// pins are the files an update card's session may not change (pinFiles)
	pins []string
	// attempt is the session's attempt number (1 for the first)
	attempt int
	// sessions is the cap the attempt number counts against: the policy's
	// session limit and the attempts a human answer granted
	sessions int
	// planner marks a plan card's session: its warning says file the answer
	planner bool
	// planTrack: the card's project follows a process with a plan track,
	// so a direct card's rest can go to the planner
	planTrack bool
	// facts is factoryd's FACTS line for the brief
	facts string
	// agentTime is RunSession's SessionInput.AgentTime, the card's whole
	// agent time, and reportSession's the class's time; checkIn is
	// TaskConfig's. They are supervisorConfig's
	// WallClockCap and CheckIn, and the session's deadline.
	agentTime, checkIn time.Duration
	// checkinExtra is the time the workflow added to the session's activity
	// for the check-in that opens it: the deadline moves out by what the
	// check-in took, so it costs the session none of its own time
	checkinExtra time.Duration
	// remaining is the card's agent time at the session's scheduling, which
	// bounds the session's own time, 0 for none passed; ceiling is the end
	// of the activity's window, past which no deadline moves, zero for
	// none: no raise lengthens such a session; latest is the latest the
	// session's own time may end, the window's end less the grace and what
	// the activity keeps after the session
	remaining time.Duration
	ceiling   time.Time
	latest    time.Time
	// added is the agent time added to the card's cap that the session's
	// deadline counts: the workflow's at the scheduling when it gave the
	// window raise headroom, a reattached session's live row's, else the
	// card's at the session's start; budget is the card's budget the
	// session took, a reattached session's live row's, else the card's
	added  time.Duration
	budget float64
	// step is the session's prompt step (prompts.Profiles), which the
	// worker builds its prompt with; change is the pinned policy's
	// change to it for the task's project
	step   string
	change policy.StepChange
	// report marks a report session, which pushes nothing; guide is the
	// text its brief ends with, "" for none
	report bool
	guide  string
	// standing overrides the task's author standing: a report reads its
	// parent's issue
	standing string
	// cardRole is a plan's card's role, whose guide its brief ends with
	cardRole string
	// directories are the card's, which the worker maps from its clone
	directories []string
	// pull is the pull request a carry card carries, whose head the clone
	// holds as branch pull/<pull>; 0 for none
	pull int64
	// messageToken is the bearer of the worker's message endpoint, made
	// per session; the pod gets its hash
	messageToken string
	// checkInAsk is the check-in the workflow asks of the session's start;
	// nil: none runs
	checkInAsk *gateresults.CheckInAsk
	// lastGates are the gates of the round that gated and sent this
	// session back to the agent; nil when no round gated
	lastGates *gateresults.GateResults
	// handover is the note the workflow hands the session as its brief's
	// first section (a mid-session handover); "" when none
	handover string
	// branches are the fork's branches the clone fetches, each <fork
	// branch>:<local branch>: a replan planner's old cards' and salvage, a
	// plan child's salvage
	branches []string
	// record is what a planner session is handed in its brief's fence in
	// place of a parent's working state: the old cards' records, the work
	// so far; nil for none
	record *sessionfacts.CarryState
	// proofs are the plan's opened proofs the brief push carries into the
	// clone, each file the row's code: an integration or delta card's
	// alone
	proofs []harness.ProofFile
	// dropped are the tests of the plan's extra promises dropped after the
	// card's gate opened them (droppedOpened), each with the opened code,
	// which the worker removes from the clone where the file holds it
	dropped []harness.ProofFile
	// images are the card's issue's images the brief push carries, as the
	// vision model described them
	images []harness.IssueImage
	// briefed records that the session's brief is settled (pushBrief)
	briefed func()
	// holdStop is SessionInput.HoldStop
	holdStop bool
	// close is SessionInput.Close
	close bool
}

// sessionOutcome is how one sandbox session ended: a clean adapter verdict,
// a trip (with the supervisor's decision unless it was the wall-clock
// cap), or the pod dying without either.
type sessionOutcome struct {
	result *harness.Result
	// agentText is the agent's last message (the adapter's finished event)
	agentText string
	commit    string
	// wip is the last interim push's commit (session_wippush.go): the work the
	// session left on the branch without its own end push, which its
	// result keeps when the session died with no other
	wip      string
	trip     *sessionfacts.Trip
	decision *sessionfacts.Decision
	digest   string
	noResult string
	start    *sessionfacts.StartFailure  // the session could not start
	pending  *podPending                 // its pod never left Pending: no session ran
	model    string                      // the model the session ended on
	overHold *activityio.OverHoldCall    // the session's newest call booked beyond its hold
	ran      time.Duration               // the session's agent time: from its pod running, past a start check-in, to its end
	work     sessionWork                 // what the session's work measured
	checkIn  *gateresults.CheckInOutcome // the check-in that ran at the session's start
	death    *kube.DeathRecord           // how the pod ended: read when it ended without a result or on a stop factoryd did not send
	// superseded: another attempt holds the session's row, so this one's
	// cleanup left the pod, the namespace and the tokens alone
	superseded bool
	// detached: the session runs on in its pod, and the activity's next
	// attempt reattaches to it
	detached bool
	// stopWork names where a stop took the session's work, or why it
	// could not, for the next session
	stopWork string
}

// stopReport is what a stopped worker left for the next session beside
// the branch and the agent's last message (handoverLines): its report when
// nothing reached the branch, a refused push's reason among them, or why no
// report came, which says the work is not pushed only when no push was.
func (out sessionOutcome) stopReport() []string {
	switch {
	case out.result != nil && cmp.Or(out.commit, out.wip) == "":
		return []string{"the stopped worker reported: " + out.result.Summary}
	case out.result == nil && out.noResult != "" && cmp.Or(out.commit, out.wip) != "":
		return []string{out.noResult}
	case out.result == nil && out.noResult != "":
		return []string{"work in progress not pushed: " + out.noResult}
	}
	return nil
}

// errSuperseded ends a session another RunSession attempt took over: the
// pod is theirs, and this attempt, which Temporal timed out, stops
// supervising it.
var errSuperseded = errors.New("another attempt supervises the session")

// errWorkerStop ends a session because factoryd is stopping: retryable,
// so Temporal runs the attempt on from the heartbeat on the next factoryd.
var errWorkerStop = errors.New("factoryd stopping; the session's work in progress is on the branch for the retry")

// errStoppedBeforeBrief ends a session factoryd's stop met before the brief
// reached its pod: the pod is deleted, as one that ran on would code with
// no brief, and the retry on the next factoryd starts the session afresh,
// its start check-in from its start.
var errStoppedBeforeBrief = errors.New("factoryd stopping before the session's brief; the next factoryd starts the session afresh")

// errHeartbeatLost ends an attempt whose heartbeat Temporal did not take:
// the session runs on in its pod, and the activity's next attempt
// reattaches to it.
var errHeartbeatLost = errors.New("Temporal took no heartbeat of this attempt; the session runs on for the next one")

// heartbeatLost reports whether ctx, the activity's, was cancelled because
// Temporal lost this attempt, and not because the workflow asked for it.
// The SDK cancels for each alike and tells them apart in the cause alone.
// A heartbeat Temporal did not take cancels nothing: the cancel comes once
// Temporal answers again and gives the attempt up. An attempt that Temporal
// does not know has a next one only while the card's workflow runs.
func (r *session) heartbeatLost(ctx context.Context, taskID string) bool {
	cause := context.Cause(ctx)
	if !errors.Is(ctx.Err(), context.Canceled) || cause == context.Canceled || temporal.IsCanceledError(cause) {
		return false
	}
	if !errors.As(cause, new(*serviceerror.NotFound)) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	alive, err := r.cfg.Workflows.Alive(ctx, taskID)
	return alive || err != nil
}

// nextAttempt says whether the activity of info gets another attempt after
// one that fails now, with room for a session before its deadline: a
// session that detaches with none coming would run with nobody watching.
func nextAttempt(info activity.Info, now time.Time) bool {
	var wait time.Duration
	if p := info.RetryPolicy; p != nil {
		if p.MaximumAttempts > 0 && info.Attempt >= p.MaximumAttempts {
			return false
		}
		// Temporal's own wait: a zero field is the server's default
		first := cmp.Or(p.InitialInterval, time.Second)
		most := cmp.Or(p.MaximumInterval, 100*first)
		wait = time.Duration(min(float64(first)*math.Pow(cmp.Or(p.BackoffCoefficient, 2), float64(info.Attempt-1)), float64(most)))
	}
	return now.Add(wait).Before(info.Deadline.Add(-activityio.SessionGrace))
}

// stopped reports whether workerStop is closed: factoryd is stopping.
func stopped(workerStop <-chan struct{}) bool {
	select {
	case <-workerStop:
		return true
	default:
		return false
	}
}

// workerTerminationGrace is how long a stopped worker gets to commit and
// push its work in progress before the kubelet kills it; runSession reads
// its log workerStopWait, five seconds longer.
const (
	workerTerminationGrace = 60 * time.Second
	workerStopWait         = workerTerminationGrace + 5*time.Second
)

// pastCheckin is t held to the end of the activity's window.
func (s sessionSpec) pastCheckin(t time.Time) time.Time {
	if s.ceiling.IsZero() {
		return t
	}
	return activityio.Earliest(t, s.ceiling)
}

// lengthened is deadline moved out by d, never past the end of the
// activity's window; a session with no window known keeps it.
func (s sessionSpec) lengthened(deadline time.Time, d time.Duration) time.Time {
	if s.ceiling.IsZero() || d <= 0 || !deadline.Before(s.ceiling) {
		return deadline
	}
	return activityio.Earliest(deadline.Add(d), s.ceiling)
}
