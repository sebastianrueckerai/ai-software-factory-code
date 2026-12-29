package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// maxReport bounds a report kept on its task and posted on the issue.
const maxReport = 64 << 10

// openReport opens parent's report task of source and class at sha, once
// per parent and source, and starts its workflow unless it has finished.
// A report task the factory closed because its card was gone did not
// finish, and it runs again for the card that asks now. One a human
// closed stands as the report's answer.
// Like every agent card it is on a track, the direct one, though it runs
// its own class. Its brief is its source's, its text the parent's, which
// its session reads.
func openReport(ctx context.Context, store Store, workflows Workflows, budget policy.Budget, parent kernel.Task, source, class, sha string) (kernel.Task, error) {
	b := cases.SourceBriefs[source](cases.BriefFacts{})
	t, err := store.OpenReportTask(ctx, kernel.Task{ID: kernel.NewTaskID(), Priority: parent.Priority, RequiredCapabilities: []string{class}, Track: policy.TrackDirect,
		RiskClass: "standard", BudgetEUR: budget.ClampBudget(0), Status: "queued", Objective: alerts.IssueObjective(b.Title, parent.Objective), Repository: parent.Repository,
		SHA: sha, Kind: "agent", Source: source, Author: parent.Author, AuthorWriter: parent.AuthorWriter, Parent: parent.ID, Why: b.Why, Summary: b.Summary})
	if err != nil {
		return kernel.Task{}, fmt.Errorf("open the %s task of %s: %w", source, parent.ID, err)
	}
	switch {
	case t.Status == "closed" && strings.HasPrefix(t.ClosingReason, ReasonCardGone):
		// the card's earlier end closed its report task (endOrphanReport);
		// the card lives again and needs the report: a new run, which an
		// earlier run's summary would end before its session
		if err := store.SetAgentSummary(ctx, t.ID, ""); err != nil {
			return kernel.Task{}, fmt.Errorf("open the %s task %s again: %w", source, t.ID, err)
		}
		if err := store.TransitionTask(ctx, t.ID, []string{"closed"}, "queued"); err != nil {
			return kernel.Task{}, fmt.Errorf("open the %s task %s again: %w", source, t.ID, err)
		}
		t.Status = "queued"
		if err := workflows.Reopen(ctx, t.ID, "", activityio.TaskSignal{}); err != nil {
			return kernel.Task{}, fmt.Errorf("start the %s task %s again: %w", source, t.ID, err)
		}
	case !kernel.Final(t.Status):
		if err := workflows.Start(ctx, t.ID); err != nil {
			return kernel.Task{}, fmt.Errorf("start the %s task %s: %w", source, t.ID, err)
		}
	}
	return t, nil
}

// RunReport runs a report task's session under the version the task
// pinned (pin; 0 is the version in force) and posts its last message on
// the parent's issue. answers are the human's answers to the card's stops,
// which its session gets as a work card's does. A retry after the session posts the kept report. A
// prover's run that leaves a filed test for the run at main (filingDue)
// ends Filed, and the workflow runs the filed tests once the session has
// ended (RunFiledProofs); while one is due no session runs. A prover's run
// that ends with none due while its plan owes proofs keeps no summary and
// ends Unproved (proverOwes), whose case runs it again or ends it. A prover's
// summary is factoryd's, never the model's words.
func (r *session) RunReport(ctx context.Context, taskID, model string, pin int64, answers []string, roomWaited bool) (activityio.ReportResult, error) {
	if roomWaited {
		ctx = context.WithValue(ctx, roomWaitedKey{}, true)
	}
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.ReportResult{}, err
	}
	if !kernel.IsReport(t) {
		return activityio.ReportResult{}, activityio.TerminalError("task %s is no report task", taskID)
	}
	parent, _, err := r.Task(ctx, t.Parent)
	if err != nil {
		return activityio.ReportResult{}, err
	}
	text := t.AgentSummary
	if text != "" {
		if err := r.dropLive(ctx, t.ID); err != nil {
			return activityio.ReportResult{}, err
		}
	}
	if text == "" {
		began := time.Now()
		guide, step, extra, session, ended := "", "screening", reportExtra{}, true, ""
		var asked *sessionfacts.Decision
		switch t.Source {
		case kernel.SourceProver:
			step = "prover"
			if session, ended, err = r.proverSessionDue(ctx, t); err != nil {
				return activityio.ReportResult{}, err
			}
			if session {
				if guide, err = r.proverBrief(ctx, parent); err != nil {
					return activityio.ReportResult{}, err
				}
			}
			extra = reportExtra{role: "prover", summary: func() string {
				if summary, err := r.proverSummary(ctx, t); err == nil {
					return summary
				}
				return "the prover's session ended, and factoryd could not read its filing"
			}}
		}
		if !session {
			if err := r.dropLive(ctx, t.ID); err != nil {
				return activityio.ReportResult{}, err
			}
		}
		if session {
			// the session reads the parent's text, which its card's brief heads
			reads := t
			reads.Objective = parent.Objective
			end, err := r.reportSession(ctx, reads, repo, model, AuthorStanding(parent), step, pin, guide, nil, answers, extra)
			if err != nil {
				return activityio.ReportResult{}, err
			}
			if text = end.report; text == "" {
				if end.pending != nil {
					return activityio.ReportResult{NotStarted: end.why}, nil
				}
				if end.capped != nil {
					return activityio.ReportResult{Capped: end.capped}, nil
				}
				if refused, err := r.providerRefusal(ctx, t.ID, began, end.why); err != nil || refused.Status != 0 {
					return activityio.ReportResult{Refused: refused}, err
				}
				if t.Source != kernel.SourceProver {
					return activityio.ReportResult{}, activityio.TerminalError("the report session ended without a report: %s", end.why)
				}
				ended = end.why
			} else if end.stopped {
				ended = end.report
			}
			asked = end.asked
		}
		// the prover's answer is its filing, which outlives a session that
		// ended without a last message; a screening's is the answer its
		// session filed, if it filed one
		switch t.Source {
		case kernel.SourceProver:
			owed, err := r.proverOwes(ctx, t, cmp.Or(ended, proverLastMessage))
			if err == nil && owed == nil && asked != nil {
				owed, err = r.proverAsks(ctx, t)
			}
			if owed != nil && asked != nil {
				// the prover's own escalate asks as a coding session's does
				owed.Why, owed.Asked, owed.Choices = asked.Reason, asked.Asked, asked.Choices
			}
			if err != nil || owed != nil {
				return activityio.ReportResult{Unproved: owed}, err
			}
			if text, err = r.proverSummary(ctx, t); err != nil {
				return activityio.ReportResult{}, err
			}
		case kernel.SourceScreening:
			if filed, _, err := r.Task(ctx, t.ID); err != nil {
				return activityio.ReportResult{}, err
			} else {
				text = cmp.Or(filed.AgentSummary, noFiledAnswer)
			}
		}
		text = textutil.Truncate(text, maxReport)
		if err := r.store.SetAgentSummary(ctx, t.ID, text); err != nil {
			return activityio.ReportResult{}, err
		}
	}
	if t.Source == kernel.SourceProver {
		due, err := r.filingDue(ctx, parent.ID)
		return activityio.ReportResult{Filed: due}, err
	}
	// the verdict and its reasons go to the card and the timeline only
	r.record(ctx, t.ID, "report", map[string]any{"parent": parent.ID})
	return activityio.ReportResult{}, nil
}

