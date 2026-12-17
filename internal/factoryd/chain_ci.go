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
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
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
	// the Hetzner CI project (chain_buildvm.go), or on a base without
	// build machines the pod alone.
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
	Cluster kube.ClusterStore
	Kernel  kube.KernelSource
	// Scrub scrubs the errors the death records' reads and writes log.
	Scrub *redact.Scrubber
	// Placer places each runner pod on a node before it is created.
	Placer *Placer
	// PriorityClass is the runner pods' priority class; "" for none.
	PriorityClass string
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

// CIReposOf serves every project agents work on.
func CIReposOf(f *forge.Forgejo, projects interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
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
			r := CIRepo{Repo: p.Repo(), Token: f.Access(p).Actions, AgentCache: agentCacheName(p.Name), CacheGiB: p.CacheGiB, CI: p.CI}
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
// build-label job, a build VM the pod reaches over mTLS). Each runner is
// bound to the job attempt it was spawned for (--handle, also the
// namespace's CIHandleLabel), so its pod requests what that job needs
// (policy.CIConfig). The namespace name and its factory.ai/task label
// carry the job id, so a restart or a second poll tick never spawns a second
// runner for the same job.
type CISpawner struct {
	cfg     CIConfig
	kube    kube.Kube
	forgejo *forge.Forgejo
	builds  *BuildVMs // nil: the base has no build machines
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
	// while Forgejo still lists the job: a re-run is a new attempt. A job
	// of any label listed waiting with no handle is in it with "", logged
	// once: no runner can be bound to it.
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
	h.At, h.Lines = activityio.Earliest(h.At, at), append(h.Lines, line)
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
	i := slices.IndexFunc(d.Conditions, func(c kube.PodCondition) bool { return c.Type == "PodScheduled" })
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
	} else if j := slices.IndexFunc(d.Containers, func(c kube.ContainerState) bool { return c.State == "waiting" }); j >= 0 {
		key, words = "wait/"+d.Containers[j].Reason, "a container waits with "+d.Containers[j].Reason
	}
	line := "the runner pod in " + ns + " waits: " + cmp.Or(WaitsOn(d), "Pending")
	if e, err := s.kube.NewestPodEvent(ctx, ns, ciPodName); err == nil && e != "" {
		line += "; its newest event: " + e
	}
	st.add(key, words, at, line)
}

// noRoom adds to st the cause of a waiting job that no node has had room
// for since ciStartWait: it gets no pod, so no pod shows what it waits on.
func (s *CISpawner) noRoom(job int64, label, why string, st *runnerStarts) {
	if s.roomless == nil {
		s.roomless = map[int64]time.Time{}
	}
	since, ok := s.roomless[job]
	if !ok {
		since = s.now()
		s.roomless[job] = since
	}
	if s.now().Sub(since) >= ciStartWait {
		st.add("no-room", "no node has room for them", since.Add(ciStartWait), fmt.Sprintf("job %d (%s) gets no runner pod: %s", job, label, why))
	}
}

// ciReclaimWindow: a build job whose runner ran may still be listed waiting
// for a moment; within the window it gets no second VM.
const ciReclaimWindow = 3 * time.Minute

const (
	ciPodName    = "ci-runner"
	ciSecretName = "ci-runner-registration"
)

