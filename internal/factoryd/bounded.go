package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// BoundedWorkflows is Workflows under the work bound (roadmap 225), the
// one admission step every start passes: a queued card starts only while
// fewer than its project's work_in_progress cards hold a work slot, no
// human's hold keeps it (CardHold), no pause of a part's move holds it
// (PartPause), no other update card of its project is
// ahead of it when it is one (updateWait), every card it depends on is merged or done (or
// one ended closed, which its workflow takes to a person), and its
// project's month budget has headroom; else it stays
// queued, holding no slot, until a slot frees (a finished or parked card
// pulls the queue's line, which hands the slot and the room to the card
// that waited longest, of any project) or the heal pass's sweep
// re-derives the same admission every minute. A card
// the bound leaves out (Task.TakesNoSlot: a roll, a factory pull request, a
// screening, a red main's repair card), a card past its start (every status but queued) and a queued
// card already admitted (its workflow died before running) start as
// before: no slot is taken, or the one it holds is its own. A card holds
// a slot while it runs or closes, while in review in any gate but the
// approval's, and while queued with its admission stamped (CountAdmitted,
// holdsSlot), but not while its run waits on a case a rung holds. A card parked on a person — waiting-human for an answer,
// waiting-poster for a fund after a cap, the approval gate for the merge —
// on a dependency (waiting-deps) or on its image (waiting-image) holds no
// slot (roadmap 233): the bound counts only what runs. Entering the
// approval gate or waiting-deps pulls the next queued card, and the card
// keeps its admission stamp, the time of its first admission. A card
// back from a wait takes its session start through the same counts
// (AdmitResume), with no room beyond them: at them the card
// waits queued, holding no slot, and the pull wakes the resumed cards, the
// oldest resumption first, before it starts any never-started card, which
// waits while a resumed card does. A card the nodes cannot take now is
// passed by a later one they can only where it takes none of the room the
// waiting card needs (queueLine.keeps), whatever their projects.
type BoundedWorkflows struct {
	Workflows
	// Store reads the card, its dependencies and its project's spend, and
	// counts its repository's work slots.
	Store Store
	// Policy reads the project's work_in_progress and month budget.
	Policy func() policy.Tree
	// Now is the clock of the month the budget counts; nil is time.Now.
	Now func() time.Time
	// Placer reads the room the nodes have left beside every pod on them
	// and every promise: an admitted card's room is promised to it
	// (promiseAdmitted) until its session pod takes it. Nil bounds nothing
	// but the projects (tests).
	Placer *Placer
	// Updates reads whose turn it is among a project's update cards; nil
	// bounds none (tests).
	Updates UpdateTurns
	// Timelines reads a plan's timeline, whose pending replan keeps the
	// plan's cards that never started queued. Nil holds none (tests).
	Timelines timelineReader
}

// UpdateTurns reads the turns of a project's update cards
// (kernel.IsUpdate).
type UpdateTurns interface {
	// UpdateTurn is the issue of the update card of t's project that t
	// waits on, 0 for none: one in flight, else the first of the queued
	// ones ahead of t, the highest priority, then the oldest. spentEUR is
	// what the project's update cards admitted since since spent.
	UpdateTurn(ctx context.Context, t kernel.Task, since time.Time) (ahead int64, spentEUR float64, err error)
}

// timelineReader reads a card's timeline by its key.
type timelineReader interface {
	Get(ctx context.Context, key string) ([]byte, error)
}

// The refusals admit records on a queued card beside the work bound's
// (admissionWait): it has no issue yet, it waits on an open dependency
// (QueueWaitsOn and the dependency's number, then QueuePlanFailed when it
// is the card's own plan and failed), its plan has a replan pending
// (QueuePlanReplan) or a record that could not be read (QueuePlanUnread),
// its project spent its month cap, or it is an update card and the update
// cards of the last updateDay spent the update routine's budget_eur. An
// update card behind another one of its project waits on it with
// QueueWaitsOn too. The plan of a card closed, so the card never starts and
// the next criteria pass stops it (QueuePlanClosed).
const (
	QueueWaitsOn    = "waits on #"
	QueueWaitsMain  = "waits on main"
	QueuePlanFailed = ", the plan, which failed: the plan's card asks"
	QueuePlanReplan = ", the plan: its new revision is not filed yet"
	QueuePlanClosed = ", the plan, which closed: the card stops"
	QueuePlanUnread = ", the plan: the factory could not read its record and tries again each minute"
	QueueMonthCap   = "project month cap"
	QueueUpdateCap  = "update budget"
)

// updateDay is the rolling window an update routine's budget_eur bounds.
const updateDay = 24 * time.Hour

