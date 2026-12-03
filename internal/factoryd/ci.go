package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// CIConfig carries the untrusted PR-runner spawner's facts (task 41):
// one ephemeral gVisor pod per waiting Actions job, no repository or
// registry credentials, default-deny egress.
type CIConfig struct {
	FactoryNamespace string // where the pull secret lives
	NamespacePrefix  string // "factory-agents-ci-"
	// Repos are the repositories served, each with the token that lists
	// its jobs and registers its runners: the code repository with the
	// registrar token, every registered project with its own CI token.
	Repos func(ctx context.Context) ([]CIRepo, error)
	Label string // "pr-untrusted"; the runner also declares ":host"
	// BuildLabel jobs get the same runner pod plus a throwaway build VM in
	// the Hetzner CI project (buildvm.go).
	BuildLabel string // "pr-untrusted-build"
	// TrustedLabel is main CI's runner label: its jobs are only timed in
	// Queue, never served. "" = ubuntu-latest.
	TrustedLabel string
	// Queue times every label's jobs; nil = a queue on the no-op meter.
	Queue        *CIQueue
	RunnerImage  string // pinned digest, host-mode (Dockerfile.runner)
	PullSecret   string // registry pull secret copied into the CI namespace
	GitBaseURL   string // in-cluster Forgejo — same host RunnerConfig.GitBaseURL uses, not the public API host
	RegistryHost string // the store's public host, where a build job's buildctl fetches the VM's registry tokens ("" = git.aisoftwarefactory.world)
	PollInterval time.Duration
	JobTimeout   time.Duration // activeDeadlineSeconds
	// MaxConcurrent caps the live CI namespaces; jobs beyond it stay
	// waiting in Forgejo for a later tick. 0 = 8.
	MaxConcurrent int
	// Cluster stores a runner pod's death record, which reads the
	// incident log and the nodes' kernel kill lines of Kernel; nil
	// Cluster records none.
	Cluster ClusterStore
	Kernel  KernelSource
	// Scrub scrubs the errors the death records' reads and writes log.
	Scrub *redact.Scrubber
}

func (c *CIConfig) setDefaults() {
	if c.NamespacePrefix == "" {
		c.NamespacePrefix = "factory-agents-ci-"
	}
	if c.Label == "" {
		c.Label = "pr-untrusted"
	}
	if c.BuildLabel == "" {
		c.BuildLabel = "pr-untrusted-build"
	}
	if c.TrustedLabel == "" {
		c.TrustedLabel = "ubuntu-latest"
	}
	if c.RegistryHost == "" {
		c.RegistryHost = "git.aisoftwarefactory.world"
	}
	if c.Queue == nil {
		c.Queue = NewCIQueue(telemetry.Noop())
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 10 * time.Second
	}
	if c.JobTimeout <= 0 {
		// 60 minutes: a cold compile of the three images outran the old
		// 45-minute deadline (run 2376 cancelled at 44m26s) while each
		// buildctl still had budget of its own (roadmap 203, step 3).
		c.JobTimeout = 60 * time.Minute
	}
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = 8
	}
}

// CIRepo is a repository the spawner serves and the token that lists its
// jobs and registers its runners, which Forgejo keeps to the repository's
// owner (Forgejo.Access's Actions token). Project names a factory
// project, whose main workflow runs here too and reaches
// factoryd and Forgejo's SSH.
type CIRepo struct {
	Repo    Repo
	Token   string
	Project string
	// Cache is the claim of the project's CI cache (design 4.6), apart from
	// its agents' cache-<project>: the checks gate merges
	Cache string
	// AgentCache is the claim of the project's agents' cache.
	AgentCache string
	// CacheGiB is the cap of each of the two caches.
	CacheGiB int
	// Staging is the namespace of the project's staging environment, which
	// its main workflow's smokeLabel job smoke-tests; "" none.
	Staging string
}

// CIReposOf serves every project agents work on.
func CIReposOf(f *Forgejo, projects interface {
	Projects(ctx context.Context) ([]Project, error)
}) func(ctx context.Context) ([]CIRepo, error) {
	return func(ctx context.Context) ([]CIRepo, error) {
		ps, err := projects.Projects(ctx)
		if err != nil {
			return nil, err
		}
		var out []CIRepo
		for _, p := range ps {
			if !p.Coder() {
				continue
			}
			r := CIRepo{Repo: p.Repo(), Token: f.Access(p).Actions, Cache: ciCacheName(p.Name), AgentCache: agentCacheName(p.Name), CacheGiB: p.CacheGiB}
			if p.Objects == policy.ObjectsFactory {
				r.Project = p.Name
				if e, ok := p.Staging(); ok {
					r.Staging = e.Namespace
				}
			}
			out = append(out, r)
		}
		return out, nil
	}
}

// CISpawner polls Forgejo for Actions jobs waiting on cfg.Label,
// cfg.BuildLabel or a staging project's smokeLabel and, for each one not yet
// served, registers an ephemeral runner and spawns a namespace holding one
// gVisor pod running `forgejo-runner one-job --wait` (plus, for a
// build-label job, a build VM the pod reaches over mTLS). Only a smoke
// runner is bound to its job (serveSmoke): for the other labels Forgejo's
// own scheduler decides which waiting job a connected runner ends up
// serving. The namespace name and its factory.ai/task label
// carry the job id, so a restart or a second poll tick never spawns a second
// runner for the same job.
type CISpawner struct {
	cfg     CIConfig
	kube    Kube
	forgejo *Forgejo
	builds  *BuildVMs
	now     func() time.Time
	// tornDown remembers build jobs whose namespace was torn down, so one
	// Forgejo still lists as waiting gets no second VM within
	// ciReclaimWindow; the poll loop is the only user.
	tornDown map[int64]time.Time
	// roomless holds, for each waiting job no node has room for, the poll
	// that first found none: a restart starts the wait anew.
	roomless map[int64]time.Time
	// vmTries counts the build VMs each live build job got: a job whose
	// first VM never answered gets one more, its last try.
	vmTries map[int64]int
	// pullFails holds, for each waiting job, how many of its runner pods
	// were torn down because they could not pull their image, with the last
	// one's reason and time: from ciPullTries on the job gets a pod only
	// every ciPullRetry.
	pullFails map[int64]pullFail
	// pullSeen is when the spawner first saw each namespace's pod fail its
	// pull, while it still does.
	pullSeen map[string]time.Time
	// smokeDone maps each smoke job decided (staging opened, the runner
	// torn down, or never served) to the handle of the attempt decided,
	// while Forgejo still lists the job: a re-run is a new attempt.
	// smokeMissed maps a job to the attempt whose task was not yet listed,
	// logged once.
	smokeDone, smokeMissed map[int64]string
	// sweeps run in each reconcile pass, after the CI namespaces'
	sweeps []func(ctx context.Context)
	// raise takes what each poll saw of the runner pods' starts (RaiseStarts)
	raise func(ctx context.Context, holds []RunnerHold, started bool, now time.Time) error
	// deaths reads how a runner pod ended, within deathBound
	// (ciDeathBound); it never waits for a kill line
	deaths     deathReader
	deathBound time.Duration
}

// SweepEachPass has the reconcile pass call sweep as well; set before Run.
// The upstream copy's leftover namespaces go this way.
func (s *CISpawner) SweepEachPass(sweep func(ctx context.Context)) {
	s.sweeps = append(s.sweeps, sweep)
}

// RaiseStarts has each poll that read every runner pod and every job list
// hand raise the causes that keep runner pods from starting, and whether a
// runner pod runs or no job waits for one; set before Run.
func (s *CISpawner) RaiseStarts(raise func(ctx context.Context, holds []RunnerHold, started bool, now time.Time) error) {
	s.raise = raise
}

// RunnerHold is one cause that keeps runner pods from starting, as a poll
// saw it: Key and Words name it, At is when its first pod or job had waited
// on it for ciStartWait, and Lines say what each one waits on.
type RunnerHold struct {
	Key, Words string
	At         time.Time
	Lines      []string
}

// runnerStarts is what one poll saw of the runner pods' starts: the
// causes they wait on, whether one runs, and whether a read failed.
type runnerStarts struct {
	holds   []RunnerHold
	running bool
	unread  bool
}

// add counts line under the cause key, which held its pod or job from at.
func (st *runnerStarts) add(key, words string, at time.Time, line string) {
	i := slices.IndexFunc(st.holds, func(h RunnerHold) bool { return h.Key == key })
	if i < 0 {
		st.holds = append(st.holds, RunnerHold{Key: key, Words: words, At: at})
		i = len(st.holds) - 1
	}
	h := &st.holds[i]
	h.At, h.Lines = earliest(h.At, at), append(h.Lines, line)
}

