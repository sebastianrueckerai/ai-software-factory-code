package factoryd

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"log"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// runSession runs one worker pod in the task namespace until it yields a
// result, hits the wall-clock cap (deadline), or dies. Every other trip
// asks the supervisor model; continue and a delivered message let the
// session run on, any other decision stops it. A stopped worker commits
// and pushes its work in progress before it exits. progress receives the event count and
// findings so far, for the activity heartbeat.
// out is a named result so the deferred findings reach the caller on
// every return.
// runSession supervises one worker pod until it reports, a trip stops it,
// ctx is cancelled (the workflow decided) or workerStop closes (factoryd
// is stopping: the worker is stopped gracefully first, so its work in
// progress is pushed and reported for the retry).
// runSession runs the session in a new pod, or, with live set, reattaches
// to the pod a stopped factoryd left running: the loop reads the pod's
// log on from the lines that factoryd consumed, with the same session
// record (roadmap 222, item 2).
// left is the session's agent time, which runs from its pod running, up
// to s.latest (sessionDeadline): the waits for a node and for the pod
// spend none of it. A reattached session whose pod ran keeps its row's
// deadline. out.ran is the agent time the session spent.
func (r *session) runSession(ctx context.Context, t kernel.Task, ns string, s sessionSpec, left time.Duration, progress func(events int), workerStop <-chan struct{}, live *sessionfacts.LiveSession) (out sessionOutcome, err error) {
	if s.landed == nil {
		s.landed = &wipTip{}
	}
	var recorder *SessionRecorder
	if live != nil {
		recorder, err = ResumeSessionRecorder(ctx, r.store, r.objects, r.Scrub, t.ID, s.id)
	} else {
		r.newBriefSession(t.ID)
		recorder, err = NewSessionRecorder(ctx, r.store, r.objects, r.Scrub, t.ID, s.id, s.parent, s.model)
	}
	if err != nil {
		return out, err
	}
	// stopAt is when workerStop closed: the whole stop, an in-flight
	// supervisor call included, ends within workerStopWait of it
	var stopAt time.Time
	podName := gateway.SessionPod + s.id
	// consumed is how many of the pod's log lines the loop took: the row
	// keeps it for the reattach
	consumed := 0
	// spentAtStart is the card's enforced spend at the session's real
	// start, nil where it could not be read
	var spentAtStart *float64
	var began, deadline time.Time
	// The pod must leave Pending before its log endpoint is useful; a first
	// image pull can take minutes, but never past the session's window. A
	// retry that starts once the window the activity's scheduling fixed is
	// over creates no pod: the session ends as not started.
	wait := min(sessionStartWait, time.Until(s.latest))
	if wait <= 0 {
		return out, &podPending{pod: podName, over: -wait}
	}
	// the brief's findings, the check-in and the working state read the
	// parent's record once
	parentRecord := sync.OnceValues(func() ([]byte, error) {
		rec, err := r.objects.Get(ctx, "sessions/"+t.ID+"/"+s.parent+".jsonl")
		if err != nil {
			log.Printf("task %s: read session %s's record: %v", t.ID, s.parent, err)
		}
		return rec, err
	})
	if live != nil {
		podName, s.messageToken, consumed = live.Pod, live.MessageToken, live.Lines
		spentAtStart = live.SpentAtStart
		deadline = activityio.Earliest(live.Deadline, activity.GetInfo(ctx).Deadline.Add(-activityio.SessionGrace))
	} else {
		if cur, ok, err := r.store.Task(ctx, t.ID); err != nil {
			log.Printf("task %s: session %s: read the card's spend at the session's start: %s", t.ID, s.id, r.Scrub.String(err.Error()))
		} else if ok {
			spent := cur.EnforcedSpent()
			spentAtStart = &spent
		}
		s.messageToken = rand.Text()
		if s.parent != "" {
			s.findings = append(s.findings, r.unreadMessages(ctx, t.ID, s.parent, parentRecord)...)
		}
		lineBound := EffectiveLineBound(s.policy, t.Usage)
		switch {
		case s.step == stepPlanCards || s.step == StepPlanReplan:
			lineBound = s.policy.Tracks.Direct.LineBound
		case s.report:
			lineBound = 0
		}
		s.facts = SessionFacts{BudgetEUR: t.BudgetEUR, SpentEUR: t.EnforcedSpent(), ReserveEUR: s.policy.Limits.GateReserve(), TimeLeft: time.Until(sessionDeadline(time.Now(), left, s.latest)),
			Attempt: s.attempt, Sessions: s.sessions, LineBound: lineBound, Carries: s.pull}.Line()
		if err := r.kube.CreatePod(ctx, ns, podName, r.workerPodSpec(t, s)); err != nil {
			return out, fmt.Errorf("create pod: %w", err)
		}
		added, budget, now := s.added, s.budget, time.Now()
		deadline = sessionDeadline(now, left, s.latest)
		row := sessionfacts.LiveSession{TaskID: t.ID, SessionID: s.id, Namespace: ns, Pod: podName,
			MessageToken: s.messageToken, StartedAt: now, Deadline: deadline, SpentAtStart: spentAtStart, Owner: s.owner, Activity: s.activity,
			TimeAdded: &added, BudgetEUR: &budget}
		if err := r.store.PutLiveSession(ctx, row); err != nil {
			return out, err
		}
		began = now
	}
	// the session's start, its pod's place and whether a factoryd before
	// this one sent the pod its stop, which the pod's death reads
	started, uid, node, boot, stoppedBefore := began, "", "", "", false
	if live != nil {
		started, uid, node, boot, stoppedBefore = live.StartedAt, live.PodUID, live.Node, live.BootID, live.StoppingAt != nil
	}
	defer r.trackPod(t.ID, ns, podName)()
	// a session detaches when factoryd is stopping, or Temporal lost this
	// attempt: the pod runs on for the activity's next one. Every other end,
	// one with no attempt left too, deletes the pod
	canDetach := func() bool { return nextAttempt(activity.GetInfo(ctx), time.Now()) }
	defer func() {
		if out.detached {
			return
		}
		if r.heartbeatLost(ctx, t.ID) && canDetach() {
			out.detached, err = true, errHeartbeatLost
			return
		}
		delCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// the delete of the attempt's own row is the claim: an attempt that
		// deletes none, or cannot tell, holds nothing of the pod and leaves
		// it, the namespace and the tokens to whoever does. A row left
		// behind leads no later session to the pod: only this activity's
		// retry reattaches to it, and the result it reads is its own
		var owned bool
		var err error
		for try := 0; try < 3; try++ {
			if owned, err = r.store.ReleaseLiveSession(delCtx, t.ID, s.owner); err == nil {
				break
			}
			time.Sleep(time.Duration(try+1) * 100 * time.Millisecond)
		}
		if err != nil || !owned {
			if err != nil {
				log.Printf("task %s: release live session %s: %v", t.ID, s.id, err)
			}
			out.superseded = true
			return
		}
		if err := r.kube.DeletePod(delCtx, ns, podName); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			log.Printf("task %s: delete pod %s: %v", t.ID, podName, err)
		}
	}()

	pod, err := r.awaitPodStart(ctx, ns, podName, wait, s.node, s.need, workerStop)
	if s.placed != nil {
		s.placed()
	}
	if err != nil {
		if app := (*temporal.ApplicationError)(nil); errors.As(err, &app) && app.Type() == sessionfacts.ErrRoomLost {
			return out, err
		}
		if errors.Is(err, errWorkerStop) {
			if live == nil {
				return out, errStoppedBeforeBrief
			}
			out.detached = canDetach()
			return out, err
		}
		out.noResult = err.Error()
		if !errors.As(err, &out.start) {
			errors.As(err, &out.pending)
		}
		return out, nil
	}
	// the agent time runs from here: the waits for a node and for the pod
	// spent none of it
	running := time.Now()
	if live != nil && live.RunningAt != nil {
		running = *live.RunningAt
	} else {
		deadline = sessionDeadline(running, left, s.latest)
	}
	defer func() { out.ran = max(0, time.Since(running)) }()
	// the pod's UID and node are known once it is scheduled: a row a
	// factoryd that detached from a Pending pod left names neither
	if uid == "" {
		uid, node = pod.UID, pod.Node
		if node != "" {
			if n, err := r.kube.NodeState(ctx, node); err != nil {
				log.Printf("task %s: session %s: read the boot of node %s: %v", t.ID, s.id, node, err)
			} else {
				boot = n.BootID
			}
		}
		if t.Source == kernel.SourceCanary {
			if err := r.timeline.WriteRow(ctx, t.ID, kernel.EventCanaryRan, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"session": s.id, "node": node}); err != nil {
				log.Printf("task %s: session %s: record the canary's node: %s", t.ID, s.id, r.scrub(err.Error()))
			}
		}
		if err := r.store.SetLiveSessionPod(ctx, t.ID, s.owner, uid, node, boot, running, deadline); err != nil {
			log.Printf("task %s: session %s: record the pod's place: %s", t.ID, s.id, r.scrub(err.Error()))
		}
	}
	progress(0)

	// The worker holds the start of its coding conversation for a brief:
	// every session delivers one, with a handover note when there is one
	// and the stopped parent's working state. A reattached pod has its
	// brief, unless the factoryd before this one ended first: such a pod
	// gets it now, when the worker says that it still holds the start: a
	// brief whose record failed buys no second check-in. A check-in that
	// stops the session here stops it before anything of the conversation is
	// spent; factoryd's stop during it hands the session back whole.
	s.briefed = func() {
		if err := r.ledger.SetLiveSessionBriefed(ctx, t.ID, s.owner); err != nil {
			log.Printf("task %s: session %s: record the brief: %s", t.ID, s.id, r.scrub(err.Error()))
		}
	}
	due := live == nil
	if live != nil && !live.Briefed && pod.Phase == "Running" {
		err := r.postWorkerUntil(ctx, workerStop, ns, podName, s.messageToken, harness.BriefDuePath, struct{}{}, checkinBriefWait)
		if due = err == nil; postFinal(err) {
			s.briefed()
		}
	}
	if due {
		if s.checkInAsk != nil {
			var stop bool
			done := r.startCheckin(t.ID)
			out.checkIn, stop, err = r.checkinBlock(ctx, t, s, ns, podName, workerStop, deadline, parentRecord)
			done()
			if err != nil {
				// the session ran nothing before its brief: no agent time
				running = time.Now()
				return out, err
			}
			took := checkinTook(out.checkIn, s.checkinExtra)
			running = running.Add(took)
			if stop {
				return out, nil
			}
			if took > 0 {
				deadline = s.pastCheckin(deadline.Add(took))
				if err := r.store.SetLiveSessionPod(ctx, t.ID, s.owner, uid, node, boot, running, deadline); err != nil {
					log.Printf("task %s: session %s: record the deadline past the check-in: %s", t.ID, s.id, r.scrub(err.Error()))
				}
			}
		} else if r.pushBrief(ctx, workerStop, t.ID, ns, podName, s.messageToken, s.handover, r.sessionDigest(ctx, t, s), priorState(s, parentRecord), s.proofs, s.dropped, s.images) {
			s.briefed()
		}
	}

	// the supervisor's clocks start with the pod: a slow pull is no time
	// the agent had
	supCfg := supervisorConfig(r.cfg, s.policy, s.agentTime, s.checkIn)
	supCfg.ReadOnly = s.report
	supCfg.PriorPush = s.startRef != s.base && !s.interimStart
	if spentAtStart != nil {
		supCfg.SpentAtStart = *spentAtStart
	} else {
		log.Printf("task %s: session %s: the card's spend at the session's start is unknown, so spend_no_push is off for this session", t.ID, s.id)
		supCfg.NoPushSpend = 0
	}
	if s.attempt == 1 && r.canClimb(s) {
		supCfg.CheapCap = cheapAttemptCap
		_, project, _ := r.cfg.Policy().ProjectOf(t.Repository)
		classOf := project.CommandClassOf()
		supCfg.Check = func(command string) bool { return slices.Contains(policy.CheckClasses, classOf(command)) }
	}
	sup, err := NewSupervisor(supCfg, deadline.Add(-supCfg.WallClockCap), time.Now())
	if err != nil {
		return out, err
	}
	// commitPush is the interim push the agent's own commit starts
	// (startCommitPush). gen counts the session's other pushes begun: a
	// commit push lands only when none began since it started, so it never
	// lands over newer work, ended says the end push began and closed that
	// the session returned. One past those checks holds interimSlot, which
	// the other interim pushes wait for, so they land after it. retry says
	// the last one left its HEAD to a later one, failed that its ask failed.
	// run is the newest one's: asked closes when the pod answered its ask,
	// done when it ended, and cancel cuts its landing. The rest are the
	// session loop's own: the HEAD the newest checkpoint shows ("" for none
	// to keep), the HEAD the last interim push took, the one the last
	// commit push asked for, its failed asks, and when it started.
	type commitRun struct {
		asked, done chan struct{}
		cancel      context.CancelFunc
	}
	var commitPush struct {
		gen                          atomic.Int64
		ended, closed, retry, failed atomic.Bool
		run                          atomic.Pointer[commitRun]
		head, tried, asked           string
		fails                        int
		at                           time.Time
	}
	// yieldCommitPush is the beginning of a push that takes the session's
	// work itself: a check-in's or a stop's take. The
	// pod answers one ask at a time, so the commit push's ask under way is
	// answered first, within commitYieldWait; that push then drops its work
	// unless it holds the slot already.
	yieldCommitPush := func() {
		if p := commitPush.run.Load(); p != nil {
			select {
			case <-p.asked:
			case <-time.After(commitYieldWait):
			}
		}
		commitPush.gen.Add(1)
	}
	// endCommitPush is the end push's beginning: no commit push starts or
	// lands after it. One already pushing meets the end push's head in its
	// lease.
	endCommitPush := func() {
		commitPush.ended.Store(true)
		commitPush.gen.Add(1)
	}
	// podStopped is when stop() asked the pod to end: the grace the worker
	// has to ship its work runs from then
	var podStopped atomic.Int64
	// factoryStopped: this factoryd or the one before it sent the pod its
	// stop
	factoryStopped := func() bool { return stoppedBefore || podStopped.Load() != 0 }
	digest := newDigestBuilder(time.Now())
	var refused codehealth.SessionRefusals
	defer func() { recordRefusals(ctx, r.cfg.Health, t, "session", "", refused.Refusals()) }()
	// deathNow reads how the pod ended, or is ending when live. A result
	// the worker sent, but a stop factoryd did not send, is its own end; a
	// stop this factoryd sent is for a decision it holds.
	deathNow := func(live bool) kube.DeathRecord {
		stopped := factoryStopped()
		reported := out.result != nil && (!out.result.Stopped || stopped)
		return r.deathOf(ctx, sessionfacts.DeathInput{Ns: ns, Pod: podName, Uid: uid, Node: node, Boot: boot, Started: started, Ended: time.Now(),
			StoppedByFactory: stopped, Live: live, Reported: reported, Decided: podStopped.Load() != 0, LastCommand: r.scrub(digest.lastCommand())})
	}
	keepDeath := func(death kube.DeathRecord) {
		out.death = &death
		log.Printf("task %s: session %s: the pod ended: %s (%s, %s)", t.ID, s.id, death.Short(), death.Class, death.Rule)
	}
	// every other end that delivers neither a push nor a report reads the
	// pod's death before the pod goes, from the end's evidence alone
	defer func() {
		delivered := out.commit != "" || s.report && out.result != nil && out.result.Success
		if err == nil && out.death == nil && !delivered {
			keepDeath(deathNow(true))
		}
	}()
	defer func() { out.model, out.work = s.model, sup.Work() }()
	// a commit push under way ends before the outcome is read, a detached
	// session's too: one that has not taken the slot drops its work, and one
	// landing lands within its bound, else its landing is cut. Nothing of a
	// returned session lands on the branch its next attempt leases.
	defer func() {
		commitPush.closed.Store(true)
		if p := commitPush.run.Load(); p != nil {
			select {
			case <-p.done:
			case <-time.After(min(commitLandBound, time.Until(activity.GetInfo(ctx).Deadline)-30*time.Second)):
				p.cancel()
				<-p.done
			}
		}
		out.wip = cmp.Or(s.landed.get(), out.wip)
	}()
	watch := newLimitWatch(s.policy.Limits, s.planner, s.report, time.Now(), time.Until(deadline))
	watch.added, watch.budget = s.added, s.budget
	// messages: the guidance this session's delivered messages carried
	var messages []string

	sessCtx, cancelLog := context.WithCancel(ctx)
	defer cancelLog()
	// the worker asks for its push token once its agent is dead; the log
	// follower answers at once, as the session loop may be waiting on a
	// supervisor call, and re-asks cover a failed answer. The ask's
	// ordinal keys its mint: one token per ask, fresh names on re-asks
	// after a refused push.
	minted := map[int]string{}
	// the log's own goroutine reads the spec as it was: the session loop
	// switches its model
	tapSpec := s
	answer := func(line []byte) {
		s := tapSpec
		var env struct {
			Push  *harness.PushRequest `json:"push"`
			Event *harness.Event       `json:"event"`
		}
		if json.Unmarshal(line, &env) != nil {
			return
		}
		switch {
		case env.Push != nil:
			if !r.holds(sessCtx, t.ID, s.owner) {
				return
			}
			// the end push is forced onto the branch: no commit push lands
			// after it
			endCommitPush()
			if err := r.answerPush(sessCtx, t, s, ns, podName, minted, *env.Push); err != nil {
				log.Printf("task %s: push token for %s: %v", t.ID, env.Push.Commit, err)
			}
		}
	}
	followed := kube.FollowPodLogFrom(sessCtx, r.kube, ns, podName, t.ID, consumed, answer)
	lines := followed.Lines
	// ended says why the log ended without a result, plain the generic
	// words: how the pod ended when its diagnosis says, else the log's
	// own error. A failed container's own message goes to factoryd's log
	// alone, scrubbed, for the human.
	ended := func(plain string) string {
		how := ""
		if d, err := r.kube.PodDiagnosis(ctx, ns, podName); err == nil {
			how = exitedHow(plain, d)
			for _, c := range d.Containers {
				if c.Failed() && c.Message != "" {
					log.Printf("task %s: session %s: container %s: %s", t.ID, s.id, c.Name, textutil.OneLine(r.scrub(c.Message)))
				}
			}
		}
		keepDeath(deathNow(false))
		if how != "" {
			return how
		}
		if err := followed.Err(); err != nil {
			return err.Error()
		}
		return plain
	}

	// read takes one log line: the result ends the session; an event is
	// recorded and returned for supervision.
	events := 0
	// retry is a start that failed on a fault a later start may not meet
	var retry error
	read := func(line []byte) (ev *harness.Event, done bool) {
		consumed++
		var env harness.WorkerEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			// the worker's stderr log shares the stream with its envelopes
			log.Printf("task %s: worker: %s", t.ID, line)
			return nil, false
		}
		if env.Result != nil {
			res := *env.Result
			out.result = &res
			if err := workerStartFailure(res); !errors.As(err, &out.start) {
				retry = err
			}
			return nil, true
		}
		if env.Event == nil {
			return nil, false
		}
		if env.Event.Kind == harness.EventSupervisor {
			log.Printf("task %s: dropped a supervisor event from the worker", t.ID)
			return nil, false
		}
		// a model step's sign of life moves the stall alone, by factoryd's
		// clock; the reasoning so far goes to the bus as well
		if env.Event.Kind == harness.EventStreaming {
			sup.Alive(time.Now(), detailBool(*env.Event, "arguments"))
			return nil, false
		}
		// a step goes out, scrubbed, once the transcript holds it, which the
		// tab then reads; the reasoning so far goes to the bus alone
		kept, err := recorder.Record(ctx, *env.Event)
		if err != nil {
			log.Printf("task %s: record event: %v", t.ID, err)
		} else if r.cfg.Bus != nil {
			r.cfg.Bus.Publish(kernel.Event{At: kept.Time, Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventSessionStep,
				Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"session": s.id, "step": kept}})
		}
		if env.Event.Kind == harness.EventThinking {
			sup.Alive(time.Now(), false)
			return nil, false
		}
		switch env.Event.Kind {
		case harness.EventPushed:
			out.commit, _ = env.Event.Detail["commit"].(string)
		case harness.EventFinished:
			out.agentText, _ = env.Event.Detail["summary"].(string)
		case harness.EventCompacted:
			r.timeline.RecordEvent(ctx, t.ID, kernel.EventCompacted, map[string]any{"session": s.id})
		}
		events++
		return env.Event, false
	}
	// the agent's escalate reaches the session here until it stops
	escalations, unregister := r.liveSession(t.ID, sessionWorker{session: s.id, ns: ns, pod: podName, token: s.messageToken, report: s.report, cuttable: cuttable(t, s), closable: closeOffered(s), holdStop: s.holdStop,
		record: recorder.Transcript, head: s.startRef})
	defer unregister()
	// halt is the stop without its wait: the stop written to the session's
	// row, the trip abandoned and the pod deleted; false when the session
	// is another attempt's
	halt := func(trip *sessionfacts.Trip) bool {
		// a stopping session takes no escalation: the gateway tells the
		// agent it did not arrive
		unregister()
		if !r.holds(ctx, t.ID, s.owner) {
			out.superseded = true
			return false
		}
		if now := time.Now(); podStopped.CompareAndSwap(0, now.UnixNano()) {
			// a factoryd that dies inside the stop leaves it to the next one
			if err := r.store.SetLiveSessionStopping(ctx, t.ID, s.owner, now); err != nil {
				log.Printf("task %s: session %s: record the stop: %s", t.ID, s.id, r.scrub(err.Error()))
			}
		}
		out.trip = r.abandon(recorder, trip)
		if err := r.kube.DeletePod(ctx, ns, podName); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			log.Printf("task %s: stop pod %s: %v", t.ID, podName, err)
		}
		return true
	}
	// stop asks the worker to end (SIGTERM through the pod's deletion) and
	// reads on until it has pushed its work in progress and reported, or
	// its grace period is over.
	stop := func(trip *sessionfacts.Trip) {
		if !halt(trip) {
			return
		}
		grace := workerStopWait
		if !stopAt.IsZero() {
			grace = min(grace, time.Until(stopAt.Add(workerStopWait)))
		}
		// take is the stop's taking of the session's work when the
		// worker's own end push did not land: its head on the outcome,
		// else the unpushed work said in the open (takeStopWork)
		take := func() {
			if out.result != nil || out.superseded {
				return
			}
			yieldCommitPush()
			landed := r.takeStopWork(sessCtx, t, s, ns, podName, workerStop, time.Unix(0, podStopped.Load()))
			out.wip = cmp.Or(s.landed.get(), out.wip)
			if landed.head != "" {
				out.stopWork = fmt.Sprintf("%s %s at %s", stopTakenNote, sessionfacts.TaskBranch(t), landed.head)
			} else if landed.unpushed != "" {
				out.stopWork = stopUnpushed + landed.unpushed
			}
		}
		timeout := time.After(grace)
		for {
			select {
			case <-ctx.Done():
				return
			case <-timeout:
				out.noResult = fmt.Sprintf("the stopped worker did not report within %s", grace.Round(time.Second))
				take()
				return
			case line, ok := <-lines:
				if !ok {
					out.noResult = ended("the stopped worker exited without a result")
					take()
					return
				}
				if _, done := read(line); done {
					return
				}
			}
		}
	}
	// shutdown is factoryd's own stop: the session detaches, the worker
	// runs on, and the activity's retry on the next factoryd reattaches
	// from the row (the lines consumed so far) and the heartbeat.
	shutdown := func() error {
		out.detached = canDetach()
		unregister()
		if err := r.store.SetLiveSessionLines(context.WithoutCancel(ctx), t.ID, consumed); err != nil {
			log.Printf("task %s: record the lines consumed of session %s: %v", t.ID, s.id, err)
		}
		progress(events)
		return errWorkerStop
	}
	// onTrip returns true when the session ends, with the session's error.
	var onTrip func(trip *sessionfacts.Trip) (bool, error)
	onTrip = func(trip *sessionfacts.Trip) (end bool, err error) {
		// an attempt another one took the session from does nothing more
		if !r.holds(ctx, t.ID, s.owner) {
			out.superseded = true
			return true, errSuperseded
		}
		if trip.Kind == sessionfacts.TripWallClock {
			stop(trip)
			if out.superseded {
				return true, errSuperseded
			}
			return true, ctx.Err()
		}
		if trip.Kind == sessionfacts.TripNoProgress {
			// a session the platform ended makes no progress: it ends at
			// once, with no check-in, and without the stop's wait for a log
			// a lost node may never close
			if death := deathNow(true); death.Class == kube.DeathPlatform {
				if !halt(trip) {
					return true, errSuperseded
				}
				out.noResult = "no progress: " + death.Short()
				keepDeath(death)
				return true, ctx.Err()
			}
		}
		// the agent's cut or close during the conversation does not decide
		// it: the answer stands, and the ask is the next trip of a session
		// that runs on. A later ask replaces it; a stopping session drops it.
		var held *cases.AgentAsk
		defer func(judged sessionfacts.TripKind) {
			switch {
			case held == nil:
			case end:
				log.Printf("task %s: the agent's %s during the check-in for %s is dropped: the session stops", t.ID, held.Kind, judged)
			default:
				end, err = onTrip(sup.AgentAsk(*held))
			}
		}(trip.Kind)
		// the conversation never outlives the session: the deadline cuts
		// it, and factoryd stopping cuts it, its answer unread
		callCtx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		var d sessionfacts.Decision
		var ck *gateresults.CheckInOutcome
		var ride bool
		// the agent was told "escalated" once the session took it: its
		// escalation during the conversation wins over whatever the
		// check-in answers, and cuts the conversation
		var esc *cases.AgentAsk
		if trip.Decided != nil {
			d = *trip.Decided
		} else {
			// the session's work in progress ships before the check-in's
			// conversation opens: one interim push under factoryd's own
			// credential (interimPush, session_wippush.go), done — landed,
			// refused or given up — before the ask is built, so the ask
			// carries its outcome and the stop's end push cannot race it
			pctx, stopPush := context.WithCancel(callCtx)
			go func() {
				select {
				case <-workerStop:
					stopPush()
				case <-pctx.Done():
				}
			}()
			yieldCommitPush()
			wip := r.interimPush(pctx, t, s, ns, podName, workerStop)
			stopPush()
			out.wip = cmp.Or(s.landed.get(), out.wip)
			if wip.head != "" || wip.refusal != "" {
				// the check-in's push took the HEAD a dropped commit push
				// left to a later one
				commitPush.tried = commitPush.head
				commitPush.retry.Store(false)
			}
			if wip.refusal != "" {
				// the push may have taken minutes: the session may be
				// another attempt's by now
				if !r.holds(ctx, t.ID, s.owner) {
					out.superseded = true
					return true, errSuperseded
				}
				// a push rule's refusal is a message the agent can act on:
				// it reaches the running session — a write answers it, so
				// an agent that ignores it meets the stuck rule — and the
				// ask's messages, so the check-in judges it too
				err := r.message(ctx, t, s, ns, podName, wip.refusal)
				if err == nil || errors.Is(err, harness.ErrNotRunning) {
					sup.messagedInTrip(time.Now())
					messages = append(messages, wip.refusal)
				} else {
					log.Printf("task %s: deliver the interim push's refusal to the session: %s", t.ID, r.Scrub.String(err.Error()))
				}
			}
			answered := make(chan struct{})
			started := sup.started
			// the ask that ends the conversation before its next call
			var taken atomic.Value
			convCtx := WithCallStop(callCtx, func() string { why, _ := taken.Load().(string); return why })
			go func() {
				defer close(answered)
				d, ck, ride = r.checkinLive(convCtx, t, s, ns, podName, recorder, trip, slices.Clone(messages), workerStop, deadline, started, wip)
			}()
			for answering := true; answering; {
				select {
				case <-answered:
					answering = false
					select {
					case e := <-escalations:
						esc = &e
					default:
					}
				case e := <-escalations:
					esc = &e
					if !judgedAsk(e.Kind) {
						// a human's hold stops the session at once; any other
						// ask lets the call in flight end, which a cut would
						// bill whole, and makes no call after it
						if e.Kind == cases.AskHold {
							cancel()
						} else {
							taken.Store("the session took the " + e.Kind + " ask during the check-in")
						}
						<-answered
						answering = false
					}
				case <-workerStop:
					stopAt = time.Now()
					cancel()
					<-answered
					log.Printf("task %s: factoryd stopping cut the check-in for %s", t.ID, trip.Kind)
					return true, shutdown()
				}
				if esc != nil && judgedAsk(esc.Kind) {
					held, esc = esc, nil
				}
			}
		}
		// a stall the pod ended itself while the check-in judged it is
		// none: the verdict on its silence stands on nothing
		if trip.Kind == sessionfacts.TripNoProgress && trip.Decided == nil && esc == nil && delivered(ctx, &lines) {
			log.Printf("task %s: session %s delivered again during the check-in for its stall: it runs on", t.ID, s.id)
			d, ck, ride = sessionfacts.Decision{Action: sessionfacts.ActionContinue, Reason: "the session delivered again during the check-in: its stall is over"}, nil, false
		}
		if esc != nil {
			log.Printf("task %s: the agent escalated during the check-in for %s", t.ID, trip.Kind)
			sup.tripped = nil
			trip = sup.AgentAsk(*esc)
			d = *trip.Decided
			ck, ride = nil, false
		}
		// the judge says whether the session is stuck, code picks the model:
		// a stuck trip's handover is the stuck rule's climb
		if trip.Stuck != "" && ride && ck != nil && ck.Decision == sessionfacts.CheckHandover {
			d, ride = sessionfacts.Decision{Action: sessionfacts.ActionRetryStronger, Reason: cmp.Or(ck.Handover, trip.Stuck), Guidance: ck.Handover, Judged: true}, false
		}
		if !r.holds(ctx, t.ID, s.owner) {
			out.superseded = true
			return true, errSuperseded
		}
		out.digest = digest.digest().Summary()
		r.recordDecision(ctx, t, s, recorder, trip, d, ck, ride, out.digest)
		if !time.Now().Before(deadline) {
			// a raise during the conversation counts before the wall clock
			// does
			r.takeRaise(ctx, t, s, watch, sup, &deadline)
		}
		note := ""
		rode := false
		switch {
		case !time.Now().Before(deadline):
			ck, ride = nil, false
			stop(&sessionfacts.Trip{Kind: sessionfacts.TripWallClock, Findings: trip.Findings, Detail: "the task's wall-clock cap is reached"})
			note = "Superseded: the task's wall-clock cap was reached during the check-in."
		case ride:
			rode = true
			stop(trip)
		case d.Action == sessionfacts.ActionContinue:
			sup.Resume(time.Now())
			r.commentDecision(ctx, t, s, trip, d, out.digest, "")
			if note := keepOn(trip.Kind, d.Reason); note != "" {
				// the agent was told the check-in judges its cut or its
				// close: it hears the answer, and a failed delivery leaves
				// it working on
				if err := r.message(ctx, t, s, ns, podName, note); err != nil {
					log.Printf("task %s: tell the agent the check-in's answer to its %s: %v", t.ID, trip.Kind, err)
				} else {
					messages = append(messages, note)
				}
			}
			return false, nil
		case d.Action == sessionfacts.ActionRetryStronger && r.canClimb(s):
			// the climb in place (roadmap 222, item 5): the session goes on
			// on the stronger model; a switch that fails ends it as before
			if err := r.switchModel(ctx, t, &s, ns, podName, sup, trip, d); err == nil {
				sup.Climbed()
				sup.Resume(time.Now())
				r.commentDecision(ctx, t, s, trip, d, out.digest, "The session continues on the stronger model from here, without a new session.")
				return false, nil
			} else {
				out.decision = &d
				stop(trip)
				note = fmt.Sprintf("The switch to the stronger model failed (%v): the session stopped, and the next one starts on it.", err)
			}
		case d.Action == sessionfacts.ActionMessage:
			err := r.message(ctx, t, s, ns, podName, GuidanceMessage(d.Guidance))
			if err == nil || errors.Is(err, harness.ErrNotRunning) {
				sup.Messaged(time.Now())
				r.commentDecision(ctx, t, s, trip, d, out.digest, "")
				messages = append(messages, d.Guidance)
				return false, nil
			}
			out.decision = &sessionfacts.Decision{Action: sessionfacts.ActionRedirect, Guidance: d.Guidance}
			stop(trip)
			note = fmt.Sprintf("The message could not be delivered (%v): the session stopped, and the next one starts with the guidance.", err)
		default:
			out.decision = &d
			stop(trip)
			if d.Action == sessionfacts.ActionRetryStronger {
				note = fmt.Sprintf("The session stopped on %s: %s. The next session resumes on the stronger model from the work in progress.", trip.Kind, cmp.Or(trip.Stuck, d.Reason))
			}
		}
		// a stop that found the session another attempt's says nothing on
		// the issue: that attempt supervises on
		if out.superseded {
			return true, errSuperseded
		}
		// a session that finished and pushed during the conversation goes to
		// verification: its answer is superseded, its record is kept
		if out.result != nil && out.result.Success && out.commit != "" {
			ck, ride = nil, false
			note = fmt.Sprintf("Superseded: the session finished and pushed %s during the check-in; the task goes to verification.", out.commit)
		}
		if ride {
			out.checkIn = ck
		}
		// the agent's own escalation reaches the issue through Escalate, and
		// a riding outcome's is the workflow's to deliver
		if note != "" || (trip.Decided == nil && !rode) {
			r.commentDecision(ctx, t, s, trip, d, out.digest, note)
		}
		return true, ctx.Err()
	}

	// startCommitPush starts an interim push when the agent's HEAD, as the
	// checkpoints show it, moved past the session's start and past the HEAD
	// the last interim push took: one at a time, commitPushGap apart, and
	// never one that waits for interimSlot, which a later event or tick
	// tries again. A failure or a refusal is recorded as every interim
	// push's, and the session runs on.
	startCommitPush := func() {
		if p := commitPush.run.Load(); p != nil {
			select {
			case <-p.done:
			default:
				return
			}
		}
		if commitPush.ended.Load() {
			return
		}
		if commitPush.retry.Swap(false) {
			commitPush.tried = ""
		}
		if commitPush.failed.Swap(false) {
			if commitPush.fails++; commitPush.fails < commitPushTries {
				commitPush.tried = ""
			}
		}
		head := commitPush.head
		if head == "" || head == s.startRef || head == commitPush.tried || time.Since(commitPush.at) < commitPushGap || len(interimSlot) == cap(interimSlot) {
			return
		}
		if head != commitPush.asked {
			commitPush.fails = 0
		}
		commitPush.tried, commitPush.asked, commitPush.at = head, head, time.Now()
		gen := commitPush.gen.Load()
		s := s
		cut, cancel := context.WithCancel(context.WithoutCancel(sessCtx))
		run := &commitRun{asked: make(chan struct{}), done: make(chan struct{}), cancel: cancel}
		commitPush.run.Store(run)
		go func() {
			defer close(run.done)
			defer cancel()
			commit, bundle, asked := r.askWip(sessCtx, t, s, ns, podName, workerStop, true)
			close(run.asked)
			if bundle == "" {
				// a pod that held its work back (503) is asked again after
				// the gap; a refusal waits for another HEAD
				commitPush.failed.Store(asked.askFailed)
				commitPush.retry.Store(asked.unpushed != "" && asked.refusal == "" && !asked.askFailed)
				return
			}
			defer os.Remove(bundle) // #nosec G104 -- the shipped bundle's temporary file
			select {
			case interimSlot <- struct{}{}:
				defer func() { <-interimSlot }()
			default:
				log.Printf("task %s: session %s: the interim push of commit %s found the slot taken: a later tick asks again", t.ID, s.id, head)
				commitPush.retry.Store(true)
				return
			}
			// checked in the slot, which every other interim push waits for
			stopped := false
			select {
			case <-workerStop:
				stopped = true
			default:
			}
			if stopped || commitPush.closed.Load() || commitPush.ended.Load() || commitPush.gen.Load() != gen {
				log.Printf("task %s: session %s: the interim push of commit %s drops its work: a push begun since takes newer work, or the session ended", t.ID, s.id, head)
				commitPush.retry.Store(true)
				return
			}
			// the bundle in hand, the landing runs to its own bound, the
			// session's end cutting it only when it waits too long
			landCtx, landed := context.WithTimeout(cut, commitLandBound)
			defer landed()
			r.landWip(landCtx, t, s, commit, bundle, commitPush.ended.Load)
		}()
	}
	if ask, held := r.heldAtStart(ctx, t, s); held {
		if end, err := onTrip(sup.AgentAsk(ask)); end {
			return out, err
		}
	}
	tick := time.NewTicker(r.supervisionTick(supCfg))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case esc := <-escalations:
			if end, err := onTrip(sup.AgentAsk(esc)); end {
				return out, err
			}
		case <-workerStop:
			stopAt = time.Now()
			err := shutdown()
			return out, err
		case <-tick.C:
			// another attempt took the session over: it supervises, this one
			// leaves the pod to it
			if l, ok, err := r.store.LiveSession(ctx, t.ID); err == nil && ok && l.Owner != s.owner {
				out.superseded = true
				return out, errSuperseded
			}
			// a raise in the last tick before the deadline counts before the
			// wall clock does
			cur, read := r.takeRaise(ctx, t, s, watch, sup, &deadline)
			trip := sup.Tick(time.Now())
			if trip == nil && read {
				trip = r.watchLimits(ctx, t, s, ns, podName, watch, sup, cur)
			}
			if trip != nil {
				if end, err := onTrip(trip); end {
					return out, err
				}
			}
			startCommitPush()
		case line, ok := <-lines:
			if !ok {
				// a cancellation answers as itself even when the log ended
				// with it: the caller reads the difference (a cancel is the
				// workflow's decision, a closed log the worker's death)
				if err := ctx.Err(); err != nil {
					return out, err
				}
				if out.result == nil {
					out.noResult = ended("pod exited without a result")
				}
				return out, nil
			}
			ev, done := read(line)
			if done {
				// a stop factoryd did not send is the cluster's SIGTERM
				if out.result.Stopped && !factoryStopped() {
					keepDeath(deathNow(false))
				}
				if trip := sup.EndedOnCut(r.canClimb(s)); trip != nil && r.holds(ctx, t.ID, s.owner) {
					d := *trip.Decided
					out.trip, out.decision, out.digest = r.abandon(recorder, trip), &d, digest.digest().Summary()
					r.recordDecision(ctx, t, s, recorder, trip, d, nil, false, out.digest)
					if d.Action == sessionfacts.ActionRetryStronger {
						r.recordSwitch(ctx, t.ID, s.id, s.model, sup, trip, d)
						r.commentDecision(ctx, t, s, trip, d, out.digest, "The next session starts on the stronger model.")
					}
				}
				return out, retry
			}
			if ev == nil {
				continue
			}
			if err := r.store.SetLiveSessionLines(ctx, t.ID, consumed); err != nil {
				log.Printf("task %s: record the lines consumed of session %s: %v", t.ID, s.id, err)
			}
			now := time.Now()
			if !now.Before(deadline) {
				// an event past the deadline trips the wall clock: a raise
				// since the last tick counts first
				r.takeRaise(ctx, t, s, watch, sup, &deadline)
			}
			if h, ok := ev.Detail["head"].(string); ev.Kind == harness.EventCheckpoint && ok {
				commitPush.head = ""
				if wipCommitID.MatchString(h) {
					commitPush.head = h
				}
			}
			digest.add(*ev, now)
			if exit, ok := detailInt(*ev, "exit"); ok && ev.Kind == harness.EventCommand && detailString(*ev, "tool") == "check" {
				refused.Check(detailString(*ev, "output"), exit != 0)
			}
			trip := sup.Event(*ev, now)
			if n := sup.TakeNudge(); n != nil && trip == nil && r.holds(ctx, t.ID, s.owner) {
				trip = r.nudge(ctx, t, s, sup, ns, podName, s.messageToken, *n)
			}
			progress(events)
			if trip != nil {
				if end, err := onTrip(trip); end {
					return out, err
				}
			}
			startCommitPush()
		}
	}
}

