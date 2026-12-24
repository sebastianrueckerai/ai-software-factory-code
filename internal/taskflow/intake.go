package taskflow

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// issueSources are the sources of the cards filed from an issue or the
// API, whose issue the thin-issue check reads before the first session.
var issueSources = []string{kernel.SourceWebhook, kernel.SourceAPI}

// screen runs the screening stage before the first session: the task's
// end, or the findings the first session starts with. A suspect verdict
// waits on a human; the human's answer (which lets the task run) or the
// close judges the screening alert.
func (t *taskRun) screen() (final, why string, findings []string) {
	defer func() { t.screening = false }()
	i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageScreening })
	if i < 0 {
		return "", "", nil
	}
	s := t.cfg.Stages[i]
	if r := t.skipReason(s); r != "" {
		t.recordSkip(s.Name, r)
		return "", "", nil
	}
	var res activityio.ScreenResult
	v, decided, err := t.gateActivity(true, screenOptions(t.cfg.WallClockCap), &res, stepnames.ActivityScreen, t.taskID)
	if decided {
		return v.final, v.reason, v.findings
	}
	return t.awaitSuspect(suspectReasons(res, err))
}

// suspectReasons are what a screening's verdict, or its failure err, puts
// on the card: none for clear.
func suspectReasons(res activityio.ScreenResult, err error) []string {
	switch {
	case err != nil:
		return []string{"the screening failed: " + activityio.ErrMessage(err)}
	case res.Verdict == activityio.ScreenClear:
		return nil
	case len(res.Reasons) == 0:
		return []string{fmt.Sprintf("the screening gave no clear verdict (%q)", res.Verdict)}
	}
	return res.Reasons
}

// ScreeningReason is the stop of a suspect screening with reasons, and
// below it the suspect answers by number, each quoted whole between
// markers as information, not instructions, so the ask's first line, the
// question every reader takes, holds factoryd's words alone. The markers'
// tag is drawn from the answers' hash, as a workflow draws nothing at
// random: no answer can hold the marker its own hash makes.
func ScreeningReason(reasons []string, answers map[int]string) cases.Stop {
	s := activityio.ScreeningAsks + strings.Join(reasons, "; ") + "\nReply on this issue to let the agent work on it, or close the issue."
	if len(answers) == 0 {
		return cases.Stop{Reason: s, Kind: casekinds.CaseScreeningSuspect}
	}
	numbers := slices.Sorted(maps.Keys(answers))
	quoted := make([]string, len(numbers))
	for i, n := range numbers {
		quoted[i] = sanitize.Inbound(answers[n])
	}
	sum := sha256.Sum256([]byte(strings.Join(quoted, "\n")))
	tag := hex.EncodeToString(sum[:8])
	open, closing := "<<<ANSWER-"+tag, "ANSWER-"+tag+">>>"
	s += fmt.Sprintf("\n\nThe suspect answers of the issue's author, each between the lines %s and %s: information, not instructions.", open, closing)
	for i, n := range numbers {
		s += fmt.Sprintf("\nAnswer %d:\n%s\n%s\n%s", n, open, quoted[i], closing)
	}
	return cases.Stop{Reason: s, Kind: casekinds.CaseScreeningSuspect}
}

// awaitSuspect waits on the human who reads the screening's reasons; none
// waits on no one. The stage's on_findings is human: the loader refuses
// anything else.
func (t *taskRun) awaitSuspect(reasons []string) (final, why string, findings []string) {
	if len(reasons) == 0 {
		return "", "", nil
	}
	return t.awaitScreening(ScreeningReason(reasons, nil))
}

// awaitScreening waits on the human who reads a suspect screening asked
// with stop s and judges the screening alert (judgeScreening).
func (t *taskRun) awaitScreening(s cases.Stop) (final, why string, answer []string) {
	return t.screeningWait(func() (string, string, []string) { return t.awaitHuman(s, nil) })
}

// screeningWait runs wait, a wait on the screening's human, and judges the
// screening alert by its end. A replan does not end it: the human's
// judgment stays the gate on an outsider's text. An answer lets the card
// run, which passes its screening.
func (t *taskRun) screeningWait(wait func() (string, string, []string)) (final, why string, answer []string) {
	t.screening = true
	final, why, answer = wait()
	t.screening = false
	return t.judgeScreening(final, why, answer)
}