func NewCISpawner(cfg CIConfig, forgejo *forge.Forgejo, kube kube.Kube, builds *BuildVMs) (*CISpawner, error) {
	cfg.setDefaults()
	if cfg.FactoryNamespace == "" || cfg.Repos == nil || cfg.RunnerImage == "" || cfg.GitBaseURL == "" {
		return nil, fmt.Errorf("ci spawner: FactoryNamespace, Repos, RunnerImage, GitBaseURL are required")
	}
	if cfg.Placer == nil {
		return nil, fmt.Errorf("ci spawner: the placer is required")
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

// ciJobKind is the runner one job gets: the ordinary runner (build:
// false), a pr-untrusted-build job's, which additionally gets a build VM,
// or a smoke runner. Every runner takes only the job attempt named by
// handle; job is the job's name, which sizes its pod.
type ciJobKind struct {
	label  string
	build  bool
	smoke  bool
	handle string
	job    string
	// node is the node the placer chose for the pod: the pod is pinned to
	// it, so the room and the scheduler agree
	node string
}

// jobKinds: without build machines a build-label job's runner gets no
// BUILDKIT_HOST, and pr.yml's image-build ends without a build.
func (s *CISpawner) jobKinds() []ciJobKind {
	return []ciJobKind{
		{label: s.cfg.Label},
		{label: s.cfg.BuildLabel, build: s.builds != nil},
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
	unread, waiting, listed := map[string]bool{}, map[int64]bool{}, map[int64]bool{}
	// the room the pods this poll creates takes is promised until the poll
	// ends: the next poll's read holds them
	var promised []func()
	defer func() {
		for _, release := range promised {
			release()
		}
	}()
	s.serveSmoke(ctx, repos, &slots, &starts, waiting, listed, unread, &promised)
	for _, rj := range s.jobs(ctx, repos, s.cfg.TrustedLabel, unread) {
		listed[rj.job.ID] = true
	}
	defer s.raiseStarts(ctx, &starts, waiting, unread)
	for _, kind := range s.jobKinds() {
		for _, rj := range s.jobs(ctx, repos, kind.label, unread) {
			job := rj.job
			listed[job.ID] = true
			if job.Status != "waiting" {
				continue
			}
			waiting[job.ID] = true
			if s.pullHeld(job.ID, kind.label, rj.repo) || !s.unserved(ctx, job, kind.label, repos) {
				continue
			}
			if slots <= 0 {
				log.Printf("ci spawner: job %d (%s) stays queued: %d runners live, the cap", job.ID, kind.label, s.cfg.MaxConcurrent)
				continue
			}
			kind := kind
			kind.handle, kind.job = job.Handle, job.Name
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
			if s.spawnPlaced(ctx, rj.repo, job.ID, kind, &starts, &promised) {
				slots--
			}
		}
	}
	if len(unread) == 0 {
		for _, m := range []map[int64]string{s.smokeDone, s.smokeMissed} {
			maps.DeleteFunc(m, func(id int64, _ string) bool { return !listed[id] })
		}
		s.sweepUnlisted(ctx, repos, listed)
	}
}

// sweepUnlisted tears down each live CI namespace whose job no list of
// this poll holds, waiting or running: its bound runner would wait until
// its deadline for a job that was cancelled.
func (s *CISpawner) sweepUnlisted(ctx context.Context, repos []CIRepo, listed map[int64]bool) {
	names, err := s.kube.ListNamespacesByLabel(ctx, "pod-security.kubernetes.io/enforce", "restricted")
	if err != nil {
		log.Printf("ci spawner: sweep list: %v", err)
		return
	}
	for _, ns := range names {
		id, err := strconv.ParseInt(strings.TrimPrefix(ns.Name, s.cfg.NamespacePrefix), 10, 64)
		if !isCINamespace(s.cfg.NamespacePrefix, ns.Name) || err != nil || ns.Terminating || listed[id] {
			continue
		}
		log.Printf("ci spawner: %s: its job is neither waiting nor running: torn down", ns.Name)
		s.teardown(ctx, ns.Name, repos)
	}
}

// unserved reports whether job, listed waiting under label, still needs a
// runner: it has a handle to bind one to, and no live namespace serves its
// attempt. A namespace bound to another attempt of it (the job was
// cancelled and re-run) waits on a dead attempt and is torn down.
func (s *CISpawner) unserved(ctx context.Context, job forge.CIJob, label string, repos []CIRepo) bool {
	if job.Handle == "" {
		if _, ok := s.smokeDone[job.ID]; !ok {
			log.Printf("ci spawner: job %d (%s) names no handle to bind a runner to: not served", job.ID, label)
			s.smokeDone[job.ID] = ""
		}
		return false
	}
	nss, err := s.kube.ListNamespacesByLabel(ctx, "factory.ai/task", jobLabel(job.ID))
	switch {
	case err != nil:
		log.Printf("ci spawner: check job %d served: %v", job.ID, err)
		return false
	case len(nss) > 0 && (nss[0].Terminating || nss[0].Labels[CIHandleLabel] == job.Handle):
		return false
	case len(nss) > 0:
		log.Printf("ci spawner: %s: bound to attempt %s, its job now waits as %s: torn down", nss[0].Name, nss[0].Labels[CIHandleLabel], job.Handle)
		s.teardown(ctx, nss[0].Name, repos)
		return false
	}
	return true
}

// spawnPlaced takes the room the runner pod of job needs and spawns it,
// pinned to the node the room chose, and reports whether it did; the
// promise lasts until the poll ends (promised). A job no node has room for
// stays queued in Forgejo, and the log names the shortfall.
func (s *CISpawner) spawnPlaced(ctx context.Context, repo CIRepo, jobID int64, kind ciJobKind, starts *runnerStarts, promised *[]func()) bool {
	node, release, why, err := s.cfg.Placer.Take(ctx, s.namespaceFor(jobID)+"/"+ciPodName, podNeedOf(s.runnerPodSpec(kind, repo, nil, false)))
	switch {
	case err != nil:
		log.Printf("ci spawner: job %d (%s) stays queued: the nodes cannot be read: %v", jobID, kind.label, err)
		return false
	case release == nil:
		log.Printf("ci spawner: job %d (%s, %s) stays queued: %s", jobID, kind.label, kind.job, why)
		s.noRoom(jobID, kind.label, why, starts)
		return false
	}
	kind.node = node
	if err := s.spawn(ctx, repo, jobID, kind); err != nil {
		release()
		log.Printf("ci spawner: spawn for job %d of %s: %v", jobID, repo.Repo, err)
		return false
	}
	delete(s.roomless, jobID)
	*promised = append(*promised, release)
	return true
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

// agentCacheName is the claim of project name's agent cache.
func agentCacheName(name string) string { return "cache-agent-" + name }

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

// podNeedOf is what the first container of pod requests.
func podNeedOf(pod map[string]any) kube.PodNeed {
	c := pod["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	requests := c["resources"].(map[string]any)["requests"].(map[string]any)
	storage, _ := requests["ephemeral-storage"].(string)
	cpu, _ := requests["cpu"].(string)
	mem, _ := requests["memory"].(string)
	var need kube.PodNeed
	need.Storage, _ = kube.ParseBytes(storage)
	need.CPU, _ = kube.ParseMilli(cpu)
	need.Memory, _ = kube.ParseBytes(mem)
	return need
}

// labelValue is name as a Kubernetes label value: each character but an
// ASCII letter, a digit, '.', '_' and '-' becomes '-', and the value is cut
// to 63 characters and trimmed to start and end with a letter or digit.
func labelValue(name string) string {
	v := strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, name)
	return strings.Trim(v[:min(len(v), 63)], "._-")
}

// smokeLabel is the runner label of a project's smoke job, the one job
// that reaches its staging (the template's ci.yml).
func smokeLabel(project string) string { return project + "-smoke" }

// serveSmoke serves each staging project's smokeLabel jobs (roadmap 162),
// and marks its jobs in listed, its waiting ones in waiting and a
// repository whose list failed in unread. Forgejo 15 lists a waiting job
// without its run, so a smoke runner starts without staging; once it took
// the job, admitSmoke reads the job's run.
func (s *CISpawner) serveSmoke(ctx context.Context, repos []CIRepo, slots *int, starts *runnerStarts, waiting, listed map[int64]bool, unread map[string]bool, promised *[]func()) {
	for _, r := range repos {
		if r.Staging == "" {
			continue
		}
		label := smokeLabel(r.Project)
		jobs, err := s.forgejo.RunJobs(ctx, r.Repo, r.Token, label)
		if err != nil {
			log.Printf("ci spawner: jobs of %s (%s): %v", r.Repo, label, err)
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
			case job.Status == "waiting":
				switch {
				case s.pullHeld(job.ID, label, r) || !s.unserved(ctx, job, label, repos):
				case *slots <= 0:
					log.Printf("ci spawner: job %d (%s) stays queued: %d runners live, the cap", job.ID, label, s.cfg.MaxConcurrent)
				case s.spawnPlaced(ctx, r, job.ID, ciJobKind{label: label, smoke: true, handle: job.Handle, job: job.Name}, starts, promised):
					*slots--
				}
			case job.TaskID != 0:
				s.admitSmoke(ctx, r, job, repos)
			}
		}
	}
}

// admitSmoke decides a smoke job its runner took: a run that is a push to
// main opens staging's egress to the runner, any other run tears it down.
// Only a runner bound to the attempt that runs is decided on.
func (s *CISpawner) admitSmoke(ctx context.Context, r CIRepo, job forge.CIJob, repos []CIRepo) {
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
	i := slices.IndexFunc(tasks, func(t forge.ActionTask) bool { return t.ID == job.TaskID })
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
	if !slices.ContainsFunc(runs, func(x forge.ActionRun) bool {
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
	job  forge.CIJob
}

// jobs lists label's jobs of every repository and hands them to the queue
// meter, which only sees a complete poll: a repository that fails to list
// would make its waiting jobs look vanished. It marks such a repository
// in unread.
func (s *CISpawner) jobs(ctx context.Context, repos []CIRepo, label string, unread map[string]bool) []repoJob {
	var out []repoJob
	var all []forge.CIJob
	complete := true
	for _, r := range repos {
		jobs, err := s.forgejo.RunJobs(ctx, r.Repo, r.Token, label)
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
	reg, err := s.forgejo.RegisterCIRunner(ctx, repo.Repo, repo.Token, name)
	if err != nil {
		return fmt.Errorf("register runner: %w", err)
	}
	ns := s.namespaceFor(jobID)
	if err := s.setupNamespace(ctx, ns, jobID, repo, reg, kind); err != nil {
		if derr := s.forgejo.DeleteCIRunner(ctx, repo.Repo, repo.Token, reg.ID); derr != nil {
			log.Printf("ci spawner: rollback delete runner %d: %v", reg.ID, derr)
		}
		return fmt.Errorf("setup namespace %s: %w", ns, err)
	}
	return nil
}

// CISetupStep is one step of the setup of a CI-style namespace: Do
// creates one object, Name names it in the error of a failed step.
type CISetupStep struct {
	Name string
	Do   func() error
}

func (s *CISpawner) setupNamespace(ctx context.Context, ns string, jobID int64, repo CIRepo, reg forge.CIRunnerRegistration, kind ciJobKind) error {
	labels := map[string]string{
		"factory.ai/task":                    jobLabel(jobID),
		"factory.ai/ci":                      "true", // the build cache admits reads from these namespaces
		"pod-security.kubernetes.io/enforce": "restricted",
		CIHandleLabel:                        kind.handle,
	}
	if repo.Project != "" {
		// factoryd's ingress admits a project run's runner to its alerts endpoint
		labels[CIProjectLabel] = repo.Project
	}
	if kind.smoke {
		labels[CIRoleLabel] = CIRoleSmoke
	}
	if err := CreateFactorydNamespace(ctx, s.kube, s.cfg.FactoryNamespace, ns, labels); err != nil {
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
	steps := []CISetupStep{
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
			return CopyPullSecret(ctx, s.kube, s.cfg.FactoryNamespace, s.cfg.PullSecret, ns)
		}},
	}
	if vm != nil {
		steps = append(steps, CISetupStep{"buildkit client secret", func() error {
			return s.kube.CreateSecret(ctx, ns, buildTLSSecret, "", buildTLSSecretData(vm.PKI))
		}})
	}
	if err := RunSetupSteps(ctx, steps); err != nil {
		return err
	}
	return s.kube.CreatePod(ctx, ns, ciPodName, s.runnerPodSpec(kind, repo, vm, s.vmTries[jobID] > 1))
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
			return !slices.ContainsFunc(names, func(ns kube.NamespaceInfo) bool { return ns.Name == name && !ns.Terminating })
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
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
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
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		log.Printf("ci spawner: %s: read the runner registration for its death: %v", ns, err)
	}
	runner := data["uuid"]
	if runner == "" {
		return
	}
	var pod kube.PodDiagnosis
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
	death := s.deaths.read(rctx, sessionfacts.DeathInput{Ns: ns, Pod: ciPodName, Uid: pod.UID, Node: pod.Node, Started: started, Ended: s.now()})
	death.Started = pod.StartedAt
	if err := s.deaths.cluster.PutPodDeath(ctx, kube.PodDeath{Kind: "ci", Runner: runner, Record: death}); err != nil {
		log.Printf("ci spawner: %s: store the death of runner %s: %s", ns, runner, s.deaths.scrub.String(err.Error()))
	}
}

// killedIn says whether the nodes' kernel logs hold a kill of pod in its
// life.
func (s *CISpawner) killedIn(ctx context.Context, ns string, pod kube.PodDiagnosis) bool {
	if s.deaths.kernel == nil || pod.UID == "" || pod.StartedAt.IsZero() {
		return false
	}
	kills, err := s.deaths.kernel.KernelLines(ctx, pod.StartedAt, s.now(), pod.UID)
	if err != nil {
		log.Printf("ci spawner: %s: read the kernel lines of the ended runner pod: %v", ns, err)
	}
	return slices.ContainsFunc(kills, func(k kube.KernelKill) bool { return k.PodUID == pod.UID })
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
	log.Printf("ci spawner: job %d (%s) stays queued: its runner pod could not pull its image (%s): the next try comes at %s", id, label, f.why, alerts.Stamp(next))
	return true
}

// pullFailed says the pod of namespace ns, which waits in wait, has failed
// its image pull for longer than ciPullWait since the spawner first saw it
// fail: it never starts, and holds its node's storage until its deadline.
// A pod that waits in anything else has no failed pull to count from.
func (s *CISpawner) pullFailed(ns string, wait kube.PodWait) bool {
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
			if err := s.forgejo.DeleteCIRunner(ctx, repos[i].Repo, repos[i].Token, id); err != nil {
				log.Printf("ci spawner: delete runner registration for %s: %v", ns, err)
			}
		}
	case errors.Is(err, kernel.ErrNotFound):
		// no registration secret was ever written; nothing to deregister
	default:
		log.Printf("ci spawner: read registration secret for %s: %v", ns, err)
		return
	}
	if jobID, err := strconv.ParseInt(strings.TrimPrefix(ns, s.cfg.NamespacePrefix), 10, 64); err == nil && s.builds != nil {
		if err := s.builds.Release(ctx, jobID); err != nil {
			log.Printf("ci spawner: release build vm of %s: %v", ns, err)
		}
	}
	if err := s.kube.DeleteNamespace(ctx, ns); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		log.Printf("ci spawner: delete namespace %s: %v", ns, err)
	}
	kube.DeleteReleasedCaches(ctx, s.kube)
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
	runners, err := s.forgejo.ListCIRunners(ctx, repo.Repo, repo.Token)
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
		if err := s.forgejo.DeleteCIRunner(ctx, repo.Repo, repo.Token, r.ID); err != nil {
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

// CI namespace resources: a namespace holds exactly one pod, which requests
// what its job's project sizes it to (policy.CIConfig) up to the limit, the
// hard stop. ciStorage is every runner pod's ephemeral-storage request: the
// most a runner pod used over the 30 days to 2026-12-03 (2,258 pods) is
// 5.71 GiB, and the build cache it now carries itself adds 0.92 GiB, this
// module's whole cold cache under CI's flags; its emptyDirs' sizeLimits
// stay the hard stop.
var (
	ciRequests = map[string]any{"cpu": policy.DefaultCIJob.CPU, "memory": policy.DefaultCIJob.Memory}
	ciLimits   = map[string]any{"cpu": policy.CIPodLimit.CPU, "memory": policy.CIPodLimit.Memory}
	ciQuota    = map[string]any{
		"pods":            "1",
		"requests.cpu":    policy.CIPodLimit.CPU,
		"requests.memory": policy.CIPodLimit.Memory,
		"limits.cpu":      policy.CIPodLimit.CPU,
		"limits.memory":   policy.CIPodLimit.Memory,
	}
)

const ciStorage = "7Gi"

// CreateFactorydNamespace creates ns with labels and binds factoryd's
// account to factoryd-task in it: factoryd reads nothing in the namespace
// without the binding, so no reconcile could tear down one that lacks it. A
// namespace whose binding fails is deleted again.
func CreateFactorydNamespace(ctx context.Context, k kube.Kube, factoryNamespace, ns string, labels map[string]string) error {
	if err := k.CreateNamespace(ctx, ns, labels); err != nil {
		return fmt.Errorf("create namespace: %w", err)
	}
	if err := kube.RetryForbidden(ctx, func() error {
		return k.Create(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+ns+"/rolebindings", map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
			"metadata": map[string]any{"name": "factoryd"},
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "factoryd-task"},
			"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": factoryNamespace}},
		})
	}); err != nil && !errors.Is(err, kube.ErrAlreadyExists) {
		if derr := k.DeleteNamespace(ctx, ns); derr != nil && !errors.Is(derr, kernel.ErrNotFound) {
			log.Printf("delete namespace %s without its role binding: %v", ns, derr)
		}
		return fmt.Errorf("setup role binding: %w", err)
	}
	return nil
}

