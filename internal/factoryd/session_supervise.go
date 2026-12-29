package factoryd

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// loopNudges delivered nudges with no new file content in between end
// the session.
const loopNudges = 3

// Supervisor watches one live session (architecture 6.6). The runner feeds
// every harness event through Event and a ticker through Tick, always
// stamped with factoryd's clock, never the worker's. A trip is sticky
// until Resume (the supervisor model answered continue).
type Supervisor struct {
	cfg      SupervisorConfig
	deadline time.Time
	anchor   time.Time // the task's start: check-ins count from it
	checkAt  time.Time // the next check-in; zero = none
	lastSeen time.Time
	// open are the tool calls the harness reported running and not yet
	// ended, by call id
	open map[string]openCall
	// step is the start of the model step in flight, zero for none;
	// streamedAt its stream's last sign of life (Alive), zero for none, and
	// arguments that the sign was a tool call's arguments beginning
	step, streamedAt time.Time
	arguments        bool
	// turnEnded: a model step finished on "stop" and the next has not
	// started; the scheduled check-in and the cheap cap wait it out,
	// guidance there has no agent to take
	turnEnded bool

	sinceChange int
	traces      *traceDetectors
	findings    []string
	tripped     *sessionfacts.Trip
	// messaged: a supervisor's message was delivered (at messagedAt) and
	// no file written since; the next detector trip is stuck (the stuck
	// rule). messagedOnce: a message was delivered in this session.
	messaged, messagedOnce bool
	messagedAt             time.Time
	// answeredAt is the supervisor's last answer (a message, a continue, a
	// climb): it covers what the pod did before it
	answeredAt time.Time
	// nudges are the nudges delivered since the last new file content;
	// seen is the content the session wrote, by newContent's key
	nudges []Nudge
	seen   map[string]bool

	// no_write's anchor: the last write, or its last continue
	noWriteFrom time.Time
	// started is the session's start; pushed, that it pushed; checked, the
	// run time of its ended checks (the cheap cap)
	started time.Time
	pushed  bool
	checked time.Duration

	spendTripped bool

	work sessionWork
}

// sessionWork is what a session's work measured, which the finding of a
// report session that filed nothing reads: the distinct paths a report
// session read, in order, the time and the result bytes of its tool calls,
// how its last model step ended, the session's agent time, and its model
// steps, those cut at their output limit among them.
type sessionWork struct {
	reads       []string
	toolTime    time.Duration
	toolBytes   int
	last        stepEnd
	ran         time.Duration
	steps, cuts int
}

// stepEnd is how a model step ended: its finish reason, "length" for a
// cut at its output limit, and its output tokens, the reasoning among them.
type stepEnd struct {
	finish            string
	output, reasoning int
}

// cut is the cause a step cut at its output limit leads with, "" for
// another end.
func (e stepEnd) cut() string {
	if e.finish != "length" {
		return ""
	}
	return fmt.Sprintf("its last finished model step was cut at its output limit after %d output tokens (%d of them reasoning); then ", e.output, e.reasoning)
}

// openCall is a tool call the harness reported running: since when, by
// factoryd's clock, and which tool.
type openCall struct {
	at    time.Time
	tool  string
	bound time.Duration
	check bool // a run of the check (Supervisor.check)
}

// NewSupervisor starts watching a session at now; taskStarted anchors the
// wall-clock cap (the agent time earlier sessions used lies before now),
// so resumed sessions share the first session's cap and its check-in times.
func NewSupervisor(cfg SupervisorConfig, taskStarted, now time.Time) (*Supervisor, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	cfg = cfg.withDefaults()
	s := &Supervisor{cfg: cfg, deadline: taskStarted.Add(cfg.WallClockCap), anchor: taskStarted,
		lastSeen: now, open: map[string]openCall{}, traces: newTraceDetectors(cfg), noWriteFrom: now, seen: map[string]bool{}, started: now}
	s.scheduleCheckIn(now.Add(checkInQuiet - 1))
	return s, nil
}

// checkInQuiet: no check-in in a session's first minutes; the session has
// barely begun.
const checkInQuiet = 10 * time.Minute

// scheduleCheckIn sets the next check-in to the first interval after t.
func (s *Supervisor) scheduleCheckIn(t time.Time) {
	if s.cfg.CheckIn <= 0 {
		return
	}
	s.checkAt = s.anchor.Add((t.Sub(s.anchor)/s.cfg.CheckIn + 1) * s.cfg.CheckIn)
}

// checkIn trips the scheduled check-in once it is due and no step is in
// flight: a model step or a tool call still running shows nothing of its
// outcome yet, so the check-in waits for its end. A tool call past its
// bound, or a model step whose stream went quiet, no longer holds it. The
// turn's end holds it too: the last model step finished on "stop", so the
// guidance has no agent to take, and the check-in stays due until the
// next model step starts.
func (s *Supervisor) checkIn(now time.Time) *sessionfacts.Trip {
	if s.checkAt.IsZero() || now.Before(s.checkAt) || s.inFlight(now) || s.turnEnded {
		return nil
	}
	s.scheduleCheckIn(now)
	return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripCheckIn, Detail: "scheduled check-in, no detector tripped"})
}

