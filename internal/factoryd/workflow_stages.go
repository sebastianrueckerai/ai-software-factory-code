package factoryd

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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The screening verdicts.
const (
	ScreenClear   = "clear"
	ScreenSuspect = "suspect"
)

// ScreenResult is the screening stage's verdict on the issue; Report is the
// analyzer task that read it.
type ScreenResult struct {
	Verdict string
	Reasons []string
	Report  string
	// Answer is the answer as ScreenAnswer judged it, its images'
	// descriptions included
	Answer string `json:",omitempty"`
}

// ReportResult is a report session's end: the issue comment it posted.
type ReportResult struct {
	// Refused: the provider refused the session's first call (Status 0:
	// it did not).
	Refused plans.ProviderWait
	// Capped: the gateway refused a model call of the session at a cap,
	// and it left no report.
	Capped *plans.CapRefusal `json:",omitempty"`
	// NotStarted: the session's pod never left Pending, and why.
	NotStarted string `json:",omitempty"`
}

// screenedLine is all the issue of a suspect screening shows: its reasons
// would teach the author what to change (review M3).
const screenedLine = "The factory screened this report. A human looks at it first."

// screeningAsks opens the escalation of a suspect screening verdict.
const screeningAsks = "The screening finds this issue suspect: "

// noVerdict heads the card finding of a review that gave no verdict.
const noVerdict = "the review gave no verdict: "

// stepAdjudicated records an approval's overrule of one review finding
// (roadmap 192).
const stepAdjudicated = "finding_adjudicated"

// stepAuditConfirmed records a person's confirmation of one audit finding
// (audit-confirm): the finding's text a person judged a fixture, with who,
// why and when, which the audit's verdict settles past.
const stepAuditConfirmed = "audit_finding_confirmed"

// reviewHistory opens the history lines of the review stage's findings.
const reviewHistory = policy.StageReview + ", round "

// capReached heads the card of a task at its session cap.
const CapReached = "the session cap is reached: every finding sent to the agent so far goes to a human"

// CapReachedLadder heads the card of a run at its session cap from
// versionLastRoundFindings on: the findings go back to the loop and the
// ladder judges the stop, so no finding goes to a human first.
const CapReachedLadder = "the session cap is reached: the findings go back to the loop and the ladder judges this stop"

// noAgent heads the card of a factory pull request card whose stages found
// what an agent's card would go back with.
const noAgent = "the factory opened this pull request and no agent works on it, so the findings meant for an agent go to a human"

// TimeCapReached heads the card of a task whose agent time ran out with
// sessions of its cap still left.
const TimeCapReached = "the agent time is used up: every finding sent to the agent so far goes to a human"

// TimeCapReachedLadder heads that card from versionLastRoundFindings on: the
// ladder judges the stop before a human is asked.
const TimeCapReachedLadder = "the agent time is used up: the ladder judges this stop before a human is asked"

// served says the answer to stop s buys no session: the live loop answers
// these waits with the next session alone, at a session's or the agent
// time's cap, a budget's floor, a cap the run's floor refused before a
// session started, a model the floor cannot price, a start that failed, a
// provider's refusal or a platform's fault. A cap that refused a session's
// first call at the gateway took an attempt, which the answer gives back
// (FactCapAtCall).
func (s Stop) served() bool {
	switch {
	case s.Kind == casekinds.CaseOther:
		return s.Facts[casekinds.FactFloorUnread] == true
	case kindRow(s.Kind).SpendCap:
		return s.Facts[FactCapAtCall] != true
	}
	return kindRow(s.Kind).Served
}

// spend says stop s is a check-in's spend stop, whose answer verifies the
// open head or buys a session (checkinAnswer): the budget's share, the
// deadlock's repeat, or a failed check-in's cap.
func (s Stop) spend() bool {
	if s.Kind == casekinds.CaseCheckinShare || s.Kind == casekinds.CaseFindingsRepeated {
		return true
	}
	return s.Kind == casekinds.CaseCheckinFailed && (s.Facts["reason_kind"] == sessionfacts.CheckCallCap || s.Facts["reason_kind"] == sessionfacts.CheckTimeCap)
}

// callCapped says stop s is a failed check-in's cap's own ask (FactAtCap),
// at the cap of the check-in's calls or time, whose answer buys the
// session, as a repeat's verifies the head.
func (s Stop) callCapped() bool {
	return s.spend() && s.Kind == casekinds.CaseCheckinFailed && s.Facts[FactAtCap] == true
}

// verifies says the answer to stop s takes the pull request's head through
// the gates again, as the live gate does: a verification gate's stop past
// its bound, a red head's leaving the merge queue, and a reproduction
// sandbox that could not start.
func (s Stop) verifies() bool {
	switch {
	case s.Kind == casekinds.CaseGateStop:
		gate, _ := s.Facts["gate"].(string)
		return s.Facts[FactLeftQueue] == true || slices.Contains(stepnames.VerifyingGates, gate)
	case s.Kind == casekinds.CaseOther:
		return s.Facts["gate"] == stepnames.ActivityGateReproduction
	}
	return false
}

// screenStop says stop s is the screening gate's stop: its answer runs the
// screening again, as the live gate's does, and buys no session.
func (s Stop) screenStop() bool {
	return s.Kind == casekinds.CaseGateStop && s.Facts["gate"] == stepnames.ActivityScreen
}

// CheckinSpendAsk opens the question a check-in stopped at its spent
// budget asks (checkinBlock in the runner).
const CheckinSpendAsk = "check-in: " + sessionfacts.CheckSpend + ": "

// checkinCallCapStop is the reason a check-in gave no answer within its
// calls.
const checkinCallCapStop = "check-in call cap reached"

// checkinTimeCapStop is the reason a check-in gave no answer within its
// time (limits.checkin_time): the card stops as at the call cap.
const checkinTimeCapStop = "check-in time cap reached"

// checkinCapStop is a cap stop's reason: stop, then the cap the check-in
// ran with.
func checkinCapStop(stop, cap string) string { return stop + " after " + cap }

// CheckinTimeCapStop is the reason of a check-in stopped at its time cap.
func CheckinTimeCapStop(timeCap time.Duration) string {
	return checkinCapStop(checkinTimeCapStop, timeCap.String())
}

// The session cap's card holds at most maxCard bytes of
// findings, the newest, each at most maxCardLine.
const (
	maxCard     = 8000
	maxCardLine = gateresults.MaxReviewFinding
)

// stages takes a pushed commit, its pull request open, through the pinned
// workflow's stages after the session: each stage's
// findings go where its on_findings says; approval and merge end it.
func (t *taskRun) stages(commit string) verdict {
	v := t.runStages(commit)
	// no gate beside the checks outlives the pass: one still running when
	// the pass ends (findings sent back, the task's end) is cancelled
	// before its findings land anywhere, and a question its escalation
	// asked is withdrawn when the head goes back (the task's end closes it)
	why := ""
	if v.final == "" {
		why = headBack
	}
	t.cancelBeside(why)
	// nor a checked head: a later pass reads its own head's checks
	t.checkedHead = ""
	return v
}

