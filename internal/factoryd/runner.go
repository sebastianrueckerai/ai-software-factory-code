// Package factoryd is the run engine: the Runner, the store, and the
// activities through which the state machine (internal/taskflow) carries a
// card from its issue to its merge. Only cmd/factoryd, the console and the
// parts on top of the engine import it, and it imports none of them.
//
// Five groups stay inside the engine: the ladder, the gates, planning, the
// proofs and the digest reader. They stay together because they call 85 of
// each other's methods; their files carry the group's prefix.
package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"golang.org/x/sync/singleflight"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// RunnerConfig carries the per-cluster sandbox facts and the task policy the
// workflow runs under. Defaults are set from the environment in
// cmd/factoryd; tests set them explicitly.
type RunnerConfig struct {
	AgentNamespacePrefix string      // "factory-agents-"
	WorkerImage          string      // pinned digest
	GateImage            string      // the gates' image (GATE_IMAGE), which the architect's inspection pods run beside them
	RegistryHost         string      // the store's host, where project images live (REGISTRY_HOST)
	PullSecret           string      // registry pull secret copied into task namespaces
	PriorityClass        string      // the priority class of the sandbox pods; "" for none
	FactoryNamespace     string      // where the pull secret lives
	ConfigRepo           kernel.Repo // the factory's configuration repository, which declares no sandbox images
	GatewayURL           string      // http://factory-gateway.factory.svc.cluster.local:8081
	GitBaseURL           string      // http://forgejo-http.forgejo.svc.cluster.local:3000 — sandbox clones; the public host's in-cluster DNS answer is the gateway ClusterIP, which FQDN policy cannot authorize
	WorkerPort           int         // the worker's message port: harness.MessagePort
	Models               activityio.ModelLadder
	AnswerTokens         int
	HeadroomTokens       int
	ChecksPoll           time.Duration
	StartPoll            time.Duration // how often a pod's start, a worker's endpoint and a runner pod's end are read again; 0 is 2 s
	// Bus receives a session_step event for each event of a running
	// session, for the drawer's Session tab; nil publishes none.
	Bus *EventBus
	// Supervisor is the session supervisor's configuration; its agent
	// time, call count and progress detector come from the policy.
	Supervisor SupervisorConfig
	// Policy is the configuration version in force: the risk rules, the
	// limits a workflow captures at its start, the supervisor's.
	Policy func() policy.Version
	// PolicyVersion reads version id, the one a task's workflow started
	// under (PolicyStore.PolicyVersion).
	PolicyVersion func(ctx context.Context, id int64) (policy.Version, bool, error)
	// ReproTimeout bounds one reproduction command run.
	ReproTimeout time.Duration
	// ObjectFacts names what a change of the repository that describes the
	// cluster does to the cluster's objects: risk holds that repository's
	// rules, and the directories hold its files before and after. A
	// facts.Refused is a tree that does not build.
	ObjectFacts func(ctx context.Context, risk policy.Risk, before, after string) ([]facts.Fact, error)
	// Leases reads the commissioned servers each task holds; their IPv4s
	// join the task's sandbox egress on port 22 while the lease lives.
	Leases LeaseReader
	// CIQueue holds the spawner's queue times for the checks step's jobs;
	// nil = none measured.
	CIQueue *CIQueue
	// Health stores the structure rules' refusals a card meets; nil stores
	// none.
	Health *codehealth.Store
	// Metrics receives the timeline's gate durations; nil = the no-op meter.
	Metrics *telemetry.Metrics
	// Timeline records the cards' events; nil builds the store's own.
	Timeline *Timeline
	// OTLPEndpoint is SigNoz's collector (OTLP HTTP, port 4318), where the
	// workers send their telemetry; "" = none.
	OTLPEndpoint string
	// EgressCanary (a public name and port, off the sandbox's DNS
	// allowlist) and EgressDirectIP (a public IP and port) are what the
	// worker's egress probe must not reach before a session starts
	// (roadmap 42).
	EgressCanary, EgressDirectIP string
	// Gates is the worker's GateWatch: the gate supervisor acts on the
	// attempts it watches.
	Gates *GateWatch
	// LastFailure is the last failure of a workflow's pending activity
	// run, "" for none (Temporal's pending activity info).
	LastFailure func(ctx context.Context, workflowID, activityID string) (string, error)
	// Workflows starts the workflows of the report tasks the screening
	// stage opens.
	Workflows Workflows
	// ProjectsUser is factory-projects, whose fork a template update pull
	// request comes from: a re-run of its checks writes there with
	// Forgejo's ProjectsToken.
	ProjectsUser string
	// Prices is the alias price book the attempt grant's floor reads:
	// whether the task's remaining budget can fund a call at
	// all. nil = every attempt is funded; the per-call hold still guards
	// the money.
	Prices Pricer
	// Cluster holds the platform's incidents, the pods' death records and
	// the moves of the cluster's parts, Kernel reads the nodes' kernel kill
	// lines: the death of a session's pod reads both. nil skips its reads.
	Cluster ClusterFacts
	Kernel  kube.KernelSource
}

// ClusterFacts are the records of what the platform did.
type ClusterFacts interface {
	kube.ClusterStore
	CIFacts
}

// Pricer is an alias's worst-case price, the figure the gateway's hold
// math prices a call with; implemented by policy.PriceBook.
type Pricer interface {
	Price(ctx context.Context, alias string) (policy.Price, error)
}

// LeaseReader is the live leased servers' IPv4s by owning task, and the
// servers gone live since the last claim (cloudres.AgentStore on the
// shared database).
type LeaseReader interface {
	LiveAddresses(ctx context.Context) (map[string][]string, error)
	ClaimCommissioned(ctx context.Context) ([]cloudres.Commissioned, error)
}

// runnerBase holds what Runner's methods read. Runner and each part type
// hold the same one, so a field set after assemble reaches every part.
type runnerBase struct {
	*chain
	*digest
	*flow
	*forgeRun
	*gates
	*ladder
	*metricsRun
	*planning
	*proofs
	*roll
	*session
	cfg        RunnerConfig
	store      Store
	kube       kube.Kube
	forgejo    *forge.Forgejo
	completion *Completion
	objects    objects.ObjectStore
	timeline   *Timeline
	supervisor *SupervisorModel
	// Checkin is the check-in's model client, wired like the supervisor's
	// (the gateway under the task's account); a test scripts it
	Checkin checkinChat
	// Architect is the architect's model client, the check-in's under the
	// purpose architect on the card's account; a test scripts it
	Architect checkinChat
	// startPoll is how often a pod's start is read
	startPoll time.Duration
	// rooms orders the sessions waiting for a node
	rooms roomQueue
	// briefs counts each model writer's refused tries at a filing door:
	// the planner's plan filing by its plan, an agent's escalate and its
	// delegate by its card; a new session starts them anew
	briefs brief.Tally
	// WakePass starts the next run of the minute pass name at once
	// (metrics.Passes.Wake); nil leaves it to its tick.
	WakePass func(name string)
	// Scrub scrubs every session record. NewRunner's knows no secret
	// value; factoryd sets the one built from its boot secrets before the
	// worker starts.
	Scrub *redact.Scrubber
	// Writes reports whether login writes repository's code
	// (Intake.Writes), the trust rule of a person's close of a plan's
	// issue; factoryd sets it before the minute pass starts.
	Writes func(ctx context.Context, repository, login string) (bool, error)
}