// Event observes one harness event. A nil return means the session may run on.
func (s *Supervisor) Event(ev harness.Event, at time.Time) *sessionfacts.Trip {
	if s.tripped != nil {
		return s.tripped
	}
	s.lastSeen = at
	// a call's start says the harness works, no more: no agent event, so
	// it moves no detector but the stall
	switch ev.Kind {
	case harness.EventToolRunning:
		if id := detailString(ev, "call_id"); id != "" {
			args, _ := ev.Detail["args"].(map[string]any)
			command, _ := args["command"].(string)
			s.open[id] = openCall{at: at, tool: detailString(ev, "tool"), bound: s.cfg.OpenCallBound, check: s.check(detailString(ev, "tool"), command)}
		}
		s.arguments = false
		return s.limits(at)
	case harness.EventModelRunning:
		s.step, s.streamedAt, s.arguments, s.turnEnded = at, time.Time{}, false, false
		return s.limits(at)
	case harness.EventModelCall:
		s.step = time.Time{}
		s.work.last = modelEnd(ev)
		s.turnEnded = s.work.last.finish == "stop"
		s.work.steps++
		if s.work.last.cut() != "" {
			s.work.cuts++
		}
	}
	if id := detailString(ev, "call_id"); id != "" {
		delete(s.open, id)
	}
	if ev.Kind == harness.EventCommand && s.check(detailString(ev, "tool"), detailString(ev, "command")) {
		s.checked += commandDuration(ev)
	}
	s.noteFinding(ev)
	s.noteRead(ev)
	// the session's own end push is the push that counts: an interim
	// push of the work in progress (detail wip) leaves the cheap cap
	// and the no-push spend line armed — the work is on the branch, but
	// the session has not finished
	if ev.Kind == harness.EventPushed && !detailBool(ev, "wip") {
		s.pushed = true
	}
	// a file written through a shell shows only as a changed diff
	write := ev.Kind == harness.EventFileChange || s.traces.diffMoved(ev)
	// the pod runs on during a check-in and its lines wait in the stream:
	// what it did before the answer, by its own clock, counts for no
	// detector, but a write or a passing check is progress whenever it was
	// made, and a checkpoint still sets the diff's baseline
	if podBefore(ev, s.answeredAt) && !write {
		switch {
		case ev.Kind == harness.EventCheckpoint:
			s.traces.checkpoint(ev)
		case ev.Kind == harness.EventCommand:
			if exit, ok := detailInt(ev, "exit"); ok && exit == 0 {
				s.traces.passed(detailString(ev, "command"))
			}
		}
		return s.limits(at)
	}
	switch {
	case ev.Kind == harness.EventToolCall, ev.Kind == harness.EventCommand:
		s.sinceChange++
		if ev.Kind == harness.EventCommand {
			// the command's running time is the machine's, not the agent's
			s.noWriteFrom = s.noWriteFrom.Add(commandDuration(ev))
		}
	case write:
		s.sinceChange = 0
		s.noWriteFrom = at
		if !podBefore(ev, s.messagedAt) {
			s.messaged = false // the stuck rule wants a write after the delivery
		}
		if s.newContent(ev) {
			s.nudges = nil
		}
	}
	// every detector sees every event, whichever trips
	traced := s.traces.observe(ev)
	if trip := s.limits(at); trip != nil {
		return trip
	}
	if traced != nil {
		return s.trip(traced)
	}
	if !s.cfg.ReadOnly && s.sinceChange >= s.cfg.RepetitionEvents {
		return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripRepetition, Detail: fmt.Sprintf("%d tool calls and commands without a file change", s.sinceChange)})
	}
	agent := ev.Kind == harness.EventToolCall || ev.Kind == harness.EventCommand || ev.Kind == harness.EventModelCall
	if agent && !s.cfg.ReadOnly && at.Sub(s.noWriteFrom) >= s.cfg.NoWriteAfter {
		return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripNoWrite, Detail: fmt.Sprintf("agent events for %s without a file write or edit", at.Sub(s.noWriteFrom).Round(time.Second))})
	}
	return s.checkIn(at)
}

// newContent: the write ev records content the session has not written
// before: a file change by its sha256, a moved shell diff by
// its numbers and patch. One without a hash (a file over maxHashedFile, a
// deleted file) counts as new.
func (s *Supervisor) newContent(ev harness.Event) bool {
	key := detailString(ev, "sha256")
	if ev.Kind == harness.EventCheckpoint {
		sum := sha256.Sum256([]byte(fmt.Sprint(ev.Detail["diff"]) + "\n" + detailString(ev, "patch")))
		key = "diff\x00" + hex.EncodeToString(sum[:])
	}
	if key == "" {
		return true
	}
	if s.seen[key] {
		return false
	}
	s.seen[key] = true
	return true
}

// check: a call of tool with command runs the check, as the worker's own
// run at the hand-in, which goes by the tool check, does.
func (s *Supervisor) check(tool, command string) bool {
	return s.cfg.Check != nil && (tool == "check" || s.cfg.Check(command))
}

// commandDuration is how long a command event's command ran (duration_ms).
func commandDuration(ev harness.Event) time.Duration {
	ms, _ := ev.Detail["duration_ms"].(float64)
	return time.Duration(ms) * time.Millisecond
}

// Alive takes a sign of life of the model step in flight at: its stream
// delivered, or with arguments a tool call's arguments began. It moves the
// stall detector alone: a model step is alive while its stream delivers.
func (s *Supervisor) Alive(at time.Time, arguments bool) {
	if s.tripped != nil {
		return
	}
	s.lastSeen, s.streamedAt, s.arguments = at, at, arguments
}