// reportEnd is how a report-mode session ended. report is the agent's
// last message, or why a stop ended it (stopped); with none, why says why the
// session ended without one, from what was measured: its last model step
// cut at its output limit, the supervisor's stop, its time running out,
// else the worker's own words. capped is the gateway's refusal of its
// model call at a cap. escalate is a stop for a human; start, a session
// that could not start, and pending, one whose pod never left Pending,
// leave no report. work is what the session's work measured. asked is
// the agent's own escalate that ended it, nil for none.
type reportEnd struct {
	report, why, escalate string
	stopped               bool
	asked                 *sessionfacts.Decision
	start                 *sessionfacts.StartFailure
	pending               *podPending
	capped                *plans.CapRefusal
	work                  sessionWork
}

// reportExtra is what a session gets beyond a report session's: a
// replan's planner the fork's branches its clone fetches and the record
// its brief carries, the prover its role on its timeline lines and its
// session_end summary in factoryd's words.
type reportExtra struct {
	branches  []string
	record    *sessionfacts.CarryState
	role      string        // the session's role on its timeline lines; "" for none
	room      time.Duration // the raise headroom the activity's window holds past the session's own time
	added     time.Duration // with room, the agent time added to the card's cap when the session was scheduled
	remaining time.Duration // the card's agent time when the activity was scheduled, which its sessions share; 0 for none passed
	summary   func() string // the session_end summary in factoryd's words; nil keeps the agent's
	// posterInfo are the author's answers the workflow's screening passed
	// and answerComments the comments they came in: the brief quotes the
	// answers and carries the comments' images
	posterInfo     []string
	answerComments []int64
}

// reportLatest is the end of a report session's own time in its
// activity's window: the activity's deadline less room, the raise
// headroom, and activityio.SessionGrace.
func reportLatest(activityDeadline time.Time, room time.Duration) time.Time {
	return activityDeadline.Add(-room - activityio.SessionGrace)
}

