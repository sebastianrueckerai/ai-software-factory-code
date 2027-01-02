package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/keepalive"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/dephealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/digest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/freeze"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/health"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/monitor"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/openbao"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/child"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	sandbox "github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

var version = "dev"

// configDir is the configuration tree's directory in the config repository.
const configDir = "factory"

// commands are factoryd's subcommands. Each gets its own name as the first
// argument.
var commands = map[string]func(args []string){
	"config":           printing,
	"export-context":   func(args []string) { exportContextMain(args[1:]) },
	"export-fixture":   func(args []string) { exportFixtureMain(args[1:]) },
	"follow":           printing,
	"image":            func(args []string) { os.Exit(runImage(args[1:], os.Stdout, os.Stderr)) },
	"manual":           printing,
	"objects":          printing,
	"register-project": func(args []string) { registerMain(args[1:]) },
	"remove-project":   func(args []string) { removeProjectMain(args[1:]) },
	"schema":           printing,
	"signed-images":    func(args []string) { signedImagesMain(args[1:]) },
}

func printing(args []string) { os.Exit(run(args, os.Stdout, os.Stderr)) }

// command is the subcommand that args begin with, nil when they begin with a
// flag or are empty: factoryd then serves.
func command(args []string) (func(args []string), error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return nil, nil
	}
	if c, ok := commands[args[0]]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("factoryd has no command %q. Its commands: %s. Without a command it serves", args[0], strings.Join(slices.Sorted(maps.Keys(commands)), ", "))
}