// Tick is the heartbeat check between (or instead of) events: it catches a
// harness that went silent, the wall-clock cap and the check-in, after the
// stall, so a step that never returns trips no_progress, not the check-in.
func (s *Supervisor) Tick(now time.Time) *sessionfacts.Trip {
	if s.tripped != nil {
		return s.tripped
	}
	if trip := s.limits(now); trip != nil {
		return trip
	}
	if silent := now.Sub(s.lastSeen); silent >= s.cfg.NoProgressAfter {
		detail := fmt.Sprintf("no harness events for %s", silent.Round(time.Second))
		// a test run is silent while it works, and a tool call's arguments
		// stream with no sign; a call open past its bound is a hung tool or
		// an end the harness lost, a quiet model step a hung stream
		if call, ok := s.overdueOpen(now); ok {
			detail += fmt.Sprintf(", a %s call open for %s", call.tool, now.Sub(call.at).Round(time.Second))
		} else if s.held(now) {
			return nil
		} else if !s.step.IsZero() {
			detail += s.quietStep(now)
		}
		return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripNoProgress, Detail: detail})
	}
	return s.checkIn(now)
}

// quietStep is what the stall measured of the model step in flight: how
// long it is open and since when its stream delivered nothing.
func (s *Supervisor) quietStep(now time.Time) string {
	open := fmt.Sprintf(", a model call open for %s", now.Sub(s.step).Round(time.Second))
	switch {
	case s.arguments:
		return open + fmt.Sprintf(" whose tool call's arguments began %s ago, past the %s that a whole answer may last", now.Sub(s.streamedAt).Round(time.Second), s.cfg.ModelCallBound)
	case s.streamedAt.IsZero():
		return open + " that streamed nothing since it started"
	}
	return open + fmt.Sprintf(" whose stream's last delta came %s ago", now.Sub(s.streamedAt).Round(time.Second))
}

// held: a step holds the stall past its window: a tool call within its
// bound, or a model step whose last sign was a tool call's arguments
// beginning, within ModelCallBound of it.
func (s *Supervisor) held(now time.Time) bool {
	for _, c := range s.open {
		if now.Sub(c.at) < c.bound {
			return true
		}
	}
	return !s.step.IsZero() && s.arguments && now.Sub(s.streamedAt) < s.cfg.ModelCallBound
}

// inFlight: a step is in flight and alive: one that holds the stall, or
// a model step that delivered within the stall's window.
func (s *Supervisor) inFlight(now time.Time) bool {
	return s.held(now) || !s.step.IsZero() && now.Sub(s.lastSeen) < s.cfg.NoProgressAfter
}

// overdueOpen is the open call past its bound that started first.
func (s *Supervisor) overdueOpen(now time.Time) (openCall, bool) {
	var oldest openCall
	ok := false
	for _, c := range s.open {
		if now.Sub(c.at) >= c.bound && (!ok || c.at.Before(oldest.at)) {
			oldest, ok = c, true
		}
	}
	return oldest, ok
}

// limits are the caps every event and tick checks: the task's wall clock,
// then the cheap rung's.
func (s *Supervisor) limits(at time.Time) *sessionfacts.Trip {
	if !at.Before(s.deadline) {
		return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripWallClock, Detail: "the task's wall-clock cap is reached"})
	}
	return s.cheapCap(at)
}

// cheapCap trips once the start rung's first attempt ran CheapCap without
// a push, the time its checks ran, ended or open, left out: the decision
// is the climb, no supervisor call. The turn's end holds it, as it holds
// the check-in: the worker's check and push run there, and no model runs
// that a stronger one could replace. A failed check starts the next model
// step, and the cap trips then when it is due.
func (s *Supervisor) cheapCap(at time.Time) *sessionfacts.Trip {
	if s.cfg.CheapCap <= 0 || s.pushed || s.turnEnded {
		return nil
	}
	ran := at.Sub(s.started) - s.checked
	for _, c := range s.open {
		if c.check {
			ran -= at.Sub(c.at)
		}
	}
	if ran < s.cfg.CheapCap {
		return nil
	}
	detail := fmt.Sprintf("the cheap model's cap of %s, its checks' run time left out, passed without a push", s.cfg.CheapCap)
	return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripCheapCap, Detail: detail, Decided: &sessionfacts.Decision{Action: sessionfacts.ActionRetryStronger, Reason: detail}})
}

// Spent trips once per session when the session's own spend passes the
// policy share of what the card had left when the session started, with
// nothing pushed (roadmap 199). A fund during the session raises budget
// and so what the card had left. A report session pushes nothing and is
// warned instead.
func (s *Supervisor) Spent(spent, budget float64) *sessionfacts.Trip {
	left := budget - s.cfg.SpentAtStart
	own := spent - s.cfg.SpentAtStart
	if s.tripped != nil || s.spendTripped || s.cfg.NoPushSpend <= 0 || s.cfg.ReadOnly || s.cfg.PriorPush || s.pushed ||
		left <= 0 || own < s.cfg.NoPushSpend*left {
		return nil
	}
	s.spendTripped = true
	return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripSpendNoPush, Detail: fmt.Sprintf("this session spent %s EUR of the %s EUR the card had left at its start (%.0f percent, the line is %.0f) and no work is pushed",
		textutil.EUR(own), textutil.EUR(left), 100*own/left, 100*s.cfg.NoPushSpend)})
}

// EndedOnCut trips a coding session that ended on a model step cut at its
// output limit, after the worker sent it on: the step's answer is lost, and
// the same session on the same model ends the same way. climb: the next
// session runs on the stronger rung from the branch; else the card asks,
// with what was measured. The decision is the trip's own, no supervisor
// call.
func (s *Supervisor) EndedOnCut(climb bool) *sessionfacts.Trip {
	if s.cfg.ReadOnly || s.tripped != nil || s.work.last.cut() == "" {
		return nil
	}
	detail := fmt.Sprintf("the session ended on a model call cut at its output limit of %d tokens; %d of its %d model calls were cut there", s.work.last.output, s.work.cuts, s.work.steps)
	d := sessionfacts.Decision{Action: sessionfacts.ActionRetryStronger, Reason: detail}
	if !climb {
		d = sessionfacts.Decision{Action: sessionfacts.ActionEscalate, Reason: textutil.Capitalize(detail) + "."}
	}
	return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripEndedOnCut, Detail: detail, Decided: &d})
}