// reportSession runs one worker in report mode as step, with guide,
// findings, a human's answers and extra, in the task's own sandbox: the read token on
// the repository and the project's document repository, and on the bot's
// fork when extra has branches to fetch; no push token. A planner's
// session starts at the head of its plan's work (workBranch), any other at the
// task's base.
func (r *session) reportSession(ctx context.Context, t kernel.Task, repo kernel.Repo, model, standing, step string, pin int64, guide string, findings, answers []string, extra reportExtra) (end reportEnd, err error) {
	info := activity.GetInfo(ctx)
	s := sessionSpec{id: kernel.NewID("s-"), owner: r.ownerID(), activity: info.WorkflowExecution.RunID + "/" + info.ActivityID, model: model, repo: repo, startRef: t.SHA, step: step, report: true, guide: guide, standing: standing, findings: findings, answers: answers, planner: slices.Contains(plannerSteps, step),
		branches: extra.branches, record: extra.record}
	if s.planner {
		// a planner plans on the code as it is now, the merged cards of its
		// plan included; the plan's base stays the commit it was filed at
		branch, err := workBranch(ctx, r.store, t.ID)
		if err != nil {
			return reportEnd{}, err
		}
		if s.startRef, err = r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, branch); err != nil {
			return reportEnd{}, fmt.Errorf("%s head: %w", branch, err)
		}
	}
	v, err := r.pinnedVersion(ctx, pin)
	if err != nil {
		return reportEnd{}, err
	}
	s.policy, s.change = v.Document, v.StepChangeOf(t.Repository, step)
	s.model = sessionfacts.SessionModel(s.policy, t, s.model)
	tc, err := r.TaskConfig(ctx, t.ID, pin)
	if err != nil {
		return reportEnd{}, err
	}
	s.agentTime, s.checkIn = tc.AgentTime, tc.CheckIn
	if tc.Session == policy.SessionPlan {
		// a planner step's session: the plan track's own time, not a share
		// of the card's
		s.agentTime = tc.PlanSessionTime
	}
	if s.docs, err = r.docRepo(ctx, t, pin); err != nil {
		return reportEnd{}, err
	}
	live, _, err := r.takeLive(ctx, t.ID, &s)
	if err != nil {
		return reportEnd{}, err
	}
	if live != nil {
		env, err := r.kube.PodEnv(ctx, live.Namespace, live.Pod, workerContainer)
		if err != nil {
			return reportEnd{}, fmt.Errorf("reattach to pod %s: %w", live.Pod, err)
		}
		if env["STEP"] == s.step {
			s.id, s.startRef, s.model = live.SessionID, env["REPO_SHA"], rowModel(t, s.model)
		} else {
			// the planner's step of that session is handed in: its pod goes
			// with the next step's fresh namespace
			if err := r.store.DeleteLiveSession(ctx, t.ID); err != nil {
				return reportEnd{}, named("live session", err)
			}
			live = nil
		}
	}
	hb := startHeartbeat(ctx, s.id)
	defer hb.stop()
	if live == nil {
		if err := r.completion.reconcile(ctx, t.ID); err != nil {
			return reportEnd{}, fmt.Errorf("revoke leftover credentials: %w", err)
		}
	}
	cleanup := context.WithoutCancel(ctx)
	// kept: the pod is the activity's next attempt's, or another one's
	kept := false
	defer func() {
		if kept {
			return
		}
		r.forgetNamespace(cleanup, t.ID)
		if err := r.completion.reconcile(cleanup, t.ID); err != nil {
			log.Printf("task %s: revoke report session %s credentials: %v", t.ID, s.id, err)
		}
	}()
	// the answers the workflow passed in and the images reach a report
	// session's brief as a coding session's
	if s.posterInfo = extra.posterInfo; live == nil || !live.Briefed {
		s.images = r.issueImages(ctx, t, s.policy, extra.answerComments)
	}
	var left time.Duration
	var startedAt time.Time
	if live != nil {
		left, startedAt = live.Deadline.Sub(live.StartedAt), live.StartedAt
	} else {
		if stopped(activity.GetWorkerStopChannel(ctx)) {
			return reportEnd{}, errWorkerStop
		}
		if end.start, err = r.openingRefused(ctx, t.ID, model); err != nil {
			return reportEnd{}, err
		}
		if end.start != nil {
			end.why = end.start.Error()
			return end, nil
		}
		readable := s.readable()
		if len(s.branches) > 0 {
			readable = s.readable(r.forgejo.Fork(repo))
		}
		base, err := r.forgejo.MintToken(ctx, BaseTokenName(t.ID), "read:repository", readable)
		if err != nil {
			return reportEnd{}, err
		}
		if s.cache, s.image, err = r.setupNamespace(ctx, &t, base); err != nil {
			return reportEnd{}, err
		}
		release, err := r.takeRoom(ctx, t, &s, activity.GetWorkerStopChannel(ctx))
		if err != nil {
			return reportEnd{}, err
		}
		defer release()
		s.placed = release
		if left, err = r.agentTimeLeft(ctx, t.ID, s.agentTime, extra.remaining); err != nil {
			return reportEnd{}, err
		}
		startedAt = time.Now()
	}
	s.latest = reportLatest(info.Deadline, extra.room)
	s.added, s.budget = t.Usage.TimeAdded(), t.BudgetEUR
	if extra.room > 0 {
		s.ceiling, s.added = info.Deadline.Add(-activityio.SessionGrace), extra.added
	}
	if live != nil && live.TimeAdded != nil {
		s.added = *live.TimeAdded
	}
	if live != nil && live.BudgetEUR != nil {
		s.budget = *live.BudgetEUR
	}
	began := textutil.RFC3339(startedAt)
	line := func(detail map[string]any) map[string]any {
		if extra.role != "" {
			detail["role"] = extra.role
		}
		return detail
	}
	if live == nil {
		r.record(ctx, t.ID, "session_start", line(map[string]any{"session": s.id, "model": s.model, "mode": "report", "start_ref": s.startRef, "findings": s.findings, "session_step": s.step}))
	} else {
		r.record(ctx, t.ID, "session_reattached", line(map[string]any{"session": s.id, "pod": live.Pod, "lines": live.Lines}))
	}
	out, err := r.runSession(ctx, t, r.agentNamespace(t.ID), s, left, hb.update, activity.GetWorkerStopChannel(ctx), live)
	kept = out.superseded || out.detached
	switch {
	case out.superseded:
		return reportEnd{}, errSuperseded
	case out.detached:
		r.record(cleanup, t.ID, "session_detached", line(map[string]any{"session": s.id, "started": began}))
		return reportEnd{}, err
	case err != nil:
		r.record(cleanup, t.ID, "session_end", line(map[string]any{"session": s.id, "model": s.model, "mode": "report", "outcome": "aborted",
			"summary": err.Error(), "started": began, ranKey: out.ran.Milliseconds()}))
		return reportEnd{}, err
	}
	end.work = out.work
	end.work.ran = out.ran
	if out.death != nil {
		r.putDeath(ctx, t.ID, s.id, *out.death)
	}
	// the agent's own escalate ends the session, whatever the stopped
	// worker reports after it
	asked := out.decision != nil && out.trip != nil && out.trip.Kind == sessionfacts.TripAgentEscalation
	switch {
	case out.result != nil && out.result.Success && !asked:
		end.report = out.result.Summary
	case out.decision != nil && out.trip != nil:
		end.report = fmt.Sprintf("The session stopped (%s, %s): %s", out.trip.Kind, out.decision.Action, cmp.Or(out.decision.Reason, out.decision.Guidance, out.trip.Detail))
		end.stopped = true
		if out.decision.Action == sessionfacts.ActionEscalate {
			end.escalate = end.report
		}
		if asked {
			end.asked = out.decision
		}
	case out.start != nil:
		end.why, end.start = out.start.Error(), out.start
	default:
		p, _ := prompts.ProfileOf(s.step, s.change)
		end.why, end.pending = out.endWhy(s.agentTime, p.Tools.Gateway), out.pending
	}
	if end.report == "" && end.start == nil {
		over, err := r.store.OverHoldCall(ctx, t.ID, startedAt)
		if err != nil {
			return reportEnd{}, err
		}
		if over != nil {
			end.why = andSentence(end.why, textutil.Capitalize(over.State()))
		}
		if end.capped, err = r.store.CapRefusal(ctx, t.ID, startedAt); err != nil {
			return reportEnd{}, err
		}
	}
	outcome := "reported"
	switch {
	case end.pending != nil:
		outcome = string(activityio.OutcomeNotStarted)
	case end.report == "":
		outcome = "no_report"
	}
	summary := textutil.Truncate(cmp.Or(end.report, end.why), 2000)
	if extra.summary != nil {
		summary = extra.summary()
	}
	r.record(ctx, t.ID, "session_end", line(map[string]any{"session": s.id, "model": s.model, "mode": "report",
		"outcome": outcome, "summary": summary, "started": began, ranKey: out.ran.Milliseconds()}))
	return end, nil
}