func main() {
	run, err := command(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if run != nil {
		run(os.Args[1:])
		return
	}
	addr := flag.String("addr", ":8080", "listen address")
	consoleAddr := flag.String("console-addr", ":8090", "console listen address (its own Service and route)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		log.Println(version)
		return
	}

	bootBy := time.Now().Add(bootWait)
	secrets := loadSecrets(true)
	dsn := secrets["FACTORYD_DATABASE_URL"]
	store, err := bootStore(context.Background(), dsn, factoryd.OpenStore, time.Sleep, time.Now, bootBy)
	if err != nil {
		log.Fatalf("open task store (boot migrations): %v", err)
	}
	defer store.Close()
	eventBus := factoryd.NewEventBus()
	store.SetBus(eventBus)
	// no valid configuration version at all is the one configuration
	// failure that stops the boot; a later refused commit is raised and
	// the last valid version holds
	ladder := ladder()
	forgejo := newForgejo()
	forgejo.Projects = store.ProjectByRepository
	configRepo, err := kernel.SplitRepo(mustEnv("CONFIG_REPO"))
	if err != nil {
		log.Fatalf("CONFIG_REPO: %v", err)
	}
	otelProviders, err := telemetry.Setup(context.Background(), "factoryd")
	if err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		otelProviders.Shutdown(ctx) // #nosec G104 -- fire and forget: the last samples may be lost
	}()
	meters, err := telemetry.New(otelProviders.Meter.Meter("factoryd"))
	if err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	if err := meters.Tasks(otelProviders.Analytics.Meter("factoryd")); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	objects := &objects.S3{
		Endpoint:  mustURL("S3_ENDPOINT"),
		Region:    env("S3_REGION", "fsn1"),
		Bucket:    mustEnv("S3_BUCKET"),
		AccessKey: secrets["S3_ACCESS_KEY_ID"],
		SecretKey: secrets["S3_SECRET_ACCESS_KEY"],
	}
	timeline := &factoryd.Timeline{Objects: objects, Metrics: meters, Events: store, Store: store}
	projectsStore := &projects.Store{PGStore: store}
	messengerStore := &messenger.Store{PGStore: store}
	configAlarm := &projects.ConfigAlarm{Store: store, Forgejo: forgejo, Repo: configRepo, Dir: configDir, Metrics: meters, Timeline: timeline}
	// a ladder model outside the coder class would be refused mid-task
	configSource := &forge.ConfigTree{Forgejo: forgejo, Token: forgejo.Seeded[policy.SecretConfig], Repo: configRepo, Branch: "main", Dir: configDir}
	policyLoader := &projects.PolicyLoader{
		Source: configSource,
		Store:  projectsStore, LadderModels: ladder.Aliases(), Rejected: configAlarm.Raise, Loaded: configAlarm.Resolve,
		ReadFailing: configAlarm.ReadFailing}
	if err := bootRetry("config boot", func() error { return policyLoader.Boot(context.Background()) }, time.Sleep, time.Now, bootBy); err != nil {
		log.Fatalf("config: %v", err)
	}
	policyAt := factoryd.PolicyAtPin(policyLoader.Current, store.PolicyVersion)
	log.Printf("config: version %d (commit %s) current", policyLoader.Current().ID, policyLoader.Current().Commit)

	openActivities, err := metrics.NewOpenActivities(meters.Meter)
	if err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	if err := intake.RegisterAlertCount(meters.Meter, store.AlertCounts); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	// factoryd wires itself and answers its health at once, and starts its work
	// when the previous factoryd released the work lock
	begin := &metrics.WorkStarts{}
	passes := &metrics.Passes{Starts: begin}
	if err := passes.RegisterLate(meters.Meter); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	ciQueue := factoryd.NewCIQueue(meters, store)

	litellm := &factoryd.LiteLLMAdmin{BaseURL: daemonURL("LITELLM_URL"), MasterKey: secrets["LITELLM_MASTER_KEY"]}
	completion := &factoryd.Completion{Store: store, Forgejo: forgejo, LiteLLM: litellm, Metrics: meters}
	// the gateway-factoryd token: the gateway's escalation hand-over to
	// factoryd, and factoryd's model calls on a task's account
	gatewayURL, gatewayToken := daemonURL("GATEWAY_URL"), secrets["GATEWAY_TOKEN"]

	kubeClient, err := kube.NewInClusterKube()
	if err != nil {
		log.Fatalf("kube client: %v", err)
	}
	// the sandbox clones against the in-cluster Forgejo service, not the
	// public host: the CI runner pod (task 41) uses the same endpoint for
	// its own --url, since Cilium's toFQDNs cannot authorize the public
	// host's in-cluster DNS answer (see workerEgressSpec).
	gitBase := daemonURL("WORKER_GIT_BASE")
	if u, err := url.Parse(gitBase); err != nil || u.Hostname() == "" {
		log.Fatalf("WORKER_GIT_BASE %q is not an absolute URL", gitBase)
	}
	// the Temporal client is dialled after the runner: the gate watch gets
	// its signal and the runner its failure reader once it is
	gates := &factoryd.GateWatch{Store: store, Bound: factoryd.PinnedBound(policyLoader.Current, store.PolicyVersion)}
	var inner factoryd.TemporalWorkflows
	// workflows is the work-bounded seam: every start and signal of a
	// queued card goes through the project's work_in_progress (roadmap 225)
	workflows := factoryd.BoundedWorkflows{Workflows: &inner, Store: store, Updates: store, Timelines: objects,
		Policy: func() policy.Tree { return policyLoader.Current().Tree }}
	// SigNoz's firing alerts (the project endpoint and the alert card's
	// pre-check, roadmap 181, Stage 18 item 3.12) and the nodes' kernel
	// kill lines (the incident pass). Its root password is
	// read here so the boot's secret scrubber knows it.
	signozPassword := secrets["SIGNOZ_PASSWORD"]
	signoz := &intake.SigNoz{
		BaseURL: daemonURL("SIGNOZ_URL"),
		Email:   mustEnv("SIGNOZ_EMAIL"), Password: signozPassword}
	sandboxBase := mustEnv("SANDBOX_BASE_IMAGE")
	registryHost := daemonURL("REGISTRY_HOST")
	workerImage, commit := mustEnv("WORKER_IMAGE"), mustEnv("FACTORY_COMMIT")
	supervisor := supervisorModel(gatewayURL, gatewayToken, timeline)
	runner, err := factoryd.NewRunner(factoryd.RunnerConfig{
		AgentNamespacePrefix: env("AGENT_NAMESPACE_PREFIX", "factory-agents-"),
		WorkerImage:          workerImage,
		GateImage:            mustEnv("GATE_IMAGE"),
		RegistryHost:         registryHost,
		PullSecret:           env("PULL_SECRET", "forgejo-registry"),
		PriorityClass:        os.Getenv("SESSION_PRIORITY_CLASS"),
		FactoryNamespace:     kubeClient.Namespace(),
		ConfigRepo:           configRepo,
		GatewayURL:           gatewayURL,
		GitBaseURL:           gitBase,
		WorkerPort:           harness.MessagePort,
		Models:               ladder,
		ObjectFacts:          child.Facts(daemonURL("FORGEJO_URL")),
		Bus:                  eventBus,
		Health:               codehealth.NewStore(store.DB()),
		AnswerTokens:         envInt("ANSWER_TOKENS", sandbox.LoopBudget.AnswerTokens),
		HeadroomTokens:       envInt("HEADROOM_TOKENS", sandbox.LoopBudget.HeadroomTokens),
		Supervisor: factoryd.SupervisorConfig{
			RepetitionEvents: envInt("SUPERVISE_READING_WITHOUT_WRITING", 24),
			SameFailure:      envInt("SUPERVISE_SAME_FAILURE", factoryd.DefaultSameFailure),
			Churn:            envInt("SUPERVISE_CHURN", factoryd.DefaultChurn),
		},
		Policy:        policyLoader.Current,
		PolicyVersion: store.PolicyVersion,
		ReproTimeout:  envDuration("REPRO_TIMEOUT", 10*time.Minute),
		// the gateway commissions servers into the registry; factoryd only
		// admits their addresses into the task's egress
		Leases:       cloudres.AgentStore(store.CloudResources()),
		CIQueue:      ciQueue,
		Metrics:      meters,
		Timeline:     timeline,
		OTLPEndpoint: daemonURL("OTEL_EXPORTER_OTLP_ENDPOINT"),
		// the worker's egress probe passes when these do not answer, so no
		// session start needs them up
		EgressCanary:   daemonURL("EGRESS_CANARY"),
		EgressDirectIP: daemonURL("EGRESS_DIRECT_IP"),
		Gates:          gates,
		LastFailure: func(ctx context.Context, workflowID, activityID string) (string, error) {
			return inner.LastFailure(ctx, workflowID, activityID)
		},
		Workflows: &workflows,
		// the attempt grant's floor reads the same price
		// table the gateway's hold math prices a call with
		Prices:       &policy.PriceBook{BaseURL: litellm.BaseURL, MasterKey: litellm.MasterKey},
		ProjectsUser: projectsUser(),
		// a session's pod's death reads the incident log and the nodes'
		// kernel kill lines
		Cluster: store,
		Kernel:  signoz,
	}, store, kubeClient, forgejo, completion, objects, supervisor)
	if err != nil {
		log.Fatalf("runner: %v", err)
	}
	store.TryLockCase = runner.TryLockCase
	chatBudgetCards := &factoryd.ChatBudgetCards{Store: store, Forgejo: forgejo, Timeline: runner.Timeline(), Metrics: meters}
	runner.ChatBudget = chatBudgetCards
	// build VMs live in the Hetzner CI project, which holds nothing else:
	// the collector deletes whatever there the registry does not know
	hetznerCI := hcloud.New(secrets["HETZNER_CI_KEY"])
	// 60 minutes: a cold compile of the three images outran the old
	// 45-minute deadline (run 2376 cancelled at 44m26s) while each
	// buildctl still had budget of its own — pr.yml gives it 2700 s
	// (roadmap 203, step 3). The lease below keeps its margin on top.
	const ciJobTimeout = 60 * time.Minute
	// the base says whether it has build machines: on a base without them
	// a build job's runner gets no buildkitd and pr.yml builds nothing, and
	// no collector reads the CI project
	var buildVMs *chain.BuildVMs
	var ciCollector *cloudres.Collector
	switch machines := mustEnv("CI_BUILD_MACHINES"); machines {
	case "hetzner", "local":
		provider, sources, cfg := buildMachines(machines, hetznerCI, secrets)
		cloudRegistry := store.CloudResources()
		nodeIPs, err := cloudres.IPv4Sources(strings.Split(sources, ","))
		if err != nil {
			log.Fatalf("build vm sources: %v", err)
		}
		ciCollector = &cloudres.Collector{Project: "ci", Registry: cloudRegistry, Provider: provider,
			OwnerDone: chain.CIOwnerDone(kubeClient), DeleteOff: true, NodeIPs: nodeIPs, ReleaseAttempts: 1}
		cfg.AllowedSources, cfg.Lease, cfg.Metrics = nodeIPs, ciJobTimeout+15*time.Minute, meters
		buildVMs, err = chain.NewBuildVMs(cfg, provider, cloudRegistry, ciCollector)
		if err != nil {
			log.Fatalf("build vms: %v", err)
		}
		ciCollector.Deleted = buildVMs.Deleted
	case "none":
		log.Printf("ci: this base has no build machines: a pull request's image-build builds nothing, and main's job images waits for one")
	default:
		log.Fatalf("CI_BUILD_MACHINES %q: want hetzner, local or none", machines)
	}

	var temporal client.Client
	if err := bootRetry("temporal client", func() error {
		var err error
		temporal, err = client.Dial(client.Options{
			HostPort:  daemonURL("TEMPORAL_ADDRESS"),
			Namespace: env("TEMPORAL_NAMESPACE", "default"),
			// a dead frontend fails a connect in 5s instead of hanging it, and
			// an idle connection speaks keepalive so it cannot rot silently
			ConnectionOptions: client.ConnectionOptions{
				DialOptions: []grpc.DialOption{
					grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoff.DefaultConfig, MinConnectTimeout: 5 * time.Second}),
					grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}),
				},
			},
			Logger: tlog.NewStructuredLogger(slog.New(cancelQuiet{slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})})),
		})
		return err
	}, time.Sleep, time.Now, bootBy); err != nil {
		log.Fatalf("temporal client: %v", err)
	}
	defer temporal.Close()
	inner = factoryd.TemporalWorkflows{Client: temporal}
	gates.Signal = inner.SignalGate
	// a stop closes the activities' worker stop channel and cancels them
	// after the timeout: RunSession stops its worker gracefully within it
	// (the pod's 150 s termination grace covers it, plus the server's 5 s)
	// the boot's remaining credentials, read here so every one of them is
	// registered before the scrubber is built: it knows every secret value
	// factoryd loads, not a subset
	intakeToken := secrets["INTAKE_TOKEN"]
	webhookSecret := secrets["FORGEJO_WEBHOOK_SECRET"]
	signozWebhookPassword := secrets["SIGNOZ_WEBHOOK_PASSWORD"]
	consoleClientSecret := secrets["CONSOLE_CLIENT_SECRET"]
	consoleSessionKey := secrets["CONSOLE_SESSION_KEY"]
	// the mirror tokens are sealed under the session key, as the console's
	// OAuth tokens are (roadmap 273)
	store.SetSealKey([]byte(consoleSessionKey))
	registryReadToken := secrets["REGISTRY_READ_TOKEN"]
	telegramKey := secrets["TELEGRAM_BOT_KEY"]
	discordSecret, discordToken := secrets["DISCORD_CLIENT_SECRET"], secrets["DISCORD_BOT_TOKEN"]
	docsToken := secrets["FORGEJO_DOCS_TOKEN"]
	scrub := redact.New(bootSecrets...)
	runner.Scrub = scrub
	placer := &factoryd.Placer{Kube: kubeClient, Repos: chain.CIReposOf(store), Need: runner.TrackNeed, Namespace: runner.SessionNamespace,
		Cards: store.RoomWaiters, Jobs: ciQueue.RoomWaits, Pauses: store}
	runner.Placer = placer
	workflows.Placer = placer
	signer := openBao("factoryd-images")
	mainPriority := os.Getenv("CI_MAIN_PRIORITY_CLASS")
	registrar := newRegistrar(projectsStore, forgejo, kubeClient, func() policy.Tree { return policyLoader.Current().Tree }, webhookSecret)
	storeAccounts := &chain.RunAccounts{Forgejo: forgejo, OpenBao: openBao("factoryd"), Kube: kubeClient, Scrub: scrub}
	ciSpawner, err := chain.NewCISpawner(chain.CIConfig{
		FactoryNamespace: kubeClient.Namespace(),
		Repos:            chain.CIReposOf(store),
		RunnerImage:      mustEnv("CI_RUNNER_IMAGE"),
		PullSecret:       env("PULL_SECRET", "forgejo-registry"),
		GitBaseURL:       gitBase,
		Infra:            configSource,
		InfraCI: func() *policy.CIConfig {
			_, p, _ := policyLoader.Current().ProjectOf(configRepo.String())
			return p.CI
		},
		ProjectsUser:   projectsUser(),
		OpenBao:        openBao("factoryd"),
		Signer:         signer,
		StagingSecrets: registrar.StagingSecrets,
		Accounts:       storeAccounts,
		RegistryHost:   registryHost,
		MaxConcurrent:  envInt("CI_MAX_CONCURRENT", 8),
		JobTimeout:     ciJobTimeout,
		Queue:          ciQueue,
		Cluster:        store,
		Kernel:         signoz,
		Scrub:          scrub,
		Placer:         placer,
		Freed:          func(ctx context.Context) { factoryd.PullRoom(ctx, store, workflows, store.RoomWaiters) },
		PriorityClass:  os.Getenv("CI_PRIORITY_CLASS"),
		MainPriority:   mainPriority,
	}, forgejo, kubeClient, buildVMs)
	if err != nil {
		log.Fatalf("ci spawner: %v", err)
	}
	// the scheduled jobs: a routine's run, the moves of the update cards, the
	// canary and the copy of a head's build inputs; the rest of their
	// wiring is set below, before the worker starts
	jobs := &upkeep.Jobs{Store: store, Forgejo: forgejo, Timeline: runner.Timeline(), Policy: policyLoader.Current, Workflows: &workflows,
		GitBaseURL: gitBase, TaskImage: runner.TaskImage, ConfigRepo: configRepo}

	webhookIntake := &intake.Intake{
		Store: store, Forgejo: forgejo, Workflows: workflows, BotUser: forgejo.BotUser,
		Secret: webhookSecret, Policy: func() policy.Tree { return policyLoader.Current().Tree }, Projects: store, Metrics: meters,
		Timeline: runner.Timeline(), CloseMerged: runner.CloseMerged, ProjectsUser: projectsUser(), Filings: store, Scrub: scrub,
		MergeReceipt: runner.RecordMergeReceiptAndComment,
	}
	runner.Writes = webhookIntake.Writes
	// the factory's own project deploys into factoryd's namespace: its CI
	// runs and its rolls are watched, its writers reach the console's
	// factory-level pages
	var own kernel.Project
	var ok bool
	if err := bootRetry("own project", func() error {
		var err error
		own, ok, err = projects.OwnProject(context.Background(), store, kubeClient.Namespace())
		return err
	}, time.Sleep, time.Now, bootBy); err != nil || !ok {
		log.Fatalf("no project file lists factoryd's namespace %s (%v)", kubeClient.Namespace(), err)
	}
	store.SelfRepository = own.Repository

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	activitySpans := &metrics.ActivitySpans{Tracer: otelProviders.Tracer.Tracer("factoryd")}
	taskWorker := &restartWorker{ctx: ctx, build: func() worker.Worker {
		opts := workerOptions(scrub, gates, openActivities, activitySpans)
		opts.BackgroundActivityContext = begin.Context(context.Background())
		w := worker.New(temporal, factoryd.TaskQueue, opts)
		w.RegisterWorkflowWithOptions(taskflow.TaskWorkflow{Config: runner.WorkflowConfig}.Run,
			workflow.RegisterOptions{Name: "TaskWorkflow"})
		runner.RegisterActivities(w)
		upkeep.Register(w, jobs)
		return w
	}}
	schemas, err := policy.Schemas()
	if err != nil {
		log.Fatalf("schemas: %v", err)
	}
	schemaCopier := &projects.SchemaCopier{Forgejo: forgejo, Config: configSource, Build: policy.SchemaContentHash(schemas),
		Commit: commit, Code: own.Repo(),
		Store: store, Workflows: workflows, Timeline: runner.Timeline(), Budget: policyLoader.Budget, Cards: webhookIntake}
	begin.Loop(ctx, func(ctx context.Context) {
		if err := schemaCopier.SyncOnce(ctx, 3, time.Minute); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("schema copies: %v", err)
		}
	})
	begin.Do(func() { runner.BootSweep(ctx) })
	begin.Do(func() { runner.ResumeRungs(begin.Context(ctx), store) })
	registrar.Cards, registrar.Infra = projectsStore, configSource
	// a Sync from GitHub files its card through Tasks, as the template pass
	// files its cards through Cards
	registrar.Tasks = projectsStore
	registrar.Workflows, registrar.Timeline = workflows, runner.Timeline()
	webhookIntake.MainPushed, webhookIntake.PullMerged = registrar.MainPushed, registrar.PullMerged
	// the routines' clocks are Temporal schedules, their merge counters and
	// runs store rows (roadmap 267)
	upkeepStore := &upkeep.Store{PGStore: store}
	routines := &upkeep.Routines{Store: upkeepStore, Events: upkeepStore, Current: policyLoader.Current,
		Schedules: upkeep.TemporalSchedules{Client: temporal}, Workflows: workflows, Now: time.Now}
	registrar.PushRoutines, registrar.ReadyRoutines = routines.MainPushed, routines.ProjectReady
	// a routine's run files its card and records the run in the store, and
	// pokes through its routine_ran event and the Poker; policy.yaml's
	// template pass runs the registrar's pass
	jobs.Routines, jobs.TemplatePass = upkeepStore, registrar.TemplateUpdates
	jobs.Seen = upkeep.SeenVersions{DB: store.DB()}
	// SigNoz's webhook channel factoryd (the signoz-objects job creates it),
	// and the alerts of the factory projects' Kustomizations (roadmap 259)
	alertIntake := &intake.AlertIntake{User: "signoz", Password: signozWebhookPassword,
		Namespaces: kubeClient, Projects: store, Store: store, Forgejo: forgejo, Workflows: workflows, Timeline: runner.Timeline(), Budget: policyLoader.Budget,
		Kube: kubeClient, Namespace: kubeClient.Namespace(), Health: kubeClient, Jobs: kubeClient, Claims: kubeClient,
		// a signal card's filing pins the deployed build's commit as its
		// reproduction base (roadmap 194), from the rolls this factoryd
		// records of its own Deployments
		Rolls:     store,
		LinkHosts: func() []string { return policyLoader.Current().Document.LinkHosts },
		Flux:      kubeClient, SigNoz: signoz, Spans: signoz, Metrics: meters}
	registrar.FluxAlerts, registrar.GoneAlerts = alertIntake.FluxPass, alertIntake.ProjectPass
	// runner pods that do not start raise their causes as alerts
	ciSpawner.RaiseStarts(alertIntake.RunnerPass)
	storeAccounts.Raise = alertIntake.AccountPass
	begin.Loop(ctx, func(ctx context.Context) {
		registrar.ReconcileLoop(ctx, func() int64 { return policyLoader.Current().ID }, time.Minute, time.Hour)
	})
	// the store's images, read with a read:package token that can overwrite
	// no tag: main CI's for the roller, the projects' for the imager
	imageRegistry := rollRegistry(forgejo.BaseURL, registryReadToken)
	// what a pushed head adds to the build inputs, and the files of a project's
	// image, reach the store before a check or a build reads them, copied by a
	// pod of their own in the CI runner image: factoryd reaches no upstream
	upstream := &upkeep.UpstreamPod{Kube: kubeClient, Forgejo: forgejo, OpenBao: registrar.OpenBao, Accounts: storeAccounts, Namespace: kubeClient.Namespace(),
		PullSecret: env("PULL_SECRET", "forgejo-registry"), RunnerImage: mustEnv("CI_RUNNER_IMAGE"), WorkerImage: workerImage, Commit: commit,
		StoreHost: registryHost, Scrub: runner.Scrub, Begin: placer.Begin, MainPriority: mainPriority}
	// the projects' sandbox images: factory-ci's registrar token dispatches
	// the trusted builder, the bot pins them through the infra repository,
	// a pod runs one only with the images key's signature, and each pass
	// wakes the cards parked on an image; the site admin's login deletes
	// the builds no pin keeps
	imager := &upkeep.Imager{Forgejo: forgejo, Config: configSource, Policy: policyLoader.Current, Store: upkeepStore,
		Registry: imageRegistry, Keys: signingKeys(signer, openbao.ProjectImagesKey), Copy: upstream.Copy, Base: sandboxBase,
		Builder: own.Repo(), BuildToken: forgejo.Access(own).Actions, Ladder: ladder.Aliases(), Now: time.Now, Workflows: workflows,
		Timeline: runner.Timeline(), OpenBao: registrar.OpenBao}
	runner.VerifyImage = imager.VerifyPin
	jobs.Upstream, jobs.Code, jobs.Config, jobs.DocsToken = upstream, own.Repo(), configSource, docsToken
	jobs.Health = codehealth.NewStore(store.DB())
	rollout := &factoryd.RolloutChecks{Alerts: store}
	runner.Rollout = rollout
	runner.WakePass = passes.Wake
	jobs.Parts = &upkeep.PartDeps{Rollout: rollout, Pauses: store, Busy: placer.Busy, Kube: kubeClient, Namespace: kubeClient.Namespace()}
	// BootSweep took every copy namespace: the tokens of those runs go now
	begin.Do(func() { upstream.Sweep(ctx, true) })
	ciSpawner.SweepEachPass(func(ctx context.Context) { upstream.Sweep(ctx, false) })
	begin.Loop(ctx, func(ctx context.Context) { imager.Run(ctx, time.Minute) })
	// a plan is named when its first revision files; the open plans this
	// build inherits are named once now, off the startup path
	runner.Namer = &factoryd.Namer{Store: store, Model: supervisorModel(gatewayURL, gatewayToken, timeline), Current: policyLoader.Current}
	begin.Loop(ctx, func(ctx context.Context) {
		sweepCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		runner.Namer.NameOpenPlans(sweepCtx)
	})
	// set before the worker runs Act
	freezeCards := &freeze.FreezeCard{Store: &freeze.Store{PGStore: store}, Forgejo: forgejo, Current: policyLoader.Current, Timeline: runner.Timeline(), Metrics: meters,
		Signal: func(ctx context.Context, taskID string) error {
			return inner.SignalRunning(ctx, taskID, stepnames.SignalProviderRetry)
		}}
	retrySwitch := &freeze.RetrySwitch{Freeze: freezeCards, GatewayURL: gatewayURL, Token: gatewayToken}
	runner.RetryFreeze = retrySwitch.RetryFreeze
	begin.Do(func() {
		if err := taskWorker.Start(); err != nil {
			log.Fatalf("temporal worker: %v", err)
		}
	})
	begin.Loop(ctx, func(ctx context.Context) { routines.Loop(ctx, 10*time.Second) })
	releases := &roll.ReleaseKeeper{Store: store, Forgejo: forgejo, Timeline: runner.Timeline(), Own: own.Repo(), Now: time.Now}
	runner.DeployNow = releases.DeployNow
	monitor := &monitor.Monitor{Store: store, Runner: runner, Forgejo: forgejo, Policy: func() policy.Tree { return policyLoader.Current().Tree }, Now: time.Now}
	// the minute passes, each on its own goroutine under its bound: a pass
	// that hangs is flagged and holds none of the others
	passes.Run(ctx, "heal", time.Minute, 4*time.Minute, func(ctx context.Context) error {
		intake.HealPass(ctx, store, workflows, webhookIntake, completion, inner.Completed, runner)
		runner.StoreMissedOffers(ctx)
		return nil
	})
	// a node's canary, which the job node-update asks for
	passes.Run(ctx, "canary", time.Minute, 2*time.Minute, jobs.CanaryPass)
	{
		nudged := map[string]time.Time{} // the stale sweep's memory of its signals, task id to when
		passes.Run(ctx, "stale", time.Minute, 2*time.Minute, func(ctx context.Context) error {
			factoryd.StaleSweep(ctx, store, workflows, objects, inner.Alive, nudged)
			return nil
		})
	}
	passes.Run(ctx, factoryd.PassCriteria, time.Minute, 4*time.Minute, func(ctx context.Context) error {
		runner.CriteriaPass(ctx)
		return nil
	})
	passes.RunLive(ctx, "delta", time.Minute, runner.DeltaPassBound, func(ctx context.Context) error {
		runner.DeltaPass(ctx)
		return nil
	})
	passes.Run(ctx, factoryd.PassCriteriaGate, time.Minute, factoryd.CriteriaGatePassBound, func(ctx context.Context) error {
		runner.CriteriaGatePass(ctx)
		return nil
	})
	passes.Run(ctx, "revert_pause", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		runner.RevertPausePass(ctx)
		return nil
	})
	passes.Run(ctx, "stage_branches", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		runner.StageBranchPass(ctx)
		return nil
	})
	passes.Run(ctx, "impasse", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		runner.ImpassePass(ctx)
		runner.ReplanPass(ctx)
		return nil
	})
	passes.Run(ctx, "releases", time.Minute, 4*time.Minute, releases.Pass)
	passes.Run(ctx, "monitor_sweep", time.Minute, 4*time.Minute, monitor.Sweep)
	passes.Run(ctx, "case_wake", 5*time.Second, 4*time.Minute, monitor.WakeCases)
	passes.Run(ctx, "case_retake", time.Minute, 4*time.Minute, monitor.Retake)
	passes.Run(ctx, "upstream_copy", time.Minute, 30*time.Minute, jobs.CopyUpstreamHeads)
	jobs.RaiseCopy = alertIntake.CopyPass
	passes.Run(ctx, "upstream_main", time.Minute, 30*time.Minute, jobs.CopyMain)
	passes.Run(ctx, "branch_sweep", time.Hour, 10*time.Minute, func(ctx context.Context) error {
		return runner.SweepBranches(ctx, time.Now())
	})
	// SigNoz's rules evaluate every minute, so its list changes no
	// faster: a sweep a minute heals a lost resolve before a card's
	// first model call or a promotion's check reads the row
	passes.Run(ctx, "signoz", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		return alertIntake.SweepSigNoz(ctx, time.Now())
	})
	passes.Run(ctx, "alert_clears", time.Minute, 2*time.Minute, alertIntake.ClearPass)
	passes.Run(ctx, "alert_repetition", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		return alertIntake.RepetitionPass(ctx, time.Now())
	})
	sweep := &kube.IncidentSweep{Store: store, Kube: kubeClient, Kernel: signoz}
	passes.Run(ctx, "platform_incidents", time.Minute, 2*time.Minute, sweep.Run)
	platformCard := &factoryd.PlatformCard{Store: store, Forgejo: forgejo, Repo: configRepo, Timeline: runner.Timeline(), Kube: kubeClient, Now: time.Now}
	passes.Run(ctx, "platform_card", time.Minute, 2*time.Minute, platformCard.Check)
	outageCards := &freeze.ProviderOutageCards{Store: &freeze.Store{PGStore: store}, Forgejo: forgejo, Timeline: runner.Timeline(), Policy: policyLoader.Current, Scrub: scrub, Metrics: meters, Now: time.Now}
	passes.Run(ctx, "provider_outage", time.Minute, 2*time.Minute, outageCards.Check)
	passes.Run(ctx, "event_alerts", time.Minute, 2*time.Minute, alertIntake.CloseGoneEvents)
	// a rollout not settled at its window's cap raises its own alert
	passes.Run(ctx, "rollout", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		return alertIntake.RolloutPass(ctx, time.Now())
	})
	begin.Loop(ctx, func(ctx context.Context) { completion.SettleLoop(ctx, time.Minute) })
	capWaits := &freeze.CapWaits{Store: store, Signal: func(ctx context.Context, taskID string) error {
		return inner.SignalRunning(ctx, taskID, stepnames.SignalPolicyLoaded)
	}}
	policyLoader.Wake = capWaits.Wake
	begin.Loop(ctx, func(ctx context.Context) { policyLoader.Watch(ctx, 30*time.Second) })
	begin.Loop(ctx, func(ctx context.Context) { projects.SweepLoop(ctx, projectsStore, time.Minute) })
	monthAlarm := &freeze.MonthAlarm{Store: &freeze.Store{PGStore: store}, Forgejo: forgejo, Repo: configRepo, Dir: configDir, Config: configSource, Current: policyLoader.Current,
		Timeline: runner.Timeline(), Metrics: meters, Scrub: scrub}
	begin.Loop(ctx, func(ctx context.Context) { monthAlarm.Loop(ctx, time.Minute) })
	begin.Loop(ctx, func(ctx context.Context) { freezeCards.Loop(ctx, time.Minute) })
	begin.Loop(ctx, func(ctx context.Context) { chatBudgetCards.Loop(ctx, time.Minute) })
	ciRuns := &chain.CIRuns{Forgejo: forgejo, Owner: own.Repo().Owner, Repo: own.Repo().Name, Token: forgejo.Access(own).Actions, Metrics: meters, Runs: store}
	begin.Loop(ctx, func(ctx context.Context) { ciRuns.Run(ctx) })
	rolls := &roll.RollWatcher{Forgejo: forgejo, Owner: own.Repo().Owner, Repo: own.Repo().Name, Branch: "main",
		Namespace: kubeClient.Namespace(), Kube: kubeClient, Store: store, Metrics: meters, Poll: 15 * time.Second, Timeout: 30 * time.Minute}
	begin.Loop(ctx, func(ctx context.Context) { rolls.Run(ctx) })
	// the roll as a factory task: main CI's images of a green
	// commit, read with a read:package token, open the roll's pull request
	log.Printf("roller: reads main CI's images as %s (read:package)", imageRegistry.User)
	roller := &roll.Roller{Forgejo: forgejo, Store: store, Workflows: workflows, Timeline: runner.Timeline(), Repo: own.Repo(), Token: forgejo.Access(own).Actions, Budget: policyLoader.Budget, Poll: 15 * time.Second,
		LinkHosts: func() []string { return policyLoader.Current().Document.LinkHosts },
		Registry:  imageRegistry, SigningKeys: signingKeys(signer, openbao.FactoryImagesKey), Flux: kubeClient, Kube: kubeClient, Namespace: kubeClient.Namespace()}
	redMain := &roll.MainFix{Forgejo: forgejo, Store: store, Workflows: workflows, Timeline: runner.Timeline(), Policy: policyLoader.Current, Scrub: scrub}
	runner.RepairMain = redMain.RepairMain
	begin.Loop(ctx, func(ctx context.Context) { roller.Run(ctx) })
	chainPoller := newChainPoller(forgejo, store, policyLoader.Current, workflows, runner.Timeline(), own.Repo(), runner.EndCovered, redMain)
	chainPoller.Rollout = rollout
	if err := chainPoller.RegisterPollAge(meters.Meter); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	jobs.Parts.Chain = chainPoller
	webhookIntake.Nudge = chainPoller.Nudge
	// the factory's own dependency health (roadmap 299): the provider seam
	// is the control-plane probe alone, so a cloud switch stays one value
	depStates := &dephealth.Store{DB: store.DB()}
	var controlPlane dephealth.ControlPlane
	switch env("FACTORY_PROVIDER", "hetzner") {
	case "hetzner":
		controlPlane = hetznerCI
	default:
		log.Fatalf("FACTORY_PROVIDER %q: no control-plane probe", env("FACTORY_PROVIDER", "hetzner"))
	}
	depProber := &dephealth.Prober{Store: depStates, Objects: objects, Control: controlPlane,
		Forgejo: forgejo, Owner: own.Repo().Owner, RepoName: own.Repo().Name, Branch: "main",
		PG: store.Ping, OpenBao: dephealth.OpenBaoUnsealed(daemonURL("OPENBAO_URL"), nil),
		Temporal: func(ctx context.Context) error {
			_, err := temporal.CheckHealth(ctx, &client.CheckHealthRequest{})
			return err
		},
		Interval: envDuration("DEPENDENCY_HEALTH_INTERVAL", time.Minute)}
	rollout.Probe = depProber.Check
	begin.Loop(ctx, func(ctx context.Context) { chainPoller.Run(ctx) })
	begin.Loop(ctx, func(ctx context.Context) { depProber.Run(ctx) })
	revertPass := &roll.RevertPass{Book: store, Forgejo: forgejo, Workflows: workflows, Timeline: runner.Timeline(), Metrics: meters, Now: time.Now}
	begin.Loop(ctx, func(ctx context.Context) { revertPass.Loop(ctx) })
	if ciCollector != nil {
		begin.Loop(ctx, func(ctx context.Context) { ciCollector.Run(ctx) })
	}
	begin.Loop(ctx, func(ctx context.Context) { runner.LeaseLoop(ctx, 10*time.Second) })

	mux := http.NewServeMux()
	mux.Handle("/", health.Handler("factoryd", version))
	mux.Handle("GET /versionz", health.Version(version))
	mux.HandleFunc("GET /readyz", readyz(store.Ping, begin, passes.Ages))
	mux.Handle("POST /webhooks/forgejo", webhookIntake)
	mux.Handle("POST /webhooks/signoz", alertIntake)
	operator := &factoryd.OperatorModel{GatewayURL: gatewayURL, Token: gatewayToken}
	runner.Vision = operator
	bearers := map[factoryd.Bearer]string{factoryd.BearerIntake: intakeToken, factoryd.BearerGateway: gatewayToken}
	for _, route := range append(append(factoryd.Routes(runner, store, kubeClient, operator), intake.Routes(store, kubeClient)...), registrar.DeployRoute(kubeClient)) {
		h := route.Handler
		if token, ok := bearers[route.Bearer]; ok {
			h = requireBearer(token, h.ServeHTTP)
		}
		mux.Handle(route.Pattern, h)
	}

	server := &http.Server{
		Addr:              *addr,
		Handler:           answersHeld(begin, telemetry.Handler(otelProviders.Tracer, "factoryd", mux)),
		ReadHeaderTimeout: 10 * time.Second,
	}
	// the console is the only listener the edge gateway reaches; the
	// webhook and intake API above stay in-cluster

	// the messengers (roadmap 145): Telegram when its bot key is seated,
	// Discord when its application is; their routes ride the console's
	// public host
	publicURL := daemonURL("CONSOLE_PUBLIC_URL")
	lists := consoleWriters(store, forgejo.Writers, kubeClient.Namespace(), time.Now)
	var messengers *console.Messengers
	var telegram *messenger.Telegram
	var discord *messenger.Discord
	if key := telegramKey; key != "" {
		telegram = &messenger.Telegram{Token: key, PublicURL: publicURL, Store: messengerStore}
		begin.Do(func() {
			if err := telegram.Boot(ctx, publicURL); err != nil {
				log.Printf("messengers: telegram boot: %v", err)
			}
		})
		messengers = &console.Messengers{Secret: messenger.TelegramSecret(key), Update: telegram.Update,
			Store: messengerStore, TelegramName: telegram.Name}
	}
	if id, secret, token := env("DISCORD_CLIENT_ID", ""), discordSecret, discordToken; id != "" || secret != "" || token != "" {
		if id == "" || secret == "" || token == "" {
			log.Print("messengers: discord needs DISCORD_CLIENT_ID, DISCORD_CLIENT_SECRET and DISCORD_BOT_TOKEN together")
		} else {
			if messengers == nil {
				messengers = &console.Messengers{Store: messengerStore}
			}
			discord = &messenger.Discord{ClientID: id, ClientSecret: secret, BotToken: token,
				PublicURL: publicURL, Store: messengerStore}
			messengers.Discord = &console.DiscordConnect{AuthorizeURL: discord.AuthorizeURL, Connect: discord.Connect}
		}
	}
	if telegram != nil || discord != nil {
		sender := &messenger.Sender{Store: messengerStore, Telegram: telegram, Discord: discord, PublicURL: publicURL, Writes: webhookIntake.Writes}
		begin.Loop(ctx, func(ctx context.Context) { sender.Loop(ctx, 5*time.Second) })
	} else {
		// no venue configured: the panel still shows, naming what is
		// missing, instead of the console dropping it outright
		messengers = &console.Messengers{Store: messengerStore}
	}
	consoleHandler, err := console.New(console.Config{
		Scrub:            scrub,
		PublicURL:        publicURL,
		Messengers:       messengers,
		ForgejoURL:       forgejo.BaseURL,
		ForgejoPublicURL: forgejo.PublicURL,
		ClientID:         mustEnv("CONSOLE_CLIENT_ID"),
		ClientSecret:     consoleClientSecret,
		SessionKey:       []byte(consoleSessionKey),
		Sessions:         store,
		Tasks:            store,
		Writers:          lists,
		Writes:           webhookIntake.Writes,
		Timelines:        objects,
		Policies:         store,
		Costs:            store,
		Receipts:         store,
		Dependencies:     depStates,
		PoolDrawn:        store.PoolDrawn,
		Approvals:        store,
		CheckMerge: func(ctx context.Context, taskID string, pin int64, approver string) error {
			_, err := factoryd.CheckMergeApproval(ctx, store, policyAt, pin, taskID, approver)
			return err
		},
		ApproveMerge: func(ctx context.Context, taskID string, pr int64, approver string) error {
			return factoryd.ApproveMerge(ctx, store, policyAt, workflows, taskID, pr, approver)
		},
		RerunChecks: func(ctx context.Context, taskID string, pr int64, by string) error {
			return factoryd.RerunFactoryChecks(ctx, store, workflows, taskID, pr, by)
		},
		CloseFactoryPR: func(ctx context.Context, taskID string, pr int64, by, words string) error {
			return factoryd.CloseFactoryPR(ctx, store, workflows, taskID, pr, by, words)
		},
		CloseCard:         webhookIntake.CloseCard,
		RecordCloseAnswer: webhookIntake.RecordCloseAnswer,
		DropCloseAnswer:   webhookIntake.DropCloseAnswer,
		Replan: func(ctx context.Context, taskID, by, comment string, offMain bool) (string, error) {
			return runner.Replan(ctx, taskID, factoryd.ReplanAsk{By: by, Comment: comment, OffMain: offMain})
		},
		StageEnd:   runner.StageEnd,
		Hold:       releases.Hold,
		MainCommit: releases.MainCommit,
		DeployNow:  releases.DeployNow,
		Act:        runner.Act,
		RoomFacts:  runner.RoomFacts,
		AnswerPlan: func(ctx context.Context, taskID string, revision, idx int, decision, answer, by string) error {
			return factoryd.AnswerPlan(ctx, store, workflows, taskID, revision, idx, decision, answer, by)
		},
		AnswerPlanQuestions: func(ctx context.Context, taskID string, revision int, answers []factoryd.PlanAnswer, by string) error {
			return factoryd.AnswerPlanQuestions(ctx, store, workflows, taskID, revision, answers, by)
		},
		AnswerLabel: runner.AnswerLabel,
		DecideHoldout: func(ctx context.Context, taskID string, round, idx int, verb, reason string, human bool) error {
			return factoryd.DecideHoldout(ctx, store, taskID, round, idx, verb, reason, human)
		},
		GrantCriteria: func(ctx context.Context, id, by string, approval int64) (int, error) {
			return factoryd.GrantCriteria(ctx, store, id, by, approval)
		},
		DecideCriterion: func(ctx context.Context, id, cid, verdict, by, reason string) error {
			return factoryd.DecideCriterion(ctx, store, id, cid, verdict, by, reason)
		},
		CheckClosePlan: func(ctx context.Context, id, by, note string, approver bool) error {
			return runner.CheckClosePlan(ctx, id, by, note, approver)
		},
		CloseHeldPlan: func(ctx context.Context, id, by, note string, approver bool) (int, string, bool, error) {
			return runner.CloseHeldPlan(ctx, id, by, note, approver)
		},
		ConfirmDeliveredCriteria: func(ctx context.Context, id, by, line string) (int, error) {
			return factoryd.ConfirmDeliveredCriteria(ctx, store, id, by, line)
		},
		RetryCard: func(ctx context.Context, taskID, by string) (int64, error) {
			return runner.RetryCard(ctx, taskID, by)
		},
		RequestImage: runner.RequestImage,
		GoCard:       runner.Go,
		Resources:    cloudres.AgentStore(store.CloudResources()),
		Jobs:         kube.ClusterJobs{Kube: kubeClient},
		Caps:         store,
		WakeCapWaits: capWaits.Wake,
		Backstop:     litellm.ProxyBudget,
		Alerts:       store,
		DeploymentHealth: func(ctx context.Context, p kernel.Project, deployment, namespace string) (string, error) {
			return factoryd.DeploymentHealthText(ctx, kubeClient, p, deployment, namespace, time.Now())
		},
		ClusterFacts: func(ctx context.Context, taskID, sessionID string, since, until time.Time, hideCommand bool) (string, error) {
			return factoryd.ClusterFactsReader{Store: store, Live: store, Kube: kubeClient}.Text(ctx, taskID, sessionID, since, until, time.Now(), hideCommand)
		},
		Inspect: func(ctx context.Context, p kernel.Project, command string) (string, error) {
			p.Namespaces = kernel.GateNamespaces(policyLoader.Current().Tree, p.GateName())
			return factoryd.Inspect(ctx, kubeClient, p, registrar.GateImage, registrar.PullSecret, factoryd.InspectCallerConsole, command, scrub.String)
		},
		Projects:             store,
		Events:               store,
		Figures:              store,
		CodeStats:            codehealth.NewStore(store.DB()),
		Bus:                  eventBus,
		ConfigRepo:           forgejo.PublicURL + "/" + configRepo.String(),
		ConfigDir:            configDir,
		InfraRepo:            configRepo,
		InfraToken:           forgejo.Seeded[policy.SecretConfig],
		ChatToken:            func(p kernel.Project) string { return forgejo.Access(p).Chat },
		FileChatBudgetCard:   chatBudgetCards.File,
		CheckChatBudgetCards: chatBudgetCards.Check,
		DocsToken:            docsToken,
		ApproveInfra: func(ctx context.Context, number int64, head, body string) error {
			return forgejo.ApproveOwn(ctx, configRepo, number, head, body)
		},
		CheckProject: func(ctx context.Context, name string, file []byte) ([]string, error) {
			return checkProject(ctx, configSource, name, file, ladder.Aliases())
		},
		CheckChange: func(ctx context.Context, changes map[string][]byte) ([]string, error) {
			return checkChange(ctx, configSource, changes, ladder.Aliases())
		},
		PolicyReload: policyLoader.Load,
		MainExists: func(ctx context.Context, repo kernel.Repo) (bool, error) {
			return forgejo.ProjectBranchExists(ctx, repo, "main")
		},
		ReconcileError: registrar.ReconcileError,
		Kustomization:  kubeClient.KustomizationState,
		Metrics:        meters,
		Steer:          runner.MessageSession,
		KeepMessage:    runner.KeepMessage,
		SessionBriefs:  store.SessionBriefs,
		CardDigest:     runner.CardDigest,
		CardStep:       runner.CardStep,
		BoardDigest:    runner.BoardDigest,
		OpenCasesOf:    store.OpenCasesOf,
		CasesOf:        store.CasesOf,
		CaseDesk:       store.CaseDesk,
		CaseSteps:      store.CaseSteps,
		CaseByID:       store.CaseByID,
		RungTwoChoices: runner.RungTwoChoices,
		NewestAskCase:  store.NewestAskCase,
		GateReserve:    func() float64 { return policyLoader.Current().Document.Limits.GateReserve() },
		Chat:           messengerStore,
		ChatTokens:     store,
		Notes:          store,
		Escalate: func(ctx context.Context, repository string, q cases.HumanQuestion, by, about string) (int64, error) {
			repo, err := kernel.SplitRepo(repository)
			if err != nil {
				return 0, err
			}
			if ctx, err = factoryd.WithBriefDocs(ctx, policyLoader.Current().Tree, repository); err != nil {
				return 0, err
			}
			var facts map[string]any
			if about != "" {
				facts = map[string]any{factoryd.FactAbout: about}
			}
			t, err := factoryd.EscalateToHumanWith(ctx, store, forgejo, repo, q, by, kernel.Task{Source: kernel.SourceChat}, facts)
			return t.IssueNumber, err
		},
		AttachAnalysis:     messengerStore.AttachAnalysis,
		HandUpRung2:        runner.HandUpRung2,
		OpenWakeReply:      runner.OpenWakeReply,
		ReadWakeReply:      runner.ReadWakeReply,
		WakeReplyRead:      runner.WakeReplyRead,
		WakeReplyFirstRead: runner.WakeReplyFirstRead,
		OpenWakeReads:      func(ctx context.Context) ([]cases.Case, error) { return runner.OpenWakeReads(ctx, store) },
		RefusedRung2:       runner.RefusedRung2,
		ProviderWait:       runner.WaitOnProvider,
		AddStepCost:        store.AddRungCost,
		Operator:           operator,
		Facts:              runner,
		Web:                &factoryd.WebTools{GatewayURL: gatewayURL, Token: gatewayToken},
		Mirrors: struct {
			*factoryd.PGStore
			*forge.Forgejo
		}{store, forgejo},
		GitHubSync: registrar.GitHubSync,
		Routines:   routines,
		// the projects token registration keeps the repositories with, which
		// may add a collaborator where the approver's own token may not
		AddCollaborator:    forgejo.AddProjectCollaborator,
		SetIssueDependency: forgejo.SetIssueDependency,
		DismissStall:       store.DismissChainStall,
		HoldCard:           runner.HoldCard,
		ReleaseCardHold:    runner.ReleaseCardHold,
		RetryRoll: func(ctx context.Context, card kernel.Task) error {
			return roll.RetryRoll(ctx, store, forgejo, card)
		},
	})
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	// the wakes and reads a stopped factoryd left unfinished start from their
	// own rows again, before the Waker's first pass
	resumeWakes := func(ctx context.Context) {
		if n, err := messengerStore.DropQueuedWakes(ctx); err != nil {
			log.Printf("wake: the queued wakes a restart left: %v", err)
		} else if n > 0 {
			log.Printf("wake: %d queued wake rows of the previous factoryd dropped; the Waker sends them again", n)
		}
		consoleHandler.ResumeReads(ctx)
	}
	begin.Do(func() { resumeWakes(begin.Context(ctx)) })
	begin.Loop(ctx, func(ctx context.Context) {
		(&messenger.Poker{Store: messengerStore, Current: policyLoader.Current, Line: consoleHandler}).Loop(ctx, 5*time.Second)
	})
	// the monitor: every board event recomputes its card's flags at once,
	// and a flag new for its state opens a case
	begin.Loop(ctx, func(ctx context.Context) { monitor.Loop(ctx, 5*time.Second) })
	// the wake: an ask the project agent did not file wakes one turn of
	// its own on the venue human's inbox; a queue under its refill mark
	// pulls the roadmap
	begin.Loop(ctx, func(ctx context.Context) {
		waker := &messenger.Waker{Store: messengerStore, Current: policyLoader.Current, Start: consoleHandler,
			RoadmapHead: consoleHandler.RoadmapHead, Statement: func(ctx context.Context, id int64) (string, error) { return runner.RungTwoStatement(ctx, id, store) }, Board: runner.BoardText, Choices: runner.RungTwoChoices}
		waker.Loop(ctx, 5*time.Second)
		waker.Drain()
	})
	// the text of each card that needs a human: one model call each, a pass
	// after the card asks, so filing never waits on the editor
	begin.Loop(ctx, func(ctx context.Context) {
		(&digest.CardEditor{Store: &digest.Store{PGStore: store}, Current: policyLoader.Current, Model: supervisorModel(gatewayURL, gatewayToken, timeline),
			CardDigest: runner.CardDigest, Scrub: runner.Scrub}).Loop(ctx, 5*time.Second)
	})
	consoleServer := &http.Server{
		Addr:              *consoleAddr,
		Handler:           answersHeld(begin, telemetry.Handler(otelProviders.Tracer, "factoryd", consoleHandler)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	consoleServer.RegisterOnShutdown(consoleHandler.EndStreams)
	go func() {
		log.Printf("console listening on %s", *consoleAddr)
		if err := consoleServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("console: %v", err)
		}
	}()
	go func() {
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	log.Printf("factoryd %s is ready on %s and waits for the previous factoryd to release the work lock", version, *addr)
	lock, err := metrics.AcquireWorkLock(ctx, store.DB(), 2*time.Second, func() {
		log.Printf("factoryd: another factoryd holds the work lock; its sessions end first, then this one starts its work")
	})
	if err != nil {
		log.Printf("factoryd: stopped before its work started: %v", err)
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		consoleServer.Shutdown(shutdown) // #nosec G104 -- the process exits right after
		server.Shutdown(shutdown)        // #nosec G104 -- as above
		return
	}
	// the spawner holds spawning while it runs, so a stop can wait for its end
	var spawning sync.Mutex
	begin.Loop(ctx, func(ctx context.Context) {
		spawning.Lock()
		defer spawning.Unlock()
		ciSpawner.Run(ctx)
	})
	begin.Open()
	log.Printf("factoryd %s holds the work lock and started its work", version)
	go func() {
		// the pause ends what runs under the lock. The loops, the requests in
		// flight, the chat turns and the rung 1 conversations end at once;
		// the Temporal worker's sessions detach from pods that run on, and its
		// other activities have WorkerStopTimeout to return
		pause := func() {
			var ended sync.WaitGroup
			ended.Go(begin.Pause)
			ended.Go(taskWorker.Stop)
			ended.Wait()
			runner.WaitRungs()
		}
		// what a pause ended starts from its rows, before anything new can
		// write the same rows
		resume := func() error {
			ctx := begin.Context(ctx)
			runner.ResumeRungs(ctx, store)
			resumeWakes(ctx)
			if err := taskWorker.Start(); err != nil {
				pause()
				return fmt.Errorf("temporal worker: %w", err)
			}
			begin.Open()
			return nil
		}
		if err := lock.Keep(ctx, 2*time.Second, bootWait, pause, resume); err != nil {
			log.Fatalf("factoryd: %v; the work stops here", err)
		}
	}()
	runShutdown(ctx, &spawning, taskWorker, begin, runner, lock, consoleServer, server)
}

// restartWorker is the Temporal worker, built anew at each start: the SDK
// starts none twice. Once ctx has ended no start does anything.
type restartWorker struct {
	ctx   context.Context
	build func() worker.Worker
	mu    sync.Mutex
	w     worker.Worker
}

func (r *restartWorker) Start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return nil
	}
	r.w = r.build()
	return r.w.Start()
}