// delivered reports whether *lines holds a line of the pod's that is an
// envelope, without waiting: a line it takes goes back to the head of
// *lines.
func delivered(ctx context.Context, lines *chan []byte) bool {
	var line []byte
	select {
	case l, ok := <-*lines:
		if !ok {
			return false
		}
		line = l
	default:
		return false
	}
	rest, head := *lines, make(chan []byte)
	go func() {
		defer close(head)
		for l, ok := line, true; ok; l, ok = <-rest {
			select {
			case head <- l:
			case <-ctx.Done():
				return
			}
		}
	}()
	*lines = head
	var env harness.WorkerEnvelope
	return json.Unmarshal(line, &env) == nil && (env.Event != nil || env.Result != nil)
}

// judgedAsk: the agent's ask of kind goes to the session's check-in.
func judgedAsk(kind string) bool { return kind == cases.AskCut || kind == cases.AskClose }

// keepOn is the agent's answer when the check-in judges its cut or its
// close and lets the session go on: the check-in's reason, and what to do.
// It is "" for every other trip.
func keepOn(kind sessionfacts.TripKind, reason string) string {
	if reason = strings.TrimSuffix(strings.TrimSpace(reason), "."); reason != "" {
		reason = ": " + reason
	}
	switch kind {
	case sessionfacts.TripAgentCut:
		return "The check-in keeps this card whole" + reason + ". Finish it as one card."
	case sessionfacts.TripAgentClose:
		return "The check-in keeps this card open" + reason + ". Make the change the card asks for."
	}
	return ""
}

