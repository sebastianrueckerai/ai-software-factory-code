package factoryd

import (
	"context"
	"log"
	"slices"
	"sync/atomic"
)

// SessionPlaces counts the session pods the nodes can hold: the factory's
// bound on cards holding a work slot, beside each project's
// work_in_progress. A node's places are the sessions that fit its room in
// memory, CPU and ephemeral storage, the room being what its allocatable
// leaves after the requests of its pods but the sessions', the caches'
// reserve (storage) and one pull request runner pod, so the gates find
// room. A node with a NoSchedule or NoExecute taint holds none.
type SessionPlaces struct {
	Kube interface {
		NodeStorage(ctx context.Context) (nodes []NodeStorage, unplaced []int64, err error)
	}
	Repos func(ctx context.Context) ([]CIRepo, error)
	// Session and Runner are what a session pod and a runner pod request.
	Session, Runner podNeed
}

func (p *SessionPlaces) Count(ctx context.Context) (int, error) {
	repos, err := p.Repos(ctx)
	if err != nil {
		return 0, err
	}
	nodes, _, err := p.Kube.NodeStorage(ctx)
	if err != nil {
		return 0, err
	}
	reserve := cacheReserve(repos)
	var places int64
	for _, n := range nodes {
		if slices.ContainsFunc(n.Taints, func(t NodeTaint) bool { return t.Effect == "NoSchedule" || t.Effect == "NoExecute" }) {
			continue
		}
		fits := min(
			fitCount(n.Allocatable-(n.Requested-n.Sessions.Storage)-reserve-p.Runner.storage, p.Session.storage),
			fitCount(n.AllocatableCPU-(n.RequestedCPU-n.Sessions.CPU)-p.Runner.cpu, p.Session.cpu),
			fitCount(n.AllocatableMemory-(n.RequestedMemory-n.Sessions.Memory)-p.Runner.mem, p.Session.mem))
		places += fits
	}
	return int(places), nil
}

// fitCount is how many whole pods of need fit room; a need of nothing is
// bound by no room.
func fitCount(room, need int64) int64 {
	if need <= 0 {
		return 1 << 30
	}
	return max(room, 0) / need
}

var placesFailing atomic.Bool

// readPlaces reads the nodes' places for an admission; nil when places is
// nil (no node bound). A failed read logs once until a read succeeds and
// leaves read false: nothing new starts until the nodes can be read.
func readPlaces(ctx context.Context, places func(context.Context) (int, error)) *nodeRoom {
	if places == nil {
		return nil
	}
	n, err := places(ctx)
	if err != nil {
		if !placesFailing.Swap(true) {
			log.Printf("admission: the nodes cannot be read, nothing new starts until they can: %s", maskedErr(err))
		}
		return &nodeRoom{}
	}
	placesFailing.Store(false)
	return &nodeRoom{places: n, read: true}
}
