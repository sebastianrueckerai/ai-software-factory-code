package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"regexp"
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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/health"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

var version = "dev"

// configDir is the configuration tree's directory in the config repository.
const configDir = "factory"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "register-project":
			registerMain(os.Args[2:])
			return
		case "remove-project":
			removeProjectMain(os.Args[2:])
			return
		case "schema", "config", "manual", "follow":
			os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
		case "image":
			os.Exit(runImage(os.Args[2:], os.Stdout, os.Stderr))
		case "export-fixture":
			exportFixtureMain(os.Args[2:])
			return
		case "export-context":
			exportContextMain(os.Args[2:])
			return
		}
	}
	addr := flag.String("addr", ":8080", "listen address")
	consoleAddr := flag.String("console-addr", ":8090", "console listen address (its own Service and route)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		log.Println(version)
		return
	}

	secrets := loadSecrets(true)
	dsn := secrets["FACTORYD_DATABASE_URL"]
	store, err := bootStore(context.Background(), dsn, factoryd.OpenStore, time.Sleep, time.Now)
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
	configRepo, err := factoryd.SplitRepo(mustEnv("CONFIG_REPO"))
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
	metrics, err := telemetry.New(otelProviders.Meter.Meter("factoryd"))
	if err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	if err := metrics.Tasks(otelProviders.Analytics.Meter("factoryd")); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	objects := &objects.S3{
		Endpoint:  mustURL("S3_ENDPOINT"),
		Region:    env("S3_REGION", "fsn1"),
		Bucket:    mustEnv("S3_BUCKET"),
		AccessKey: secrets["S3_ACCESS_KEY_ID"],
		SecretKey: secrets["S3_SECRET_ACCESS_KEY"],
	}
	timeline := &factoryd.Timeline{Objects: objects, Metrics: metrics, Events: store, Store: store}
	configAlarm := &factoryd.ConfigAlarm{Store: store, Forgejo: forgejo, Repo: configRepo, Dir: configDir, Metrics: metrics, Timeline: timeline}
	// a ladder model outside the coder class would be refused mid-task
	configSource := &factoryd.ForgejoConfig{Forgejo: forgejo, Token: forgejo.Seeded[policy.SecretConfig], Repo: configRepo, Branch: "main", Dir: configDir}
	policyLoader := &factoryd.PolicyLoader{
		Source: configSource,
		Store:  store, LadderModels: ladder.Aliases(), Rejected: configAlarm.Raise, Loaded: configAlarm.Resolve,
		ReadFailing: configAlarm.ReadFailing}
	if err := policyLoader.Boot(context.Background()); err != nil {
		log.Fatalf("config: %v", err)
	}
	policyAt := factoryd.PolicyAtPin(policyLoader.Current, store.PolicyVersion)
	log.Printf("config: version %d (commit %s) current", policyLoader.Current().ID, policyLoader.Current().Commit)

	openActivities, err := factoryd.NewOpenActivities(metrics.Meter)
	if err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	if err := factoryd.RegisterAlertCount(metrics.Meter, store.AlertCounts); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	// factoryd wires itself and answers its health at once, and starts its work
	// when the previous factoryd released the work lock
	begin := &factoryd.WorkStarts{}
	passes := &factoryd.Passes{Starts: begin}
	if err := passes.RegisterLate(metrics.Meter); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	ciQueue := factoryd.NewCIQueue(metrics)

	litellm := &factoryd.LiteLLMAdmin{BaseURL: daemonURL("LITELLM_URL"), MasterKey: secrets["LITELLM_MASTER_KEY"]}
	completion := &factoryd.Completion{Store: store, Forgejo: forgejo, LiteLLM: litellm, Metrics: metrics}
	// the gateway-factoryd token: the gateway's escalation hand-over to
	// factoryd, and factoryd's model calls on a task's account
	gatewayURL, gatewayToken := daemonURL("GATEWAY_URL"), secrets["GATEWAY_TOKEN"]

	kube, err := factoryd.NewInClusterKube()
	if err != nil {
		log.Fatalf("kube client: %v", err)
	}
	// the sandbox clones against the in-cluster Forgejo service, not the
	// public host: the CI runner pod (task 41) uses the same endpoint for
	// its own --url, since Cilium's toFQDNs cannot authorize the public
	// host's in-cluster DNS answer (see workerEgressSpec).
	gitBase := daemonURL("WORKER_GIT_BASE")
	// the Temporal client is dialled after the runner: the gate watch gets
	// its signal and the runner its failure reader once it is
	gates := &factoryd.GateWatch{Store: store, Bound: factoryd.PinnedBound(policyLoader.Current, store.PolicyVersion)}
	var inner factoryd.TemporalWorkflows
	// workflows is the work-bounded seam: every start and signal of a
	// queued card goes through the project's work_in_progress (roadmap 225)
	workflows := factoryd.BoundedWorkflows{Workflows: &inner, Store: store,
		Policy: func() policy.Tree { return policyLoader.Current().Tree }}
	// SigNoz's firing alerts (the project endpoint and the alert card's
	// pre-check, roadmap 181, Stage 18 item 3.12) and the nodes' kernel
	// kill lines (the incident pass). Its root password is
	// read here so the boot's secret scrubber knows it.
	signozPassword := secrets["SIGNOZ_PASSWORD"]
	signoz := &factoryd.SigNoz{
		BaseURL: daemonURL("SIGNOZ_URL"),
		Email:   mustEnv("SIGNOZ_EMAIL"), Password: signozPassword}
	sandboxBase := mustEnv("SANDBOX_BASE_IMAGE")
	registryHost := daemonURL("REGISTRY_HOST")
	workerImage, commit := mustEnv("WORKER_IMAGE"), mustEnv("FACTORY_COMMIT")
	runner, err := factoryd.NewRunner(factoryd.RunnerConfig{
		AgentNamespacePrefix: env("AGENT_NAMESPACE_PREFIX", "factory-agents-"),
		WorkerImage:          workerImage,
		SandboxBaseImage:     sandboxBase,
		RegistryHost:         registryHost,
		PullSecret:           env("PULL_SECRET", "forgejo-registry"),
		PriorityClass:        os.Getenv("SESSION_PRIORITY_CLASS"),
		FactoryNamespace:     kube.Namespace(),
		GatewayURL:           gatewayURL,
		GitBaseURL:           gitBase,
		Models:               ladder,
		Bus:                  eventBus,
		AnswerTokens:         envInt("ANSWER_TOKENS", 8192),
		HeadroomTokens:       envInt("HEADROOM_TOKENS", 16384),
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
		Metrics:      metrics,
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
	}, store, kube, forgejo, completion, objects, supervisorModel(gatewayURL, gatewayToken, timeline))
	if err != nil {
		log.Fatalf("runner: %v", err)
	}
	store.TryLockCase = runner.TryLockCase
	chatBudgetCards := &factoryd.ChatBudgetCards{Store: store, Forgejo: forgejo, Timeline: runner.Timeline(), Metrics: metrics}
	runner.ChatBudget = chatBudgetCards
	// build VMs live in the Hetzner CI project, which holds nothing else:
	// the collector deletes whatever there the registry does not know
	hetznerCI := hcloud.New(secrets["HETZNER_CI_KEY"])
	cloudRegistry := store.CloudResources()
	nodeIPs, err := cloudres.IPv4Sources(strings.Split(mustEnv("CI_BUILD_VM_SOURCES"), ","))
	if err != nil {
		log.Fatalf("CI_BUILD_VM_SOURCES: %v", err)
	}
	ciCollector := &cloudres.Collector{Project: "ci", Registry: cloudRegistry, Provider: hetznerCI,
		OwnerDone: factoryd.CIOwnerDone(kube), NodeIPs: nodeIPs, ReleaseAttempts: 1}
	// 60 minutes: a cold compile of the three images outran the old
	// 45-minute deadline (run 2376 cancelled at 44m26s) while each
	// buildctl still had budget of its own — pr.yml gives it 2700 s
	// (roadmap 203, step 3). The lease below keeps its margin on top.
	const ciJobTimeout = 60 * time.Minute
	buildVMs, err := factoryd.NewBuildVMs(factoryd.BuildVMConfig{
		Max:            envInt("CI_BUILD_VMS_MAX", 2),
		ServerType:     env("CI_BUILD_VM_TYPE", ""),
		AllowedSources: nodeIPs,
		Lease:          ciJobTimeout + 15*time.Minute,
		Metrics:        metrics,
	}, hetznerCI, cloudRegistry, ciCollector)
	if err != nil {
		log.Fatalf("build vms: %v", err)
	}
	ciCollector.Deleted = buildVMs.Deleted

	temporal, err := client.Dial(client.Options{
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
		Logger: tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))),
	})
	if err != nil {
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
	placer := &factoryd.Placer{Kube: kube, Repos: factoryd.CIReposOf(forgejo, store), Need: runner.TrackNeed, Namespace: runner.SessionNamespace}
	runner.Placer = placer
	workflows.Places, runner.Places = placer.Read, placer.Read
	ciSpawner, err := factoryd.NewCISpawner(factoryd.CIConfig{
		FactoryNamespace: kube.Namespace(),
		Repos:            factoryd.CIReposOf(forgejo, store),
		RunnerImage:      mustEnv("CI_RUNNER_IMAGE"),
		PullSecret:       env("PULL_SECRET", "forgejo-registry"),
		GitBaseURL:       gitBase,
		RegistryHost:     registryHost,
		MaxConcurrent:    envInt("CI_MAX_CONCURRENT", 8),
		JobTimeout:       ciJobTimeout,
		Queue:            ciQueue,
		Cluster:          store,
		Kernel:           signoz,
		Scrub:            scrub,
		Placer:           placer,
		PriorityClass:    os.Getenv("CI_PRIORITY_CLASS"),
	}, forgejo, kube, buildVMs)
	if err != nil {
		log.Fatalf("ci spawner: %v", err)
	}
	taskWorker := worker.New(temporal, factoryd.TaskQueue, workerOptions(scrub, gates, openActivities,
		&factoryd.ActivitySpans{Tracer: otelProviders.Tracer.Tracer("factoryd")}))
	taskWorker.RegisterWorkflowWithOptions(factoryd.TaskWorkflow{Config: runner.WorkflowConfig}.Run,
		workflow.RegisterOptions{Name: "TaskWorkflow"})
	taskWorker.RegisterWorkflowWithOptions(factoryd.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
	taskWorker.RegisterWorkflowWithOptions(factoryd.FollowMoveWorkflow, workflow.RegisterOptions{Name: "FollowMove"})
	runner.RegisterActivities(taskWorker)

	webhookIntake := &factoryd.Intake{
		Store: store, Forgejo: forgejo, Workflows: workflows, BotUser: forgejo.BotUser,
		Secret: webhookSecret, Policy: func() policy.Tree { return policyLoader.Current().Tree }, Projects: store, Metrics: metrics,
		Timeline: runner.Timeline(), CloseMerged: runner.CloseMerged, ProjectsUser: projectsUser(), Filings: store, Scrub: scrub,
		MergeReceipt: runner.RecordMergeReceiptAndComment,
	}
	runner.Writes = webhookIntake.Writes
	// the factory's own project deploys into factoryd's namespace: its CI
	// runs and its rolls are watched, its writers reach the console's
	// factory-level pages
	own, ok, err := factoryd.OwnProject(context.Background(), store, kube.Namespace())
	if err != nil || !ok {
		log.Fatalf("no project file lists factoryd's namespace %s (%v)", kube.Namespace(), err)
	}
	store.SelfRepository = own.Repository

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	schemas, err := policy.Schemas()
	if err != nil {
		log.Fatalf("schemas: %v", err)
	}
	schemaCopier := &factoryd.SchemaCopier{Forgejo: forgejo, Config: configSource, Build: policy.SchemaContentHash(schemas),
		Commit: commit, Code: own.Repo(),
		Store: store, Workflows: workflows, Timeline: runner.Timeline(), Budget: policyLoader.Budget, Cards: webhookIntake}
	begin.Go(func() {
		if err := schemaCopier.SyncOnce(ctx, 3, time.Minute); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("schema copies: %v", err)
		}
	})
	begin.Do(func() { runner.BootSweep(ctx) })
	registrar := newRegistrar(store, forgejo, kube, func() policy.Tree { return policyLoader.Current().Tree }, webhookSecret)
	registrar.Cards, registrar.Infra = store, configSource
	registrar.Workflows, registrar.Timeline = workflows, runner.Timeline()
	webhookIntake.MainPushed = registrar.MainPushed
	// the routines' clocks are Temporal schedules, their merge counters and
	// runs store rows (roadmap 267)
	routines := &factoryd.Routines{Store: store, Events: store, Current: policyLoader.Current,
		Schedules: factoryd.TemporalSchedules{Client: temporal}, Workflows: workflows, Now: time.Now}
	registrar.PushRoutines = routines.MainPushed
	// a routine's run files its card and records the run in the store, and
	// pokes through its routine_ran event and the Poker; policy.yaml's
	// template pass runs the registrar's pass
	runner.Routines, runner.TemplatePass = store, registrar.TemplateUpdates
	// SigNoz's webhook channel factoryd (the signoz-objects job creates it),
	// and the alerts of the factory projects' Kustomizations (roadmap 259)
	alertIntake := &factoryd.AlertIntake{User: "signoz", Password: signozWebhookPassword,
		Namespaces: kube, Projects: store, Store: store, Forgejo: forgejo, Workflows: workflows, Timeline: runner.Timeline(), Budget: policyLoader.Budget,
		Kube: kube, Namespace: kube.Namespace(), Health: kube, Jobs: kube, Claims: kube,
		// a signal card's filing pins the deployed build's commit as its
		// reproduction base (roadmap 194), from the rolls this factoryd
		// records of its own Deployments
		Rolls:     store,
		LinkHosts: func() []string { return policyLoader.Current().Document.LinkHosts },
		Flux:      kube, SigNoz: signoz, Spans: signoz, Metrics: metrics}
	registrar.FluxAlerts = alertIntake.FluxPass
	// runner pods that do not start raise their causes as alerts
	ciSpawner.RaiseStarts(alertIntake.RunnerPass)
	begin.Go(func() {
		registrar.ReconcileLoop(ctx, func() int64 { return policyLoader.Current().ID }, time.Minute, time.Hour)
	})
	// the store's images, read with a read:package token that can overwrite
	// no tag: main CI's for the roller, the projects' for the imager
	registry := rollRegistry(forgejo.BaseURL, registryReadToken)
	factoryKey, imagesKey, err := signingKeys()
	if err != nil {
		log.Fatal(err)
	}
	// the projects' sandbox images: factory-ci's registrar token dispatches
	// the trusted builder, the bot pins them through the infra repository,
	// a pod runs one only with the images key's signature, and each pass
	// wakes the cards parked on an image; the site admin's login deletes
	// the builds no pin keeps
	imager := &factoryd.Imager{Forgejo: forgejo, Config: configSource, Policy: policyLoader.Current, Store: store,
		Registry: registry, Key: imagesKey, Base: sandboxBase,
		Builder: own.Repo(), BuildToken: forgejo.Access(own).Actions, Ladder: ladder.Aliases(), Now: time.Now, Workflows: workflows,
		Timeline: runner.Timeline(), OpenBao: registrar.OpenBao}
	runner.Imager = imager
	// what a pushed head adds to the build inputs reaches the store before
	// its checks read it, copied by a pod of its own in the CI runner image:
	// factoryd reaches no upstream
	upstream := &factoryd.UpstreamPod{Kube: kube, Forgejo: forgejo, OpenBao: registrar.OpenBao, Namespace: kube.Namespace(),
		PullSecret: env("PULL_SECRET", "forgejo-registry"), RunnerImage: mustEnv("CI_RUNNER_IMAGE"), WorkerImage: workerImage, Commit: commit,
		StoreHost: registryHost, Scrub: runner.Scrub}
	runner.Upstream, runner.Config, runner.DocsToken = upstream, configSource, docsToken
	runner.Follow = &factoryd.FollowDeps{Moves: &inner, Cards: store, Alerts: store}
	// BootSweep took every copy namespace: the tokens of those runs go now
	begin.Do(func() { upstream.Sweep(ctx, true) })
	ciSpawner.SweepEachPass(func(ctx context.Context) { upstream.Sweep(ctx, false) })
	begin.Go(func() { imager.Run(ctx, time.Minute) })
	// a plan is named when its first revision files; the open plans this
	// build inherits are named once now, off the startup path
	runner.Namer = &factoryd.Namer{Store: store, Model: supervisorModel(gatewayURL, gatewayToken, timeline), Current: policyLoader.Current}
	begin.Go(func() {
		sweepCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		runner.Namer.NameOpenPlans(sweepCtx)
	})
	// set before the worker runs Act
	freezeCards := &factoryd.FreezeCard{Store: store, Forgejo: forgejo, Current: policyLoader.Current, Timeline: runner.Timeline(), Metrics: metrics,
		Signal: func(ctx context.Context, taskID string) error {
			return inner.SignalRunning(ctx, taskID, factoryd.SignalProviderRetry)
		}}
	retrySwitch := &factoryd.RetrySwitch{Freeze: freezeCards, GatewayURL: gatewayURL, Token: gatewayToken}
	runner.RetryFreeze = retrySwitch.RetryFreeze
	begin.Do(func() {
		if err := taskWorker.Start(); err != nil {
			log.Fatalf("temporal worker: %v", err)
		}
	})
	begin.Go(func() { routines.Loop(ctx, 10*time.Second) })
	releases := &factoryd.ReleaseKeeper{Store: store, Forgejo: forgejo, Timeline: runner.Timeline(), Own: own.Repo(), Now: time.Now}
	runner.DeployNow = releases.DeployNow
	monitor := &factoryd.Monitor{Store: store, Runner: runner, Policy: func() policy.Tree { return policyLoader.Current().Tree }, Now: time.Now}
	// the minute passes, each on its own goroutine under its bound: a pass
	// that hangs is flagged and holds none of the others
	passes.Run(ctx, "heal", time.Minute, 4*time.Minute, func(ctx context.Context) error {
		factoryd.HealPass(ctx, store, workflows, webhookIntake, completion, inner.Completed, runner)
		runner.StoreMissedOffers(ctx)
		return nil
	})
	{
		nudged := map[string]time.Time{} // the stale sweep's memory of its signals, task id to when
		passes.Run(ctx, "stale", time.Minute, 2*time.Minute, func(ctx context.Context) error {
			factoryd.StaleSweep(ctx, store, workflows, objects, inner.Alive, nudged)
			return nil
		})
	}
	passes.Run(ctx, "criteria", time.Minute, 4*time.Minute, func(ctx context.Context) error {
		runner.CriteriaPass(ctx)
		return nil
	})
	passes.RunLive(ctx, "delta", time.Minute, runner.DeltaPassBound, func(ctx context.Context) error {
		runner.DeltaPass(ctx)
		return nil
	})
	passes.Run(ctx, "criteria_gate", time.Minute, factoryd.CriteriaGatePassBound, func(ctx context.Context) error {
		runner.CriteriaGatePass(ctx)
		return nil
	})
	passes.Run(ctx, "revert_pause", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		runner.RevertPausePass(ctx)
		return nil
	})
	passes.Run(ctx, "impasse", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		runner.ImpassePass(ctx)
		return nil
	})
	passes.Run(ctx, "releases", time.Minute, 4*time.Minute, releases.Pass)
	passes.Run(ctx, "monitor_sweep", time.Minute, 4*time.Minute, monitor.Sweep)
	passes.Run(ctx, "case_wake", 5*time.Second, 4*time.Minute, monitor.WakeCases)
	passes.Run(ctx, "case_retake", time.Minute, 4*time.Minute, monitor.Retake)
	passes.Run(ctx, "upstream_copy", time.Minute, 30*time.Minute, runner.CopyUpstreamHeads)
	passes.Run(ctx, "branch_sweep", time.Hour, 10*time.Minute, func(ctx context.Context) error {
		return runner.SweepBranches(ctx, time.Now())
	})
	// SigNoz's rules evaluate every minute, so its list changes no
	// faster: a sweep a minute heals a lost resolve before a card's
	// first model call or a promotion's check reads the row
	passes.Run(ctx, "signoz", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		return alertIntake.SweepSigNoz(ctx, time.Now())
	})
	sweep := &factoryd.IncidentSweep{Store: store, Kube: kube, Kernel: signoz}
	passes.Run(ctx, "platform_incidents", time.Minute, 2*time.Minute, sweep.Run)
	platformCard := &factoryd.PlatformCard{Store: store, Forgejo: forgejo, Repo: configRepo, Timeline: runner.Timeline(), Kube: kube, Now: time.Now}
	passes.Run(ctx, "platform_card", time.Minute, 2*time.Minute, platformCard.Check)
	outageCards := &factoryd.ProviderOutageCards{Runner: runner, Metrics: metrics, Now: time.Now}
	passes.Run(ctx, "provider_outage", time.Minute, 2*time.Minute, outageCards.Check)
	passes.Run(ctx, "cleared_alerts", time.Minute, 2*time.Minute, alertIntake.CloseCleared)
	passes.Run(ctx, "event_alerts", time.Minute, 2*time.Minute, alertIntake.CloseGoneEvents)
	// a rollout not settled at its window's cap raises its own alert
	passes.Run(ctx, "rollout", time.Minute, 2*time.Minute, func(ctx context.Context) error {
		return alertIntake.RolloutPass(ctx, time.Now())
	})
	begin.Go(func() { completion.SettleLoop(ctx, time.Minute) })
	capWaits := &factoryd.CapWaits{Store: store, Signal: func(ctx context.Context, taskID string) error {
		return inner.SignalRunning(ctx, taskID, factoryd.SignalPolicyLoaded)
	}}
	policyLoader.Wake = capWaits.Wake
	begin.Go(func() { policyLoader.Watch(ctx, 30*time.Second) })
	begin.Go(func() { factoryd.SweepLoop(ctx, store, time.Minute) })
	monthAlarm := &factoryd.MonthAlarm{Store: store, Forgejo: forgejo, Repo: configRepo, Dir: configDir, Config: configSource, Current: policyLoader.Current,
		Timeline: runner.Timeline(), Metrics: metrics, Scrub: scrub}
	begin.Go(func() { monthAlarm.Loop(ctx, time.Minute) })
	begin.Go(func() { freezeCards.Loop(ctx, time.Minute) })
	begin.Go(func() { chatBudgetCards.Loop(ctx, time.Minute) })
	ciRuns := &factoryd.CIRuns{Forgejo: forgejo, Owner: own.Repo().Owner, Repo: own.Repo().Name, Token: forgejo.Access(own).Actions, Metrics: metrics, Runs: store}
	begin.Go(func() { ciRuns.Run(ctx) })
	rolls := &factoryd.RollWatcher{Forgejo: forgejo, Owner: own.Repo().Owner, Repo: own.Repo().Name, Token: forgejo.Access(own).Actions, Branch: "main",
		Namespace: kube.Namespace(), Kube: kube, Store: store, Metrics: metrics, Poll: 15 * time.Second, Timeout: 30 * time.Minute}
	begin.Go(func() { rolls.Run(ctx) })
	// the roll as a factory task: main CI's images of a green
	// commit, read with a read:package token, open the roll's pull request
	log.Printf("roller: reads main CI's images as %s (read:package)", registry.User)
	roller := &factoryd.Roller{Forgejo: forgejo, Store: store, Workflows: workflows, Timeline: runner.Timeline(), Repo: own.Repo(), Token: forgejo.Access(own).Actions, Budget: policyLoader.Budget, Poll: 15 * time.Second,
		LinkHosts: func() []string { return policyLoader.Current().Document.LinkHosts },
		Registry:  registry, SigningKey: factoryKey, Scrub: scrub, Flux: kube, Kube: kube, Namespace: kube.Namespace()}
	begin.Go(func() { roller.Run(ctx) })
	chainPoller := newChainPoller(forgejo, store, policyLoader.Current, workflows, runner.Timeline(), own.Repo(), runner.EndCovered)
	if err := chainPoller.RegisterPollAge(metrics.Meter); err != nil {
		log.Fatalf("telemetry: %v", err)
	}
	runner.Follow.Chain = chainPoller
	webhookIntake.Nudge = chainPoller.Nudge
	begin.Go(func() { chainPoller.Run(ctx) })
	// the factory's own dependency health (roadmap 299): the provider seam
	// is the control-plane probe alone, so a cloud switch stays one value
	var controlPlane factoryd.ControlPlane
	switch env("FACTORY_PROVIDER", "hetzner") {
	case "hetzner":
		controlPlane = hetznerCI
	default:
		log.Fatalf("FACTORY_PROVIDER %q: no control-plane probe", env("FACTORY_PROVIDER", "hetzner"))
	}
	depProber := &factoryd.DepProber{Store: store, Objects: objects, Control: controlPlane,
		Forgejo: forgejo, Owner: own.Repo().Owner, RepoName: own.Repo().Name, Branch: "main",
		PG: store.Ping, OpenBao: factoryd.OpenBaoUnsealed(daemonURL("OPENBAO_URL"), nil),
		Temporal: func(ctx context.Context) error {
			_, err := temporal.CheckHealth(ctx, &client.CheckHealthRequest{})
			return err
		},
		Interval: envDuration("DEPENDENCY_HEALTH_INTERVAL", time.Minute)}
	runner.Follow.Probe = depProber.Check
	begin.Go(func() { depProber.Run(ctx) })
	revertPass := &factoryd.RevertPass{Book: store, Forgejo: forgejo, Metrics: metrics, Now: time.Now}
	begin.Go(func() { revertPass.Loop(ctx) })
	begin.Go(func() { ciCollector.Run(ctx) })
	begin.Go(func() { runner.LeaseLoop(ctx, 10*time.Second) })

	mux := http.NewServeMux()
	mux.Handle("/", health.Handler("factoryd", version))
	mux.Handle("GET /versionz", health.Version(version))
	mux.HandleFunc("GET /readyz", readyz(store.Ping, begin, passes.Ages))
	mux.Handle("POST /tasks", requireBearer(intakeToken, createTaskHandler(store, forgejo, workflows, runner.Timeline(), func() policy.Tree { return policyLoader.Current().Tree })))
	mux.Handle("GET /policy", requireBearer(intakeToken, factoryd.PolicyHandler(store)))
	mux.Handle("GET /costs", requireBearer(intakeToken, factoryd.CostsHandler(store)))
	mux.Handle("POST /webhooks/forgejo", webhookIntake)
	mux.Handle("POST /webhooks/signoz", alertIntake)
	// the gateway's hand-over of an agent's escalate
	mux.Handle("POST /internal/escalations", escalationRoute(gatewayToken, store, runner))
	// the gateway's hand-over of an agent's delegate (roadmap 222, item 6)
	mux.Handle("POST /internal/delegations", requireBearer(gatewayToken, factoryd.DelegationHandler(factoryd.DelegationDeps{
		Store: store, Forgejo: forgejo, Workflows: workflows, Timeline: runner.Timeline(), Budget: policyLoader.Budget,
		Policy: func() policy.Tree { return policyLoader.Current().Tree }, Tries: runner.Briefs()})))
	// the gateway's hand-over of an agent's deployment_health read
	mux.Handle("POST /internal/deployment-health", requireBearer(gatewayToken, factoryd.DeploymentHealthHandler(store, kube, time.Now)))
	// the gateway's hand-over of a prover's file_proofs
	mux.Handle("POST /internal/proofs", requireBearer(gatewayToken, factoryd.ProofsFileHandler(runner)))
	// the gateway's hand-over of a session's answer object: the screening, map and planner filings
	mux.Handle("POST /internal/answers", requireBearer(gatewayToken, factoryd.AnswerFileHandler(runner)))
	// the gateway's hand-over of a session's analyze_image: the chat's look,
	// on the card's account
	operator := &factoryd.OperatorModel{GatewayURL: gatewayURL, Token: gatewayToken}
	runner.Vision = operator
	mux.Handle("POST /internal/image-look", requireBearer(gatewayToken, runner.ImageLookHandler(operator)))
	// the gateway's hand-over of a session's digest: the chat's Small
	// digest, on the card's account
	mux.Handle("POST /internal/digest", requireBearer(gatewayToken, runner.DigestHandler(operator)))
	// the gateway's read of a session's card brief, which the worker's
	// GET /worker/brief answers
	mux.Handle("POST /internal/brief", requireBearer(gatewayToken, factoryd.CardBriefHandler(store)))
	// the gateway's hand-over of the text a session's first model call got,
	// which the worker's POST /worker/session-brief stores
	mux.Handle("POST /internal/session-brief", requireBearer(gatewayToken, factoryd.SessionBriefHandler(store)))
	mux.Handle("GET /tasks/{id}", requireBearer(intakeToken, func(w http.ResponseWriter, r *http.Request) {
		task, ok, err := store.Task(r.Context(), r.PathValue("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(task) // #nosec G104 -- best-effort response write
	}))

	mux.Handle("GET /tasks/{id}/timeline", requireBearer(intakeToken, recordHandler(store, objects)))
	// a project's own workflow asks whether anything fires in a namespace
	// of its, with its FACTORY_READ_TOKEN
	mux.Handle("GET /projects/{name}/alerts", factoryd.ProjectAlertsHandler(store, store, kube, store))
	mux.Handle("GET /projects/{name}/release", factoryd.ProjectReleaseHandler(store, store, time.Now))
	mux.Handle("GET /tasks/{id}/sessions/{session}", requireBearer(intakeToken, recordHandler(store, objects)))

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
	lists := consoleWriters(store, forgejo.Writers, kube.Namespace(), time.Now)
	var messengers *console.Messengers
	var telegram *factoryd.Telegram
	var discord *factoryd.Discord
	if key := telegramKey; key != "" {
		telegram = &factoryd.Telegram{Token: key, PublicURL: publicURL, Store: store}
		begin.Do(func() {
			if err := telegram.Boot(ctx, publicURL); err != nil {
				log.Printf("messengers: telegram boot: %v", err)
			}
		})
		messengers = &console.Messengers{Secret: factoryd.TelegramSecret(key), Update: telegram.Update,
			Store: store, TelegramName: telegram.Name}
	}
	if id, secret, token := env("DISCORD_CLIENT_ID", ""), discordSecret, discordToken; id != "" || secret != "" || token != "" {
		if id == "" || secret == "" || token == "" {
			log.Print("messengers: discord needs DISCORD_CLIENT_ID, DISCORD_CLIENT_SECRET and DISCORD_BOT_TOKEN together")
		} else {
			if messengers == nil {
				messengers = &console.Messengers{Store: store}
			}
			discord = &factoryd.Discord{ClientID: id, ClientSecret: secret, BotToken: token,
				PublicURL: publicURL, Store: store}
			messengers.Discord = &console.DiscordConnect{AuthorizeURL: discord.AuthorizeURL, Connect: discord.Connect}
		}
	}
	if telegram != nil || discord != nil {
		sender := &factoryd.Sender{Store: store, Telegram: telegram, Discord: discord, PublicURL: publicURL, Writes: webhookIntake.Writes}
		begin.Go(func() { sender.Loop(ctx, 5*time.Second) })
	} else {
		// no venue configured: the panel still shows, naming what is
		// missing, instead of the console dropping it outright
		messengers = &console.Messengers{Store: store}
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
		Dependencies:     store,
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
		DecideHoldout: func(ctx context.Context, taskID string, round, idx int, verb, by string) error {
			return factoryd.DecideHoldout(ctx, store, taskID, round, idx, verb, by)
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
		GoCard: func(ctx context.Context, taskID, by string) (int64, error) {
			return runner.Go(ctx, taskID, by)
		},
		Resources:    cloudres.AgentStore(store.CloudResources()),
		Jobs:         factoryd.ClusterJobs{Kube: kube},
		Caps:         store,
		WakeCapWaits: capWaits.Wake,
		Backstop:     litellm.ProxyBudget,
		Alerts:       store,
		DeploymentHealth: func(ctx context.Context, p factoryd.Project, deployment, namespace string) (string, error) {
			return factoryd.DeploymentHealthText(ctx, kube, p, deployment, namespace, time.Now())
		},
		ClusterFacts: func(ctx context.Context, taskID, sessionID string, since, until time.Time, hideCommand bool) (string, error) {
			return factoryd.ClusterFactsReader{Store: store, Live: store, Kube: kube}.Text(ctx, taskID, sessionID, since, until, time.Now(), hideCommand)
		},
		Projects:             store,
		Events:               store,
		Figures:              store,
		Bus:                  eventBus,
		ConfigRepo:           forgejo.PublicURL + "/" + configRepo.String(),
		ConfigDir:            configDir,
		InfraRepo:            configRepo,
		InfraToken:           forgejo.Seeded[policy.SecretConfig],
		ChatToken:            func(p factoryd.Project) string { return forgejo.Access(p).Chat },
		FileChatBudgetCard:   chatBudgetCards.File,
		CheckChatBudgetCards: chatBudgetCards.Check,
		DocsToken:            docsToken,
		CheckProject: func(ctx context.Context, name string, file []byte) ([]string, error) {
			return checkProject(ctx, configSource, name, file, ladder.Aliases())
		},
		CheckChange: func(ctx context.Context, changes map[string][]byte) ([]string, error) {
			return checkChange(ctx, configSource, changes, ladder.Aliases())
		},
		PolicyReload: policyLoader.Load,
		MainExists: func(ctx context.Context, repo factoryd.Repo) (bool, error) {
			return forgejo.ProjectBranchExists(ctx, repo, "main")
		},
		ReconcileError: registrar.ReconcileError,
		Kustomization:  kube.KustomizationState,
		Metrics:        metrics,
		Steer:          runner.MessageSession,
		SessionBriefs:  store.SessionBriefs,
		CardDigest:     runner.CardDigest,
		CardStep:       runner.CardStep,
		BoardDigest:    runner.BoardDigest,
		OpenCasesOf:    store.OpenCasesOf,
		CaseDesk:       store.CaseDesk,
		CaseSteps:      store.CaseSteps,
		CaseByID:       store.CaseByID,
		NewestAskCase:  store.NewestAskCase,
		GateReserve:    func() float64 { return policyLoader.Current().Document.Limits.GateReserve() },
		Chat:           store,
		ChatTokens:     store,
		Notes:          store,
		Escalate: func(ctx context.Context, repository string, q factoryd.HumanQuestion, by, about string) (int64, error) {
			repo, err := factoryd.SplitRepo(repository)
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
			t, err := factoryd.EscalateToHumanWith(ctx, store, forgejo, repo, q, by, factoryd.Task{Source: factoryd.SourceChat}, facts)
			return t.IssueNumber, err
		},
		AttachAnalysis:     store.AttachAnalysis,
		HandUpRung2:        runner.HandUpRung2,
		OpenWakeReply:      runner.OpenWakeReply,
		ReadWakeReply:      runner.ReadWakeReply,
		WakeReplyRead:      runner.WakeReplyRead,
		WakeReplyFirstRead: runner.WakeReplyFirstRead,
		RefusedRung2:       runner.RefusedRung2,
		ProviderWait:       runner.WaitOnProvider,
		AddStepCost:        store.AddRungCost,
		Operator:           operator,
		Facts:              runner,
		Web:                &factoryd.WebTools{GatewayURL: gatewayURL, Token: gatewayToken},
		Mirrors: struct {
			*factoryd.PGStore
			*factoryd.Forgejo
		}{store, forgejo},
		GitHubSync: registrar.GitHubSync,
		Routines:   routines,
		// the projects token registration keeps the repositories with, which
		// may add a collaborator where the approver's own token may not
		AddCollaborator:    forgejo.AddProjectCollaborator,
		SetIssueDependency: forgejo.SetIssueDependency,
		RerunStall:         chainPoller.RerunStall,
		DismissStall:       store.DismissChainStall,
		HoldCard:           runner.HoldCard,
		ReleaseCardHold:    runner.ReleaseCardHold,
		RetryRoll: func(ctx context.Context, card factoryd.Task) error {
			return factoryd.RetryRoll(ctx, store, forgejo, card)
		},
		RetryFollow: runner.RetryFollow,
	})
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	begin.Go(func() {
		(&factoryd.Poker{Store: store, Current: policyLoader.Current, Line: consoleHandler}).Loop(ctx, 5*time.Second)
	})
	// the monitor: every board event recomputes its card's flags at once,
	// and a flag new for its state opens a case
	begin.Go(func() { monitor.Loop(ctx, 5*time.Second) })
	// the wake: an ask the project agent did not file wakes one turn of
	// its own on the venue member's inbox; a queue under its refill mark
	// pulls the roadmap
	begin.Go(func() {
		(&factoryd.Waker{Store: store, Current: policyLoader.Current, Start: consoleHandler,
			RoadmapHead: consoleHandler.RoadmapHead, Statement: runner.RungTwoStatement, Board: runner.BoardText}).Loop(ctx, 5*time.Second)
	})
	// the text of each card that needs a human: one model call each, a pass
	// after the card asks, so filing never waits on the editor
	begin.Go(func() {
		(&factoryd.CardEditor{Store: store, Current: policyLoader.Current, Model: supervisorModel(gatewayURL, gatewayToken, timeline),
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
	lock, err := factoryd.AcquireWorkLock(ctx, store.DB(), 2*time.Second, func() {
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
	go func() {
		if err := lock.Keep(ctx, 5*time.Second); err != nil {
			log.Fatalf("factoryd: %v; the work stops here, as the next factoryd may have the lock", err)
		}
	}()
	ciRunCtx, ciRunCancel := context.WithCancelCause(ctx)
	spawnerDone := make(chan struct{})
	begin.Go(func() {
		defer close(spawnerDone)
		ciSpawner.Run(ciRunCtx)
	})
	begin.Open()
	log.Printf("factoryd %s holds the work lock and started its work", version)
	runShutdown(ciRunCtx, ciRunCancel, spawnerDone, taskWorker, hetznerCI, lock, consoleServer, server)
}

// workerStopper is the temporal worker's shutdown slice: what runShutdown
// needs of it; worker.Worker satisfies it.
type workerStopper interface {
	Stop()
}

// workReleaser is the work lock's shutdown slice; *factoryd.WorkLock.
type workReleaser interface {
	Release() error
}

// ciSweeper is the CI sweep's provider slice; factoryd.CISweepProvider,
// which hcloud.Client satisfies.
type ciSweeper = factoryd.CISweepProvider

// errShutdown is the CI spawner context's cancel cause: the process shuts
// down.
var errShutdown = errors.New("factoryd is shutting down")

// runShutdown waits for the process context to end (SIGTERM) and shuts
// the process down in this order (roadmap 189, Stage 18 item 3.15): first
// the CI spawner's own cancellable context is cancelled, and the shutdown
// waits on spawnerDone until the spawner's loop has returned, so no new
// build machine can be created and none is deleted while a job still
// owns it; then the temporal worker stops gracefully (a running session
// pushes its work in progress and Temporal retries it on the next
// factoryd from its heartbeat); then the CI sweep deletes every machine
// labelled factory=ci left in the CI project, with a fresh 30-second
// context; then the work lock goes to the next factoryd, whose pod waits
// for it, before the servers close and the process exits, so the backups
// and the zero check find no CI machine.
func runShutdown(ciRunCtx context.Context, ciRunCancel context.CancelCauseFunc, spawnerDone <-chan struct{},
	taskWorker workerStopper, ciProvider ciSweeper, lock workReleaser, consoleServer *http.Server, server *http.Server) {
	<-ciRunCtx.Done()
	log.Printf("factoryd: shutting down, stopping the ci spawner")
	ciRunCancel(errShutdown)
	<-spawnerDone
	taskWorker.Stop()
	sweepCtx, sweepCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer sweepCancel()
	if err := factoryd.SweepCIMachines(sweepCtx, ciProvider); err != nil {
		log.Printf("factoryd: the ci sweep: %v", err)
	} else {
		log.Printf("factoryd: the ci sweep found no machine left")
	}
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
// is left out, its members refused until it reads again; the own
// project's failure fails the lists, and the console serves its last ones
// for as long.
func consoleWriters(store interface {
	Projects(ctx context.Context) ([]factoryd.Project, error)
}, writersOf func(context.Context, factoryd.Project) ([]string, error), ns string, now func() time.Time) func(context.Context) (string, map[string][]string, error) {
	type listed struct {
		users []string
		at    time.Time
	}
	var mu sync.Mutex
	last := map[string]listed{}
	return func(ctx context.Context) (string, map[string][]string, error) {
		own, ok, err := factoryd.OwnProject(ctx, store, ns)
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

// taskCreator is the one store dependency POST /tasks needs, narrower than
// factoryd.Store so a test double is a single method, not the whole
// interface.
type taskCreator interface {
	CreateTask(ctx context.Context, t factoryd.Task) error
	CreateHumanCard(ctx context.Context, t factoryd.Task, ask factoryd.HumanAsk) (factoryd.Task, bool, error)
	ProjectByRepository(ctx context.Context, repository string) (factoryd.Project, bool, error)
}

// createTaskHandler is the API task-filing path (task 42 brief item 3):
// every task is a Forgejo issue, whatever its source, so this files the
// issue — as the bot, title from the objective's first line, body the
// objective plus "Filed by the factory's intake.", the brief a human's issue's
// that the filing door refuses with 400 — and labels it agent and
// state/queued before the task row ever exists; a row is created only once
// the issue exists to back it. A repository no active project names, and a
// project on agents none, are refused with 422. The base is always the default branch's
// head: neither the branch nor the sha is a caller's choice.
func createTaskHandler(store taskCreator, forgejo *factoryd.Forgejo, workflows factoryd.Workflows, tl *factoryd.Timeline, current func() policy.Tree) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Objective  string  `json:"objective"`
			Repository string  `json:"repository"`
			Priority   int     `json:"priority"`
			BudgetEUR  float64 `json:"budget_eur"`
			// ReproCommand must pass against the pull request head
			// before it can be approved (GateReproduction)
			ReproCommand string `json:"repro_command"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if in.Objective == "" || in.Repository == "" {
			http.Error(w, "objective and repository are required", http.StatusBadRequest)
			return
		}
		repoParts, err := factoryd.SplitRepo(in.Repository)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p, ok, err := store.ProjectByRepository(r.Context(), in.Repository)
		switch {
		case err != nil:
			http.Error(w, "project: "+err.Error(), http.StatusInternalServerError)
			return
		case !ok || !p.Active():
			http.Error(w, "no active project has the repository "+in.Repository, http.StatusUnprocessableEntity)
			return
		case p.Agents != policy.AgentsCoder:
			http.Error(w, "project "+p.Name+" takes no agent tasks (agents: "+p.Agents+" in projects/"+p.Name+".yaml): file an issue for a human",
				http.StatusUnprocessableEntity)
			return
		}
		in.ReproCommand = strings.TrimSpace(in.ReproCommand)
		if strings.Contains(in.ReproCommand, "```") {
			http.Error(w, "repro_command must not contain ```", http.StatusBadRequest)
			return
		}
		asked := in.BudgetEUR > 0
		in.BudgetEUR = policy.CardBudget(current().Document.Budget, p.Budget, policy.TrackDirect, in.BudgetEUR)
		if asked {
			if _, rest, err := factoryd.ParseCard(in.Objective); err != nil || strings.TrimSpace(rest) != strings.TrimSpace(in.Objective) {
				http.Error(w, "objective must not carry a card block: budget_eur sets the budget", http.StatusBadRequest)
				return
			}
			in.Objective = factoryd.CardText(in.Objective, factoryd.CardFields{BudgetEUR: in.BudgetEUR})
		}
		sha, err := forgejo.DefaultBranchHeadSHA(r.Context(), repoParts.Owner, repoParts.Name, "")
		if err != nil {
			http.Error(w, "base sha: "+err.Error(), http.StatusBadGateway)
			return
		}
		id := factoryd.NewTaskID()
		issueBody := in.Objective + "\n\nFiled by the factory's intake."
		if in.ReproCommand != "" {
			issueBody += "\n\nReproduction, run against the pull request head before approval:\n\n```repro\n" + in.ReproCommand + "\n```"
		}
		_, rest, _ := strings.Cut(in.Objective, "\n")
		b := factoryd.HumanIssueBrief(factoryd.FirstLine(in.Objective), rest)
		b.Body = issueBody
		// a human's issue, as the webhook files one: on the last try, marked
		// when its brief fails
		ctx, err := factoryd.WithBriefDocs(factoryd.WithBriefTry(r.Context(), factoryd.BriefTries), current(), p.Repository)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		task, ref, err := factoryd.FileAgentTask(ctx, store, forgejo, workflows, tl, p, b, []string{"agent"}, factoryd.Task{
			ID: id, Priority: in.Priority, RiskClass: "standard", BudgetEUR: in.BudgetEUR,
			Objective: in.Objective, SHA: sha, Source: factoryd.SourceAPI, ReproCommand: in.ReproCommand,
			// the intake token's holder files as the bot, with a writer's standing
			Author: forgejo.BotUser, AuthorWriter: true,
		})
		var no *factoryd.BriefRefusal
		if errors.As(err, &no) {
			http.Error(w, no.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{ // #nosec G104 -- best-effort response write
			"id": task.ID, "budget_eur": in.BudgetEUR,
			"issue_number": ref.Number, "issue_url": ref.URL,
		})
	}
}

type taskReader interface {
	Task(ctx context.Context, id string) (factoryd.Task, bool, error)
}

// sessionID is the shape factoryd gives session ids (newID("s-")).
var sessionID = regexp.MustCompile(`^s-[0-9a-f]{12}$`)

// recordHandler serves a task's records: its timeline
// (sessions/<id>/timeline.jsonl) or, with a session path value, one
// session's event history (sessions/<id>/<session>.jsonl). Only an
// existing task's id and a well-formed session id reach the object store.
func recordHandler(tasks taskReader, objects objects.ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := "timeline"
		if s := r.PathValue("session"); s != "" {
			if !sessionID.MatchString(s) {
				http.NotFound(w, r)
				return
			}
			name = s
		}
		task, ok, err := tasks.Task(r.Context(), r.PathValue("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		body, err := objects.Get(r.Context(), "sessions/"+task.ID+"/"+name+".jsonl")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if body == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write(body) // #nosec G104 -- best-effort response write
	}
}

// escalationRoute is the gateway's hand-over of escalate, behind
// the gateway-factoryd bearer (secret factory/gateway-factoryd), which
// factoryd and the gateway share: factoryd presents it for its model calls.
func escalationRoute(gatewayToken string, store factoryd.EscalationStore, sessions factoryd.SessionEscalator) http.Handler {
	return requireBearer(gatewayToken, factoryd.EscalationHandler(store, sessions))
}

// bootStoreWait bounds the boot's wait for the task store's database. A
// node churn hangs the dial for the kernel's connect timeout, and an
// exit for that transient failure restart-looped factoryd and fired the
// restart alert, so the boot waits out a short outage instead of dying
// in it.
const bootStoreWait = 10 * time.Minute

// bootStore opens the task store, retrying a failed open every 5s until
// bootStoreWait has passed, then the last error answers and main exits
// fatally as before. sleep and now are seams for the test.
func bootStore(ctx context.Context, dsn string, open func(context.Context, string) (*factoryd.PGStore, error),
	sleep func(time.Duration), now func() time.Time) (*factoryd.PGStore, error) {
	deadline := now().Add(bootStoreWait)
	for {
		s, err := open(ctx, dsn)
		if err == nil {
			return s, nil
		}
		if !now().Before(deadline) {
			return nil, err
		}
		log.Printf("open task store: %v; retrying in 5s until %s", err, deadline.UTC().Format(time.RFC3339))
		sleep(5 * time.Second)
	}
}

// answersHeld is what a factoryd that waits for the previous one answers
// besides its health: it is ready and runs no work yet, so a request it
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
func answersHeld(starts *factoryd.WorkStarts, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" && r.URL.Path != "/versionz" && !starts.Opened() {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "factoryd is waiting for the previous factoryd to end its sessions and has not started its work: send the request again in a few seconds", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// readyz answers once the store does: ok, then each pass's age since its
// newest end as pass_<name>_age_s, so a human and the status line see a
// stuck pass. A factoryd whose work has not started says so and names no
// pass: none has run.
func readyz(ping func(context.Context) error, starts *factoryd.WorkStarts, ages func(time.Time) map[string]time.Duration) http.HandlerFunc {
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
func rollRegistry(baseURL, token string) *factoryd.Registry {
	return &factoryd.Registry{BaseURL: baseURL, User: mustEnv("REGISTRY_READ_USER"), Password: token}
}

// signingKeys are the cosign public keys: COSIGN_PUB, main CI's
// (k8s/cosign.pub, ConfigMap image-signing), which the roller rolls only
// images signed with, and IMAGES_COSIGN_PUB, the images key's
// (k8s/images-cosign.pub, ConfigMap images-signing), which signs project
// images only. factoryd does not boot without either, nor with one key in
// both: neither may verify the other's images.
func signingKeys() (factory, images *ecdsa.PublicKey, err error) {
	factory, images = signingKey("COSIGN_PUB"), signingKey("IMAGES_COSIGN_PUB")
	if factory.Equal(images) {
		return nil, nil, errors.New("IMAGES_COSIGN_PUB holds the key of COSIGN_PUB: the images key signs project images only, the factory key factory images only")
	}
	return factory, images, nil
}

func signingKey(env string) *ecdsa.PublicKey {
	key, err := factoryd.ParseSigningKey([]byte(mustEnv(env)))
	if err != nil {
		log.Fatalf("%s: %v", env, err)
	}
	return key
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
		Budget: factoryd.TokenBudget{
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
		MaxHeartbeatThrottleInterval: factoryd.HeartbeatEvery,
		Interceptors:                 append([]interceptor.WorkerInterceptor{&factoryd.TerminalForgejoErrors{Scrub: scrub}}, extra...),
	}
}

// newChainPoller records every run-mode repository's chain (roadmap 297)
// and ends each covered merged card through end, the runner's EndCovered:
// the roll stays the factory's own repository's engine and writes none of
// it.
func newChainPoller(forgejo *factoryd.Forgejo, store *factoryd.PGStore, current func() policy.Version, workflows factoryd.BoundedWorkflows,
	timeline *factoryd.Timeline, own factoryd.Repo, end func(ctx context.Context, taskID string, run int64) error) *factoryd.ChainPoller {
	return &factoryd.ChainPoller{Forgejo: forgejo, Store: store, Projects: store, Policy: current,
		Workflows: workflows, Timeline: timeline, Own: own, End: end, Now: time.Now, Poll: 15 * time.Second}
}