// Runner owns the sandbox side of a task: per-session namespace,
// credentials, worker pod, supervision and session records. Its exported
// methods are the Temporal activities TaskWorkflow calls.
type Runner struct {
	*runnerBase
}

// The parts' types. A part's methods sit in the files with its prefix,
// and designScope in design.go is gates'. The type of the part workflow
// is flow, since its files import Temporal's package workflow. Each part
// reaches the others through runnerBase, which embeds them all.
type chain struct{ *runnerBase }
type digest struct{ *runnerBase }
type forgeRun struct{ *runnerBase }
type metricsRun struct{ *runnerBase }

// The fields one part alone reads sit on the part.
type flow struct {
	*runnerBase
	// requestLocks holds a *sync.Mutex by task id, so a card's request
	// for information and the minute pass ask it once between them (one
	// factoryd replica)
	requestLocks sync.Map
	gateWait     gateWaitLine
	pauses       pauseCards
	taskAlerts   taskAlerts
	// stageMu lets one card's start at a time make its stage's branch or bring
	// main into it
	stageMu sync.Mutex
}

type gates struct {
	*runnerBase
	// deltaLast is the plan the delta pass visited last; only that pass reads it
	deltaLast string
	// gateQueue holds the plans whose criteria gate is due, which the
	// close check fills under gateMu and CriteriaGatePass takes; gateRun
	// is the plan whose gate runs now, which the close check leaves alone;
	// testRuns holds the plans whose untested promises a human's
	// run_criteria asked to run
	gateMu    sync.Mutex
	gateQueue []string
	testRuns  []string
	gateRun   string
	// mergeMu is read-held from a merge's last read of its plan's close to
	// Forgejo's answer, so the console's Close and the stop of a closed plan's
	// cards (mergedBefore) see every merge that came first
	mergeMu sync.RWMutex
}

type ladder struct {
	*runnerBase
	// ChatBudget files the one money case when the judgment budget is
	// spent; nil files none
	ChatBudget *ChatBudgetCards
	alertCases alertCases
	// DeployNow releases a held repository's main to production for by, via
	// what and decided by whom, and answers the commit sent
	// (ReleaseKeeper.DeployNow); Act's deploy_now runs it
	DeployNow func(ctx context.Context, repository, by, via, decider string) (string, error)
	// RetryFreeze presses the retry switch on freeze card cardID for by,
	// reaching the factory via (freeze.RetrySwitch.RetryFreeze); Act's retry of a
	// frozen case runs it
	RetryFreeze func(ctx context.Context, cardID, by, via string) error
	// RepairMain files the new repair card that the answer on red main card
	// t asks for, note its first line, and answers it (MainFix.RepairMain);
	// Act's successor on a red main card runs it
	RepairMain func(ctx context.Context, t kernel.Task, note string) (kernel.Task, error)
	// caseLocks holds a *sync.Mutex by case id, so Act answers one case
	// once at a time (one factoryd replica), and cardLocks one by task id,
	// so Act takes a card's presses on no case and its rooms one at a time
	caseLocks, cardLocks sync.Map
	// rungs counts the rung 1 conversations running in the background
	rungs sync.WaitGroup
	// rungStop ends with StopRungs, and with it every rung 1 conversation
	rungStop  context.Context
	stopRungs context.CancelFunc
}

type planning struct {
	*runnerBase
	// retryLocks holds a *sync.Mutex by task id, so RetryCard files a
	// failed card's replacement, and Go a human card's hand-over, once at a
	// time, however many presses race it (one factoryd replica)
	retryLocks sync.Map
	// Namer names a plan when its first revision files; nil names none.
	Namer        *Namer
	revisionWait revisionWaitLine
	alertCases   alertCases
}

type proofs struct {
	*runnerBase
	rows proofRows
}

type roll struct {
	*runnerBase
	// revertLocks holds a *sync.Mutex by project, so RevertGroup runs
	// once at a time per project
	revertLocks sync.Map
	// Rollout checks the factory after the rollout of a roll; nil checks
	// the smoke check alone.
	Rollout  *RolloutChecks
	reverted revertedCards
}

type session struct {
	*runnerBase
	// Vision describes the images of a card's issue for its sessions'
	// briefs (issueImages); nil describes none
	Vision Visioner
	// lookFlight joins the looks at one image (look)
	lookFlight singleflight.Group
	liveMu     sync.Mutex
	live       map[string]*liveSession // by task: its running session
	ledger     checkinLedger
	gateWait   gateWaitLine
	sandbox    map[string][2]string // by task: namespace and name of its running sandbox pod
	// starting is when the task's session began its start check-in, by
	// task, until the check-in ends
	starting map[string]time.Time
	// filed is what a running run's last planner step stored, by task:
	// its answer, taken by the loop that ran the session
	filed map[string]plans.PlanResult
	// VerifyImage is nil when project's image at digest carries a
	// signature by the images key, ErrUnsigned when it carries none
	// (Imager.VerifyPin); nil verifies no project image. Set before the
	// worker starts.
	VerifyImage func(ctx context.Context, project, image, digest string) error
	// Placer places each session's pod before it is created; nil waits for
	// no node.
	Placer *Placer
}

// assemble builds the Runner over b, with each part's type.
func assemble(b *runnerBase) *Runner {
	b.chain = &chain{b}
	b.digest = &digest{b}
	b.flow = &flow{runnerBase: b}
	b.forgeRun = &forgeRun{b}
	b.gates = &gates{runnerBase: b}
	b.ladder = &ladder{runnerBase: b}
	b.ladder.rungStop, b.ladder.stopRungs = context.WithCancel(context.Background())
	b.metricsRun = &metricsRun{b}
	b.planning = &planning{runnerBase: b}
	b.proofs = &proofs{runnerBase: b}
	b.roll = &roll{runnerBase: b}
	b.session = &session{runnerBase: b}
	return &Runner{runnerBase: b}
}

// RunnerStore is the store a Runner works on: Store, which takes no new method,
// and what a part calls beside it.
type RunnerStore interface {
	Store
	pauseCards
	taskAlerts
	alertCases
}

