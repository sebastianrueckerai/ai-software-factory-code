package factoryd

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// liveSession takes the agent's escalations: ch is unbuffered, so a send
// completes only when the session reads it; done closes when the session
// takes no more. worker is where a writer's message to it goes.
type liveSession struct {
	ch     chan cases.AgentAsk
	done   chan struct{}
	worker sessionWorker
	// replan, hold: an ask of that kind is on its way to the session or
	// was taken.
	replan, hold bool
	// since is when the session registered, its clone made before that.
	since time.Time
}

// sessionWorker is a running session's pod and the bearer of its worker's
// message endpoint; report marks a report session, whose card restarts on
// no image, cuttable a session whose card the planner can cut (cuttable),
// closable one whose card its check-in may close (closeOffered), and holdStop
// one whose run takes a held stop (SessionInput.HoldStop).
type sessionWorker struct {
	session, ns, pod, token              string
	report, cuttable, closable, holdStop bool
	// record is the session's record so far and head the commit it started
	// from, which an answer_finding's evidence reads
	record func() []byte
	head   string
}

// ErrSessionStarting: the task's session is in its start check-in, which
// decides whether its agent starts.
var ErrSessionStarting = errors.New("the task's session is in its start check-in")

// SessionStartingError is ErrSessionStarting with the time the start
// check-in began.
type SessionStartingError struct{ Since time.Time }

func (e *SessionStartingError) Error() string {
	return ErrSessionStarting.Error() + " since " + e.Since.UTC().Format(time.RFC3339)
}

func (e *SessionStartingError) Unwrap() error { return ErrSessionStarting }

// errReplanAsked: the task's running session took a replan ask already,
// or one is on its way, and stops for it.
var errReplanAsked = errors.New("the session already stops for a replan")

// ErrNoImageWait refuses a report session's request_tool: its card
// restarts on no image.
var ErrNoImageWait = errors.New("this session cannot wait for a new image: finish with what the sandbox has")

// ErrNoCut refuses the agent's cut of a session whose card cannot be cut
// (cuttable).
var ErrNoCut = errors.New("this card cannot be cut: finish it as it is, or escalate")

// ErrNoClose refuses the agent's close of a session whose card cannot
// close (closeOffered).
var ErrNoClose = errors.New("this card cannot close: it is on a plan, or its branch holds work. Finish the card, or escalate")

// EscalateSession hands an agent's escalate to its task's running
// session, which stops the way a supervisor's escalate stops it, or its
// request_cut or request_close, which the session's check-in judges. It returns nil only
// once the session took the ask; a session that ends or stops first
// answers ErrNoLiveSession, a report session's request_tool
// ErrNoImageWait, a request_tool that cannot park ErrImageRequest
// (admitToolAsk), a revert that does not apply ErrCardRevert
// (AdmitCardRevert), a cut of a session that cannot be cut ErrNoCut, and a
// close of a session that cannot close ErrNoClose. A
// session takes one replan ask: a later one answers errReplanAsked at
// once. It takes one hold ask, and only when its run takes a held stop
// (SessionInput.HoldStop): a later one answers nil at once, as the session
// stops for the first, and a session without it answers ErrNoLiveSession,
// as a card between sessions does.
func (r *session) EscalateSession(ctx context.Context, taskID string, ask cases.AgentAsk) error {
	r.liveMu.Lock()
	ls, ok := r.live[taskID]
	ok = ok && (ask.Kind != cases.AskHold || ls.worker.holdStop)
	// once is the session's flag of its one ask of this kind
	var once *bool
	switch {
	case ok && ask.Kind == cases.AskReplan:
		once = &ls.replan
	case ok && ask.Kind == cases.AskHold:
		once = &ls.hold
	}
	asked := once != nil && *once
	if once != nil {
		*once = true
	}
	r.liveMu.Unlock()
	switch {
	case !ok:
		return sessionfacts.ErrNoLiveSession
	case asked && ask.Kind == cases.AskHold:
		return nil
	case asked:
		return errReplanAsked
	case ask.Kind == cases.AskTool && ls.worker.report:
		return ErrNoImageWait
	case ask.Kind == cases.AskCut && !ls.worker.cuttable:
		return ErrNoCut
	case ask.Kind == cases.AskClose && !ls.worker.closable:
		return ErrNoClose
	case ask.Kind == cases.AskTool:
		if err := r.admitToolAsk(ctx, taskID, ask.Tool); err != nil {
			return err
		}
	case ask.Kind == cases.AskRevert:
		merge, err := r.AdmitCardRevert(ctx, taskID, ask.Card)
		if err != nil {
			return err
		}
		ask.Merge = merge
	}
	select {
	case ls.ch <- ask:
		return nil
	case <-ls.done:
		return sessionfacts.ErrNoLiveSession
	case <-ctx.Done():
		if once != nil {
			r.liveMu.Lock()
			*once = false
			r.liveMu.Unlock()
		}
		return ctx.Err()
	}
}

