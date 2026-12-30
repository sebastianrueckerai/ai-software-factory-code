package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// CIRepo is a repository the spawner serves and the token that lists its
// jobs and registers its runners, which Forgejo keeps to the repository's
// owner (Forgejo.Access's Actions token). Project names a factory
// project, whose main workflow runs here too and reaches
// factoryd and Forgejo's SSH.
type CIRepo struct {
	Repo    kernel.Repo
	Token   string
	Project string
	// AgentCache is the claim of the project's agents' cache. A CI job has
	// no shared cache: its pod's own emptyDir carries one job's, so no job
	// writes what another job's gate reads (fault 14).
	AgentCache string
	// CacheGiB is the cap of the agents' cache.
	CacheGiB int
	// Staging is the namespace of the project's staging environment, which
	// its main workflow's smokeLabel job smoke-tests; "" none.
	Staging string
	// CI sizes the runner pod of each of the project's jobs.
	CI *policy.CIConfig
}

// UpstreamNamespacePrefix begins the namespace of each pod of the factory's own
// upkeep: the update, the scan, the copies into the store and the code review.
const UpstreamNamespacePrefix = "factory-agents-upstream-"

// CIRunnerPod is the name of a CI runner's pod in its job's namespace.
const CIRunnerPod = "ci-runner"

// Placer answers, for every pod factoryd starts (a session's pod, a CI
// runner's pod) and for a card's admission, whether a pod fits some
// untainted node now, and whether it may start ahead of a pod that waits
// for room before it: only where it takes none of the room that pod waits
// for (nodeRoom.takes). A node's room is its allocatable less the requests
// of every pod on it, of every kind, and less, for ephemeral storage, the
// caches' reserve (cacheReserve), and less what this factoryd promised
// there to a pod it has not created yet, which goes to that node. The pods
// no node holds yet then take their room as a new pod would. One lock
// orders the reads and the promises, and a promise counts until a read
// holds its pod, so a read counts every pod exactly once, as a promise or
// as a pod. A pod has one promise, and a
// promise ends by itself at promiseBound. A node with a NoSchedule or
// NoExecute taint holds no work pod.
type Placer struct {
	Kube interface {
		NodeStorage(ctx context.Context) (nodes []kube.NodeStorage, unplaced []kube.PodRequest, err error)
	}
	Repos func(ctx context.Context) ([]CIRepo, error)
	// Need is what the session pods of a card on a track request, and
	// Namespace the namespace of a card's session pods: admission reads
	// both.
	Need      func(track string) kube.PodNeed
	Namespace func(taskID string) string
	// Now is the clock of the promises; nil is time.Now.
	Now func() time.Time
	// Cards reads the cards that wait for room (Store.RoomWaiters) and
	// Jobs the CI jobs that wait for room (CIQueue.RoomWaits): a runner pod
	// takes room only ahead of the cards that began to wait after its job,
	// a session's pod only ahead of the jobs that began to wait after it.
	// Main's check and images come before every card (CIQueue.First). Nil reads none.
	Cards func(ctx context.Context) ([]kernel.Task, error)
	Jobs  func() []RoomWait
	// Pauses reads the pause of a part's move, under which no pod gets room
	// but the canary's and those of the move's own repository; nil reads
	// none (tests).
	Pauses Pauses

	mu       sync.Mutex
	promised map[string]*promise // by pod, namespace/name
	refused  map[string]refusal  // by node (Refused)
}

// refusal is the room the scheduler refused on a node at at: the node had
// less of each resource short names free than short holds.
type refusal struct {
	short kube.PodNeed
	at    time.Time
}

// refusedHold is how long a refusal of the scheduler stands as a read of
// its node, as long as a pod may wait to start.
const refusedHold = podStartWait

// RoomWait is a pod that waits for room since Since and requests Need.
type RoomWait struct {
	Need  kube.PodNeed
	Since time.Time
}

// promise is the room taken on node for a pod not created yet, or not
// yet read.
type promise struct {
	node string
	need kube.PodNeed
	at   time.Time
}

// promiseBound is how long a promise counts at most: a session's room is
// held for roomHold before its activity claims it and creates its pod
// within seconds, and a CI runner's pod is created within its poll.
const promiseBound = roomHold + time.Minute