func (r *restartWorker) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w != nil {
		r.w.Stop()
	}
}

// workerStopper is the temporal worker's shutdown slice: what runShutdown
// needs of it; worker.Worker satisfies it.
type workerStopper interface {
	Stop()
}

// workEnder is the work's shutdown slice; *metrics.WorkStarts.
type workEnder interface {
	End(wait time.Duration)
}

// workEndWait bounds the wait for the loops to return once ended.
const workEndWait = 5 * time.Second

// rungStopper is the rung conversations' shutdown slice; *factoryd.Runner.
type rungStopper interface {
	StopRungs(wait time.Duration)
}

// rungStopWait bounds the wait for the rung conversations to return once
// ended: the work lock's release waits no longer.
const rungStopWait = 5 * time.Second

// workReleaser is the work lock's shutdown slice; *factoryd.WorkLock.
type workReleaser interface {
	Release() error
}

// buildMachines is the provider of the base's build VMs, the sources
// their firewalls admit (the nodes' addresses, which the collector also
// refuses to touch) and their size. hetzner is the Hetzner CI project;
// local is the local base's agent, which answers the same API with one
// throwaway VM at a time on its own bridge, at no price.
func buildMachines(machines string, hetznerCI *hcloud.Client, secrets map[string]string) (*hcloud.Client, string, chain.BuildVMConfig) {
	if machines == "hetzner" {
		return hetznerCI, mustEnv("CI_BUILD_VM_SOURCES"),
			chain.BuildVMConfig{Max: envInt("CI_BUILD_VMS_MAX", 2), ServerType: env("CI_BUILD_VM_TYPE", "")}
	}
	token := secrets["CI_LOCAL_BUILD_MACHINES_TOKEN"]
	if token == "" {
		log.Fatal("CI_BUILD_MACHINES local: CI_LOCAL_BUILD_MACHINES_TOKEN is required")
	}
	agent := hcloud.New(token)
	agent.BaseURL = mustURL("CI_LOCAL_BUILD_MACHINES_URL")
	return agent, mustEnv("CI_LOCAL_BUILD_VM_SOURCES"),
		chain.BuildVMConfig{Max: 1, ServerType: "local", Locations: []string{"local"}}
}