// checkinBlock runs the check-in the workflow asked of the session's
// start, inside the session's own pod and before its coding conversation:
// the limits are read before anything is bought, the parent session's
// record is delivered whole to the pod and its tail to the conversation,
// and a human or dropped-all decision stops the pod with nothing of the
// conversation spent. stop says the session ends here. factoryd's stop
// lets the call in flight end and makes no call after it, and the session
// ends with errStoppedBeforeBrief.
func (r *session) checkinBlock(ctx context.Context, t kernel.Task, s sessionSpec, ns, pod string, workerStop <-chan struct{}, deadline time.Time, parentRecord func() ([]byte, error)) (*gateresults.CheckInOutcome, bool, error) {
	limits := s.policy.Limits
	ask := *s.checkInAsk
	ask.ParentSession = s.parent
	brief := func(note string) {
		if r.pushBrief(ctx, workerStop, t.ID, ns, pod, s.messageToken, note, r.sessionDigest(ctx, t, s), priorState(s, parentRecord), s.proofs, s.dropped, s.images) {
			s.briefed()
		}
	}
	if r.callModel(t, policy.PurposeCheckin) == "" {
		brief("")
		return nil, false, nil
	}
	callTask, eurLeft, err := r.checkinMoney(ctx, t)
	if err != nil {
		log.Printf("task %s: the check-in's chat task: %s", t.ID, r.scrub(err.Error()))
		rec := &sessionfacts.CheckInRecord{Model: r.callModel(t, policy.PurposeCheckin), Session: s.id, ParentSession: s.parent, Moment: ask.Moment,
			Decision: sessionfacts.CheckHandover, Reason: sessionfacts.CheckinRefusedReason + r.scrub(err.Error())}
		brief("")
		return &gateresults.CheckInOutcome{Decision: sessionfacts.CheckHandover, Record: rec}, false, nil
	}
	if alias := r.callModel(t, policy.PurposeCheckin); alias != "" {
		tl, err := r.objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
		if err != nil {
			log.Printf("task %s: the check-in's timeline: %s", t.ID, r.scrub(err.Error()))
		}
		_, ask.Open = ReviewFindingsOf(tl)
		if t.PRNumber > 0 {
			ask.Conflict = standingConflict(tl, s.startRef)
		}
		var parent []byte
		if s.parent != "" {
			if rec, err := parentRecord(); err == nil {
				parent = rec
				if err := r.postWorkerUntil(ctx, workerStop, ns, pod, s.messageToken, "/records",
					map[string]string{"session": s.parent, "record": string(rec)}, checkinBriefWait); err != nil && !errors.Is(err, errWorkerStop) {
					log.Printf("task %s: deliver session %s's record to the pod: %v", t.ID, s.parent, err)
				}
			}
		}
		tools := &runnerTools{r: r, taskID: t.ID, ns: ns, pod: pod, token: s.messageToken, parent: parent, head: s.startRef, ask: &ask}
		ctx := rollStop(ctx, workerStop)
		out := r.judged(ctx, t, s, &ask, eurLeft, func(eurLeft float64) gateresults.CheckInOutcome {
			ask.Pace, ask.CostState = r.pace(ctx, t, s, time.Now(), deadline), r.costState(ctx, t, limits.GateReserve())
			row, now := r.cardNow(ctx, t, s)
			tools.facts = checkinFacts(row, now, wipOutcome{})
			return r.RunCheckin(ForCard(ctx, t), callTask, alias, &ask, CutTail(parent, limits.CheckinTailBytes()), r.Checkin, tools,
				limits.CheckinCallCap(), eurLeft, limits.CheckinHandoverCap(), startCheckinTime(limits, s.pastCheckin(deadline.Add(s.checkinExtra))))
		})
		if out.Reason == checkinRolled {
			return nil, false, errStoppedBeforeBrief
		}
		if out.Record != nil {
			out.Record.Session = s.id
		}
		if out.Decision == sessionfacts.CheckHandover {
			brief(out.Handover)
			return &out, false, nil
		}
		return &out, true, nil
	}
	// no model under the check-in's purpose: the session runs as if no
	// check-in was asked, and its brief carries no handover note
	brief("")
	return nil, false, nil
}

