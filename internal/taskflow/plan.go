package taskflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// planLoop is the program of a task of session mode plan: planner sessions
// until one answers a valid plan, which RequestPlan files when it asks no
// question (a refusal sends the planner back) and which otherwise waits for
// its answers; the last answer files it when every answer keeps it as
// filed (ConfirmedByAnswers), and any other answer or a writer's comment
// sends the planner back to the plan's draft, a closed issue ends the task
// closed. Every
// session counts against the session cap, where the card waits for a
// human; a person's answer to a revision buys the session it asks for. A
// healed run, and a retried one whose request of its newest revision
// failed, requests that revision first.
func (t *taskRun) planLoop() (string, error) {
	// the plan loop reads no opening floor: its trips carry no model
	t.floorModel = nil
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityEnsureIssue, t.taskID).Get(t.ctx, nil); err != nil {
		return t.finish("failed", "ensure issue: "+activityio.ErrMessage(err))
	}
	var st activityio.RunState
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityReconcile, t.taskID).Get(t.ctx, &st); err != nil {
		return t.finish("failed", "reconcile: "+activityio.ErrMessage(err))
	}
	switch {
	case st.Skip:
		return st.Status, nil
	case st.IssueClosed:
		return t.finish("closed", alerts.ReasonIssueClosed+" before the plan filed its cards")
	}
	u := st.Usage
	var ref plans.PlanRef
	var findings []string
	// the planner reads the author's answers the screening passed: the
	// run's own, which a switch in the middle of a wait has not screened
	// yet, or in a fresh run the healed state's
	if (len(t.posterInfo) > 0 || len(st.PosterInfo) > 0) &&
		workflow.GetVersion(t.ctx, "planner-screens-answers", workflow.DefaultVersion, versionPlanAnswers) >= versionPlanAnswers {
		if len(t.posterInfo) == 0 {
			t.posterInfo, t.answerComments = st.PosterAnswers()
			t.standing = st.Standing
		}
		final, why, answer := t.screenAnswers()
		if final != "" {
			return t.finish(final, why)
		}
		findings = answer
	}
	healed := st.Status == "waiting-human"
	// a failed plan's retry whose request of its newest revision failed
	// requests it again, with no planner session
	retried := st.RetryRequest && workflow.GetVersion(t.ctx, "plan-retry-request", workflow.DefaultVersion, versionPlanRetry) >= versionPlanRetry
	if healed || retried {
		if err := t.awaitFilingStops(); err != nil {
			return t.finish("failed", "replan stops: "+activityio.ErrMessage(err))
		}
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, requestPlanOptions()), plans.ActivityRequestPlan, t.taskID, 0, t.cfg.PolicyVersion).Get(t.ctx, &ref); err != nil {
			return t.finish("failed", plans.FailedRequest+activityio.ErrMessage(err))
		}
		if final, why, next, stop := planRequested(&ref); stop {
			if final != "" {
				return t.finish(final, why)
			}
			// the re-request's findings join the screening's words, they
			// do not replace them
			findings = slices.Concat(findings, next)
		}
		t.escalation = ref.Comment
	}
	wait := ref.Revision != 0
	var ask cases.Stop // a question for a human: the cap card, or a stop's
	// carried are the findings of a session that could not start: the
	// next one starts with them and what the wait brings
	var carried []string
	reason := "no session answered a plan"
	refusals := 0 // refused sessions in a row
	// onCap is the wait on a cap the next ask holds
	var onCap *capWait
	// a healed run with no plan pending whose planner is out of time with
	// no retry due re-asks as healedReason, so no second alert posts; the
	// wait's branch below takes the time the answer bought
	if healed && !wait {
		if short, retry := t.plannerTime(u); short && !retry {
			ask = restartStop
		}
	}
	if healed && st.Cap != "" && workflow.Now(t.ctx).Before(st.CapUntil) {
		d := st.CapDecision
		ask, onCap = capWaitStop(d, st.Cap), &capWait{until: st.CapUntil, model: t.cfg.Models.Stronger, decision: d, restored: true}
	}
	// the comment the running or next session answers: writers' comments
	// newer than it ask for changes
	floor := t.escalation
	stopsAwaited := false
	// named are the findings the last ask named; waited: the pass before
	// was a wait, whose answer the next pass weighs; asked: an ask opened
	// that wait, a cap's or a stop's; by: the person who ended it
	var named []string
	waited, asked, by := false, false, ""
	// roomAsk: the wait's ask is a stop only room ends (waitsOnRoom)
	roomAsk := false
	for {
		// the draw is the row's, read before every cap check, an
		// extend made while a session ran included
		t.readRaise(&u)
		if waited && !asked && by != "" && t.planAsksAgain(u) &&
			workflow.GetVersion(t.ctx, "plan-answer-grant", workflow.DefaultVersion, versionPlanAnswerGrant) >= versionPlanAnswerGrant {
			before := u
			t.capGrant(&u)
			t.recordGrant(by, policy.Draw{Sessions: u.ExtraAttempts - before.ExtraAttempts, AgentTime: u.ExtraTime - before.ExtraTime}, u)
		}
		if waited && t.planAsksAgain(u) {
			// the answer bought nothing: its words wait for the session
			// a draw starts, and the ask again names what the planner left
			carried, findings = findings, named
		}
		waited = false
		if !wait && ask.Reason == "" && u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() {
			ask = t.sessionCapCard(t.capHead(), reason, findings)
			if healed {
				ask = restartStop
			}
		}
		if ask.Reason != "" {
			if err := t.ask(ask, cases.EscalationQuestion(ask.Reason), nil); err != nil {
				return t.finish("failed", escalateFailed+activityio.ErrMessage(err))
			}
			roomAsk = t.waitsOnRoom(ask.Kind)
			ask, wait, asked = cases.Stop{}, true, true
		}
		healed = false
		if wait {
			named, revision := findings, ref.Revision
			var final, why string
			var next []string
			answered := false
			by = ""
			// rung 0 took the stop: no one was asked
			if t.resolution == nil {
				final, why, next, answered, by = t.awaitPlan(&ref, floor, onCap, roomAsk)
				if t.resolution == nil {
					t.leavePlanWait(final, why, answered, onCap)
				}
			}
			if final != "" {
				return t.finish(final, why)
			}
			findings, wait, carried = append(carried, next...), false, nil
			if len(findings) == 0 {
				// an answer with no words keeps what the planner left
				findings = named
			}
			// the wait is over: a late resolution of its case, as its
			// webhook copy came first, ends no later wait
			res := t.takeResolution()
			t.caseID = 0
			switch {
			case res == nil:
			case res.Action == cases.ActSuccessor:
				return t.finish(t.closeIntoSuccessor(strings.Join(findings, "\n")))
			case res.Action == cases.ActClose:
				// the close of the plan's issue ends the run
				wait = true
			}
			// an answer that confirmed the revision files its cards with
			// no planner session; one with a writer's change request or
			// words a planner must weave in starts the session below. A
			// run from before the change keeps the session routing its
			// history was written under
			words, refused := len(next) > 0, false
			if answered && ref.Revision != 0 && len(findings) == 0 {
				if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, requestPlanOptions()), plans.ActivityRequestPlan, t.taskID, ref.Revision, t.cfg.PolicyVersion).Get(t.ctx, &ref); err != nil {
					return t.finish("failed", plans.FailedRequest+activityio.ErrMessage(err))
				}
				if final, why, next, stop := planRequested(&ref); stop {
					if final != "" {
						return t.finish(final, why)
					}
					findings, refused = append(findings, next...), len(next) > 0
				} else {
					wait, asked = true, false
				}
			}
			if !wait {
				reason = cmp.Or(planWaitEnded(revision, answered, refused, words), reason)
			}
			// the draw is the row's: an extend raised it and the loop's top
			// reads the caps again, so a plain answer to an ask asks again
			waited = !wait
			onCap, roomAsk = nil, false
			continue
		}
		// remaining is the time the run's sessions share; under
		// versionPlanSessionTime each session has its own, and the run
		// passes none
		remaining, window := time.Duration(0), policy.PlanRunSessions*(t.cfg.Task.PlanSessionTime+policy.PlanSessionStart)
		if t.planSessionTime < versionPlanSessionTime {
			remaining = t.cfg.WallClockCap + u.TimeAdded() - u.AgentTime
			switch short, retry := t.plannerTime(u); {
			case short && retry:
				u.RetryTime = t.cfg.WallClockCap/2 - remaining
				t.recordUsage(u)
				remaining = t.cfg.WallClockCap + u.TimeAdded() - u.AgentTime
			case short:
				ask = t.plannerTimeCard(u)
				continue
			}
			if remaining <= 0 {
				return t.finish("failed", "wall-clock cap reached")
			}
			window = remaining
		}
		if t.surge >= versionSurgeResume {
			if final, why := t.awaitSlot(); final != "" {
				return t.finish(final, why)
			}
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return t.finish("failed", "set running: "+activityio.ErrMessage(err))
		}
		floor = t.escalation
		if !stopsAwaited {
			if err := t.awaitReplanStops(); err != nil {
				return t.finish("failed", "replan stops: "+activityio.ErrMessage(err))
			}
			stopsAwaited = true
		}
		began := workflow.Now(t.ctx)
		var res plans.PlanResult
		t.dropRetryPresses()
		args := []any{t.taskID, t.cfg.Models.Stronger, t.cfg.PolicyVersion, findings}
		var room, added time.Duration
		if t.roomWindow >= versionRoomWindow {
			room, added = t.roomExtra(u), u.TimeAdded()
			window += room
		}
		// a run from before the running clock with no answers schedules the
		// inputs it always did
		switch info, comments := t.passedAnswers(); {
		case t.runningClock >= versionRunningClock:
			args = append(args, room, added, info, comments, remaining)
			window += sessionWaitBound
			if t.roomStep >= versionRoomStep {
				args = append(args, true)
			}
		case len(info) > 0:
			args = append(args, room, added, info, comments)
		case t.roomWindow >= versionRoomWindow:
			args = append(args, room, added)
		}
		v, decided, err := t.runSession(t.sessionOptions(window), &res, plans.ActivityRunPlan, args...)
		if err == nil && !decided && res.Refused.Status != 0 {
			ask = t.providerRefused(&refusals, res.Refused, t.cfg.Models.Stronger)
			if final, why, ok := t.decided(); ok {
				final, why, _ = closedBeforeStart(final, why)
				return t.finish(final, why)
			}
			continue
		}
		if err == nil && !decided && res.NotStarted != "" {
			// no planner ran: no attempt, no agent time, the same findings
			if ask = t.notStarted(res.NotStarted); ask.Reason != "" {
				reason, carried = "no node started the planner session's pod", findings
			}
			if final, why, ok := t.decided(); ok {
				final, why, _ = closedBeforeStart(final, why)
				return t.finish(final, why)
			}
			continue
		}
		if err == nil && !decided && res.NoAnswer != "" {
			// no model answer: no attempt, no agent time, the same
			// findings, as the session loop counts one
			if ask = t.noAnswer(res.NoAnswer); ask.Reason != "" {
				reason, carried = "no model call of the planner's step was answered", findings
			}
			if final, why, ok := t.decided(); ok {
				final, why, _ = closedBeforeStart(final, why)
				return t.finish(final, why)
			}
			continue
		}
		t.pendingPods = 0
		capped := err == nil && !decided && res.Capped != nil
		// a session a cap refused at its first call is no attempt
		if !res.StartFailed && !(capped && !res.Capped.Allowed) {
			t.providerAnswered(&refusals, err)
			u.AgentTime += t.sessionCharge(began, 0)
			u.Attempts++
		}
		t.recordUsage(u)
		switch {
		case decided && v.final != "":
			final, why, _ := closedBeforeStart(v.final, v.reason)
			return t.finish(final, why)
		case decided:
			reason, findings, ask = "the gate supervisor stopped the planner session", nil, v.escalate
			t.askFacts = v.escalate.Asked
			continue
		case activityio.IsTerminal(err):
			return t.finish("failed", "planner session: "+activityio.ErrMessage(err))
		case err != nil:
			reason = "planner session failed: " + activityio.ErrMessage(err)
			final, why, comments := t.planCommentsWhole(floor)
			if final != "" {
				return t.finish(final, why)
			}
			findings = append([]string{"the last planner session failed: " + activityio.ErrMessage(err)}, comments...)
			continue
		case res.StartFailed:
			reason, ask, carried = "the planner session could not start", cases.Stop{Reason: res.Escalate, Kind: res.EscalateKind}, findings
			continue
		case capped:
			// the next session starts with the same findings, at once when
			// capAsk asks nothing, else once a human answers or the cap's
			// wait ends on its own
			reason = "the gateway refused the planner session at a cap"
			if ask, onCap = t.capAsk(*res.Capped, t.cfg.Models.Stronger); ask.Reason != "" {
				carried = findings
			}
			continue
		case res.Escalate != "":
			reason, findings, ask = "the planner asked a human", nil, cases.Stop{Reason: res.Escalate, Kind: res.EscalateKind}
			continue
		case len(res.Findings) > 0:
			final, why, comments := t.planCommentsWhole(floor)
			if final != "" {
				return t.finish(final, why)
			}
			reason, findings = "the planner filed no plan", append(res.Findings, comments...)
			continue
		}
		if err := t.awaitFilingStops(); err != nil {
			return t.finish("failed", "replan stops: "+activityio.ErrMessage(err))
		}
		// a writer's comment made while the session ran, or while the
		// filing waited, asks for changes before the revision may file
		if final, why, comments := t.planCommentsWhole(floor); final != "" {
			return t.finish(final, why)
		} else if len(comments) > 0 {
			reason, findings = "a writer asked for changes while the planner ran", comments
			continue
		}
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, requestPlanOptions()), plans.ActivityRequestPlan, t.taskID, res.Revision, t.cfg.PolicyVersion).Get(t.ctx, &ref); err != nil {
			return t.finish("failed", plans.FailedRequest+activityio.ErrMessage(err))
		}
		if final, why, next, stop := planRequested(&ref); stop {
			if final != "" {
				return t.finish(final, why)
			}
			reason, findings = "the plan's revision filed no cards", next
			continue
		}
		t.escalation, findings, wait, asked = ref.Comment, nil, true, false
		t.approvalRequested = workflow.Now(t.ctx)
		reason = fmt.Sprintf("plan revision %d waits for its answers", ref.Revision)
	}
}