// Climbed: the session switched to the stronger rung in place; the cheap
// cap no longer applies.
func (s *Supervisor) Climbed() { s.cfg.CheapCap = 0 }

// Lengthen moves the session's wall-clock cap out by d: a raise of the
// card's agent time the session took.
func (s *Supervisor) Lengthen(d time.Duration) { s.deadline = s.deadline.Add(d) }

// AgentAsk trips on the agent's own escalate, request_info or
// request_tool: an escalation with its question, the information request,
// the tool request with its tool and need, or the revert of a merged card; or on a person's replan or a
// human's hold with its reason. The supervisor model is not asked. The
// agent's request_cut trips undecided, for the check-in, with its reason
// and parts.
func (s *Supervisor) AgentAsk(a cases.AgentAsk) *sessionfacts.Trip {
	if s.tripped != nil {
		return s.tripped
	}
	kind, detail, action := sessionfacts.TripAgentEscalation, "the agent called escalate", sessionfacts.ActionEscalate
	switch a.Kind {
	case cases.AskInfo:
		kind, detail = sessionfacts.TripAgentInfoRequest, "the agent asked for information"
	case cases.AskTool:
		kind, detail = sessionfacts.TripAgentToolRequest, "the agent asked for a tool"
	case cases.AskRevert:
		kind, detail, action = sessionfacts.TripAgentRevert, fmt.Sprintf("the agent takes the work of #%d off main", a.Card), sessionfacts.ActionRevert
	case cases.AskReplan:
		kind, detail, action = sessionfacts.TripReplan, "a person asked for the replan", sessionfacts.ActionReplan
	case cases.AskHold:
		kind, detail, action = sessionfacts.TripHold, "a human put the card on hold", sessionfacts.ActionHold
	case cases.AskCut:
		parts := make([]string, len(a.Parts))
		for i, p := range a.Parts {
			parts[i] = fmt.Sprintf("%d. %s", i+1, sanitize.Inbound(p))
		}
		// one line: the parts are bounded already, and the reason is cut so
		// they always follow it
		why := strings.TrimSuffix(textutil.OneLine(sanitize.Inbound(a.Reason)), ".")
		return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripAgentCut, Detail: "the agent asks to cut the card: " + textutil.Truncate(why, 1000) + ". Its parts: " + strings.Join(parts, "; ")})
	case cases.AskClose:
		why := strings.TrimSuffix(textutil.OneLine(sanitize.Inbound(a.Reason)), ".")
		evidence := strings.TrimSuffix(textutil.OneLine(sanitize.Inbound(a.Evidence)), ".")
		return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripAgentClose, Detail: "the agent asks to close the card: " + textutil.Truncate(why, 1000) + ". Its evidence: " + textutil.Truncate(evidence, 1000)})
	}
	return s.trip(&sessionfacts.Trip{Kind: kind, Detail: detail, Decided: &sessionfacts.Decision{Action: action, Reason: a.ReasonText(), Choices: a.Choices, Tool: a.Tool, Need: a.Need, Merge: a.Merge, Asked: a.Facts()}})
}

// TakeNudge is the nudge the last event earned, once.
func (s *Supervisor) TakeNudge() *Nudge {
	n := s.traces.nudge
	s.traces.nudge = nil
	return n
}

// NudgeSent counts n against its repetition's nudges: only a nudge the
// session took is spent. The loopNudges-th since the last new file
// content trips loop; a report session writes no file, so its nudges never do.
func (s *Supervisor) NudgeSent(n Nudge) *sessionfacts.Trip {
	s.traces.nudged[n.key]++
	if s.cfg.ReadOnly {
		return nil
	}
	if s.nudges = append(s.nudges, n); len(s.nudges) < loopNudges {
		return nil
	}
	calls := make([]string, len(s.nudges))
	for i, n := range s.nudges {
		calls[i] = fmt.Sprintf("%s `%s` %d times", n.Tool, textutil.Truncate(n.Call, 200), n.Count)
	}
	return s.trip(&sessionfacts.Trip{Kind: sessionfacts.TripLoop, Detail: countWords[loopNudges] + " nudges without new file content in between: " + strings.Join(calls, "; "),
		Decided: &sessionfacts.Decision{Action: sessionfacts.ActionRedirect}})
}

// nudgeUndelivered trips on a nudge that did not reach the session: a
// harness without messages gets the redirect with the nudge's text, decided
// already; any other failure asks the supervisor.
func (s *Supervisor) nudgeUndelivered(n Nudge, err error) *sessionfacts.Trip {
	t := &sessionfacts.Trip{Kind: sessionfacts.TripSameCall, Key: n.key, Detail: fmt.Sprintf("%s: the same call %d times in a row, and the nudge was not delivered: %v", n.Tool, n.Count, err)}
	if errors.Is(err, harness.ErrNotSupported) {
		t.Decided = &sessionfacts.Decision{Action: sessionfacts.ActionRedirect, Guidance: n.Text()}
	}
	return s.trip(t)
}

// podBefore: the pod stamped ev before t (neither zero).
func podBefore(ev harness.Event, t time.Time) bool {
	return !t.IsZero() && !ev.Time.IsZero() && ev.Time.Before(t)
}