// checkinRolled is the words of a start check-in factoryd's stop ended
// before its next call (rollStop).
const checkinRolled = "factoryd stops: the next factoryd runs the check-in again"

// rollStop is ctx with a call stop that speaks once workerStop is closed:
// the check-in's call in flight runs to its end, which a cut would bill
// whole, and no call follows it.
func rollStop(ctx context.Context, workerStop <-chan struct{}) context.Context {
	return WithCallStop(ctx, func() string {
		if stopped(workerStop) {
			return checkinRolled
		}
		return ""
	})
}

// checkinTook is the time a start check-in took that the session's deadline
// moves out by: all of it, up to the extra the workflow gave the session.
func checkinTook(ck *gateresults.CheckInOutcome, extra time.Duration) time.Duration {
	if ck == nil || ck.Record == nil {
		return 0
	}
	return min(ck.Record.Duration, extra)
}

// startCheckinTime is a start check-in's time cap: the policy's, cut at
// the session's deadline, which sits activityio.SessionGrace before the activity's,
// the room the time cap's stop takes to land; 0 once the deadline passed.
func startCheckinTime(limits policy.Limits, deadline time.Time) time.Duration {
	return max(0, min(limits.CheckinTimeCap(), time.Until(deadline).Round(time.Second)))
}

// pace states where the card stands for a check-in, from a fresh read of
// its row (cardNow): the spend and the session cap with an extend's
// raises, the agent time of the earlier sessions plus this one's. A report
// session has no card bound and no session count: nil.
func (r *session) pace(ctx context.Context, t kernel.Task, s sessionSpec, started, deadline time.Time) *sessionfacts.Pace {
	if s.report {
		return nil
	}
	t, s = r.cardNow(ctx, t, s)
	return &sessionfacts.Pace{SpentEUR: t.EnforcedSpent(), BudgetEUR: t.BudgetEUR,
		ReserveEUR: s.policy.Limits.GateReserve(), SpentMinutes: int((t.Usage.AgentTime + time.Since(started)).Minutes()), LeftMinutes: int(time.Until(deadline).Minutes()),
		Attempt: s.attempt, Sessions: s.sessions}
}