func NewRunner(cfg RunnerConfig, store RunnerStore, kube kube.Kube, forgejo *forge.Forgejo, completion *Completion, objects objects.ObjectStore, supervisor *SupervisorModel) (*Runner, error) {
	if supervisor == nil {
		return nil, fmt.Errorf("runner: a supervisor model is required")
	}
	if cfg.AgentNamespacePrefix == "" || cfg.WorkerImage == "" || cfg.RegistryHost == "" || cfg.GatewayURL == "" || cfg.GitBaseURL == "" || cfg.WorkerPort == 0 || cfg.Leases == nil {
		return nil, fmt.Errorf("runner: AgentNamespacePrefix, WorkerImage, RegistryHost, GatewayURL, GitBaseURL, WorkerPort and Leases are required")
	}
	if cfg.Models.Start == "" || cfg.Models.Stronger == "" {
		return nil, fmt.Errorf("runner: both model ladder rungs are required")
	}
	urls := []string{cfg.GatewayURL}
	if cfg.OTLPEndpoint != "" {
		urls = append(urls, cfg.OTLPEndpoint)
	}
	for _, raw := range urls {
		if u, err := url.Parse(raw); err != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("runner: %q is not an absolute URL", raw)
		}
	}
	if err := worker.CheckEgressTargets(cfg.EgressCanary, cfg.EgressDirectIP); err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	if canary, ok := reachesCanary(cfg, sandboxNames(cfg, worker.SandboxRegistries)); ok {
		return nil, fmt.Errorf("runner: the egress canary %s is on the sandbox's DNS allowlist, so its probe would fail every session's start", canary)
	}
	if _, err := (worker.TokenBudget{AnswerTokens: cfg.AnswerTokens, HeadroomTokens: cfg.HeadroomTokens}).OutputLimit(); err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	if cfg.Policy == nil || cfg.PolicyVersion == nil {
		return nil, fmt.Errorf("runner: the policy in force and the version reader are required")
	}
	d := cfg.Policy().Document
	if err := supervisorConfig(cfg, d, d.Limits.AgentTime, d.Limits.CheckIn).validate(); err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	if cfg.Gates == nil || cfg.LastFailure == nil || cfg.Workflows == nil {
		return nil, fmt.Errorf("runner: the gate watch, the last failure reader and the workflows are required")
	}
	if cfg.ReproTimeout <= 0 {
		cfg.ReproTimeout = 10 * time.Minute
	}
	if cfg.ReproTimeout > activityio.MaxReproTimeout {
		return nil, fmt.Errorf("runner: a reproduction timeout of %s exceeds %s", cfg.ReproTimeout, activityio.MaxReproTimeout)
	}
	if cfg.Metrics == nil {
		cfg.Metrics = telemetry.Noop()
	}
	if cfg.CIQueue == nil {
		cfg.CIQueue = NewCIQueue(cfg.Metrics, nil)
	}
	if cfg.StartPoll <= 0 {
		cfg.StartPoll = 2 * time.Second
	}
	if cfg.ChecksPoll <= 0 {
		// each poll heartbeats: a terminal signal's cancel reaches the wait
		// within one
		cfg.ChecksPoll = activityio.HeartbeatEvery
	}
	if cfg.Timeline == nil {
		cfg.Timeline = &Timeline{Objects: objects, Metrics: cfg.Metrics, Events: store, Store: store}
	}
	ledger, ok := store.(checkinLedger)
	if !ok {
		return nil, fmt.Errorf("runner: the store %T reads no check-in ledger (CheckinSpent)", store)
	}
	gateWait, ok := store.(gateWaitLine)
	if !ok {
		return nil, fmt.Errorf("runner: the store %T shows no node wait on a gate's card (SetGateWait)", store)
	}
	revisionWait, ok := store.(revisionWaitLine)
	if !ok {
		return nil, fmt.Errorf("runner: the store %T shows no revision wait on a card (SetRevisionWait)", store)
	}
	rows, ok := store.(proofRows)
	if !ok {
		return nil, fmt.Errorf("runner: the store %T lacks the proofs part's methods (proofRows)", store)
	}
	reverted, ok := store.(revertedCards)
	if !ok {
		return nil, fmt.Errorf("runner: the store %T finds no reverted card (MergedCard, HoldStarted, StageOf, StageWaitsOn, MoveWaits)", store)
	}
	runner := assemble(&runnerBase{cfg: cfg, store: store, kube: kube, forgejo: forgejo, completion: completion, supervisor: supervisor,
		objects: objects, timeline: cfg.Timeline, startPoll: cfg.StartPoll, Scrub: redact.New(),
		Checkin:   &CheckinGateway{URL: supervisor.GatewayURL, Token: supervisor.Token},
		Architect: &CheckinGateway{URL: supervisor.GatewayURL, Token: supervisor.Token, Purpose: policy.PurposeArchitect}})
	runner.session.ledger = ledger
	runner.session.gateWait, runner.flow.gateWait = gateWait, gateWait
	runner.flow.pauses = store
	runner.flow.taskAlerts = store
	runner.ladder.alertCases, runner.planning.alertCases = store, store
	runner.planning.revisionWait = revisionWait
	runner.proofs.rows = rows
	runner.roll.reverted = reverted
	return runner, nil
}

// supervisorConfig is the session supervisor's configuration with the
// agent time and check-in (the task's resolved policy.Time), the call
// count and the progress detectors of d, the task's pinned policy.
func supervisorConfig(cfg RunnerConfig, d policy.Document, agentTime, checkIn time.Duration) SupervisorConfig {
	c := cfg.Supervisor
	c.NoWriteAfter = d.Detector(policy.DetectorNoWrite)
	c.NoProgressAfter = d.Detector(policy.DetectorNoProgress)
	c.OpenCallBound = d.Detector(policy.DetectorOpenCall)
	c.ModelCallBound = worker.AnswerTime(cfg.AnswerTokens + cfg.HeadroomTokens)
	c.WallClockCap = agentTime
	c.CheckIn = checkIn
	c.NudgeAfter, c.Nudges = d.Limits.Nudge()
	c.SameCall = d.Limits.SameCallAfter()
	c.NoPushSpend = d.Limits.NoPushShare()
	return c
}

// pinnedVersion is pinned's whole version, its ID with it.
func (r *runnerBase) pinnedVersion(ctx context.Context, id int64) (policy.Version, error) {
	if id == 0 {
		return r.cfg.Policy(), nil
	}
	v, ok, err := r.cfg.PolicyVersion(ctx, id)
	if err != nil {
		return policy.Version{}, fmt.Errorf("read policy version %d: %w", id, err)
	}
	if !ok {
		return policy.Version{}, activityio.TerminalError("policy version %d, which the task started under, does not exist", id)
	}
	return v, nil
}