func (t *taskRun) runStages(commit string) verdict {
	t.round++
	t.pastGates = false
	if t.returns == nil {
		t.returns = map[string]int{}
	}
	g := gateresults.GateResults{Pin: t.cfg.PolicyVersion}
	var review gateresults.Review
	reviewed := false
	var capped []string // why findings meant for the agent go to the card
	var card []string
	var covered []string // the review findings this pass's card holds
	for _, s := range t.cfg.Stages {
		switch s.Name {
		case policy.StageScreening:
			continue
		case policy.StageAudit:
		case policy.StageApproval:
			if t.autoMovedHead >= versionAutoMovedHead {
				t.gatedChange, t.pastGates = t.changeSet(commit), true
			}
			if !t.queued() {
				return t.approval(commit, g, review, reviewed, capped, card, covered)
			}
			findings, v, stop := t.queueTurn(&commit, &g, &review)
			for !stop && len(findings) == 0 && t.turnLost {
				// a gate of the turn's checks asked a human, which left
				// the queue: a new turn before the approval
				findings, v, stop = t.queueTurn(&commit, &g, &review)
			}
			if !stop && len(findings) > 0 {
				i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
				v, stop = t.onFindings(t.cfg.Stages[i], g, findings, &capped, &card)
			}
			if !stop {
				v = t.approval(commit, g, review, reviewed, capped, card, covered)
			}
			if v.restage {
				if t.waitsOutOfQueue() {
					// the head the approval's turn merged on
					commit = t.head
				}
				v = t.restage(commit, g, review, reviewed, capped, card, covered)
			}
			t.leaveQueue(cmp.Or(v.reason, v.final))
			return v
		}
		if why := t.skipReason(s); why != "" {
			t.recordSkip(s.Name, why)
			continue
		}
		if s.Name == policy.StageChecks {
			// the review and the audit run beside the checks wait
			t.scheduleBeside(commit, &g)
		}
		findings, v, stop := t.runStage(s.Name, &commit, &g, &review)
		if stop {
			return v
		}
		if v.moved && len(findings) > 0 {
			// the policy stage held a moved head and ran the checks stage
			// on it: its findings are the checks
			// stage's, whose on_findings sends them where they belong
			i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
			if v, stop = t.onFindings(t.cfg.Stages[i], g, findings, &capped, &card); stop {
				t.cancelBeside(checksFailed)
				return v
			}
			continue
		}
		reviewed = reviewed || s.Name == policy.StageReview
		if s.Name == policy.StageReview && review.Verdict == "" && !t.rolling {
			card = append(card, s.Name+": "+noVerdict+cmp.Or(review.Note, "no reason recorded"))
			continue
		}
		if s.Name == policy.StageReview && t.remarked(review) {
			card = append(card, s.Name+": remark, no finding: "+review.Summary)
			continue
		}
		if len(findings) == 0 {
			if s.Name == policy.StagePolicy {
				if v, stop := t.cheatFindings(g, &capped, &card); stop {
					return v
				}
			}
			continue
		}
		if s.Name == policy.StageReview && s.OnFindings == policy.FindingsAgent && !t.rolling {
			// a review that repeats a finding an approval adjudicated (the
			// approver overruled it) bounces no session for it (roadmap
			// 192): the repeat goes on the card as evidence
			var fresh []string
			for _, f := range findings {
				if t.overruled(f) {
					card = append(card, s.Name+": "+f)
					covered = appendNew(covered, f)
					continue
				}
				fresh = append(fresh, f)
			}
			findings = fresh
			if len(findings) == 0 {
				continue
			}
		}
		if v, stop := t.onFindings(s, g, findings, &capped, &card); stop {
			if s.Name == policy.StageChecks && v.final == "" {
				t.cancelBeside(checksFailed)
			}
			return v
		}
		if s.Name == policy.StageReview {
			// the card holds these findings (on_findings sent them there
			// at the cap or for a human): an approval over them
			// adjudicates them
			for _, f := range findings {
				covered = appendNew(covered, f)
			}
		}
	}
	return verdict{final: "failed", reason: "the workflow has no approval stage"}
}

// approval takes the head through the approval stage: the card holds the
// findings capped for a human (with the history) and every other card
// finding; reviewed: the last review ran in this pass. covered: the
// review findings the card shows, which an approval over it adjudicates.
// The criteria gate runs first, once, on the head
// the request will name; its findings are card findings, for the human.
// Its stand rides g and its findings go to the
// agent as a stage's do, to the card at the cap.
func (t *taskRun) approval(commit string, g gateresults.GateResults, review gateresults.Review, reviewed bool, capped, card, covered []string) verdict {
	t.head = commit
	var res gateresults.CriteriaResult
	v, decided, err := t.criteria(&res, commit)
	if err != nil {
		return verdict{final: "failed", reason: "criteria gate: " + errMessage(err)}
	}
	if decided {
		return v
	}
	g.Criteria = res.Stand
	if len(res.Findings) > 0 {
		if v, stop := t.onFindings(criteriaStage, g, res.Findings, &capped, &card); stop {
			return v
		}
	}
	card = append(card, res.Card...)
	earlier := t.reviews
	if reviewed {
		earlier = t.reviews[:len(t.reviews)-1]
	}
	if len(capped) > 0 {
		card = append(append(capped, t.history...), card...)
		for _, f := range historyReviewFindings(t.history) {
			covered = appendNew(covered, f)
		}
	}
	return t.approve(commit, g, review, slices.Clone(earlier), card, covered)
}

// criteriaStage is the criteria gate as a stage whose findings go to the
// agent: the approval stage runs the gate, so no
// policy stage names it.
var criteriaStage = policy.Stage{Name: "criteria", OnFindings: policy.FindingsAgent}

// overruled: whether an approval has adjudicated the review finding f
// (roadmap 192).
func (t *taskRun) overruled(f string) bool {
	return slices.ContainsFunc(t.reviews, func(r gateresults.Review) bool {
		_, ok := r.Adjudicated[f]
		return ok
	})
}

// historyReviewFindings are the review stage's findings the history holds
// (a capped card shows them), as findings, not as lines.
func historyReviewFindings(history []string) (out []string) {
	for _, h := range history {
		if rest, ok := strings.CutPrefix(h, reviewHistory); ok {
			if _, f, ok := strings.Cut(rest, ": "); ok {
				out = append(out, f)
			}
		}
	}
	return out
}

// adjudicate records an approval's overrule on the findings its card
// covered (roadmap 192): who approved, why and when,
// on the review that found them and on the timeline, so a later review
// that repeats one bounces no session for it and a healed run rebuilds
// the overrule. A covered line no review's finding backs (the no-verdict
// note, a summary the review gave without findings) adjudicates nothing.
func (t *taskRun) adjudicate(covered []string, sig TaskSignal) {
	if len(covered) == 0 {
		return
	}
	adj := gateresults.Adjudication{By: sig.Author, Why: cmp.Or(strings.TrimSpace(sig.Body), gateresults.ConsoleApproved), When: workflow.Now(t.ctx)}
	for _, f := range covered {
		if !slices.ContainsFunc(t.reviews, func(r gateresults.Review) bool { return slices.Contains(r.Findings, f) }) {
			continue
		}
		for i := range t.reviews {
			if !slices.Contains(t.reviews[i].Findings, f) {
				continue
			}
			if t.reviews[i].Adjudicated == nil {
				t.reviews[i].Adjudicated = map[string]gateresults.Adjudication{}
			}
			t.reviews[i].Adjudicated[f] = adj
		}
		detail := map[string]any{"finding": f, "by": adj.By, "why": adj.Why}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, stepAdjudicated, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record the adjudicated finding", "task", t.taskID, "error", err)
		}
	}
}