// cardNow is the card's row read afresh, t where it cannot be read, and s
// with the session cap the row holds: the cap the session started under,
// at t, plus every session an extend added since.
func (r *session) cardNow(ctx context.Context, t kernel.Task, s sessionSpec) (kernel.Task, sessionSpec) {
	row, ok, err := r.store.Task(ctx, t.ID)
	if err != nil || !ok {
		return t, s
	}
	s.sessions += row.Usage.SessionsAdded() - t.Usage.SessionsAdded()
	return row, s
}

// judged runs the check-in through run, which builds its pace from the
// card's row, with eurLeft of the judgment budget, and again while the
// answer hands up and the row holds a higher session cap than the pace
// that answer read: an extend answered the hand-up during
// the conversation. Each run after the first reads the judgment budget
// again. The record holds every run's calls, cost and time.
func (r *session) judged(ctx context.Context, t kernel.Task, s sessionSpec, ask *gateresults.CheckInAsk, eurLeft float64, run func(eurLeft float64) gateresults.CheckInOutcome) gateresults.CheckInOutcome {
	began := time.Now()
	out := run(eurLeft)
	for out.Decision == cases.RungHandUp && ask.Pace != nil {
		read, now := ask.Pace, r.pace(ctx, t, s, time.Now(), time.Now())
		if now.Sessions <= read.Sessions {
			break
		}
		log.Printf("task %s: session %s: the check-in handed up on %d sessions, and the card now holds %d: it judges again",
			t.ID, s.id, read.Sessions, now.Sessions)
		if _, left, err := r.checkinMoney(ctx, t); err != nil {
			eurLeft -= out.Record.CostEUR
			log.Printf("task %s: session %s: the judgment budget could not be read again, so the check-in states %.2f EUR, the first figure less the first run's cost: %s",
				t.ID, s.id, eurLeft, r.scrub(err.Error()))
		} else {
			eurLeft = left
		}
		first := out.Record
		out = run(eurLeft)
		out.Record.Calls = append(first.Calls, out.Record.Calls...)
		out.Record.ToolCalls += first.ToolCalls
		out.Record.Duration += first.Duration
	}
	// the ledger books a call its caller cut, which no response reports
	if eur, err := r.ledger.CheckinSpent(ctx, t.ID, began); err != nil {
		log.Printf("task %s: session %s: the check-in's cost in the ledger: %s", t.ID, s.id, r.scrub(err.Error()))
	} else {
		out.Record.CostEUR = eur
	}
	return out
}