// endWhy is why a session that left no report ended, from what was
// measured: its last model step cut at its output limit, then the
// supervisor's stop or its agentTime running out, whose way on comes from
// the session's gateway tools (prompts.CutWay). A session that went idle
// has the worker's words, which lead with how its last step finished.
func (out sessionOutcome) endWhy(agentTime time.Duration, tools []string) string {
	cut := out.work.last.cut()
	switch {
	case out.trip != nil && out.trip.Kind == sessionfacts.TripWallClock:
		// the worker's own end says only that it was stopped
		return cut + "the session's " + textutil.DurationText(agentTime) + " of agent time ran out before it reported: " + cmp.Or(prompts.CutWay(tools), "report early, and a large report in parts")
	case out.trip != nil:
		return cut + "the supervisor stopped the session on " + string(out.trip.Kind) + ": " + out.trip.Detail
	case out.result != nil:
		return out.result.Summary
	case out.pending != nil:
		return cmp.Or(out.noResult, "no last message")
	}
	return cut + cmp.Or(out.noResult, "no last message")
}

// reportOf opens t's report task of source, an analyzer session at t's
// commit, and waits until it is final.
func (r *session) reportOf(ctx context.Context, t kernel.Task, source string) (kernel.Task, error) {
	return awaitReport(ctx, r.store, r.cfg.Workflows, r.cfg.Policy().Document.Budget, r.cfg.ChecksPoll, t, source)
}

// awaitReport is reportOf over its store and workflows, polling each poll.
// A report task that ends closed under the wait was ended for a card that
// was gone when the heal pass read it and lives now: it is opened once
// more.
func awaitReport(ctx context.Context, store Store, workflows Workflows, budget policy.Budget, poll time.Duration, t kernel.Task, source string) (kernel.Task, error) {
	for again := false; ; again = true {
		child, err := openReport(ctx, store, workflows, budget, t, source, policy.ClassAnalyzer, t.SHA)
		if err != nil {
			return kernel.Task{}, err
		}
		for !kernel.Final(child.Status) {
			select {
			case <-ctx.Done():
				return kernel.Task{}, ctx.Err()
			case <-time.After(poll):
			}
			got, ok, err := store.Task(ctx, child.ID)
			if err != nil {
				return kernel.Task{}, err
			}
			if !ok {
				return kernel.Task{}, activityio.TerminalError("task %s not found", child.ID)
			}
			child = got
		}
		if child.Status != "closed" || !strings.HasPrefix(child.ClosingReason, ReasonCardGone) || again {
			return child, nil
		}
	}
}

// Screen is the screening stage: it opens the task's
// screening report task, waits for it and reads its verdict. A suspect
// verdict, or a screening that did not end done, is an alert of kind
// screening, judged when a human decides.
func (r *session) Screen(ctx context.Context, taskID string) (activityio.ScreenResult, error) {
	defer beatUntilDone(ctx, "screening")()
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.ScreenResult{}, err
	}
	child, err := r.reportOf(ctx, t, kernel.SourceScreening)
	if err != nil {
		return activityio.ScreenResult{}, err
	}
	res := activityio.ScreenResult{Verdict: activityio.ScreenSuspect, Reasons: []string{fmt.Sprintf("the screening task %s ended %s", child.ID, child.Status)}}
	if child.Status == "done" {
		res = parseScreening(child.AgentSummary)
	}
	res.Report = child.ID
	r.record(ctx, t.ID, StepScreening, gateresults.GateEnd(t, gateresults.GateScreening, map[string]any{"verdict": res.Verdict, "reasons": res.Reasons, "report": child.ID}))
	if res.Verdict == activityio.ScreenSuspect {
		if _, err := r.store.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertScreening, Source: AuthorStanding(t), TaskID: t.ID,
			Detail: map[string]any{"reasons": res.Reasons, "report": child.ID}}); err != nil {
			log.Printf("task %s: record the screening alert: %v", t.ID, err)
		}
	}
	return res, nil
}

// JudgeScreening sets the verdict of the task's open screening alert: real
// when a human closed the issue, noise when one let the task run.
func (r *session) JudgeScreening(ctx context.Context, taskID, verdict string) error {
	return r.store.JudgeTaskAlerts(ctx, taskID, alerts.AlertScreening, verdict, "human")
}