// heldAtStart is the hold ask of card t's session s as it registers for
// asks: a press during its start check-in found no session to ask. It
// takes the session's one hold ask, so a press that races it asks
// nothing; false when s takes no held stop, no hold stands, or a press's
// ask is on its way. The close of t's plan stops s first, as a replan does:
// the pass that stops its cards found no session either.
func (r *session) heldAtStart(ctx context.Context, t kernel.Task, s sessionSpec) (cases.AgentAsk, bool) {
	if why, err := closedPlanWait(ctx, r.store, t); err != nil {
		log.Printf("task %s: session %s: read its plan's close: %s", t.ID, s.id, r.scrub(err.Error()))
	} else if why != "" && kernel.IsPlanCard(t) {
		return cases.AgentAsk{Kind: cases.AskReplan, Reason: why}, true
	}
	if !s.holdStop {
		return cases.AgentAsk{}, false
	}
	cur, ok, err := r.store.Task(ctx, t.ID)
	line := ""
	if err == nil && ok {
		line, err = cardHoldWait(ctx, r.store, cur)
	}
	if err != nil {
		log.Printf("task %s: session %s: read the card's hold: %s", t.ID, s.id, r.scrub(err.Error()))
	}
	if line == "" {
		return cases.AgentAsk{}, false
	}
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	if ls, ok := r.live[t.ID]; ok && ls.worker.session == s.id && !ls.hold {
		ls.hold = true
		return holdAsk(*cur.Hold), true
	}
	return cases.AgentAsk{}, false
}

// HoldSession tells the session of held card taskID that a merge at merged took
// work that it builds on off main: live into one at work, whose clone is older than
// that merge, else later for the next one. Nothing in the sandbox fetches a newer
// main, so only a clone made after the merge can bring that main into the branch,
// by the agent's own merge or the worker's record of it: its session stops for hold
// h, as heldAtStart stops one that registers later.
func (r *session) HoldSession(ctx context.Context, taskID string, h kernel.CardHold, merged time.Time, live, later string) error {
	r.liveMu.Lock()
	ls, ok := r.live[taskID]
	newer := ok && !ls.since.Before(merged)
	r.liveMu.Unlock()
	if !newer {
		if err := r.MessageSession(ctx, taskID, kernel.FactoryDecider, live); err == nil {
			return nil
		}
		return r.KeepMessage(ctx, taskID, kernel.FactoryDecider, later)
	}
	go func() { // a session that pushes reads no ask until it ends
		ctx := metrics.Detached(ctx)
		ask, cancel := context.WithTimeout(ctx, HoldAskWait)
		defer cancel()
		if err := r.EscalateSession(ask, taskID, holdAsk(h)); err != nil && !errors.Is(err, sessionfacts.ErrNoLiveSession) {
			log.Printf("task %s: stop its session for its hold: %s", taskID, r.scrub(err.Error()))
		}
		// past the session's last model step, so its next session reads it
		if err := r.timeline.Append(ctx, taskID, "message", map[string]any{"session": ls.worker.session, "from": kernel.FactoryDecider, "text": r.Scrub.String(later)}); err != nil {
			log.Printf("task %s: keep the message on its hold: %s", taskID, r.scrub(err.Error()))
		}
	}()
	return nil
}