// Resume clears the trip after the supervisor answered (a continue, a
// climb, a message) and resets the detector that tripped; the time the
// supervisor took is not silence, and the calls the pod made before the
// answer count for no detector.
func (s *Supervisor) Resume(now time.Time) {
	switch s.tripped.Kind {
	case sessionfacts.TripRepetition:
		s.sinceChange = 0
	case sessionfacts.TripNoWrite:
		s.noWriteFrom = now
	default:
		s.traces.reset(s.tripped)
	}
	s.lastSeen, s.answeredAt = now, now
	s.tripped = nil
}

// Messaged resumes the session after the supervisor's message reached it
// and arms the stuck rule until the next write. The command detectors
// start afresh at the message; the alternation memory (contents, churn)
// does not, so a circle of writes that spans messages still trips
// flip_flop or churn, stuck (circles of writes are not
// progress; round 2's drill 4 looped for 38 minutes on the cleared
// memory).
func (s *Supervisor) Messaged(now time.Time) {
	s.Resume(now)
	s.messagedInTrip(now)
}

// messagedInTrip arms the stuck rule for a message factoryd itself
// delivered into the running session mid-trip — the interim push's
// refusal (session_wippush.go) — while the trip in hand stays for the check-in
// that is still to judge it: everything Messaged arms applies, minus
// the resume.
func (s *Supervisor) messagedInTrip(now time.Time) {
	s.sinceChange = 0
	s.noWriteFrom = now
	d := s.traces
	clear(d.runs)
	clear(d.failed)
	clear(d.calls)
	d.streakKey, d.streak = "", 0
	s.messaged, s.messagedOnce, s.messagedAt = true, true, now
}

// stuck is the stuck rule: after a delivered message, a detector trip with
// no write since, or a circle of writes (flip_flop, churn).
// Silence (no_progress: a long command) and the clock are no evidence.
func (s *Supervisor) stuck(t *sessionfacts.Trip) bool {
	switch t.Kind {
	case sessionfacts.TripCheckIn, sessionfacts.TripWallClock, sessionfacts.TripNoProgress, sessionfacts.TripSpendNoPush, sessionfacts.TripAgentCut, sessionfacts.TripAgentClose:
		return false
	case sessionfacts.TripFlipFlop, sessionfacts.TripChurn:
		return s.messagedOnce
	}
	return s.messaged
}

func (s *Supervisor) trip(t *sessionfacts.Trip) *sessionfacts.Trip {
	s.traces.nudge = nil // the trip decides; a nudge earned with it is not sent
	t.Findings = append([]string(nil), s.findings...)
	if t.Decided == nil && s.stuck(t) {
		stuck := fmt.Sprintf("stuck after the supervisor's message: %s: %s", t.Kind, t.Detail)
		t.Findings, t.Stuck = append(t.Findings, stuck), stuck
	}
	s.tripped = t
	return t
}

// noteFinding distills the event stream into the compact lines a resumed
// session (or a post-mortem) reads: what was changed and what was run.
func (s *Supervisor) noteFinding(ev harness.Event) {
	switch ev.Kind {
	case harness.EventFileChange:
		if path, ok := ev.Detail["path"].(string); ok {
			s.findings = append(s.findings, "changed "+path)
		}
	case harness.EventCommand:
		line := "ran command"
		if cmd, ok := ev.Detail["command"].(string); ok {
			line = "ran `" + CommandLine(cmd) + "`"
		}
		if exit, ok := ev.Detail["exit"]; ok {
			line += " (exit " + fmt.Sprint(exit) + ")"
		}
		s.findings = append(s.findings, line)
	case harness.EventToolCall:
		if status, _ := ev.Detail["status"].(string); status == "error" {
			s.findings = append(s.findings, "tool error: "+fmt.Sprint(ev.Detail["tool"])+
				" "+strconv.Quote(fmt.Sprint(ev.Detail["error"])))
		}
	}
	if len(s.findings) > 20 {
		s.findings = append(s.findings[:0], s.findings[len(s.findings)-20:]...)
	}
}

// maxReads bounds the paths a report session keeps.
const maxReads = 100

// noteRead counts a tool call's time and result bytes, and keeps the
// paths a report session read, for the next planner session when this one
// ends without its plan.
func (s *Supervisor) noteRead(ev harness.Event) {
	if ev.Kind != harness.EventToolCall {
		return
	}
	ms, _ := detailInt(ev, "duration_ms")
	bytes, _ := detailInt(ev, "bytes")
	s.work.toolTime += time.Duration(ms) * time.Millisecond
	s.work.toolBytes += bytes
	if !s.cfg.ReadOnly || detailString(ev, "tool") != "read" || detailString(ev, "status") != "completed" {
		return
	}
	args, _ := ev.Detail["args"].(map[string]any)
	path, _ := args["filePath"].(string)
	if path == "" || slices.Contains(s.work.reads, path) || len(s.work.reads) >= maxReads {
		return
	}
	s.work.reads = append(s.work.reads, path)
}

// Work is what the session's work measured so far.
func (s *Supervisor) Work() sessionWork {
	w := s.work
	w.reads = slices.Clone(w.reads)
	return w
}

// modelEnd is how the model step ev's model_call ended: opencode counts
// the reasoning beside the output.
func modelEnd(ev harness.Event) stepEnd {
	tokens, _ := ev.Detail["tokens"].(map[string]any)
	out, _ := sessionfacts.ToInt(tokens["output"])
	reasoning, _ := sessionfacts.ToInt(tokens["reasoning"])
	return stepEnd{finish: detailString(ev, "reason"), output: out + reasoning, reasoning: reasoning}
}

// outputRun is a command's current run of identical output.
type outputRun struct {
	sig     string
	n       int
	changed bool // a file changed since the run's last occurrence
}