func (r *Placer) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// nodeRoom is one read of the room: what each untainted node has left,
// what the CI runners' pods on it request (ci) and what each session pod
// on it requests (sessions), what it holds with no pod on it (whole) and
// with no session or check on it (idle), how many sessions and checks hold
// it (held), or that the nodes could not be read, which leaves no room.
type nodeRoom struct {
	read     bool
	names    []string
	free     []kube.PodNeed
	ci       []kube.PodNeed
	sessions [][]kube.PodNeed
	whole    []kube.PodNeed
	idle     []kube.PodNeed
	held     []holders
	// jobs are the CI jobs that wait for room (Placer.Jobs)
	jobs    []RoomWait
	reserve int64 // the caches' reserve of storage on every node
	// running holds the namespaces of the session pods on a node and of
	// the promises
	running map[string]bool
	// busy are the namespaces with a pod or a promise that a pause holds back
	// (heldBack)
	busy      []string
	need      func(track string) kube.PodNeed
	namespace func(taskID string) string
}

// holders counts the factory's work on a node, its pods and its promises:
// the session pods, and the checks, the runner pods of CI and of the gates.
type holders struct{ sessions, checks int }

func (h *holders) add(pod string) {
	switch {
	case strings.HasPrefix(pod, gateway.SessionPod):
		h.sessions++
	case isCheckPod(pod):
		h.checks++
	}
}

func isCheckPod(name string) bool {
	return name == CIRunnerPod || strings.HasPrefix(name, runnerPodPrefix)
}

var placesFailing atomic.Bool

// look reads the room; the caller holds r.mu. A failed read logs once
// until a read succeeds.
func (r *Placer) look(ctx context.Context) (*nodeRoom, error) {
	room, err := r.lookOnce(ctx)
	if err != nil {
		if !placesFailing.Swap(true) {
			log.Printf("room: the nodes cannot be read, nothing new starts until they can: %s", MaskedErr(err))
		}
		return nil, err
	}
	placesFailing.Store(false)
	return room, nil
}

func (r *Placer) lookOnce(ctx context.Context) (*nodeRoom, error) {
	repos, err := r.Repos(ctx)
	if err != nil {
		return nil, err
	}
	nodes, unplaced, err := r.Kube.NodeStorage(ctx)
	if err != nil {
		return nil, err
	}
	reserve := cacheReserve(repos)
	room := &nodeRoom{read: true, reserve: reserve, running: map[string]bool{}, need: r.Need, namespace: r.Namespace}
	if r.Jobs != nil {
		room.jobs = r.Jobs()
	}
	// held are the pods this read counts: on a node, or on none yet
	held, busy := map[string]bool{}, map[string]bool{}
	for _, n := range nodes {
		var ci kube.PodNeed
		var sessions []kube.PodNeed
		var work kube.PodNeed
		var by holders
		for _, pod := range n.Pods {
			held[pod.Pod] = true
			heldBack(busy, pod.Pod)
			ns, name, _ := strings.Cut(pod.Pod, "/")
			by.add(name)
			if isCheckPod(name) || strings.HasPrefix(name, gateway.SessionPod) {
				work = plus(work, pod.Need)
			}
			switch {
			case strings.HasPrefix(name, gateway.SessionPod):
				room.running[ns] = true
				sessions = append(sessions, pod.Need)
			case name == CIRunnerPod:
				ci = plus(ci, pod.Need)
			}
		}
		if slices.ContainsFunc(n.Taints, func(t kube.NodeTaint) bool { return t.Effect == "NoSchedule" || t.Effect == "NoExecute" }) {
			continue
		}
		room.names = append(room.names, n.Name)
		room.free = append(room.free, kube.PodNeed{
			Storage: n.Allocatable - n.Requested - reserve,
			CPU:     n.AllocatableCPU - n.RequestedCPU,
			Memory:  n.AllocatableMemory - n.RequestedMemory})
		room.ci = append(room.ci, ci)
		room.sessions = append(room.sessions, sessions)
		room.idle = append(room.idle, plus(room.free[len(room.free)-1], work))
		room.held = append(room.held, by)
		room.whole = append(room.whole, kube.PodNeed{Storage: n.Allocatable - reserve, CPU: n.AllocatableCPU, Memory: n.AllocatableMemory})
	}
	// withPod are the namespaces with a session pod this read holds
	withPod := maps.Clone(room.running)
	for _, u := range unplaced {
		held[u.Pod] = true
		heldBack(busy, u.Pod)
		if ns, name, _ := strings.Cut(u.Pod, "/"); strings.HasPrefix(name, gateway.SessionPod) {
			withPod[ns] = true
		}
	}
	now := r.now()
	for pod, p := range r.promised {
		ns, name, _ := strings.Cut(pod, "/")
		if held[pod] || now.Sub(p.at) >= promiseBound || pod == admittedPod(ns) && withPod[ns] {
			delete(r.promised, pod)
			continue
		}
		if i := slices.Index(room.names, p.node); i >= 0 {
			room.free[i] = minus(room.free[i], p.need)
			room.held[i].add(name)
		}
		heldBack(busy, pod)
		if strings.HasPrefix(pod, admittedPod(ns)) {
			room.running[ns] = true
		}
	}
	room.busy = slices.Sorted(maps.Keys(busy))
	for node, f := range r.refused {
		i := slices.Index(room.names, node)
		switch {
		case now.Sub(f.at) >= refusedHold:
			delete(r.refused, node)
		case i >= 0:
			free := &room.free[i]
			if f.short.Storage > 0 {
				free.Storage = min(free.Storage, f.short.Storage-1)
			}
			if f.short.CPU > 0 {
				free.CPU = min(free.CPU, f.short.CPU-1)
			}
			if f.short.Memory > 0 {
				free.Memory = min(free.Memory, f.short.Memory-1)
			}
		}
	}
	// a pod that fits no node takes no room: it is Pending
	needs := make([]kube.PodNeed, len(unplaced))
	for i, u := range unplaced {
		needs[i] = u.Need
	}
	room.place(needs)
	return room, nil
}

