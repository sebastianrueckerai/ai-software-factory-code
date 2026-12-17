package taskflow

import (
	"math"
	"strconv"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// grant is what a human answer buys; only a human raises a limit: the
// starts and the agent time the card lacks for one more session's worth
// (versionRoomWindow), else one more attempt and grantTime's agent time.
func (t *taskRun) grant(u *kernel.TaskUsage) {
	if t.roomWindow >= versionRoomWindow {
		_, starts, add := cases.SessionRoom(t.cfg.MaxSessions+u.SessionsAdded()-u.Attempts, t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime,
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
func (t *taskRun) capGrant(u *kernel.TaskUsage) {
	if t.roomWindow < versionRoomWindow && u.Attempts < t.cfg.MaxSessions+u.SessionsAdded() {
		t.grantTime(u)
		return
	}
	t.grant(u)
}

// grantTime is an answer's agent time: when less than sessionWorth of
// agent time is left, the difference, so the attempt is not born at the
// cap; in whole minutes, as grant's (versionRoomWindow).
func (t *taskRun) grantTime(u *kernel.TaskUsage) {
	if left, slice := t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime, t.sessionWorth(*u); left < slice {
		add := slice - left
		if t.roomWindow >= versionRoomWindow {
			add = cases.WholeMinutes(add)
		}
		u.ExtraTime += add
	}
	t.recordUsage(*u)
}

// grantPoster is grant for an answer to an information request, up to
// MaxPosterAttempts per task.
func (t *taskRun) grantPoster(u *kernel.TaskUsage) {
	if u.PosterAttempts >= activityio.MaxPosterAttempts {
		return
	}
	u.PosterAttempts++
	t.grant(u)
}

// sessionWorth is the agent time an answer leaves the next session: the
// card's session's worth by u (EstimateTime, versionRoomWindow), else a
// quarter of the resolved agent time, never under the 5 minutes a session
// needs to start.
func (t *taskRun) sessionWorth(u kernel.TaskUsage) time.Duration {
	if t.roomWindow >= versionRoomWindow {
		return cases.EstimateTime(u.AgentTime, u.Attempts, t.cfg.WallClockCap)
	}
	return cases.AnswerSlice(t.cfg.WallClockCap)
}

// roomExtra is the raise headroom a session's window holds past the card's
// agent time left: MaxRoomSessions of its sessions' worth by u.
func (t *taskRun) roomExtra(u kernel.TaskUsage) time.Duration {
	return cases.MaxRoomSessions * t.sessionWorth(u)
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

// recordGrant records grant d the run made on by's answer, u the usage
// after it, as by's draw against the pool (versionCases), once (grantKey).
// The grant stands when the row fails, as the usage's does.
func (t *taskRun) recordGrant(by string, d policy.Draw, u kernel.TaskUsage) {
	key := GrantKey(workflow.GetInfo(t.ctx).WorkflowExecution.RunID, u)
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordGrant, t.taskID, by, d, key).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the grant's draw", "task", t.taskID, "error", err)
	}
}

// recordAuditDraw records grant d, which no writer's answer bought (the
// audit's gap verdict at a cap), u the usage after it, as the factory's
// own draw, rung 0 against the pool (versionAuditDraw), once (grantKey).
// The grant stands when the row fails, as the usage's does; a refused
// draw (an empty pool) returns false: it buys nothing and the card asks
// a human.
func (t *taskRun) recordAuditDraw(d policy.Draw, u kernel.TaskUsage) bool {
	key := GrantKey(workflow.GetInfo(t.ctx).WorkflowExecution.RunID, u)
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityAuditDraw, t.taskID, d, key).Get(t.ctx, nil); err != nil {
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
func (t *taskRun) recordAgentDraw(by string, d policy.Draw, u kernel.TaskUsage) bool {
	key := GrantKey(workflow.GetInfo(t.ctx).WorkflowExecution.RunID, u)
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityAgentDraw, t.taskID, by, d, key).Get(t.ctx, nil); err != nil {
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
func GrantKey(runID string, u kernel.TaskUsage) string {
	return kernel.IdentityKey(kernel.EventCardExtended, runID, strconv.Itoa(u.ExtraAttempts), u.ExtraTime.String())
}

// recordUsage puts the usage on the task row for the next run; the row is
// bookkeeping, so a failure (the workflow cancelled mid-retry) is logged,
// not the task's end.
func (t *taskRun) recordUsage(u kernel.TaskUsage) {
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordUsage, t.taskID, u).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record usage", "task", t.taskID, "error", err)
	}
}

// readUsage reads the caps the task's row holds (ActivityReadUsage): the
// answer wake reloads them, so a raise the console's Extend made while the
// card waited survives the wake's own grant. A
// failure keeps the usage the run holds.
func (t *taskRun) readUsage(held kernel.TaskUsage) kernel.TaskUsage {
	var u kernel.TaskUsage
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityReadUsage, t.taskID).Get(t.ctx, &u); err != nil {
		workflow.GetLogger(t.ctx).Warn("read usage", "task", t.taskID, "error", err)
		return held
	}
	return u
}

// readRaise takes the console's raises from the row into u:
// the sessions and agent time an Extend
// added, which the workflow never writes, so the row's numbers are the
// truth and the rest of u stays the run's own.
func (t *taskRun) readRaise(u *kernel.TaskUsage) {
	row := t.readUsage(*u)
	u.RaisedSessions, u.RaisedTime = row.RaisedSessions, row.RaisedTime
}

// capStop is the stop of a card the cap of decision stopped with reason and
// only a human ends.
func capStop(decision, reason string) cases.Stop {
	return cases.Stop{Reason: reason, Kind: money.CapKind(decision)}
}

// capWaitStop is the stop of a card a cap of decision stopped, whose wait
// ends on its own when the cap's period turns (CapWaitReason).
func capWaitStop(decision, reason string) cases.Stop {
	return cases.Stop{Reason: reason, Kind: money.CapKind(decision), Facts: map[string]any{money.FactCapResumes: decision}}
}

// CapRefusalReason is a card's escalation of cap refusal c: a wait that
// ends on its own at the turn of its period says when (CapWaitReason), one
// only a human ends asks (money.CapRefused).
func CapRefusalReason(c plans.CapRefusal) cases.Stop {
	until := money.CapTurn(c.Decision, c.At)
	s := capStop(c.Decision, money.CapRefused(c.Refusal))
	if !until.IsZero() {
		s = capWaitStop(c.Decision, money.CapWaitReason(c.Decision, money.CapGateway(c.Decision), c.Reason, until))
	}
	s.Facts[cases.FactCapAtCall] = true
	return s
}

// capAsk is the question about cap refusal c of a session on model and
// the wait that ends on its own (nil: only a human ends it). An empty
// reason asks nothing: the cap's period turned, or the check before the ask (CapResume with RefusedAt), which drops the policy loads
// signalled before it (drainLoads), finds the cap lifted by a version the
// refusal came before; a check that fails asks. That check also says when
// the version in force binds at the gateway, which brings the wait's
// first check soon (settles).
func (t *taskRun) capAsk(c plans.CapRefusal, model string) (s cases.Stop, w *capWait) {
	until := t.capUntil(c)
	if until.IsZero() {
		return CapRefusalReason(c), nil
	}
	if !workflow.Now(t.ctx).Before(until) {
		return cases.Stop{}, nil
	}
	w = &capWait{until: until, model: model, decision: c.Decision}
	t.drainLoads()
	var res activityio.CapResumed
	in := activityio.CapCheck{TaskID: t.taskID, Model: model, Decision: c.Decision, RefusedAt: c.At}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityCapResume, in).Get(t.ctx, &res); err != nil {
		workflow.GetLogger(t.ctx).Warn("cap check before the ask", "task", t.taskID, "cap", c.Decision, "error", err)
	} else if res.Resume {
		return cases.Stop{}, nil
	}
	w.settles = res.Settles
	return CapRefusalReason(c), w
}

// awaitCap escalates a session the gateway refused at cap c, unless
// capAsk asks nothing, and waits for a human or the wait's own end.
func (t *taskRun) awaitCap(c plans.CapRefusal, model string) (final, why string, answer []string) {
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
func (t *taskRun) awaitCapWait(s cases.Stop, w *capWait) (final, why string, answer []string) {
	if !workflow.Now(t.ctx).Before(w.until) {
		return "", "", nil
	}
	return t.awaitHumanUntil(s, nil, w)
}

// capUntil is when cap refusal c resets on its own, at the turn of its
// period: the UTC day's at the day cap, the UTC month's at the month's and
// the project's.
func (t *taskRun) capUntil(c plans.CapRefusal) time.Time {
	return money.CapTurn(c.Decision, c.At)
}

// drainLoads drops the policy loads signalled so far, right before a read
// of the cap in force: the wait that follows the read
// wakes on later ones alone.
func (t *taskRun) drainLoads() {
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalPolicyLoaded).ReceiveAsync(nil) {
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
	words kernel.Moments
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
	opts := workflow.WithActivityOptions(d.ctx, FinishOptions())
	d.next = workflow.ExecuteActivity(opts, stepnames.ActivityCapResume, activityio.CapCheck{TaskID: d.t.taskID, Model: d.model, Decision: d.decision, Turned: d.turned})
}

// resumed reads check f: whether it ends the wait. One that failed waits
// on; settles becomes the check's, set when it found the version in force
// not yet binding at the gateway.
func (d *capWait) resumed(f workflow.Future) bool {
	var res activityio.CapResumed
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
	sel.AddReceive(workflow.GetSignalChannel(d.ctx, stepnames.SignalPolicyLoaded), func(c workflow.ReceiveChannel, _ bool) {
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
	o := money.CapOpenings[d.decision]
	switch {
	case d.why != "":
		return d.why
	case d.turned:
		return "the UTC " + o.Period + " turned"
	}
	return "the " + o.Name + " no longer binds a session"
}

func (d *capWait) said() kernel.Moments { return d.words }

// stop cancels the wait's timer and its running check.
func (d *capWait) stop() {
	if d != nil && d.cancel != nil {
		d.cancel()
	}
}