// ciStartWait is how long a runner pod may stay Pending before the cause
// it waits on is raised: its pull, its claim's provision and its placement
// take seconds to minutes when nothing is wrong.
const ciStartWait = 10 * time.Minute

// hold adds to st the cause the Pending runner pod of ns waits on, once it
// has waited ciStartWait since its scheduling was first decided (its
// PodScheduled condition): a volume claim of the namespace that is not
// bound, with the claim's newest event, else the scheduler's refusal or the
// first container that waits, with the pod's newest event. The pod stays:
// the scheduler and the provisioner retry it themselves.
func (s *CISpawner) hold(ctx context.Context, ns string, st *runnerStarts) {
	d, err := s.kube.PodDiagnosis(ctx, ns, ciPodName)
	if err != nil {
		log.Printf("ci spawner: %s: read the Pending runner pod: %v", ns, err)
		st.unread = true
		return
	}
	i := slices.IndexFunc(d.Conditions, func(c PodCondition) bool { return c.Type == "PodScheduled" })
	if i < 0 || s.now().Sub(d.Conditions[i].Since) < ciStartWait {
		return
	}
	at := d.Conditions[i].Since.Add(ciStartWait)
	claims, err := s.kube.VolumeClaims(ctx, ns)
	if err != nil {
		log.Printf("ci spawner: %s: read the volume claims of the Pending runner pod: %v", ns, err)
		st.unread = true
		return
	}
	for _, c := range claims {
		if c.Phase != "Bound" {
			st.add("claim", "a volume claim is not bound", at, fmt.Sprintf("the volume claim %s in %s is %s: %s", c.Name, ns, c.Phase, cmp.Or(c.Event, "no event")))
			return
		}
	}
	key, words := "pending", "they stay Pending"
	if d.Conditions[i].Status == "False" {
		key, words = "unscheduled", "no node takes them"
	} else if j := slices.IndexFunc(d.Containers, func(c ContainerState) bool { return c.State == "waiting" }); j >= 0 {
		key, words = "wait/"+d.Containers[j].Reason, "a container waits with "+d.Containers[j].Reason
	}
	line := "the runner pod in " + ns + " waits: " + cmp.Or(waitsOn(d), "Pending")
	if e, err := s.kube.NewestPodEvent(ctx, ns, ciPodName); err == nil && e != "" {
		line += "; its newest event: " + e
	}
	st.add(key, words, at, line)
}

// noRoom adds to st the cause of a waiting job that no node has had room
// for since ciStartWait: it gets no pod, so no pod shows what it waits on.
func (s *CISpawner) noRoom(job int64, label string, st *runnerStarts) {
	if s.roomless == nil {
		s.roomless = map[int64]time.Time{}
	}
	since, ok := s.roomless[job]
	if !ok {
		since = s.now()
		s.roomless[job] = since
	}
	if s.now().Sub(since) >= ciStartWait {
		st.add("no-room", "no node has room for them", since.Add(ciStartWait), fmt.Sprintf("job %d (%s) gets no runner pod: no node has room for it", job, label))
	}
}

// ciReclaimWindow: a job whose runner served another waiting job is still
// served by the next build runner that registers; after the window it is
// claimed for itself again.
const ciReclaimWindow = 3 * time.Minute

const (
	ciPodName    = "ci-runner"
	ciSecretName = "ci-runner-registration"
)

func NewCISpawner(cfg CIConfig, forgejo *Forgejo, kube Kube, builds *BuildVMs) (*CISpawner, error) {
	cfg.setDefaults()
	if cfg.FactoryNamespace == "" || cfg.Repos == nil || cfg.RunnerImage == "" || cfg.GitBaseURL == "" {
		return nil, fmt.Errorf("ci spawner: FactoryNamespace, Repos, RunnerImage, GitBaseURL are required")
	}
	if u, err := url.Parse(cfg.GitBaseURL); err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("ci spawner: GitBaseURL %q is not an absolute URL", cfg.GitBaseURL)
	}
	if builds == nil {
		return nil, fmt.Errorf("ci spawner: build VMs are required")
	}
	return &CISpawner{cfg: cfg, kube: kube, forgejo: forgejo, builds: builds, deaths: deathReader{kube: kube, cluster: cfg.Cluster, kernel: cfg.Kernel, margin: ciDeathMargin, scrub: cfg.Scrub}, deathBound: ciDeathBound, now: time.Now, tornDown: map[int64]time.Time{}, vmTries: map[int64]int{}, pullFails: map[int64]pullFail{}, pullSeen: map[string]time.Time{}, smokeDone: map[int64]string{}, smokeMissed: map[int64]string{}}, nil
}

