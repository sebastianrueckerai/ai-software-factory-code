package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
)

// NodeWaitReason starts the line of a running card whose next session pod
// waits for a node to have room: "waits for a node: no node has 4Gi of
// memory free". It rides the card's queue_reason, which the card's face
// reads.
const NodeWaitReason = "waits for a node: "

// roomPoll is how often a waiting session reads the nodes again, the CI
// spawner's poll interval (Runner.roomPoll).
const roomPoll = 10 * time.Second

// roomQueue orders the sessions of one factoryd that wait for a node to
// have room for their pod: a session of a resumed card first, then the
// oldest wait. Only the first in line takes room (Placer.Take), which is
// promised to it until a read holds its pod. The need of a card holding a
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

// heldRoom is the room a card's wait step took, until its session activity
// claims it.
type heldRoom struct {
	release func()
	timer   *time.Timer
}

// hold keeps release for card id's session activity (claim) for d. A room
// the card still held is released.
func (q *roomQueue) hold(id string, release func(), d time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.held == nil {
		q.held = map[string]*heldRoom{}
	}
	if old := q.held[id]; old != nil {
		old.timer.Stop()
		old.release()
	}
	h := &heldRoom{release: release}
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

// claim takes the room held for card id: its release, nil when none is
// held (the hold ran out, or factoryd restarted since the wait).
func (q *roomQueue) claim(id string) func() {
	q.mu.Lock()
	defer q.mu.Unlock()
	h := q.held[id]
	if h == nil {
		return nil
	}
	h.timer.Stop()
	delete(q.held, id)
	return h.release
}

type roomWaiter struct {
	resumed bool
	since   time.Time
	pod     string
	need    PodNeed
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

func (q *roomQueue) enter(id, pod string, need PodNeed) *roomWaiter {
	q.mu.Lock()
	defer q.mu.Unlock()
	w := &roomWaiter{resumed: q.resumed[id], since: time.Now(), pod: pod, need: need}
	delete(q.resumed, id)
	q.waiters = append(q.waiters, w)
	slices.SortStableFunc(q.waiters, func(a, b *roomWaiter) int {
		switch {
		case a.resumed != b.resumed && a.resumed:
			return -1
		case a.resumed != b.resumed:
			return 1
		}
		return a.since.Compare(b.since)
	})
	return w
}

// try takes room for w when it is first in line and a node has the room,
// and leaves the line; else it says why w waits.
func (q *roomQueue) try(ctx context.Context, w *roomWaiter, room *Placer) (release func(), why string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.waiters[0] != w {
		return nil, fmt.Sprintf("%d sessions ahead in line for a node", slices.Index(q.waiters, w))
	}
	_, release, why, err := room.Take(ctx, w.pod, w.need)
	if err != nil {
		return nil, "the nodes cannot be read"
	}
	if release != nil {
		q.waiters = q.waiters[1:]
	}
	return release, why
}

// leave takes w out of the line; calling it again does nothing.
func (q *roomQueue) leave(w *roomWaiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiters = slices.DeleteFunc(q.waiters, func(o *roomWaiter) bool { return o == w })
}

// waitRoom waits until a node has room for need, the pod's own, and the
// card is first in line, then returns the release that ends the promise.
// The wait ends on ctx and on workerStop. what names the wait in the log.
// Nodes that cannot be read are no room.
func (r *Runner) waitRoom(ctx context.Context, t Task, pod string, need PodNeed, what string, workerStop <-chan struct{}) (release func(), err error) {
	w := r.rooms.enter(t.ID, pod, need)
	defer r.rooms.leave(w)
	shown := ""
	defer func() {
		if shown == "" {
			return
		}
		clear := context.WithoutCancel(ctx)
		if serr := r.store.SetNodeWait(clear, t.ID, ""); serr != nil {
			log.Printf("task %s: clear the node wait: %v", t.ID, serr)
		}
	}()
	for {
		release, why := r.rooms.try(ctx, w, r.Placer)
		if release != nil {
			return release, nil
		}
		if line := NodeWaitReason + why; line != shown {
			if shown == "" {
				log.Printf("task %s: %s %s", t.ID, what, line)
			}
			if err := r.store.SetNodeWait(ctx, t.ID, line); err != nil {
				log.Printf("task %s: show the node wait: %v", t.ID, err)
			} else {
				shown = line
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-workerStop:
			return nil, errWorkerStop
		case <-time.After(r.roomPoll):
		}
	}
}

// AwaitRoom is the workflow's step before a session activity: it waits
// until a node has room for the card's next session pod and the card is
// first in line, then holds that room for the activity (takeRoom). The wait
// runs in no session, so no clock of the card runs in it. With no node
// bound (Placer nil) it waits for nothing.
func (r *Runner) AwaitRoom(ctx context.Context, taskID string) error {
	if r.Placer == nil {
		return nil
	}
	t, _, err := r.task(ctx, taskID)
	if err != nil {
		return err
	}
	beat, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for tick := time.NewTicker(HeartbeatEvery); ; {
			select {
			case <-beat.Done():
				return
			case <-tick.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	release, err := r.waitRoom(ctx, t, r.agentNamespace(t.ID)+"/"+gateway.SessionPod+"room-"+t.ID, r.TrackNeed(t.Track), "waits for room", activity.GetWorkerStopChannel(ctx))
	if err != nil {
		return err
	}
	r.rooms.hold(t.ID, release, roomHold)
	return nil
}

type roomWaitedKey struct{}

// errRoomLost is the activity error type of a session activity that found
// no room: the workflow waits for room again and schedules it anew.
const errRoomLost = "room_lost"

// takeRoom is the room for the session's pod, promised until the pod is
// scheduled (runSession calls the release). An activity the workflow
// scheduled after its wait step (ctx from roomWaited) claims the room that
// step held, or else takes room now and fails with errRoomLost when a node
// has none or a card is ahead in line. An activity of a run from before the
// wait step waits here itself. With no node bound (Placer nil) it waits for
// nothing.
func (r *Runner) takeRoom(ctx context.Context, t Task, s sessionSpec, workerStop <-chan struct{}) (release func(), err error) {
	if r.Placer == nil {
		return func() {}, nil
	}
	pod, need := r.agentNamespace(t.ID)+"/"+gateway.SessionPod+s.id, podNeedOf(r.workerPodSpec(t, s))
	if ctx.Value(roomWaitedKey{}) == nil {
		return r.waitRoom(ctx, t, pod, need, "session "+s.id, workerStop)
	}
	if release := r.rooms.claim(t.ID); release != nil {
		return release, nil
	}
	w := r.rooms.enter(t.ID, pod, need)
	defer r.rooms.leave(w)
	release, why := r.rooms.try(ctx, w, r.Placer)
	if release == nil {
		return nil, temporal.NewNonRetryableApplicationError(NodeWaitReason+why, errRoomLost, nil)
	}
	return release, nil
}

// roomLost reports whether err is a session activity's errRoomLost.
func roomLost(err error) bool {
	var app *temporal.ApplicationError
	return errors.As(err, &app) && app.Type() == errRoomLost
}