// runShutdown waits for the process context to end (SIGTERM) and shuts
// the process down in this order: first it waits on spawning until the CI
// spawner's loop, whose context ended with it, has returned, so no
// provision or teardown of a build machine stops halfway; then the temporal worker stops gracefully (a
// running session pushes its work in progress and Temporal retries it on
// the next factoryd from its heartbeat); then the requests in flight and the
// chat turns end and no request is admitted, so no wake the next factoryd
// sends again still runs here; then the rung 1 conversations end,
// so none writes once the next factoryd runs their steps again; then the
// work lock goes to the next factoryd, whose pod waits for it, before the
// servers close and the process exits. A build machine outlives the stop:
// its job's runner pod runs on, and the next factoryd's collector ends the
// machine once the job is done, its lease ends, or the registry knows it
// not.
func runShutdown(ctx context.Context, spawning sync.Locker, taskWorker workerStopper, work workEnder, rungs rungStopper, lock workReleaser, consoleServer *http.Server, server *http.Server) {
	<-ctx.Done()
	log.Printf("factoryd: shutting down, stopping the ci spawner")
	spawning.Lock()
	taskWorker.Stop()
	work.End(workEndWait)
	rungs.StopRungs(rungStopWait)
	if err := lock.Release(); err != nil {
		log.Printf("factoryd: the work lock: %v; the next factoryd takes it when this connection ends", err)
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	consoleServer.Shutdown(shutdown) // #nosec G104 -- as below
	server.Shutdown(shutdown)        // #nosec G104 -- process exits right after; shutdown error is inconsequential
}

// consoleWriters are the console's writer lists: the writers of every
// project agents work on, by repository, and the factory's own code
// project, the one listing factoryd's namespace ns. A project whose
// writers cannot be read keeps its last list for up to five minutes, then
// is left out, its humans refused until it reads again; the own
// project's failure fails the lists, and the console serves its last ones
// for as long.
func consoleWriters(store interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}, writersOf func(context.Context, kernel.Project) ([]string, error), ns string, now func() time.Time) func(context.Context) (string, map[string][]string, error) {
	type listed struct {
		users []string
		at    time.Time
	}
	var mu sync.Mutex
	last := map[string]listed{}
	return func(ctx context.Context) (string, map[string][]string, error) {
		own, ok, err := projects.OwnProject(ctx, store, ns)
		if err != nil || !ok {
			return "", nil, errors.Join(fmt.Errorf("no project file lists namespace %s", ns), err)
		}
		ps, err := store.Projects(ctx)
		if err != nil {
			return "", nil, err
		}
		writers := map[string][]string{}
		for _, p := range ps {
			if !p.Coder() && p.Repository != own.Repository {
				continue
			}
			list, err := writersOf(ctx, p)
			mu.Lock()
			l, known := last[p.Repository]
			if err == nil {
				l, known = listed{list, now()}, true
				last[p.Repository] = l
			}
			mu.Unlock()
			switch {
			case err != nil && p.Repository == own.Repository:
				return "", nil, err
			case err != nil && (!known || now().Sub(l.at) >= 5*time.Minute):
				log.Printf("console: the writers of %s are left out: %v", p.Repository, err)
				continue
			case err != nil:
				log.Printf("console: the writers of %s: %v; serving the list of %s", p.Repository, err, l.at.UTC().Format(time.RFC3339))
			}
			writers[p.Repository] = l.users
		}
		return own.Repository, writers, nil
	}
}

