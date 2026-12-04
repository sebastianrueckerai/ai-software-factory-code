package factoryd

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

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

// awaitRoom waits until a node has room for the session's own pod and
// the session is first in line, then returns the release that ends its
// promise: runSession calls it once the pod is scheduled. The wait ends on
// ctx and on workerStop. With no node bound (Placer nil) it waits for
// nothing; nodes that cannot be read are no room.
func (r *Runner) awaitRoom(ctx context.Context, t Task, s sessionSpec, workerStop <-chan struct{}) (release func(), err error) {
	if r.Placer == nil {
		return func() {}, nil
	}
	w := r.rooms.enter(t.ID, r.agentNamespace(t.ID)+"/"+gateway.SessionPod+s.id, podNeedOf(r.workerPodSpec(t, s)))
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
				log.Printf("task %s: session %s %s", t.ID, s.id, line)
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