// traceDetectors holds the per-session state of the trace detectors.
type traceDetectors struct {
	cfg      SupervisorConfig
	runs     map[string]outputRun // by command
	failed   map[string]bool      // commands whose last run failed
	lastDiff string               // the last checkpoint's diff numbers
	calls    map[string]int       // by tool + argument hash
	contents map[string][]string  // by path: content hashes in the order they appeared
	churn    int                  // file changes since the diff last grew
	maxDiff  int                  // largest diff (insertions + deletions) seen
	// pending are the paths that returned to a content they had before,
	// each with the commands that were failing when it happened: the
	// flip-flop trips when one of those fails again after the return
	// (roadmap 184); a trial edit undone while the checks pass never does.
	pending map[string][]string

	streakKey string         // the last call: tool and input hash
	streak    int            // identical calls in a row ending with it
	nudged    map[string]int // nudges sent, by call
	nudge     *Nudge         // the nudge the last event earned, until taken
}

func newTraceDetectors(cfg SupervisorConfig) *traceDetectors {
	return &traceDetectors{cfg: cfg, runs: map[string]outputRun{}, failed: map[string]bool{},
		calls: map[string]int{}, contents: map[string][]string{}, pending: map[string][]string{}, nudged: map[string]int{}}
}

// Nudge asks the running session to change approach after Count identical
// calls of Tool in a row (queue item C): a message into the session, not a
// trip; it comes before the trip once per repetition.
type Nudge struct {
	Tool  string
	Call  string // callText
	Count int
	key   string
}

var countWords = strings.Fields("zero once twice three four five six seven eight nine")

// Text is the message the session gets.
func (n Nudge) Text() string {
	times := fmt.Sprintf("%d times", n.Count)
	if n.Count > 2 && n.Count < len(countWords) {
		times = countWords[n.Count] + " times"
	}
	return fmt.Sprintf("You repeated the same call %s (%s). Change approach, then continue.", times, n.Tool)
}

// observe feeds one event to every trace detector and returns the first
// trip; a nudge the event earns waits in d.nudge until the next event. A
// repeated call, in a row (NudgeAfter) or across the session (SameCall
// tool calls), gets its nudges before it trips same_call.
func (d *traceDetectors) observe(ev harness.Event) *sessionfacts.Trip {
	d.nudge = nil
	trip := d.detect(ev)
	tool, key := callKey(ev)
	if key == "" {
		return trip
	}
	if key != d.streakKey {
		d.streakKey, d.streak = key, 0
	}
	d.streak++
	inRow, n := d.streak >= d.cfg.NudgeAfter, d.calls[key]
	if trip != nil || (!inRow && n < d.cfg.SameCall) {
		return trip
	}
	count := d.streak
	if !inRow {
		count = n
	}
	d.streak = 0
	if d.nudged[key] < d.cfg.Nudges {
		delete(d.calls, key)
		d.nudge = &Nudge{Tool: tool, Call: callText(ev), Count: count, key: key}
		return nil
	}
	nudges := textutil.Plural(d.nudged[key], "nudge", "nudges")
	if inRow {
		return &sessionfacts.Trip{Kind: sessionfacts.TripSameCall, Key: key, Detail: fmt.Sprintf("%s: the same call %d times in a row after %s", tool, count, nudges)}
	}
	return &sessionfacts.Trip{Kind: sessionfacts.TripSameCall, Key: key,
		Detail: fmt.Sprintf("tool %s called %d times with the same arguments %s after %s", tool, count, textutil.Truncate(callText(ev), 300), nudges)}
}

// callText is a call as a person reads it: a command's line, a file
// change's path, a tool call's arguments.
func callText(ev harness.Event) string {
	switch ev.Kind {
	case harness.EventCommand:
		return detailString(ev, "command")
	case harness.EventFileChange:
		return detailString(ev, "path")
	}
	args, _ := json.Marshal(ev.Detail["args"])
	return string(args)
}

// callKey names a call by its tool and input: a tool call's arguments, a
// command's line (the bash tool's, or the worker's check's), a file change's
// path and content. Other events are no call.
func callKey(ev harness.Event) (tool, key string) {
	switch ev.Kind {
	case harness.EventToolCall:
		tool = detailString(ev, "tool")
		h := detailString(ev, "args_sha256")
		if h == "" {
			h = worker.ArgsHash(ev.Detail["args"])
		}
		return tool, tool + "\x00" + h
	case harness.EventCommand:
		tool = cmp.Or(detailString(ev, "tool"), "bash")
		return tool, tool + "\x00" + worker.ArgsHash(map[string]any{"command": detailString(ev, "command")})
	case harness.EventFileChange:
		tool = cmp.Or(detailString(ev, "tool"), "write")
		return tool, tool + "\x00" + detailString(ev, "path") + "\x00" + detailString(ev, "sha256")
	}
	return "", ""
}

func (d *traceDetectors) detect(ev harness.Event) *sessionfacts.Trip {
	switch ev.Kind {
	case harness.EventCommand:
		return d.command(ev)
	case harness.EventToolCall:
		return d.toolCall(ev)
	case harness.EventFileChange:
		return d.fileChange(ev)
	case harness.EventCheckpoint:
		d.checkpoint(ev)
	}
	return nil
}

// checkpoint notes a checkpoint's diff: a grown diff resets churn, a moved
// one is a file change for the output runs, and the first is the baseline.
func (d *traceDetectors) checkpoint(ev harness.Event) {
	size, ok := diffSize(ev)
	if !ok {
		return
	}
	if size > d.maxDiff {
		d.maxDiff, d.churn = size, 0
	}
	if d.diffMoved(ev) {
		d.changed()
	}
	d.lastDiff = fmt.Sprint(ev.Detail["diff"])
}

