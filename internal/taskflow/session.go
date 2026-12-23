package taskflow

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// unfunded is the floor of the next session on model: no refusal when a
// session is funded, else the refusal, with the cap that refuses it
// (Funding). A failed read is no refusal: the per-call hold still guards
// the money. It reads the caps in force, so the policy loads signalled
// before it are dropped (drainLoads).
func (t *taskRun) unfunded(model string) activityio.Funding {
	t.drainLoads()
	var f activityio.Funding
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityFunding, t.taskID, model).Get(t.ctx, &f); err != nil {
		workflow.GetLogger(t.ctx).Warn("read the attempt's funding", "task", t.taskID, "error", err)
		return activityio.Funding{}
	}
	return f
}

// runSession runs a session activity (RunSession, RunPlan, RunReport) as
// race does. From versionRoomStep it first waits for room in a step of its
// own, and waits again when the activity found its room gone.
func (t *taskRun) runSession(opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	if t.roomStep < versionRoomStep {
		return t.race(opts, out, activity, args...)
	}
	for {
		if v, decided, err := t.race(awaitRoomOptions(), nil, stepnames.ActivityAwaitRoom, t.taskID); decided || err != nil {
			return v, decided, err
		}
		v, decided, err := t.race(opts, out, activity, args...)
		if !decided && roomLost(err) {
			continue
		}
		return v, decided, err
	}
}

// sessionOptions: the RunSession activity heartbeats; a factoryd that dies
// mid-session misses heartbeats, and Temporal retries the attempt on the
// next worker, which resumes from the dead session's heartbeat. Retries
// share one schedule-to-close budget: the task's remaining agent time.
func (t *taskRun) sessionOptions(remaining time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    remaining + activityio.SessionGrace,
		ScheduleToCloseTimeout: remaining + activityio.SessionGrace,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: 10 * time.Second,
			// every factoryd restart costs the session one attempt (a detach
			// and a reattach, roadmap 222, item 2)
			MaximumAttempts:        10,
			NonRetryableErrorTypes: []string{activityio.TerminalErrType},
		},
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
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRunningTime, t.taskID, began).Get(t.ctx, &ran); err != nil {
		workflow.GetLogger(t.ctx).Warn("running time", "task", t.taskID, "error", err)
	}
	return ran
}

// race runs a long activity. It races the terminal signals: when one
// decides the task, the activity is cancelled (RunSession then deletes
// its pod and namespace and revokes its credentials; the workflow waits
// for that) and the decision returned. It takes the gate supervisor's
// trips too.
func (t *taskRun) race(opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	return t.watch(true, opts, out, activity, args...)
}

// awaitSlot is the work bound's wait before a resumed card's session:
// AdmitResume until it grants, between asks the wait for a freed slot or a
// terminal signal. final is set when that signal decided the card.
func (t *taskRun) awaitSlot() (final, why string) {
	since := t.waitEnded
	if since.IsZero() {
		since = workflow.Now(t.ctx)
	}
	t.waitEnded = time.Time{}
	for {
		var s activityio.ResumeSlot
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityAdmitResume, t.taskID, since).Get(t.ctx, &s); err != nil {
			return "failed", "admit the resumed session: " + activityio.ErrMessage(err)
		}
		// a press's hold is in the store, which AdmitResume or the next
		// session's registration reads: no later wait takes the press
		t.dropHolds()
		if s.Granted {
			return "", ""
		}
		sel := workflow.NewSelector(t.ctx)
		for _, n := range []string{stepnames.SignalSlotFree, stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		sel.Select(t.ctx)
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalSlotFree).ReceiveAsync(nil) {
		}
		if final, why, ok := t.decided(); ok {
			return final, why
		}
	}
}

// sessionAnswered reports whether the session that started on model got a
// model answer, and records its start. The read runs
// from the session's own start when its result carries one, which for a
// session reattached after a restart lies before began. A failed read
// counts the session: a broken ledger must not loosen the cap.
func (t *taskRun) sessionAnswered(res activityio.SessionResult, began time.Time, attempt int, model string) bool {
	var ok bool
	in := activityio.SessionAnswerInput{TaskID: t.taskID, SessionID: res.SessionID, Model: model, Attempt: attempt, Since: cmp.Or(res.Started, began)}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySessionAnswered, in).Get(t.ctx, &ok); err != nil {
		workflow.GetLogger(t.ctx).Warn("read whether the session got an answer", "task", t.taskID, "error", err)
		return true
	}
	return ok
}

// roomLost reports whether err is a session activity's sessionfacts.ErrRoomLost.
func roomLost(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == sessionfacts.ErrRoomLost
}