// callModel is the alias a factoryd model call uses for a purpose: the
// version in force names it, because the gateway's purpose check enforces
// that version — never the task's pinned document, whose alias a version
// loaded after the task pinned can strand — and no alias under the version
// in force means no call. The pinned document still governs limits and
// prompts.
func (r *runnerBase) callModel(t kernel.Task, purpose string) string {
	return r.cfg.Policy().Document.FactoryModel(t.RequiredCapabilities, purpose)
}

// reachesCanary is the egress canary's host and whether names hold it: the
// sandbox's egress probe must find the canary unreachable.
func reachesCanary(cfg RunnerConfig, names []string) (string, bool) {
	host, _, _ := net.SplitHostPort(cfg.EgressCanary)
	return host, slices.ContainsFunc(names, func(name string) bool {
		return strings.EqualFold(strings.TrimSuffix(name, "."), strings.TrimSuffix(host, "."))
	})
}

// sandboxNames are the names the sandbox's DNS allowlist answers: the
// gateway's, Forgejo's, the module proxy's, registries and the
// collector's.
func sandboxNames(cfg RunnerConfig, registries []string) []string {
	var names []string
	for _, raw := range []string{cfg.GatewayURL, cfg.GitBaseURL} {
		u, _ := url.Parse(raw) // validated in NewRunner
		names = append(names, u.Hostname())
	}
	names = append(names, worker.AthensHost)
	names = append(names, registries...)
	if cfg.OTLPEndpoint != "" {
		u, _ := url.Parse(cfg.OTLPEndpoint) // validated in NewRunner
		names = append(names, u.Hostname())
	}
	return names
}

// untrusted is agent-, model- or issue-written text as factoryd posts it on
// t's repository: sanitize.Outbound, links allowed to linkHosts.
func (r *runnerBase) untrusted(t kernel.Task, s string) string {
	return sanitize.Outbound(s, r.linkHosts(t))
}

// linkHosts are the hosts a link in text factoryd posts on t's repository
// may point at (OutboundHosts).
func (r *runnerBase) linkHosts(t kernel.Task) []string {
	public := ""
	if r.forgejo != nil {
		public = r.forgejo.PublicURL
	}
	return OutboundHosts(r.cfg.Policy().Tree, public, t.Repository)
}

// scrub is s through the runner's scrubber, the generic rules alone when it
// has none.
func (r *runnerBase) scrub(s string) string {
	if r.Scrub == nil {
		return redact.New().String(s)
	}
	return r.Scrub.String(s)
}