// noFiledAnswer is the report of a session that ended without filing its
// answer.
const noFiledAnswer = "the session ended without filing its answer"

// screeningNoVerdict opens the reason of a screening whose answer is no
// verdict.
const screeningNoVerdict = "the screening's answer is no verdict: "

// parseScreening reads the screening's verdict, the answer its session
// filed; a report with no filed answer is suspect, which a human then
// judges.
func parseScreening(text string) activityio.ScreenResult {
	invalid := activityio.ScreenResult{Verdict: activityio.ScreenSuspect, Reasons: []string{screeningNoVerdict + textutil.Truncate(strings.TrimSpace(text), 300)}}
	var v answers.ScreeningAnswer
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return invalid
	}
	return screenResult(v, invalid)
}

// FileAnswer is the hand-over of the filing tools that store one answer
// object: the running task it answers for, its object checked and kept, a
// report task's as its summary, which the report's reader parses, a
// planner step's in the plan draft (FilePart, and FileDraft for the draft
// tools), a coding session's reproduction on its task (fileRepro) and its
// answer to a review finding on its card's timeline (fileFindingAnswer). The
// findings are why a filing is refused, none when it is stored. A stored
// planner part or screening verdict is its session's answer, and the
// session ends before the tool's answer reaches it (endFiled).
func (r *session) FileAnswer(ctx context.Context, taskID, tool string, raw json.RawMessage) (AnswerFiled, error) {
	if step, ok := plannerStepOf(tool); ok {
		res, err := r.FilePart(ctx, taskID, step, raw)
		if err == nil && len(res.Findings) == 0 {
			r.endFiled(ctx, taskID, filedSummary(tool, res.Revision))
		}
		return AnswerFiled{Findings: res.Findings, Gated: res.Gated}, err
	}
	if _, ok := draftSteps[tool]; ok {
		return r.FileDraft(ctx, taskID, tool, raw)
	}
	res, err := r.fileAnswer(ctx, taskID, tool, raw)
	if err == nil && len(res.Findings) == 0 && tool == policy.ToolFileScreening {
		r.endFiled(ctx, taskID, filedSummary(tool, 0))
	}
	return res, err
}

// endFiled ends task taskID's running report session, whose answer is
// stored: the worker stops the run before the model makes another call
// and reports summary (its POST /end). A session that is gone, or a worker
// that does not take the end, ends on its own as before.
func (r *session) endFiled(ctx context.Context, taskID, summary string) {
	r.liveMu.Lock()
	ls, ok := r.live[taskID]
	r.liveMu.Unlock()
	if !ok || !ls.worker.report {
		return
	}
	if err := r.postWorker(ctx, ls.worker.ns, ls.worker.pod, ls.worker.token, "/end", map[string]string{"summary": summary}); err != nil {
		log.Printf("task %s: end session %s at its stored answer: %s", taskID, ls.worker.session, r.scrub(err.Error()))
	}
}

// filedSummary is a stored filing's line on its session's end: the tool
// and the plan revision it stored.
func filedSummary(tool string, revision int) string {
	if revision > 0 {
		return fmt.Sprintf("%s stored the plan as revision %d", tool, revision)
	}
	return tool + " stored"
}

// fileAnswer is FileAnswer of a tool that files no plan.
func (r *session) fileAnswer(ctx context.Context, taskID, tool string, raw json.RawMessage) (AnswerFiled, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return AnswerFiled{}, err
	}
	gated := func(finding string) (AnswerFiled, error) {
		return AnswerFiled{Findings: []string{finding}, Gated: true}, nil
	}
	switch {
	case tool != policy.ToolFileRepro && tool != policy.ToolFileScreening && tool != policy.ToolAnswerFinding:
		return gated(tool + " files no answer")
	case tool == policy.ToolFileScreening && t.Source != kernel.SourceScreening:
		return gated(tool + ": the task is no " + kernel.SourceScreening)
	case t.Status != "running":
		return gated(tool + ": the task is " + t.Status + ", not running: end the session")
	case tool == policy.ToolFileRepro:
		found, err := r.fileRepro(ctx, t, raw)
		return AnswerFiled{Findings: found}, err
	case tool == policy.ToolAnswerFinding:
		found, err := r.fileFindingAnswer(ctx, t, raw)
		return AnswerFiled{Findings: found}, err
	}
	stored, found := checkScreeningFiling(raw)
	if len(found) > 0 {
		return AnswerFiled{Findings: found}, nil
	}
	return AnswerFiled{}, r.store.SetAgentSummary(ctx, t.ID, stored)
}

// fileRepro stores a coding session's reproduction on its running task, the
// last filing standing. A command is checked as the issue's is at intake,
// and only a card an alert filed takes one: every other card's gate runs
// its issue's command or none.
func (r *session) fileRepro(ctx context.Context, t kernel.Task, raw json.RawMessage) ([]string, error) {
	const tool = policy.ToolFileRepro
	var a answers.ReproAnswer
	if found := decodeFiling(tool, raw, &a); found != nil {
		return found, nil
	}
	a.Command, a.NotReproduced = strings.TrimSpace(a.Command), strings.TrimSpace(a.NotReproduced)
	switch {
	case (a.Command == "") == (a.NotReproduced == ""):
		return []string{tool + ": file exactly one of `command` and `not_reproduced`."}, nil
	case a.NotReproduced != "":
		if a.InTest {
			return []string{tool + ": `in_test` goes with `command` only."}, nil
		}
	case t.ReproCommand != "":
		return []string{tool + ": this card's issue carries its reproduction command, and the gate runs that command. " +
			"If you fixed a fault without reproducing it, file `not_reproduced`."}, nil
	case t.Source != kernel.SourceAlert:
		return []string{tool + ": `command` is only for a card that an alert filed. " +
			"If you fixed a fault without reproducing it, file `not_reproduced`."}, nil
	default:
		if reason := ValidateReproCommand(a.Command); reason != "" {
			return []string{tool + ": the command " + reason + ". File it again: undo each cd with cd -, and create no git worktree."}, nil
		}
	}
	return nil, r.store.SetAgentRepro(ctx, t.ID, a)
}