// planWaitEnded is how the wait on plan revision ended when a planner
// session follows it, with what that session does, "" when nothing named
// ended it: the answers took the revision whole and changed it, the filing
// of the answered revision was refused, or words for the planner came.
func planWaitEnded(revision int, answered, refused, words bool) string {
	switch {
	case revision == 0:
		return ""
	case refused:
		return fmt.Sprintf("plan revision %d is answered and its filing was refused: one more planner session files it again with the refusals", revision)
	case words:
		return fmt.Sprintf("words for the planner came on plan revision %d: one more planner session revises it with them", revision)
	case answered:
		return fmt.Sprintf("plan revision %d is answered and its answers change it: one more planner session revises it with them", revision)
	}
	return ""
}

// replans tells a run whose waits take a person's replan:
// a direct agent card's coding run, not a roll's, a factory pull request
// card's or a plan child's, once its screening passed.
func (t *taskRun) replans() bool {
	unbound := slices.Contains(plans.UnboundSources, t.source)
	if t.factoryPRUnbound < versionFactoryPRUnbound {
		unbound = unbound && t.source != kernel.SourceFollow
	}
	return t.cfg.Task.Session == policy.SessionCode && t.cfg.Task.Track == policy.TrackDirect &&
		t.source != kernel.SourcePlan && !unbound && !t.screening
}