// Run polls until ctx ends. A poll failure logs and waits for the next
// tick rather than retrying in a tight loop.
func (s *CISpawner) Run(ctx context.Context) {
	tick := time.NewTicker(s.cfg.PollInterval)
	defer tick.Stop()
	for {
		s.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// ciJobKind distinguishes the ordinary runner (build: false) from a
// pr-untrusted-build job, which additionally gets a build VM, and from a
// smoke runner, which takes only the job attempt named by handle.
type ciJobKind struct {
	label  string
	build  bool
	smoke  bool
	handle string
	// node is the node the fit check chose for the pod: the pod is pinned
	// to it, so admission and placement agree
	node string
}

func (s *CISpawner) jobKinds() []ciJobKind {
	return []ciJobKind{
		{label: s.cfg.Label},
		{label: s.cfg.BuildLabel, build: true},
	}
}

func (s *CISpawner) poll(ctx context.Context) {
	repos, err := s.cfg.Repos(ctx)
	if err != nil {
		log.Printf("ci spawner: repositories: %v", err)
		return
	}
	var starts runnerStarts
	slots := s.cfg.MaxConcurrent - s.reconcile(ctx, repos, &starts)
	fit := &fitReader{read: func() (*storageFit, error) { return s.storageFit(ctx, repos) }}

	unread, waiting := map[string]bool{}, map[int64]bool{}
	s.serveSmoke(ctx, repos, &slots, fit, waiting, unread)
	s.jobs(ctx, repos, s.cfg.TrustedLabel, unread)
	defer s.raiseStarts(ctx, &starts, waiting, unread)
	for _, kind := range s.jobKinds() {
		for _, rj := range s.jobs(ctx, repos, kind.label, unread) {
			job := rj.job
			if job.Status != "waiting" {
				continue
			}
			waiting[job.ID] = true
			if s.pullHeld(job.ID, kind.label, rj.repo) {
				continue
			}
			served, err := s.served(ctx, job.ID)
			if err != nil {
				log.Printf("ci spawner: check job %d served: %v", job.ID, err)
				continue
			}
			if served {
				continue
			}
			if slots <= 0 {
				log.Printf("ci spawner: job %d (%s) stays queued: %d runners live, the cap", job.ID, kind.label, s.cfg.MaxConcurrent)
				continue
			}
			node, fits := s.fitsStorage(fit, job.ID, rj.repo, kind)
			if !fits {
				s.noRoom(job.ID, kind.label, &starts)
				continue
			}
			delete(s.roomless, job.ID)
			kind := kind
			kind.node = node
			if kind.build {
				if at, ok := s.tornDown[job.ID]; ok && s.now().Sub(at) < ciReclaimWindow {
					continue
				}
				free, err := s.builds.FreeSlot(ctx)
				if err != nil {
					log.Printf("ci spawner: job %d stays queued: build vm slots: %v", job.ID, err)
					continue
				}
				if !free {
					log.Printf("ci spawner: job %d (%s) stays queued: no build VM slot (%d live at most, or backing off a provider failure)", job.ID, kind.label, s.builds.cfg.Max)
					continue
				}
			}
			if err := s.spawn(ctx, rj.repo, job.ID, kind); err != nil {
				log.Printf("ci spawner: spawn for job %d of %s: %v", job.ID, rj.repo.Repo, err)
				continue
			}
			fit.take(kind.node, s.podNeed(kind, rj.repo.Cache))
			slots--
		}
	}
}

// raiseStarts ends a poll: a job Forgejo no longer lists as waiting is
// forgotten, unless its repository's list, or with no repository known any
// list, was not read; each job whose pulls the spawner gave up on is a
// cause of its own; and a poll that read every pod and every list hands
// starts to raise, started when a runner pod runs or no job waits.
func (s *CISpawner) raiseStarts(ctx context.Context, starts *runnerStarts, waiting map[int64]bool, unread map[string]bool) {
	maps.DeleteFunc(s.pullFails, func(id int64, f pullFail) bool {
		return !waiting[id] && !unread[f.repo] && (f.repo != "" || len(unread) == 0)
	})
	if len(unread) == 0 {
		maps.DeleteFunc(s.roomless, func(id int64, _ time.Time) bool { return !waiting[id] })
	}
	for _, id := range slices.Sorted(maps.Keys(s.pullFails)) {
		if f := s.pullFails[id]; f.tries >= ciPullTries {
			starts.add("pull", "their image cannot be pulled", f.at,
				fmt.Sprintf("job %d: %d runner pods could not pull their image, the last with %s", id, f.tries, f.why))
		}
	}
	if s.raise == nil || starts.unread || len(unread) > 0 {
		return
	}
	started := starts.running || !slices.Contains(slices.Collect(maps.Values(waiting)), true)
	if err := s.raise(ctx, starts.holds, started, s.now()); err != nil {
		log.Printf("ci spawner: the alerts of the runner pods' starts: %v", err)
	}
}

// ciCacheName and agentCacheName are the claims of project name's CI and
// agent caches.
func ciCacheName(name string) string    { return "cache-ci-" + name }
func agentCacheName(name string) string { return "cache-agent-" + name }

// cacheReserve is the storage every node keeps for the caches of repos:
// the cap of each distinct cache, once. A cache directory may reach its
// project's cap (infra's local-path setup prunes it to the size its claim
// requests); local-path enforces no limit and a pod's request does not
// count the directory, which stays on the node up to 14 days after its
// last claim, so every node keeps the cap of every cache the factory runs,
// whether or not a pod mounts it now.
func cacheReserve(repos []CIRepo) int64 {
	caps := map[string]int64{}
	for _, r := range repos {
		for _, c := range []string{r.Cache, r.AgentCache} {
			if c != "" {
				caps[c] = int64(r.CacheGiB) << 30
			}
		}
	}
	var sum int64
	for _, b := range caps {
		sum += b
	}
	return sum
}

// storageFit is the room each node has for runner pods, as one poll reads
// it and then spends it on the pods it spawns: ephemeral storage in bytes
// (a node's allocatable less what its pods request and less the caches'
// caps), and CPU in millicores and memory in bytes (allocatable less what
// its pods request; a node that reports none counts none). A node with a
// NoSchedule or NoExecute taint is out: a runner pod tolerates none. The
// pods no node holds yet place on the roomiest nodes by storage. names are
// the nodes', for pinning a pod to the one chosen.
type storageFit struct {
	free    []int64
	cpu     []int64
	mem     []int64
	limited []bool // the node reports CPU or memory allocatable
	tainted []bool
	names   []string
}

// podNeed is what a runner pod takes of a node.
type podNeed struct{ storage, cpu, mem int64 }

func (s *CISpawner) storageFit(ctx context.Context, repos []CIRepo) (*storageFit, error) {
	nodes, unplaced, err := s.kube.NodeStorage(ctx)
	if err != nil {
		return nil, err
	}
	reserve := cacheReserve(repos)
	f := &storageFit{}
	var most int64 // the most a node has free of requests alone
	for _, n := range nodes {
		f.free = append(f.free, n.Allocatable-n.Requested-reserve)
		f.cpu = append(f.cpu, n.AllocatableCPU-n.RequestedCPU)
		f.mem = append(f.mem, n.AllocatableMemory-n.RequestedMemory)
		f.limited = append(f.limited, n.AllocatableCPU > 0 || n.AllocatableMemory > 0)
		f.tainted = append(f.tainted, slices.ContainsFunc(n.Taints, func(t NodeTaint) bool { return t.Effect == "NoSchedule" || t.Effect == "NoExecute" }))
		f.names = append(f.names, n.Name)
		most = max(most, n.Allocatable-n.Requested)
	}
	if pod := s.podStorage(ciJobKind{label: s.cfg.Label}, ""); reserve > 0 && most >= pod && f.roomiest() >= 0 && f.free[f.roomiest()] < pod {
		s.starved(repos, reserve, most, pod)
	}
	for _, req := range unplaced {
		f.take(req)
	}
	return f, nil
}

// starved says, once per poll, that the caches' caps leave no node room for
// a runner pod that the nodes' requests alone leave room for.
func (s *CISpawner) starved(repos []CIRepo, reserve, most, pod int64) {
	var caches []string
	for _, r := range repos {
		for _, c := range []string{r.Cache, r.AgentCache} {
			if c != "" && !slices.Contains(caches, c) {
				caches = append(caches, c)
			}
		}
	}
	log.Printf("ci spawner: the caches' caps leave no node room for a pull request runner pod: %d GiB reserved on every node for %d caches (%s), the roomiest node has %d GiB free of requests and the pod requests %d GiB; pull request jobs stay queued",
		reserve>>30, len(caches), strings.Join(caches, ", "), most>>30, pod>>30)
	s.cfg.Queue.StorageStarved(context.Background(), reserve)
}

// fitReader reads the nodes' storage once per poll, at the first job that
// waits for a pod.
type fitReader struct {
	read func() (*storageFit, error)
	fit  *storageFit
	err  error
	done bool
}

func (r *fitReader) get() (*storageFit, error) {
	if !r.done {
		r.fit, r.err = r.read()
		r.done = true
	}
	return r.fit, r.err
}

// take spends a spawned pod's room on the node name; a poll that read none
// spends none.
func (r *fitReader) take(node string, need podNeed) {
	if r.fit == nil {
		return
	}
	if i := slices.Index(r.fit.names, node); i >= 0 {
		r.fit.free[i] -= need.storage
		r.fit.cpu[i] -= need.cpu
		r.fit.mem[i] -= need.mem
	}
}

// roomiest is the index of the node with the most free storage, -1 for none.
func (f *storageFit) roomiest() int {
	best := -1
	for i, n := range f.free {
		if best < 0 || n > f.free[best] {
			best = i
		}
	}
	return best
}

// take places a pod of req bytes of storage no node holds yet on the
// roomiest node, free or not.
func (f *storageFit) take(req int64) {
	if i := f.roomiest(); i >= 0 {
		f.free[i] -= req
	}
}

// pick is the index of the untainted node with the most free storage that
// has room for need in storage, CPU and memory, -1 for none.
func (f *storageFit) pick(need podNeed) int {
	best := -1
	for i := range f.free {
		if f.tainted[i] || f.free[i] < need.storage || f.limited[i] && (f.cpu[i] < need.cpu || f.mem[i] < need.mem) {
			continue
		}
		if best < 0 || f.free[i] > f.free[best] {
			best = i
		}
	}
	return best
}

// podStorage is the ephemeral storage a runner pod of kind for a project
// cache requests, in bytes.
func (s *CISpawner) podStorage(kind ciJobKind, cache string) int64 {
	return s.podNeed(kind, cache).storage
}

// podNeed is what the runner pod of kind for a project cache requests.
func (s *CISpawner) podNeed(kind ciJobKind, cache string) podNeed {
	return podNeedOf(s.runnerPodSpec(kind, cache, nil, false))
}

// podNeedOf is what the first container of pod requests.
func podNeedOf(pod map[string]any) podNeed {
	c := pod["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	requests := c["resources"].(map[string]any)["requests"].(map[string]any)
	storage, _ := requests["ephemeral-storage"].(string)
	cpu, _ := requests["cpu"].(string)
	mem, _ := requests["memory"].(string)
	var need podNeed
	need.storage, _ = parseBytes(storage)
	need.cpu, _ = parseMilli(cpu)
	need.mem, _ = parseBytes(mem)
	return need
}

// RunnerNeed is what a pull request runner pod requests of a node.
func (s *CISpawner) RunnerNeed() podNeed { return s.podNeed(ciJobKind{label: s.cfg.Label}, "") }

// fitsStorage reports whether the runner pod of job fits on a node's free
// ephemeral storage, CPU and memory, and the node it takes; when it does
// not (or the nodes cannot be read) the job stays queued in Forgejo and the
// log names the shortfall.
func (s *CISpawner) fitsStorage(reader *fitReader, jobID int64, repo CIRepo, kind ciJobKind) (node string, fits bool) {
	fit, fitErr := reader.get()
	if fitErr != nil {
		log.Printf("ci spawner: job %d (%s) stays queued: node storage: %v", jobID, kind.label, fitErr)
		return "", false
	}
	need := s.podNeed(kind, repo.Cache)
	if i := fit.pick(need); i >= 0 {
		return fit.names[i], true
	}
	var most int64
	if i := fit.roomiest(); i >= 0 {
		most = fit.free[i]
	}
	log.Printf("ci spawner: job %d (%s) stays queued: the pod requests %d GiB of ephemeral storage, %d m CPU and %d MiB of memory and no untainted node has them free after the caches' caps, the roomiest has %d GiB of storage free",
		jobID, kind.label, need.storage>>30, need.cpu, need.mem>>20, most>>30)
	return "", false
}

// smokeLabel is the runner label of a project's smoke job, the one job
// that reaches its staging (the template's ci.yml).
func smokeLabel(project string) string { return project + "-smoke" }

// serveSmoke serves each staging project's smokeLabel jobs (roadmap 162),
// and marks its waiting jobs in waiting and a repository whose list failed
// in unread, for the pull counts.
// Forgejo 15 lists a waiting job without its run, so a smoke runner takes
// only the job attempt it was spawned for (--handle, also the namespace's
// CIHandleLabel) and starts without staging; once it took the job,
// admitSmoke reads the job's run. A smoke namespace whose job Forgejo no
// longer lists waiting or running, or lists waiting as another attempt, is
// torn down: a bound runner never serves another job.
func (s *CISpawner) serveSmoke(ctx context.Context, repos []CIRepo, slots *int, fit *fitReader, waiting map[int64]bool, unread map[string]bool) {
	listed := map[int64]bool{}
	complete := true
	for _, r := range repos {
		if r.Staging == "" {
			continue
		}
		label := smokeLabel(r.Project)
		jobs, err := s.forgejo.RunJobs(ctx, r, label)
		if err != nil {
			log.Printf("ci spawner: jobs of %s (%s): %v", r.Repo, label, err)
			complete = false
			unread[r.Repo.String()] = true
			continue
		}
		s.cfg.Queue.Observe(ctx, label, jobs)
		for _, job := range jobs {
			listed[job.ID] = true
			waiting[job.ID] = waiting[job.ID] || job.Status == "waiting"
			if h, ok := s.smokeDone[job.ID]; ok && h == job.Handle {
				continue
			}
			switch {
			case job.Status == "waiting" && job.Handle == "":
				log.Printf("ci spawner: job %d (%s) names no handle to bind a runner to: not served", job.ID, label)
				s.smokeDone[job.ID] = ""
			case job.Status == "waiting":
				nss, err := s.kube.ListNamespacesByLabel(ctx, "factory.ai/task", jobLabel(job.ID))
				switch {
				case err != nil:
					log.Printf("ci spawner: check job %d served: %v", job.ID, err)
				case len(nss) > 0 && (nss[0].Terminating || nss[0].Labels[CIHandleLabel] == job.Handle):
				case len(nss) > 0:
					// cancelled and re-run: the runner waits on a dead attempt
					log.Printf("ci spawner: %s: bound to attempt %s, its job now waits as %s: torn down", nss[0].Name, nss[0].Labels[CIHandleLabel], job.Handle)
					s.teardown(ctx, nss[0].Name, repos)
				case s.pullHeld(job.ID, label, r):
				case *slots <= 0:
					log.Printf("ci spawner: job %d (%s) stays queued: %d runners live, the cap", job.ID, label, s.cfg.MaxConcurrent)
				default:
					kind := ciJobKind{label: label, smoke: true, handle: job.Handle}
					node, fits := s.fitsStorage(fit, job.ID, r, kind)
					if !fits {
						continue
					}
					kind.node = node
					if err := s.spawn(ctx, r, job.ID, kind); err != nil {
						log.Printf("ci spawner: spawn for job %d of %s: %v", job.ID, r.Repo, err)
						continue
					}
					fit.take(kind.node, s.podNeed(kind, r.Cache))
					*slots--
				}
			case job.TaskID != 0:
				s.admitSmoke(ctx, r, job, repos)
			}
		}
	}
	if !complete {
		return
	}
	for _, m := range []map[int64]string{s.smokeDone, s.smokeMissed} {
		for id := range m {
			if !listed[id] {
				delete(m, id)
			}
		}
	}
	names, err := s.kube.ListNamespacesByLabel(ctx, CIRoleLabel, ciRoleSmoke)
	if err != nil {
		log.Printf("ci spawner: smoke namespaces: %v", err)
		return
	}
	for _, ns := range names {
		id, err := strconv.ParseInt(strings.TrimPrefix(ns.Name, s.cfg.NamespacePrefix), 10, 64)
		if ns.Terminating || err != nil || listed[id] {
			continue
		}
		log.Printf("ci spawner: %s: its smoke job is neither waiting nor running: torn down", ns.Name)
		s.teardown(ctx, ns.Name, repos)
	}
}

// admitSmoke decides a smoke job its runner took: a run that is a push to
// main opens staging's egress to the runner, any other run tears it down.
// Only a runner bound to the attempt that runs is decided on.
func (s *CISpawner) admitSmoke(ctx context.Context, r CIRepo, job CIJob, repos []CIRepo) {
	nss, err := s.kube.ListNamespacesByLabel(ctx, "factory.ai/task", jobLabel(job.ID))
	if err != nil {
		log.Printf("ci spawner: check job %d served: %v", job.ID, err)
		return
	}
	if len(nss) == 0 || nss[0].Terminating || nss[0].Labels[CIHandleLabel] != job.Handle {
		return
	}
	tasks, err := s.forgejo.ActionTasks(ctx, r.Token, r.Repo.Owner, r.Repo.Name, 1)
	if err != nil {
		log.Printf("ci spawner: job %d: tasks of %s: %v", job.ID, r.Repo, err)
		return
	}
	i := slices.IndexFunc(tasks, func(t ActionTask) bool { return t.ID == job.TaskID })
	if i < 0 {
		if s.smokeMissed[job.ID] != job.Handle {
			log.Printf("ci spawner: job %d: its task %d is not among %s's newest tasks", job.ID, job.TaskID, r.Repo)
			s.smokeMissed[job.ID] = job.Handle
		}
		return
	}
	run := tasks[i].RunNumber
	// the filters only narrow the answer: a Forgejo that drops one answers
	// the newest runs, so the run's own fields decide
	runs, err := s.forgejo.ActionRuns(ctx, r.Token, r.Repo.Owner, r.Repo.Name,
		url.Values{"run_number": {strconv.FormatInt(run, 10)}, "event": {"push"}, "ref": {"refs/heads/main"}})
	if err != nil {
		log.Printf("ci spawner: job %d: run %d of %s: %v", job.ID, run, r.Repo, err)
		return
	}
	ns := s.namespaceFor(job.ID)
	if !slices.ContainsFunc(runs, func(x ActionRun) bool {
		return x.Index == run && x.Event == "push" && x.PushedRef() == "refs/heads/main"
	}) {
		log.Printf("ci spawner: job %d (%s) is in run %d, no push to main: no staging, its runner torn down", job.ID, smokeLabel(r.Project), run)
		s.smokeDone[job.ID] = job.Handle
		s.teardown(ctx, ns, repos)
		return
	}
	if err := s.kube.ApplyCiliumNetworkPolicy(ctx, ns, "ci-egress", s.ciEgressSpec(nil, r, r.Staging)); err != nil {
		log.Printf("ci spawner: job %d: open %s to %s: %v", job.ID, ns, r.Staging, err)
		return
	}
	s.smokeDone[job.ID] = job.Handle
}

type repoJob struct {
	repo CIRepo
	job  CIJob
}

// jobs lists label's jobs of every repository and hands them to the queue
// meter, which only sees a complete poll: a repository that fails to list
// would make its waiting jobs look vanished. It marks such a repository
// in unread.
func (s *CISpawner) jobs(ctx context.Context, repos []CIRepo, label string, unread map[string]bool) []repoJob {
	var out []repoJob
	var all []CIJob
	complete := true
	for _, r := range repos {
		jobs, err := s.forgejo.RunJobs(ctx, r, label)
		if err != nil {
			log.Printf("ci spawner: jobs of %s (%s): %v", r.Repo, label, err)
			complete = false
			unread[r.Repo.String()] = true
			continue
		}
		for _, j := range jobs {
			out = append(out, repoJob{repo: r, job: j})
		}
		all = append(all, jobs...)
	}
	if complete {
		s.cfg.Queue.Observe(ctx, label, all)
	}
	return out
}

func (s *CISpawner) served(ctx context.Context, jobID int64) (bool, error) {
	names, err := s.kube.NamespacesByLabel(ctx, "factory.ai/task", jobLabel(jobID))
	if err != nil {
		return false, err
	}
	return len(names) > 0, nil
}

func jobLabel(jobID int64) string { return "ci-" + strconv.FormatInt(jobID, 10) }

// namespaceFor names the namespace after the Forgejo job id,
// not the runner registration id: the job id is known up front from the
// waiting-jobs poll, and it is what a second poll or a restart must
// recognize to avoid spawning twice.
func (s *CISpawner) namespaceFor(jobID int64) string {
	return fmt.Sprintf("%s%d", s.cfg.NamespacePrefix, jobID)
}

func (s *CISpawner) spawn(ctx context.Context, repo CIRepo, jobID int64, kind ciJobKind) error {
	name := fmt.Sprintf("ci-job-%d", jobID)
	reg, err := s.forgejo.RegisterCIRunner(ctx, repo, name)
	if err != nil {
		return fmt.Errorf("register runner: %w", err)
	}
	ns := s.namespaceFor(jobID)
	if err := s.setupNamespace(ctx, ns, jobID, repo, reg, kind); err != nil {
		if derr := s.forgejo.DeleteCIRunner(ctx, repo, reg.ID); derr != nil {
			log.Printf("ci spawner: rollback delete runner %d: %v", reg.ID, derr)
		}
		return fmt.Errorf("setup namespace %s: %w", ns, err)
	}
	return nil
}

type ciSetupStep struct {
	name string
	do   func() error
}

func (s *CISpawner) setupNamespace(ctx context.Context, ns string, jobID int64, repo CIRepo, reg CIRunnerRegistration, kind ciJobKind) error {
	labels := map[string]string{
		"factory.ai/task":                    jobLabel(jobID),
		"factory.ai/ci":                      "true", // the build cache admits reads from these namespaces
		"pod-security.kubernetes.io/enforce": "restricted",
	}
	if repo.Project != "" {
		// factoryd's ingress admits a project run's runner to its alerts endpoint
		labels[CIProjectLabel] = repo.Project
	}
	if kind.smoke {
		labels[CIRoleLabel] = ciRoleSmoke
		labels[CIHandleLabel] = kind.handle
	}
	if err := createFactorydNamespace(ctx, s.kube, s.cfg.FactoryNamespace, ns, labels); err != nil {
		return err
	}
	// The VM comes after the namespace: the collector reads a missing
	// namespace as a finished job and would delete a VM made before it. A
	// failure from here on leaves the namespace podless for the next
	// reconcile, whose teardown releases the VM.
	var vm *BuildVM
	if kind.build {
		provisioned, err := s.builds.Provision(ctx, jobID)
		if err != nil {
			return fmt.Errorf("build vm: %w", err)
		}
		vm = &provisioned
		s.vmTries[jobID]++
	}
	core := "/api/v1/namespaces/" + ns
	steps := []ciSetupStep{
		{"resource quota", func() error {
			return s.kube.Create(ctx, core+"/resourcequotas", map[string]any{
				"apiVersion": "v1", "kind": "ResourceQuota",
				"metadata": map[string]any{"name": "ci"},
				"spec":     map[string]any{"hard": ciQuota},
			})
		}},
		{"limit range", func() error {
			return s.kube.Create(ctx, core+"/limitranges", map[string]any{
				"apiVersion": "v1", "kind": "LimitRange",
				"metadata": map[string]any{"name": "ci"},
				"spec": map[string]any{"limits": []any{map[string]any{
					"type":           "Container",
					"default":        ciLimits,
					"defaultRequest": ciRequests,
					"max":            ciLimits,
				}}},
			})
		}},
		{"service account", func() error {
			return s.kube.CreateServiceAccount(ctx, ns, "ci-runner")
		}},
		{"egress policy", func() error {
			return s.kube.CreateCiliumNetworkPolicy(ctx, ns, "ci-egress", s.ciEgressSpec(vm, repo, ""))
		}},
		{"runner registration secret", func() error {
			// forgejo-runner reads its token from a file (--token-url
			// file:...), never from argv or an env var that would land in
			// the stored pod spec; the uuid, factoryd's own runner id and
			// the repository it is registered in ride the same secret
			// since none is repository or registry-scoped.
			return s.kube.CreateSecret(ctx, ns, ciSecretName, "", map[string]string{
				"token":     reg.Secret,
				"uuid":      reg.UUID,
				"runner_id": strconv.FormatInt(reg.ID, 10),
				"repo":      repo.Repo.String(),
			})
		}},
		{"pull secret", func() error {
			return copyPullSecret(ctx, s.kube, s.cfg.FactoryNamespace, s.cfg.PullSecret, ns)
		}},
	}
	if !kind.smoke {
		steps = append(steps, ciSetupStep{"cache claim", func() error {
			return s.kube.Create(ctx, core+"/persistentvolumeclaims", cacheClaim(repo.Cache, repo.CacheGiB))
		}})
	}
	if vm != nil {
		steps = append(steps, ciSetupStep{"buildkit client secret", func() error {
			return s.kube.CreateSecret(ctx, ns, buildTLSSecret, "", buildTLSSecretData(vm.PKI))
		}})
	}
	if err := runSetupSteps(ctx, steps); err != nil {
		return err
	}
	return s.kube.CreatePod(ctx, ns, ciPodName, s.runnerPodSpec(kind, repo.Cache, vm, s.vmTries[jobID] > 1))
}

// reconcile tears down CI namespaces whose pod has finished — successfully,
// on failure, or because activeDeadlineSeconds elapsed (kubelet marks that
// Failed with reason DeadlineExceeded, already covered by phase !=
// Succeeded && phase != Failed) — and those whose pod cannot pull its
// image (pullFailed), which would hold its storage until that deadline. A namespace whose pod never got created
// (a setup crash between the namespace step and the pod step) reads as
// "not found", torn down the same way. It reports how many namespaces are
// still live; one whose status cannot be read counts as live, so the cap
// fails closed. A namespace already Terminating (deletionTimestamp set) is
// skipped entirely: teardown deleted it, its RoleBinding usually went with
// it, so a pod read there answers Forbidden; the namespace is neither read
// nor logged nor counted as live. Each live pod's start goes to st: whether
// it runs, and what a Pending one waits on (hold).
func (s *CISpawner) reconcile(ctx context.Context, repos []CIRepo, st *runnerStarts) (live int) {
	for id, at := range s.tornDown {
		if s.now().Sub(at) >= ciReclaimWindow {
			delete(s.tornDown, id)
		}
	}
	names, err := s.kube.ListNamespacesByLabel(ctx, "pod-security.kubernetes.io/enforce", "restricted")
	if err != nil {
		log.Printf("ci spawner: reconcile list: %v", err)
		st.unread = true
	}
	if err == nil {
		maps.DeleteFunc(s.pullSeen, func(name string, _ time.Time) bool {
			return !slices.ContainsFunc(names, func(ns NamespaceInfo) bool { return ns.Name == name && !ns.Terminating })
		})
	}
	for _, ns := range names {
		if !isCINamespace(s.cfg.NamespacePrefix, ns.Name) {
			continue
		}
		if ns.Terminating {
			continue // teardown already took it; no read, not live
		}
		phase, _, wait, err := s.kube.PodStatus(ctx, ns.Name, ciPodName)
		if err != nil && !errors.Is(err, ErrNotFound) {
			log.Printf("ci spawner: reconcile %s status: %v", ns.Name, err)
			st.unread = true
			live++
			continue
		}
		pull := err == nil && s.pullFailed(ns.Name, wait)
		if err == nil && phase != "Succeeded" && phase != "Failed" && !pull {
			st.running = st.running || phase == "Running"
			if phase == "Pending" {
				s.hold(ctx, ns.Name, st)
			}
			live++
			continue
		}
		if !pull {
			s.recordDeath(ctx, ns.Name, phase, err != nil)
		}
		if err == nil {
			if id, perr := strconv.ParseInt(strings.TrimPrefix(ns.Name, s.cfg.NamespacePrefix), 10, 64); perr == nil {
				if pull {
					// no runner ran and its VM served nothing: the job waits
					// for a new pod at once, which copies the pull secret anew
					f := s.pullFails[id]
					f.tries, f.why, f.at = f.tries+1, wait.Reason+": "+wait.Message, s.now()
					s.pullFails[id] = f
					delete(s.pullSeen, ns.Name)
					delete(s.vmTries, id)
					if f.tries < ciPullTries {
						log.Printf("ci spawner: %s: the runner pod of job %d cannot pull its image (%s): torn down, and the job spawns again with a new copy of the pull secret (try %d of %d)",
							ns.Name, id, f.why, f.tries, ciPullTries)
					} else {
						log.Printf("ci spawner: %s: the runner pod of job %d cannot pull its image (%s): torn down after %d tries", ns.Name, id, f.why, f.tries)
					}
				} else if _, ready, _ := s.kube.PodInitFinished(ctx, ns.Name, ciPodName); phase == "Failed" && !ready && s.vmTries[id] == 1 {
					// its first VM never answered and the init container
					// failed the pod before the runner took the job: the
					// job is still waiting, for a second VM at once
					log.Printf("ci spawner: %s: build vm never answered buildkitd, replaced once", ns.Name)
				} else { // a runner ran: its job may still be listed waiting
					delete(s.vmTries, id)
					delete(s.pullFails, id)
					s.tornDown[id] = s.now()
					s.recordReady(ctx, ns.Name, id)
				}
			}
		}
		s.teardown(ctx, ns.Name, repos)
	}
	s.sweepOrphanRunners(ctx, repos)
	for _, sweep := range s.sweeps {
		sweep(ctx)
	}
	return live
}

// ciDeathBound bounds the read of one ended runner pod's death, so a slow
// source holds its teardown no longer; the kernel's lines leave the last
// ciDeathMargin of it to the pod's other reads.
const (
	ciDeathBound  = 10 * time.Second
	ciDeathMargin = 2 * time.Second
)

// recordDeath stores the death of the runner pod of ns, which ended in
// phase or is gone, under its runner's registration UUID, which its job's
// log names: a pod that ended Succeeded has one only when the nodes'
// kernel logs hold a kill of it, a gone one only when its events show it
// existed.
func (s *CISpawner) recordDeath(ctx context.Context, ns, phase string, gone bool) {
	if s.deaths.cluster == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, s.deathBound)
	defer cancel()
	data, err := s.kube.GetSecretData(rctx, ns, ciSecretName)
	if err != nil && !errors.Is(err, ErrNotFound) {
		log.Printf("ci spawner: %s: read the runner registration for its death: %v", ns, err)
	}
	runner := data["uuid"]
	if runner == "" {
		return
	}
	var pod PodDiagnosis
	if gone {
		events, err := s.kube.PodEvents(rctx, ns, ciPodName)
		if err != nil {
			log.Printf("ci spawner: %s: read the gone runner pod's events: %v", ns, err)
		}
		if len(events) == 0 {
			return
		}
	} else if pod, err = s.kube.PodDiagnosis(rctx, ns, ciPodName); err != nil {
		log.Printf("ci spawner: %s: read the ended runner pod: %v", ns, err)
	}
	if phase == "Succeeded" && !s.killedIn(rctx, ns, pod) {
		return
	}
	// a pod gone unread has no known start: its life is read as its end
	started := pod.StartedAt
	if started.IsZero() {
		started = s.now()
	}
	death := s.deaths.read(rctx, deathInput{ns: ns, pod: ciPodName, uid: pod.UID, node: pod.Node, started: started, ended: s.now()})
	death.Started = pod.StartedAt
	if err := s.deaths.cluster.PutPodDeath(ctx, PodDeath{Kind: "ci", Runner: runner, Record: death}); err != nil {
		log.Printf("ci spawner: %s: store the death of runner %s: %s", ns, runner, s.deaths.scrub.String(err.Error()))
	}
}

// killedIn says whether the nodes' kernel logs hold a kill of pod in its
// life.
func (s *CISpawner) killedIn(ctx context.Context, ns string, pod PodDiagnosis) bool {
	if s.deaths.kernel == nil || pod.UID == "" || pod.StartedAt.IsZero() {
		return false
	}
	kills, err := s.deaths.kernel.KernelLines(ctx, pod.StartedAt, s.now(), pod.UID)
	if err != nil {
		log.Printf("ci spawner: %s: read the kernel lines of the ended runner pod: %v", ns, err)
	}
	return slices.ContainsFunc(kills, func(k KernelKill) bool { return k.PodUID == pod.UID })
}

// ciPullWait is how long a runner pod may fail to pull its image before
// the spawner gives its room back: the kubelet's own retries cover a
// registry's short outage inside it.
const ciPullWait = 3 * time.Minute

// ciPullTries is how many runner pods of one job may fail their pull one
// after the other: the second and third copy the pull secret anew, which
// covers a rotated token.
const ciPullTries = 3

// ciPullRetry is how long a job waits for its next pod after ciPullTries
// failed pulls: a registry that came back serves the job with no human,
// and one that stays down costs one pod's storage for ciPullWait in it.
const ciPullRetry = 15 * time.Minute

// pullFail counts a job's runner pods that could not pull their image; why
// is the last one's waiting reason and the pull's message, at when it was
// torn down, repo the job's repository once a list named it.
type pullFail struct {
	tries int
	why   string
	at    time.Time
	repo  string
}

// pullHeld says waiting job id of repo, listed under label, gets no pod
// now: ciPullTries of its runner pods could not pull their image, and the
// last less than ciPullRetry ago. It logs that, with when the next try
// comes, and notes the job's repository.
func (s *CISpawner) pullHeld(id int64, label string, repo CIRepo) bool {
	f, ok := s.pullFails[id]
	if !ok {
		return false
	}
	f.repo = repo.Repo.String()
	s.pullFails[id] = f
	next := f.at.Add(ciPullRetry)
	if f.tries < ciPullTries || !s.now().Before(next) {
		return false
	}
	log.Printf("ci spawner: job %d (%s) stays queued: its runner pod could not pull its image (%s): the next try comes at %s", id, label, f.why, stamp(next))
	return true
}

// pullFailed says the pod of namespace ns, which waits in wait, has failed
// its image pull for longer than ciPullWait since the spawner first saw it
// fail: it never starts, and holds its node's storage until its deadline.
// A pod that waits in anything else has no failed pull to count from.
func (s *CISpawner) pullFailed(ns string, wait PodWait) bool {
	if wait.Reason != "ErrImagePull" && wait.Reason != "ImagePullBackOff" {
		delete(s.pullSeen, ns)
		return false
	}
	seen, ok := s.pullSeen[ns]
	if !ok {
		s.pullSeen[ns] = s.now()
		return false
	}
	return s.now().Sub(seen) > ciPullWait
}

// recordReady hands a build runner's buildkitd-ready time to its VM's
// row before the teardown releases it.
func (s *CISpawner) recordReady(ctx context.Context, ns string, jobID int64) {
	at, ok, err := s.kube.PodInitFinished(ctx, ns, ciPodName)
	if err != nil {
		log.Printf("ci spawner: %s buildkitd ready: %v", ns, err)
	}
	if !ok {
		return
	}
	if err := s.builds.SetReady(ctx, jobID, at); err != nil {
		log.Printf("ci spawner: %s buildkitd ready: %v", ns, err)
	}
}

func isCINamespace(prefix, ns string) bool {
	return len(ns) > len(prefix) && ns[:len(prefix)] == prefix
}

// teardown deregisters ns's runner, releases its build VM and reclaims the
// namespace. A VM that fails to release is the collector's: its rows stay
// open and the missing namespace marks the job finished. A Forbidden
// or otherwise failed read of the registration secret must not be treated
// like "no secret was ever written": the namespace is left for the next
// reconcile tick to retry, rather than deleted with the registration still
// live in Forgejo.
func (s *CISpawner) teardown(ctx context.Context, ns string, repos []CIRepo) {
	data, err := s.kube.GetSecretData(ctx, ns, ciSecretName)
	switch {
	case err == nil:
		// a namespace from before projects names no repository: the code's
		i := slices.IndexFunc(repos, func(r CIRepo) bool {
			return r.Repo.String() == data["repo"] || (data["repo"] == "" && r.Project == "")
		})
		id, convErr := strconv.ParseInt(data["runner_id"], 10, 64)
		switch {
		case convErr != nil:
		case i < 0:
			// an ephemeral runner deregisters itself; the orphan sweep of
			// its repository takes one that did not
			log.Printf("ci spawner: %s: runner %d of %q: not a repository served now, left to itself", ns, id, data["repo"])
		default:
			if err := s.forgejo.DeleteCIRunner(ctx, repos[i], id); err != nil {
				log.Printf("ci spawner: delete runner registration for %s: %v", ns, err)
			}
		}
	case errors.Is(err, ErrNotFound):
		// no registration secret was ever written; nothing to deregister
	default:
		log.Printf("ci spawner: read registration secret for %s: %v", ns, err)
		return
	}
	if jobID, err := strconv.ParseInt(strings.TrimPrefix(ns, s.cfg.NamespacePrefix), 10, 64); err == nil {
		if err := s.builds.Release(ctx, jobID); err != nil {
			log.Printf("ci spawner: release build vm of %s: %v", ns, err)
		}
	}
	if err := s.kube.DeleteNamespace(ctx, ns); err != nil && !errors.Is(err, ErrNotFound) {
		log.Printf("ci spawner: delete namespace %s: %v", ns, err)
	}
	deleteReleasedCaches(ctx, s.kube)
}

// sweepOrphanRunners deregisters runners that spawn's own naming convention
// (jobIDFromRunnerName) ties to a job, but for which no namespace exists.
// spawn can crash after RegisterCIRunner succeeds but before the namespace
// (or its registration secret) is ever written, leaving nothing local to
// reconcile from; Forgejo's own runner list is the only record that
// survives that crash. The single poll loop runs reconcile to completion
// before spawning any job in the same tick, so a runner this finds with no
// namespace can only be left over from a previous, crashed process.
func (s *CISpawner) sweepOrphanRunners(ctx context.Context, repos []CIRepo) {
	for _, repo := range repos {
		s.sweepRepo(ctx, repo)
	}
}

func (s *CISpawner) sweepRepo(ctx context.Context, repo CIRepo) {
	runners, err := s.forgejo.ListCIRunners(ctx, repo)
	if err != nil {
		log.Printf("ci spawner: sweep orphan runners of %s: list: %v", repo.Repo, err)
		return
	}
	for _, r := range runners {
		jobID, ok := jobIDFromRunnerName(r.Name)
		if !ok {
			continue
		}
		names, err := s.kube.NamespacesByLabel(ctx, "factory.ai/task", jobLabel(jobID))
		if err != nil {
			log.Printf("ci spawner: sweep orphan runner %d: %v", r.ID, err)
			continue
		}
		if len(names) > 0 {
			continue
		}
		if err := s.forgejo.DeleteCIRunner(ctx, repo, r.ID); err != nil {
			log.Printf("ci spawner: sweep delete orphan runner %d: %v", r.ID, err)
		}
	}
}

// jobIDFromRunnerName recovers the job id spawn named the runner for
// ("ci-job-<id>"); a name that doesn't match this shape was not spawn's.
func jobIDFromRunnerName(name string) (int64, bool) {
	const prefix = "ci-job-"
	if !strings.HasPrefix(name, prefix) {
		return 0, false
	}
	id, err := strconv.ParseInt(name[len(prefix):], 10, 64)
	return id, err == nil
}

// CI namespace resources: the test packages run in parallel (roadmap 222,
// item 3) and gosec needs headroom; a namespace holds exactly one pod.
// The nodes have 8 CPUs each.
var (
	ciRequests = map[string]any{"cpu": "1", "memory": "1Gi"}
	ciLimits   = map[string]any{"cpu": "4", "memory": "5Gi"}
	ciQuota    = map[string]any{
		"pods":            "1",
		"requests.cpu":    "1",
		"requests.memory": "1Gi",
		"limits.cpu":      "4",
		"limits.memory":   "5Gi",
	}
)

// createFactorydNamespace creates ns with labels and binds factoryd's
// account to factoryd-task in it: factoryd reads nothing in the namespace
// without the binding, so no reconcile could tear down one that lacks it. A
// namespace whose binding fails is deleted again.
func createFactorydNamespace(ctx context.Context, kube Kube, factoryNamespace, ns string, labels map[string]string) error {
	if err := kube.CreateNamespace(ctx, ns, labels); err != nil {
		return fmt.Errorf("create namespace: %w", err)
	}
	if err := retryForbidden(ctx, func() error {
		return kube.Create(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+ns+"/rolebindings", map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
			"metadata": map[string]any{"name": "factoryd"},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "factoryd-task"},
			"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": factoryNamespace}},
		})
	}); err != nil && !errors.Is(err, ErrAlreadyExists) {
		if derr := kube.DeleteNamespace(ctx, ns); derr != nil && !errors.Is(derr, ErrNotFound) {
			log.Printf("delete namespace %s without its role binding: %v", ns, derr)
		}
		return fmt.Errorf("setup role binding: %w", err)
	}
	return nil
}