// onFindings sends stage s's findings where its on_findings says: stop
// with the task's verdict (fail, or back to the agent), or onto the card,
// capped when the stage's max_returns is spent or there is no agent
// (noAgent). At the last round the findings go back to the loop whose cap
// trips the case the rungs judge (versionLastRoundFindings).
func (t *taskRun) onFindings(s policy.Stage, g gateresults.GateResults, findings []string, capped, card *[]string) (verdict, bool) {
	t.lastGates = g
	switch s.OnFindings {
	case policy.FindingsFail:
		return verdict{final: "failed", reason: s.Name + ": " + strings.Join(findings, "; ")}, true
	case policy.FindingsAgent:
		if t.rolling {
			// no agent answers a roll: roll() fails on them unless a
			// fold moved the head
			return verdict{findings: findings, reason: s.Name + " failed"}, true
		}
		t.remember(s.Name, 0, findings)
		limit := ""
		switch {
		case t.orphanPR:
			limit = noAgent
		case t.lastRound && t.lastRoundFindings < versionLastRoundFindings:
			limit = CapReached
		case s.MaxReturns != nil && t.returns[s.Name] >= *s.MaxReturns:
			limit = fmt.Sprintf("%s reached its max_returns of %d: its findings go to a human", s.Name, *s.MaxReturns)
		}
		if limit != "" {
			*capped = appendNew(*capped, limit)
			t.recordFindings(s.Name, "card", 0, findings)
			return verdict{}, false
		}
		t.recordFindings(s.Name, "agent", 0, findings)
		t.returns[s.Name]++
		return verdict{findings: findings, stronger: t.returns[s.Name] > t.strongerAfter(),
			reason: s.Name + " findings went back to the agent"}, true
	}
	for _, f := range findings {
		*card = append(*card, s.Name+": "+f)
	}
	return verdict{}, false
}

// cheatFindings sends the policy gate's anti-cheat findings, its factory
// files' and the card's line-bound refusal where the checks stage's
// on_findings sends its own: the policy stage's rule is fail by a floor
// and would fail the task for a skipped test — and the over-bound head
// still has its exits, the agent's merge or a human's extend.
func (t *taskRun) cheatFindings(g gateresults.GateResults, capped, card *[]string) (verdict, bool) {
	findings := slices.Concat(g.Policy.Cheats, g.Policy.FactoryFiles)
	if t.trackOnce < versionTrackOnce && g.Policy.OverBound != "" {
		findings = append(findings, g.Policy.OverBound)
	}
	if len(findings) == 0 {
		return verdict{}, false
	}
	i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
	return t.onFindings(t.cfg.Stages[i], g, findings, capped, card)
}

// recordFindings keeps findings meant for the agent on the timeline, sent
// to it or to the card at a cap: a new run rebuilds its stage memory from
// them (Reconcile). attempt: a session's findings.
func (t *taskRun) recordFindings(stage, to string, attempt int, findings []string) {
	detail := map[string]any{"stage": stage, "round": t.round, "to": to, "findings": findings}
	if attempt > 0 {
		detail["attempt"] = attempt
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "stage_findings", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record stage findings", "error", err)
	}
}

// remember adds findings from stage to the history the card shows.
func (t *taskRun) remember(stage string, attempt int, findings []string) {
	for _, f := range findings {
		t.history = append(t.history, HistoryLine(stage, t.round, attempt, f))
	}
}

// HistoryLine is a finding as the card shows it: a session's (attempt >
// 0) by its attempt, a stage's by its round.
func HistoryLine(stage string, round, attempt int, finding string) string {
	if attempt > 0 {
		return fmt.Sprintf("%s, attempt %d: %s", stage, attempt, finding)
	}
	return fmt.Sprintf("%s, round %d: %s", stage, round, finding)
}

// sessionReturn keeps a session's findings in the stage memory under stage
// "supervisor:<trip>", "session" for none: a
// retry_stronger's to the stronger rung, on the last attempt too, so a new
// run starts there (Reconcile's Climbed); else to the card on the last
// attempt, else to the agent, where a redirect or no push counts as the
// stage's return. stronger: the next session takes the stronger rung.
func (t *taskRun) sessionReturn(res SessionResult, attempt int, last bool) (stronger bool) {
	stage := "session"
	if res.Trip != "" {
		stage = "supervisor:" + res.Trip
	}
	to := "agent"
	switch {
	case res.Outcome == OutcomeRetryStronger:
		to = "stronger"
	case last:
		to = "card"
	}
	t.remember(stage, attempt, res.Findings)
	t.recordFindings(stage, to, attempt, res.Findings)
	if to != "agent" {
		return false
	}
	if t.returns == nil {
		t.returns = map[string]int{}
	}
	t.returns[stage]++
	return t.returns[stage] > t.strongerAfter()
}

// capHead heads the card at the session cap: the ladder's wording for a run
// from versionLastRoundFindings on, the old one for a run from before.
func (t *taskRun) capHead() string {
	if t.lastRoundFindings >= versionLastRoundFindings {
		return CapReachedLadder
	}
	return CapReached
}

// timeCapHead is capHead for the agent-time cap.
func (t *taskRun) timeCapHead() string {
	if t.lastRoundFindings >= versionLastRoundFindings {
		return TimeCapReachedLadder
	}
	return TimeCapReached
}

// sessionCapCard is the escalation of sessions at the cap: head names the
// cap, capReached or TimeCapReached, last is how the last round ended,
// findings those the next session would get; the history, then each of
// them no history line holds, newest kept.
func (t *taskRun) sessionCapCard(head, last string, findings []string) Stop {
	return CapStopReason(head, last, t.history, findings)
}

// CapStopReason is the stop of a card at a cap: head names the cap
// (CapReachedLadder, TimeCapReachedLadder), last is how the last round
// ended, history the run's lines and findings those the next session
// would get; the history, then each finding no history line holds, newest
// kept. An agent-time head's case is the agent-time cap's, any other the
// session cap's.
func CapStopReason(head, last string, history, findings []string) Stop {
	kind := casekinds.CaseSessionCap
	if head == TimeCapReached || head == TimeCapReachedLadder {
		kind = casekinds.CaseAgentTimeCap
	}
	lines := slices.Clone(history)
	for _, f := range findings {
		if !slices.ContainsFunc(history, func(h string) bool { return strings.HasSuffix(h, ": "+f) }) {
			lines = append(lines, f)
		}
	}
	packed, leftOut := packCardLines(lines)
	head += "\nlast: " + textutil.Truncate(last, maxCardLine)
	if leftOut > 0 {
		head += fmt.Sprintf("\n- (%d earlier findings left out)", leftOut)
	}
	return Stop{Reason: head + packed, Kind: kind}
}

// packCardLines packs lines as the card's work state: each a "- " line at
// most maxCardLine long, the newest kept when they outgrow the card.
// leftOut counts the lines dropped off the front.
func packCardLines(lines []string) (packed string, leftOut int) {
	for i, l := range lines {
		lines[i] = "\n- " + textutil.Truncate(l, maxCardLine)
	}
	from, size := len(lines), 0
	for from > 0 && size+len(lines[from-1]) <= maxCard {
		from--
		size += len(lines[from])
	}
	return strings.Join(lines[from:], ""), from
}