// switchToPlan sends a direct card's work to the planner:
// BecomePlan turns it plan-track, without the pull
// request it had, and the program runs again, which TaskConfig now gives
// session mode plan. The writers' comments the direct run left unread are
// recorded as ignored, so the plan loop does not take them as written
// while the planner ran, and the gates beside the checks stop, their
// questions withdrawn. A refusal is recorded on the
// timeline, kept in t.planRefused, and the direct lifecycle goes on
// (switched false), its gates still running. The end of a switched run is
// kept in t.switched for a wait's caller.
func (t *taskRun) switchToPlan(sw plans.PlanSwitch) (final string, switched bool, err error) {
	var res plans.PlanSwitchResult
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityBecomePlan, t.taskID, sw).Get(t.ctx, &res); err != nil {
		final, err := t.finish("failed", "become plan: "+activityio.ErrMessage(err))
		t.switched = &programEnd{final, err}
		return final, true, err
	}
	if !res.Switched {
		t.planRefused = res.Refused
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "to_plan_refused", map[string]any{"reason": res.Refused}).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record to_plan_refused", "task", t.taskID, "error", err)
		}
		return "", false, nil
	}
	t.pr = gateresults.PullRequest{}
	t.leaveWait(activityio.ToPlanner)
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalHumanComment).ReceiveAsync(&sig) {
		detail := map[string]any{"signal": stepnames.SignalHumanComment, "author": sig.Author, "comment": sig.Comment, "ignored": "written before the card went to the planner"}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
		}
	}
	t.cancelBeside(activityio.ToPlanner)
	final, err = t.program()
	t.switched = &programEnd{final, err}
	return final, true, err
}