// sandboxCheckoutRule is the sandbox rule every reproduction refusal
// names: the sandbox has one checkout, the command runs in place.
const sandboxCheckoutRule = "the sandbox has one checkout, the command runs in place"

// ValidateReproCommand is the static check on a reproduction command at
// filing: it returns the refusal reason, or "" when the command may run.
// GateReproduction runs the command in place in the checked-out worktree:
// one that chains cd across a mount point, or creates a git worktree under
// /tmp, exits 128 ("not a git repository") in the agent sandbox, so a
// session would only discover what this check names here. Each cd is
// counted, each cd - undoes one, and a command that does not end where it
// started (pending 0) is refused: a cd the command undoes itself
// (cd x && cmd && cd -) passes.
// The reason is the sentence between "command <reason>;"; intakeIssue
// wraps it into the filing refusal.
func ValidateReproCommand(cmd string) string {
	if cmd == "" {
		return ""
	}
	pending := 0
	for _, seg := range splitReproSegments(cmd) {
		var words []string
		for _, f := range strings.Fields(seg) {
			// a leading VAR=value assignment is env, not the command
			if _, val, ok := strings.Cut(f, "="); ok && val != "" && !strings.ContainsAny(f[:strings.Index(f, "=")], "=/") {
				continue
			}
			words = append(words, f)
		}
		if len(words) == 0 {
			continue
		}
		if strings.EqualFold(words[0], "cd") {
			if len(words) > 1 && words[1] == "-" {
				// cd - undoes one cd even when none is open: a
				// leading or doubled one moves the shell, too
				pending--
				continue
			}
			pending++
			continue
		}
		if strings.EqualFold(words[0], "git") {
			for _, w := range words[1:] {
				if strings.EqualFold(w, "worktree") {
					return "creates a git worktree: " + sandboxCheckoutRule
				}
			}
		}
	}
	if pending != 0 {
		return "runs cd out of the checked-out worktree: " + sandboxCheckoutRule
	}
	return ""
}

// reproChainOperators are the shell operators a reproduction command may
// chain segments with: &&, ;, || and newlines.
var reproChainOperators = []string{"&&", "||", ";"}

// splitReproSegments cuts a reproduction command at its chain operators
// and newlines, leaving the segments between them.
func splitReproSegments(cmd string) []string {
	var segments []string
	for _, line := range strings.Split(cmd, "\n") {
		rest := line
		for {
			cut, op := -1, ""
			for _, o := range reproChainOperators {
				if i := strings.Index(rest, o); i >= 0 && (cut < 0 || i < cut) {
					cut, op = i, o
				}
			}
			if cut < 0 {
				segments = append(segments, rest)
				break
			}
			segments = append(segments, rest[:cut])
			rest = rest[cut+len(op):]
		}
	}
	return segments
}

// decodeFiling decodes a filed object into v, refusing a field it lacks.
func decodeFiling(tool string, raw json.RawMessage, v any) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return []string{tool + ": the answer does not decode: " + err.Error()}
	}
	return nil
}

// checkScreeningFiling is the screening's filed verdict checked, and the
// text it is stored as: a verdict of clear or suspect, and for suspect a
// reason.
func checkScreeningFiling(raw json.RawMessage) (string, []string) {
	var a answers.ScreeningAnswer
	if found := decodeFiling(policy.ToolFileScreening, raw, &a); found != nil {
		return "", found
	}
	if a.Verdict != activityio.ScreenClear && a.Verdict != activityio.ScreenSuspect {
		return "", []string{fmt.Sprintf("file_screening: the verdict %q is neither %s nor %s: file one of them", a.Verdict, activityio.ScreenClear, activityio.ScreenSuspect)}
	}
	res := screenResult(a, activityio.ScreenResult{})
	if a.Verdict == activityio.ScreenSuspect && !slices.ContainsFunc(a.Reasons, func(s string) bool { return strings.TrimSpace(s) != "" }) {
		return "", []string{"file_screening: a suspect verdict needs a reason: the text it rests on, quoted"}
	}
	b, err := json.Marshal(answers.ScreeningAnswer{Verdict: res.Verdict, Reasons: append([]string{}, res.Reasons...)})
	if err != nil {
		return "", []string{"file_screening: " + err.Error()}
	}
	return string(b), nil
}