// takeCheckin records the check-in a session ran, if any, and keeps its
// verdicts for the rounds after.
func (t *taskRun) takeCheckin(res activityio.SessionResult) {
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

// checkinTime is the time res's start check-in took, which is no agent time
// of the card (versionCheckinClock): the check-in is the factory's own work,
// and a mid-session one runs inside the session's own clock.
func (t *taskRun) checkinTime(res activityio.SessionResult) time.Duration {
	if t.checkinClock < versionCheckinClock || res.CheckIn == nil || res.CheckIn.Record == nil || res.CheckIn.Record.Moment == sessionfacts.CheckInSession {
		return 0
	}
	return res.CheckIn.Record.Duration
}

// handoverLines are what the next session is told beside a session's stop
// lines when that ended without a push: the commit its branch holds and
// whether the gates judged it, and the agent's last message. The check-in
// agent's handover note replaces them.
func (t *taskRun) handoverLines(res activityio.SessionResult) []string {
	var lines []string
	if res.Commit != "" {
		judged := "the gates have not judged it"
		if slices.Contains(t.judged, res.Commit) {
			judged = "the gates have judged it"
		}
		lines = append(lines, fmt.Sprintf("the branch holds %s; %s", res.Commit, judged))
	}
	if res.LastMessage != "" {
		lines = append(lines, worker.LastMessageLine+res.LastMessage)
	}
	return lines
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

// notStarted takes a session whose pod never left Pending, why its
// summary, which names what the pod waited on: the next
// session starts at once, or at the podWaits-th in a row ask is what to
// ask a human, and the count starts again.
func (t *taskRun) notStarted(why string) (ask cases.Stop) {
	t.pendingPods++
	workflow.GetLogger(t.ctx).Info("a session's pod never started; the next starts at once", "task", t.taskID, "in_a_row", t.pendingPods, "why", why)
	if t.pendingPods < podWaits {
		return cases.Stop{}
	}
	t.pendingPods = 0
	return PodNeverStartedReason(podWaits, why)
}

// noAnswer counts a step whose session got no model answer: at the
// unansweredSessions-th in a row ask is what to ask a human, naming the
// last stop, and the row starts again. The session loop counts its own.
func (t *taskRun) noAnswer(last string) (ask cases.Stop) {
	t.unanswered++
	workflow.GetLogger(t.ctx).Info("a step's session got no model answer; the next starts at once", "task", t.taskID, "in_a_row", t.unanswered, "stop", last)
	if t.unanswered < unansweredSessions {
		return cases.Stop{}
	}
	t.unanswered = 0
	return NoAnswerReason(unansweredSessions, last)
}

// platformDied keeps the record of a session the platform ended: at the
// platformDeathsAsk-th in a row ask is what to ask a human, naming each,
// and the row starts again.
func (t *taskRun) platformDied(death *kube.DeathRecord) (ask cases.Stop) {
	var d kube.DeathRecord
	if death != nil {
		d = *death
	}
	t.platformDeaths = append(t.platformDeaths, d)
	workflow.GetLogger(t.ctx).Info("the platform ended a session; the next starts at once", "task", t.taskID, "in_a_row", len(t.platformDeaths), "how", d.Short())
	if len(t.platformDeaths) < platformDeathsAsk {
		return cases.Stop{}
	}
	ask = PlatformEndedReason(t.platformDeaths)
	t.platformDeaths = nil
	return ask
}

// providerRefused takes a session the provider refused: behind the
// provider-freeze gate a refusal with a named reset holds the card to the
// reset (waitOnLimit), with no ladder climb, no attempt, no session-cap
// burn and no count toward the six-refusal escalation; else the task
// walks the ladder, or at the providerRefusals-th refusal in a row ask is
// what to ask a human, and the count starts again.
func (t *taskRun) providerRefused(refusals *int, w plans.ProviderWait, model string) (ask cases.Stop) {
	if t.providerFreeze >= versionProviderFreeze && !w.Until.IsZero() {
		workflow.GetLogger(t.ctx).Info("the model provider refused with a named reset; the task holds to it", "task", t.taskID, "status", w.Status, "until", w.Until)
		t.waitOnLimit(w, model)
		return cases.Stop{}
	}
	*refusals++
	if *refusals == 1 {
		workflow.GetLogger(t.ctx).Info("the model provider refused a session's first call; the task waits on it", "task", t.taskID, "status", w.Status, "reason", w.Reason)
	}
	if *refusals < providerRefusals {
		w.Backoff = ProviderBackoff(*refusals)
		t.waitOnProvider(w)
		return cases.Stop{}
	}
	ask = ProviderRefusedReason(*refusals, w.Status, w.Reason)
	*refusals = 0
	return ask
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
func (t *taskRun) waitOnProvider(w plans.ProviderWait) {
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityProviderWait, t.taskID, w).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the provider wait", "task", t.taskID, "error", err)
	}
	timerCtx, cancel := workflow.WithCancel(t.ctx)
	defer cancel()
	sel := workflow.NewSelector(t.ctx)
	for _, n := range []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed} {
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
	}
	sel.AddFuture(workflow.NewTimer(timerCtx, w.Backoff), func(workflow.Future) {})
	if t.holdStop >= versionHoldStop {
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalHeld), func(workflow.ReceiveChannel, bool) { t.dropHolds() })
	}
	sel.Select(t.ctx)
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
func (t *taskRun) waitOnLimit(w plans.ProviderWait, model string) {
	w.Backoff = w.Until.Sub(workflow.Now(t.ctx))
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityProviderWait, t.taskID, w).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the provider wait", "task", t.taskID, "error", err)
	}
	for workflow.Now(t.ctx).Before(w.Until) {
		timerCtx, cancel := workflow.WithCancel(t.ctx)
		timer := workflow.NewTimer(timerCtx, w.Until.Sub(workflow.Now(t.ctx)))
		moved, woken := false, false
		sel := workflow.NewSelector(t.ctx)
		sel.AddFuture(timer, func(workflow.Future) { woken = true })
		for _, n := range []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed, stepnames.SignalChangesRequested} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) { woken = true })
		}
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalProviderRetry), func(workflow.ReceiveChannel, bool) {
			// the retry switch cleared the gateway's hold: drop the
			// presses signalled while the hold ended
			for workflow.GetSignalChannel(t.ctx, stepnames.SignalProviderRetry).ReceiveAsync(nil) {
			}
			woken = true
		})
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalHumanComment), func(workflow.ReceiveChannel, bool) {
			woken = t.takeHoldComments(w.Words) || woken
		})
		if t.holdStop >= versionHoldStop {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalHeld), func(workflow.ReceiveChannel, bool) {
				t.dropHolds()
				woken = true
			})
		}
		sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalPolicyLoaded), func(workflow.ReceiveChannel, bool) {
			// the wake ends the wait only when the class's model moved;
			// drop the loads signalled while the check ran
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityLimitResume, t.taskID, model).Get(t.ctx, &moved); err != nil {
				workflow.GetLogger(t.ctx).Warn("read the class's model", "task", t.taskID, "error", err)
			}
			for workflow.GetSignalChannel(t.ctx, stepnames.SignalPolicyLoaded).ReceiveAsync(nil) {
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
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalHumanComment).ReceiveAsync(&sig) {
		switch {
		case t.fileAnswer(sig, t.escalation):
		case t.escalation != 0 && !t.counted(stepnames.SignalHumanComment, sig):
			// older than the last ask: it answered another wait's question
		default:
			t.insertAnswer(activityio.AnswerKey{Escalation: t.escalation, Comment: sig.Comment}, activityio.AnswerText(sig.Author, words, sig.Body, sig.At))
			heard = true
		}
		sig = activityio.TaskSignal{}
	}
	return heard
}