// takeToPlan takes a pending to_plan, a person's replan of the card: the
// switch it asks for and the replan step it records.
func (t *taskRun) takeToPlan() (sw plans.PlanSwitch, step plans.ReplanStep, ok bool) {
	var sig activityio.TaskSignal
	if !workflow.GetSignalChannel(t.ctx, stepnames.SignalToPlan).ReceiveAsync(&sig) {
		return plans.PlanSwitch{}, plans.ReplanStep{}, false
	}
	return plans.PlanSwitch{Reason: sig.Body, Work: "Asked by " + sig.Author + "."},
		plans.ReplanStep{Origin: kernel.ReplanPerson, By: sig.Author, Comment: sig.Body, Card: t.taskID}, true
}

// replanToPlan is switchToPlan of a replan: the replan step, when there is
// one, goes on the card's own timeline first, for the
// planner's record.
func (t *taskRun) replanToPlan(step plans.ReplanStep, sw plans.PlanSwitch) (final string, switched bool, err error) {
	if step.Origin != "" {
		detail := map[string]any{"origin": step.Origin, "card": step.Card}
		if step.By != "" {
			detail["by"] = step.By
		}
		if step.Comment != "" {
			detail["comment"] = step.Comment
		}
		if step.Work != "" {
			detail["work"] = step.Work
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, plans.StepReplan, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record replan", "task", t.taskID, "error", err)
		}
	}
	return t.switchToPlan(sw)
}