// workStateLines is the work state a stop hands the human: each finding
// and the last review's verdict as a "- " line, the newest kept.
func workStateLines(findings []sessionfacts.CheckFinding, review *gateresults.Review) string {
	lines := make([]string, 0, len(findings)+1)
	for _, f := range findings {
		lines = append(lines, f.Text)
	}
	if review != nil && review.Verdict != "" {
		lines = append(lines, "review: "+review.Verdict)
	}
	packed, _ := packCardLines(lines)
	return packed
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// skipReason is why stage s does not run for this task, "" when it runs.
func (t *taskRun) skipReason(s policy.Stage) string {
	switch {
	case !s.Enabled:
		return "disabled"
	case s.When == policy.WhenOutsider && t.standing != harness.StandingOutside:
		return "the issue's author is not an outside account"
	case s.Name == policy.StageAudit && t.rolling:
		return "a roll task only bumps image digests main CI built, and makes no model call"
	case s.Name == policy.StageAudit && t.cfg.Task.NoAudit:
		return gateresults.AuditNotSwitchedOn
	}
	return ""
}

func (t *taskRun) recordSkip(stage, why string) {
	detail := map[string]any{"stage": stage, "reason": why}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, metrics.StepStageSkipped, detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record skipped stage", "error", err)
	}
}

// maxHeadHolds bounds the heads one run adopts after the agent moved them
// past the gates: an agent that keeps pushing past its
// gates is not waiting for the workflow (tasks t-2f712335c14f and
// t-8a7674a7d9e5, 2026-10-23). Past the bound, the gate's refusal fails a
// run from before versionAutoMovedHead; from it on, the bound counts the
// restarts of the gates, and past it the card waits for a human (hold).
const maxHeadHolds = 3

// runStage runs one stage on head and returns its findings, or stop with
// the task's verdict (a terminal signal, a failed activity); a re-run of
// the checks moves head. A name without a function returns no findings.
func (t *taskRun) runStage(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	t.head = *head
	if stage, ok := gateStages()[name]; ok {
		return stage(t, name, head, g, review)
	}
	return nil, verdict{}, false
}

type gateStage func(t *taskRun, name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool)

// gateStages names the function of each gate stage that runs on a head.
func gateStages() map[string]gateStage {
	return map[string]gateStage{
		policy.StageChecks:       (*taskRun).stageChecks,
		policy.StageReproduction: (*taskRun).stageReproduction,
		policy.StagePolicy:       (*taskRun).stagePolicy,
		policy.StageMigration:    (*taskRun).stageMigration,
		policy.StageReview:       (*taskRun).stageReview,
		policy.StageAudit:        (*taskRun).stageAudit,
	}
}

func (t *taskRun) stageChecks(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + errMessage(err)}, true
	}
	var checks ChecksResult
	v, decided, err := t.gateActivity(true, t.checksOptions(), &checks, stepnames.ActivityWaitChecks, t.waitChecksArgs(commit, true)...)
	if decided {
		return nil, v, true
	}
	if err != nil {
		v, stop = failed("wait for checks", err)
		return nil, v, stop
	}
	if final, why, ok := t.decided(); ok {
		return nil, verdict{final: final, reason: why}, true
	}
	switch checks.State {
	case ChecksMoved:
		*head = checks.Head
		return t.nextHead(name, commit, head, g, review, headMoved)
	case ChecksNoRun:
		// one re-fire per head: a head the re-fire made that starts no
		// run either ends the card
		if commit == t.refiredHead {
			return nil, verdict{final: "failed", reason: fmt.Sprintf("no CI run started on %s, the empty commit that fired the checks of the head before it once more", commit)}, true
		}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, head); err != nil {
			v, stop = failed("re-run the checks", err)
			return nil, v, stop
		}
		t.refiredHead = *head
		return t.nextHead(name, commit, head, g, review, headMoved)
	}
	if checks.State == ChecksFailure {
		// a red head runs again when it comes back red; a bump card's
		// runs again at once, each head but its re-run's, so a head
		// the merge queue's sync made gets its own re-run too
		again := commit == t.redHead && commit != t.rerunHead
		if t.bump {
			again = commit != t.bumpRerun
		}
		if !again {
			t.redHead = commit
		} else {
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, head); err != nil {
				v, stop = failed("re-run the checks", err)
				return nil, v, stop
			}
			t.rerunHead = *head
			if t.bump {
				t.bumpRerun = *head
			}
			return t.nextHead(name, commit, head, g, review, checksFailed)
		}
	}
	switch checks.State {
	case ChecksSuccess:
		g.ChecksPassed = true
	case ChecksTimeout:
		return nil, verdict{final: "failed", reason: fmt.Sprintf("checks did not finish within %s", t.checksBound())}, true
	case ChecksFailure:
		if t.bump {
			return nil, t.bumpRed(checks.Failed), true
		}
		findings := checks.Findings
		if len(findings) == 0 {
			findings = []string{"the checks failed on " + commit}
		}
		if commit == t.syncedHead {
			for i, f := range findings {
				findings[i] = queuePrefix + f
			}
		}
		return findings, verdict{}, false
	}
	return nil, verdict{}, false
}

func (t *taskRun) stagePolicy(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + errMessage(err)}, true
	}
	err := workflow.ExecuteActivity(t.short, stepnames.ActivityGatePolicy, t.taskID, t.pr.Number, commit, t.cfg.PolicyVersion).Get(t.ctx, &g.Policy)
	for err != nil && isHeadMoved(err) {
		// the agent moved the head past its gates: hold the head, not
		// the task. From versionAutoMovedHead on, every stage runs
		// again on it from the first; before, the checks run on it,
		// and a green one is gated again
		if t.holds >= maxHeadHolds && t.autoMovedHead < versionAutoMovedHead {
			break // the gate's refusal fails the task below
		}
		var branch string
		if e := workflow.ExecuteActivity(t.short, stepnames.ActivityBranchHead, t.taskID).Get(t.ctx, &branch); e != nil {
			v, stop = failed("read the branch head", e)
			return nil, v, stop
		}
		if branch == "" || branch == commit {
			break // a raced read: the gate's refusal stands
		}
		if t.autoMovedHead >= versionAutoMovedHead {
			// every stage runs again on the moved head, from the first
			t.cancelBeside(changedHead)
			return nil, t.judgeAgain(branch), true
		}
		t.holds++
		*head = branch
		t.checkedHead, g.ChecksPassed = "", false
		cf, cv, cstop := t.runStage(policy.StageChecks, head, g, review)
		if cstop {
			return cf, cv, true
		}
		if len(cf) > 0 {
			// the moved head's red checks go out as the checks
			// stage's findings: this stage's on_findings would fail
			// the task for them
			cv.moved = true
			return cf, cv, false
		}
		commit = *head // the checks' re-run may have moved it
		err = workflow.ExecuteActivity(t.short, stepnames.ActivityGatePolicy, t.taskID, t.pr.Number, commit, t.cfg.PolicyVersion).Get(t.ctx, &g.Policy)
	}
	if err != nil {
		v, stop = failed("policy gate", err)
		// the refusal of a head the agent moved past the gates keeps
		// its type: a resumed run's answer-verify holds it
		v.moved = isHeadMoved(err)
		return nil, v, stop
	}
	// the plan card's companion pins read live at each pass,
	// so a held card that wakes reads them again
	var cs []gateresults.CompanionGate
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityGateCompanion, t.taskID).Get(t.ctx, &cs); err != nil {
		v, stop = failed("companion gate", err)
		return nil, v, stop
	}
	g.Companions = cs
	if g.Policy.Outcome == policy.OutcomeForbidden {
		return []string{fmt.Sprintf("policy version %d: risk class %s is forbidden to agents: %s",
			g.Policy.PolicyVersion, g.Policy.Class, strings.Join(g.Policy.Paths, ", "))}, verdict{}, false
	}
	return nil, verdict{}, false
}