// heldBack adds to busy the namespace of pod (namespace/name) when the pause of
// a part's move holds back such a pod: a session's, a check's or one of the
// factory's own upkeep.
func heldBack(busy map[string]bool, pod string) {
	ns, name, _ := strings.Cut(pod, "/")
	if isCheckPod(name) || strings.HasPrefix(name, gateway.SessionPod) || strings.HasPrefix(ns, UpstreamNamespacePrefix) {
		busy[ns] = true
	}
}

// Read reads the room for an admission.
func (r *Placer) Read(ctx context.Context) (*nodeRoom, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.look(ctx)
}

// FreeLine says what each node has free by the placer's own read, the room
// the promises and the caches' reserve leave: "sf-0 2.1Gi of memory, 1400m
// of CPU and 9.0Gi of ephemeral storage free, ...". "" when the nodes cannot
// be read.
func (r *Placer) FreeLine(ctx context.Context) string {
	room, err := r.Read(ctx)
	if err != nil || !room.read {
		return ""
	}
	parts := make([]string, len(room.names))
	for i, name := range room.names {
		f := room.free[i]
		parts[i] = fmt.Sprintf("%s %.1fGi of memory, %dm of CPU and %.1fGi of ephemeral storage free", name,
			float64(max(f.Memory, 0))/(1<<30), max(f.CPU, 0), float64(max(f.Storage, 0))/(1<<30))
	}
	return strings.Join(parts, ", ")
}

// boardNodes is each untainted node's memory and the work that holds it, by
// one read of the room, for the board digest; unread when the nodes cannot
// be read. A nil Placer has no nodes.
func (r *Placer) boardNodes(ctx context.Context) (nodes []cardfaces.BoardDigestNode, unread bool) {
	room := readPlaces(ctx, r)
	if room == nil {
		return nil, false
	}
	for i, name := range room.names {
		nodes = append(nodes, cardfaces.BoardDigestNode{Name: name, Memory: room.whole[i].Memory, Free: max(room.free[i].Memory, 0),
			Sessions: room.held[i].sessions, Checks: room.held[i].checks})
	}
	return nodes, !room.read
}

// Queue says how a pod that gets no room waits.
type Queue int

const (
	// Unqueued: no work of the factory's own is ahead of it.
	Unqueued Queue = iota
	// Queued: it waits behind the factory's own work.
	Queued
	// Paused: the pause of a part's move holds it back. It keeps no room from
	// the others, such as the canary's session.
	Paused
)