// RegisterActivities registers the runner's activities under the names the
// workflow calls, on a worker or a test environment. No argument or result
// carries a credential: each activity mints or reads the tokens it uses
// itself, so none reaches the workflow's history
// (TestTaskHistoryCarriesNoCredential). A zero Runner registers over an
// empty base, so a replay that reads only the activities' types needs no
// dependency.
func (r *Runner) RegisterActivities(w interface {
	RegisterActivityWithOptions(a any, options activity.RegisterOptions)
}) {
	base := r.runnerBase
	if base == nil {
		base = assemble(&runnerBase{}).runnerBase
	}
	for name, fn := range base.activities() {
		w.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
}

// activities are every part's activities by name: each part lists its own.
func (b *runnerBase) activities() map[string]any {
	all := make(map[string]any, 99)
	maps.Copy(all, b.flow.activities())
	maps.Copy(all, b.gates.activities())
	maps.Copy(all, b.planning.activities())
	maps.Copy(all, b.ladder.activities())
	maps.Copy(all, b.session.activities())
	maps.Copy(all, b.roll.activities())
	maps.Copy(all, b.proofs.activities())
	return all
}

// Task is the task and its repository. A task that is missing, or whose
// repository is not owner/name, ends the step that asked for it.
func (r *runnerBase) Task(ctx context.Context, id string) (kernel.Task, kernel.Repo, error) {
	t, ok, err := r.store.Task(ctx, id)
	if err != nil {
		return kernel.Task{}, kernel.Repo{}, err
	}
	if !ok {
		return kernel.Task{}, kernel.Repo{}, activityio.TerminalError("task %s not found", id)
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return kernel.Task{}, kernel.Repo{}, activityio.TerminalError("%v", err)
	}
	return t, repo, nil
}

// record appends to the timeline; a failed append is logged, never fails
// the step it describes.
func (r *runnerBase) record(ctx context.Context, taskID, step string, detail map[string]any) {
	if r.timeline == nil {
		return
	}
	if err := r.timeline.Append(ctx, taskID, step, detail); err != nil {
		log.Printf("task %s: timeline %s: %v", taskID, step, err)
	}
}

const ciMemory = 24 * time.Hour

// QueuedJob is a job waiting for a runner, as the spawner last saw it.
type QueuedJob struct {
	Label    string `json:"label"`
	Job      string `json:"job"`
	WaitingS int    `json:"waiting_s"`
}

// briefLines is brief t as text: its title, its why line and its summary
// under the labels the issue mirror gives them (IssueText), then its full
// text.
func briefLines(t brief.Text) string {
	var parts []string
	for _, p := range []struct{ label, text string }{{"", t.Title}, {brief.MirrorWhy, t.Why}, {brief.MirrorSummary, t.Summary}} {
		if s := strings.TrimSpace(p.text); s != "" {
			parts = append(parts, p.label+s)
		}
	}
	if strings.TrimSpace(t.Body) != "" {
		parts = append(parts, strings.Trim(t.Body, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

// eventRecorder is the Timeline's sink: the store that turns factoryd's own
// events into rows beside their timeline lines. A nil recorder records
// nothing, so a Timeline without one keeps writing only timeline lines.
type eventRecorder interface {
	Record(ctx context.Context, e kernel.Event) (int64, error)
}

// Clause is sentence as a reason runs on after "because": its first letter
// in lower case, unless an initialism such as "CI" starts it, and no full
// stop at its end.
func Clause(sentence string) string {
	sentence = strings.TrimSuffix(strings.TrimSpace(sentence), ".")
	if sentence == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(sentence)
	if next, _ := utf8.DecodeRuneInString(sentence[n:]); unicode.IsUpper(next) {
		return sentence
	}
	return string(unicode.ToLower(r)) + sentence[n:]
}

// answerFaults is an answer type's check beside its schema: the faults of
// the answer to input that the schema cannot say; a fault of form in one
// text names its Field.
type answerFaults interface {
	Faults(input any) []prompts.Fault
}

// check reads args, an answer to input, against tool's schema, cut at its
// caps when cut, and as a want: one fault list of the schema's and want's
// own (answerFaults), and the schema's repairs.
func check(tool prompts.Tool, want reflect.Type, input any, args []byte, cut bool) ([]byte, []prompts.Fault, []string) {
	fixed, faults, repairs := tool.Check(args, cut)
	v := reflect.New(want)
	if err := decodeStrict(fixed, v.Interface()); err != nil {
		if len(faults) == 0 {
			faults = append(faults, prompts.Fault{Line: "not one JSON object of the answer's fields: " + err.Error()})
		}
		return fixed, faults, repairs
	}
	if own, ok := v.Elem().Interface().(answerFaults); ok {
		faults = append(faults, own.Faults(input)...)
	}
	return fixed, faults, repairs
}

// decodeStrict decodes args into v, refusing a field v lacks.
func decodeStrict(args []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// StepAnswerRung is the timeline step of one rung of a typed answer:
// detail {"answer": the step, "rung", "model", "refusal": the lines that
// took the answer there, "repair": rung 0's fixes made to the rung's
// answer}; a rung whose call failed or found no time names it in its
// "outcome", and so does rung 4.
const StepAnswerRung = "answer_rung"

// answered is a typed answer as the ladder gave it: its arguments as
// checked, the deployment and the alias that answered, and whether a
// low-depth rung did.
type answered struct {
	Content, Deployment, Model string
	Low                        bool
}

// thinksLow is whether a call of purpose on alias asks low thinking
// depth from the start: a review or a brief on big at its own depth spends
// its whole output limit on reasoning on most calls and writes no answer.
func thinksLow(purpose, alias string) bool {
	return alias == policy.Big && (purpose == policy.PurposeReview || purpose == policy.PurposeBrief)
}

// reply is one call's answer as the ladder reads it: its arguments with
// rung 0's repairs made, its faults and repairs, whether it was cut at its
// limit or its timeout, and what the model said: its tool call's id and raw arguments,
// or its text.
type reply struct {
	args    []byte
	faults  []prompts.Fault
	repairs []string
	cut     bool
	callID  string
	said    string
}

// read is c's answer to tool, checked as a want to input.
func read(c completion, tool prompts.Tool, want reflect.Type, input any) reply {
	msg := c.Choices[0].Message
	r := reply{cut: c.cut(), said: msg.Content}
	switch {
	case r.cut:
		r.faults = []prompts.Fault{{Line: "cut at the output limit"}}
		return r
	case len(msg.ToolCalls) > 0:
		call := msg.ToolCalls[0]
		r.args, r.said = []byte(call.Function.Arguments), call.Function.Arguments
		if json.Valid(r.args) {
			r.callID = cmp.Or(call.ID, "call_answer")
		}
	default:
		js, ok := proseJSON(msg.Content)
		if !ok {
			r.faults = []prompts.Fault{{Line: "answered in text, not through the answer tool"}}
			return r
		}
		r.args, r.repairs = js, []string{"the answer's JSON taken from its text"}
	}
	fixed, faults, repairs := check(tool, want, input, r.args, false)
	r.args, r.faults, r.repairs = fixed, faults, append(r.repairs, repairs...)
	return r
}

// lines are r's refusal lines.
func (r reply) lines() []string {
	out := make([]string, len(r.faults))
	for i, f := range r.faults {
		out[i] = f.Line
	}
	return out
}

// long: every fault of r is a text over its cap, which a cut fixes.
func (r reply) long() bool {
	for _, f := range r.faults {
		if !f.Long {
			return false
		}
	}
	return len(r.faults) > 0
}

// form: every fault of r is a fault of form in one text, which the field
// repair alone takes.
func (r reply) form() bool {
	for _, f := range r.faults {
		if f.Field == "" {
			return false
		}
	}
	return len(r.faults) > 0
}

// unrepaired is r with each fault of form a fault of the answer, which
// the rungs fix when the field repair could not run.
func (r reply) unrepaired() reply {
	faults := make([]prompts.Fault, len(r.faults))
	for i, f := range r.faults {
		f.Field, f.Facts = "", nil
		faults[i] = f
	}
	r.faults = faults
	return r
}

// retry are the messages a rung puts after the input: none for a cut
// answer, which holds nothing to fix, else r as the model said it, its
// tool call or its text, none for an empty answer, and the refusal as the
// call's result or the next user message, naming the faults of the answer
// alone: a fault of form in one text is the field repair's.
func (r reply) retry(tool string) []map[string]any {
	if r.cut {
		return nil
	}
	var lines []string
	for _, f := range r.faults {
		if f.Field == "" {
			lines = append(lines, f.Line)
		}
	}
	refusal := tool + ": your answer breaks the tool's schema: call " + tool + " again with each line below fixed and the rest as it was\n" + strings.Join(lines, "\n")
	if r.callID != "" {
		return []map[string]any{
			{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": r.callID, "type": "function",
				"function": map[string]any{"name": tool, "arguments": r.said}}}},
			{"role": "tool", "tool_call_id": r.callID, "content": refusal},
		}
	}
	var out []map[string]any
	if strings.TrimSpace(r.said) != "" {
		out = append(out, map[string]any{"role": "assistant", "content": r.said})
	}
	return append(out, map[string]any{"role": "user", "content": refusal})
}

// proseJSON is the first JSON object text holds, fenced or bare.
func proseJSON(text string) ([]byte, bool) {
	for i := strings.IndexByte(text, '{'); i >= 0; {
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var v map[string]any
		if dec.Decode(&v) == nil {
			return []byte(text[i : i+int(dec.InputOffset())]), true
		}
		next := strings.IndexByte(text[i+1:], '{')
		if next < 0 {
			break
		}
		i += next + 1
	}
	return nil, false
}

// BadAnswerError is an answer no rung of the ladder made one of the step's
// type: the step and the last refusal's lines. A step's caller reads it as
// no verdict and takes it to a human, not as a failed call.
type BadAnswerError struct {
	step    string
	refusal []string
	msg     string
}

func (e *BadAnswerError) Error() string { return e.msg }

// StepGates are the timeline steps that end a gate, each carrying the
// gate's start as started: the signal step for an approval, the others
// by name.
var StepGates = map[string]string{
	"intake": gateresults.GateIntake, "session_end": gateresults.GateSession, "checks": gateresults.GateChecks,
	"gate_policy": gateresults.GatePolicy, "gate_migration": gateresults.GateMigration, "gate_reproduction": gateresults.GateReproduction, "gate_criteria": gateresults.GateCriteria,
	"model_review": gateresults.GateReview, "signal": gateresults.GateApproval, "merged": gateresults.GateMerge,
	"merge_failed": gateresults.GateMerge, "merge_refused": gateresults.GateMerge, "commissioned": gateresults.GateCommissioning, "screening": gateresults.GateScreening,
	"audit": gateresults.GateAudit, "dependencies_done": gateresults.GateDependencies, "queue_turn": gateresults.GateMergeQueue, gateresults.StepTrack: gateresults.GateTrack,
}

// oneMoreKey carries an activity's call to move its end out.
type oneMoreKey struct{}

// oneMoreCall tells the running activity that one of its calls is asked
// once more (a rung of the answer ladder): its wave runs up to timeout
// longer.
func oneMoreCall(ctx context.Context, timeout time.Duration) {
	if f, ok := ctx.Value(oneMoreKey{}).(func(time.Duration)); ok {
		f(timeout)
	}
}

// labelTimeout bounds one label call: Jev answers in half a second at 32k
// tokens.
const labelTimeout = time.Minute

// errLabelTooLong is a label request the label model cannot read whole,
// which is not sent.
var errLabelTooLong = fmt.Errorf("label not asked: the request is over %d bytes, the most the label model reads", gateway.MaxLabelBody)

// callTimeout is the timeout of a call made at now that must end a minute
// before deadline: timeout, or less.
func callTimeout(now, deadline time.Time, timeout time.Duration) time.Duration {
	return min(timeout, deadline.Sub(now)-time.Minute)
}

// thinIssueAsk is factoryd's request to the author of a thin issue
// through the information request, before any session: its reason, which
// thinAsked tells from an agent's request.
const thinIssueAsk = "Please reply on this issue with the steps that show the problem, what you expected and what happened instead, and where it happens."

// thinAsked tells factoryd's own thin-issue request from an agent's
// request for information.
func thinAsked(reason string) bool { return reason == thinIssueAsk }

const thinKindWords = "request for reproduction steps"

// thinCase tells a case of factoryd's thin-issue request.
func thinCase(c cases.Case) bool {
	return c.Kind == casekinds.CaseAgentRequestInfo && thinAsked(cases.FactString(c, "reason"))
}

const RefusalBlock = "block"

// RoadmapHold is how a card holds a roadmap item: "open" while it works,
// "ended" once closed or failed, "built" once its change is in main
// (merged or done).
func RoadmapHold(status string) string {
	switch status {
	case "closed", "failed":
		return "ended"
	case "done", "merged":
		return "built"
	}
	return "open"
}

// KindWords say case c's kind as a human reads it: its row's words, and a
// thin issue's request its own.
func KindWords(c cases.Case) string {
	if thinCase(c) {
		return thinKindWords
	}
	return cases.KindRow(c.Kind).Words
}

// caseWords says case c of card as a human reads it, with no case id: the
// kind in words, the card, and the problem cut short.
func caseWords(card string, c cases.Case) string {
	kind := cmp.Or(KindWords(c), strings.ReplaceAll(string(c.Kind), "_", " "), "ask")
	words := "the " + kind
	if card != "" {
		words += " on " + card
	}
	if problem := strings.Join(strings.Fields(c.Problem), " "); problem != "" {
		words += " (\"" + textutil.Truncate(problem, 80) + "\")"
	}
	return words
}

// closeRecords are the reads that say why a card ended closed (closedWhy)
// and the one write that ends it closed.
type closeRecords interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	EndClosed(ctx context.Context, id string, from []string, reason string) error
}

// EndClosed ends card id closed from one of from for reason, the reason of
// the path that ends it. A reason that says no more than that the card's
// issue closed, or none, gives way to the card's records (closedWhy), closer
// the close's author where the path knows one, bot the factory's account;
// with no record it stands, "issue closed" for none. The card's issue then
// takes the label state/closed; a nil forgejo mirrors none.
func EndClosed(ctx context.Context, store closeRecords, forgejo *forge.Forgejo, id string, from []string, reason, closer, bot string) error {
	if reason == "" || strings.HasPrefix(reason, alerts.ReasonIssueClosed) {
		why, err := closedWhy(ctx, store, id, closer, bot)
		if err != nil {
			return err
		}
		reason = cmp.Or(why, reason, alerts.ReasonIssueClosed)
	}
	if err := store.EndClosed(ctx, id, from, reason); err != nil || forgejo == nil {
		return err
	}
	t, ok, err := store.Task(ctx, id)
	if err != nil {
		log.Printf("task %s: mirror state closed: %v", id, err)
	} else if ok {
		forge.MirrorTaskState(ctx, forgejo, t, "closed")
	}
	return nil
}

// closedWhy is why card id closed by its records, "" for none: its newest
// close answer (IntakeCloseAnswer), else the factory's newest close record
// (cases.CloseBodyReason), else the close of its issue in Forgejo by closer, or
// with closer "" by the author of its newest issue_closed row, unless the
// factory's account bot closed it. A Forgejo close carries the first
// sentence of the comment its closer wrote with it (cases.CloseComment), when
// the webhook delivered that comment.
func closedWhy(ctx context.Context, store closeRecords, id, closer, bot string) (string, error) {
	rows, err := store.IntakeEvents(ctx, id)
	if err != nil {
		return "", err
	}
	var answer, record, closed *kernel.IntakeEvent
	for i, e := range slices.Backward(rows) {
		switch {
		case e.Kind == cases.IntakeCloseAnswer && answer == nil:
			answer = &rows[i]
		case e.Kind == cases.IntakeFactoryClosed && record == nil:
			record = &rows[i]
		case e.Kind == "issue_closed" && closed == nil && (closer == "" || e.Author == closer):
			closed = &rows[i]
		}
	}
	if answer != nil {
		return answer.Body, nil
	}
	if record != nil {
		if why := cases.CloseBodyReason(record.Body); why != "" {
			return why, nil
		}
	}
	if closed != nil {
		closer = cmp.Or(closer, closed.Author)
	}
	if closer == "" || closer == bot {
		return "", nil
	}
	why := "closed in Forgejo by " + closer
	if closed == nil {
		return why, nil
	}
	for _, e := range slices.Backward(rows) {
		if e.Kind == "issue_comment" && e.Author == closer && e.CreatedAt.Sub(closed.CreatedAt).Abs() <= cases.CloseComment {
			if said := cases.LeadSentence(e.Body); said != "" {
				return why + ": " + said, nil
			}
		}
	}
	return why, nil
}

// OperatorTool is one tool the model may call: its name, what it does and
// its arguments' JSON Schema.
type OperatorTool struct {
	Name, Description string
	Parameters        any
}

func (t OperatorTool) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"type": "function",
		"function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Parameters}})
}

// gatewayRefused is the gateway's refusal of a call as a *policy.Refusal
// in the chain: the decision its header names, its body's message, and the
// reset a refused_provider_limit names (server.go's writeProviderLimit),
// which a caller holds its retry to. A provider's error that the gateway
// passes on names no decision: it is error_upstream when nothing is booked for
// it, else nil.
func gatewayRefused(h http.Header, body []byte) error {
	var refused struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Reset string `json:"reset"`
	}
	d, unsent := h.Get(gateway.HeaderDecision), h.Get(gateway.HeaderUnsent) != ""
	if d == "" && unsent {
		d = "error_upstream"
	}
	if err := json.Unmarshal(body, &refused); d == "" || err != nil && !unsent {
		return nil
	}
	until, _ := time.Parse(time.RFC3339, refused.Reset)
	return fmt.Errorf("gateway %s: %w", d, &policy.Refusal{Decision: d, Reason: cmp.Or(refused.Error.Message, textutil.Truncate(string(body), 300)), Until: until, Unsent: unsent})
}

// CheckinRequest is one call of the check-in's conversation: the system
// persona, the conversation so far as the user turn, the tools,
// tool_choice when the call forces one of them, Low for low thinking
// depth, and Tokens the call's max_tokens (CallTokens).
type CheckinRequest struct {
	System     string
	Input      string
	Tools      []CheckinTool
	ToolChoice any
	Low        bool
	Tokens     int
}

// CheckinResponse is the model's answer: its text, or the one tool call it
// wants answered next, and the call's estimated cost.
type CheckinResponse struct {
	Text     string
	ToolName string
	ToolArgs map[string]any
	// ToolErr and ToolRaw are the parse error and the raw text of a tool
	// call whose arguments were not one JSON object; the loop scrubs them
	// before the model or the record sees them.
	ToolErr, ToolRaw string
	UsageEUR         float64
	// Cut is the output limit an answer stopped at (finish_reason
	// length), as the gateway named it; 0 for an answer that ended.
	Cut int
	// Thinking is the reasoning tokens of a cut answer, 0 when unmeasured.
	Thinking int
}

// CheckinTool is one tool the check-in may call, in the OpenAI form.
type CheckinTool = OperatorTool

// CheckinAnswerTool is the answer tool's name: every check-in call posts
// it beside the evidence tools, and the last call forces it with
// tool_choice, so the answer arrives as its arguments against a schema.
const CheckinAnswerTool = "answer"

// ForcedToolChoice is tool_choice in its named-function form: the call
// answers through the named tool and through nothing else.
func ForcedToolChoice(name string) map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{"name": name}}
}