// costState assembles the cost and state block from the store: the task
// row's figures and status, and the model-call and token totals of its
// audit rows. Never from the agent; nil when the totals cannot be read.
// SpentEUR is the settled spend and HeldEUR what outstanding calls hold.
// RemainingEUR is the room a session has: the budget less the spend and
// the holds (Task.Left), less the reserve (ReserveEUR, the review's and the
// audit's), through policy.SessionHeadroom and clamped at 0, as the pace's
// left reads it. The gates' supervisor passes no reserve.
func (r *session) costState(ctx context.Context, t kernel.Task, reserve float64) *sessionfacts.CostState {
	if fresh, ok, err := r.store.Task(ctx, t.ID); err == nil && ok {
		t = fresh
	}
	totals, err := r.store.TaskCallTotals(ctx, t.ID)
	if err != nil {
		log.Printf("task %s: read the call totals: %v", t.ID, err)
		return nil
	}
	return &sessionfacts.CostState{BudgetEUR: t.BudgetEUR, SpentEUR: t.SpentEUR, HeldEUR: t.HeldEUR, RemainingEUR: math.Round(max(policy.SessionHeadroom(t.Left(), reserve), 0)*100) / 100, ReserveEUR: reserve,
		Calls: totals.Calls, PromptTokens: totals.PromptTokens, CachedTokens: totals.CachedTokens, OutputTokens: totals.OutputTokens,
		State: t.Status}
}