// bootWait bounds the boot's whole wait for the cluster's answers: every
// retried step shares the one deadline, since nothing listens until the
// boot ends and the pod's startup probe (k8s/factoryd.yaml) kills a
// container that is not up in 650s. A node churn takes a dependency (the
// database, the configuration tree, Temporal's frontend) down for minutes,
// and an exit for that transient failure restart-looped factoryd and fired
// the restart alert, so the boot waits out a short outage instead of dying
// in it.
const bootWait = 10 * time.Minute

// bootStore opens the task store, waiting out an outage as bootRetry does.
func bootStore(ctx context.Context, dsn string, open func(context.Context, string) (*factoryd.PGStore, error),
	sleep func(time.Duration), now func() time.Time, by time.Time) (*factoryd.PGStore, error) {
	var s *factoryd.PGStore
	err := bootRetry("open task store", func() error {
		var err error
		s, err = open(ctx, dsn)
		return err
	}, sleep, now, by)
	return s, err
}

// bootRetry retries a boot step every 5s until by, the boot's one
// deadline, has passed, then the last error answers and main exits fatally
// as before. sleep and now are seams for the test.
func bootRetry(what string, try func() error, sleep func(time.Duration), now func() time.Time, by time.Time) error {
	return retry.Do(context.Background(), retry.Waits{By: by, First: 5 * time.Second, Most: 5 * time.Second, Now: now, Sleep: sleep}, func(err error) bool {
		log.Printf("%s: %v; retrying every 5s until %s", what, err, by.UTC().Format(time.RFC3339))
		return true
	}, try)
}