// switchFromWait sends a card from a wait to the planner: a card in review
// has its approval superseded, the card runs, a status BecomePlan accepts,
// and switches. A switched card's final ends the wait (done); a refused
// switch moves the card back to back and the wait goes on. The plan
// program's error comes back through the caller's finish.
func (t *taskRun) switchFromWait(sw plans.PlanSwitch, step plans.ReplanStep, back string) (final, why string, done bool) {
	if t.surge >= versionSurgeResume {
		if final, why := t.awaitSlot(); final != "" {
			return final, why, true
		}
	}
	if back == "in-review" {
		reason := "superseded: " + cmp.Or(step.By, "a person") + " asked to send the card back to the planner"
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySupersedeApproval, t.taskID, reason).Get(t.ctx, nil); err != nil {
			return "failed", "supersede the approval: " + activityio.ErrMessage(err), true
		}
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
		return "failed", "set running: " + activityio.ErrMessage(err), true
	}
	if final, switched, _ := t.replanToPlan(step, sw); switched {
		return cmp.Or(final, "failed"), "the card went to the planner", true
	}
	if back != "running" {
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, back).Get(t.ctx, nil); err != nil {
			return "failed", "set " + back + ": " + activityio.ErrMessage(err), true
		}
	}
	return "", "", false
}

// replanCut sends a card whose session stopped for a replan
// (OutcomeReplan) to the planner: a direct card, cut by the check-in or
// stopped by a person, turns plan-track and the plan loop runs on, a
// person's replan that came with a cut joining it; a
// plan's child, or a plan card's successor (versionSuccessorReplansItsPlan),
// goes back to its plan and ends closed. done with the run's end, else
// refused says why not, for a person.
func (t *taskRun) replanCut(res activityio.SessionResult) (final, refused string, done bool, err error) {
	if t.source == kernel.SourcePlan || t.planCard &&
		workflow.GetVersion(t.ctx, "successor-replans-its-plan", workflow.DefaultVersion, versionSuccessorReplansItsPlan) >= versionSuccessorReplansItsPlan {
		var rc plans.ReplanChildResult
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityReplanChild, t.taskID, res.Replan).Get(t.ctx, &rc); err != nil {
			final, err := t.finish("failed", "replan child: "+activityio.ErrMessage(err))
			return final, "", true, err
		}
		if rc.Refused != "" {
			return "", rc.Refused, false, nil
		}
		final, err := t.finish("closed", rc.Reason)
		return final, "", true, err
	}
	reason, work := sanitize.Inbound(res.Reason), sanitize.Inbound(res.Replan)
	sw, step := plans.PlanSwitch{Reason: "cut: " + reason, Work: work}, plans.ReplanStep{Origin: kernel.ReplanCut, Card: t.taskID, Work: work}
	if res.Trip == string(sessionfacts.TripReplan) {
		var ok bool
		if sw, step, ok = t.takeToPlan(); !ok {
			sw, step = plans.PlanSwitch{Reason: reason, Work: work}, plans.ReplanStep{Origin: kernel.ReplanPerson, Comment: reason, Card: t.taskID}
		}
	} else if asked, person, ok := t.takeToPlan(); ok {
		// a person's replan sent while the check-in cut the card joins the cut
		sw, step.By, step.Comment = sw.And(asked), person.By, person.Comment
	}
	if final, switched, err := t.replanToPlan(step, sw); switched {
		return final, "", true, err
	}
	return "", t.planRefused, false, nil
}