// AdmitAsk passes an agent's escalation or information request on card t
// through the filing door as an ask on the card: the question is the ask,
// and a request for information's needs is its why line. An escalation's
// reason is the story the agent tells: the door reads it for nothing,
// its length is bounded where the call is checked (maxEscalationText),
// and the face shows it whole. A refusal goes back to the agent, until
// its brief.Tries-th try, which asks with the words as written, each field
// that still broke a rule marked unchecked: no code changes an agent's
// words on their way to a human, and the agent keeps its one way to ask.
func (r *session) AdmitAsk(ctx context.Context, t kernel.Task, ask cases.AgentAsk) (unchecked []string, err error) {
	refs, err := r.BotRefs(ctx, r.cfg.Policy().Tree, t)
	if err != nil {
		return nil, err
	}
	key := escalateBriefKey(t.ID)
	why, field := "", "needs"
	if ask.Kind == cases.AskInfo {
		why = ask.Needs
	}
	try := r.briefs.Try(key)
	unchecked, err = brief.PassAsk(ask.Question, why, field, refs, try)
	if err != nil {
		r.briefs.Refused(key)
		return nil, err
	}
	r.briefs.Reset(key)
	return unchecked, nil
}

// noteFiled holds the plan a running session filed through its last step's
// tool; takeFiled takes it, once: it is that session's answer, and a
// filing no session takes (one an earlier session left) does not outlive
// it.
func (r *session) noteFiled(taskID string, res plans.PlanResult) {
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	if r.filed == nil {
		r.filed = map[string]plans.PlanResult{}
	}
	r.filed[taskID] = res
}

func (r *session) takeFiled(taskID string) (plans.PlanResult, bool) {
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	res, ok := r.filed[taskID]
	delete(r.filed, taskID)
	return res, ok
}

// trackPod names the task's running sandbox pod for the gate supervisor
// until the returned func; a pod named already stays named.
func (r *session) trackPod(taskID, ns, name string) (untrack func()) {
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	if r.sandbox == nil {
		r.sandbox = map[string][2]string{}
	}
	// a runner pod a session starts leaves the session's pod named
	if _, ok := r.sandbox[taskID]; !ok {
		r.sandbox[taskID] = [2]string{ns, name}
	}
	return func() {
		r.liveMu.Lock()
		defer r.liveMu.Unlock()
		if r.sandbox[taskID] == [2]string{ns, name} {
			delete(r.sandbox, taskID)
		}
	}
}

// startCheckin marks the task's session as in its start check-in, which
// MessageSession names, until the returned func.
func (r *session) startCheckin(taskID string) (done func()) {
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	if r.starting == nil {
		r.starting = map[string]time.Time{}
	}
	since := time.Now()
	r.starting[taskID] = since
	return func() {
		r.liveMu.Lock()
		defer r.liveMu.Unlock()
		if r.starting[taskID].Equal(since) {
			delete(r.starting, taskID)
		}
	}
}

func (r *session) sandboxPod(taskID string) (ns, name string, ok bool) {
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	p, ok := r.sandbox[taskID]
	return p[0], p[1], ok
}

// liveSession registers a running session for EscalateSession and
// MessageSession until the returned func (idempotent) ends it.
func (r *session) liveSession(taskID string, worker sessionWorker) (<-chan cases.AgentAsk, func()) {
	ls := &liveSession{ch: make(chan cases.AgentAsk), done: make(chan struct{}), worker: worker, since: time.Now()}
	r.liveMu.Lock()
	if r.live == nil {
		r.live = map[string]*liveSession{}
	}
	r.live[taskID] = ls
	r.liveMu.Unlock()
	var once sync.Once
	return ls.ch, func() {
		once.Do(func() {
			r.liveMu.Lock()
			if r.live[taskID] == ls {
				delete(r.live, taskID)
			}
			r.liveMu.Unlock()
			close(ls.done)
		})
	}
}