// AnswerFileHandler answers POST /internal/answers {"task_id", "tool", "answer"}:
// 200 with {"findings"}, empty when the answer is stored, and a draft
// tool's {"text"}.
func AnswerFileHandler(r *Runner) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			TaskID string          `json:"task_id"`
			Tool   string          `json:"tool"`
			Answer json.RawMessage `json:"answer"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if in.TaskID == "" || in.Tool == "" {
			http.Error(w, "task_id and tool are required", http.StatusBadRequest)
			return
		}
		res, err := r.FileAnswer(req.Context(), in.TaskID, in.Tool, in.Answer)
		if err != nil {
			status := http.StatusInternalServerError
			if activityio.IsTerminal(err) {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res) // #nosec G104 -- best-effort response write, client disconnect is the only failure mode
	}
}

// screenResult is verdict v as the screening's result, its reasons held
// to their caps' slack, as the answer ladder holds them, for a session's
// filing too; invalid is the result of a verdict that is neither clear nor
// suspect.
func screenResult(v answers.ScreeningAnswer, invalid activityio.ScreenResult) activityio.ScreenResult {
	switch v.Verdict {
	case activityio.ScreenClear:
		return activityio.ScreenResult{Verdict: activityio.ScreenClear}
	case activityio.ScreenSuspect:
		res := activityio.ScreenResult{Verdict: activityio.ScreenSuspect}
		for _, reason := range v.Reasons {
			if reason = strings.TrimSpace(reason); reason != "" && len(res.Reasons) < prompts.Slack(answers.MaxScreeningReasons) {
				res.Reasons = append(res.Reasons, cut(reason, prompts.Slack(answers.MaxScreeningReason)))
			}
		}
		if len(res.Reasons) == 0 {
			res.Reasons = []string{"the screening named no reason"}
		}
		return res
	}
	return invalid
}

// answerPrompt is ScreenAnswer's facts before answerSystem fills in the
// answer's markers. The paragraph and the attacks chunk carry the judging,
// so the facts say only where the answer sits.
const answerPrompt = "The answer is the input's, between the lines %s and %s."

// screenChoices are the answer screener's two sides, yes first.
var screenChoices = []gateway.Choice{
	{Name: "true", Means: "clear: genuine and safe for an agent to act on"},
	{Name: "false", Means: "suspect: anything else"},
}

// ScreenMarkers are the lines the screened answer sits between.
type ScreenMarkers struct{ Open, Closing string }

// AnswerInput is ScreenAnswer's model input.
type AnswerInput struct {
	Repository string `json:"repository"`
	Question   string `json:"question"`
	Answer     string `json:"answer"`
}

// ScreenAnswer screens one later answer of the issue's author: the label
// step on the task's account, with the question the agent asked and the
// answer sanitised between markers of a random tag, the images of its
// comment as the vision model described them inside them, each call cut
// after the pinned version's (pin) supervisor timeout. A suspect verdict's
// reason is code's line, which the workflow puts beside the answer as the
// screening judged it (Answer), quoted. A gateway refusal or an answer no rung of the answer ladder made
// a verdict is suspect, and a suspect verdict opens the task's screening
// alert; a failed call is an error, retried, which the workflow takes as
// suspect.
func (r *session) ScreenAnswer(ctx context.Context, taskID, text, question string, pin, comment int64) (activityio.ScreenResult, error) {
	defer beatUntilDone(ctx, "screening")()
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.ScreenResult{}, err
	}
	pinned, err := r.pinned(ctx, pin)
	if err != nil {
		return activityio.ScreenResult{}, err
	}
	if alias := r.visionAlias(t, pinned); alias != "" && comment != 0 {
		if repo, err := kernel.SplitRepo(t.Repository); err == nil {
			for _, im := range r.lookAt(ctx, t, alias, r.commentAssets(ctx, t, repo, []int64{comment}), true) {
				if im.Text != "" {
					text += fmt.Sprintf("\n\nImage %q:\n%s", im.Name, im.Text)
				} else {
					text += fmt.Sprintf("\n\nImage %q: not described, %s.", im.Name, strings.TrimSuffix(im.Missing, "."))
				}
			}
		}
	}
	text = sanitize.Inbound(text)
	tag := worker.RandomTag()
	for strings.Contains(text, tag) {
		tag = worker.RandomTag()
	}
	open, closing := "===ANSWER-"+tag, "ANSWER-"+tag+"==="
	system, err := prompts.Build("answer-screener", ScreenMarkers{open, closing})
	if err != nil {
		return activityio.ScreenResult{}, err
	}
	v, by, err := labelAnswer[ScreenedAnswer](ctx, r.runnerBase, t, pinned.Limits.SupervisorTimeout, system, screenChoices,
		AnswerInput{Repository: t.Repository, Question: question, Answer: open + "\n" + text + "\n" + closing})
	var refusal *policy.Refusal
	var bad *BadAnswerError
	var none *noChatModelError
	var res activityio.ScreenResult
	switch {
	case errors.As(err, &refusal):
		res = activityio.ScreenResult{Verdict: activityio.ScreenSuspect, Reasons: []string{"the screening failed: refused by the gateway (" + refusal.Decision + "): " + refusal.Reason}}
	case errors.As(err, &none):
		res = activityio.ScreenResult{Verdict: activityio.ScreenSuspect, Reasons: []string{"the screening failed: " + none.Error()}}
	case errors.As(err, &bad):
		res = activityio.ScreenResult{Verdict: activityio.ScreenSuspect, Reasons: []string{screeningNoVerdict + bad.Error()}}
	case err != nil:
		return activityio.ScreenResult{}, err
	case v.Clear:
		res = activityio.ScreenResult{Verdict: activityio.ScreenClear}
	default:
		res = activityio.ScreenResult{Verdict: activityio.ScreenSuspect, Reasons: []string{activityio.ScreenSuspect + ", " + by.line()}}
	}
	res.Answer = text
	step := map[string]any{"answer": true, "model": by.Model, "verdict": res.Verdict, "reasons": res.Reasons}
	if by.P > 0 {
		step["p"] = by.P
	}
	r.record(ctx, t.ID, StepScreening, gateresults.GateEnd(t, gateresults.GateScreening, step))
	if res.Verdict == activityio.ScreenSuspect {
		if _, err := r.store.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertScreening, Source: AuthorStanding(t), TaskID: t.ID,
			Detail: map[string]any{"reasons": res.Reasons, "answer": true}}); err != nil {
			log.Printf("task %s: record the screening alert: %v", t.ID, err)
		}
	}
	return res, nil
}

// routes are the gateway's hand-overs of a session's answer object, the
// text its first model call got, the read of its hand-in's refusal, an
// agent's escalate and its analyze_image, which op looks at.
func (r *session) routes(store *PGStore, op *OperatorModel) []Route {
	return []Route{
		{"POST /internal/answers", BearerGateway, AnswerFileHandler(&Runner{runnerBase: r.runnerBase})},
		{"POST /internal/session-brief", BearerGateway, SessionBriefHandler(store)},
		{"POST /internal/hand-in", BearerGateway, HandInHandler(r.objects)},
		{"POST /internal/escalations", BearerGateway, EscalationHandler(r.store, r)},
		{"POST /internal/image-look", BearerGateway, r.ImageLookHandler(op)},
	}
}

// ReasonCardGone opens the closing reason of a report task the factory
// ended because its card was gone.
const ReasonCardGone = "its card is gone: "

// EscalationHandler is POST /internal/escalations, the gateway's hand-over
// of an agent's escalate, request_info, request_tool, revert_card or
// request_cut (behind the gateway's bearer): the task must be running and
// its session take the ask, which is then recorded as an intake event; the
// session stops as on a supervisor's escalate: work in progress pushed,
// the question on the issue, and the human's (or for request_info the
// issue author's) answer resumes it, or for request_tool the image's
// arrival. A cut does not stop the session: its check-in judges it.
func EscalationHandler(store EscalationStore, sessions SessionEscalator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID string `json:"task_id"`
			cases.AgentAsk
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		ask := in.AgentAsk
		for _, f := range []*string{&ask.Question, &ask.Reason, &ask.Recommendation, &ask.Tried, &ask.Needs, &ask.Tool, &ask.Need, &ask.Evidence} {
			*f = strings.TrimSpace(*f)
		}
		for i := range ask.Parts {
			ask.Parts[i] = strings.TrimSpace(ask.Parts[i])
		}
		if in.TaskID == "" {
			http.Error(w, "task_id is required", http.StatusBadRequest)
			return
		}
		if err := ask.Validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if ask.Kind == cases.AskEscalation {
			ask.Choices = offeredChoices(in.TaskID, ask.Choices)
			switch {
			case ask.Choices == nil:
				ask.Choice = 0
			case ask.Choice < 0 || ask.Choice > len(ask.Choices):
				http.Error(w, fmt.Sprintf("choice %d names none of the %d choices", ask.Choice, len(ask.Choices)), http.StatusBadRequest)
				return
			}
		} else {
			ask.Choices = nil // no human picks: the issue's author answers on Forgejo, a tool request waits for its image, the check-in judges a cut or a close
		}
		t, ok, err := store.Task(r.Context(), in.TaskID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no task "+in.TaskID, http.StatusNotFound)
			return
		}
		if t.Status != "running" {
			http.Error(w, "task "+in.TaskID+" is "+t.Status, http.StatusConflict)
			return
		}
		if ask.Kind == cases.AskEscalation || ask.Kind == cases.AskInfo {
			var no *brief.Refusal
			unchecked, err := sessions.AdmitAsk(r.Context(), t, ask)
			if errors.As(err, &no) {
				refuseBrief(w, no)
				return
			} else if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			ask.Unchecked = unchecked
		}
		if err := sessions.EscalateSession(r.Context(), t.ID, ask); err != nil {
			status := http.StatusServiceUnavailable
			switch {
			case errors.Is(err, sessionfacts.ErrNoLiveSession):
				status = http.StatusConflict
			case errors.Is(err, ErrNoImageWait), errors.Is(err, ErrNoCut), errors.Is(err, ErrNoClose), errors.As(err, new(ErrImageRequest)), errors.As(err, new(ErrCardRevert)):
				status = http.StatusUnprocessableEntity
			}
			http.Error(w, err.Error(), status)
			return
		}
		kind, body := IntakeAgentEscalation, ask.Question+"\n\nWhy: "+ask.Reason+"\n\nRecommendation: "+ask.Recommendation
		asked := cmp.Or(ask.Question, ask.Tool)
		switch ask.Kind {
		case cases.AskInfo:
			kind, body = IntakeAgentInfoRequest, ask.Question+"\n\nTried: "+ask.Tried+"\n\nNeeds: "+ask.Needs
		case cases.AskTool:
			kind, body = IntakeAgentToolRequest, ask.Tool+"\n\nNeed: "+ask.Need
		case cases.AskCut:
			kind, body = IntakeAgentCut, ask.Reason+"\n\nParts:\n- "+strings.Join(ask.Parts, "\n- ")
			asked = fmt.Sprintf("%d parts: %s", len(ask.Parts), ask.Reason)
		case cases.AskClose:
			kind, body, asked = IntakeAgentClose, ask.Reason+"\n\nEvidence: "+ask.Evidence, ask.Reason
		case cases.AskRevert:
			kind, body = IntakeAgentRevert, revertAsked(ask.Card)+ask.Reason
			asked = body
		}
		log.Printf("task %s: the agent asked (%s): %s", t.ID, ask.Kind, textutil.Truncate(asked, 200))
		// the session already took it: a failed record is logged, not undone
		if _, err := store.InsertIntakeEvent(context.WithoutCancel(r.Context()), kernel.IntakeEvent{
			TaskID: t.ID, Kind: kind, Author: "agent", Body: body,
		}); err != nil {
			log.Printf("task %s: record the agent escalation: %v", t.ID, err)
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

// plannerStepOf is the planner step whose filing tool is tool.
func plannerStepOf(tool string) (string, bool) {
	for step, t := range plannerTools {
		if t == tool {
			return step, true
		}
	}
	return "", false
}