// Detector defaults; each has an env override in cmd/factoryd.
const (
	DefaultSameFailure = 3  // same command, same error signature, in a row
	DefaultChurn       = 15 // file changes since the diff last grew, no newly passing command
)

// WireTool is t as a request's tools list carries it, in the OpenAI form.
func WireTool(t prompts.Tool) map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name": t.Name, "description": t.Description, "parameters": t.Parameters}}
}

// chatPayload builds one call's body; low asks the model to think at low
// depth (reasoning_effort low). The call forces the answer tool, the user
// message is the input alone, and more follow it: a rung's answer and its
// refusal.
func chatPayload(alias, system string, user []byte, limit int, low bool, answer prompts.Tool, more ...map[string]any) ([]byte, error) {
	body := map[string]any{"model": alias, "max_tokens": limit,
		"tools":       []any{WireTool(answer)},
		"tool_choice": ForcedToolChoice(answer.Name),
		"messages": append([]map[string]any{
			{"role": "system", "content": system},
			{"role": "user", "content": string(user)},
		}, more...),
	}
	if low {
		body["reasoning_effort"] = thinkingLow
	}
	return json.Marshal(body)
}

// NoAnswerType is the error of a direct call on a step whose profile names
// no answer type.
func NoAnswerType(p prompts.Prompt) error {
	return fmt.Errorf("step %s: its profile names no answer type", p.Step())
}