// diffMoved: ev is a checkpoint whose diff differs from the last one's,
// the trace of edits made through a shell. The first checkpoint is the
// baseline.
func (d *traceDetectors) diffMoved(ev harness.Event) bool {
	if ev.Kind != harness.EventCheckpoint {
		return false
	}
	_, ok := diffSize(ev)
	return ok && d.lastDiff != "" && fmt.Sprint(ev.Detail["diff"]) != d.lastDiff
}

// CommandLine is a bash command as a model reads it (roadmap 201), the
// supervisor or the project agent's chat: like a tool's string argument
// its first MaxArgString bytes, and when cut a note of its size and hash,
// so two long commands with one start read as two. Wherever factoryd
// decides on a command (the detectors, the acceptance runs) it reads the
// whole one the event carries.
func CommandLine(cmd string) string {
	if len(cmd) <= worker.MaxArgString {
		return cmd
	}
	sum := sha256.Sum256([]byte(cmd))
	return fmt.Sprintf("%s (%d bytes, sha256 %x)", textutil.Truncate(cmd, worker.MaxArgString), len(cmd), sum[:8])
}

// masksExitStatus: the command's exit code need not be its test's.
func masksExitStatus(cmd string) bool {
	return strings.ContainsAny(cmd, ";|&\n") || strings.Contains(cmd, "$?")
}

// changed notes a file change for every command's output run.
func (d *traceDetectors) changed() {
	for cmd, run := range d.runs {
		run.changed = true
		d.runs[cmd] = run
	}
}

// command runs the same-failure detector: the circle "edit, test, same
// failure". A run is the same command giving the same output signature
// (exit code folded in) with a file change before each repeat; a rerun
// with nothing changed and a command without output are no evidence. A
// pass ends the run, unless the command masks its own exit status (`;`,
// `|`, `||`, `&`, `&&`, a second line, `$?`, as in `cmd; echo $?`): then
// only its output tells.
func (d *traceDetectors) command(ev harness.Event) *sessionfacts.Trip {
	cmd := detailString(ev, "command")
	exit, hasExit := detailInt(ev, "exit")
	if hasExit && exit == 0 {
		if d.passed(cmd) {
			return nil
		}
	} else if hasExit {
		if d.failed[cmd] {
			if trip := d.refail(cmd); trip != nil {
				return trip
			}
		}
		d.failed[cmd] = true
	}
	out := detailString(ev, "output")
	if strings.TrimSpace(out) == "" {
		return nil
	}
	// a git refusal the sandbox's identity cannot pass: no edit can fix it,
	// so every refusal counts toward one shared run whatever the command
	// (a supply-blocked session varies its probes) and no file change is
	// asked between them. An indented log line — code under test printing
	// git's words — is no refusal.
	if hasExit && exit != 0 && gitAuthRefusal.MatchString(out) {
		run := d.runs[gitRefusalKey]
		run.n++
		d.runs[gitRefusalKey] = run
		if run.n >= d.cfg.SameFailure {
			return &sessionfacts.Trip{Kind: sessionfacts.TripSameFailure, Key: gitRefusalKey,
				Detail: fmt.Sprintf("%d git commands were refused authentication (last: `%s`): the sandbox holds no git credential, so no edit can fix this. A card that carries an existing pull request names it on its issue (Carries line), which puts its head in the clone", run.n, CommandLine(cmd))}
		}
		return nil
	}
	code := "?"
	if hasExit {
		code = strconv.Itoa(exit)
	}
	sig := ErrorSignature(cmd, "exit "+code+"\n"+out)
	run := d.runs[cmd]
	switch {
	case run.sig != sig:
		run = outputRun{sig: sig, n: 1}
	case run.changed:
		run.n++
	default:
		return nil
	}
	run.changed = false
	d.runs[cmd] = run
	if run.n >= d.cfg.SameFailure {
		return &sessionfacts.Trip{Kind: sessionfacts.TripSameFailure, Key: cmd,
			Detail: fmt.Sprintf("`%s` gave the same output %d times, with file changes in between (exit %s, signature %s)", CommandLine(cmd), run.n, code, sig)}
	}
	return nil
}

// passed notes cmd's exit 0: a failing check that passes resets churn and
// proves the returns it was failing at held. It reports whether the pass
// ends cmd's run, which it does not when cmd masks its exit status.
func (d *traceDetectors) passed(cmd string) bool {
	if d.failed[cmd] {
		d.churn = 0 // newly passing
	}
	delete(d.failed, cmd)
	d.disarm(cmd)
	if masksExitStatus(cmd) {
		return false
	}
	delete(d.runs, cmd)
	return true
}

// toolCall counts the call for same_call, which observe judges with the
// nudge.
func (d *traceDetectors) toolCall(ev harness.Event) *sessionfacts.Trip {
	_, key := callKey(ev)
	d.calls[key]++
	return nil
}

