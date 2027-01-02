package taskflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// scheduleBeside starts the review and the audit beside the checks wait
// on head, in their stages' order, under one rule: only the pinned
// process's own order decides — the gate comes after the checks and the
// local gates before them, so the gate's inputs are all known — and a
// stage that does not run for the task starts nothing, since it would
// never take the call. A roll makes no model call; anything
// else (a run from before the change, a process with the old order)
// keeps the sequential gate.
func (t *taskRun) scheduleBeside(head string, g *gateresults.GateResults) {
	at := func(name string) int {
		return slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == name })
	}
	checks := at(policy.StageChecks)
	localAfter := slices.ContainsFunc([]string{policy.StagePolicy, policy.StageMigration, policy.StageReproduction},
		func(name string) bool { return at(name) > checks })
	if t.rolling || checks < 0 || localAfter {
		return
	}
	runs := func(stage int) bool { return stage > checks && t.skipReason(t.cfg.Stages[stage]) == "" }
	start := func(stage, activity string, args ...any) {
		t.beside = append(t.beside, &besideRun{stage: stage, head: head, since: workflow.Now(t.ctx),
			gateRun: t.startGate(fanOutOptions(), activity, args...)})
	}
	gates := *g
	gates.Beside = true
	if runs(at(policy.StageReview)) {
		start(policy.StageReview, stepnames.ActivityModelReview, t.taskID, t.pr, head, gates, gateresults.LastVerdict(t.reviews), len(t.reviews)+1)
	}
	if runs(at(policy.StageAudit)) {
		start(policy.StageAudit, stepnames.ActivityGateAudit, t.taskID, t.pr, head, gates, t.round)
	}
}

// keepTrip keeps a gate trip of a gate beside the checks wait, while it
// runs, for its supervision: its stage's, or
// the next wait's at once; any other trip that is
// not the watched run's is stale, its run ended, and is dropped.
func (t *taskRun) keepTrip(trip gateresults.GateTrip) {
	for _, f := range t.beside {
		if f.owns(trip) && !f.future.IsReady() {
			f.trips = append(f.trips, trip)
			return
		}
	}
	t.dropTrips(trip)
}

// besideGate runs stage's gate, which opens gate, on head: the call
// scheduled beside the checks wait on the same head is awaited; any other
// head — one the checks re-run made, or a run from before the change —
// runs the gate sequentially after the checks, cancelling a call still
// beside an older head. A human's answer to the awaited call's escalation,
// or to the one it asked while the checks wait ran,
// as rung 0's resolution of it (versionCases), runs the gate sequentially
// too, as gateActivity runs a gate again.
func (t *taskRun) besideGate(stage, gate, head string, out any, activity string, args ...any) (verdict, bool, error) {
	if i := slices.IndexFunc(t.beside, func(f *besideRun) bool { return f.stage == stage }); i >= 0 {
		f := t.beside[i]
		t.beside = slices.Delete(t.beside, i, i+1)
		switch {
		case f.head != head:
			t.stopBeside(activityio.ChecksFailed, f)
		case f.asked.Reason != "" || f.answered:
			if v, stop := t.besideAnswered(f); stop {
				return v, true, nil
			}
		default:
			v, decided, err := t.awaitBeside(f, gate, out)
			if !decided || v.escalate.Reason == "" {
				return v, decided, err
			}
			t.askFacts = v.escalate.Asked
			if v, stop := t.gateEscalated(v.escalate); stop {
				return v, true, nil
			}
		}
	}
	return t.gateActivity(true, fanOutOptions(), out, activity, args...)
}

