package factoryd

import (
	"context"
	"log"
	"slices"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// roomPoll is how often a waiting session reads the nodes again, the CI
// spawner's poll interval.
const roomPoll = 10 * time.Second

// roomQueue orders the sessions of one factoryd that wait for a node to
// have room for their pod: the repair card of a red main first
// (firstForRoom), then a session of a resumed card, then the oldest wait. A session takes room (Placer.Take), promised to it until a
// read holds its pod, ahead of those before it in line only where it
// takes none of the room they wait for. The need of a card holding a
// slot with no session yet is not reserved: that card waits here the same
// way when its turn comes.
type roomQueue struct {
	mu      sync.Mutex
	resumed map[string]bool
	waiters []*roomWaiter
	held    map[string]*heldRoom
}

// roomHold is how long the room a card waited for stays promised to the
// card's session activity, which starts the moment the wait ends.
const roomHold = 2 * time.Minute

// heldRoom is the room a card's wait step took on node, until its session
// activity claims it.
type heldRoom struct {
	node    string
	release func()
	timer   *time.Timer
}

// hold keeps the room on node and its release for card id's session
// activity (claim) for d. A room the card still held is released.
func (q *roomQueue) hold(id, node string, release func(), d time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.held == nil {
		q.held = map[string]*heldRoom{}
	}
	if old := q.held[id]; old != nil {
		old.timer.Stop()
		old.release()
	}
	h := &heldRoom{node: node, release: release}
	h.timer = time.AfterFunc(d, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.held[id] == h {
			delete(q.held, id)
			h.release()
		}
	})
	q.held[id] = h
}

// claim takes the room held for card id: its node and release, a nil
// release when none is held (the hold ran out, or factoryd restarted
// since the wait).
func (q *roomQueue) claim(id string) (string, func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	h := q.held[id]
	if h == nil {
		return "", nil
	}
	h.timer.Stop()
	delete(q.held, id)
	return h.node, h.release
}

type roomWaiter struct {
	first   bool // firstForRoom
	resumed bool
	since   time.Time
	pod     string
	need    kube.PodNeed
	// paused says that the pause of a part's move held it at its last try:
	// it keeps no room from the others, such as the canary's session
	paused bool
}

// markResumed notes that card id came back from a wait and starts a
// session next.
func (q *roomQueue) markResumed(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.resumed == nil {
		q.resumed = map[string]bool{}
	}
	q.resumed[id] = true
}

// enter puts card t's pod in line, waiting for room since since.
func (q *roomQueue) enter(t kernel.Task, pod string, need kube.PodNeed, since time.Time) *roomWaiter {
	q.mu.Lock()
	defer q.mu.Unlock()
	w := &roomWaiter{first: firstForRoom(t), resumed: q.resumed[t.ID], since: since, pod: pod, need: need}
	delete(q.resumed, t.ID)
	q.waiters = append(q.waiters, w)
	q.sortLocked()
	return w
}

// sortLocked puts the line in order; the caller holds q.mu.
func (q *roomQueue) sortLocked() {
	slices.SortStableFunc(q.waiters, func(a, b *roomWaiter) int {
		switch {
		case a.first != b.first && a.first:
			return -1
		case a.first != b.first:
			return 1
		case a.resumed != b.resumed && a.resumed:
			return -1
		case a.resumed != b.resumed:
			return 1
		}
		return a.since.Compare(b.since)
	})
}

// back puts w, which took room and gave it up, back in the line at its
// place.
func (q *roomQueue) back(w *roomWaiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiters = append(q.waiters, w)
	q.sortLocked()
}

// try takes room for w on a node when one has the room and the sessions
// before it in line let it (Placer.Take), and leaves the line, as it does
// for a pod no node could ever hold (Placer.Never), on no node; else it
// says why w waits.
func (q *roomQueue) try(ctx context.Context, w *roomWaiter, room *Placer) (node string, release func(), why string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var ahead []kube.PodNeed
	for _, o := range q.waiters[:slices.Index(q.waiters, w)] {
		if !o.paused {
			ahead = append(ahead, o.need)
		}
	}
	since := w.since
	if w.first {
		since = time.Time{}
	}
	node, release, why, queued, err := room.Take(ctx, w.pod, w.need, since, ahead...)
	w.paused = queued == Paused
	if err != nil {
		return "", nil, sessionfacts.NodesUnread
	}
	if release == nil && !w.paused && room.Never(ctx, w.need) {
		release = func() {}
	}
	if release != nil {
		q.waiters = slices.DeleteFunc(q.waiters, func(o *roomWaiter) bool { return o == w })
	}
	return node, release, why
}

// leave takes w out of the line; calling it again does nothing.
func (q *roomQueue) leave(w *roomWaiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiters = slices.DeleteFunc(q.waiters, func(o *roomWaiter) bool { return o == w })
}