// awaitReplanStops holds the run's first planner session
// until the cards a pending replan stops, and the started cards the
// newest revision drops, have ended, so the planner reads what they left.
// Past replanStopsWait it records the cards still open and lets the
// planner run. It keeps the person's name and note of the replan for
// planComments.
func (t *taskRun) awaitReplanStops() error {
	start := workflow.Now(t.ctx)
	for {
		var w plans.ReplanWait
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityReplanStopped, t.taskID).Get(t.ctx, &w); err != nil {
			return err
		}
		t.replanBy, t.replanNote = w.By, w.Comment
		if w.Stopped {
			return nil
		}
		if workflow.Now(t.ctx).Sub(start) >= replanStopsWait {
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "replan_stops_late", map[string]any{"open": w.Open}).Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("record replan_stops_late", "task", t.taskID, "error", err)
			}
			return nil
		}
		if err := workflow.Sleep(t.ctx, replanStopsPoll); err != nil {
			return err
		}
	}
}

// replanStopsWait bounds the wait of a replan's planner for the cards the
// replan stops; replanStopsPoll is how often it asks.
const (
	replanStopsWait = 10 * time.Minute
	replanStopsPoll = 15 * time.Second
)

// awaitFilingStops is awaitReplanStops before a revision files:
// the cards it drops stop meanwhile, and a card that
// starts from one's work copies its branch once its last push is in.
func (t *taskRun) awaitFilingStops() error {
	return t.awaitReplanStops()
}

// plannerTime tells, for a run from before versionPlanSessionTime, a
// plan card's agent time: short
// when less is left than a session needs, retry when its one automatic
// top-up to half the cap is still to come and half the cap is enough for a
// session.
func (t *taskRun) plannerTime(u kernel.TaskUsage) (short, retry bool) {
	least := min(cases.MinSession, t.cfg.WallClockCap)
	return t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime < least, u.RetryTime == 0 && t.cfg.WallClockCap/2 >= least
}

// planAsksAgain tells whether the plan loop's next pass asks again for
// want of a draw (versionCases): at the session cap, or out of agent time
// with no automatic session to come.
func (t *taskRun) planAsksAgain(u kernel.TaskUsage) bool {
	if u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() {
		return true
	}
	short, retry := t.plannerTime(u)
	return t.planSessionTime < versionPlanSessionTime && short && !retry
}

// PlannerOutOfTime is the head of the question of a plan card whose planner is out
// of time with no automatic session to come.
const PlannerOutOfTime = "the planner used its agent time"

// plannerTimeCard is that question: the automatic session used, or the cap
// too short for one, and the answers the stop holds: more room, which
// buys the next session (versionCases), a note and a close.
func (t *taskRun) plannerTimeCard(u kernel.TaskUsage) cases.Stop {
	what := " and its automatic second session without filing a plan"
	if u.RetryTime == 0 {
		what = fmt.Sprintf(" without filing a plan, and its %g-minute cap is too short for an automatic second session", t.cfg.WallClockCap.Minutes())
	}
	return cases.Stop{Reason: PlannerOutOfTime + what + ": more room starts one more planner session, with the answer among its findings, a note alone starts none, and a close ends the card",
		Kind: casekinds.CaseAgentTimeCap}
}