func (r *session) ownerID() string {
	return rand.Text()[:8]
}

// takeLive takes over the session an earlier attempt of the activity
// (s.activity) left running in its pod: live is its row, now s.owner's. A
// session a stopped factoryd detached from runs on there, and a pod that
// finished meanwhile still holds the result line nobody read. gone is the
// row of a pod of this activity that is no more. Another activity's row, a
// session that ended without its release or a pod whose delete is pending,
// is no session of this one: it goes, and its pod with the fresh start's
// namespace, unread.
func (r *session) takeLive(ctx context.Context, taskID string, s *sessionSpec) (live, gone *sessionfacts.LiveSession, err error) {
	l, ok, err := r.store.LiveSession(ctx, taskID)
	if err != nil {
		return nil, nil, named("live session", err)
	}
	if !ok {
		return nil, nil, nil
	}
	phase, _, _, perr := r.kube.PodStatus(ctx, l.Namespace, l.Pod)
	own := l.Activity == s.activity
	switch {
	case perr != nil && !errors.Is(perr, kernel.ErrNotFound):
		// an unknown status is no dead pod: nothing is deleted or
		// revoked, and the activity runs again
		return nil, nil, named("pod status", perr)
	case perr == nil && own && slices.Contains([]string{"Running", "Pending", "Succeeded", "Failed"}, phase):
		// the takeover is a compare-and-set: a row another attempt took
		// since the read is theirs, and this attempt starts fresh
		taken, err := r.store.TakeLiveSession(ctx, taskID, l.Owner, s.owner)
		if err != nil {
			return nil, nil, named("live session", err)
		}
		if taken {
			return &l, nil, nil
		}
		return nil, nil, nil
	case perr == nil && own:
		// the phase Unknown, or none: the node may be lost while the
		// pod runs, so it is no dead pod either
		return nil, nil, named("pod status", fmt.Errorf("pod %s is in phase %q", l.Pod, phase))
	}
	if err := r.store.DeleteLiveSession(ctx, taskID); err != nil {
		return nil, nil, named("live session", err)
	}
	if own {
		return nil, &l, nil
	}
	return nil, nil, nil
}

// rowModel is the model a reattached session of t runs on: the row holds
// it, as a climb in place moved the worker and the row, and the activity's
// input still names the start model. No climb or cheap cap arms again.
func rowModel(t kernel.Task, model string) string {
	if t.ModelAlias != "" && t.ModelAlias != policy.AliasOf(model) {
		return policy.OnAlias(model, t.ModelAlias)
	}
	return model
}

// dropLive ends the session an earlier attempt left running for task
// taskID, whose answer is stored: its row, its pod and its credentials.
func (r *session) dropLive(ctx context.Context, taskID string) error {
	if _, ok, err := r.store.LiveSession(ctx, taskID); err != nil || !ok {
		return err
	}
	r.forgetNamespace(ctx, taskID)
	if err := r.completion.reconcile(ctx, taskID); err != nil {
		return err
	}
	return r.store.DeleteLiveSession(ctx, taskID)
}

// holds: the card's live session row still names this attempt, answered by
// the owner's compare-and-set on the row, which changes nothing. A row that
// cannot be read, or that is gone, is not a row this attempt holds. Every
// action of an attempt on the session asks first.
func (r *session) holds(ctx context.Context, taskID, owner string) bool {
	ok, err := r.store.TakeLiveSession(ctx, taskID, owner, owner)
	return err == nil && ok
}