// RunSetupSteps runs steps in order, each retried while the namespace's
// role is not yet bound; an object that exists already counts as made.
func RunSetupSteps(ctx context.Context, steps []CISetupStep) error {
	for _, step := range steps {
		if err := kube.RetryForbidden(ctx, step.Do); err != nil && !errors.Is(err, kube.ErrAlreadyExists) {
			return fmt.Errorf("setup %s: %w", step.Name, err)
		}
	}
	return nil
}

// CISecurityContext is every CI container's: non-root, no capability, a
// read-only root.
func CISecurityContext() map[string]any {
	return map[string]any{
		"runAsNonRoot":             true,
		"runAsUser":                1000,
		"runAsGroup":               1000,
		"allowPrivilegeEscalation": false,
		"capabilities":             map[string]any{"drop": []any{"ALL"}},
		"readOnlyRootFilesystem":   true,
	}
}

// ForgejoHTTPEgress admits the in-cluster Forgejo's HTTP port: an egress
// rule of a CI-style namespace's Cilium policy, as are FQDNEgress, hosts by
// name on 443, and DNSEgress, kube-dns for exactly the names in dns.
func ForgejoHTTPEgress() map[string]any {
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

// AthensEgress admits the factory's Go module proxy (infra
// k8s/platform/athens) on its HTTP port: every sandbox and the CI runner
// fetch Go modules from it, never from the public proxy, whose downloads
// storage.googleapis.com serves.
func AthensEgress() map[string]any {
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

// EdgeGatewayEgress admits the edge gateway, entity ingress, on 443: where
// in-cluster DNS sends the store's public host. The gateway's Envoy holds the
// pod's own policy on its upstream leg too, so a pod that reaches the store
// this way needs ForgejoHTTPEgress as well.
func EdgeGatewayEgress() map[string]any {
	return map[string]any{
		"toEntities": []any{"ingress"},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "443", "protocol": "TCP"}},
		}},
	}
}