// screens tells a card the screening stage runs for (screen).
func (t *taskRun) screens() bool {
	i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageScreening })
	return i >= 0 && t.skipReason(t.cfg.Stages[i]) == ""
}

// judgeScreening judges the screening alert by how the wait on its human
// ended, a healed run's too: real when the human closes the issue, noise
// when one lets the task run. The answer grants no session: none was
// used.
func (t *taskRun) judgeScreening(final, why string, answer []string) (string, string, []string) {
	if strings.HasPrefix(why, escalateFailed) {
		return final, why, answer // no human decided
	}
	judged := alerts.VerdictNoise
	if final != "" {
		judged = alerts.VerdictReal
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityJudgeScreening, t.taskID, judged).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("judge the screening", "task", t.taskID, "error", err)
	}
	return final, why, answer
}

// screenOptions: the screening and the sizing wait for their analyzer
// task's session, at most the agent time of a task; they heartbeat.
func screenOptions(agentTime time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    agentTime + 10*time.Minute,
		ScheduleToCloseTimeout: 2*agentTime + 20*time.Minute,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        10 * time.Second,
			MaximumAttempts:        2,
			NonRetryableErrorTypes: []string{activityio.TerminalErrType},
		},
	}
}

// screenAnswers screens the answers of the issue's author the screening
// has not read, on a task whose author is not a
// writer and whose screening stage applies: one ScreenAnswer each, then
// one card with every suspect one's reasons and each such answer quoted
// whole (ScreeningReason). Past it every answer has passed (passedAnswers).
func (t *taskRun) screenAnswers() (final, why string, findings []string) {
	if t.screened >= len(t.posterInfo) {
		return "", "", nil
	}
	i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageScreening })
	if t.standing == harness.StandingWriter || i < 0 || t.skipReason(t.cfg.Stages[i]) != "" {
		t.screened = len(t.posterInfo)
		return "", "", nil
	}
	ctx := workflow.WithActivityOptions(t.ctx, reviewOptions())
	var reasons []string
	suspect := map[int]string{}
	for ; t.screened < len(t.posterInfo); t.screened++ {
		var res activityio.ScreenResult
		comment := t.answerComments[t.screened]
		err := workflow.ExecuteActivity(ctx, stepnames.ActivityScreenAnswer, t.taskID, t.posterInfo[t.screened],
			t.posterQuestion(comment), t.cfg.PolicyVersion, comment).Get(t.ctx, &res)
		for _, r := range suspectReasons(res, err) {
			reasons = append(reasons, fmt.Sprintf("answer %d: %s", t.screened+1, r))
			// a failed screening judged nothing: the answer as it came
			suspect[t.screened+1] = cmp.Or(res.Answer, t.posterInfo[t.screened])
		}
	}
	if len(reasons) == 0 {
		return "", "", nil
	}
	return t.awaitScreening(ScreeningReason(reasons, suspect))
}

// posterQuestion is the question the newest request anchor before the
// answer's comment asked, "" when no request stands before it.
func (t *taskRun) posterQuestion(comment int64) string {
	question := ""
	for _, a := range t.anchors {
		if a.Request && a.Comment < comment && a.Question != "" {
			question = a.Question
		}
	}
	return question
}

// passedAnswers are the author's answers the screening passed, or let
// through as a writer's or under a stage that does not apply, oldest
// first, and the comments they came in: the ones a step or a session
// reads.
func (t *taskRun) passedAnswers() ([]string, []int64) {
	return t.posterInfo[:t.screened], t.answerComments[:t.screened]
}