// admitMu holds the count-and-stamp of an admission together: with one
// factoryd, two admissions can never take one slot (allDoneMu's pattern).
var admitMu sync.Mutex

func (w BoundedWorkflows) Start(ctx context.Context, taskID string) error {
	admit, err := w.admit(ctx, taskID)
	if err != nil || !admit {
		return err
	}
	return w.Workflows.Start(ctx, taskID)
}

// Signal to a card over the bound is not lost: the card stays queued, and
// the workflow that starts once a slot frees reconciles from Forgejo,
// where the signal's words (an answer, a change request) sit. A close
// passes the bound, for a card its dependencies or its budget may keep
// queued for good: the workflow it starts finds the issue closed and ends
// the card before any session, holding no slot.
func (w BoundedWorkflows) Signal(ctx context.Context, taskID, name string, sig activityio.TaskSignal) error {
	if name == stepnames.SignalSlotFree {
		room, err := w.slotRoom(ctx, taskID)
		if err != nil || !room {
			return err
		}
	}
	if name != stepnames.SignalIssueClosed {
		admit, err := w.admit(ctx, taskID)
		if err != nil || !admit {
			return err
		}
	}
	return w.Workflows.Signal(ctx, taskID, name, sig)
}

// admit reports whether task id's start takes the workflow as it is:
// true for every card out of the bound's reach, and for a queued card
// whose dependencies and project budget let it start under the bound,
// whose admission it stamps before the start, so the slot is held the
// moment it is taken. A refused card carries why on its row
// (SetQueueReason), which the admission's stamp clears.
func (w BoundedWorkflows) admit(ctx context.Context, taskID string) (bool, error) {
	t, ok, err := w.Store.Task(ctx, taskID)
	if err != nil || !ok {
		return true, err
	}
	if !waitsForSlot(t) {
		return true, nil
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	at := now()
	why, err := admissionWait(ctx, w.Store, w.Timelines, w.Policy(), at, t)
	if err != nil {
		return false, err
	}
	if why != "" {
		return false, w.Store.SetQueueReason(ctx, taskID, why, false, at)
	}
	var room *nodeRoom
	if !IsSlotFree(t) {
		room = readPlaces(ctx, w.Placer)
	}
	admitMu.Lock()
	defer admitMu.Unlock()
	why, err = startWait(ctx, w.Store, w.Placer, t)
	paused := why != ""
	if err == nil && !paused {
		why, err = w.updateWait(ctx, t, at)
	}
	if err != nil || why != "" {
		if err == nil {
			err = w.Store.SetQueueReason(ctx, taskID, why, paused, at)
		}
		return false, err
	}
	if !IsSlotFree(t) {
		why, factory, _, err := slotWait(ctx, w.Store, w.Policy(), room, t, false)
		if err != nil || why != "" {
			if err == nil {
				err = w.Store.SetQueueReason(ctx, taskID, why, factory, at)
			}
			return false, err
		}
	}
	if err := w.Store.SetAdmitted(ctx, taskID); err != nil {
		if errors.Is(err, errHeld) {
			return false, nil
		}
		return false, err
	}
	if room != nil {
		w.Placer.promiseAdmitted(ctx, t)
	}
	return true, nil
}

// updateWait is why update card t may not start at now, "" when it may and
// for every other card: another update card of its project is ahead of it,
// or the update cards of the last updateDay spent the budget of the
// project's update routine. The caller holds admitMu.
func (w BoundedWorkflows) updateWait(ctx context.Context, t kernel.Task, now time.Time) (string, error) {
	if !kernel.IsUpdate(t.Source) || w.Updates == nil {
		return "", nil
	}
	ahead, spent, err := w.Updates.UpdateTurn(ctx, t, now.Add(-updateDay))
	if err != nil {
		return "", err
	}
	if ahead != 0 {
		return QueueWaitsOn + strconv.FormatInt(ahead, 10), nil
	}
	if rt, ok := w.Policy().UpdateRoutine(t.Repository); ok && rt.BudgetEUR > 0 && spent >= rt.BudgetEUR {
		return QueueUpdateCap, nil
	}
	return "", nil
}

// slotRoom reports whether card taskID's project and the nodes have a
// session slot a resumed card may take, so a wake that could not start
// the card sends no signal.
func (w BoundedWorkflows) slotRoom(ctx context.Context, taskID string) (bool, error) {
	t, ok, err := w.Store.Task(ctx, taskID)
	if err != nil || !ok {
		return true, err
	}
	n, err := w.Store.CountAdmitted(ctx, t.Repository)
	if err != nil || n >= w.Policy().WorkInProgressOf(t.Repository) {
		return false, err
	}
	room := readPlaces(ctx, w.Placer)
	return room == nil || room.admits(t), nil
}

// slotWait is why card t, holding no slot, may not take one now, as the
// reason its row carries, "" when it may, whether it waits for a node's room
// (Task.QueueFactory), and how many resumed cards are ahead of it. A card waits while its project holds work_in_progress
// slots, while the nodes have no room left for its session pod beside the
// pods on them and the promises (room nil: no node bound),
// while a resumed card ahead of it keeps it from starting, and, never
// started, while a card ahead of it in the line, of any project, that
// waits for a slot does (queueLine.keeps, olderWaiter), and while a CI job that began to wait for
// room before it does (queueLine.jobsFirst). resumed is whether t is one
// back from a wait.
// The caller holds admitMu.
func slotWait(ctx context.Context, store Store, tree policy.Tree, room *nodeRoom, t kernel.Task, resumed bool) (why string, factory bool, ahead int, err error) {
	n, err := store.CountAdmitted(ctx, t.Repository)
	if err != nil {
		return "", false, 0, err
	}
	line := queueLine{room: room, held: map[string]int{}}
	if ahead, err = resumedAhead(ctx, store, tree, t, line); err != nil {
		return "", false, 0, err
	}
	jobs := line.jobsFirst(t)
	bound := tree.WorkInProgressOf(t.Repository)
	var older string
	if !resumed {
		if older, err = olderWaiter(ctx, store, tree, t, line, n < bound); err != nil {
			return "", false, 0, err
		}
	}
	reason := func(what string) string {
		if resumed {
			return fmt.Sprintf(cardfaces.ResumedWaitReason+"%s, %d ahead", what, ahead)
		}
		return kernel.WorkBoundReason + what
	}
	if n >= bound || ahead > 0 || older != "" || jobs > 0 {
		what := fmt.Sprintf("%d of %d", n, bound)
		switch {
		case resumed:
			what += " live"
		case ahead > 0:
			what += fmt.Sprintf(", %d resumed first", ahead)
		case older != "":
			what += ", " + older + " first"
		}
		if jobs > 0 && ahead == 0 && older == "" {
			what += fmt.Sprintf(", %d%s", jobs, kernel.CIJobsFirst)
		}
		return reason(what), false, ahead, nil
	}
	if room != nil {
		if !room.read {
			return reason("nodes unreadable"), false, ahead, nil
		}
		if !room.admits(t) {
			return sessionfacts.NodeWaitReason + room.wait("a session", room.need(t.Track)), true, ahead, nil
		}
	}
	return "", false, ahead, nil
}

// queueLine is the nodes' state an admission reads once, the room (nil
// while unbound), and the slots each project's cards hold, as open reads
// them.
type queueLine struct {
	room *nodeRoom
	held map[string]int
}

// open reports whether waiting card w, ahead of card t, may take a work
// slot under its project's work_in_progress: a card of t's own project
// always may, for t's count is its own, and a card of a project whose
// slots are all held takes none, so it is ahead of no one. The repair card of
// a red main takes no slot and always may.
func (l queueLine) open(ctx context.Context, store Store, tree policy.Tree, w, t kernel.Task) (bool, error) {
	if w.Repository == t.Repository || firstForRoom(w) {
		return true, nil
	}
	n, ok := l.held[w.Repository]
	if !ok {
		var err error
		if n, err = store.CountAdmitted(ctx, w.Repository); err != nil {
			return false, err
		}
		l.held[w.Repository] = n
	}
	return n < tree.WorkInProgressOf(w.Repository), nil
}

// keeps reports whether waiting card w, ahead of card t in the queue,
// keeps t from starting: w's session pod fits a node now, so it starts on
// its own pass, or the nodes are unbound or unread, or t's pod, on every
// node with room for it, would take room w waits for (nodeRoom.pick). A card t that fits no node now, or whose own pod
// or promise holds its room, is kept by no card the nodes cannot take,
// and a card w no node could ever hold keeps no one.
func (l queueLine) keeps(w, t kernel.Task) bool {
	switch {
	case l.room == nil || !l.room.read:
		return true
	case l.room.never(l.room.need(w.Track)):
		return false
	case l.room.admits(w):
		return true
	case l.room.running[l.room.namespace(t.ID)]:
		return false
	}
	_, kept := l.room.line(l.room.need(t.Track), []kube.PodNeed{l.room.need(w.Track)})
	return kept > 0
}

// jobsFirst is how many CI jobs that began to wait for room before card t
// (its QueueSince; every one when t waits in no queue yet) keep t from
// starting (nodeRoom.line). A card t whose own pod or promise holds its
// room is kept by none.
func (l queueLine) jobsFirst(t kernel.Task) int {
	if l.room == nil || !l.room.read || len(l.room.jobs) == 0 {
		return 0
	}
	var ahead []kube.PodNeed
	for _, j := range l.room.jobs {
		if t.QueueSince == nil || j.Since.Before(*t.QueueSince) {
			ahead = append(ahead, j.Need)
		}
	}
	if l.room.running[l.room.namespace(t.ID)] {
		return 0
	}
	_, kept := l.room.line(l.room.need(t.Track), ahead)
	return kept
}

// resumedAhead is how many resumed cards, over every project, come before
// card t in the queue: the oldest resumption first. A card that waits in
// no queue yet comes after all of them. A card that may take a slot
// (queueLine.open) and keeps t from starting counts (queueLine.keeps).
func resumedAhead(ctx context.Context, store Store, tree policy.Tree, t kernel.Task, line queueLine) (int, error) {
	waiters, err := store.ResumeWaiters(ctx, "")
	if err != nil {
		return 0, err
	}
	ahead := 0
	for _, w := range unheld(waiters) {
		if w.ID == t.ID {
			break
		}
		open, err := line.open(ctx, store, tree, w, t)
		if err != nil {
			return 0, err
		}
		if open && line.keeps(w, t) {
			ahead++
		}
	}
	return ahead, nil
}

// olderWaiter names the first card ahead of never-started card t in the
// queue's line (Store.QueuedLine), of any project, that waits for a work
// slot, may take one (queueLine.open) and keeps t from starting
// (queueLine.keeps): "#N" for a card of t's project, "owner/repo#N" for
// another's, "" for none. The queue starts the card that waited longest
// first, unless t takes none of the room it waits for. Without slot, t's
// own project holds all its slots: its count keeps t, not another
// project's card, which goes unnamed.
func olderWaiter(ctx context.Context, store Store, tree policy.Tree, t kernel.Task, line queueLine, slot bool) (string, error) {
	queued, err := store.QueuedLine(ctx)
	if err != nil {
		return "", err
	}
	for _, q := range queued {
		if q.ID == t.ID {
			break
		}
		if q.AdmittedAt != nil || IsSlotFree(q) || !cardfaces.SlotWaiter(q) || !slot && q.Repository != t.Repository {
			continue
		}
		open, err := line.open(ctx, store, tree, q, t)
		if err != nil {
			return "", err
		}
		if open && line.keeps(q, t) {
			if q.Repository == t.Repository {
				return "#" + strconv.FormatInt(q.IssueNumber, 10), nil
			}
			return q.Repository + "#" + strconv.FormatInt(q.IssueNumber, 10), nil
		}
	}
	return "", nil
}

// unheld is the cards of ts that no hold and no red main holds: such a card
// waits for a human, its release card or main, so it is ahead of no one.
func unheld(ts []kernel.Task) []kernel.Task {
	return slices.DeleteFunc(slices.Clone(ts), func(t kernel.Task) bool { return t.Held() || strings.HasPrefix(t.QueueReason, QueueWaitsMain) })
}

// wakeResumed tells every card waiting queued to resume in repository that
// a slot may be free; each asks AdmitResume again, which keeps their order.
// A held card is woken only once its release card ended done or merged, so
// that its AdmitResume ends the hold: a wake that changes nothing would
// grow its run's history every heal pass.
func wakeResumed(ctx context.Context, store Store, wf Workflows, repository string) {
	if wf == nil {
		return
	}
	waiters, err := store.ResumeWaiters(ctx, repository)
	if err != nil {
		log.Printf("wake %s: list resumed: %v", repository, err)
		return
	}
	for _, c := range waiters {
		if c.Held() {
			v, err := holdView(ctx, store, c)
			if err != nil {
				log.Printf("wake %s: the hold of %s: %s", repository, c.ID, MaskedErr(err))
			}
			if err != nil || !v.Released {
				continue
			}
		}
		if err := wf.Signal(ctx, c.ID, stepnames.SignalSlotFree, activityio.TaskSignal{}); err != nil {
			log.Printf("wake %s: signal %s: %v", repository, c.ID, err)
		}
	}
}

// admissionWait is what keeps card t, one waitsForSlot names, from a
// work slot before any count of slots, at now: "no issue", its hold's
// line (cardHoldWait), "waits on #N" (the first of its open dependencies,
// unless one ended closed, which its workflow takes to a person; its own
// plan when that failed, whose case asks), its plan's pending replan
// (replanWait) or "project month cap"; "" when none does.
// admit runs it and records its answer on the card, which the board digest
// reads.
func admissionWait(ctx context.Context, store Store, timelines timelineReader, tree policy.Tree, now time.Time, t kernel.Task) (string, error) {
	// a plan files its card row first and its issue last; the half-made
	// card holds no slot until its issue is filed, and the next sweep
	// starts it. A report card never reaches here: it is unbound.
	if t.IssueNumber == 0 {
		return kernel.QueueNoIssue, nil
	}
	if held, err := cardHoldWait(ctx, store, t); err != nil || held != "" {
		return held, err
	}
	deps, err := store.OpenDependencies(ctx, t.ID)
	if err != nil {
		return "", err
	}
	if len(deps) > 0 && ended(deps) == nil {
		// a failed plan holds its cards until its own case is answered
		if i := slices.IndexFunc(deps, func(d plans.Dependency) bool { return d.TaskID == t.Parent && d.Status == "failed" }); i >= 0 {
			return QueueWaitsOn + strconv.FormatInt(deps[i].Issue, 10) + QueuePlanFailed, nil
		}
		return QueueWaitsOn + strconv.FormatInt(deps[0].Issue, 10), nil
	}
	if why, err := replanWait(ctx, store, timelines, t); err != nil || why != "" {
		return why, err
	}
	if _, cap := tree.ProjectCap(t.Repository); !math.IsInf(cap, 1) {
		spent, err := store.ProjectMonthSpend(ctx, t.Repository, now)
		if err != nil {
			return "", err
		}
		if spent.EUR >= cap {
			return QueueMonthCap, nil
		}
	}
	return "", nil
}

// replanWait keeps plan card t, which never started, queued while its plan
// has a replan pending: a start would fix the entry the planner may
// change. "" for any other card, and once the plan is closed. One pull
// reads each plan once (planHoldsKey).
func replanWait(ctx context.Context, store Store, timelines timelineReader, t kernel.Task) (string, error) {
	if timelines == nil || !kernel.IsPlanCard(t) || t.PlanRevision > 0 {
		return "", nil
	}
	holds, _ := ctx.Value(planHoldsKey{}).(map[string]string)
	if why, read := holds[t.Parent]; read {
		return why, nil
	}
	p, ok, err := store.Task(ctx, t.Parent)
	if err != nil {
		return "", err
	}
	why := ""
	if ok && p.Status != "closed" {
		tl, err := timelines.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
		pending := false
		if err == nil {
			_, pending, err = pendingIn(tl, p.ID)
		}
		on := QueueWaitsOn + strconv.FormatInt(p.IssueNumber, 10)
		switch {
		case err != nil:
			log.Printf("task %s: the timeline of its plan %s: %s", t.ID, p.ID, MaskedErr(err))
			why = on + QueuePlanUnread
		case pending && p.Status == "failed":
			why = on + QueuePlanFailed
		case pending:
			why = on + QueuePlanReplan
		}
	}
	if holds != nil {
		holds[t.Parent] = why
	}
	return why, nil
}

// planHoldsKey keys in a pull's context what replanWait answered for each
// plan, by its id.
type planHoldsKey struct{}

// PullRoom pulls the queue's line (PullQueued) while a card waits for room
// on the nodes, as waiters reads them: a CI runner's pod that ended freed
// room.
func PullRoom(ctx context.Context, store Store, wf Workflows, waiters func(context.Context) ([]kernel.Task, error)) {
	cards, err := waiters(ctx)
	if err != nil {
		log.Printf("pull the cards that wait for room: %s", MaskedErr(err))
		return
	}
	if len(cards) > 0 {
		PullQueued(ctx, store, wf)
	}
}

// PullQueued wakes the resumed cards of every project and starts the
// never-started ones in the queue's line (Store.QueuedLine): each start
// goes through the bound, so a project's cards stop at its
// work_in_progress of the moment, and the room on the nodes, which every
// project shares, goes to the card that waited longest first.
func PullQueued(ctx context.Context, store Store, wf Workflows) {
	if wf == nil {
		return
	}
	wakeResumed(ctx, store, wf, "")
	cards, err := store.QueuedLine(ctx)
	if err != nil {
		log.Printf("pull: list queued: %s", MaskedErr(err))
		return
	}
	ctx = context.WithValue(ctx, planHoldsKey{}, map[string]string{})
	for _, c := range cards {
		if err := wf.Start(ctx, c.ID); err != nil {
			log.Printf("pull: start %s: %s", c.ID, MaskedErr(err))
		}
	}
}