// askBeside asks the human at once what the gate supervisor's escalation
// of run, a gate beside the checks wait, puts: the
// gate's call is cancelled, as an escalation cancels a sequential gate's,
// and the checks wait goes on. Green checks hand the question to the
// gate's stage (besideAnswered); a head that goes back withdraws it
// (stopBeside). stop: the question could not be asked.
func (t *taskRun) askBeside(run *gateRun, s cases.Stop) (verdict, bool) {
	f := t.beside[slices.IndexFunc(t.beside, func(f *besideRun) bool { return f.gateRun == run })]
	run.cancel()
	_ = run.future.Get(t.ctx, nil)
	t.dropTrips(run.trips...)
	run.trips = nil
	if err := t.ask(s, cases.EscalationQuestion(s.Reason), nil); err != nil {
		return verdict{final: "failed", reason: escalateFailed + activityio.ErrMessage(err)}, true
	}
	if res := t.takeResolution(); res != nil {
		// rung 0 took the stop: the gate's stage takes its resolution, no
		// one asked
		f.answered, f.resolution = true, res
		return verdict{}, false
	}
	f.asked, f.comment, f.caseID = s, t.escalation, t.caseID
	return verdict{}, false
}

// besideAnswered waits for the answer to f's question, asked while the
// checks wait ran (askBeside), as gateEscalated waits for one: an answer
// a later escalation's wait read answers it at once (fileAnswer), as rung
// 0's resolution does, and with none the question is asked again after a
// later escalation.
func (t *taskRun) besideAnswered(f *besideRun) (verdict, bool) {
	switch {
	case f.answered:
		if f.resolution != nil {
			t.resolution = f.resolution
		}
		return t.gateAnswered("", "", nil)
	case f.comment != t.escalation:
		return t.gateEscalated(f.asked)
	}
	return t.gateAnswered(t.awaitAnswer(cases.EscalationQuestion(f.asked.Reason), nil))
}

// answerBeside answers each ask beside the checks that holds case caseID
// with res, the case's resolution (versionBesideCase): the stops of the
// review and the audit on one head share one case, and one resolution
// answers both. Its verdicts are the wait's that took it, recorded once.
func (t *taskRun) answerBeside(caseID int64, res cases.Resolution) {
	for _, f := range t.beside {
		if f.asked.Reason != "" && !f.answered && f.caseID == caseID &&
			workflow.GetVersion(t.ctx, "beside-case", workflow.DefaultVersion, versionBesideCase) >= versionBesideCase {
			f.answered, f.resolution = true, &res
		}
	}
}

// awaitBeside waits for a gate scheduled beside the checks wait as watch
// waits for a gate: the task's row is in the
// gate while it waits, the terminal signals race it, and the gate's
// trips, those kept while another wait ran first, are acted on as a
// sequential gate's are. One that decides
// cancels the call and returns the task's verdict; one that does not
// (another pull request's event) is dropped and the wait goes on.
func (t *taskRun) awaitBeside(f *besideRun, gate string, out any) (verdict, bool, error) {
	if !f.future.IsReady() {
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetGate, t.taskID, gate, f.since).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("enter gate "+gate, "task", t.taskID, "error", err)
		}
	}
	v, decided, err := t.watchRuns(true, f.gateRun, out)
	// the trips kept for the gate that it ended before taking
	t.dropTrips(f.trips...)
	return v, decided, err
}

// waitChecksArgs are WaitChecks' arguments on commit: follow only from a
// run at versionChecksFollow, one from before passing none.
func (t *taskRun) waitChecksArgs(commit string, follow bool) []any {
	if t.checksFollow < versionChecksFollow {
		return []any{t.taskID, commit}
	}
	return []any{t.taskID, commit, follow}
}

// waitChecks runs the checks wait on commit until its checks end, and starts it
// again after each pause of a part's move that held them back, after each re-run of
// a job that ended without a verdict, and while main is
// red the same way. onRedMain says that a red main held a red head.
func (t *taskRun) waitChecks(commit string, follow bool, checks *activityio.ChecksResult) (onRedMain bool, v verdict, decided bool, err error) {
	for {
		*checks = activityio.ChecksResult{}
		v, decided, err = t.gateActivity(true, t.checksOptions(), checks, stepnames.ActivityWaitChecks, t.waitChecksArgs(commit, follow)...)
		onRedMain = onRedMain || checks.State == activityio.ChecksMainRed
		if decided || err != nil || checks.State != activityio.ChecksHeld && checks.State != activityio.ChecksMainRed {
			return onRedMain && checks.State == activityio.ChecksFailure, v, decided, err
		}
	}
}