// thinkingLow is the reasoning_effort of a rung after an answer cut at
// its limit, and the depth a gate records beside its model for an answer
// that rung gave.
const thinkingLow = "low"

// completion is an unstreamed answer of the gateway's chat door: its
// first choice and why it stopped, and the call's cost.
type completion struct {
	Choices []struct {
		Message struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	// cost is the gateway's booked cost (gateway.HeaderCost), 0 when it
	// names none
	cost float64
}

// cut says the answer stopped at its output limit (finish_reason length).
func (c completion) cut() bool { return c.Choices[0].FinishReason == "length" }

// postChat posts payload to the chat door of the gateway at url as token,
// on task taskID's account under purpose, and reads its one unstreamed
// completion; deployment is the one that answered, as the gateway names
// it. A gateway refusal is a *policy.Refusal in the chain.
func postChat(ctx context.Context, client *http.Client, url, token, taskID, purpose string, payload []byte) (completion, string, error) {
	body, header, err := postDoor(ctx, client, url+"/v1/chat/completions", token, taskID, purpose, payload)
	if err != nil {
		return completion{}, "", err
	}
	var c completion
	if err := json.Unmarshal(body, &c); err != nil || len(c.Choices) == 0 {
		return completion{}, "", fmt.Errorf("unreadable completion: %s", textutil.Truncate(string(body), 300))
	}
	c.cost, _ = strconv.ParseFloat(header.Get(gateway.HeaderCost), 64)
	return c, header.Get(gateway.HeaderDeployment), nil
}

// postDoor posts payload to the gateway door at target as token, on task
// taskID's account under purpose, and answers the body of its 200 and its
// header. A gateway refusal is a *policy.Refusal in the chain.
func postDoor(ctx context.Context, client *http.Client, target, token, taskID, purpose string, payload []byte) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(gateway.HeaderFactoryTask, taskID)
	req.Header.Set(gateway.HeaderFactoryPurpose, purpose)
	setCard(ctx, req)
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, nil, err
	}
	if res.StatusCode != http.StatusOK {
		if err := gatewayRefused(res.Header, body); err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("status %d: %s", res.StatusCode, textutil.Truncate(string(bytes.TrimSpace(body)), 300))
	}
	return body, res.Header, nil
}

// answerTimeout is a model call its timeout cut; it is a
// context.DeadlineExceeded to the callers that read one.
type answerTimeout time.Duration

func (d answerTimeout) Error() string {
	return "the model did not answer within " + textutil.DurationText(time.Duration(d))
}

func (answerTimeout) Unwrap() error { return context.DeadlineExceeded }

// forCardKey carries the card a call on the project's chat task runs for.
type forCardKey struct{}

// cardOf is the card ctx's calls run for, taskID when they run for their
// own task.
func cardOf(ctx context.Context, taskID string) string {
	if t, ok := ctx.Value(forCardKey{}).(kernel.Task); ok {
		return t.ID
	}
	return taskID
}

// cardHeader is the X-Factory-Card value of the card ctx carries: its
// classes, comma-separated, "" for none.
func cardHeader(ctx context.Context) string {
	t, _ := ctx.Value(forCardKey{}).(kernel.Task)
	return strings.Join(t.RequiredCapabilities, ",")
}