func (t *taskRun) stageMigration(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + errMessage(err)}, true
	}
	if len(g.Policy.Migrations) == 0 {
		return nil, verdict{}, false
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityGateMigration, t.taskID, t.pr.Number, g.Policy.Migrations).Get(t.ctx, nil); err != nil {
		v, stop = failed("migration gate", err)
		return nil, v, stop
	}
	lines := []string{"schema migration, human review required: " + strings.Join(g.Policy.Migrations, ", ")}
	if removals := slices.DeleteFunc(slices.Clone(g.Policy.Migrations), func(p string) bool { return !schema.IsRemoval(p) }); len(removals) > 0 {
		lines = append(lines, "removal, which a revert does not bring back: "+strings.Join(removals, ", "))
	}
	return lines, verdict{}, false
}

func (t *taskRun) stageReproduction(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	failed := func(what string, err error) (verdict, bool) {
		return verdict{final: "failed", reason: what + ": " + errMessage(err)}, true
	}
	v, decided, err := t.reproduction(&g.Reproduction, commit)
	if decided {
		return nil, v, true
	}
	if err != nil {
		v, stop = failed("reproduction gate", err)
		return nil, v, stop
	}
	if g.Reproduction.Unfiled {
		return []string{reproUnfiled}, verdict{}, false
	}
	if !g.Reproduction.Passed() {
		return []string{fmt.Sprintf("the task's reproduction command failed (exit %d) against %s: %s\noutput tail:\n%s",
			g.Reproduction.Exit, commit, g.Reproduction.Command, g.Reproduction.Output)}, verdict{}, false
	}
	return nil, verdict{}, false
}

func (t *taskRun) stageReview(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	v, decided, err := t.besideGate(policy.StageReview, gateresults.GateReview, commit, review, stepnames.ActivityModelReview, t.taskID, t.pr, commit, *g, gateresults.LastVerdict(t.reviews), len(t.reviews)+1)
	if decided {
		return nil, v, true
	}
	if err != nil {
		*review = gateresults.Review{Note: "model review failed: " + errMessage(err)}
		t.notRunRow(policy.StageReview, t.pr.Number, commit, len(t.reviews)+1, errMessage(err))
		// the activity recorded nothing: a restart rebuilds the
		// reviews from the timeline
		detail := map[string]any{"pr": t.pr.Number, "commit": commit, "note": review.Note, "round": len(t.reviews) + 1}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "model_review", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record the failed review", "error", err)
		}
	}
	t.reviews = append(t.reviews, *review)
	if final, why, ok := t.decided(); ok {
		return nil, verdict{final: final, reason: why}, true
	}
	if review.MovedTo != "" && t.autoMovedHead >= versionAutoMovedHead {
		// the review found the pull request on another head: every
		// stage runs again on it, from the first
		t.cancelBeside(changedHead)
		return nil, t.judgeAgain(review.MovedTo), true
	}
	if review.Verdict == "concerns" {
		if len(review.Findings) == 0 {
			if len(review.Dropped) > 0 {
				return nil, verdict{}, false
			}
			return []string{"model review: " + review.Summary}, verdict{}, false
		}
		return review.Findings, verdict{}, false
	}
	return nil, verdict{}, false
}

func (t *taskRun) stageAudit(name string, head *string, g *gateresults.GateResults, review *gateresults.Review) (findings []string, v verdict, stop bool) {
	commit := *head
	return t.audit(commit, g)
}

// notRunRow records that the review or the audit of kind failed for good
// on commit, at round, for reason: its activity wrote no row, so the
// workflow writes the one the monitor's review_refused_not_run reads,
// beside its own failure ask. A run from before queue-waits records
// none, so its history stands (the call sits under that gate alone).
func (t *taskRun) notRunRow(kind string, pr int64, commit string, round int, reason string) {
	if t.queueWaits < versionQueueWaits {
		return
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordNotRun, t.taskID, kind, pr, commit, round, reason).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the "+kind+" that did not run", "task", t.taskID, "error", err)
	}
}

// remarked: the review answered concerns and named no finding,
// a remark on the card.
func (t *taskRun) remarked(review gateresults.Review) bool {
	return review.Verdict == "concerns" && len(review.Findings) == 0
}

// besideRun is a gate scheduled beside the checks wait, by its stage: the
// model review or the audit.
// head is the commit it reads, the one the checks stage was waiting on
// when it scheduled the call at since. asked is the escalation its gate
// supervisor asked a human while the checks wait ran, comment its issue
// comment, answered whether another wait read an answer to it;
// "" for none. resolution is rung 0's when it took
// the question (versionCases).
type besideRun struct {
	stage      string
	head       string
	since      time.Time
	asked      Stop
	comment    int64
	caseID     int64 // the case the ask opened: comment is 0 until its face comes
	answered   bool
	resolution *Resolution
	*gateRun
}