// waitRoom waits until a node has room for need, the pod's own, and the
// card's turn in line has come, then returns the node and the release
// that ends the promise. A wait with park false, a runner pod's, leaves
// the card in its gate, logs its reason, shows it on the card's row
// (SetGateWait) and stands in line from from.
// With park, while it waits the card is queued, resumed first, with its reason on it
// (parkForRoom), and it gave up its work slot: with the room taken it
// passes the work bound again as a card back from a wait does, and when
// another resumed card holds the slot it gave the room up and waits on. The
// card is running again when waitRoom returns. A card a wait of an earlier
// factoryd left queued waits on from that wait, which began at its
// ResumedAt: the line orders the card by that time, the queue_since that
// the CI jobs' side of the line reads too. The wait ends on ctx and on
// workerStop. what names the wait in the log. Nodes that cannot be read are
// no room.
func (r *session) waitRoom(ctx context.Context, t kernel.Task, pod string, need kube.PodNeed, what string, workerStop <-chan struct{}, park bool, from time.Time) (node string, release func(), err error) {
	var since time.Time
	start := time.Now()
	switch {
	case !park:
		start = from
	case t.Status == "queued" && t.ResumedAt != nil:
		since, start = *t.ResumedAt, *t.ResumedAt
	}
	w := r.rooms.enter(t, pod, need, start)
	defer r.rooms.leave(w)
	shown := ""
	if !park {
		defer func() {
			if shown != "" {
				if err := r.gateWait.SetGateWait(context.WithoutCancel(ctx), t.ID, ""); err != nil {
					log.Printf("task %s: clear the node wait: %v", t.ID, err)
				}
			}
		}()
	}
	for {
		node, release, why := r.rooms.try(ctx, w, r.Placer)
		if release != nil {
			if since.IsZero() {
				return node, release, nil
			}
			granted, err := r.leaveRoomWait(ctx, t, since)
			if err != nil {
				release()
				return "", nil, err
			}
			if granted {
				return node, release, nil
			}
			release()
			r.rooms.back(w)
			shown = ""
		} else if line := w.line(why); line != shown && !park {
			log.Printf("task %s: %s %s", t.ID, what, line)
			shown = line
			if err := r.gateWait.SetGateWait(ctx, t.ID, line); err != nil {
				log.Printf("task %s: show the node wait: %v", t.ID, err)
			}
		} else if line != shown {
			switch parked, err := r.store.SetResumeWait(ctx, t.ID, line, true, w.since); {
			case err != nil:
				log.Printf("task %s: show the node wait: %v", t.ID, err)
			case parked:
				if since.IsZero() {
					log.Printf("task %s: %s %s", t.ID, what, line)
					since = w.since
					forge.MirrorTaskState(ctx, r.forgejo, t, "queued")
				}
				shown = line
			}
		}
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-workerStop:
			return "", nil, errWorkerStop
		case <-time.After(roomPoll):
		}
	}
}

// line is the queue reason of a card whose pod got no room at its last try for
// why: the pause of a part's move is a reason of its own.
func (w *roomWaiter) line(why string) string {
	if w.paused {
		return why
	}
	return sessionfacts.NodeWaitReason + why
}

// gateWaitLine shows on a card what its gate waits for: the store's gates part
// answers it.
type gateWaitLine interface {
	SetGateWait(ctx context.Context, id, line string) error
}

// leaveRoomWait moves card t, which waited for room since since, back to
// running when the work bound lets it: a card holding no slot passes
// admitResume, which counts the slots, the resumed cards ahead and the
// nodes; a card that holds none moves at once.
func (r *session) leaveRoomWait(ctx context.Context, t kernel.Task, since time.Time) (bool, error) {
	cur, _, err := r.Task(ctx, t.ID)
	if err != nil {
		return false, err
	}
	granted := true
	if resumesIntoSlot(cur) {
		slot, err := r.admitResume(ctx, cur, since)
		if err != nil {
			return false, err
		}
		granted = slot.Granted
	} else if err := r.store.MarkStarted(ctx, t.ID); err != nil {
		return false, err
	}
	if granted {
		forge.MirrorTaskState(ctx, r.forgejo, cur, "running")
	}
	return granted, nil
}

