package factoryd

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"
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
// oldest wait. Only the first in line takes room, and what it takes (a
// claim) counts against the nodes until its pod is scheduled and the nodes
// count it themselves. The need of a card holding a slot with no session
// yet is not reserved: that card waits here the same way when its turn
// comes.
type roomQueue struct {
	mu      sync.Mutex
	resumed map[string]bool
	waiters []*roomWaiter
	claims  map[*roomWaiter]podNeed
}

type roomWaiter struct {
	resumed bool
	since   time.Time
	need    podNeed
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

func (q *roomQueue) enter(id string, need podNeed) *roomWaiter {
	q.mu.Lock()
	defer q.mu.Unlock()
	w := &roomWaiter{resumed: q.resumed[id], since: time.Now(), need: need}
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

// try takes room for w when it is first in line and a node has room beside
// the claims; else it says why it waits.
func (q *roomQueue) try(w *roomWaiter, room *nodeRoom) (ok bool, why string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var claimed []podNeed
	for _, n := range q.claims {
		claimed = append(claimed, n)
	}
	switch {
	case !room.read:
		return false, room.shortfall(claimed, w.need)
	case q.waiters[0] != w:
		return false, fmt.Sprintf("%d sessions ahead in line for a node", slices.Index(q.waiters, w))
	case !room.fits(claimed, w.need):
		return false, room.shortfall(claimed, w.need)
	}
	q.waiters = q.waiters[1:]
	if q.claims == nil {
		q.claims = map[*roomWaiter]podNeed{}
	}
	q.claims[w] = w.need
	return true, ""
}

// release ends w's wait and its claim; calling it again does nothing.
func (q *roomQueue) release(w *roomWaiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.claims, w)
	q.waiters = slices.DeleteFunc(q.waiters, func(o *roomWaiter) bool { return o == w })
}

// awaitRoom waits until the nodes have room for the session's own pod and
// the session is first in line, then returns the release that ends its
// claim: runSession calls it once the pod is scheduled. The wait ends on
// ctx and on workerStop. With no node bound (Places nil) it waits for
// nothing; nodes that cannot be read are no room.
func (r *Runner) awaitRoom(ctx context.Context, t Task, s sessionSpec, workerStop <-chan struct{}) (release func(), err error) {
	if r.Places == nil {
		return func() {}, nil
	}
	w := r.rooms.enter(t.ID, podNeedOf(r.workerPodSpec(t, s)))
	release = func() { r.rooms.release(w) }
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
		ok, why := r.rooms.try(w, readPlaces(ctx, r.Places))
		if ok {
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
			release()
			return nil, ctx.Err()
		case <-workerStop:
			release()
			return nil, errWorkerStop
		case <-time.After(r.roomPoll):
		}
	}
}