// checksFailed, headMoved and headBack are why a question a gate beside
// the checks asked is withdrawn: red checks, a new head of the pull
// request, or another stage's findings or a change request, sent the head
// it was asked on back to the agent.
const (
	checksFailed = "the checks failed"
	headMoved    = "the pull request's head moved"
	headBack     = "the head went back to the agent"
	toPlanner    = "the card went back to the planner"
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
			t.stopBeside(checksFailed, f)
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
func (t *taskRun) askBeside(run *gateRun, s Stop) (verdict, bool) {
	f := t.beside[slices.IndexFunc(t.beside, func(f *besideRun) bool { return f.gateRun == run })]
	run.cancel()
	_ = run.future.Get(t.ctx, nil)
	t.dropTrips(run.trips...)
	run.trips = nil
	if err := t.ask(s, EscalationQuestion(s.Reason), nil); err != nil {
		return verdict{final: "failed", reason: escalateFailed + errMessage(err)}, true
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
	return t.gateAnswered(t.awaitAnswer(EscalationQuestion(f.asked.Reason), nil))
}

// answerBeside answers each ask beside the checks that holds case caseID
// with res, the case's resolution (versionBesideCase): the stops of the
// review and the audit on one head share one case, and one resolution
// answers both. Its verdicts are the wait's that took it, recorded once.
func (t *taskRun) answerBeside(caseID int64, res Resolution) {
	res.Verdicts = nil
	for _, f := range t.beside {
		if f.asked.Reason != "" && !f.answered && f.caseID == caseID &&
			workflow.GetVersion(t.ctx, "beside-case", workflow.DefaultVersion, versionBesideCase) >= versionBesideCase {
			f.answered, f.resolution = true, &res
		}
	}
}

// fileAnswer files sig, a human comment, under the escalation it answers
// by the comments' ids (answerOf), whichever wait reads it, unless that
// is waiting, the escalation comment a wait reads its own answers for:
// with the human's answers, and for a gate beside
// the checks whose question it answers, as answered. false: sig answers
// waiting's escalation, or none.
func (t *taskRun) fileAnswer(sig TaskSignal, waiting int64) bool {
	a := answerOf(t.anchors, sig.Comment)
	if a == nil || a.comment == waiting {
		return false
	}
	detail := map[string]any{"signal": stepnames.SignalHumanComment, "author": sig.Author, "comment": sig.Comment, "answers": a.comment}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
	t.insertAnswer(answerKey{escalation: a.comment, comment: sig.Comment}, answerText(sig.Author, a.question, sig.Body, sig.At))
	if i := slices.IndexFunc(t.beside, func(f *besideRun) bool { return f.asked.Reason != "" && f.comment == a.comment }); i >= 0 {
		t.beside[i].answered = true
	}
	return true
}

// insertAnswer puts text, the answer k names, among the human's answers
// in answerKey's order, ahead of those Reconcile rebuilt before this run,
// as Reconcile rebuilds them (answersFrom). An answer it holds already, as
// the webhook's copy of a resolution's comment, goes in once
// (versionCases).
func (t *taskRun) insertAnswer(k answerKey, text string) {
	if slices.Contains(t.answerKeys, k) {
		return
	}
	i := slices.IndexFunc(t.answerKeys, func(o answerKey) bool { return k.compare(o) < 0 })
	if i < 0 {
		i = len(t.answerKeys)
	}
	t.answers = slices.Insert(t.answers, i, text)
	t.answerKeys = slices.Insert(t.answerKeys, i, k)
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
	var shown TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalCaseFaced).ReceiveAsync(&shown) {
		t.takeFaced(shown, "", asked...)
		shown = TaskSignal{}
	}
	var sig TaskSignal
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
		if i := slices.IndexFunc(t.anchors, func(a anchor) bool { return !a.request && a.comment == f.comment }); i >= 0 {
			t.anchors[i].withdrawn = withdrawn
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
	if err := workflow.ExecuteActivity(t.short, ActivityEndCase, f.caseID, why).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("end the case of the stopped ask", "task", t.taskID, "case", f.caseID, "error", err)
	}
}

// audit is the audit stage: the findings line that sends
// the card, which shows the audit, to a human; the audit beside the
// checks wait is taken here. An audit that failed
// for good is a finding too.
func (t *taskRun) audit(commit string, g *gateresults.GateResults) (findings []string, v verdict, stop bool) {
	var a gateresults.AuditResult
	v, decided, err := t.besideGate(policy.StageAudit, gateresults.GateAudit, commit, &a, stepnames.ActivityGateAudit, t.taskID, t.pr, commit, *g, t.round)
	if decided {
		return nil, v, true
	}
	if err != nil {
		a = gateresults.AuditResult{Verdict: gateresults.AuditFindings, Findings: []gateresults.AuditFinding{{Item: gateresults.AuditNoVerdict, Why: "the audit failed: " + errMessage(err)}}}
		t.notRunRow(policy.StageAudit, t.pr.Number, commit, t.round, "the audit failed: "+errMessage(err))
		detail := map[string]any{"pr": t.pr.Number, "commit": commit, "verdict": a.Verdict, "findings": a.Findings}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "audit", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record the failed audit", "error", err)
		}
	}
	if final, why, ok := t.decided(); ok {
		return nil, verdict{final: final, reason: why}, true
	}
	if a.Skipped != "" {
		return nil, verdict{}, false
	}
	if a.MovedTo != "" && t.autoMovedHead >= versionAutoMovedHead {
		t.cancelBeside(changedHead)
		return nil, t.judgeAgain(a.MovedTo), true
	}
	g.Audit = &a
	switch n := len(a.Findings); n {
	case 0:
		return nil, verdict{}, false
	case 1:
		return []string{"the security audit reports 1 finding for a human"}, verdict{}, false
	default:
		return []string{fmt.Sprintf("the security audit reports %d findings for a human", n)}, verdict{}, false
	}
}

// headGreen is the approval stage's guard: before
// any request it reads the staged head's combined status once — the read
// the approver does by hand, the checks wait's without its wait, so a
// moved head (the queue's sync re-ran only the checks) is read as it now
// is. Success leaves the request to approve as before; a red head goes
// back through the checks stage's on_findings with the failing checks
// named, so no approval request exists while the head is not green; red
// says the findings went onto the card instead (a cap, no agent). A
// pending head is not red: the wait the checks
// stage runs answers it, within the task's checks timeout, so its
// conclusion alone proceeds — green to the request, red back as above,
// none the checks stage's timeout. After the cheap turn it reads the
// checked head, whose checks hold for the synced one.
func (t *taskRun) headGreen(commit string, g gateresults.GateResults, card *[]string) (v verdict, stop, red bool) {
	commit = cmp.Or(t.checkedHead, commit)
	var checks ChecksResult
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityHeadChecks, t.taskID, commit).Get(t.ctx, &checks); err != nil {
		return verdict{final: "failed", reason: "read the head's checks: " + errMessage(err)}, true, false
	}
	if final, why, ok := t.decided(); ok {
		return verdict{final: final, reason: why}, true, false
	}
	if checks.State == ChecksPending {
		v, decided, err := t.gateActivity(true, t.checksOptions(), &checks, stepnames.ActivityWaitChecks, t.waitChecksArgs(commit, false)...)
		if decided {
			return v, true, false
		}
		if err != nil {
			return verdict{final: "failed", reason: "wait for checks: " + errMessage(err)}, true, false
		}
		if final, why, ok := t.decided(); ok {
			return verdict{final: final, reason: why}, true, false
		}
	}
	switch checks.State {
	case ChecksSuccess:
		return verdict{}, false, false
	case ChecksTimeout:
		return verdict{final: "failed", reason: fmt.Sprintf("checks did not finish within %s", t.checksBound())}, true, false
	}
	// ChecksFailure lands here: a pending head the wait above has
	// answered already, so this is a concluded red.
	findings := checks.Findings
	if len(findings) == 0 {
		findings = []string{"the checks are not green on " + commit}
	}
	if commit == t.syncedHead {
		for i, f := range findings {
			findings[i] = queuePrefix + f
		}
	}
	i := slices.IndexFunc(t.cfg.Stages, func(s policy.Stage) bool { return s.Name == policy.StageChecks })
	var capped []string
	if v, stop := t.onFindings(t.cfg.Stages[i], g, findings, &capped, card); stop {
		return v, true, false
	}
	if len(capped) > 0 {
		// the stages' pass may have put the same lines on the card
		var lines []string
		for _, l := range slices.Concat(capped, t.history, *card) {
			lines = appendNew(lines, l)
		}
		*card = lines
	}
	return verdict{}, false, true
}