// nextHead takes the checks stage from commit to *head, the pull request's
// new head (a re-run's, a re-fire's or anyone's push): the gates beside
// the old one are cancelled for why, and the new head runs them
// sequentially. Before the gates passed, *head must change what the stages
// so far judged, else they all run again on it (movedPast).
func (t *taskRun) nextHead(name, commit string, head *string, g *gateresults.GateResults, review *gateresults.Review, why string) ([]string, verdict, bool) {
	t.cancelBeside(why)
	if t.autoMovedHead >= versionAutoMovedHead {
		judged := t.gatedChange
		if !t.pastGates {
			judged = t.changeSet(commit)
		}
		if v, again := t.movedPast(*head, judged); again {
			return nil, v, true
		}
	}
	return t.runStage(name, head, g, review)
}

// cancelBeside cancels every gate still beside a checks wait (stopBeside).
func (t *taskRun) cancelBeside(why string) {
	runs := t.beside
	t.beside = nil
	t.stopBeside(why, runs...)
}

// stopBeside cancels the calls of runs and waits for them to end: no
// review comment lands on a head that goes back to the agent, and no
// call outlives the pass that scheduled it. The trips kept for them are
// dropped, and a question one's escalation asked is withdrawn for why,
// none for "": the task's end closes it, and ends
// the case of an ask rung 1 holds (versionCaseHeld). The comments still
// unread are filed first, so a withdrawn question's answers so far stay
// with the human's answers; later ones answer it no more.
func (t *taskRun) stopBeside(why string, runs ...*besideRun) {
	for _, f := range runs {
		f.cancel()
	}
	for _, f := range runs {
		_ = f.future.Get(t.ctx, nil)
		t.dropTrips(f.trips...)
	}
	asked := slices.DeleteFunc(slices.Clone(runs), func(f *besideRun) bool { return f.asked.Reason == "" })
	if why == "" {
		for _, f := range asked {
			if f.comment == 0 {
				t.endHeldAsk(f, "the run ended")
			}
		}
		return
	}
	if len(asked) == 0 {
		return
	}
	var shown activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalCaseFaced).ReceiveAsync(&shown) {
		t.takeFaced(shown, "", asked...)
		shown = activityio.TaskSignal{}
	}
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalHumanComment).ReceiveAsync(&sig) {
		if !t.fileAnswer(sig, 0) {
			t.counted(stepnames.SignalHumanComment, sig)
		}
	}
	for _, f := range asked {
		if f.comment == 0 {
			t.endHeldAsk(f, why)
			continue
		}
		var withdrawn int64
		if err := workflow.ExecuteActivity(t.short, gateresults.ActivityWithdrawQuestion, t.taskID, f.asked.Reason, f.comment, why, f.caseID).Get(t.ctx, &withdrawn); err != nil {
			workflow.GetLogger(t.ctx).Warn("withdraw the question", "task", t.taskID, "error", err)
			continue
		}
		if i := slices.IndexFunc(t.anchors, func(a activityio.Anchor) bool { return !a.Request && a.Comment == f.comment }); i >= 0 {
			t.anchors[i].Withdrawn = withdrawn
		}
	}
}

// endHeldAsk ends the case of stopped ask f, which rung 1 holds and whose
// face the run does not know, for why (versionCaseHeld): EndCase withdraws
// a face the store holds, so rung 1 faces no question that no longer
// stands.
func (t *taskRun) endHeldAsk(f *besideRun, why string) {
	if f.caseID == 0 || !t.caseHeld() {
		return
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityEndCase, f.caseID, why).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("end the case of the stopped ask", "task", t.taskID, "case", f.caseID, "error", err)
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
	trips           []gateresults.GateTrip
	asking          workflow.Future
	trip            gateresults.GateTrip
	waited, retried bool
}