// planRequested reads what RequestPlan made of revision ref: filed cards
// end the plan card done (final); a refusal or a revision answered whole
// clears ref and goes back to the planner with findings; either way stop.
// A revision with open questions waits.
func planRequested(ref *plans.PlanRef) (final, why string, findings []string, stop bool) {
	switch {
	case len(ref.Filed) > 0 && ref.Confirmed:
		return "done", fmt.Sprintf("plan revision %d filed %d cards, as its answers confirmed it", ref.Revision, len(ref.Filed)), nil, true
	case len(ref.Filed) > 0:
		return "done", fmt.Sprintf("plan revision %d filed %d cards", ref.Revision, len(ref.Filed)), nil, true
	case len(ref.Refused) > 0 || ref.Answered:
		findings = ref.Refused
		*ref = plans.PlanRef{}
		return "", "", findings, true
	}
	return "", "", nil, false
}

// planComments takes the writers' comments signalled so far: each newer
// than floor, the comment the session answered, asks for changes, except
// the note of the replan that reopened the plan, posted as its person's.
// heard are the comments that ask, by the newest person among their
// writers, "" for none.
func (t *taskRun) planComments(floor int64) (out []string, heard []int64, by string) {
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalHumanComment).ReceiveAsync(&sig) {
		detail := map[string]any{"signal": stepnames.SignalHumanComment, "author": sig.Author, "comment": sig.Comment}
		switch {
		case sig.Comment <= floor:
			detail["ignored"] = "older than the plan or question the planner answered"
		case t.replanBy != "" && sig.Author == t.replanBy && strings.TrimSpace(sig.Body) == strings.TrimSpace(t.replanNote):
			detail["ignored"] = "the replan's own note"
		case slices.Contains(t.planTaken, sig.Comment):
			detail["ignored"] = "the comment of an answer the plan took"
		default:
			out = append(out, "writer "+sig.Author+" asked for changes to the plan: "+sig.Body)
			heard = append(heard, sig.Comment)
			t.planTaken = append(t.planTaken, sig.Comment)
			if gateresults.IsPerson(sig.Author) {
				by = sig.Author
			}
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
		}
	}
	return out, heard, by
}

// planCommentsWhole is planComments with the rest of the burst a comment
// opens: a writer's change request in parts reaches the
// next planner session whole. final is the task's end meanwhile.
func (t *taskRun) planCommentsWhole(floor int64) (final, why string, out []string) {
	out, heard, _ := t.planComments(floor)
	if len(heard) == 0 {
		return "", "", out
	}
	t.awaitBurst([]string{stepnames.SignalIssueClosed, stepnames.SignalHumanComment}, func() ([]int64, bool) {
		var ended bool
		if final, why, ended = t.planEnded(); ended {
			return nil, true
		}
		more, heard, _ := t.planComments(floor)
		out = append(out, more...)
		return heard, false
	}, heard)
	return final, why, out
}

// planEnded takes a close of the issue signalled so far: the task's end
// before the plan filed its cards.
func (t *taskRun) planEnded() (final, why string, ok bool) {
	var sig activityio.TaskSignal
	if workflow.GetSignalChannel(t.ctx, stepnames.SignalIssueClosed).ReceiveAsync(&sig) {
		t.counted(stepnames.SignalIssueClosed, sig)
		return "closed", alerts.ReasonIssueClosed + " before the plan filed its cards", true
	}
	return "", "", false
}