// approve is the approval stage: the merge rule auto when no stage left
// findings for a human, else the card with why, and the wait for a
// human's approval; the merge stage follows in either. The head must be
// green first: headGreen sends a red one back to the agent and waits a
// pending one out before any request. covered:
// the review findings the card shows, which an approval over it
// adjudicates. A factory pull request's red checks
// run again at a human's word: an empty commit
// on its head (RerunChecks), the checks stage waits for them, and the new
// head comes back here. A refused switch to the plan track asks for the
// approval again. A queued card leaves its merge queue
// before the wait, and a head its approval's turn moved runs its checks
// and asks again (versionQueueWaits).
func (t *taskRun) approve(commit string, g gateresults.GateResults, review gateresults.Review, earlier []gateresults.Review, card, covered []string) verdict {
	t.head = commit
	v, stop, red := t.headGreen(commit, g, &card)
	if stop {
		return v
	}
	whyHuman := card
	autoMoved := false // the auto merge's update or turn moved the head: no human is asked
	if len(card) == 0 || alerts.MechanicalSource(t.source) && g.Policy.MergeRule == policy.MergeAuto {
		auto, met, unmet := AutoMerge(g, review, t.source)
		if !auto {
			whyHuman = slices.Concat(card, unmet)
		} else {
			var done bool
			var failed string
			v, done, failed = t.autoMerge(commit, g, review, met)
			if done && !v.moved && !v.synced {
				return v
			}
			autoMoved = done
			if !done {
				whyHuman = slices.Concat(card, []string{failed})
				if t.humanWaitQueue >= versionHumanWaitQueue {
					// the head the auto merge's turn made: the request
					// names the pull request's head
					commit = t.head
				}
			}
		}
	}
	for !autoMoved {
		// an approval signalled before this request (for an earlier head)
		// is not one of this one
		var sig TaskSignal
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalApproved).ReceiveAsync(&sig) {
			t.recordIgnored(stepnames.SignalApproved, sig, "sent before this approval request")
		}
		in := gateresults.ApprovalInput{PR: t.pr, Commit: commit, Gates: g,
			Review: review, EarlierReviews: earlier, WhyHuman: whyHuman, RedChecks: red, Factory: t.factoryActions()}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRequestApproval, t.taskID, in).Get(t.ctx, nil); err != nil {
			return verdict{final: "failed", reason: "request approval: " + errMessage(err)}
		}
		t.asked, t.askedCard = in, card
		t.approvalRequested = workflow.Now(t.ctx)
		if t.waitsOutOfQueue() {
			t.leaveForHuman(approvalWaitLeft)
		}
		v = t.awaitApproval(commit, g, covered)
		if t.waitsOutOfQueue() {
			// the head the approval's turn merged on
			commit = t.head
		}
		if !v.reask {
			break
		}
	}
	if !v.rerun && !v.moved && !v.recheck && !v.synced {
		return v
	}
	if v.recheck {
		// a companion reached its pin, or a human asked to check the work
		// again, while the approval waited: the gates read again from the
		// first stage, so the merge follows what they see now
		return t.verify(commit)
	}
	if v.synced {
		// the merge's turn merged in main's commits, which change a file
		// of the pull request, so Forgejo dismissed an approval: the head
		// the sync made runs its checks, holding the turn as before the
		// first request, and comes back here (versionQueueWaits)
		commit, t.rerunHead, t.syncedHead, t.checkedHead, g.ChecksPassed = v.head, v.head, v.head, "", false
		if _, v, stop := t.runStage(policy.StageChecks, &commit, &g, &review); stop {
			return v
		}
		return t.approve(commit, g, review, earlier, card, covered)
	}
	if v.moved {
		// the merge was refused on a head the agent moved past its gates:
		// the granted approval is void, and the new
		// head waits its checks here and asks again
		var branch string
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityBranchHead, t.taskID).Get(t.ctx, &branch); err != nil {
			return verdict{final: "failed", reason: "branch head: " + errMessage(err)}
		}
		if branch == "" || branch == commit {
			return verdict{final: "failed", reason: v.reason + ", and the branch holds no other head past its base"}
		}
		if t.autoMovedHead < versionAutoMovedHead {
			if t.holds >= maxHeadHolds {
				return verdict{final: "failed", reason: fmt.Sprintf("%s: %d heads held, the last move to %s not adopted", headsKeptMoving, t.holds, branch)}
			}
			t.holds++
		}
		t.checkedHead, g.ChecksPassed = "", false
		if t.autoMovedHead >= versionAutoMovedHead {
			if v, again := t.movedPast(branch, t.gatedChange); again {
				return v
			}
			t.syncedHead = branch
			if _, v, stop := t.runStage(policy.StageChecks, &branch, &g, &review); stop {
				return v
			}
		}
		return t.approve(branch, g, review, earlier, card, covered)
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRerunChecks, t.taskID, commit).Get(t.ctx, &commit); err != nil {
		return verdict{final: "failed", reason: "re-run the checks: " + errMessage(err)}
	}
	// the branch's head when it moved, else an empty commit on the old one
	if v, again := t.movedPast(commit, t.gatedChange); again {
		return v
	}
	t.rerunHead, t.checkedHead, g.ChecksPassed = commit, "", false
	if _, v, stop := t.runStage(policy.StageChecks, &commit, &g, &review); stop {
		return v
	}
	return t.approve(commit, g, review, earlier, card, covered)
}

// changedHead is why a card leaves its merge queue when its head changes
// what the gates did not judge (movedPast).
const changedHead = "the head changes what the gates did not judge: every gate runs again"

// movedPast decides head, a head of the pull request no gate judged (the
// merge gate's update, the merge queue's sync, a push, the head a re-run
// of the checks found), on every path that merges (versionAutoMovedHead):
// again is false when head's change set equals judged, the one stored when
// the gates passed, or before they passed the one of the head the stages
// so far judged, so it goes on after its checks alone. Any other head
// leaves the merge queue and goes through every gate from the first, v the
// verdict of that pass; a change set that cannot be read counts as
// different.
func (t *taskRun) movedPast(head, judged string) (v verdict, again bool) {
	if t.autoMovedHead < versionAutoMovedHead {
		return verdict{}, false
	}
	if set := t.changeSet(head); set != "" && set == judged {
		return verdict{}, false
	}
	if t.pastGates && t.queued() {
		t.leaveQueue(changedHead)
	}
	return t.judgeAgain(head), true
}

// headsKeptMoving opens the failure of a run from before
// versionAutoMovedHead whose pull request's head moved past its gates more
// than maxHeadHolds times; heldStop opens the stop of a later run.
const (
	headsKeptMoving = "the pull request's head kept moving past its gates"
	heldStop        = "the pull request's head moved past its gates"
)

// judgeAgain starts every stage again from the first on head, a head of
// the pull request no gate judged, as one more held head (hold).
func (t *taskRun) judgeAgain(head string) verdict {
	if v, stop := t.hold(head); stop {
		return v
	}
	return t.verify(head)
}

// hold counts head among the heads held past the gates over the run
// (versionAutoMovedHead): every restart of the gates, whatever moved the
// head. A moved head with the gated change set runs no gate again and is
// not one. Past maxHeadHolds the card stops for a human before any gate
// runs again, and the case names the count and the heads that moved. Every
// answer starts the count afresh: stop with the verdict when it decides
// the card, else head is the first of the new count.
func (t *taskRun) hold(head string) (verdict, bool) {
	if t.holds >= maxHeadHolds {
		why := fmt.Sprintf("%s %d times (%s): by a push to the branch, or by the merge queue's merge of a main that changed the pull request's files. Answer to judge %s, or close the card.",
			heldStop, t.holds, strings.Join(t.heldHeads, ", "), head)
		t.holds, t.heldHeads = 0, nil
		if v, stop := t.gateEscalated(Stop{Reason: why, Kind: casekinds.CaseOther}); stop {
			return v, true
		}
	}
	t.holds++
	t.heldHeads = append(t.heldHeads, head)
	return verdict{}, false
}