// Take reads the room and, when need fits a node, promises it there for
// the pod factoryd is about to create (pod, namespace/name): the node, and
// the release that ends the promise when the pod will not be created. A
// promise ends by itself once a read holds its pod, and at promiseBound;
// a Take for a pod already promised replaces its promise. When no node
// has the room, why says what none has, and queued says whether a session
// pod runs on a node while some node could hold need empty: the pod waits
// in a queue behind the factory's own work (Queued). A pod whose promise still
// counts, the room an admission or an earlier Take found for it, takes it
// again ahead of no one. Else the pod began to wait for room
// at since; ahead are the needs of the pods that wait in line before it,
// and the placer adds the other kind's that began to wait before since: for
// a CI runner's pod the cards that wait for room (Cards), for a session's
// pod the CI jobs (Jobs), and for a gate's runner pod, a check of a card
// in review as a CI job is, both. Each that fits a node now keeps the room, as
// does each that fits none now unless no node could ever hold it or this
// pod goes to a node where it takes none of the room it waits for (pick);
// why counts those that keep it, and the pod waits in a queue. A card's
// pod gets no room while the pause of a part's move holds its card.
func (r *Placer) Take(ctx context.Context, pod string, need kube.PodNeed, since time.Time, ahead ...kube.PodNeed) (node string, release func(), why string, queued Queue, err error) {
	ns, _, _ := strings.Cut(pod, "/")
	return r.take(ctx, func() (string, error) { return r.pausedIn(ctx, ns) }, pod, need, since, ahead...)
}

// TakeJob is Take for the runner pod of a CI job of repository.
func (r *Placer) TakeJob(ctx context.Context, repository, pod string, need kube.PodNeed, since time.Time) (node string, release func(), why string, queued Queue, err error) {
	return r.take(ctx, func() (string, error) { return r.pausedJob(ctx, repository) }, pod, need, since)
}