func runSetupSteps(ctx context.Context, steps []ciSetupStep) error {
	for _, step := range steps {
		if err := retryForbidden(ctx, step.do); err != nil && !errors.Is(err, ErrAlreadyExists) {
			return fmt.Errorf("setup %s: %w", step.name, err)
		}
	}
	return nil
}

// ciSecurityContext is every CI container's: non-root, no capability, a
// read-only root.
func ciSecurityContext() map[string]any {
	return map[string]any{
		"runAsNonRoot":             true,
		"runAsUser":                1000,
		"runAsGroup":               1000,
		"allowPrivilegeEscalation": false,
		"capabilities":             map[string]any{"drop": []any{"ALL"}},
		"readOnlyRootFilesystem":   true,
	}
}

// Egress rules of a CI-style namespace's Cilium policy: the in-cluster
// Forgejo's HTTP port, hosts by name on 443 and kube-dns for exactly the
// names in dns.
func forgejoHTTPEgress() map[string]any {
	return map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "forgejo",
				"k8s:app.kubernetes.io/name":      "forgejo",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "3000", "protocol": "TCP"}},
		}},
	}
}

// athensEgress admits the factory's Go module proxy (infra
// k8s/platform/athens) on its HTTP port: every sandbox and the CI runner
// fetch Go modules from it, never from the public proxy, whose downloads
// storage.googleapis.com serves.
func athensEgress() map[string]any {
	return map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "platform",
				"k8s:app.kubernetes.io/name":      "athens",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "3000", "protocol": "TCP"}},
		}},
	}
}