// answersHeld is what a factoryd whose work does not run answers besides
// its health. One that lost the work lock runs none until it holds the lock
// again, and the requests it had admitted end. One that waits for the previous factoryd is ready and runs no work yet, so a request it
// cannot serve is refused with the state and the time to try again. The
// pod must report itself ready, or Kubernetes never stops the old pod and
// the lock it waits for is never released, so the Service sends it its
// share of the requests for the overlap. A refused request is not lost: a
// webhook Forgejo does not send again is taken in by the heal pass, which
// runs every four minutes and reads every open issue no task holds
// (Intake.ResyncIssues) and the comments of a card (resyncComments), and
// the chain poller reads the runs. It is passed on to nobody, because a
// passed request could start work, a chat turn for one, before the
// previous factoryd ended its sessions.
// The gateway reads Retry-After as the word that no handler saw the
// request, and sends it again; no handler sets it.
func answersHeld(starts *metrics.WorkStarts, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" || r.URL.Path == "/versionz" {
			next.ServeHTTP(w, r)
			return
		}
		ctx, end, ok := starts.Admit(r.Context())
		if !ok {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "factoryd runs no work now: it is waiting for the previous factoryd to end its sessions, or for the database. Send the request again in a few seconds", http.StatusServiceUnavailable)
			return
		}
		defer end()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// readyz answers once the store does: ok, then each pass's age since its