// refail is the flip-flop's second half: a command fails again after a
// path returned to a content it had before, and it was failing when the
// path returned. The paths whose return it completes leave the pending
// set with the trip.
func (d *traceDetectors) refail(cmd string) *sessionfacts.Trip {
	var paths []string
	for p, cmds := range d.pending {
		if slices.Contains(cmds, cmd) {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	slices.Sort(paths)
	clear(d.pending)
	return &sessionfacts.Trip{Kind: sessionfacts.TripFlipFlop, Key: paths[0],
		Detail: fmt.Sprintf("after %s returned to a content it had before, `%s` failed again, unchanged", strings.Join(paths, ", "), CommandLine(cmd))}
}

// disarm drops cmd from the pending returns: a check that failed before a
// file's return and now passes proves the undo held.
func (d *traceDetectors) disarm(cmd string) {
	for p, cmds := range d.pending {
		if i := slices.Index(cmds, cmd); i >= 0 {
			if cmds = slices.Delete(cmds, i, i+1); len(cmds) == 0 {
				delete(d.pending, p)
			} else {
				d.pending[p] = cmds
			}
		}
	}
}

func (d *traceDetectors) fileChange(ev harness.Event) *sessionfacts.Trip {
	path, h := detailString(ev, "path"), detailString(ev, "sha256")
	d.churn++
	d.changed()
	var trip *sessionfacts.Trip
	if h != "" {
		seen := d.contents[path]
		switch {
		case len(seen) > 0 && seen[len(seen)-1] == h:
		case slices.Contains(seen, h):
			var cmds []string
			for c := range d.failed {
				cmds = append(cmds, c)
			}
			slices.Sort(cmds)
			d.pending[path] = cmds
			d.contents[path] = append(seen, h)
		default:
			d.contents[path] = append(seen, h)
		}
	}
	if trip == nil && d.churn >= d.cfg.Churn {
		trip = &sessionfacts.Trip{Kind: sessionfacts.TripChurn,
			Detail: fmt.Sprintf("%d file changes since the diff against the base last grew (largest: %d lines), and no command newly passes", d.churn, d.maxDiff)}
	}
	return trip
}

// reset clears the tripped detector after a supervisor's continue, so the
// same evidence does not trip it again at once; the others keep their state.
func (d *traceDetectors) reset(trip *sessionfacts.Trip) {
	switch trip.Kind {
	case sessionfacts.TripSameFailure:
		delete(d.runs, trip.Key)
	case sessionfacts.TripSameCall:
		delete(d.calls, trip.Key)
	case sessionfacts.TripFlipFlop:
		if seen := d.contents[trip.Key]; len(seen) > 0 {
			d.contents[trip.Key] = seen[len(seen)-1:]
		}
		clear(d.pending)
	case sessionfacts.TripChurn:
		d.churn = 0
	}
}

// ErrorSignature names a failure independent of when and where it ran:
// the command plus the normalised tail of its output.
func ErrorSignature(command, output string) string {
	sum := sha256.Sum256([]byte(command + "\n" + normaliseOutput(output)))
	return hex.EncodeToString(sum[:8])
}

// signatureLines is how much of an output's end the signature reads; the
// adapter's tail is cut by bytes, so its first lines vary with the
// length of what came before.
const signatureLines = 20

// gitAuthRefusal is a git command's own fatal line of a refusal the
// sandbox's identity cannot pass: authentication failed, no credential to
// offer, or the server's 401 or 403. It begins the line, so a test's log
// that embeds the words indented is no refusal.
var gitAuthRefusal = regexp.MustCompile(`(?m)^fatal: .*(?:Authentication failed|could not read Username|returned error: 40[13])`)

// gitRefusalKey keys the run every git auth refusal shares.
const gitRefusalKey = "git auth refusal"

var volatile = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`), "<ts>"},
	{regexp.MustCompile(`\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) +\d{1,2} \d{2}:\d{2}:\d{2}(?: [A-Z]{2,5})? \d{4}\b`), "<ts>"},
	{regexp.MustCompile(`\b\d{1,2}:\d{2}:\d{2}(?:[.,]\d+)?\b`), "<ts>"},
	{regexp.MustCompile(`(\.[A-Za-z0-9]+):\d+(?::\d+)?`), "$1:N"},
	{regexp.MustCompile(`(?:/private)?/(?:tmp|var/tmp|var/folders)/[^\s"':]*`), "<tmp>"},
	{regexp.MustCompile(`0x[0-9a-fA-F]+`), "0x?"},
	{regexp.MustCompile(`\b(?:\d+(?:\.\d+)?(?:ns|µs|us|ms|h|m|s))+\b`), "<dur>"},
	{regexp.MustCompile(`\b\d+(?:\.\d+)? ?(?:seconds?|secs?|minutes?|mins?)\b`), "<dur>"},
	{regexp.MustCompile(`\b(line|column|col|pid) \d+`), "$1 N"},
}

// normaliseOutput strips what differs between two runs of the same failure:
// timestamps, hex addresses, durations, temp paths, line and column numbers
// and pids, over the output's last signatureLines non-empty lines.
func normaliseOutput(out string) string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > signatureLines {
		lines = lines[len(lines)-signatureLines:]
	}
	s := strings.Join(lines, "\n")
	for _, v := range volatile {
		s = v.re.ReplaceAllString(s, v.with)
	}
	return s
}

func diffSize(ev harness.Event) (int, bool) { return changedLines(ev, "diff") }

// changedLines is insertions plus deletions of the diff under key.
func changedLines(ev harness.Event, key string) (int, bool) {
	diff, ok := ev.Detail[key].(map[string]any)
	if !ok {
		return 0, false
	}
	ins, ok1 := sessionfacts.ToInt(diff["insertions"])
	del, ok2 := sessionfacts.ToInt(diff["deletions"])
	return ins + del, ok1 && ok2
}

func detailString(ev harness.Event, key string) string {
	s, _ := ev.Detail[key].(string)
	return s
}

func detailBool(ev harness.Event, key string) bool {
	b, _ := ev.Detail[key].(bool)
	return b
}

func detailInt(ev harness.Event, key string) (int, bool) {
	return sessionfacts.ToInt(ev.Detail[key])
}