// FQDNEgress admits each name of names, a matchName or a matchPattern
// entry, on 443.
func FQDNEgress(names []any) map[string]any {
	return map[string]any{
		"toFQDNs": names,
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "443", "protocol": "TCP"}},
		}},
	}
}

// DNSEgress admits kube-dns on port 53 for exactly the names in names.
func DNSEgress(names []any) map[string]any {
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

// MatchNames is names as the matchName entries of an FQDN or DNS rule.
func MatchNames(names ...string) []any {
	out := make([]any, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]any{"matchName": n})
	}
	return out
}

func (s *CISpawner) runnerPodSpec(kind ciJobKind, repo CIRepo, vm *BuildVM, lastTry bool) map[string]any {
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
	// A job's caches are its pod's own, never a claim: a pull request's job
	// and the job that gates it share a node, and a shared writable cache
	// lets one plant what the other reads and runs — PATH leads with
	// /cache/go/bin (fault 14). The smoke runner, which staging admits,
	// needs no cache at all.
	if !kind.smoke {
		for _, e := range kube.CacheEnv {
			env = append(env, e)
		}
		mounts = append(mounts, kube.CacheMounts...)
		volumes = append(volumes,
			map[string]any{"name": "cache", "emptyDir": map[string]any{"sizeLimit": "8Gi"}},
			map[string]any{"name": "modcache", "emptyDir": map[string]any{"sizeLimit": "8Gi"}})
	}
	securityContext := CISecurityContext()
	size := repo.CI.Job(kind.job)
	resources := map[string]any{"requests": map[string]any{"cpu": size.CPU, "memory": size.Memory, "ephemeral-storage": ciStorage}, "limits": ciLimits}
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
	if kind.job != "" {
		labels[CIJobLabel] = labelValue(kind.job)
	}
	if kind.smoke {
		labels[CIRoleLabel] = CIRoleSmoke
	}
	args := []any{
		"one-job",
		"--url", s.cfg.GitBaseURL,
		"--uuid", "$(RUNNER_UUID)",
		"--token-url", "file:/var/run/secrets/ci/token",
		"--label", kind.label + ":host",
		"--handle", kind.handle,
		"--wait",
	}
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
			"command":         []any{"/bin/sh", "-c", kube.CacheUmaskSh, "/usr/local/bin/forgejo-runner"},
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
	if s.cfg.PriorityClass != "" {
		spec["priorityClassName"] = s.cfg.PriorityClass
	}
	if kind.node != "" {
		spec["affinity"] = map[string]any{"nodeAffinity": map[string]any{
			"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{"nodeSelectorTerms": []any{map[string]any{
				"matchFields": []any{map[string]any{"key": "metadata.name", "operator": "In", "values": []any{kind.node}}}}}}}}
	}
	return map[string]any{
		"metadata": map[string]any{"labels": labels},
		"spec":     spec,
	}
}