// AwaitRoom is the workflow's step before a session activity: it waits
// until a node has room for the card's next session pod and the card is
// first in line, then holds that room for the activity (takeRoom). The wait
// runs in no session, so no clock of the card runs in it. With a place in
// line, line, the step of a gate whose runner pod found no room (gateRoom),
// it waits for a runner pod's room as a gate's pod waits, the card in
// review with the wait on its row, in line from line, which the gate keeps
// across its runs, and holds the room for the gate's next activity. With
// no node bound (Placer nil) it waits for nothing.
func (r *session) AwaitRoom(ctx context.Context, taskID string, line time.Time) error {
	if r.Placer == nil {
		return nil
	}
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return err
	}
	runner := !line.IsZero()
	if t.Source == kernel.SourceCanary {
		if node, err := r.canaryNode(ctx, t); err != nil || node != "" && !runner {
			return err
		}
		// a part's move waits for its canary, so the canary's session is
		// first in line
		r.rooms.markResumed(t.ID)
	}
	beat, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for tick := time.NewTicker(activityio.HeartbeatEvery); ; {
			select {
			case <-beat.Done():
				return
			case <-tick.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	pod, need, what := gateway.SessionPod+"room-"+t.ID, r.TrackNeed(t.Track), "waits for room"
	began := time.Now()
	if runner {
		pod, need, what = runnerPodPrefix+"room-"+t.ID, PodNeedOf(r.runnerPodSpec(t, repo, "", "", "", nil)), "the gate's runner pod waits for room"
	}
	node, release, err := r.waitRoom(ctx, t, r.agentNamespace(t.ID)+"/"+pod, need, what, activity.GetWorkerStopChannel(ctx), !runner, line)
	if err != nil {
		return err
	}
	r.rooms.hold(t.ID, node, release, roomHold)
	if runner {
		r.record(ctx, t.ID, "gate_room", map[string]any{"wait_s": int(time.Since(began).Seconds())})
	}
	return nil
}

type roomWaitedKey struct{}

// PodNeedOf is what pod requests, as the node read counts it
// (kube.SpecNeed); a quantity that does not parse counts as none.
func PodNeedOf(pod map[string]any) kube.PodNeed {
	need, _ := kube.SpecNeed(pod["spec"].(map[string]any))
	return need
}

// takeRoom takes the room for session s's pod as roomFor takes it, and
// pins the pod to its node (s.node); the room is promised until the pod is
// scheduled (runSession calls the release). A canary that proves a node runs
// there, cordoned or not, and takes no room of the placer, which knows no
// cordoned node.
func (r *session) takeRoom(ctx context.Context, t kernel.Task, s *sessionSpec, workerStop <-chan struct{}) (release func(), err error) {
	if r.Placer == nil {
		return func() {}, nil
	}
	s.need = PodNeedOf(r.workerPodSpec(t, *s))
	if s.node, err = r.canaryNode(ctx, t); err != nil || s.node != "" {
		s.cordoned = true
		return func() {}, err
	}
	s.node, release, err = r.roomFor(ctx, t, r.agentNamespace(t.ID)+"/"+gateway.SessionPod+s.id, s.need, "session "+s.id, workerStop)
	return release, err
}

// canaryNode is the node canary card t must run on, as the factory filed it
// (kernel.EventCanaryFiled), "" for every other card.
func (r *session) canaryNode(ctx context.Context, t kernel.Task) (string, error) {
	if t.Source != kernel.SourceCanary {
		return "", nil
	}
	filed, err := r.store.TaskEventsOfKind(ctx, t.ID, kernel.EventCanaryFiled, 1)
	if err != nil || len(filed) == 0 {
		return "", err
	}
	node, _ := filed[0].Detail["node"].(string)
	return node, nil
}

// roomFor is the room for pod (namespace/name) of task t, which requests
// need, and its node ("" for a pod no node could ever hold). An activity the workflow scheduled after its wait step (ctx from
// roomWaited) claims the room that step held, or else takes room now and
// fails with sessionfacts.ErrRoomLost when a node has none or a card is
// ahead in line. An activity of a run from before the wait step waits
// here itself, what naming it in the log. The caller has a Placer.
func (r *session) roomFor(ctx context.Context, t kernel.Task, pod string, need kube.PodNeed, what string, workerStop <-chan struct{}) (node string, release func(), err error) {
	if ctx.Value(roomWaitedKey{}) == nil {
		return r.waitRoom(ctx, t, pod, need, what, workerStop, true, time.Time{})
	}
	return r.heldRoom(ctx, t, pod, need, time.Now())
}

// heldRoom is the room for pod of card t, which requests need, in an
// activity the workflow runs after its wait step: the room the step held,
// else room taken at once from the place in line since, else
// sessionfacts.ErrRoomLost.
func (r *session) heldRoom(ctx context.Context, t kernel.Task, pod string, need kube.PodNeed, since time.Time) (node string, release func(), err error) {
	if node, release := r.rooms.claim(t.ID); release != nil {
		return node, release, nil
	}
	w := r.rooms.enter(t, pod, need, since)
	defer r.rooms.leave(w)
	node, release, why := r.rooms.try(ctx, w, r.Placer)
	if release == nil {
		return "", nil, temporal.NewNonRetryableApplicationError(w.line(why), sessionfacts.ErrRoomLost, nil)
	}
	return node, release, nil
}
