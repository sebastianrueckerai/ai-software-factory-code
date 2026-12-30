package chain

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/openbao"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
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
	// Repos are the repositories of the projects served: the code repository
	// and every registered project's.
	Repos func(ctx context.Context) ([]factoryd.CIRepo, error)
	Label string // "pr-untrusted"; the runner also declares ":host"
	// BuildLabel jobs get the same runner pod plus a throwaway build VM in
	// the Hetzner CI project (chain_buildvm.go), or on a base without
	// build machines the pod alone.
	BuildLabel string // "pr-untrusted-build"
	// OpenBao holds the Forgejo site admin's login, which makes and revokes the
	// tokens that read the repositories, the ones that register a runner, and
	// the store's token of each run that signs images; Signer makes its signing
	// token.
	OpenBao forge.SecretReader
	Signer  *openbao.Client
	// Infra is the infra repository, whose files main's check reads and whose
	// own check of main the spawner serves.
	Infra *forge.ConfigTree
	// InfraCI sizes the runner pods of the infra repository's jobs, from its
	// project file; nil or nil's answer is the default size.
	InfraCI func() *policy.CIConfig
	// ProjectsUser owns the organisation of every project ("" =
	// factory-projects).
	ProjectsUser string
	// Queue times every label's jobs; nil = a queue on the no-op meter.
	Queue        *factoryd.CIQueue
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
	Placer *factoryd.Placer
	// Freed wakes the cards that wait for room on the nodes, as a card's
	// end does (factoryd.PullRoom): a poll calls it once when it tore down
	// a runner whose pod held room. Nil wakes none.
	Freed func(ctx context.Context)
	// PriorityClass is the runner pods' priority class; "" for none.
	PriorityClass string
	// MainPriority is the one of the pods of main's jobs; "" for
	// PriorityClass.
	MainPriority string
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
	if c.ProjectsUser == "" {
		c.ProjectsUser = "factory-projects"
	}
	if c.RegistryHost == "" {
		c.RegistryHost = "git.aisoftwarefactory.world"
	}
	if c.Queue == nil {
		c.Queue = factoryd.NewCIQueue(telemetry.Noop(), nil)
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

// CIReposOf serves every project agents work on.
func CIReposOf(projects interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}) func(ctx context.Context) ([]factoryd.CIRepo, error) {
	return func(ctx context.Context) ([]factoryd.CIRepo, error) {
		ps, err := projects.Projects(ctx)
		if err != nil {
			return nil, err
		}
		var out []factoryd.CIRepo
		for _, p := range ps {
			if !p.Coder() {
				continue
			}
			r := factoryd.CIRepo{Repo: p.Repo(), AgentCache: factoryd.AgentCacheName(p.Name), CacheGiB: p.CacheGiB, CI: p.CI}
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
// cfg.BuildLabel, a label of mainJobs or a staging project's smokeLabel and, for each one not yet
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
	// that first found none and the shortfall last logged: a restart
	// starts the wait anew.
	roomless map[int64]roomWait
	// placed holds, by namespace, the room its runner pod was placed in:
	// a pod torn down before a read held it gives its room back, and the
	// scheduler's refusal of it is the placer's to know
	placed map[string]placedRunner
	// vmTries counts the build VMs each live build job got: a job whose
	// first VM never answered gets one more, its last try.
	vmTries map[int64]int
	// pullFails holds, for each waiting job, how many of its runner pods
	// were torn down because they could not pull their image, with the last
	// one's reason and time: from ciPullTries on the job gets a pod only
	// every ciPullRetry.
	pullFails map[int64]pullFail
	// unmade holds the waiting jobs whose runner pod factoryd fails to make
	unmade map[int64]failedSpawn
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
	// tokensDue is when the tokens are swept next (sweepTokens)
	tokensDue time.Time
	// readers are the tokens that read the repositories, by repository
	readers map[string]heldToken
	// blind holds the repositories whose jobs the polls cannot read, with
	// since when and the last reason
	blind map[string]failedSpawn
	// sweeps run in each reconcile pass, after the CI namespaces'
	sweeps []func(ctx context.Context)
	// raise takes what each poll saw of the runner pods' starts (RaiseStarts)
	raise func(ctx context.Context, holds []RunnerHold, started bool, now time.Time) error
	// deaths reads how a runner pod ended, within deathBound
	// (ciDeathBound); it never waits for a kill line
	deaths     factoryd.DeathReader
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
// on it for its bound, and Lines say what each one waits on. Action is what a
// human does about it, "" for the alert's own words. A cause that keeps no pod
// from starting names its Alert instead of Words.
type RunnerHold struct {
	Key, Words    string
	Alert, Action string
	At            time.Time
	Lines         []string
}

// runnerStarts is what one poll saw of the runner pods' starts: the
// causes they wait on, whether one runs, and whether a read failed.
type runnerStarts struct {
	holds   []RunnerHold
	running bool
	// queued: a job with no room waits behind a running session pod, or
	// behind a card that began to wait for room before it
	queued bool
	unread bool
	// roomless are the needs of the waiting jobs no room was found for,
	// by job id (CIQueue.SetRoomless)
	roomless map[int64]kube.PodNeed
}

// add counts line under the cause key, which held its pod or job from at.
func (st *runnerStarts) add(key, words string, at time.Time, line string) {
	i := slices.IndexFunc(st.holds, func(h RunnerHold) bool { return h.Key == key })
	if i < 0 {
		st.holds = append(st.holds, RunnerHold{Key: key, Words: words, At: at, Action: holdActions[key]})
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
// the scheduler and the provisioner retry it themselves. A pod the
// scheduler refuses room on the node it is pinned to (factoryd.RoomRefused)
// waits on nothing that comes: hold returns the refusal instead, and the
// pod's namespace is torn down.
func (s *CISpawner) hold(ctx context.Context, ns string, st *runnerStarts) (refused string) {
	d, err := s.kube.PodDiagnosis(ctx, ns, ciPodName)
	if err != nil {
		log.Printf("ci spawner: %s: read the Pending runner pod: %v", ns, err)
		st.unread = true
		return ""
	}
	if factoryd.RoomRefused(d, s.now()) {
		return factoryd.WaitsOn(d)
	}
	i := slices.IndexFunc(d.Conditions, func(c kube.PodCondition) bool { return c.Type == "PodScheduled" })
	if i < 0 || s.now().Sub(d.Conditions[i].Since) < ciStartWait {
		return ""
	}
	at := d.Conditions[i].Since.Add(ciStartWait)
	claims, err := s.kube.VolumeClaims(ctx, ns)
	if err != nil {
		log.Printf("ci spawner: %s: read the volume claims of the Pending runner pod: %v", ns, err)
		st.unread = true
		return ""
	}
	for _, c := range claims {
		if c.Phase != "Bound" {
			st.add("claim", "a volume claim is not bound", at, fmt.Sprintf("the volume claim %s in %s is %s: %s", c.Name, ns, c.Phase, cmp.Or(c.Event, "no event")))
			return ""
		}
	}
	key, words := "pending", "they stay Pending"
	if d.Conditions[i].Status == "False" {
		key, words = "unscheduled", "no node takes them"
	} else if j := slices.IndexFunc(d.Containers, func(c kube.ContainerState) bool { return c.State == "waiting" }); j >= 0 {
		key, words = "wait/"+d.Containers[j].Reason, "a container waits with "+d.Containers[j].Reason
	}
	line := "the runner pod in " + ns + " waits: " + cmp.Or(factoryd.WaitsOn(d), "Pending")
	if e, err := s.kube.NewestPodEvent(ctx, ns, ciPodName); err == nil && e != "" {
		line += "; its newest event: " + e
	}
	st.add(key, words, at, line)
	return ""
}

// placedRunner is the room a runner pod took: need on node, until release.
type placedRunner struct {
	node    string
	need    kube.PodNeed
	release func()
}

// roomWait is a waiting job no node has room for: since the poll that
// first found none, why the shortfall the log last named.
type roomWait struct {
	since time.Time
	why   string
	// main is a job of main that no pause holds; first is the first poll of
	// its wait, since the last one that saw it behind the factory's own work
	main  bool
	first time.Time
}

// noRoomKey is the cause of a job no node has room for, mainRoomKey that of
// main's check or images, or of a job they wait for (firstInLine), and
// mainQueueKey theirs once they waited mainQueueWait behind the factory's own
// work.
const (
	noRoomKey    = "no-room"
	mainRoomKey  = "main-room"
	mainQueueKey = "main-queue"
)

// holdActions are the actions of the causes that the alert's own words do not
// fit.
var holdActions = map[string]string{
	mainQueueKey:  "give the nodes more room, or let fewer sessions run at once (work_in_progress in a project's file). No pod failed: main's jobs wait for running sessions and runners to end. The alert clears once they have their pods.",
	unservedQueue: "cancel the run of each job in the value, and correct runs-on in its workflow file to a label that the factory serves. The alert clears after that, once a runner pod runs or no job waits.",
	"unread":      "read the error in the value and repair what it names. factoryd reads the jobs from Forgejo, with tokens that it makes with a login from OpenBao, so both must answer and OpenBao must be unsealed. The jobs of these repositories get no runner pods until then. The alert clears after factoryd reads them again, once a runner pod runs or no job waits.",
	"unmade":      "read the error in the value and repair what it names. These jobs have no runner pod yet, and factoryd tries again to make each one by itself. The alert clears once the jobs have their pods.",
}

// mainQueueWait is how long a job of main may wait behind running sessions and
// runners, a queue that moves by itself, before a human hears of it.
const mainQueueWait = time.Hour

// noRoom adds to st the cause of a waiting job that no node has had room
// for since ciStartWait, counted from the last poll that saw no runner pod
// run: it gets no pod, so no pod shows what it waits on. For a job of main
// (main) behind says whether it waits behind the factory's own work, which
// has a longer bound and a cause of its own, counted from its first poll.
// It reports whether why is news for the job, the log's line to write.
func (s *CISpawner) noRoom(ctx context.Context, job int64, label, why string, main, behind bool, st *runnerStarts) (news bool) {
	if s.roomless == nil {
		s.roomless = map[int64]roomWait{}
	}
	w, ok := s.roomless[job]
	if !ok {
		w.since, w.first = s.now(), s.now()
	}
	if main && behind {
		w.since = s.now()
	}
	news, w.why, w.main = w.why != why, why, main
	s.roomless[job] = w
	queued := main && s.now().Sub(w.first) >= mainQueueWait
	if alone := s.now().Sub(w.since) >= ciStartWait; alone || queued {
		line := fmt.Sprintf("job %d (%s) gets no runner pod: %s; it has waited %s", job, label, why, textutil.DurationText(s.now().Sub(s.cfg.Queue.Since(job))))
		if free := s.cfg.Placer.FreeLine(ctx); free != "" {
			line += "; by the placer's read the nodes have " + free
		}
		switch {
		case !main:
			st.add(noRoomKey, "no node has room for them", w.since.Add(ciStartWait), line)
		case alone:
			st.add(mainRoomKey, "main's check or images wait for room", w.since.Add(ciStartWait), line)
		default:
			st.add(mainQueueKey, "main's check or images have waited an hour behind running work", w.first.Add(mainQueueWait), line)
		}
	}
	return news
}

// ciReclaimWindow: a build job whose runner ran may still be listed waiting
// for a moment; within the window it gets no second VM.
const ciReclaimWindow = 3 * time.Minute

// unservedQueue is where the queue meter counts the jobs whose label nothing
// serves (raiseUnserved).
const unservedQueue = "unserved"

const (
	ciPodName    = factoryd.CIRunnerPod
	ciSecretName = "ci-runner-registration"
	// ciInfraSecret holds infraPaths for main's check, which reads them at
	// ciInfraDir: files is a gzipped tar in base64, commit where it is from.
	ciInfraSecret = "infra-files"
	ciInfraDir    = "/var/run/infra-files"
	// factorydDir is where a job that runs factoryd finds the program.
	factorydDir = "/var/run/factoryd"
)

// The names of mainJobs' jobs.
const (
	mainCheck    = "check"
	mainImages   = "images"
	projectImage = "project-image"
	configCheck  = "config-check"
)

// mainJob is a job of main that gets the pod of ciJobKind.main: job name of
// workflow, which asks for label, in a run that event started on main of the
// code repository, or with infra of the infra repository. Any other job that
// asks for label gets the pod of cfg.Label.
type mainJob struct {
	name, label, workflow, event string
	infra                        bool
}

var mainJobs = []mainJob{
	{name: mainCheck, label: "main-check", workflow: "ci.yml", event: "push"},
	{name: mainImages, label: "main-images", workflow: "ci.yml", event: "push"},
	{name: projectImage, label: "main-project-image", workflow: "project-image.yml", event: "workflow_dispatch"},
	{name: configCheck, label: "main-config-check", workflow: "config-check.yml", event: "push", infra: true},
}

// infraPaths are the files of the infra repository that main's check reads:
// the configuration; the two jobs whose files the risk rules must name; and
// the list of guarded namespaces that .forgejo/lint.sh repeats. A test that
// reads another one needs it here one release before.
var infraPaths = []string{"factory/", "k8s/platform/node-update/", "k8s/platform/part-guard/", "scripts/guarded-check"}

func NewCISpawner(cfg CIConfig, forgejo *forge.Forgejo, kube kube.Kube, builds *BuildVMs) (*CISpawner, error) {
	cfg.setDefaults()
	if cfg.FactoryNamespace == "" || cfg.Repos == nil || cfg.RunnerImage == "" || cfg.GitBaseURL == "" || cfg.Infra == nil || cfg.OpenBao == nil || cfg.Signer == nil {
		return nil, fmt.Errorf("ci spawner: FactoryNamespace, Repos, RunnerImage, GitBaseURL, Infra, OpenBao, Signer are required")
	}
	if cfg.Placer == nil {
		return nil, fmt.Errorf("ci spawner: the placer is required")
	}
	return &CISpawner{cfg: cfg, kube: kube, forgejo: forgejo, builds: builds, deaths: factoryd.DeathReader{Kube: kube, Cluster: cfg.Cluster, Kernel: cfg.Kernel, Margin: ciDeathMargin, Scrub: cfg.Scrub}, deathBound: ciDeathBound, now: time.Now, tornDown: map[int64]time.Time{}, placed: map[string]placedRunner{}, vmTries: map[int64]int{}, pullFails: map[int64]pullFail{}, unmade: map[int64]failedSpawn{}, readers: map[string]heldToken{}, blind: map[string]failedSpawn{}, pullSeen: map[string]time.Time{}, smokeDone: map[int64]string{}, smokeMissed: map[int64]string{}}, nil
}

// Run polls until ctx ends. A poll failure logs and waits for the next
// tick rather than retrying in a tight loop.
func (s *CISpawner) Run(ctx context.Context) {
	defer s.endTokens(ctx)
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
// a smoke runner, or one of mainJobs. Every runner takes only the job attempt named by
// handle; job is the job's name, which sizes its pod.
type ciJobKind struct {
	label string
	build bool
	smoke bool
	// main names the job of mainJobs that the pod is for (ofMain), "" for any
	// other job. The pod of mainCheck may write the Go build cache, reads
	// infra, the infra repository's files, and has a size of its own. The pod
	// of mainImages may write the image caches. It and the one of projectImage
	// hold the logins of giveLogins. projectImage and each job of the infra
	// repository, a pull request's too, run the program of factoryd, the image
	// that the live factoryd runs.
	main     string
	infra    map[string]string
	factoryd string
	handle   string
	job      string
	// first: the pod stands before every card in the line for room (firstInLine)
	first bool
	// node is the node the placer chose for the pod: the pod is pinned to
	// it, so the room and the scheduler agree
	node string
}

// signs reports whether the job signs the images it builds: it gets a build
// VM and the logins of giveLogins.
func (k ciJobKind) signs() bool { return k.main == mainImages || k.main == projectImage }

// jobKinds: without build machines a build-label job's runner gets no
// BUILDKIT_HOST, and pr.yml's image-build ends without a build.
func (s *CISpawner) jobKinds() []ciJobKind {
	kinds := []ciJobKind{{label: s.cfg.Label}, {label: s.cfg.BuildLabel, build: s.builds != nil}}
	for _, m := range mainJobs {
		kinds = append(kinds, ciJobKind{label: m.label, main: m.name})
	}
	return kinds
}

func (s *CISpawner) poll(ctx context.Context) {
	repos, err := s.cfg.Repos(ctx)
	if err != nil {
		log.Printf("ci spawner: repositories: %v", err)
		return
	}
	unread, waiting, listed := map[string]error{}, map[int64]bool{}, map[int64]bool{}
	infra := factoryd.CIRepo{Repo: s.cfg.Infra.Repo}
	if s.cfg.InfraCI != nil {
		infra.CI = s.cfg.InfraCI()
	}
	repos = s.withReaders(ctx, append(slices.Clone(repos), infra), unread)
	var starts runnerStarts
	slots := s.cfg.MaxConcurrent - s.reconcile(ctx, repos, &starts)
	defer func() { s.cfg.Queue.SetRoomless(starts.roomless) }()
	s.serveSmoke(ctx, repos, &slots, &starts, waiting, listed, unread)
	s.raiseUnserved(ctx, repos, &starts, unread)
	defer s.raiseStarts(ctx, &starts, waiting, unread)
	type queued struct {
		kind ciJobKind
		repoJob
	}
	var queue []queued
	for _, kind := range s.jobKinds() {
		for _, rj := range s.jobs(ctx, repos, kind.label, unread) {
			listed[rj.job.ID] = true
			if rj.job.Status == "waiting" {
				waiting[rj.job.ID] = true
				queue = append(queue, queued{kind, rj})
			}
		}
	}
	// main's images go first, since every roll waits for the one build machine
	// they may share. Then the job that has waited longest gets the room:
	// Forgejo lists the newest first and job ids grow with their creation.
	slices.SortFunc(queue, func(a, b queued) int {
		images := func(q queued) int { return map[bool]int{true: 0, false: 1}[q.kind.main == mainImages] }
		return cmp.Or(cmp.Compare(images(a), images(b)), cmp.Compare(a.job.ID, b.job.ID))
	})
	for _, q := range queue {
		kind, rj, job := q.kind, q.repoJob, q.job
		if s.pullHeld(job.ID, kind.label, rj.repo) || !s.unserved(ctx, job, kind.label, repos) {
			continue
		}
		if slots <= 0 {
			log.Printf("ci spawner: job %d (%s) stays queued: %d runners live, the cap", job.ID, kind.label, s.cfg.MaxConcurrent)
			if rj.repo.Project != "" {
				continue
			}
		}
		run, err := s.forgejo.ActionRunByID(ctx, rj.repo.Token, rj.repo.Repo.Owner, rj.repo.Repo.Name, job.RunID)
		switch {
		case err != nil && kind.main != "":
			s.failed(job.ID, kind.label, fmt.Errorf("its run %d cannot be read: %w", job.RunID, err))
			continue
		case err != nil:
			log.Printf("ci spawner: job %d: read its run %d: %v", job.ID, job.RunID, err)
		case s.stale(ctx, rj.repo, job, run):
			continue
		}
		kind.handle, kind.job, kind.first = job.Handle, job.Name, s.firstInLine(rj.repo, run)
		if kind.main != "" && !s.ofMain(rj.repo, job, run, kind.main) {
			kind.main = ""
		}
		if slots <= 0 {
			if kind.first {
				s.noRoom(ctx, job.ID, kind.label, fmt.Sprintf("%d runners live, the cap", s.cfg.MaxConcurrent), true, true, &starts)
			}
			continue
		}
		if kind.signs() {
			if s.builds == nil {
				s.failed(job.ID, kind.label, errors.New("it builds on a build machine, and this base has none (CI_BUILD_MACHINES)"))
				continue
			}
			kind.build = true
		}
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
				noSlot := fmt.Errorf("no build VM slot (%d live at most, or backing off a provider failure)", s.builds.cfg.Max)
				// each job that holds a slot meets its deadline within JobTimeout;
				// raiseStarts adds ciStartWait to the first failure
				if kind.signs() && s.now().Sub(s.cfg.Queue.Since(job.ID)) >= s.cfg.JobTimeout-ciStartWait {
					s.failed(job.ID, kind.label, noSlot)
				} else {
					log.Printf("ci spawner: job %d (%s) stays queued: %v", job.ID, kind.label, noSlot)
				}
				continue
			}
		}
		if s.spawnPlaced(ctx, rj.repo, job.ID, kind, &starts) {
			slots--
		}
	}
	if len(unread) == 0 {
		for _, m := range []map[int64]string{s.smokeDone, s.smokeMissed} {
			maps.DeleteFunc(m, func(id int64, _ string) bool { return !listed[id] })
		}
		s.sweepUnlisted(ctx, repos, listed)
	}
}

// raiseUnserved adds to starts each job that has waited ciStartWait for a label
// that the spawner does not serve in its repository: a typing error, or
// ubuntu-latest, which the examples of Forgejo and GitHub name. The pods are the
// only runners, and each declares one label.
func (s *CISpawner) raiseUnserved(ctx context.Context, repos []factoryd.CIRepo, starts *runnerStarts, unread map[string]error) {
	type lost struct {
		repo kernel.Repo
		job  forge.CIJob
	}
	var all []lost
	var jobs []forge.CIJob
	complete := true
	for _, r := range repos {
		listed, err := s.forgejo.RunJobs(ctx, r.Repo, r.Token, "")
		if err != nil {
			log.Printf("ci spawner: every job of %s: %v", r.Repo, err)
			s.unreadable(r.Repo, err, unread)
			complete = false
			continue
		}
		for _, j := range listed {
			if j.Status == "waiting" && (len(j.RunsOn) != 1 || !s.serves(r, j.RunsOn[0])) {
				all, jobs = append(all, lost{r.Repo, j}), append(jobs, j)
			}
		}
	}
	if complete {
		s.cfg.Queue.Observe(ctx, unservedQueue, jobs)
	}
	for _, l := range all {
		if since := s.cfg.Queue.Since(l.job.ID); s.now().Sub(since) >= ciStartWait {
			starts.add(unservedQueue, "nothing serves their label", since.Add(ciStartWait),
				fmt.Sprintf("job %d (%s) of %s waits for ever: its workflow says runs-on: %s, and the factory serves %s", l.job.ID, l.job.Name, l.repo, strings.Join(l.job.RunsOn, ", "), s.cfg.Label))
		}
	}
}

// serves reports whether a job of repo that asks for label gets a pod.
func (s *CISpawner) serves(repo factoryd.CIRepo, label string) bool {
	return repo.Staging != "" && label == smokeLabel(repo.Project) ||
		slices.ContainsFunc(s.jobKinds(), func(k ciJobKind) bool { return k.label == label })
}

// sweepUnlisted tears down each live CI namespace whose job no list of
// this poll holds, waiting or running: its bound runner would wait until
// its deadline for a job that was cancelled.
func (s *CISpawner) sweepUnlisted(ctx context.Context, repos []factoryd.CIRepo, listed map[int64]bool) {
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
func (s *CISpawner) unserved(ctx context.Context, job forge.CIJob, label string, repos []factoryd.CIRepo) bool {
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

// stale reports whether waiting job, of a pull request's run, checks a
// head that can no longer merge: its pull request is closed, or its head
// moved on from run's commit. Forgejo 17 cancels neither, so such a job
// gets no runner and its run is cancelled, which takes it out of the
// queue. A read that fails serves the job.
func (s *CISpawner) stale(ctx context.Context, repo factoryd.CIRepo, job forge.CIJob, run forge.ActionRun) bool {
	r := repo.Repo
	n := run.PullNumber()
	if n == 0 {
		return false
	}
	pr, err := s.forgejo.PullRequestStateAs(ctx, repo.Token, r.Owner, r.Name, n)
	if err != nil {
		log.Printf("ci spawner: job %d: read pull request #%d of %s: %v", job.ID, n, r, err)
		return false
	}
	var why string
	switch {
	case pr.State != "open":
		why = fmt.Sprintf("pull request #%d of %s is closed", n, r)
	case pr.HeadSHA != run.CommitSHA:
		why = fmt.Sprintf("pull request #%d of %s moved on from %s to %s", n, r, textutil.ShortSHA(run.CommitSHA), textutil.ShortSHA(pr.HeadSHA))
	default:
		return false
	}
	if err := s.asWriter(ctx, repo, func(token string) error { return s.forgejo.CancelActionRun(ctx, token, r.Owner, r.Name, run.ID) }); err != nil {
		log.Printf("ci spawner: job %d gets no runner: %s; cancelling its run %d failed: %v", job.ID, why, run.ID, err)
		return true
	}
	log.Printf("ci spawner: job %d gets no runner: %s; its run %d is cancelled", job.ID, why, run.ID)
	return true
}

// ofMain reports whether job in run is the job name of mainJobs, as Forgejo
// records the run. The code and the infra repository are no project's.
func (s *CISpawner) ofMain(repo factoryd.CIRepo, job forge.CIJob, run forge.ActionRun, name string) bool {
	return repo.Project == "" && run.PushedRef() == "refs/heads/main" && slices.ContainsFunc(mainJobs, func(m mainJob) bool {
		return m.name == name && job.Name == name && run.WorkflowID == m.workflow && run.TriggerEvent == m.event &&
			m.infra == (repo.Repo == s.cfg.Infra.Repo)
	})
}

// firstInLine reports whether run is a push to main of the code repository:
// every merge and every roll waits for each of its jobs.
func (s *CISpawner) firstInLine(repo factoryd.CIRepo, run forge.ActionRun) bool {
	return repo.Project == "" && repo.Repo != s.cfg.Infra.Repo && run.TriggerEvent == "push" && run.PushedRef() == "refs/heads/main"
}

// failedSpawn is a waiting job whose runner pod factoryd fails to make: since
// the first failure, why the last one's.
type failedSpawn struct {
	since      time.Time
	label, why string
}

// failed notes that factoryd could not make job's runner pod, for raiseStarts.
func (s *CISpawner) failed(job int64, label string, err error) {
	why := s.cfg.Scrub.String(err.Error())
	log.Printf("ci spawner: job %d (%s) stays queued: its runner pod cannot be made: %s", job, label, why)
	f, ok := s.unmade[job]
	if !ok {
		f.since = s.now()
	}
	f.label, f.why = label, why
	s.unmade[job] = f
}

// spawnPlaced takes the room the runner pod of job needs and spawns it,
// pinned to the node the room chose, and reports whether it did; the
// promise stands until the placer's read holds the pod, and a spawn that
// failed or the namespace's teardown releases it. A job no node has room for stays queued in Forgejo,
// and the log names the shortfall. One that the pause of a part's move holds
// back stands in no line for a node, so the canary's pods pass it. The jobs
// of main's run stand before every card in that line (firstInLine).
func (s *CISpawner) spawnPlaced(ctx context.Context, repo factoryd.CIRepo, jobID int64, kind ciJobKind, starts *runnerStarts) bool {
	need := factoryd.PodNeedOf(s.runnerPodSpec(kind, repo, nil, false))
	since := s.cfg.Queue.Since(jobID)
	if kind.first {
		since = s.cfg.Queue.First(jobID)
	}
	node, release, why, queued, err := s.cfg.Placer.TakeJob(ctx, repo.Repo.String(), s.namespaceFor(jobID)+"/"+ciPodName, need, since)
	switch {
	case err != nil:
		s.failed(jobID, kind.label, fmt.Errorf("the nodes cannot be read: %w", err))
		return false
	case release == nil:
		delete(s.unmade, jobID)
		starts.queued = starts.queued || queued != factoryd.Unqueued
		if queued == factoryd.Paused {
			s.cfg.Queue.Held(jobID)
		} else {
			if starts.roomless == nil {
				starts.roomless = map[int64]kube.PodNeed{}
			}
			starts.roomless[jobID] = need
		}
		main := kind.first && queued != factoryd.Paused
		behind := queued == factoryd.Queued || main && starts.running && !s.cfg.Placer.Never(ctx, need)
		if s.noRoom(ctx, jobID, kind.label, why, main, behind, starts) {
			log.Printf("ci spawner: job %d (%s, %s) stays queued: %s", jobID, kind.label, kind.job, why)
		}
		return false
	}
	kind.node = node
	if err := s.spawn(ctx, repo, jobID, kind); err != nil {
		release()
		s.failed(jobID, kind.label, err)
		return false
	}
	delete(s.roomless, jobID)
	delete(s.unmade, jobID)
	s.placed[s.namespaceFor(jobID)] = placedRunner{node, need, release}
	return true
}

// raiseStarts ends a poll: a job Forgejo no longer lists as waiting is
// forgotten, unless its repository's list, or with no repository known any
// list, was not read; each job whose pulls the spawner gave up on, and each
// whose pod factoryd fails to make for ciStartWait, is a cause; and a poll that read every pod and every list hands
// starts to raise, started when a runner pod runs or no job waits.
func (s *CISpawner) raiseStarts(ctx context.Context, starts *runnerStarts, waiting map[int64]bool, unread map[string]error) {
	maps.DeleteFunc(s.pullFails, func(id int64, f pullFail) bool {
		return !waiting[id] && unread[f.repo] == nil && (f.repo != "" || len(unread) == 0)
	})
	if len(unread) == 0 {
		maps.DeleteFunc(s.roomless, func(id int64, _ roomWait) bool { return !waiting[id] })
		maps.DeleteFunc(s.unmade, func(id int64, _ failedSpawn) bool { return !waiting[id] })
	}
	for _, id := range slices.Sorted(maps.Keys(s.unmade)) {
		if f := s.unmade[id]; s.now().Sub(f.since) >= ciStartWait {
			starts.add("unmade", "factoryd cannot make them", f.since.Add(ciStartWait), fmt.Sprintf("job %d (%s) gets no runner pod: %s", id, f.label, f.why))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.pullFails)) {
		if f := s.pullFails[id]; f.tries >= ciPullTries {
			starts.add("pull", "their image cannot be pulled", f.at,
				fmt.Sprintf("job %d: %d runner pods could not pull their image, the last with %s", id, f.tries, f.why))
		}
	}
	maps.DeleteFunc(s.blind, func(repo string, _ failedSpawn) bool { return unread[repo] == nil })
	var lost runnerStarts
	for _, repo := range slices.Sorted(maps.Keys(unread)) {
		f, ok := s.blind[repo]
		if !ok {
			f.since = s.now()
		}
		f.why = s.cfg.Scrub.String(unread[repo].Error())
		s.blind[repo] = f
		if s.now().Sub(f.since) >= ciStartWait {
			lost.add("unread", "factoryd cannot read which jobs wait", f.since.Add(ciStartWait), fmt.Sprintf("the jobs of %s: %s", repo, f.why))
		}
	}
	if s.raise == nil {
		return
	}
	if starts.unread || len(unread) > 0 {
		// what this poll did not read may hold or end the other causes
		for _, h := range starts.holds {
			if h.Key == foreignKey {
				lost.holds = append(lost.holds, h)
			}
		}
		if len(lost.holds) > 0 {
			if err := s.raise(ctx, lost.holds, false, s.now()); err != nil {
				log.Printf("ci spawner: the alerts of a poll that read not everything: %v", err)
			}
		}
		return
	}
	if starts.running || starts.queued {
		// behind the factory's own work pod, a runner or a session, a job waits in a queue, on no cause
		for id, w := range s.roomless {
			if !w.main {
				w.since, w.first = s.now(), s.now()
				s.roomless[id] = w
			}
		}
		starts.holds = slices.DeleteFunc(starts.holds, func(h RunnerHold) bool { return h.Key == noRoomKey })
	}
	started := starts.running || !slices.Contains(slices.Collect(maps.Values(waiting)), true)
	if err := s.raise(ctx, starts.holds, started, s.now()); err != nil {
		log.Printf("ci spawner: the alerts of the runner pods' starts: %v", err)
	}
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
func (s *CISpawner) serveSmoke(ctx context.Context, repos []factoryd.CIRepo, slots *int, starts *runnerStarts, waiting, listed map[int64]bool, unread map[string]error) {
	for _, r := range repos {
		if r.Staging == "" {
			continue
		}
		label := smokeLabel(r.Project)
		jobs, err := s.forgejo.RunJobs(ctx, r.Repo, r.Token, label)
		if err != nil {
			log.Printf("ci spawner: jobs of %s (%s): %v", r.Repo, label, err)
			s.unreadable(r.Repo, err, unread)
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
				case s.spawnPlaced(ctx, r, job.ID, ciJobKind{label: label, smoke: true, handle: job.Handle, job: job.Name}, starts):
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
func (s *CISpawner) admitSmoke(ctx context.Context, r factoryd.CIRepo, job forge.CIJob, repos []factoryd.CIRepo) {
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
	if err := s.kube.ApplyCiliumNetworkPolicy(ctx, ns, "ci-egress", s.ciEgressSpec(nil, r, ciJobKind{job: job.Name}, r.Staging)); err != nil {
		log.Printf("ci spawner: job %d: open %s to %s: %v", job.ID, ns, r.Staging, err)
		return
	}
	s.smokeDone[job.ID] = job.Handle
}

type repoJob struct {
	repo factoryd.CIRepo
	job  forge.CIJob
}

// jobs lists label's jobs of every repository and hands them to the queue
// meter, which only sees a complete poll: a repository that fails to list
// would make its waiting jobs look vanished. It marks such a repository
// in unread.
func (s *CISpawner) jobs(ctx context.Context, repos []factoryd.CIRepo, label string, unread map[string]error) []repoJob {
	var out []repoJob
	var all []forge.CIJob
	complete := true
	for _, r := range repos {
		jobs, err := s.forgejo.RunJobs(ctx, r.Repo, r.Token, label)
		if err != nil {
			log.Printf("ci spawner: jobs of %s (%s): %v", r.Repo, label, err)
			complete = false
			s.unreadable(r.Repo, err, unread)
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

func (s *CISpawner) spawn(ctx context.Context, repo factoryd.CIRepo, jobID int64, kind ciJobKind) error {
	if kind.main == mainCheck {
		var err error
		if kind.infra, err = s.infraFiles(ctx); err != nil {
			return fmt.Errorf("the infra repository's files: %w", err)
		}
	}
	if kind.main == projectImage || repo.Repo == s.cfg.Infra.Repo {
		d, err := s.kube.Deployment(ctx, s.cfg.FactoryNamespace, "factoryd")
		if err != nil {
			return fmt.Errorf("factoryd's image: %w", err)
		}
		if len(d.Spec.Template.Spec.Containers) == 0 {
			return errors.New("factoryd's image: its Deployment has no container")
		}
		kind.factoryd = d.Spec.Template.Spec.Containers[0].Image
	}
	name := fmt.Sprintf("ci-job-%d", jobID)
	var reg forge.CIRunnerRegistration
	if err := s.asWriter(ctx, repo, func(token string) (err error) {
		reg, err = s.forgejo.RegisterCIRunner(ctx, repo.Repo, token, name)
		return err
	}); err != nil {
		return fmt.Errorf("register runner: %w", err)
	}
	ns := s.namespaceFor(jobID)
	if err := s.setupNamespace(ctx, ns, jobID, repo, reg, kind); err != nil {
		if derr := s.deleteRunner(ctx, repo, reg.ID); derr != nil {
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

func (s *CISpawner) setupNamespace(ctx context.Context, ns string, jobID int64, repo factoryd.CIRepo, reg forge.CIRunnerRegistration, kind ciJobKind) error {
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
	if kind.build {
		labels[CIBuildMachineLabel] = "true"
	}
	if kind.main != "" {
		labels[CIMainLabel] = "true"
	}
	if err := CreateFactorydNamespace(ctx, s.kube, s.cfg.FactoryNamespace, ns, labels); err != nil {
		return err
	}
	if kind.signs() {
		// before the VM, so an OpenBao or a Forgejo that is down costs none
		if err := s.giveLogins(ctx, ns, jobID, kind.main); err != nil {
			return fmt.Errorf("the logins of the job %s: %w", kind.main, err)
		}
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
				"spec":     map[string]any{"hard": ciQuota(kind)},
			})
		}},
		{"limit range", func() error {
			return s.kube.Create(ctx, core+"/limitranges", map[string]any{
				"apiVersion": "v1", "kind": "LimitRange",
				"metadata": map[string]any{"name": "ci"},
				"spec": map[string]any{"limits": []any{map[string]any{
					"type":           "Container",
					"default":        ciLimits(kind),
					"defaultRequest": ciRequests,
					"max":            ciLimits(kind),
				}}},
			})
		}},
		{"service account", func() error {
			return s.kube.CreateServiceAccount(ctx, ns, "ci-runner")
		}},
		{"egress policy", func() error {
			return s.kube.CreateCiliumNetworkPolicy(ctx, ns, "ci-egress", s.ciEgressSpec(vm, repo, kind, ""))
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
			return factoryd.CopyPullSecret(ctx, s.kube, s.cfg.FactoryNamespace, s.cfg.PullSecret, ns)
		}},
	}
	if vm != nil {
		steps = append(steps, CISetupStep{"buildkit client secret", func() error {
			return s.kube.CreateSecret(ctx, ns, buildTLSSecret, "", buildTLSSecretData(vm.PKI))
		}})
	}
	if kind.main == mainCheck {
		steps = append(steps, CISetupStep{"infra files", func() error {
			return s.kube.CreateSecret(ctx, ns, ciInfraSecret, "", kind.infra)
		}})
	}
	if err := RunSetupSteps(ctx, steps); err != nil {
		return err
	}
	return s.kube.CreatePod(ctx, ns, ciPodName, s.runnerPodSpec(kind, repo, vm, s.vmTries[jobID] > 1))
}

// infraFiles is ciInfraSecret's data: infraPaths at the head of the infra
// repository's main.
func (s *CISpawner) infraFiles(ctx context.Context) (map[string]string, error) {
	infra := s.cfg.Infra
	head, err := infra.Head(ctx)
	if err != nil {
		return nil, err
	}
	files, err := infra.Forgejo.As("", infra.Token).TreeFiles(ctx, infra.Repo, head)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(files, func(name string, _ []byte) bool {
		return !slices.ContainsFunc(infraPaths, func(p string) bool { return strings.HasPrefix(name, p) })
	})
	tree, err := Tarball(files)
	return map[string]string{"files": tree, "commit": head}, err
}

// Tarball is files at their paths in a gzipped tar, base64 for a Secret.
func Tarball(files map[string][]byte) (string, error) {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			return "", err
		}
		if _, err := tw.Write(files[name]); err != nil {
			return "", err
		}
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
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
func (s *CISpawner) reconcile(ctx context.Context, repos []factoryd.CIRepo, st *runnerStarts) (live int) {
	freed := false
	defer func() {
		if freed && s.cfg.Freed != nil {
			s.cfg.Freed(ctx)
		}
	}()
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
		if err == nil && phase == "Running" && s.machineGone(ctx, ns) {
			if s.endWithoutMachine(ctx, ns, repos) {
				freed = true
			} else {
				live++
			}
			continue
		}
		pull := err == nil && s.pullFailed(ns.Name, wait)
		refused := ""
		if err == nil && phase == "Pending" && !pull {
			refused = s.hold(ctx, ns.Name, st)
		}
		if err == nil && phase != "Succeeded" && phase != "Failed" && !pull && refused == "" {
			st.running = st.running || phase == "Running"
			live++
			continue
		}
		if !pull && refused == "" {
			s.recordDeath(ctx, ns.Name, phase, err != nil)
		}
		freed = freed || err == nil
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
				} else if refused != "" {
					// no runner ran and its VM served nothing: the job takes
					// room again at once, its next pod no further try, and
					// the placer knows the node short of the pod's room
					if p, ok := s.placed[ns.Name]; ok {
						s.cfg.Placer.Refused(p.node, p.need, refused)
					}
					delete(s.vmTries, id)
					log.Printf("ci spawner: %s: the scheduler refuses the runner pod of job %d room on its node (%s): torn down, and the job takes room again", ns.Name, id, refused)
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
	s.sweepOrphanRunners(ctx, repos, st)
	s.sweepTokens(ctx)
	for _, sweep := range s.sweeps {
		sweep(ctx)
	}
	return live
}

// machineGone says the build machine of the job of ns, a namespace of a
// job that gets one, is gone (BuildVMs.Gone). A failed read answers no: the
// next poll asks again.
func (s *CISpawner) machineGone(ctx context.Context, ns kube.NamespaceInfo) bool {
	id, err := strconv.ParseInt(strings.TrimPrefix(ns.Name, s.cfg.NamespacePrefix), 10, 64)
	if s.builds == nil || err != nil || ns.Labels[CIBuildMachineLabel] != "true" {
		return false
	}
	gone, err := s.builds.Gone(ctx, id)
	if err != nil {
		log.Printf("ci spawner: %s: read its build machine: %v", ns.Name, err)
	}
	return gone
}

// endWithoutMachine ends the job of ns, whose build machine is gone while
// its runner pod runs, and tears ns down. A job its runner took has its
// runner pod's death stored with the platform's cause first, then its run
// cancelled: the job ends at once instead of waiting on a buildkitd that
// never answers, and the chain or the checks gate runs it again by that
// record. A job still waiting loses only its runner, and the next poll
// serves it on a new machine. It answers false, leaving ns for the next
// poll, while the job cannot be read, its death not stored or its run not
// cancelled.
func (s *CISpawner) endWithoutMachine(ctx context.Context, ns kube.NamespaceInfo, repos []factoryd.CIRepo) bool {
	id, _ := strconv.ParseInt(strings.TrimPrefix(ns.Name, s.cfg.NamespacePrefix), 10, 64)
	data, err := s.kube.GetSecretData(ctx, ns.Name, ciSecretName)
	if err != nil {
		log.Printf("ci spawner: %s: its build machine is gone; read its runner: %v", ns.Name, err)
		return false
	}
	taken := false
	if i := slices.IndexFunc(repos, func(r factoryd.CIRepo) bool { return r.Repo.String() == data["repo"] }); i >= 0 {
		repo := repos[i]
		var jobs []forge.CIJob
		for _, kind := range s.jobKinds() {
			if (kind.build || kind.signs()) && (kind.main != "") == (ns.Labels[CIMainLabel] == "true") {
				of, err := s.forgejo.RunJobs(ctx, repo.Repo, repo.Token, kind.label)
				if err != nil {
					log.Printf("ci spawner: %s: its build machine is gone; read job %d: %v", ns.Name, id, err)
					return false
				}
				jobs = append(jobs, of...)
			}
		}
		k := slices.IndexFunc(jobs, func(j forge.CIJob) bool { return j.ID == id })
		if taken = k >= 0 && jobs[k].Status == "running" && jobs[k].Handle == ns.Labels[CIHandleLabel]; taken {
			job := jobs[k]
			if s.deaths.Cluster != nil {
				death := kube.PodDeath{Kind: "ci", Runner: data["uuid"], Record: kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleMachineGone, At: s.now()}}
				if err := s.deaths.Cluster.PutPodDeath(ctx, death); err != nil {
					log.Printf("ci spawner: %s: its build machine is gone; store the death of runner %s: %s", ns.Name, data["uuid"], s.deaths.Scrub.String(err.Error()))
					return false
				}
			}
			if err := s.asWriter(ctx, repo, func(token string) error {
				return s.forgejo.CancelActionRun(ctx, token, repo.Repo.Owner, repo.Repo.Name, job.RunID)
			}); err != nil {
				log.Printf("ci spawner: %s: its build machine is gone; cancel run %d: %v", ns.Name, job.RunID, err)
				return false
			}
			log.Printf("ci spawner: %s: the build machine of job %d is gone while its runner runs: its death is stored and its run %d cancelled, for the chain or the checks gate to run again", ns.Name, id, job.RunID)
		}
	}
	if !taken {
		log.Printf("ci spawner: %s: the build machine of job %d is gone before its runner took the job: torn down, and the job gets a new machine", ns.Name, id)
	}
	s.teardown(ctx, ns.Name, repos)
	return true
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
// log names: a pod that ended Succeeded has one only when it was being
// deleted or the nodes' kernel logs hold a kill of it, a gone one only
// when its events show it existed.
func (s *CISpawner) recordDeath(ctx context.Context, ns, phase string, gone bool) {
	if s.deaths.Cluster == nil {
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
	// a pod deleted from under its runner may end Succeeded: the runner
	// cancels the job on its SIGTERM and exits clean
	if phase == "Succeeded" && !pod.Deleting && !s.killedIn(rctx, ns, pod) {
		return
	}
	// a pod gone unread has no known start: its life is read as its end
	started := pod.StartedAt
	if started.IsZero() {
		started = s.now()
	}
	death := s.deaths.Read(rctx, sessionfacts.DeathInput{Ns: ns, Pod: ciPodName, Uid: pod.UID, Node: pod.Node, Started: started, Ended: s.now()})
	death.Started = pod.StartedAt
	if err := s.deaths.Cluster.PutPodDeath(ctx, kube.PodDeath{Kind: "ci", Runner: runner, Record: death}); err != nil {
		log.Printf("ci spawner: %s: store the death of runner %s: %s", ns, runner, s.deaths.Scrub.String(err.Error()))
	}
}

// killedIn says whether the nodes' kernel logs hold a kill of pod in its
// life.
func (s *CISpawner) killedIn(ctx context.Context, ns string, pod kube.PodDiagnosis) bool {
	if s.deaths.Kernel == nil || pod.UID == "" || pod.StartedAt.IsZero() {
		return false
	}
	kills, err := s.deaths.Kernel.KernelLines(ctx, pod.StartedAt, s.now(), pod.UID)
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
func (s *CISpawner) pullHeld(id int64, label string, repo factoryd.CIRepo) bool {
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
func (s *CISpawner) teardown(ctx context.Context, ns string, repos []factoryd.CIRepo) {
	data, err := s.kube.GetSecretData(ctx, ns, ciSecretName)
	switch {
	case err == nil:
		// a namespace from before projects names no repository: the code's
		i := slices.IndexFunc(repos, func(r factoryd.CIRepo) bool {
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
			if err := s.deleteRunner(ctx, repos[i], id); err != nil {
				log.Printf("ci spawner: delete runner registration for %s: %v", ns, err)
			}
		}
	case errors.Is(err, kernel.ErrNotFound):
		// no registration secret was ever written; nothing to deregister
	default:
		log.Printf("ci spawner: read registration secret for %s: %v", ns, err)
		return
	}
	s.endLogins(ctx, ns)
	if jobID, err := strconv.ParseInt(strings.TrimPrefix(ns, s.cfg.NamespacePrefix), 10, 64); err == nil && s.builds != nil {
		if err := s.builds.Release(ctx, jobID); err != nil {
			log.Printf("ci spawner: release build vm of %s: %v", ns, err)
		}
	}
	if p, ok := s.placed[ns]; ok {
		p.release()
		delete(s.placed, ns)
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
// A runner that spawn did not register is a cause of its own (foreign).
func (s *CISpawner) sweepOrphanRunners(ctx context.Context, repos []factoryd.CIRepo, st *runnerStarts) {
	for _, repo := range repos {
		s.sweepRepo(ctx, repo, st)
	}
}

// foreignKey is the cause of a runner that factoryd did not register.
const foreignKey = "foreign"

// foreign adds to st the runner r, which may take jobs of repo and is not
// spawn's: every runner of the factory serves one job and belongs to the job's
// repository. Such a runner names its labels itself, so it can take a job of
// main and report it green.
func (s *CISpawner) foreign(repo kernel.Repo, r forge.CIRunnerRef, st *runnerStarts) {
	of := "the repository " + repo.String()
	switch {
	case r.RepoID != 0:
	case r.OwnerID != 0:
		of = "the organisation " + repo.Owner
	default:
		of = "the whole Forgejo"
	}
	line := fmt.Sprintf("runner %d (%s) of %s", r.ID, r.Name, of)
	i := slices.IndexFunc(st.holds, func(h RunnerHold) bool { return h.Key == foreignKey })
	if i < 0 {
		st.holds = append(st.holds, RunnerHold{Key: foreignKey, At: s.now(), Lines: []string{line},
			Alert:  "A runner that factoryd did not register can take CI jobs",
			Action: "delete it in Forgejo's settings of Actions, find who registered it, and run scripts/seed-secrets.sh of the infra repository, which ends every registration token."})
	} else if !slices.Contains(st.holds[i].Lines, line) {
		st.holds[i].Lines = append(st.holds[i].Lines, line)
	}
}

func (s *CISpawner) sweepRepo(ctx context.Context, repo factoryd.CIRepo, st *runnerStarts) {
	runners, err := s.forgejo.ListCIRunners(ctx, repo.Repo, repo.Token)
	if err != nil {
		log.Printf("ci spawner: sweep orphan runners of %s: list: %v", repo.Repo, err)
		return
	}
	for _, r := range runners {
		jobID, ok := jobIDFromRunnerName(r.Name)
		if !ok || r.RepoID == 0 {
			s.foreign(repo.Repo, r, st)
			continue
		}
		names, err := s.kube.NamespacesByLabel(ctx, "factory.ai/task", jobLabel(jobID))
		if err != nil {
			log.Printf("ci spawner: sweep orphan runner %d: %v", r.ID, err)
			continue
		}
		if len(names) > 0 {
			// a namespace that goes, or whose setup failed, holds no registration
			reg, err := s.kube.GetSecretData(ctx, names[0], ciSecretName)
			if err == nil && reg["runner_id"] != strconv.FormatInt(r.ID, 10) {
				s.foreign(repo.Repo, r, st)
			}
			continue
		}
		if err := s.asWriter(ctx, repo, func(token string) error { return s.forgejo.DeleteCIRunner(ctx, repo.Repo, token, r.ID) }); err != nil {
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
// hard stop; main's check has a size and a limit of its own. ciStorage is every runner pod's ephemeral-storage request: the
// most a runner pod used over the 30 days to 2026-12-03 (2,258 pods) is
// 5.71 GiB, and the build cache it now carries itself adds 0.92 GiB, this
// module's whole cold cache under CI's flags; its emptyDirs' sizeLimits
// stay the hard stop.
var (
	ciRequests = map[string]any{"cpu": policy.DefaultCIJob.CPU, "memory": policy.DefaultCIJob.Memory}
	// Main's check, measured in gVisor on 2026-12-29 with the race detector
	// and four packages at once: 4.4 GiB that the kernel cannot reclaim. The
	// rest up to the limit is file pages.
	mainCheckSize  = policy.CIJob{Memory: "5Gi", CPU: "2"}
	mainCheckLimit = policy.CIJob{Memory: "7Gi", CPU: "4"}
)

func ciLimits(kind ciJobKind) map[string]any {
	l := policy.CIPodLimit
	if kind.main == mainCheck {
		l = mainCheckLimit
	}
	return map[string]any{"cpu": l.CPU, "memory": l.Memory}
}

func ciQuota(kind ciJobKind) map[string]any {
	l := ciLimits(kind)
	return map[string]any{
		"pods":            "1",
		"requests.cpu":    l["cpu"],
		"requests.memory": l["memory"],
		"limits.cpu":      l["cpu"],
		"limits.memory":   l["memory"],
	}
}

const (
	ciStorage = "7Gi"
	// mainCheckStorage: two build caches with their packs, the module cache
	// and the race run's /tmp
	mainCheckStorage = "10Gi"
)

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

func (s *CISpawner) runnerPodSpec(kind ciJobKind, repo factoryd.CIRepo, vm *BuildVM, lastTry bool) map[string]any {
	pullSecrets := []any{}
	if s.cfg.PullSecret != "" {
		pullSecrets = append(pullSecrets, map[string]any{"name": s.cfg.PullSecret})
	}
	size, storage := repo.CI.Job(kind.job), ciStorage
	if kind.main == mainCheck {
		size, storage = mainCheckSize, mainCheckStorage
	}
	// the project file's validation holds the quantity
	milli, _ := kube.ParseMilli(size.CPU)
	env := []any{
		map[string]any{"name": "HOME", "value": "/home/runner"},
		// go test takes -p from GOMAXPROCS: a package compiles, vets and runs per requested CPU, two at the least
		map[string]any{"name": "GOMAXPROCS", "value": strconv.FormatInt(max(milli/1000, 2), 10)},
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
	switch kind.main {
	case mainCheck:
		mounts = append(mounts, map[string]any{"name": ciInfraSecret, "mountPath": ciInfraDir, "readOnly": true})
		volumes = append(volumes, map[string]any{"name": ciInfraSecret, "secret": map[string]any{"secretName": ciInfraSecret}})
	case mainImages, projectImage:
		env = append(env, map[string]any{"name": "DOCKER_CONFIG", "value": loginsDir}, map[string]any{"name": "VAULT_ADDR", "value": s.cfg.Signer.BaseURL})
		mounts = append(mounts, map[string]any{"name": loginsSecret, "mountPath": loginsDir, "readOnly": true})
		volumes = append(volumes, map[string]any{"name": loginsSecret, "secret": map[string]any{"secretName": loginsSecret}})
	}
	securityContext := CISecurityContext()
	resources := map[string]any{"requests": map[string]any{"cpu": size.CPU, "memory": size.Memory, "ephemeral-storage": storage}, "limits": ciLimits(kind)}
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
	if kind.factoryd != "" {
		mount := map[string]any{"name": "factoryd", "mountPath": factorydDir}
		volumes = append(volumes, map[string]any{"name": "factoryd", "emptyDir": map[string]any{"sizeLimit": "512Mi"}})
		// after buildkitd-ready, whose end kube.PodInitFinished reads as the first
		initContainers = append(initContainers, map[string]any{
			"name":            "factoryd",
			"image":           kind.factoryd,
			"command":         []any{"cp", "/usr/local/bin/factoryd", factorydDir + "/"},
			"volumeMounts":    []any{mount},
			"resources":       resources,
			"securityContext": securityContext,
		})
		mounts = append(mounts, map[string]any{"name": "factoryd", "mountPath": factorydDir, "readOnly": true})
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
	priority := s.cfg.PriorityClass
	if kind.main != "" {
		priority = cmp.Or(s.cfg.MainPriority, priority)
	}
	if priority != "" {
		spec["priorityClassName"] = priority
	}
	if kind.node != "" {
		spec["affinity"] = kube.PinnedTo(kind.node)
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
// layer caches from and its check the Go build cache (infra
// k8s/platform/build-cache).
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
	// CIBuildMachineLabel marks the namespace of a job that gets a build
	// machine.
	CIBuildMachineLabel = "factory.ai/build-machine"
	// CIMainLabel marks the namespace of one of mainJobs: with the pod's
	// CIJobLabel, the build cache's policy admits the writes of the jobs check
	// and images, and OpenBao's the signatures of images and project-image.
	CIMainLabel = "factory.ai/ci-main"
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
// The code repository's job check, which no project runs, and every build
// job read the build cache, whose own policy refuses writes but those of
// main's check (CIMainLabel) to the Go build cache. A build job
// additionally reaches its own VM's buildkitd and, since BuildKit fetches
// registry tokens through the client session, the token services of the
// store and of Docker Hub (a project's Dockerfile may still name it);
// layers and release downloads are the VM's. Main's job images reads and
// writes the caches. It and the job project-image ask OpenBao for their
// signatures, and config-check reads the store. These three jobs reach no
// outside host: their workflows run no action, which would run beside a login,
// and need neither npm nor Docker Hub. In-cluster DNS answers the
// store's public host with the edge gateway, whose envoy enforces this
// policy and answers 403 to a destination the policy names by its FQDN:
// the gateway is entity ingress, admitted on 443. With staging, the runner
// reaches that namespace's Services: admitSmoke grants it a smoke runner
// whose run is a push to main.
func (s *CISpawner) ciEgressSpec(vm *BuildVM, repo factoryd.CIRepo, kind ciJobKind, staging string) map[string]any {
	project, outside := repo.Project != "", kind.main == "" || kind.main == mainCheck
	readsCache := kind.main != projectImage && (vm != nil || !project && kind.job == "check")
	store := vm != nil || kind.main == configCheck
	u, _ := url.Parse(s.cfg.GitBaseURL) // validated in NewCISpawner
	var fqdns []string
	if outside {
		// DEFAULT_ACTIONS_URL, where actions/checkout resolves from, and npm ci
		fqdns = append(fqdns, "data.forgejo.org", "registry.npmjs.org")
	}
	if vm != nil && outside {
		fqdns = append(fqdns, "auth.docker.io") // buildctl's session fetches the build VM's registry tokens
	}
	hosts := append(slices.Clone(fqdns), u.Hostname(), worker.AthensHost)
	if readsCache {
		hosts = append(hosts, buildCacheHost)
	}
	if store {
		hosts = append(hosts, s.cfg.RegistryHost)
	}
	if project {
		hosts = append(hosts, factorydHost, forgejoSSHHost)
	}
	if kind.signs() {
		bao, _ := url.Parse(s.cfg.Signer.BaseURL)
		hosts = append(hosts, bao.Hostname())
	}
	dnsNames := MatchNames(hosts...)
	if staging != "" {
		dnsNames = append(dnsNames, map[string]any{"matchPattern": "*." + staging + ".svc.cluster.local"})
	}

	egress := []any{factoryd.ForgejoHTTPEgress(), factoryd.AthensEgress()}
	if len(fqdns) > 0 {
		egress = append(egress, FQDNEgress(MatchNames(fqdns...)))
	}
	egress = append(egress, DNSEgress(dnsNames))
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
		egress = append(egress, buildVMEgressRule(vm.IPv4))
	}
	if store {
		egress = append(egress, EdgeGatewayEgress())
	}
	if kind.signs() {
		egress = append(egress, map[string]any{
			"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "platform", "k8s:app.kubernetes.io/name": "openbao"}}},
			"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "8200", "protocol": "TCP"}}}},
		})
	}
	if readsCache {
		egress = append(egress, map[string]any{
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