func (r *Placer) take(ctx context.Context, paused func() (string, error), pod string, need kube.PodNeed, since time.Time, ahead ...kube.PodNeed) (node string, release func(), why string, queued Queue, err error) {
	ns, name, _ := strings.Cut(pod, "/")
	var cards []kernel.Task
	if isCheckPod(name) && r.Cards != nil {
		var rerr error
		if cards, rerr = r.Cards(ctx); rerr != nil {
			log.Printf("room: the cards that wait for room cannot be read, so a CI job does not wait for them: %s", MaskedErr(rerr))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if why, err := paused(); err != nil || why != "" {
		return "", nil, why, Paused, err
	}
	old := r.promised[pod]
	if strings.HasPrefix(name, gateway.SessionPod) {
		old = cmp.Or(old, r.promised[admittedPod(ns)])
		delete(r.promised, admittedPod(ns))
	}
	granted := old != nil && r.now().Sub(old.at) < promiseBound
	delete(r.promised, pod)
	room, err := r.look(ctx)
	if err != nil {
		return "", nil, "", Unqueued, err
	}
	i := room.fit(need)
	if i < 0 {
		switch {
		case name == CIRunnerPod:
			why = room.shortfall(need)
		case isCheckPod(name):
			why = room.wait("a check", need)
		default:
			why = room.wait("a session", need)
		}
		if len(room.running) > 0 && !room.never(need) {
			queued = Queued
		}
		return "", nil, why, queued, nil
	}
	if !granted {
		for _, c := range cards {
			if c.QueueSince.Before(since) && !room.running[room.namespace(c.ID)] {
				ahead = append(ahead, room.need(c.Track))
			}
		}
		for _, j := range room.jobs {
			if name != CIRunnerPod && j.Since.Before(since) {
				ahead = append(ahead, j.Need)
			}
		}
		var kept int
		if i, kept = room.line(need, ahead); kept > 0 {
			return "", nil, fmt.Sprintf("%d ahead in line for a node", kept), Queued, nil
		}
	} else if j := slices.Index(room.names, old.node); j >= 0 && need.FitsIn(room.free[j]) {
		i = j
	}
	return room.names[i], r.releaseOf(pod, r.promise(pod, room.names[i], need)), "", Unqueued, nil
}

// releaseOf ends promise p of pod, and no later one.
func (r *Placer) releaseOf(pod string, p *promise) func() {
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.promised[pod] == p {
			delete(r.promised, pod)
		}
	}
}

// Refused takes the scheduler's refusal of a pod that requests need,
// pinned to node, for want of room there (RoomRefused; why is the
// scheduler's message) as a read of node: for refusedHold the node has
// less free than need of each resource the message names short (memory,
// cpu, ephemeral-storage), whatever its pods' requests say, so the pod's
// owner takes room again on another node or waits for room. A message
// that names none of them holds the node short of all three.
func (r *Placer) Refused(node string, need kube.PodNeed, why string) {
	short := need
	if named := []bool{strings.Contains(why, "Insufficient ephemeral-storage"), strings.Contains(why, "Insufficient cpu"), strings.Contains(why, "Insufficient memory")}; slices.Contains(named, true) {
		short = kube.PodNeed{}
		if named[0] {
			short.Storage = need.Storage
		}
		if named[1] {
			short.CPU = need.CPU
		}
		if named[2] {
			short.Memory = need.Memory
		}
	}
	log.Printf("room: the scheduler refuses node %s a pod the read gave room there (%s): the node counts as short of it for %s", node, why, refusedHold)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refused == nil {
		r.refused = map[string]refusal{}
	}
	r.refused[node] = refusal{short, r.now()}
}

// promise promises need on node to pod; the caller holds r.mu.
func (r *Placer) promise(pod, node string, need kube.PodNeed) *promise {
	if r.promised == nil {
		r.promised = map[string]*promise{}
	}
	p := &promise{node, need, r.now()}
	r.promised[pod] = p
	return p
}

// admittedPod is the key of the promise of an admission in namespace ns:
// the room of the card's next session pod, whatever its name.
func admittedPod(ns string) string { return ns + "/" + gateway.SessionPod }

// promiseAdmitted promises card t, just admitted to a slot, the room its
// track's session pods need, on the node pick chooses beside the cards and
// the CI jobs that began to wait for room before t (fit's node when each
// takes some of their room), so that no pod takes the room the admission
// found before the card's first session pod does: the first Take of a
// session pod in t's namespace takes the promise over, and a read that
// holds a session pod there ends it, as promiseBound does. A card whose
// session pod or promise holds room already gets none.
func (r *Placer) promiseAdmitted(ctx context.Context, t kernel.Task) {
	since := r.now()
	if t.QueueSince != nil {
		since = *t.QueueSince
	}
	var cards []kernel.Task
	if r.Cards != nil {
		var err error
		if cards, err = r.Cards(ctx); err != nil {
			log.Printf("room: the cards that wait for room cannot be read, so card %s's room is not chosen beside them: %s", t.ID, MaskedErr(err))
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	room, err := r.look(ctx)
	if err != nil || room.running[r.Namespace(t.ID)] {
		return
	}
	var waiting []kube.PodNeed
	for _, c := range cards {
		if c.ID != t.ID && c.QueueSince.Before(since) && !room.running[r.Namespace(c.ID)] {
			waiting = append(waiting, r.Need(c.Track))
		}
	}
	for _, j := range room.jobs {
		if j.Since.Before(since) {
			waiting = append(waiting, j.Need)
		}
	}
	need := r.Need(t.Track)
	i, _ := room.line(need, waiting)
	if i < 0 {
		i = room.fit(need)
	}
	if i >= 0 {
		r.promise(admittedPod(r.Namespace(t.ID)), room.names[i], need)
	}
}

// Never reports whether no untainted node could hold need even with no
// pod on it: such a pod waits for nothing and is created to go Pending,
// whose session ends not started and whose card asks a human
// (pod_never_started). Nodes that cannot be read answer false.
func (r *Placer) Never(ctx context.Context, need kube.PodNeed) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	room, err := r.look(ctx)
	return err == nil && room.never(need)
}

// never is Never on this read.
func (r *nodeRoom) never(need kube.PodNeed) bool {
	return r.read && !slices.ContainsFunc(r.whole, need.FitsIn)
}

// fit is the node with room for need that has the most memory free, -1
// for none: pods spread as the scheduler spreads them.
func (r *nodeRoom) fit(need kube.PodNeed) int {
	best := -1
	for i, f := range r.free {
		if need.FitsIn(f) && (best < 0 || f.Memory > r.free[best].Memory) {
			best = i
		}
	}
	return best
}

// place spends needs, the largest first, each on the node fit chooses,
// and reports whether every one had the room.
func (r *nodeRoom) place(needs []kube.PodNeed) bool {
	all := true
	for _, need := range largestFirst(needs) {
		i := r.fit(need)
		if i < 0 {
			all = false
			continue
		}
		r.free[i] = minus(r.free[i], need)
	}
	return all
}

func plus(a, b kube.PodNeed) kube.PodNeed {
	return kube.PodNeed{Storage: a.Storage + b.Storage, CPU: a.CPU + b.CPU, Memory: a.Memory + b.Memory}
}

func minus(a, b kube.PodNeed) kube.PodNeed {
	return kube.PodNeed{Storage: a.Storage - b.Storage, CPU: a.CPU - b.CPU, Memory: a.Memory - b.Memory}
}

func largestFirst(needs []kube.PodNeed) []kube.PodNeed {
	slices.SortStableFunc(needs, func(a, b kube.PodNeed) int {
		return cmp.Or(cmp.Compare(b.Memory, a.Memory), cmp.Compare(b.Storage, a.Storage), cmp.Compare(b.CPU, a.CPU))
	})
	return needs
}

// admits reports whether card t may take a slot on the room the nodes
// have left. Room is held by a pod on a node and by a promise alone, so a
// card that holds a work slot with neither, one that stands on a case or
// waits for an answer, holds none: t fits when a node has room left for
// its own need, or t's own pod or promise, the room its wait took,
// already holds it. A need no node could ever hold (never) waits for
// nothing: such a card is admitted.
func (r *nodeRoom) admits(t kernel.Task) bool {
	if !r.read {
		return false
	}
	return r.never(r.need(t.Track)) || r.running[r.namespace(t.ID)] || r.fit(r.need(t.Track)) >= 0
}

// takes reports whether a pod of need, started on node i, takes room that
// a waiting pod of w, which fits no node now, waits for: node i could hold
// w once every work pod on it has ended, and with need on node i w fits no
// node once the work pods it waits for have ended, the CI runners' pods
// and the session pods no smaller than it. A smaller session pod stays
// where it runs, as every other pod, the pods not on a node yet and the
// promised ones do: a stream of small sessions cannot refill the room w
// waits for.
func (r *nodeRoom) takes(i int, need, w kube.PodNeed) bool {
	if !w.FitsIn(plus(r.free[i], plus(r.ci[i], sum(r.sessions[i], nil)))) {
		return false
	}
	free := slices.Clone(r.free)
	free[i] = minus(free[i], need)
	for j, f := range free {
		if w.FitsIn(plus(f, plus(r.ci[j], sum(r.sessions[j], w.FitsIn)))) {
			return false
		}
	}
	return true
}

// line is the node for a pod of need behind ahead, the needs of the pods
// that began to wait for room before it, and how many of them keep it from
// every node: each that fits a node now, which starts on its own pass, or,
// when none does, each whose room it takes on the node fit chooses where
// every node with room for it takes some (pick). A pod no node could ever
// hold keeps no one.
func (r *nodeRoom) line(need kube.PodNeed, ahead []kube.PodNeed) (int, int) {
	kept := 0
	var waiting []kube.PodNeed
	for _, a := range ahead {
		if r.fit(a) >= 0 {
			kept++
		} else {
			waiting = append(waiting, a)
		}
	}
	if kept > 0 {
		return -1, kept
	}
	return r.pick(need, waiting)
}

// pick is the node for a pod of need beside waiting, the needs of pods
// ahead of it that fit no node now: of the nodes with room for need, the
// one with the most memory free where it takes none of the room they wait
// for (takes). When each such node takes some, it is -1 with how many of
// them the pod takes room from on the node fit chooses.
func (r *nodeRoom) pick(need kube.PodNeed, waiting []kube.PodNeed) (int, int) {
	best := -1
	for i, f := range r.free {
		if need.FitsIn(f) && (best < 0 || f.Memory > r.free[best].Memory) &&
			!slices.ContainsFunc(waiting, func(w kube.PodNeed) bool { return r.takes(i, need, w) }) {
			best = i
		}
	}
	i := r.fit(need)
	if best >= 0 || i < 0 {
		return best, 0
	}
	n := 0
	for _, w := range waiting {
		if r.takes(i, need, w) {
			n++
		}
	}
	return -1, n
}

// sum is the needs of pods that keep, all of them when keep is nil.
func sum(pods []kube.PodNeed, keep func(kube.PodNeed) bool) kube.PodNeed {
	var s kube.PodNeed
	for _, p := range pods {
		if keep == nil || keep(p) {
			s = plus(s, p)
		}
	}
	return s
}

// short is the resource of need no untainted node has free: the first of
// memory, CPU and storage that none holds, else all three together, and
// what the room must stand beside.
func (r *nodeRoom) short(need kube.PodNeed) (amount, beside string) {
	storage := byteText(need.Storage) + " of ephemeral storage"
	if r.reserve > 0 {
		beside = " beside the caches' " + byteText(r.reserve)
	}
	switch {
	case !slices.ContainsFunc(r.free, func(f kube.PodNeed) bool { return f.Memory >= need.Memory }):
		return byteText(need.Memory) + " of memory", ""
	case !slices.ContainsFunc(r.free, func(f kube.PodNeed) bool { return f.CPU >= need.CPU }):
		return fmt.Sprintf("%dm of CPU", need.CPU), ""
	case !slices.ContainsFunc(r.free, func(f kube.PodNeed) bool { return f.Storage >= need.Storage }):
		return storage, beside
	}
	return fmt.Sprintf("%s of memory, %dm of CPU and %s", byteText(need.Memory), need.CPU, storage), beside + " together"
}

// shortfall says in words what no untainted node has free for need.
func (r *nodeRoom) shortfall(need kube.PodNeed) string {
	amount, beside := r.short(need)
	return "no node has " + amount + " free" + beside
}

// wait says why who, a pod of need that fits no node now, waits: what it
// needs, and which work holds the nodes, or that the end of that work would
// not make the room (sessionfacts.RoomStaysFull).
func (r *nodeRoom) wait(who string, need kube.PodNeed) string {
	amount, beside := r.short(need)
	line := fmt.Sprintf("%s needs %s%s, and no node has it free.", who, amount, beside)
	if !slices.ContainsFunc(r.idle, need.FitsIn) {
		return line + " " + sessionfacts.RoomStaysFull
	}
	var all holders
	for _, h := range r.held {
		all.sessions += h.sessions
		all.checks += h.checks
	}
	var by []string
	if all.checks > 0 {
		by = append(by, textutil.Plural(all.checks, "check", "checks"))
	}
	if all.sessions > 0 {
		by = append(by, textutil.Plural(all.sessions, "session", "sessions"))
	}
	switch all.checks + all.sessions {
	case 0:
		return line
	case 1:
		return line + " " + by[0] + " holds the nodes."
	}
	return line + " " + textutil.AndList(by) + " hold the nodes."
}

func byteText(b int64) string {
	if b%(1<<30) == 0 {
		return fmt.Sprintf("%dGi", b>>30)
	}
	return fmt.Sprintf("%dMi", b>>20)
}

// readPlaces reads the nodes' room for an admission; nil when placer is
// nil (no node bound). A failed read leaves read false: nothing new starts
// until the nodes can be read.
func readPlaces(ctx context.Context, placer *Placer) *nodeRoom {
	if placer == nil {
		return nil
	}
	room, err := placer.Read(ctx)
	if err != nil {
		return &nodeRoom{}
	}
	return room
}

// cacheReserve is the storage every node keeps for the caches of repos:
// the cap of each distinct cache, once. A cache directory may reach its
// project's cap (infra's local-path setup prunes it to the size its claim
// requests); local-path enforces no limit and a pod's request does not
// count the directory, which stays on the node up to 14 days after its
// last claim, so every node keeps the cap of every cache the factory runs,
// whether or not a pod mounts it now. Only the agents' caches are claims:
// a CI pod's cache is its own emptyDir, inside its ephemeral storage.
func cacheReserve(repos []CIRepo) int64 {
	caps := map[string]int64{}
	for _, r := range repos {
		if r.AgentCache != "" {
			caps[r.AgentCache] = int64(r.CacheGiB) << 30
		}
	}
	var sum int64
	for _, b := range caps {
		sum += b
	}
	return sum
}