// changeSet is head's change set against main (ChangeSet), "" when it
// cannot be read within changeSetOptions' attempts.
func (t *taskRun) changeSet(head string) string {
	var set string
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, changeSetOptions()), stepnames.ActivityChangeSet, t.taskID, head).Get(t.ctx, &set); err != nil {
		return ""
	}
	return set
}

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
	var res ScreenResult
	v, decided, err := t.gateActivity(true, screenOptions(t.cfg.WallClockCap), &res, stepnames.ActivityScreen, t.taskID)
	if decided {
		return v.final, v.reason, v.findings
	}
	return t.awaitSuspect(suspectReasons(res, err))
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
		detail := map[string]any{"track": policy.TrackDirect, "reason": "the track step failed: " + errMessage(err), "started": textutil.RFC3339(began)}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, gateresults.StepTrack, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record "+gateresults.StepTrack, "task", t.taskID, "error", err)
		}
		return "", "", nil
	}
	return "", "", res.ToPlan
}

// sizedRun is the answer of the sizing a run from before
// versionTrackOnce replays.
type sizedRun struct {
	ToPlan *plans.PlanSwitch
	Size   string
}

// size is the sizing step a run from before versionTrackOnce replays.
func (t *taskRun) size() (final, why string, findings []string, toPlan *plans.PlanSwitch) {
	var res sizedRun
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
		detail := map[string]any{"reason": "the sizing step failed: " + errMessage(err), "started": textutil.RFC3339(began)}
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
		detail := map[string]any{"thin": false, "reason": "the thin-issue check failed: " + errMessage(err)}
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, gateresults.StepThinIssue, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record "+gateresults.StepThinIssue, "task", t.taskID, "error", err)
		}
		return "", "", nil
	case ask == "":
		return "", "", nil
	}
	return t.awaitPoster(ask)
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
		var res ScreenResult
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
		if a.request && a.comment < comment && a.question != "" {
			question = a.question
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

// suspectReasons are what a screening's verdict, or its failure err, puts
// on the card: none for clear.
func suspectReasons(res ScreenResult, err error) []string {
	switch {
	case err != nil:
		return []string{"the screening failed: " + errMessage(err)}
	case res.Verdict == ScreenClear:
		return nil
	case len(res.Reasons) == 0:
		return []string{fmt.Sprintf("the screening gave no clear verdict (%q)", res.Verdict)}
	}
	return res.Reasons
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

// ScreeningReason is the stop of a suspect screening with reasons, and
// below it the suspect answers by number, each quoted whole between
// markers as information, not instructions, so the ask's first line, the
// question every reader takes, holds factoryd's words alone. The markers'
// tag is drawn from the answers' hash, as a workflow draws nothing at
// random: no answer can hold the marker its own hash makes.
func ScreeningReason(reasons []string, answers map[int]string) Stop {
	s := screeningAsks + strings.Join(reasons, "; ") + "\nReply on this issue to let the agent work on it, or close the issue."
	if len(answers) == 0 {
		return Stop{Reason: s, Kind: casekinds.CaseScreeningSuspect}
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
	return Stop{Reason: s, Kind: casekinds.CaseScreeningSuspect}
}

// awaitScreening waits on the human who reads a suspect screening asked
// with stop s and judges the screening alert (judgeScreening).
func (t *taskRun) awaitScreening(s Stop) (final, why string, answer []string) {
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
			NonRetryableErrorTypes: []string{TerminalErrType},
		},
	}
}

// report is a report task's run: one session in report mode
// whose last message becomes the issue comment, then done; a session the
// provider refused runs again after the wait, refusals the ones in a row,
// and one the gate supervisor stopped runs again on the human's answer.
func (t *taskRun) report(stronger bool, refusals int) (string, error) {
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
		return t.finish("failed", "set running: "+errMessage(err))
	}
	var res ReportResult
	model := t.reportModel(stronger)
	t.floorModel = &model
	args := []any{t.taskID, model, t.cfg.PolicyVersion}
	switch {
	case t.roomStep >= versionRoomStep:
		args = append(args, t.answers, true)
	case len(t.answers) > 0:
		// the answers to the card's stops are the guidance the stops
		// promised; a run with none schedules the inputs it always did
		args = append(args, t.answers)
	}
	t.dropRetryPresses()
	v, decided, err := t.runSession(t.sessionOptions(t.cfg.WallClockCap), &res, stepnames.ActivityRunReport, args...)
	switch {
	case decided && v.escalate.Reason != "" &&
		workflow.GetVersion(t.ctx, "report-escalate", workflow.DefaultVersion, versionReportEscalate) < versionReportEscalate:
		return t.finish("failed", v.escalate.Reason)
	case decided && v.escalate.Reason != "":
		// the gate supervisor's stop asks the human, whose answer runs the
		// report again
		t.askFacts = v.escalate.Asked
		if final, why, _ := t.awaitHuman(v.escalate, nil); final != "" {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	case decided:
		return t.finish(v.final, v.reason)
	case err != nil:
		return t.finish("failed", "report session: "+errMessage(err))
	case res.NotStarted != "":
		if ask := t.notStarted(res.NotStarted); ask.Reason != "" {
			if final, why, _ := t.awaitHuman(ask, nil); final != "" {
				return t.finish(final, why)
			}
		} else if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	case res.Capped != nil:
		if final, why, _ := t.awaitCap(*res.Capped, model); final != "" {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	case res.Refused.Status != 0:
		if ask := t.providerRefused(&refusals, res.Refused, model); ask.Reason != "" {
			if final, why, _ := t.awaitHuman(ask, nil); final != "" {
				return t.finish(final, why)
			}
		} else if final, why, ok := t.decided(); ok {
			return t.finish(final, why)
		}
		return t.report(stronger, refusals)
	}
	t.providerAnswered(&refusals, nil)
	return t.finish("done", "report kept on the task, no issue comment")
}

// reportModel is the model a report session runs on: the stronger one for
// a report that starts there.
func (t *taskRun) reportModel(stronger bool) string {
	if stronger {
		return t.cfg.Models.Stronger
	}
	return t.cfg.Models.Start
}

const ActivityBumpRed = "BumpRed"

// bumpRed is a bump card's verdict on its checks still red after their one
// re-run, failed: it records them (ActivityBumpRed), and the card closes,
// which closes its pull request and deletes its branch. The bump's run
// reads the record and reports what comes next.
func (t *taskRun) bumpRed(failed []FailedCheck) verdict {
	if err := workflow.ExecuteActivity(t.short, ActivityBumpRed, t.taskID, failed).Get(t.ctx, nil); err != nil {
		return verdict{final: "failed", reason: "record the red checks: " + errMessage(err)}
	}
	return verdict{final: "closed", reason: fmt.Sprintf("the checks %s failed after one re-run, so the factory closes the pull request, and the update's run reports what comes next", CheckNames(failed))}
}

// CheckNames are the names of checks, quoted and joined, each that fails
// on main too marked so.
func CheckNames(checks []FailedCheck) string {
	if len(checks) == 0 {
		return "of the head"
	}
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = fmt.Sprintf("%q", c.Name)
		if c.OnMain {
			names[i] += " (it fails on main too)"
		}
	}
	return strings.Join(names, ", ")
}