// newest end as pass_<name>_age_s, so a human and the status line see a
// stuck pass. A factoryd whose work has not started says so and names no
// pass: none has run.
func readyz(ping func(context.Context) error, starts *metrics.WorkStarts, ages func(time.Time) map[string]time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := ping(r.Context()); err != nil {
			http.Error(w, "store unreachable: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		if !starts.Opened() {
			w.Write([]byte("ok\nwork_waiting 1\n")) // #nosec G104 -- best-effort response write
			return
		}
		passes := ages(time.Now())
		var b strings.Builder
		b.WriteString("ok\n")
		for _, name := range slices.Sorted(maps.Keys(passes)) {
			fmt.Fprintf(&b, "pass_%s_age_s %d\n", name, int64(passes[name]/time.Second))
		}
		w.Write([]byte(b.String())) // #nosec G104 -- best-effort response write, client disconnect is the only failure mode
	}
}

// requireBearer admits only requests carrying token.
func requireBearer(token string, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	})
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// rollRegistry is the roller's registry client: user factory-registry-read
// with its read:package token (secret forgejo-registry-read), which can
// overwrite no tag.
func rollRegistry(baseURL, token string) *registry.Registry {
	return &registry.Registry{BaseURL: baseURL, User: mustEnv("REGISTRY_READ_USER"), Password: token}
}