// awaitPlan waits, at no cost, for the writers on revision ref (none
// yet: only a writer's comment or an end): the task's end, or the
// findings the next planner session starts with. A writer's comment and
// the rest of its burst, or the answer that leaves no
// question of the revision open, goes back to the
// planner, as does the end of onCap, a wait on a cap, on its own.
// The resolution of the case the plan waits on ends the
// wait at once (versionCases), taken as t.resolution, its note a finding.
// by is the newest person among the writers of the answers to revision ref
// and of the comments that asked, "" for none. On a room ask a writer's
// comment gives no room: it ends nothing, and leads the findings the wait
// ends with, for the session the room starts.
func (t *taskRun) awaitPlan(ref *plans.PlanRef, floor int64, onCap *capWait, roomAsk bool) (final, why string, findings []string, answered bool, by string) {
	onCap.start(t)
	defer onCap.stop()
	wake := []string{stepnames.SignalIssueClosed, stepnames.SignalHumanComment}
	wake = append(wake, plans.SignalPlanAnswered)
	wake = append(wake, stepnames.SignalCaseResolved)
	answered = false
	resolved := false
	var kept []string
	pass := func() (heard []int64, stop bool) {
		if final, why, stop = t.planEnded(); stop {
			return nil, true
		}
		notes, ok := t.planResolution()
		findings, resolved = append(findings, notes...), resolved || ok
		ok, answerer, err := t.planAnswered(ref)
		if err != nil {
			final, why = "failed", "count the plan's open questions: "+activityio.ErrMessage(err)
			return nil, true
		}
		answered = answered || ok
		out, heard, writer := t.planComments(floor)
		if roomAsk {
			kept, by = append(kept, out...), cmp.Or(answerer, by)
			return nil, false
		}
		findings, by = append(findings, out...), cmp.Or(writer, answerer, by)
		return heard, false
	}
	for {
		sel := workflow.NewSelector(t.ctx)
		for _, n := range wake {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		onCap.add(sel)
		sel.Select(t.ctx)
		heard, stop := pass()
		if stop || !resolved && len(heard) > 0 && t.awaitBurst(wake, pass, heard) {
			if final != "" {
				return final, why, nil, false, ""
			}
			return "", "", append(kept, findings...), answered, by
		}
		if answered || len(findings) > 0 || resolved || onCap.over() {
			return "", "", append(kept, findings...), answered, by
		}
	}
}

// planAnswered takes the answers signalled so far: whether one
// answered a question of revision ref and none of its questions is open
// any more, and by the newest person among those who answered it, "" for
// none. An answer to another revision is recorded and ignored.
func (t *taskRun) planAnswered(ref *plans.PlanRef) (ok bool, by string, err error) {
	current := false
	var sig activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, plans.SignalPlanAnswered).ReceiveAsync(&sig) {
		detail := map[string]any{"signal": plans.SignalPlanAnswered, "author": sig.Author, "revision": sig.Revision, "index": sig.Index}
		switch {
		case sig.Revision != ref.Revision:
			detail["ignored"] = fmt.Sprintf("the plan changed to revision %d", ref.Revision)
		case !t.approvalRequested.IsZero():
			// the writers' wait ends: its step carries the wait's start
			detail["started"] = textutil.RFC3339(t.approvalRequested)
			t.approvalRequested = time.Time{}
		}
		current = current || sig.Revision == ref.Revision
		if sig.Revision == ref.Revision && gateresults.IsPerson(sig.Author) {
			by = sig.Author
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
		}
	}
	if !current {
		return false, "", nil
	}
	var open int
	err = workflow.ExecuteActivity(t.short, plans.ActivityOpenPlanQuestions, t.taskID, ref.Revision).Get(t.ctx, &open)
	return err == nil && open == 0, by, err
}

// planResolution takes the resolutions of the case the plan waits on
// signalled so far (versionCases), as awaitAnswer takes the card's, and
// of the case that asks its question again, which becomes the plan's
// (versionAskedAgainCase): another case's is dropped, as one rung 0
// resolved in place. A
// resolution's note is a finding unless the webhook's copy of its comment
// came first; ok: one came.
func (t *taskRun) planResolution() (notes []string, ok bool) {
	var done activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalCaseResolved).ReceiveAsync(&done) {
		if c := done.Case; c != nil && t.caseID != 0 && (c.CaseID == t.caseID || t.askedAgainCase(c)) {
			t.caseID = c.CaseID
			res := c.Res
			t.resolution, ok = &res, true
			if note := strings.TrimSpace(res.Note); note != "" && (c.Comment == 0 || !slices.Contains(t.planTaken, c.Comment)) {
				notes = append(notes, "writer "+c.By+" asked for changes to the plan: "+note)
			}
			if c.Comment != 0 {
				t.planTaken = append(t.planTaken, c.Comment)
			}
		}
		done = activityio.TaskSignal{}
	}
	return notes, ok
}

// leavePlanWait ends the case of the plan wait that ended with no answer of
// it (versionPlanCaseHeld), for what moved the plan on: the run's end (final
// with why), the plan's questions answered, the cap's own end, or a writer's
// comment.
func (t *taskRun) leavePlanWait(final, why string, answered bool, onCap *capWait) {
	if t.caseID == 0 || workflow.GetVersion(t.ctx, "plan-case-held", workflow.DefaultVersion, versionPlanCaseHeld) < versionPlanCaseHeld {
		return
	}
	reason := "a writer's comment moved the plan on"
	var said kernel.Moments
	switch {
	case final != "":
		reason = "the run ended: " + why
	case answered:
		reason = "the plan's questions were answered"
	case onCap.over():
		reason, said = onCap.name(), onCap.said()
	}
	t.endCase(reason, said)
}