// cuttable: the planner can cut the rest of the session's card into
// smaller cards: a plan's card or its successor goes back to its plan, a
// direct card only where its project's process has a plan track. A report
// and a planner session write no card's code, and a card outside the
// work bound is no card to cut.
func cuttable(t kernel.Task, s sessionSpec) bool {
	return !s.report && !s.planner && t.Kind == "agent" && !plans.IsUnbound(t) && (kernel.IsPlanCard(t) || s.planTrack)
}

// closeOffered: the check-in may close the session's card, because the run
// handles the close, the card is outside a plan, and the session starts
// from the card's base, so its branch holds no work.
func closeOffered(s sessionSpec) bool {
	return s.close && s.cardRole == "" && s.startRef == s.base
}

// sessionDigest is the card's digest a session after the first reads
// after its handover, "" for the first session and for a report.
func (r *session) sessionDigest(ctx context.Context, t kernel.Task, s sessionSpec) string {
	if s.parent == "" || s.report {
		return ""
	}
	d, err := r.CardDigest(ctx, t.ID)
	if err != nil {
		log.Printf("task %s: digest for session %s's brief: %s", t.ID, s.id, r.scrub(err.Error()))
		return ""
	}
	return r.scrub(d.Render())
}

// clusterFacts is the reader of cluster_facts over the runner's stores.
func (r *session) clusterFacts() ClusterFactsReader {
	return ClusterFactsReader{Store: r.cfg.Cluster, Live: r.store, Kube: r.kube}
}

// cheapAttemptCap is how long the start rung's first attempt has to push
// before the session climbs in place (roadmap 222, item 5).
const cheapAttemptCap = 8 * time.Minute

// frontier: a session on model runs above the ladder's start rung, on the
// stronger rung or a class's session_model, and starts on the frontier
// floor (budget.session_floor_frontier_eur).
func (r *session) frontier(model string) bool {
	return policy.AliasOf(model) != policy.AliasOf(r.cfg.Models.Start)
}

// canClimb: the session runs on the ladder's start and a stronger rung
// exists to switch to.
func (r *session) canClimb(s sessionSpec) bool {
	return s.model == r.cfg.Models.Start && r.cfg.Models.Stronger != "" && r.cfg.Models.Stronger != s.model
}

// watchLimits sends the agent what its card's row cur owes it: the line on
// a raise the session took and the warning it is due; a line the pod did
// not take stays due, and only its first failure is recorded on the
// timeline. Then the spend check.
func (r *session) watchLimits(ctx context.Context, t kernel.Task, s sessionSpec, ns, pod string, w *limitWatch, sup *Supervisor, cur kernel.Task) *sessionfacts.Trip {
	for _, wn := range w.due(cur.EnforcedSpent(), cur.BudgetEUR, time.Now()) {
		p, err := prompts.Build("limit-note", wn.text)
		if err == nil {
			err = r.messageWorker(ctx, ns, pod, s.messageToken, p)
		}
		if err == nil || !w.failed[wn.kind] {
			detail := map[string]any{"session": s.id}
			if err != nil {
				detail["error"] = err.Error()
			}
			r.record(ctx, t.ID, "message", detail)
		}
		if err != nil {
			w.failed[wn.kind] = true
			log.Printf("task %s: send the %s warning: %v", t.ID, wn.kind, err)
			continue
		}
		w.sent(wn.kind)
	}
	return sup.Spent(cur.EnforcedSpent(), cur.BudgetEUR)
}

// recordLines is a session's record as transcript_read and
// transcript_search show it: each line by its number, from 1.
func recordLines(record []byte) []string {
	lines := strings.Split(strings.TrimSuffix(string(record), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	for i, l := range lines {
		lines[i] = strconv.Itoa(i+1) + " " + l
	}
	return lines
}

// recordLine is line n of a session's record, as transcript_read shows
// it, by its number from 1.
func recordLine(record []byte, n int) (string, error) {
	shown := recordLines(record)
	if n < 1 || n > len(shown) {
		return "", fmt.Errorf("the session's record holds %d lines, not %d", len(shown), n)
	}
	return strings.TrimPrefix(shown[n-1], strconv.Itoa(n)+" "), nil
}

// recordRead is the line of a session's record an evidence read names, as
// the evidence keeps it: by its number the line whole (recordEvidence), by
// a text the first line that shows it (recordText).
func recordRead(record []byte, args map[string]any) (string, error) {
	if text, _ := args["text"].(string); text != "" {
		return recordText(record, text)
	}
	n := argInt(args["record"])
	line, err := recordLine(record, n)
	if err != nil {
		return "", err
	}
	return recordEvidence(n, line), nil
}

// ownKinds and ownFields are where a line of a record holds the model's
// own words: a model call's text and reasoning, a call's arguments, a
// command's line. A text read never finds its text there, so a session
// cannot cite what it wrote itself as what a tool showed it.
var (
	ownKinds  = []harness.EventKind{harness.EventModelCall, harness.EventModelRunning, harness.EventToolRunning, harness.EventStreaming, harness.EventThinking}
	ownFields = []string{"args", "command"}
)

// recordText is the first line of a session's record that shows text
// outside the model's own words (ownKinds, ownFields), as the evidence keeps it: the
// line's number, what put the text there and in which field, and the text
// with up to 200 bytes on each side, so its reader sees the text itself
// and where it came from.
func recordText(record []byte, text string) (string, error) {
	for i, line := range strings.Split(strings.TrimSuffix(string(record), "\n"), "\n") {
		var ev harness.Event
		if json.Unmarshal([]byte(line), &ev) != nil || slices.Contains(ownKinds, ev.Kind) {
			continue
		}
		for _, field := range slices.Sorted(maps.Keys(ev.Detail)) {
			s, ok := ev.Detail[field].(string)
			at := strings.Index(s, text)
			if !ok || at < 0 || slices.Contains(ownFields, field) {
				continue
			}
			source := "the " + string(ev.Kind)
			switch ev.Kind {
			case harness.EventCommand:
				command, code := commandExit(ev)
				source = fmt.Sprintf("the command $ %s (exit %s)", command, code)
			case harness.EventToolCall:
				tool, _ := ev.Detail["tool"].(string)
				source = "the tool " + tool
			}
			return fmt.Sprintf("record %d: %s, its %s: %s%s", i+1, source, field, textutil.Tail(s[:at], recordTextContext),
				textutil.Truncate(s[at:], len(text)+recordTextContext)), nil
		}
	}
	return "", fmt.Errorf("no line of the session's record shows %q where a tool or a command put it (the match is exact and case-sensitive)", text)
}

// recordTextContext is how much of a field a text read keeps on each side
// of the text, in bytes.
const recordTextContext = 200

// recordEvidence is line n of a session's record as a verdict keeps it: a
// command's line with its command, its exit and the tail of its output,
// any other line as the record shows it.
func recordEvidence(n int, line string) string {
	var ev harness.Event
	if json.Unmarshal([]byte(line), &ev) == nil && ev.Kind == harness.EventCommand {
		command, code := commandExit(ev)
		output, _ := ev.Detail["output"].(string)
		return fmt.Sprintf("record %d: $ %s\n(exit %s)\n%s", n, command, code, textutil.Tail(strings.TrimSpace(output), evidenceOutputCap))
	}
	return fmt.Sprintf("record %d: %s", n, line)
}

// commandExit are a command line's command, cut at evidenceOutputCap, and
// its exit, "not recorded" when the line has none.
func commandExit(ev harness.Event) (command, code string) {
	command, _ = ev.Detail["command"].(string)
	exit, recorded := ev.Detail["exit"]
	code = "not recorded"
	if recorded {
		code = fmt.Sprint(exit)
	}
	return textutil.Truncate(command, evidenceOutputCap), code
}

// evidenceOutputCap bounds the tail of a command's output a verdict
// keeps, and the command itself.
const evidenceOutputCap = 600