const (
	buildReadyContainer = "buildkitd-ready"
	buildReadyScript    = `if timeout 180 sh -c 'until buildctl --tlsdir "$BUILDKIT_TLS_DIR" --tlsservername "$BUILDKIT_TLS_SERVERNAME" debug workers >/dev/null; do sleep 2; done'; then echo ` + kube.BuildReadyMessage + ` > /dev/termination-log; exit 0; fi; test -n "${BUILDKITD_LAST_TRY:-}"`
)

// buildCacheHost is the in-cluster registry pr.yml's image-build reads
// layer caches from (infra k8s/platform/build-cache).
const buildCacheHost = "build-cache.forgejo.svc.cluster.local"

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
	// CIRoleSmoke is the CIRoleLabel value of a smoke runner.
	CIRoleSmoke = "smoke"
	// CIHandleLabel names the job attempt a namespace's runner is bound
	// to.
	CIHandleLabel = "factory.ai/ci-handle"
	// CIJobLabel names a runner pod's job (labelValue of its name), which
	// the telemetry agent copies onto the pod's metrics.
	CIJobLabel = "factory.ai/job"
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
	hosts := append(slices.Clone(fqdns), u.Hostname(), worker.AthensHost)
	if vm != nil {
		hosts = append(hosts, buildCacheHost, s.cfg.RegistryHost)
	}
	if project {
		hosts = append(hosts, factorydHost, forgejoSSHHost)
	}
	dnsNames := MatchNames(hosts...)
	if staging != "" {
		dnsNames = append(dnsNames, map[string]any{"matchPattern": "*." + staging + ".svc.cluster.local"})
	}

	egress := []any{ForgejoHTTPEgress(), AthensEgress(), FQDNEgress(MatchNames(fqdns...)), DNSEgress(dnsNames)}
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
		egress = append(egress, buildVMEgressRule(vm.IPv4), EdgeGatewayEgress(), map[string]any{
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
