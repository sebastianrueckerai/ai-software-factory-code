package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"sync/atomic"
)

// SessionPlaces reads what the nodes can still hold for the factory's
// bound on cards holding a work slot, beside each project's
// work_in_progress. A node's room is its allocatable less the requests of
// every pod on it, the caches' reserve (storage) and one pull request
// runner pod, so the gates find room, in memory, CPU and ephemeral
// storage. A node with a NoSchedule or NoExecute taint holds no session.
type SessionPlaces struct {
	Kube interface {
		NodeStorage(ctx context.Context) (nodes []NodeStorage, unplaced []int64, err error)
	}
	Repos func(ctx context.Context) ([]CIRepo, error)
	// Need is what the session pod of a card on a track requests; Namespace
	// is the namespace of a card's session pods.
	Need      func(track string) podNeed
	Namespace func(taskID string) string
	// Runner is what a runner pod requests.
	Runner podNeed
}

// nodeRoom is what readPlaces read: the room each untainted node has left
// beside the session pods running now, or that the nodes could not be
// read, which leaves no room.
type nodeRoom struct {
	read bool
	free []podNeed
	// running holds the namespaces of the session pods on a node now
	running   map[string]bool
	need      func(track string) podNeed
	namespace func(taskID string) string
}

func (p *SessionPlaces) Room(ctx context.Context) (*nodeRoom, error) {
	repos, err := p.Repos(ctx)
	if err != nil {
		return nil, err
	}
	nodes, _, err := p.Kube.NodeStorage(ctx)
	if err != nil {
		return nil, err
	}
	reserve := cacheReserve(repos)
	room := &nodeRoom{read: true, running: map[string]bool{}, need: p.Need, namespace: p.Namespace}
	for _, n := range nodes {
		for _, ns := range n.SessionPods {
			room.running[ns] = true
		}
		if slices.ContainsFunc(n.Taints, func(t NodeTaint) bool { return t.Effect == "NoSchedule" || t.Effect == "NoExecute" }) {
			continue
		}
		room.free = append(room.free, podNeed{
			storage: n.Allocatable - n.Requested - reserve - p.Runner.storage,
			cpu:     n.AllocatableCPU - n.RequestedCPU - p.Runner.cpu,
			mem:     n.AllocatableMemory - n.RequestedMemory - p.Runner.mem})
	}
	return room, nil
}

func (n podNeed) fitsIn(room podNeed) bool {
	return n.storage <= room.storage && n.cpu <= room.cpu && n.mem <= room.mem
}

// admits reports whether card t may take a slot beside holders, the cards
// holding one now. Every holder without a session pod running keeps the
// need of its track's session pod, placed on the first node that has the
// room, the largest first; t fits when a node has room left for its own
// need. A holder no node can take refuses every card: the nodes are
// already short of what the admitted cards need.
func (r *nodeRoom) admits(holders []Task, t Task) bool {
	if !r.read {
		return false
	}
	var needs []podNeed
	for _, h := range holders {
		if h.ID != t.ID && !r.running[r.namespace(h.ID)] {
			needs = append(needs, r.need(h.Track))
		}
	}
	slices.SortFunc(needs, func(a, b podNeed) int {
		return cmp.Or(cmp.Compare(b.mem, a.mem), cmp.Compare(b.storage, a.storage), cmp.Compare(b.cpu, a.cpu))
	})
	return placeAll(r.free, append(needs, r.need(t.Track)))
}

// placeAll places each of needs, in order, on the first node of free with
// room for it, and reports whether all fit.
func placeAll(free []podNeed, needs []podNeed) bool {
	free = slices.Clone(free)
	for _, need := range needs {
		i := slices.IndexFunc(free, need.fitsIn)
		if i < 0 {
			return false
		}
		free[i] = podNeed{free[i].storage - need.storage, free[i].cpu - need.cpu, free[i].mem - need.mem}
	}
	return true
}

// fits reports whether need finds a node beside reserved, the pods placed
// but not yet counted on a node.
func (r *nodeRoom) fits(reserved []podNeed, need podNeed) bool {
	return r.read && placeAll(r.free, append(slices.Clone(reserved), need))
}

// shortfall says in words which resource of need no untainted node has
// free beside reserved: the first of memory, CPU and storage that none
// holds, else that no node holds all three.
func (r *nodeRoom) shortfall(reserved []podNeed, need podNeed) string {
	if !r.read {
		return "the nodes cannot be read"
	}
	free := slices.Clone(r.free)
	for _, n := range reserved {
		if i := slices.IndexFunc(free, n.fitsIn); i >= 0 {
			free[i] = podNeed{free[i].storage - n.storage, free[i].cpu - n.cpu, free[i].mem - n.mem}
		}
	}
	switch {
	case !slices.ContainsFunc(free, func(f podNeed) bool { return f.mem >= need.mem }):
		return "no node has " + byteText(need.mem) + " of memory free"
	case !slices.ContainsFunc(free, func(f podNeed) bool { return f.cpu >= need.cpu }):
		return fmt.Sprintf("no node has %dm of CPU free", need.cpu)
	case !slices.ContainsFunc(free, func(f podNeed) bool { return f.storage >= need.storage }):
		return "no node has " + byteText(need.storage) + " of ephemeral storage free"
	}
	return fmt.Sprintf("no node has %s of memory, %dm of CPU and %s of ephemeral storage free together", byteText(need.mem), need.cpu, byteText(need.storage))
}

func byteText(b int64) string {
	if b%(1<<30) == 0 {
		return fmt.Sprintf("%dGi", b>>30)
	}
	return fmt.Sprintf("%dMi", b>>20)
}

var placesFailing atomic.Bool

// readPlaces reads the nodes' room for an admission; nil when places is
// nil (no node bound). A failed read logs once until a read succeeds and
// leaves read false: nothing new starts until the nodes can be read.
func readPlaces(ctx context.Context, places func(context.Context) (*nodeRoom, error)) *nodeRoom {
	if places == nil {
		return nil
	}
	room, err := places(ctx)
	if err != nil {
		if !placesFailing.Swap(true) {
			log.Printf("admission: the nodes cannot be read, nothing new starts until they can: %s", maskedErr(err))
		}
		return &nodeRoom{}
	}
	placesFailing.Store(false)
	return room
}