// edgeGatewayEgress admits the edge gateway, entity ingress, on 443: where
// in-cluster DNS sends the store's public host. The gateway's Envoy holds the
// pod's own policy on its upstream leg too, so a pod that reaches the store
// this way needs forgejoHTTPEgress as well.
func edgeGatewayEgress() map[string]any {
	return map[string]any{
		"toEntities": []any{"ingress"},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "443", "protocol": "TCP"}},
		}},
	}
}

// fqdnEgress admits each name of names, a matchName or a matchPattern
// entry, on 443.
func fqdnEgress(names []any) map[string]any {
	return map[string]any{
		"toFQDNs": names,
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "443", "protocol": "TCP"}},
		}},
	}
}

func dnsEgress(names []any) map[string]any {
	return map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "kube-system",
				"k8s:k8s-app":                     "kube-dns",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "53", "protocol": "ANY"}},
			"rules": map[string]any{"dns": names},
		}},
	}
}

// matchNames is names as the matchName entries of an FQDN or DNS rule.
func matchNames(names ...string) []any {
	out := make([]any, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]any{"matchName": n})
	}
	return out
}

func (s *CISpawner) runnerPodSpec(kind ciJobKind, cache string, vm *BuildVM, lastTry bool) map[string]any {
	pullSecrets := []any{}
	if s.cfg.PullSecret != "" {
		pullSecrets = append(pullSecrets, map[string]any{"name": s.cfg.PullSecret})
	}
	env := []any{
		map[string]any{"name": "HOME", "value": "/home/runner"},
		// go test takes -p from GOMAXPROCS: two packages compile, vet and run at once
		map[string]any{"name": "GOMAXPROCS", "value": "2"},
		map[string]any{"name": "RUNNER_UUID", "valueFrom": map[string]any{
			"secretKeyRef": map[string]any{"name": ciSecretName, "key": "uuid"}}},
	}
	mounts := []any{
		map[string]any{"name": "workspace", "mountPath": "/workspace"},
		map[string]any{"name": "home", "mountPath": "/home/runner"},
		map[string]any{"name": "tmp", "mountPath": "/tmp"},
		map[string]any{"name": "registration", "mountPath": "/var/run/secrets/ci", "readOnly": true},
	}
	// the runner checks jobs out under home: a build job writes its layer
	// caches and image layouts to the workspace, any other job only the
	// runner's own files
	workspace := "1Gi"
	if kind.build {
		workspace = "8Gi"
	}
	volumes := []any{
		map[string]any{"name": "workspace", "emptyDir": map[string]any{"sizeLimit": workspace}},
		map[string]any{"name": "home", "emptyDir": map[string]any{"sizeLimit": "2Gi"}},
		// main jobs run cold: GOCACHE, GOPATH and npm's
		// cache live here, and a real app's cold checks pass 1 GiB (the
		// kubelet then kills the pod mid-download; round 2's exit test,
		// linkshort3 runs 1 to 22)
		map[string]any{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": "4Gi"}},
		map[string]any{"name": "registration", "secret": map[string]any{"secretName": ciSecretName}},
	}
	// pull request jobs write the project's CI cache: the smoke runner,
	// which staging admits, reads nothing from it
	if !kind.smoke {
		for _, e := range cacheEnv {
			env = append(env, e)
		}
		mounts = append(mounts, cacheMounts...)
		volumes = append(volumes, cacheVolumes(cache)...)
	}
	securityContext := ciSecurityContext()
	resources := map[string]any{"requests": ciRequests, "limits": ciLimits}
	initContainers := []any{}
	if vm != nil {
		env = append(env, buildVMEnv(vm.IPv4)...)
		mounts = append(mounts, map[string]any{"name": buildTLSSecret, "mountPath": buildTLSDir, "readOnly": true})
		volumes = append(volumes, map[string]any{"name": buildTLSSecret, "secret": map[string]any{"secretName": buildTLSSecret}})
		// trusted code waits for buildkitd before the job's own steps run;
		// its finish, written by the kubelet, is the VM's ready time when
		// it reports ready (a refused termination-log write loses only the
		// sample). A first VM that never answers fails the pod before the
		// runner takes the job, which reconcile then gives a second VM; on
		// that last try the runner starts anyway and pr.yml's own wait
		// fails the job, loudly
		initEnv := buildVMEnv(vm.IPv4)
		if lastTry {
			initEnv = append(initEnv, map[string]any{"name": "BUILDKITD_LAST_TRY", "value": "1"})
		}
		initContainers = append(initContainers, map[string]any{
			"name":    buildReadyContainer,
			"image":   s.cfg.RunnerImage,
			"command": []any{"/bin/sh", "-c", buildReadyScript},
			"env":     initEnv,
			"volumeMounts": []any{
				map[string]any{"name": "tmp", "mountPath": "/tmp"},
				map[string]any{"name": buildTLSSecret, "mountPath": buildTLSDir, "readOnly": true},
			},
			"resources":       resources,
			"securityContext": securityContext,
		})
	}
	labels := map[string]string{"app.kubernetes.io/name": "ci-runner"}
	args := []any{
		"one-job",
		"--url", s.cfg.GitBaseURL,
		"--uuid", "$(RUNNER_UUID)",
		"--token-url", "file:/var/run/secrets/ci/token",
		"--label", kind.label + ":host",
	}
	if kind.smoke {
		labels[CIRoleLabel] = ciRoleSmoke
		args = append(args, "--handle", kind.handle)
	}
	args = append(args, "--wait")
	spec := map[string]any{
		"restartPolicy":                "Never",
		"activeDeadlineSeconds":        int64(s.cfg.JobTimeout / time.Second),
		"runtimeClassName":             "gvisor",
		"serviceAccountName":           "ci-runner",
		"automountServiceAccountToken": false,
		"securityContext": map[string]any{
			"seccompProfile": map[string]any{"type": "RuntimeDefault"},
		},
		"imagePullSecrets":              pullSecrets,
		"terminationGracePeriodSeconds": 30,
		"dnsConfig":                     map[string]any{"options": []any{map[string]any{"name": "ndots", "value": "1"}}},
		"containers": []any{map[string]any{
			"name":            "runner",
			"image":           s.cfg.RunnerImage,
			"command":         []any{"/bin/sh", "-c", cacheUmaskSh, "/usr/local/bin/forgejo-runner"},
			"args":            args,
			"env":             env,
			"resources":       resources,
			"volumeMounts":    mounts,
			"workingDir":      "/workspace",
			"securityContext": securityContext,
		}},
		"initContainers": initContainers,
		"volumes":        volumes,
	}
	if kind.node != "" {
		spec["affinity"] = map[string]any{"nodeAffinity": map[string]any{
			"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{"nodeSelectorTerms": []any{map[string]any{
				"matchFields": []any{map[string]any{"key": "metadata.name", "operator": "In", "values": []any{kind.node}}}}}}}}
	}
	return requestEmptyDirs(map[string]any{
		"metadata": map[string]any{"labels": labels},
		"spec":     spec,
	})
}