// dropHolds drops the hold presses signalled so far (versionHoldStop).
func (t *taskRun) dropHolds() {
	if t.holdStop < versionHoldStop {
		return
	}
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalHeld).ReceiveAsync(nil) {
	}
}

// dropRetryPresses drops the retry switch's presses signalled before a
// session starts (versionRetryPressDrop): that session is their probe.
func (t *taskRun) dropRetryPresses() {
	if t.retryPressDrop < versionRetryPressDrop {
		return
	}
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalProviderRetry).ReceiveAsync(nil) {
	}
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

func isNothingToRoll(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == activityio.ErrNothingToRoll
}

func drawRefused(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == activityio.ErrDrawRefused
}

// imageNotPinned is a RunSession that refused its card's image as one with
// no pin in force (ErrImageNotPinned).
func imageNotPinned(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == sessionfacts.ErrImageNotPinned
}

// ProviderRefusedReason is the ask of a card the provider refused n
// sessions in a row, the last with status and reason.
func ProviderRefusedReason(n, status int, reason string) cases.Stop {
	return cases.Stop{Reason: fmt.Sprintf(providerRefused+"%d sessions in a row (status %d): %s", n, status, reason), Kind: casekinds.CaseProviderRefused,
		Facts: map[string]any{cases.FactInARow: n}}
}