// setCard names the card and the case ctx carries on req, each when it
// carries one.
func setCard(ctx context.Context, req *http.Request) {
	if h := cardHeader(ctx); h != "" {
		req.Header.Set(gateway.HeaderFactoryCard, h)
	}
	if t, ok := ctx.Value(forCardKey{}).(kernel.Task); ok {
		req.Header.Set(gateway.HeaderFactoryFor, t.ID)
	}
	if id, _ := ctx.Value(forCaseKey{}).(int64); id > 0 {
		req.Header.Set(gateway.HeaderFactoryCase, strconv.FormatInt(id, 10))
	}
}

// forCaseKey carries the case a call judges.
type forCaseKey struct{}

// ForCase is ctx for the calls that judge case id: the gateway books
// their ledger rows under it.
func ForCase(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, forCaseKey{}, id)
}

// TaskQueue is the Temporal task queue factoryd's worker polls.
const TaskQueue = "factory-tasks"

// TokenName names the task's write token on the bot's fork; BaseTokenName
// its read token on the task's repository.
func TokenName(taskID string) string { return "task-" + taskID }

// isTaskToken: name is one of the card's tokens, TokenName's own or one
// that extends it past a "-".
func isTaskToken(name, taskID string) bool {
	return name == TokenName(taskID) || strings.HasPrefix(name, TokenName(taskID)+"-")
}

// closable are the statuses a card moves to closing from.
var closable = []string{"queued", "waiting-deps", "running", "in-review", "waiting-human", "waiting-poster", "waiting-image", "closing"}

// SpendSettleWindow is how long after a task finishes its spend keeps being
// settled against LiteLLM. LiteLLM writes key spend to its database in
// batches, observed 60 to 80 s after a call, so an early pass can see part
// of it; every pass inside the window raises spend again, never lowers it.
// It outlasts HoldTTL by an hour: a hold taken just before the task
// finished is swept and booked up to HoldTTL later, and the window must
// still be open on the next pass after that, or the task is never settled.
const SpendSettleWindow = policy.HoldTTL + time.Hour

// Backstop is LiteLLM's proxy-wide budget, the absolute monthly limit
// behind the policy's caps: the spend of its budget period and its
// max_budget, in USD, and ResetAt, when LiteLLM resets the spend
// (budget_reset_at), zero when LiteLLM names no moment in RFC 3339.
type Backstop struct {
	SpendUSD, MaxUSD float64
	ResetAt          time.Time
}

// backstopTTL is how long a read of the backstop serves.
const backstopTTL = time.Minute

type liteKey struct {
	Token    string         `json:"token"`
	Alias    string         `json:"key_alias"`
	Blocked  bool           `json:"blocked"`
	Spend    float64        `json:"spend"`
	Metadata map[string]any `json:"metadata"`
}

type keyList struct {
	Keys       []liteKey `json:"keys"`
	TotalPages int       `json:"total_pages"`
}

// ProjectLookup finds the project a repository belongs to.
type ProjectLookup interface {
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
}

// projectLabels are the project name and merge rule a task's metrics
// carry: its repository's project row, else the repository and the
// default merge rule human.
func projectLabels(ctx context.Context, store ProjectLookup, repository string) (project, mergeRule string) {
	p, ok, err := store.ProjectByRepository(ctx, repository)
	if err != nil {
		log.Printf("metrics: project of %s: %v", repository, err)
	}
	if !ok {
		return repository, policy.MergeHuman
	}
	return p.Name, cmp.Or(p.MergeRule, policy.MergeHuman)
}

// TaskReader reads a task row.
type TaskReader interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}

// ProcessTrack are the process and track a task's metrics carry, none
// where its row holds none: a report task carries its parent's.
func ProcessTrack(ctx context.Context, store TaskReader, t kernel.Task) (process, track string) {
	if kernel.IsReport(t) {
		parent, ok, err := store.Task(ctx, t.Parent)
		if err != nil {
			log.Printf("metrics: parent %s of task %s: %v", t.Parent, t.ID, err)
		}
		if ok {
			t = parent
		}
	}
	return cmp.Or(t.Process, "none"), cmp.Or(t.Track, "none")
}

// CountOutcome records a finished task's outcome and cost; every path that
// ends a task calls it once, after the task turned final, so
// factory.task.outcome equals the final rows of tasks. merged is the cost
// outcome of a done task with a pull request, any other the final state; a
// task that ran no session (a roll, a human-lane task) has alias none.
func CountOutcome(ctx context.Context, m *telemetry.Metrics, store interface {
	ProjectLookup
	TaskReader
}, t kernel.Task, final string) {
	if m == nil {
		return
	}
	project, mergeRule := projectLabels(ctx, store, t.Repository)
	process, track := ProcessTrack(ctx, store, t)
	alias := cmp.Or(t.ModelAlias, "none")
	m.TaskOutcome.Add(ctx, 1, metric.WithAttributes(attribute.String("project", project),
		attribute.String("state", final), attribute.String("model_alias", alias),
		attribute.Int("attempts", t.Usage.Attempts), attribute.String("merge_rule", mergeRule),
		attribute.String("process", process), attribute.String("track", track)))
	outcome := final
	if final == "done" && t.PRNumber != 0 {
		outcome = "merged"
	}
	m.TaskCost.Record(ctx, t.SpentEUR, metric.WithAttributes(attribute.String("model_alias", alias), attribute.String("outcome", outcome),
		attribute.String("process", process), attribute.String("track", track)))
}

// signalTimeout bounds one signal attempt. A press waits on its signal, so
// an unreachable frontend must fail the press within the bound, never hang
// it until the server's write timeout kills the response mid flight.
const signalTimeout = 10 * time.Second

// retryableSignal names the failures one retry can cure: a frontend that
// was unreachable or answered too slowly.
func retryableSignal(err error) bool {
	var unavailable *serviceerror.Unavailable
	var deadline *serviceerror.DeadlineExceeded
	return errors.As(err, &unavailable) || errors.As(err, &deadline) || errors.Is(err, context.DeadlineExceeded)
}

func startOptions(taskID string) client.StartWorkflowOptions {
	return client.StartWorkflowOptions{
		ID:                    kernel.WorkflowID(taskID),
		TaskQueue:             TaskQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
		// without this the SDK hands back the running execution as a success
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}
}

// MaskedErr is err's text with credentials masked, for a log line.
func MaskedErr(err error) string { return redact.New().String(err.Error()) }

// RoutineRunPrefix is the workflow ID of a routine's runs without the due
// time: a schedule's action, to which Temporal appends the scheduled time.
// The joiner is the schedule IDs' "/", which no project or routine name
// holds, so no two routines share a prefix.
func RoutineRunPrefix(in activityio.RoutineRunInput) string {
	return "routine/" + in.Project + "/" + in.Routine
}

// RoutineRunID is a run's workflow ID: Temporal refuses a second start for
// the same due time.
func RoutineRunID(in activityio.RoutineRunInput) string {
	return RoutineRunPrefix(in) + "/" + in.Due.UTC().Format("20060102T150405")
}