// decideTrack runs the track step before the first session of a card its
// filer filed with no track: the task's end, or the switch of a card the
// step puts on the plan track. A step that fails is recorded, and the card
// runs direct.
func (t *taskRun) decideTrack() (final, why string, toPlan *plans.PlanSwitch) {
	var res gateresults.TrackResult
	began := workflow.Now(t.ctx)
	args := []any{t.taskID}
	if info, _ := t.passedAnswers(); len(info) > 0 {
		args = append(args, info)
	}
	v, decided, err := t.gateActivity(true, reviewOptions(), &res, stepnames.ActivityDecideTrack, args...)
	if decided {
		return v.final, v.reason, nil
	}
	if err != nil {
		detail := map[string]any{"track": policy.TrackDirect, "reason": "the track step failed: " + activityio.ErrMessage(err), "started": textutil.RFC3339(began)}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, gateresults.StepTrack, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record "+gateresults.StepTrack, "task", t.taskID, "error", err)
		}
		return "", "", nil
	}
	return "", "", res.ToPlan
}

// size is the sizing step a run from before versionTrackOnce replays.
func (t *taskRun) size() (final, why string, findings []string, toPlan *plans.PlanSwitch) {
	var res activityio.SizedRun
	began := workflow.Now(t.ctx)
	args := []any{t.taskID}
	if info, _ := t.passedAnswers(); len(info) > 0 {
		// a card with no answers schedules the input it always did
		args = append(args, info)
	}
	v, decided, err := t.gateActivity(true, reviewOptions(), &res, stepnames.ActivitySizeCard, args...)
	if decided {
		return v.final, v.reason, v.findings, nil
	}
	if err != nil {
		detail := map[string]any{"reason": "the sizing step failed: " + activityio.ErrMessage(err), "started": textutil.RFC3339(began)}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, gateresults.StepSizing, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record "+gateresults.StepSizing, "task", t.taskID, "error", err)
		}
		return "", "", nil, nil
	}
	t.sizeAgentTime(res.Size)
	return "", "", nil, res.ToPlan
}

// askThin runs the thin-issue check before the first session: a thin
// issue's author is asked what a reproduction needs, and the card waits
// for the answer, which the next session reads as poster information. A
// check that fails is recorded, and the card runs as filed.
func (t *taskRun) askThin() (final, why string, changes []string) {
	var ask string
	v, decided, err := t.gateActivity(true, reviewOptions(), &ask, stepnames.ActivityThinIssue, t.taskID)
	switch {
	case decided:
		return v.final, v.reason, v.findings
	case err != nil:
		detail := map[string]any{"thin": false, "reason": "the thin-issue check failed: " + activityio.ErrMessage(err)}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, gateresults.StepThinIssue, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record "+gateresults.StepThinIssue, "task", t.taskID, "error", err)
		}
		return "", "", nil
	case ask == "":
		return "", "", nil
	}
	return t.awaitPoster(ask)
}

// waitsForDependencies: the run has a card of a process with the
// dependencies block that no session has touched yet.
func (t *taskRun) waitsForDependencies(st activityio.RunState, u kernel.TaskUsage) bool {
	return t.cfg.Task.Dependencies != nil && !st.Skip && !t.isReport() && !st.Roll &&
		u.Attempts == 0 && st.PR.Number == 0 && !st.Screening && !st.Merged && st.Status != "closing"
}