// NoAnswerReason is the ask of a card whose n sessions in a row got no
// model answer, the last one stopping on last.
func NoAnswerReason(n int, last string) cases.Stop {
	return cases.Stop{Reason: fmt.Sprintf(noModelAnswer+"%d sessions in a row ended without one and took no number of the session cap. "+
		"Find what kept the model from answering (the gateway, the provider or the session's pod), then answer to start the next session. The last stop: %s",
		n, last), Kind: casekinds.CaseNoAnswer, Facts: map[string]any{cases.FactInARow: n}}
}

// ProverUnprovedReason is the ask of a prover whose run ended with no
// filing standing while its plan owes u's proofs: the prover's own
// escalate's, as a coding agent's, when it asked, also once its filing
// stood and its proofs are stored.
func ProverUnprovedReason(u activityio.Unproved) cases.Stop {
	proofs := fmt.Sprintf("The prover's run ended with %d of the plan's %s not stored.", u.Owed-u.Stored, textutil.Plural(u.Owed, "proof", "proofs"))
	if u.Stored >= u.Owed {
		proofs = fmt.Sprintf("The plan's %s stored.", textutil.Plural(u.Owed, "proof is", "proofs are"))
	}
	if u.Asked != nil {
		return cases.Stop{Reason: u.Why + "\n\n" + proofs, Kind: casekinds.CaseAgentEscalate}
	}
	return cases.Stop{Reason: proofs + "\nOnce the prover ends, the criteria gate holds each criterion without a stored proof unmet.\nHow the run ended: " + cases.EndSentence(u.Why) + " Answer to run the prover again.", Kind: casekinds.CaseOther}
}

// ProverEndReason is the end of a prover whose wait on its
// ProverUnprovedReason ended it why: the plan's proofs it leaves unstored,
// or that it stored.
func ProverEndReason(u activityio.Unproved, why string) string {
	if u.Stored >= u.Owed {
		return fmt.Sprintf("%s; the prover ended with the plan's %s stored", why, textutil.Plural(u.Owed, "proof", "proofs"))
	}
	return fmt.Sprintf("%s; the prover ended with %d of the plan's %s not stored", why, u.Owed-u.Stored, textutil.Plural(u.Owed, "proof", "proofs"))
}

// PodNeverStartedReason is the ask of a card whose pod never started in n
// sessions in a row, the last wait why.
func PodNeverStartedReason(n int, why string) cases.Stop {
	return cases.Stop{Reason: fmt.Sprintf(podNeverStarted+"%d sessions in a row waited for it, and no agent ran. Rung 0 starts the next session once a session of any card starts. "+
		"No agent can free a node or a registry, so a rung hands this to a human, who frees what it waits on (a node's cpu, "+
		"memory or ephemeral storage, or the registry of its image) and answers to start the next session. The last wait: %s", n, why), Kind: casekinds.CasePodNeverStarted,
		Facts: map[string]any{cases.FactInARow: n}}
}

// FiledNotRunReason is the ask of a prover whose filing's run at main ran
// no test n times in a row, the last why.
func FiledNotRunReason(n int, why string) cases.Stop {
	return cases.Stop{Reason: fmt.Sprintf("The run of the prover's filed tests at main ran no test %d times in a row. Rung 0 runs the tests again once a session of any card starts. "+
		"No agent can free a node or a registry, so a rung hands this to a human, who frees what its runner pod waits on (a node's cpu, "+
		"memory or ephemeral storage, or the registry of its image) and answers to run the tests again. The last try: %s", n, why), Kind: casekinds.CasePodNeverStarted,
		Facts: map[string]any{cases.FactInARow: n}}
}

// PlatformEndedReason is the ask of a card whose last sessions the platform
// ended, deaths their records in order: when, on which node and how each
// ended.
func PlatformEndedReason(deaths []kube.DeathRecord) cases.Stop {
	var b strings.Builder
	fmt.Fprintf(&b, platformEnded+"%d in a row.", len(deaths))
	for _, d := range deaths {
		on := ""
		if d.Node != "" {
			on = " on " + d.Node
		}
		fmt.Fprintf(&b, " At %s UTC%s, %s.", kube.Clock(d.At), on, d.Short())
	}
	return cases.Stop{Reason: b.String(), Kind: casekinds.CasePlatformFault, Facts: map[string]any{cases.FactInARow: len(deaths)}}
}

// ProviderBackoff is the wait after the nth refusal of the model provider in
// a row: 2 minutes, doubling, at most 30. A card waits it between its
// sessions, the project agent between the calls of its turn.
func ProviderBackoff(n int) time.Duration {
	return min(2*time.Minute<<min(n-1, 4), 30*time.Minute)
}

// providerRefusals is how many sessions in a row the provider may refuse
// before a human hears of it, with providerRefused opening the reason.
const (
	providerRefusals = 6
	providerRefused  = "the model provider refused the first call of "
)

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