// owns: trip is one of the run's, by the activity id the run has,
// else by the activity's name.
func (r *gateRun) owns(trip gateresults.GateTrip) bool {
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
func (t *taskRun) dropTrips(trips ...gateresults.GateTrip) {
	for _, trip := range trips {
		t.drops = append(t.drops, workflow.ExecuteActivity(t.short, stepnames.ActivityDropTrip, t.taskID, trip))
	}
}

// endTrips drops the trips no run took, their runs ended with the task,
// and waits for every drop, so none is abandoned with the workflow.
func (t *taskRun) endTrips() {
	for {
		var trip gateresults.GateTrip
		for workflow.GetSignalChannel(t.ctx, gateresults.SignalGateBound).ReceiveAsync(&trip) {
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
func (t *taskRun) askGate(trip gateresults.GateTrip, run *gateRun) workflow.Future {
	// a session's wait would trip again past its own start-to-close, and
	// so would any wait whose doubled bound outlasts the attempt (a merge:
	// 2 x 90 s against 2 min; the checks wait from versionChecksWait on,
	// whose poll ends a minute after the first trip's supervisor budget, so
	// a second wait could not run, offers none);
	// a retry on the last attempt would fail the activity
	maxAttempts := run.opts.RetryPolicy.MaximumAttempts
	in := gateresults.GateSupervision{Trip: trip, Input: run.args, CanWait: !run.waited && trip.Activity != stepnames.ActivityRunSession && 2*trip.Bound < run.opts.StartToCloseTimeout &&
		!(trip.Activity == stepnames.ActivityWaitChecks && t.checksWait >= versionChecksWait),
		CanRetry: !run.retried && (maxAttempts == 0 || trip.Attempt < maxAttempts), PolicyVersion: t.cfg.PolicyVersion}
	return workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, reviewOptions()), stepnames.ActivitySuperviseGate, t.taskID, in)
}

// GateStopped opens the gate supervisor's escalation.
const GateStopped = "The gate supervisor stopped "

// gateAnswer waits for SuperviseGate's decision; a failed call escalates.
func (t *taskRun) gateAnswer(ask workflow.Future) gateresults.GateDecision {
	var d gateresults.GateDecision
	if err := ask.Get(t.ctx, &d); err != nil {
		return gateresults.GateDecision{Action: sessionfacts.ActionEscalate, Diagnosis: "the gate supervisor failed: " + activityio.ErrMessage(err),
			Recommendation: "look at the activity and its alert yourself"}
	}
	return d
}

// GateStopReason is the gate supervisor's escalation of trip, decided as d.
// The supervisor's words stand on one line each, so every line opening is
// the code's.
func GateStopReason(trip gateresults.GateTrip, d gateresults.GateDecision) cases.Stop {
	reason := fmt.Sprintf(GateStopped+"%s (attempt %d) past its bound of %s: %s", trip.Activity, trip.Attempt, trip.Bound,
		strings.ReplaceAll(d.Diagnosis, "\n", " "))
	return cases.Stop{Reason: reason, Kind: casekinds.CaseGateStop,
		Facts: map[string]any{"gate": trip.Activity, cases.FactAttempt: int(trip.Attempt), cases.FactBound: trip.Bound.String(), cases.FactDiagnosis: strings.ReplaceAll(d.Diagnosis, "\n", " ")}}
}

// gateStop is the gate supervisor's stop of trip decided as d, the refused
// review's when the newest review of the head refused it with findings: its
// face then offers to overrule the review.
func (t *taskRun) gateStop(trip gateresults.GateTrip, d gateresults.GateDecision) cases.Stop {
	s := GateStopReason(trip, d)
	if t.reviewRefused() {
		s.Facts[cases.FactReviewRefused] = true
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
func GateAsked(d gateresults.GateDecision) *casekinds.AskFacts {
	if d.Recommendation == "" && d.Answer == "" {
		return nil
	}
	return &casekinds.AskFacts{Recommendation: d.Recommendation, Answer: d.Answer}
}

// actOnGate takes the decision on the still running activity: stop with
// the task's verdict on cancel and escalate.
func (t *taskRun) actOnGate(trip gateresults.GateTrip, d gateresults.GateDecision, run *gateRun) (verdict, bool) {
	switch d.Action {
	case sessionfacts.ActionWait:
		run.waited = true
	case gateresults.ActionRetry:
		run.retried = true
	case gateresults.ActionCancel:
		return verdict{final: "failed", reason: "the gate supervisor cancelled " + trip.Activity + ": " + d.Diagnosis, cancelled: true}, true
	case sessionfacts.ActionEscalate:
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

// gateEscalated waits on the human a gate supervisor's escalation asks:
// stop with the task's verdict when the answer decides it (a close, or a
// change request back to the agent), else the task is in review again and
// the gate runs again.
func (t *taskRun) gateEscalated(s cases.Stop) (verdict, bool) {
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
	case res != nil && res.Action == cases.ActSuccessor:
		final, why := t.closeIntoSuccessor("")
		return verdict{final: final, reason: why}, true
	case res != nil && res.Action == cases.ActClose:
		final, why := t.awaitClose()
		return verdict{final: final, reason: why}, true
	case res != nil && res.Action == cases.ActRerunChecks:
		head := t.head
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, head).Get(t.ctx, &head); err != nil {
			return verdict{final: "failed", reason: "re-run the checks: " + activityio.ErrMessage(err)}, true
		}
		t.rerunHead = head
		// the gates beside the old head's checks stop: the new head's
		// checks wait runs its own
		t.cancelBeside(activityio.ChecksFailed)
		return t.verify(head), true
	case res != nil && res.Action == cases.ActHandover:
		t.nextModel = t.handoverModel("", res.Args)
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "in-review").Get(t.ctx, nil); err != nil {
		return verdict{final: "failed", reason: "set in-review: " + activityio.ErrMessage(err)}, true
	}
	return verdict{}, false
}

// roomGates are the gates whose runner pods wait for a node outside their
// activity (versionGateRoom).
var roomGates = []string{stepnames.ActivityGateReproduction, stepnames.ActivityGateCriteria, stepnames.ActivityProofsAtMain}

// gateActivity runs a long gate's activity: WaitChecks, GateReproduction
// and ModelReview race the terminal signals (terminal), Merge does not.
// It takes the gate supervisor's trips, and a human's answer to its escalation runs the gate again with the same
// arguments (a merge keeps its approval); a change request sent meanwhile
// goes back to the agent. A merge whose wait left the merge queue returns
// on the answer instead, undecided with retake: its caller takes the turn
// again (mergeAtTurn). A gate that runs runner pods (roomGates) takes, from
// versionGateRoom, its place in line for a node as its last argument, the
// time of its first run: one whose pod found no room waits for it in
// ActivityAwaitRoom from that place, and runs again, with the same
// arguments, on the room that step held.
func (t *taskRun) gateActivity(terminal bool, opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	var line time.Time
	if t.gateRoom >= versionGateRoom && slices.Contains(roomGates, activity) {
		line = workflow.Now(t.ctx)
		args = append(args, line)
	}
	for {
		var v verdict
		var decided bool
		var err error
		if terminal {
			v, decided, err = t.race(opts, out, activity, args...)
		} else {
			v, decided, err = t.watch(false, opts, out, activity, args...)
		}
		if !decided && roomLost(err) {
			if v, decided, err := t.race(awaitRoomOptions(), nil, stepnames.ActivityAwaitRoom, t.taskID, line); decided || err != nil {
				return v, decided, err
			}
			continue
		}
		if !decided || v.escalate.Reason == "" {
			return v, decided, err
		}
		t.askFacts = v.escalate.Asked
		if v, stop := t.gateEscalated(v.escalate); stop {
			return v, true, nil
		}
		if activity == stepnames.ActivityMerge && t.turnLost {
			return verdict{retake: true}, false, nil
		}
	}
}

// watch runs the activity until it returns, a terminal signal decides the
// task (terminal), or the gate supervisor stops it. decided: the verdict
// is the task's, the activity cancelled and waited for.
func (t *taskRun) watch(terminal bool, opts workflow.ActivityOptions, out any, activity string, args ...any) (verdict, bool, error) {
	// trips of runs that ended before this one: none is its own; a
	// gate beside the checks wait keeps its own, the rest are dropped
	var trip gateresults.GateTrip
	for workflow.GetSignalChannel(t.ctx, gateresults.SignalGateBound).ReceiveAsync(&trip) {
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
	trips := workflow.GetSignalChannel(t.ctx, gateresults.SignalGateBound)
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
			for _, n := range []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed} {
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
		var trip gateresults.GateTrip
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

// reproduction runs the reproduction gate on commit into out: a sandbox
// that could not start asks the human (its start escalation), and the
// answer runs the gate again, as gateEscalated's.
func (t *taskRun) reproduction(out *gateresults.ReproResult, commit string) (verdict, bool, error) {
	for {
		*out = gateresults.ReproResult{}
		v, decided, err := t.gateActivity(true, reproOptions(), out, stepnames.ActivityGateReproduction, t.taskID, t.pr.Number, commit)
		if decided || err != nil || out.Escalate == "" {
			return v, decided, err
		}
		if v, stop := t.gateEscalated(cases.Stop{Reason: out.Escalate, Kind: casekinds.CaseOther, Facts: map[string]any{"gate": stepnames.ActivityGateReproduction}}); stop {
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
func (t *taskRun) criteria(out *gateresults.CriteriaResult, commit string) (verdict, bool, error) {
	for {
		*out = gateresults.CriteriaResult{}
		v, decided, err := t.gateActivity(true, reproOptions(), out, stepnames.ActivityGateCriteria, t.taskID, t.pr.Number, commit, t.checkedHead)
		if err != nil {
			return v, decided, err
		}
		if decided {
			return v, true, nil
		}
		if out.Escalate != "" {
			if v, stop := t.gateEscalated(cases.Stop{Reason: out.Escalate, Kind: casekinds.CaseOther}); stop {
				return v, true, nil
			}
			continue
		}
		if len(out.Holdouts) == 0 {
			return v, decided, nil
		}
		var res gateresults.HoldoutSettlement
		// SettleHoldouts, which only a history that recorded hold-out reds
		// calls, settles at once: a short activity's options bound it
		v, decided, err = t.gateActivity(true, FinishOptions(), &res, stepnames.ActivityHoldoutSettlement, t.taskID, t.cfg.PolicyVersion, t.pr.Number, commit, out.Holdouts)
		if err != nil {
			return v, decided, err
		}
		if decided {
			return v, true, nil
		}
		switch {
		case res.Ask != "":
			if v, stop := t.gateEscalated(cases.Stop{Reason: res.Ask, Kind: casekinds.CaseOther}); stop {
				return v, true, nil
			}
		case len(res.Findings) > 0:
			return verdict{findings: res.Findings, reason: "the settlement of the extra promises has findings", requested: true}, true, nil
		}
		continue // settled, or the answer said run it again: the gate runs again
	}
}

// drainReruns takes the pending re-runs of the checks and reports whether
// one counts.
func (t *taskRun) drainReruns() bool {
	rerun := false
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalRerunChecks).ReceiveAsync(&sig) {
		rerun = t.counted(stepnames.SignalRerunChecks, sig) || rerun
	}
	return rerun
}

// drainCompanions takes a pending companion_landed:
// the poller sent it because every pin the card carries reads met, so the
// gates read again from the first stage.
func (t *taskRun) drainCompanions() bool {
	var sig activityio.TaskSignal
	return workflow.GetSignalChannel(t.ctx, stepnames.SignalCompanionLanded).ReceiveAsync(&sig)
}

// drainFolds takes the pending roll_folded signals; RollCommit writes what
// they announce.
func (t *taskRun) drainFolds() bool {
	folded := false
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalRollFolded).ReceiveAsync(nil) {
		folded = true
	}
	return folded
}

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
// supervisor's reads (gateresults.BundleReads), the pinned supervisor_timeout and two
// minutes; its poll ends one minute before that. A run from before keeps
// its recorded 45m + 1m.
func (t *taskRun) checksOptions() workflow.ActivityOptions {
	timeout := t.checksBound() + activityio.ChecksPollMargin
	if t.checksWait >= versionChecksWait {
		timeout += gateresults.BundleReads + cmp.Or(t.cfg.Task.SupervisorTimeout, policy.MaxSupervisorTimeout) + time.Minute
	}
	return workflow.ActivityOptions{
		StartToCloseTimeout:    timeout,
		ScheduleToCloseTimeout: timeout,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy:            awayRetry(),
	}
}

// legacyChecksTimeout is the checks wait's limit for a run from before
// versionChecksWait.
const legacyChecksTimeout = 45 * time.Minute