const (
	buildReadyContainer = "buildkitd-ready"
	buildReadyMessage   = "ready"
	buildReadyScript    = `if timeout 180 sh -c 'until buildctl --tlsdir "$BUILDKIT_TLS_DIR" --tlsservername "$BUILDKIT_TLS_SERVERNAME" debug workers >/dev/null; do sleep 2; done'; then echo ` + buildReadyMessage + ` > /dev/termination-log; exit 0; fi; test -n "${BUILDKITD_LAST_TRY:-}"`
)

// buildCacheHost is the in-cluster registry pr.yml's image-build reads
// layer caches from (infra k8s/platform/build-cache).
const buildCacheHost = "build-cache.forgejo.svc.cluster.local"

// athensHost is the factory's Go module proxy (infra k8s/platform/athens):
// every sandbox and the CI runner fetch Go modules from it.
const athensHost = "athens.platform.svc.cluster.local"

// A project run's further callees: Forgejo's SSH (its Service's port 22
// is the pod's 2222) and factoryd.
const (
	forgejoSSHHost = "forgejo-ssh.forgejo.svc.cluster.local"
	forgejoSSHPort = "2222"
	factorydHost   = "factoryd.factory.svc.cluster.local"
	// CIProjectLabel marks a CI namespace running a project's job.
	CIProjectLabel = "factory.ai/ci-project"
	// CIRoleLabel marks a smoke runner's namespace and pod: staging admits
	// on 8080 only such pods of its own project.
	CIRoleLabel = "factory.ai/ci-role"
	ciRoleSmoke = "smoke"
	// CIHandleLabel names the job attempt a smoke namespace's runner is
	// bound to.
	CIHandleLabel = "factory.ai/ci-handle"
)