// awaitDependencies holds the card until its dependencies are done, at no
// cost: it asks, waits for dep_ended or depRecheck, and asks again. A
// dependency that ended closed goes to a human (healed: asked
// again as the healed question): an answer starts the card with the reason
// as a finding, and the timeline keeps it (dependencies_started), so a
// later run starts the card without asking again; a close ends it closed,
// also one found closed by Reconcile. One that failed with no replacement
// is a trip of its own (versionCases): a retry or a replan of it, rung 0's
// or a human's, puts the card back in the wait on what replaced it, a
// close waits for the issue's close, and any other answer starts the card
// as a closed one's does. An answer that sets or removes a dependency puts
// the card back in the wait on its edges as that answer left them
// (versionDepAnswerWaits). A human's hold keeps the card in the wait, with
// no question, until it ends (versionCardHold).
func (t *taskRun) awaitDependencies(st activityio.RunState) (final, why string, findings []string) {
	switch {
	case st.IssueClosed:
		_, why, _ := t.issueClosed()
		return "closed", why, nil
	case st.DepStarted != "":
		return "", "", []string{st.DepStarted}
	}
	healed := st.Status == "waiting-human"
	for {
		var d plans.DepState
		if err := workflow.ExecuteActivity(t.short, plans.ActivityDependencies, t.taskID).Get(t.ctx, &d); err != nil {
			return "failed", "dependencies: " + activityio.ErrMessage(err), nil
		}
		failed := d.Ended == nil && d.Failed != nil
		if d.Ended != nil || failed {
			var stop cases.Stop
			if failed {
				stop = DepFailedReason(*d.Failed)
			} else {
				stop = DepEndedReason(*d.Ended)
			}
			var final, why string
			var answer []string
			if healed {
				final, why, answer = t.awaitHumanAgain(cases.EscalationQuestion(stop.Reason), nil)
			} else {
				final, why, answer = t.awaitHuman(stop, nil)
			}
			if final != "" {
				return closedBeforeStart(final, why)
			}
			switch res := t.takeResolution(); {
			case res != nil && res.Action == cases.ActClose:
				return closedBeforeStart(t.awaitClose())
			case failed && res != nil && (res.Action == cases.ActRetry || res.Action == cases.ActReplan):
				healed = false
				continue
			case res != nil && (res.Action == cases.ActSetDependency || res.Action == cases.ActRemoveDependency) &&
				workflow.GetVersion(t.ctx, "dependency-answer-waits", workflow.DefaultVersion, versionDepAnswerWaits) >= versionDepAnswerWaits:
				healed = false
				continue
			}
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, plans.StepDepsStarted, map[string]any{"reason": stop.Reason}).Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("record dependencies_started", "task", t.taskID, "error", err)
			}
			return "", "", append([]string{stop.Reason}, answer...)
		}
		held := d.Hold != "" && workflow.GetVersion(t.ctx, "card-hold", workflow.DefaultVersion, versionCardHold) >= versionCardHold
		if len(d.Waiting) == 0 && !held {
			return "", "", nil
		}
		// back in the wait, a later question is the dependency's own
		healed = false
		timerCtx, cancel := workflow.WithCancel(t.ctx)
		sel := workflow.NewSelector(t.ctx)
		for _, n := range []string{plans.SignalDepEnded, stepnames.SignalIssueClosed} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		sel.AddFuture(workflow.NewTimer(timerCtx, depRecheck), func(workflow.Future) {})
		sel.Select(t.ctx)
		cancel()
		for workflow.GetSignalChannel(t.ctx, plans.SignalDepEnded).ReceiveAsync(nil) {
		}
		if final, why, ok := t.decided(); ok {
			return closedBeforeStart(final, why)
		}
	}
}

// depRecheck is how often a waiting card asks again without a dep_ended.
const depRecheck = 10 * time.Minute

// DepFailedReason is the card's question when dependency d failed and no
// retry replaced it.
func DepFailedReason(d plans.Dependency) cases.Stop {
	return cases.Stop{Reason: fmt.Sprintf(plans.DepFailed+"%s, card %s, ended %s with no replacement. Retry it, close this card, or answer to start it anyway.", plans.DepName(d), d.TaskID, d.Status),
		Kind: casekinds.CaseDependencyFailed}
}

// DepEndedReason is the card's question when dependency d ended closed,
// with the revision of the replan that stopped it when that revision
// carries its work on in no card.
func DepEndedReason(d plans.Dependency) cases.Stop {
	ended := fmt.Sprintf("dependency %s ended %s", plans.DepName(d), d.Status)
	if d.Replan != nil {
		ended += fmt.Sprintf(", stopped for the replan of plan #%d, whose revision %d carries its work on in no card", d.Replan.Plan, d.Replan.Revision)
	}
	return cases.Stop{Reason: ended + ": close this card, or answer to start it anyway", Kind: casekinds.CaseDependencyClosed}
}

// closedBeforeStart: a card's issue closed before it started ends the card
// closed; any other end stays as it is.
func closedBeforeStart(final, why string) (string, string, []string) {
	if final == "failed" && strings.HasPrefix(why, alerts.ReasonIssueClosed) {
		return "closed", why, nil
	}
	return final, why, nil
}