// signedImagesMain is `factoryd signed-images`, run in the factoryd pod: it fails
// until OpenBao's key signed every pinned project image under its own name
// (Imager.ReportPins). It reads the database in a read-only session.
func signedImagesMain(args []string) {
	if len(args) > 0 {
		log.Fatal("signed-images takes no argument")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, err := factoryd.OpenStoreReadOnly(ctx, mustSecret("FACTORYD_DATABASE_URL"))
	if err != nil {
		log.Fatalf("signed-images: open store: %v", err)
	}
	v, ok, err := store.CurrentPolicy(ctx)
	if err != nil || !ok {
		log.Fatalf("signed-images: no policy in force can be read (%v)", err)
	}
	imager := &upkeep.Imager{Policy: func() policy.Version { return v }, Registry: rollRegistry(daemonURL("FORGEJO_URL"), mustSecret("REGISTRY_READ_TOKEN")),
		Keys: signingKeys(openBao("factoryd-images"), openbao.ProjectImagesKey), Now: time.Now}
	if err := imager.ReportPins(ctx, os.Stdout); err != nil {
		log.Fatalf("signed-images: %v", err)
	}
}

// signingKeys reads the keys by which factoryd accepts an image: every version
// of OpenBao's transit key name.
func signingKeys(signer *openbao.Client, name string) func(ctx context.Context) ([]*ecdsa.PublicKey, error) {
	return func(ctx context.Context) ([]*ecdsa.PublicKey, error) {
		pems, err := signer.SigningKeys(ctx, name)
		if err != nil {
			return nil, err
		}
		var keys []*ecdsa.PublicKey
		for _, p := range pems {
			key, err := registry.ParseSigningKey([]byte(p))
			if err != nil {
				return nil, fmt.Errorf("OpenBao's signing key: %w", err)
			}
			keys = append(keys, key)
		}
		return keys, nil
	}
}

func mustEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("%s is required", name)
	}
	return v
}

// bootSecrets is every credential mustSecret has loaded this boot: the
// daemon's error scrubber is built from it, so a secret cannot be loaded
// without being scrubbed.
var bootSecrets []string

// mustSecret is mustEnv for a credential: the value is registered for
// scrubbing the moment it is loaded.
func mustSecret(name string) string {
	v := mustEnv(name)
	bootSecrets = append(bootSecrets, v)
	return v
}

// optionalSecret reads a duty secret that may be absent: empty seats no
// capability, and a present value is registered for scrubbing.
func optionalSecret(name string) string {
	v := os.Getenv(name)
	if v != "" {
		bootSecrets = append(bootSecrets, v)
	}
	return v
}

func envDuration(name string, def time.Duration) time.Duration {
	if v := os.Getenv(name); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		log.Fatalf("%s: not a positive duration", name)
	}
	return def
}

// supervisorModel is factoryd's model client for the runner and the
// card editor: one constructor, one configuration, the
// typed answers' rungs on timeline.
func supervisorModel(gatewayURL, gatewayToken string, timeline *factoryd.Timeline) *factoryd.SupervisorModel {
	return &factoryd.SupervisorModel{
		GatewayURL: gatewayURL,
		Token:      gatewayToken,
		Timeline:   timeline,
		Patience:   factoryd.ModelPatience,
		Budget: sandbox.TokenBudget{
			AnswerTokens:   envInt("SUPERVISOR_ANSWER_TOKENS", 2048),
			HeadroomTokens: envInt("SUPERVISOR_HEADROOM_TOKENS", 16384),
		},
	}
}

func envInt(name string, def int) int {

	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		log.Fatalf("%s: not an int", name)
	}
	return def
}

// workerOptions: a stop closes the activities' worker stop channel and
// cancels them after WorkerStopTimeout; heartbeats go out at most
// HeartbeatEvery apart, so a workflow's cancel reaches a running activity
// within that. extra: GateWatch, the open-activity gauge and the activity
// spans.
func workerOptions(scrub *redact.Scrubber, extra ...interceptor.WorkerInterceptor) worker.Options {
	return worker.Options{
		WorkerStopTimeout:            120 * time.Second,
		MaxHeartbeatThrottleInterval: activityio.HeartbeatEvery,
		Interceptors:                 append([]interceptor.WorkerInterceptor{&factoryd.TerminalForgejoErrors{Scrub: scrub}}, extra...),
	}
}

// newChainPoller records every run-mode repository's chain (roadmap 297)
// and ends each covered merged card through end, the runner's EndCovered:
// the roll stays the factory's own repository's engine and writes none of
// it.
func newChainPoller(forgejo *forge.Forgejo, store *factoryd.PGStore, current func() policy.Version, workflows factoryd.BoundedWorkflows,
	timeline *factoryd.Timeline, own kernel.Repo, end func(ctx context.Context, taskID string, run int64) error, redMain *roll.MainFix) *chain.ChainPoller {
	return &chain.ChainPoller{Forgejo: forgejo, Store: store, Projects: store, Policy: current,
		Workflows: workflows, Timeline: timeline, Own: own, End: end, RedMain: redMain.Judge, EndRedMain: redMain.End, Now: time.Now, Poll: 15 * time.Second}
}

// cancelQuiet is the Temporal SDK's log handler: an activity a cancel
// ended (a human ended its card, the worker stopped) did no wrong, so the
// SDK's "Activity error." line of it logs at info as "Activity canceled.".
type cancelQuiet struct{ slog.Handler }

func (h cancelQuiet) Handle(ctx context.Context, r slog.Record) error {
	if r.Level == slog.LevelError && r.Message == "Activity error." {
		r.Attrs(func(a slog.Attr) bool {
			if err, ok := a.Value.Any().(error); ok && a.Key == "Error" && errors.Is(err, context.Canceled) {
				r.Level, r.Message = slog.LevelInfo, "Activity canceled."
			}
			return true
		})
	}
	return h.Handler.Handle(ctx, r)
}

func (h cancelQuiet) WithAttrs(attrs []slog.Attr) slog.Handler {
	return cancelQuiet{h.Handler.WithAttrs(attrs)}
}

func (h cancelQuiet) WithGroup(name string) slog.Handler {
	return cancelQuiet{h.Handler.WithGroup(name)}
}