// ciEgressSpec allows exactly what a host-mode Actions job needs:
// the in-cluster Forgejo service (checkout, job protocol — same
// toEndpoints reasoning as workerEgressSpec, not toFQDNs), the factory's
// Go module proxy (infra k8s/platform/athens), the npm registry, and the
// host actions/checkout resolves against. No Kubernetes API, no other
// namespace, no LiteLLM, no gateway.
// A build job additionally reaches its own VM's buildkitd, the read-only
// build cache (its own policy refuses writes) and, since BuildKit fetches
// registry tokens through the client session, the token services of the
// store and of Docker Hub (a project's Dockerfile may still name it);
// layers and release downloads are the VM's. In-cluster DNS answers the
// store's public host with the edge gateway, whose envoy enforces this
// policy and answers 403 to a destination the policy names by its FQDN:
// the gateway is entity ingress, admitted on 443. With staging, the runner
// reaches that namespace's Services: admitSmoke grants it a smoke runner
// whose run is a push to main.
func (s *CISpawner) ciEgressSpec(vm *BuildVM, repo CIRepo, staging string) map[string]any {
	project := repo.Project != ""
	u, _ := url.Parse(s.cfg.GitBaseURL) // validated in NewCISpawner
	fqdns := []string{
		"data.forgejo.org",   // DEFAULT_ACTIONS_URL: where actions/checkout resolves from
		"registry.npmjs.org", // npm ci
	}
	if vm != nil {
		fqdns = append(fqdns, "auth.docker.io") // buildctl's session fetches the build VM's registry tokens
	}
	hosts := append(slices.Clone(fqdns), u.Hostname(), athensHost)
	if vm != nil {
		hosts = append(hosts, buildCacheHost, s.cfg.RegistryHost)
	}
	if project {
		hosts = append(hosts, factorydHost, forgejoSSHHost)
	}
	dnsNames := matchNames(hosts...)
	if staging != "" {
		dnsNames = append(dnsNames, map[string]any{"matchPattern": "*." + staging + ".svc.cluster.local"})
	}

	egress := []any{forgejoHTTPEgress(), athensEgress(), fqdnEgress(matchNames(fqdns...)), dnsEgress(dnsNames)}
	if project {
		// a project's main workflow pushes its roll commits with its deploy
		// key over Forgejo's SSH and asks factoryd's alerts endpoint
		egress = append(egress, map[string]any{
			"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "forgejo", "k8s:app.kubernetes.io/name": "forgejo"}}},
			"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": forgejoSSHPort, "protocol": "TCP"}}}},
		}, map[string]any{
			"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": s.cfg.FactoryNamespace, "k8s:app": "factoryd"}}},
			"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "8080", "protocol": "TCP"}}}},
		})
	}
	if staging != "" {
		egress = append(egress, map[string]any{
			"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{"k8s:io.kubernetes.pod.namespace": staging}}},
			"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "80", "protocol": "TCP"},
				map[string]any{"port": "443", "protocol": "TCP"}, map[string]any{"port": "8080", "protocol": "TCP"}}}},
		})
	}
	if vm != nil {
		egress = append(egress, buildVMEgressRule(vm.IPv4), edgeGatewayEgress(), map[string]any{
			"toEndpoints": []any{map[string]any{
				"matchLabels": map[string]string{
					"k8s:io.kubernetes.pod.namespace": "forgejo",
					"k8s:app.kubernetes.io/name":      "build-cache",
				},
			}},
			"toPorts": []any{map[string]any{
				"ports": []any{map[string]any{"port": "5000", "protocol": "TCP"}},
			}},
		})
	}

	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": "ci-runner"},
		},
		"egressDeny": []any{
			map[string]any{"toCIDR": []string{"169.254.169.254/32"}},
		},
		"egress": egress,
	}
}
