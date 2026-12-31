//go:build unix

// agent-worker is the in-sandbox half of the runner (architecture 6.4). It
// clones the task's repository, drives the opencode adapter against the
// model gateway with the projected task token, commits and pushes the
// result, and reports progress to factoryd as JSONL envelopes on stdout —
// stdout is the only channel out of the sandbox, so no egress rule beyond
// the allowlist is ever needed.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/doclinks"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/inroot"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "wait" {
		os.Exit(runWait(os.Args[2:], os.Stdout, time.Second))
	}
	log := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "agent-worker: "+format+"\n", args...)
	}
	code := run(log)
	os.Exit(code)
}

func run(log func(string, ...any)) int {
	initErr := becomeInit()
	mode := os.Getenv("MODE")
	switch {
	case (mode == "clone" || mode == "repro-fetch") && initErr != nil:
		// left for the worker container to report, like a failed fetch
		return recordFetch(log, workspace, initErr)
	case mode == "clone":
		return runClone(log, workspace)
	case mode == "repro-fetch":
		return runReproFetch(log, workspace)
	case mode == "repro":
		return runRepro(log, initErr, sandboxProbe)
	case mode == "proofs":
		return runProofs(log, initErr, sandboxProbe)
	}
	return runSession(context.Background(), log, workspace, os.Stdout, initErr, sandboxProbe)
}

// becomeInit checks the worker runs as its container's init and makes it
// non-dumpable. killOthers relies on every agent process being in this
// PID namespace and reparenting to the worker. The agent runs as the same
// uid; a non-dumpable worker keeps its /proc/1 (its memory holds the push
// token at the end) unreadable to it.
func becomeInit() error {
	if pid := os.Getpid(); pid != 1 {
		return fmt.Errorf("must run as the container's init (pid 1), runs as pid %d", pid)
	}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); errno != 0 {
		return fmt.Errorf("prctl PR_SET_DUMPABLE: %v", errno)
	}
	return nil
}

// session is what a session's start hands its run.
type session struct {
	env            workerEnv
	repoDir        string
	base, mainHead string
	brief          harness.TaskBrief
	// prompt is the session's prompt, built from brief and stored before
	// the run starts on it
	prompt  prompts.Prompt
	oc      *worker.Opencode
	gate    *pushGate
	wip     *wipServe
	end     *endGate      // a report session's, nil for a coding session
	ck      *checkpointer // nil for a report session
	tel     *sessionTelemetry
	outcome string // for the session's duration metric
	// commit and pushErr are the end push's, for the outcome
	commit  string
	pushErr error
	// closeTelemetry ends the session span and sends the last metrics,
	// once; stopMessages closes the message endpoint
	closeTelemetry, stopMessages func()
}

// runSession runs a session on the workspace ws, its envelopes on stdout;
// initErr is becomeInit's, and probe builds the egress probe of the
// sandbox its env describes. A step before the harness that fails ends
// the session with a result that names the step and its error.
func runSession(ctx context.Context, log func(string, ...any), ws string, stdout io.Writer, initErr error, probe func(workerEnv) egressProbe) int {
	s, err := start(ctx, log, ws, initErr, probe)
	defer s.closeTelemetry()
	defer s.stopMessages()
	if err != nil {
		log("%v", err)
		s.writeResult(stdout, startFailed(err))
		return 1
	}
	if s.env.report {
		return runReport(ctx, s, stdout, log)
	}
	emit := s.emitter(stdout)
	check := &repoCheck{dir: s.repoDir, limit: checkLimit, tree: s.ck.tree, emit: emit, log: log}
	s.oc.HandIn = handIn(s.oc.FactoryHandIn, s.wip.handIn, check.handIn, log)
	ckCtx, stopCheckpoints := context.WithCancel(ctx)
	ckDone := make(chan struct{})
	go func() {
		defer close(ckDone)
		s.ck.loop(ckCtx, checkpointEvery, emit, log)
	}()
	// factoryd stops a session (a supervisor decision, the wall-clock cap)
	// by deleting the pod: SIGTERM ends the agent, and its work in progress
	// is committed and pushed like a finished session's before the grace
	// period runs out.
	runCtx, stopRun := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer stopRun()
	endRun := s.tel.phase("run")
	guard := newWorkflowDirGuard(s.repoDir, s.oc.Message, log)
	res := s.oc.Run(runCtx, s.prompt, guard.wrap(s.emitter(stdout)))
	stopped := runCtx.Err() != nil
	stopCheckpoints()
	<-ckDone
	if err := killOthers(); err != nil {
		res = harness.Result{Success: false, Summary: "stop agent processes: " + err.Error()}
	}
	if res.Success || stopped {
		endRun(nil)
	} else {
		endRun(errors.New("the agent did not finish"))
	}
	s.wip.end()
	pushCtx, endPush := endsAfter(runCtx, stoppedPushWait)
	defer endPush()
	res = deliver(res, stopped, s.env, s.endPush(pushCtx, stdout, killOthers), emit)
	s.outcome = sessionOutcome(res, stopped, s.commit, s.pushErr)
	s.writeResult(stdout, res)
	if !res.Success {
		log("result: %s", res.Summary)
		return 1
	}
	return 0
}

// endPush is deliver's push: the session's end push of the env deliver
// hands it, its token asked for on stdout once kill stopped every agent
// process, a refused push re-asking for a fresh one. ctx ends its waits.
func (s *session) endPush(ctx context.Context, stdout io.Writer, kill func() error) func(workerEnv) (string, error) {
	return func(e workerEnv) (string, error) {
		end := s.tel.phase("push")
		s.commit, s.pushErr = commitAndPush(ctx, s.repoDir, e, s.base, s.mainHead, kill, func(commit string) (pushCred, error) {
			return s.gate.ask(ctx, commit, pushWait, stdout)
		})
		end(s.pushErr)
		return s.commit, s.pushErr
	}
}

// startError is the step of the session's start that failed, and why.
type startError struct {
	step string
	err  error
}

func (e startError) Error() string { return e.step + ": " + e.err.Error() }
func (e startError) Unwrap() error { return e.err }

// maxStartError bounds a start failure's text in its result: escaped as
// JSON, at most 6 bytes a byte, the line stays far under the 1 MiB that
// factoryd reads of one.
const maxStartError = 16 << 10

// startFailed is the result of a start that failed with err, a startError.
func startFailed(err error) harness.Result {
	var se startError
	errors.As(err, &se)
	text := err.Error()
	if len(text) > maxStartError {
		text = fmt.Sprintf("%s (cut from %d bytes)", textutil.Truncate(text, maxStartError), len(text))
	}
	return harness.Result{Success: false, Summary: "start failed: " + text, Step: se.step, Transient: errors.As(err, new(transient))}
}

// transient is a start failure a later start may not meet: a service the
// sandbox needs that did not answer, as while it restarts.
type transient struct{ error }

// start runs the session's steps before the harness, in order, on the
// workspace ws; an error is a startError. s is never nil: its closers
// undo what started.
func start(ctx context.Context, log func(string, ...any), ws string, initErr error, probe func(workerEnv) egressProbe) (s *session, err error) {
	s = &session{outcome: "failed", closeTelemetry: func() {}, stopMessages: func() {}}
	if initErr != nil {
		return s, startError{"init", initErr}
	}
	if s.env, err = loadEnv(); err != nil {
		return s, startError{"environment", err}
	}
	log("task %s session %s", s.env.taskID, s.env.sessionID)
	otelProviders, err := telemetry.Setup(ctx, "agent-worker")
	if err != nil {
		return s, startError{"telemetry", err}
	}
	if s.tel, err = newSessionTelemetry(otelProviders.Tracer, otelProviders.Meter, s.env.taskID, s.env.sessionID, s.env.model, s.env.step); err != nil {
		return s, startError{"telemetry", err}
	}
	s.tel.start()
	// factoryd deletes the pod once it reads the result line, so the session
	// span and the last metrics leave before it
	s.closeTelemetry = sync.OnceFunc(func() {
		s.tel.end(s.outcome)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		otelProviders.Shutdown(ctx) // #nosec G104 -- fire and forget: the last spans may be lost
	})
	endProbe := s.tel.phase("egress probe")
	err = probe(s.env).run(ctx)
	endProbe(err)
	if err != nil {
		return s, startError{worker.StepEgressProbe, err}
	}
	endBrief := s.tel.phase("brief")
	defer func() { endBrief(err) }()

	exe, err := os.Executable()
	if err == nil {
		err = useHarness(exe, s.env.home)
	}
	if err != nil {
		return s, startError{"harness", err}
	}
	if err := writeKubeconfig(s.env.home, s.env.gateKube, s.env.gateNamespaces); err != nil {
		return s, startError{"kubeconfig", err}
	}
	if dir := os.Getenv("CHECK_ARTIFACTS"); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil { // #nosec G703 -- the folder factoryd names in the pod's own spec
			return s, startError{"check folder", err}
		}
	}
	s.repoDir = filepath.Join(ws, "repo")
	if err := fetched(ws); err != nil {
		return s, startError{"clone", err}
	}
	if s.env.trunk, err = s.env.mergesAlso(s.repoDir); err != nil {
		return s, startError{"prepare repo", err}
	}
	if s.base, s.mainHead, err = prepareRepo(s.repoDir, s.env); err != nil {
		return s, startError{"prepare repo", err}
	}
	s.oc = &worker.Opencode{
		WorkDir:    s.repoDir,
		GatewayURL: s.env.gatewayURL,
		TokenFile:  s.env.tokenFile,
		Model:      s.env.model,
		Stronger:   s.env.strongerModel,
		Compaction: s.env.compactionModel,
		Budget:     worker.TokenBudget{AnswerTokens: s.env.answerTokens, HeadroomTokens: s.env.headroomTokens},
		Steps:      s.env.steps,
		StepChange: s.env.stepChange,
	}
	briefCtx, cancel := context.WithTimeout(ctx, briefWait)
	card, err := s.oc.CardText(briefCtx)
	cancel()
	if err != nil {
		return s, startError{"brief", transient{err}}
	}
	s.env.title, _, _ = strings.Cut(card, "\n")
	card, leftOut := fitCard(card, s.env.leftOut)
	s.brief = harness.TaskBrief{
		Step:           s.env.step,
		Objective:      card,
		Repository:     s.env.repository,
		SHA:            s.env.repoSHA,
		Findings:       s.env.findings,
		Answers:        s.env.answers,
		PosterInfo:     s.env.posterInfo,
		Author:         s.env.author,
		AuthorStanding: s.env.authorStanding,
		Report:         s.env.reportGuide,
		ReportMode:     s.env.report,
		Tools:          s.env.tools,
		CardRole:       s.env.cardRole,
		LeftOut:        leftOut,
		Facts:          s.env.facts,
		Image:          s.env.image,
	}
	s.brief.Docs, s.brief.DocsFailed = docsState(ws, s.env.docsDir)
	s.brief.Companions = companionsState(ws, s.env.companionDirs)
	resolveDocLinks(log, &s.brief, s.env.docsDir)
	if s.brief.Map, err = cardMap(s.repoDir, s.env.directories); err != nil {
		return s, startError{"repository map", err}
	}
	if s.brief.Map != "" {
		log("repository map: %d directories, %d bytes", len(s.env.directories), len(s.brief.Map))
	}
	if err := s.oc.Prepare(ctx, harness.SandboxEnv{}, s.brief); err != nil {
		return s, startError{"prepare brief", err}
	}
	s.gate = newPushGate()
	checkin := newCheckinServe(ws, log)
	wip := newWipServe(s.env, s.repoDir, s.base, s.mainHead, log)
	s.wip = wip
	if s.env.report {
		s.end = &endGate{}
	}
	stop, err := serveMessages(s.env.messageHash, s.gate, func(ctx context.Context, p prompts.Prompt, model string) error {
		if model != "" {
			s.oc.SetModel(model)
		}
		return s.oc.Message(ctx, p)
	}, checkin, wip, s.end, log)
	if err != nil {
		return s, startError{"message endpoint", err}
	}
	s.stopMessages = stop
	// the check-in runs before the coding conversation; its handover, when
	// one arrives within the wait, is the brief's first section
	push := checkin.waitBrief(log)
	s.brief.Handover, s.brief.Digest, s.brief.Prior, s.brief.Proofs, s.brief.Dropped, s.brief.Images = push.Handover, push.Digest, push.Prior, push.InClone, push.Removed, push.Images
	if !s.env.report {
		if s.ck, err = newCheckpointer(s.repoDir, s.env, s.base, s.mainHead); err != nil {
			return s, startError{"checkpoint store", err}
		}
	}
	// the start's last step: the first turn is the record of what the
	// session reads beside its step's standing text, and no session runs
	// on one the gateway did not keep
	if s.prompt, err = s.oc.Text(s.brief); err != nil {
		return s, startError{"brief", err}
	}
	storeCtx, cancel := context.WithTimeout(ctx, briefWait)
	err = s.oc.StoreText(storeCtx, s.prompt.Facts())
	cancel()
	if err != nil {
		return s, startError{"brief", transient{err}}
	}
	return s, nil
}

// handIn is the session's hand-in: factoryd's refusal, which names the
// review findings the session has not answered, beside the worker's own
// refusal of the work, and when neither refuses, the repository's check's.
// A session that hands in against the refusal it just got gets the check too.
// A factoryd that does not answer within handInWait refuses nothing.
func handIn(factory func(context.Context) (string, error), work, check func(context.Context) string, log func(string, ...any)) func(context.Context) string {
	last := ""
	return func(ctx context.Context) string {
		askCtx, cancel := context.WithTimeout(ctx, handInWait)
		f, err := factory(askCtx)
		cancel()
		if err != nil {
			log("hand-in: %v", err)
		}
		refusal := strings.Join(slices.DeleteFunc([]string{f, work(ctx)}, func(s string) bool { return s == "" }), "\n\n")
		if ctx.Err() != nil {
			return refusal
		}
		insists := refusal == last
		last = refusal
		if refusal != "" && !insists {
			return refusal
		}
		return check(ctx)
	}
}

// handInWait bounds factoryd's part of the hand-in.
const handInWait = 30 * time.Second

// briefWait bounds the read of the card's brief and the store of the
// session's text, each: past the time the gateway waits for factoryd
// (gateway.FactorydTimeout), so a gateway that holds either fails the start as a service that
// may answer later does.
const briefWait = policy.ToolCallLimit

// maxCard bounds the card's brief in the session's text, as an
// environment variable once bounded the issue's text: the rest is the
// card's and the issue's, and leftOut says so.
const maxCard = 128 << 10

// fitCard is card within maxCard, and leftOut with the note on what the
// bound left out.
func fitCard(card string, leftOut []string) (string, []string) {
	if len(card) <= maxCard {
		return card, leftOut
	}
	cut := textutil.Truncate(card, maxCard-len("…"))
	return cut, append(slices.Clip(leftOut), fmt.Sprintf("the card's brief past its first %d of %d bytes", len(cut)-len("…"), len(card)))
}

// runReport runs a report session: the agent writes, nothing is committed
// or pushed, and its last message is the result's summary, which factoryd
// posts on the issue. A stopped session reports what it has. A session
// factoryd ends once it stored the answer (POST /end) reports the summary
// factoryd sent.
func runReport(ctx context.Context, s *session, stdout io.Writer, log func(string, ...any)) int {
	emit := s.emitter(stdout)
	sigCtx, stopRun := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer stopRun()
	runCtx, cancel := context.WithCancel(sigCtx)
	defer cancel()
	s.end.arm(cancel)
	endRun := s.tel.phase("run")
	stopped := func() bool { return sigCtx.Err() != nil }
	res := s.end.result(s.oc.Run(runCtx, s.prompt, s.end.finished(emit, stopped)), stopped())
	if err := killOthers(); err != nil {
		res = harness.Result{Success: false, Summary: "stop agent processes: " + err.Error()}
	}
	if res.Success {
		endRun(nil)
		s.outcome = "reported"
	} else {
		endRun(errors.New("the agent did not finish"))
	}
	s.writeResult(stdout, res)
	if !res.Success {
		log("result: %s", res.Summary)
		return 1
	}
	return 0
}

// scrub masks the session's own tokens in a line for factoryd: its read
// token, and its push token once factoryd sent it. Only the values go:
// factoryd's record scrub judges the rest and keeps the content hashes.
func (s *session) scrub(line string) string {
	push := ""
	if s.gate != nil {
		push = s.gate.sent()
	}
	return redact.New(s.env.repoToken, push).Values(line)
}

// emitter writes each event on w as one line, after the session's
// telemetry observes it, the session's own tokens masked.
func (s *session) emitter(w io.Writer) func(harness.Event) {
	var mu sync.Mutex
	return func(ev harness.Event) {
		s.tel.observe(ev)
		line, err := json.Marshal(harness.WorkerEnvelope{Type: "event", Event: &ev})
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintln(w, s.scrub(string(line)))
	}
}

// writeResult ends the session's telemetry, then writes the result
// envelope, the session's own tokens masked: factoryd deletes the pod once
// it reads that line.
func (s *session) writeResult(w io.Writer, res harness.Result) {
	s.closeTelemetry()
	line, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &res})
	fmt.Fprintln(w, s.scrub(string(line)))
}

// sessionOutcome is the session's outcome for its duration metric.
func sessionOutcome(res harness.Result, stopped bool, commit string, pushErr error) string {
	switch {
	case pushErr != nil:
		return "failed"
	case res.Success && commit != "":
		return "pushed"
	case res.Success:
		return "no_changes"
	case stopped:
		return "stopped"
	}
	return "failed"
}

// endsAfter is a context that ends wait after stop has ended.
func endsAfter(stop context.Context, wait time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(stop))
	context.AfterFunc(stop, func() { time.AfterFunc(wait, cancel) })
	return ctx, cancel
}

// deliver pushes the session's work at every end: a finished session's
// result, a stopped or failed session's work in progress, and says so in
// the result; a failed session's summary keeps its failure. Only a session
// that ended well found an interim start's work done and lands its finished
// commit on it.
func deliver(res harness.Result, stopped bool, e workerEnv, push func(workerEnv) (string, error), emit func(harness.Event)) harness.Result {
	failed, branch := !res.Success && !stopped, e.branch
	e.startWip = e.startWip && res.Success && !stopped
	res.Stopped = stopped
	commit, err := push(e)
	switch {
	case err != nil:
		emit(harness.Event{Time: time.Now(), Kind: harness.EventPushFailed, Detail: map[string]any{"branch": branch, "error": err.Error()}})
		summary := "push failed: " + err.Error()
		if failed {
			summary = res.Summary + "; " + summary
		}
		return harness.Result{Success: false, Summary: summary, Stopped: stopped}
	case commit != "":
		emit(harness.Event{Time: time.Now(), Kind: harness.EventPushed, Detail: map[string]any{"branch": branch, "commit": commit}})
	}
	switch {
	case failed && commit != "":
		res.Summary += "; work in progress pushed to " + branch + " at " + commit
	case failed:
	case res.Success && commit != "":
		res.Summary = "pushed branch " + branch + " at " + commit
	case res.Success:
		res.Summary = "no changes to push"
	case commit != "":
		res.Summary = "stopped; work in progress pushed to " + branch + " at " + commit
	default:
		res.Summary = "stopped; no work in progress to push"
	}
	return res
}

// killOthers SIGKILLs every other process in the container and reaps them.
// The worker is init, so every orphan the agent leaves reparents to it, and
// wait4 answering ECHILD means no other process is left. Nothing the agent
// started, including one that left opencode's process group, survives.
func killOthers() error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := syscall.Kill(-1, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			return fmt.Errorf("kill(-1): %w", err)
		}
		for {
			pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
			if err == syscall.ECHILD {
				return nil
			}
			if err != nil && err != syscall.EINTR {
				return fmt.Errorf("wait4: %w", err)
			}
			if pid <= 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			return errors.New("agent processes survive SIGKILL")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// useHarness readies the harness the pod's harness volume holds beside
// the worker's executable exe, whatever the image: opencode resolves from
// exe's directory first, and, as the pod mounts an emptyDir over HOME,
// the opencode bake one level up fills home's opencode config when home
// has none.
func useHarness(exe, home string) error {
	bin := filepath.Dir(exe)
	if err := os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		return err
	}
	config := filepath.Join(home, ".config", "opencode")
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		return nil
	}
	return os.CopyFS(config, os.DirFS(filepath.Join(bin, "..", "opencode-home", ".config", "opencode")))
}

// kubeconfig is the agent's kubeconfig: one cluster, the gate's kubectl
// proxy, and one context that selects it and names no user, so the agent's
// kubectl holds no credential and reads through the gate's token alone. The
// context's namespace is the first of the gate's, as the cluster names none.
const kubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: gate
  cluster:
    server: %s
contexts:
- name: gate
  context:
    cluster: gate%s
current-context: gate
`

// writeKubeconfig writes the kubeconfig of home for the gate's proxy at
// server (GATE_KUBE), its context in the first of namespaces
// (GATE_NAMESPACES, space-separated). Without a server it writes nothing.
func writeKubeconfig(home, server, namespaces string) error {
	if server == "" {
		return nil
	}
	namespace := ""
	if first := strings.Fields(namespaces); len(first) > 0 {
		namespace = "\n    namespace: " + first[0]
	}
	dir := filepath.Join(home, ".kube")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config"), []byte(fmt.Sprintf(kubeconfig, server, namespace)), 0o600)
}

const (
	workspace = "/workspace"
	// pushWait bounds the wait for factoryd's push token, and the tries of
	// a push that Forgejo does not answer: past the 5 minutes a restart of
	// either may take
	pushWait = 6 * time.Minute
	// stoppedPushWait is what is left of both waits once factoryd stopped
	// the session: the pod's 60 s grace period also holds the commit, the
	// push and the result
	stoppedPushWait = 30 * time.Second
	// pushReasks bounds the fresh asks after a refused push: each ask
	// factoryd answers with a token minted under a fresh name, so a push
	// refused as a revoked credential — a concurrent cleanup's revoke —
	// retries the push, not the work, on up to 3 more tokens, then fails
	// naming the refused credential.
	pushReasks = 3
)

// pushWaits are the waits of a push that Forgejo does not answer. A var, so
// a test runs them on its own clock.
var pushWaits = func() retry.Waits {
	return retry.Waits{By: time.Now().Add(pushWait), First: 2 * time.Second, Most: 30 * time.Second}
}

// workerEnv is the session's contract with factoryd. repoURL/repoToken read
// the task's repository and the bot's fork, in the clone init container
// only; pushURL/pushToken write the task branch to the fork, the only place
// a worker can write, with the token factoryd posts at the push.
type workerEnv struct {
	taskID, sessionID, repository, repoSHA, branch string
	// into (MERGES_INTO) is the branch the card's pull request merges into
	// when that is not main
	into string
	// also (MERGES_ALSO) is the branch the session may have to merge beside into:
	// main for a stage's card, the stage's branch for the card that lands it, ""
	// for any other. trunk is its commit at the clone, recorded before the agent
	// can move it
	also, trunk string
	// title is the card's title, the first line of its brief, which the
	// session reads from the gateway; the commit's subject
	title string
	// startWip (START_WIP) says repoSHA is an interim push's commit: a
	// session that changes nothing still lands one finished commit on it
	startWip                               bool
	repoURL, repoToken, pushURL, pushToken string
	gatewayURL, tokenFile, model           string
	strongerModel                          string
	// compactionModel (COMPACTION_MODEL) is the model opencode compacts
	// the session on, "" for the session's own
	compactionModel                      string
	answerTokens, headroomTokens         int
	steps                                int
	findings, answers, posterInfo, tools []string
	author, authorStanding               string
	home                                 string
	// messageHash is sha256 of the session's message bearer, which only
	// factoryd holds
	messageHash [32]byte
	// report marks a report session (MODE report): no push URL or token,
	// nothing pushed, the last message the result; reportGuide is the text
	// its brief ends with (REPORT_GUIDE), "" for none
	report      bool
	reportGuide string
	// cardRole is a plan's card's role (CARD_ROLE)
	cardRole string
	// step is the session's prompt step (STEP), whose profile gives the
	// session its system prompt, its tools and its first turn
	step string
	// stepChange is the project's change to step's profile (STEP_CHANGE);
	// the zero change without one
	stepChange policy.StepChange
	// directories are the card's (DIRECTORIES), for the brief's map
	directories []string
	// migrationGlobs are the policy's migration directory globs
	// (MIGRATION_GLOBS) the push guard judges migration names against
	migrationGlobs []string
	// pinFiles (PIN_FILES) are the files the push guard refuses a change
	// to: an update card's pin files, none for any other card
	pinFiles []string
	// leftOut are factoryd's notes on what the env could not carry
	// (LEFT_OUT), for the brief
	leftOut []string
	// facts (FACTS) is factoryd's line for the brief
	facts string
	// gitTrace is a test's GIT_TRACE2 settings for every worker git; nil
	// in a pod
	gitTrace []string
	// image (IMAGE_MANIFEST) is what the session's project image holds;
	// nil on the factory's image
	image *imagegen.Manifest
	// pull is the pull request a carry card carries (PULL), whose head the
	// clone fetches as branch pull/<pull>
	pull string
	// taskPR is the task's own pull request (TASK_PR): a closed one's head
	// stays on the task's repository after its branch left the fork
	taskPR string
	// branches (BRANCHES) are the fork's branches a replan's planner
	// clones, each <fork branch>:<local branch>
	branches []string
	// docsDir (DOCS_DIR) is where the clone put the project's document
	// repository; "" when the project has none
	docsDir string
	// docsURL (DOCS_URL) is the clone container's source for it
	docsURL string
	// companions (COMPANIONS) are the clone container's sources for the
	// project's sandbox companions; nil without any
	companions []string
	// companionDirs (COMPANION_DIRS) are where the clone put the project's
	// sandbox companions, one directory each; nil without any
	companionDirs []string
	// egressCanary (EGRESS_CANARY, a name and a port) and egressDirectIP
	// (EGRESS_DIRECT_IP, an IP and a port) are public targets the egress
	// probe must not reach
	egressCanary, egressDirectIP string
	// gateKube (GATE_KUBE) is the kubectl proxy of the project's gate, the
	// server of the kubeconfig the start writes; "" writes none
	gateKube string
	// gateNamespaces (GATE_NAMESPACES) are the namespaces the gate reads
	gateNamespaces string
}

func loadEnv() (workerEnv, error) {
	var e workerEnv
	str := func(name string) string { return os.Getenv(name) }
	e.taskID = str("TASK_ID")
	e.sessionID = str("SESSION_ID")
	e.repository = str("REPOSITORY")
	e.repoSHA = str("REPO_SHA")
	e.startWip = str("START_WIP") == "1"
	e.branch, e.into = str("BRANCH"), str("MERGES_INTO")
	e.also = str("MERGES_ALSO")
	messageHash := str("MESSAGE_TOKEN_SHA256")
	// opencode inherits this process's environment
	os.Unsetenv("MESSAGE_TOKEN_SHA256")
	e.pushURL = str("PUSH_URL")
	e.gatewayURL = str("GATEWAY_URL")
	e.tokenFile = str("TOKEN_FILE")
	e.model = str("MODEL")
	e.strongerModel = str("STRONGER_MODEL")
	e.compactionModel = str("COMPACTION_MODEL")
	e.home = str("HOME")
	e.author, e.authorStanding = str("AUTHOR"), str("AUTHOR_STANDING")
	e.cardRole = str("CARD_ROLE")
	e.step = str("STEP")
	e.docsDir = str("DOCS_DIR")
	e.companionDirs = strings.Fields(str("COMPANION_DIRS"))
	e.facts = str("FACTS")
	e.egressCanary, e.egressDirectIP = str("EGRESS_CANARY"), str("EGRESS_DIRECT_IP")
	e.gateKube = str("GATE_KUBE")
	e.gateNamespaces = str("GATE_NAMESPACES")
	required := map[string]string{
		"TASK_ID": e.taskID, "REPOSITORY": e.repository, "STEP": e.step,
		"BRANCH": e.branch, "GATEWAY_URL": e.gatewayURL, "TOKEN_FILE": e.tokenFile, "MODEL": e.model,
		"EGRESS_CANARY": e.egressCanary, "EGRESS_DIRECT_IP": e.egressDirectIP,
	}
	if str("MODE") == "report" {
		e.report, e.reportGuide = true, str("REPORT_GUIDE")
	} else {
		required["PUSH_URL"] = e.pushURL
	}
	for name, val := range required {
		if val == "" {
			return e, fmt.Errorf("%s is required", name)
		}
	}
	if e.home == "" {
		e.home = "/home/worker"
	}
	if err := worker.CheckEgressTargets(e.egressCanary, e.egressDirectIP); err != nil {
		return e, fmt.Errorf("EGRESS_CANARY, EGRESS_DIRECT_IP: %w", err)
	}
	var err error
	if e.messageHash, err = parseHash(messageHash); err != nil {
		return e, err
	}
	if e.answerTokens, err = strconv.Atoi(str("ANSWER_TOKENS")); err != nil {
		return e, fmt.Errorf("ANSWER_TOKENS: %w", err)
	}
	if e.headroomTokens, err = strconv.Atoi(str("HEADROOM_TOKENS")); err != nil {
		return e, fmt.Errorf("HEADROOM_TOKENS: %w", err)
	}
	if e.steps, err = strconv.Atoi(str("STEPS")); err != nil || e.steps <= 0 {
		return e, fmt.Errorf("STEPS must be a positive step cap, is %q", str("STEPS"))
	}
	// FINDINGS, ANSWERS, POSTER_INFO, TOOLS, DIRECTORIES, MIGRATION_GLOBS, PIN_FILES and LEFT_OUT arrive as JSON arrays; absent means none.
	for name, dst := range map[string]*[]string{"FINDINGS": &e.findings, "ANSWERS": &e.answers, "POSTER_INFO": &e.posterInfo, "TOOLS": &e.tools,
		"DIRECTORIES": &e.directories, "MIGRATION_GLOBS": &e.migrationGlobs, "PIN_FILES": &e.pinFiles, "LEFT_OUT": &e.leftOut} {
		if raw := str(name); raw != "" {
			if err := json.Unmarshal([]byte(raw), dst); err != nil {
				return e, fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	if raw := str("IMAGE_MANIFEST"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &e.image); err != nil {
			return e, fmt.Errorf("IMAGE_MANIFEST: %w", err)
		}
	}
	if raw := str("STEP_CHANGE"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &e.stepChange); err != nil {
			return e, fmt.Errorf("STEP_CHANGE: %w", err)
		}
	}
	return e, nil
}

func authHeader(token string) string {
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
}

// safeGit is prepended to every worker git command: agent-planted hooks and
// fsmonitor never run, and no git runs in a repository's alternate to list
// its refs, under the alternate's own config and without these flags.
// "-c" reaches nested gits through GIT_CONFIG_PARAMETERS, except upload-pack
// on a local fetch: git clears that variable for it, so uploadPack puts the
// flags on its command line.
var safeGit = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.alternateRefsCommand=true"}

var uploadPack = "--upload-pack=git " + strings.Join(safeGit, " ") + " upload-pack"

// git runs a token-free git command. HOME is agent-writable, so global and
// system config are ignored.
func (e workerEnv) git(dir string, args ...string) (string, error) {
	return e.runGit(dir, nil, args...)
}

// gitAuth runs git with token as an http.extraHeader in the environment
// (never args, never a config file). Only the clone init container, where
// no agent runs, and the final push from the worker's own repo, after
// every agent process is dead, use it.
func (e workerEnv) gitAuth(token, dir string, args ...string) error {
	_, err := e.runGit(dir, []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=" + authHeader(token),
	}, args...)
	return err
}

// runClone is the clone init container's mode, into ws: it alone holds
// the read token, on the task's repository, the bot's fork, the project's
// document repository (DOCS_URL) and its companions (COMPANIONS), whose
// clone failing is recorded for the brief and does not fail the session.
func runClone(log func(string, ...any), ws string) int {
	v, err := required("REPO_URL", "REPO_TOKEN", "BRANCH")
	var branches []string
	if err == nil {
		branches, err = branchPairs(os.Getenv("BRANCHES"))
	}
	if err == nil {
		e := workerEnv{repoURL: v["REPO_URL"], repoToken: v["REPO_TOKEN"], branch: v["BRANCH"], repoSHA: os.Getenv("REPO_SHA"), into: os.Getenv("MERGES_INTO"), pushURL: os.Getenv("PUSH_URL"), pull: os.Getenv("PULL"), taskPR: os.Getenv("TASK_PR"), docsURL: os.Getenv("DOCS_URL"), companions: strings.Fields(os.Getenv("COMPANIONS")), branches: branches}
		repoDir := filepath.Join(ws, "repo")
		err = cloneBase(e, repoDir)
		if err == nil {
			fetchBranches(log, e, repoDir)
		}
		if err == nil && e.docsURL != "" {
			recordDocs(log, ws, cloneDocs(e, filepath.Join(ws, "docs")))
		}
		for _, url := range e.companions {
			// a companion is code and config the agent reads, not
			// documents: every file of it, no sparse filter
			name := strings.TrimSuffix(filepath.Base(url), ".git")
			if cerr := e.gitAuth(e.repoToken, "", "clone", "-q", "--depth", "1", url, filepath.Join(ws, "companions", name)); cerr != nil {
				recordCompanion(log, ws, name, cerr)
			}
		}
	}
	return recordFetch(log, ws, err)
}

// branchPair is one BRANCHES entry: two plain branch names.
var branchPair = regexp.MustCompile(`^[A-Za-z0-9._/-]+:[A-Za-z0-9._/-]+$`)

// branchPairs reads BRANCHES, space-separated <fork branch>:<local branch>
// pairs.
func branchPairs(raw string) ([]string, error) {
	pairs := strings.Fields(raw)
	for _, p := range pairs {
		if !branchPair.MatchString(p) || strings.Contains(p, "..") {
			return nil, fmt.Errorf("BRANCHES: %q is not <fork branch>:<local branch> of two plain branch names", p)
		}
	}
	return pairs, nil
}

// fetchBranches fetches each of e's branch pairs from the fork into the
// clone at repoDir with the read token. A branch the fork does not hold
// is logged and left out.
func fetchBranches(log func(string, ...any), e workerEnv, repoDir string) {
	for _, p := range e.branches {
		src, dst, _ := strings.Cut(p, ":")
		if err := e.gitAuth(e.repoToken, repoDir, "fetch", "-q", e.pushURL, "+refs/heads/"+src+":refs/heads/"+dst); err != nil {
			log("branch %s is not on the fork: %v", src, err)
		}
	}
}

// docPatterns are the files the document clone keeps: text, for reading.
var docPatterns = []string{"*.md", "*.html", "*.js", "*.css", "*.yaml", "*.yml", "*.txt", "*.json", "*.svg"}

// cloneDocs clones the default branch of the document repository
// into dir, shallow and partial, and checks out the text files only: the
// repository's images are most of its size. The checkout fetches the
// blobs, so it carries the token too.
func cloneDocs(e workerEnv, dir string) error {
	if err := e.gitAuth(e.repoToken, "", "clone", "-q", "--depth", "1", "--filter=blob:none", "--no-checkout", e.docsURL, dir); err != nil {
		return err
	}
	if _, err := e.git(dir, append([]string{"sparse-checkout", "set", "--no-cone"}, docPatterns...)...); err != nil {
		return err
	}
	return e.gitAuth(e.repoToken, dir, "checkout", "-q")
}

// docsFailed is where the clone container leaves why the document
// repository could not be cloned.
func docsFailed(ws string) string { return filepath.Join(ws, "docs-failed") }

func recordDocs(log func(string, ...any), ws string, err error) {
	if err == nil {
		return
	}
	if werr := os.WriteFile(docsFailed(ws), []byte(err.Error()), 0o600); werr != nil {
		log("record the document clone failure %q: %v", err, werr)
	}
}

// companionFailed is where the clone container leaves why companion name
// could not be cloned, beside its directory.
func companionFailed(ws, name string) string { return filepath.Join(ws, "companions", name+".failed") }

func recordCompanion(log func(string, ...any), ws, name string, err error) {
	if werr := os.WriteFile(companionFailed(ws, name), []byte(err.Error()), 0o600); werr != nil {
		log("record the companion %s clone failure %q: %v", name, err, werr)
	}
}

// companionsState is what the brief says of each companion: where its
// clone is, or why it could not be read, one line each.
func companionsState(ws string, dirs []string) []string {
	var lines []string
	for _, dir := range dirs {
		name := filepath.Base(dir)
		why, err := os.ReadFile(companionFailed(ws, name))
		switch {
		case err == nil:
			lines = append(lines, name+" could not be read: "+textutil.Truncate(strings.TrimSpace(string(why)), 400))
		case errors.Is(err, fs.ErrNotExist):
			lines = append(lines, name+" at "+dir)
		default:
			lines = append(lines, name+" could not be read: "+err.Error())
		}
	}
	return lines
}

// docsState is what the brief says of the document repository: cloned
// (docsDir set and no failure recorded), or why it was not.
func docsState(ws, docsDir string) (cloned bool, failed string) {
	if docsDir == "" {
		return false, ""
	}
	why, err := os.ReadFile(docsFailed(ws))
	switch {
	case err == nil:
		return false, textutil.Truncate(strings.TrimSpace(string(why)), 400)
	case errors.Is(err, fs.ErrNotExist):
		return true, ""
	default:
		return false, err.Error()
	}
}

// resolveDocLinks sets the brief's DocLinks from the clone at docsDir
// when the brief has one (factoryd.InboundBrief drops them for an
// untrusted author's card). A clone it cannot walk leaves them nil.
func resolveDocLinks(log func(string, ...any), brief *harness.TaskBrief, docsDir string) {
	if !brief.Docs {
		return
	}
	var tree []string
	err := filepath.WalkDir(docsDir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && d.Name() == ".git":
			return filepath.SkipDir
		case p == docsDir, d.Type()&fs.ModeSymlink != 0:
			return nil
		}
		rel, err := filepath.Rel(docsDir, p)
		if err == nil {
			tree = append(tree, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		log("document links: %v", err)
		return
	}
	brief.DocLinks = doclinks.Lines(brief.Objective, tree, docsDir)
}

// mergesInto is the branch the session's work merges into.
func (e workerEnv) mergesInto() string { return cmp.Or(e.into, kernel.MainBranch) }

// cloneBase clones the task's repository at its base, with the head of a
// carried pull request as branch pull/<n>, and, when the session resumes a
// branch head that only the fork holds, fetches that branch from the fork,
// all with the read token. A closed pull request's branch can be gone from
// the fork (roadmap 214): its head then comes from the task's repository,
// which keeps it as refs/pull/<n>/head. The headers stay out of .git/config.
func cloneBase(e workerEnv, repoDir string) error {
	if err := e.gitAuth(e.repoToken, "", "clone", "-q", e.repoURL, repoDir); err != nil {
		return err
	}
	// origin/HEAD is the branch the work merges into, which the push rules and
	// the repository's own check compare it with
	if e.into != "" {
		if _, err := e.git(repoDir, "remote", "set-head", "origin", e.into); err != nil {
			return err
		}
	}
	if e.pull != "" {
		if err := e.gitAuth(e.repoToken, repoDir, "fetch", "-q", e.repoURL, "+refs/pull/"+e.pull+"/head:refs/heads/pull/"+e.pull); err != nil {
			return err
		}
	}
	if e.repoSHA == "" {
		return nil
	}
	if _, err := e.git(repoDir, "cat-file", "-e", e.repoSHA+"^{commit}"); err == nil {
		return nil
	}
	err := e.gitAuth(e.repoToken, repoDir, "fetch", "-q", e.pushURL, "refs/heads/"+e.branch)
	if err == nil {
		return nil
	}
	if e.taskPR == "" {
		return fmt.Errorf("the start %s is on no branch the session can fetch: %w", e.repoSHA, err)
	}
	if perr := e.gitAuth(e.repoToken, repoDir, "fetch", "-q", e.repoURL, "+refs/pull/"+e.taskPR+"/head:refs/heads/"+e.branch); perr != nil {
		return fmt.Errorf("the start %s is on neither the fork's branch %s (%v) nor pull request #%s's head (%w)", e.repoSHA, e.branch, err, e.taskPR, perr)
	}
	if _, err := e.git(repoDir, "cat-file", "-e", e.repoSHA+"^{commit}"); err != nil {
		return fmt.Errorf("pull request #%s's head does not hold the start %s, and the fork's branch %s is gone", e.taskPR, e.repoSHA, e.branch)
	}
	return nil
}

func (e workerEnv) runGit(dir string, env []string, args ...string) (string, error) {
	return e.runGitCtx(context.Background(), dir, env, args...)
}

// maxGitOutput bounds what one worker git command may print into memory.
const maxGitOutput = 1 << 20

// gitBin is the image's own git: PATH leads with the agent-writable
// /cache/go/bin, where a planted git would otherwise take the push's call.
const gitBin = "/usr/bin/git"

// gitEnv is the whole environment of the worker's git, extra last: none
// of the image's, whose proxy, preload or git variables would reach the
// token's header.
func gitEnv(extra []string) []string {
	return append([]string{
		"PATH=/usr/bin:/bin",
		"HOME=" + os.Getenv("HOME"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}, extra...)
}

// runGitCtx answers git's stdout: a warning git prints on success, such as
// commit-tree's "duplicate parent ... ignored", stays out of the commit id
// a caller reads. A failure carries both streams, the token scrubbed,
// because worker stderr reaches the factoryd log.
func (e workerEnv) runGitCtx(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	out, cut, err := e.runGitCapped(ctx, dir, env, maxGitOutput, args...)
	if err != nil {
		return "", err
	}
	if cut {
		return "", fmt.Errorf("git %s: output past %d bytes", strings.Join(args, " "), maxGitOutput)
	}
	return strings.TrimSpace(out), nil
}

// runGitCapped answers git's raw stdout up to max bytes, and whether git
// printed more, for a caller that can use the first max bytes; a failed
// command's too, beside its error.
func (e workerEnv) runGitCapped(ctx context.Context, dir string, env []string, max int, args ...string) (out string, cut bool, err error) {
	cmd := exec.CommandContext(ctx, gitBin, append(append([]string(nil), safeGit...), args...)...) // #nosec G204 -- exec.CommandContext, no shell; args are fixed git subcommands plus this worker's own task-scoped values
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(gitEnv(e.gitTrace), env...)
	stdout, stderr := &capBuffer{max: max}, &capBuffer{max: max}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// a program git started can outlive it holding the pipes
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		scrub := redact.New(e.repoToken, e.pushToken).String
		return stdout.String(), stdout.cut, fmt.Errorf("git %s: %w: %s", scrub(strings.Join(args, " ")), err, scrub(strings.TrimSpace(stdout.String()+"\n"+stderr.String())))
	}
	return stdout.String(), stdout.cut, nil
}

// capBuffer keeps the first max bytes written to it and says whether it cut.
type capBuffer struct {
	bytes.Buffer
	max int
	cut bool
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		b.cut = true
	}
	b.Buffer.Write(p[:min(len(p), max(0, b.max-b.Len()))])
	return len(p), nil
}

// ReadFrom keeps io.Copy (os/exec's writer path) on Write: the buffer's own
// ReadFrom would grow past max unseen.
func (b *capBuffer) ReadFrom(r io.Reader) (int64, error) {
	var n int64
	p := make([]byte, 32<<10)
	for {
		k, err := r.Read(p)
		if k > 0 {
			n += int64(k)
			if _, werr := b.Write(p[:k]); werr != nil {
				return n, werr
			}
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// prepareRepo puts the clone on the task branch at the task SHA and returns
// that base commit and the head at the clone of the branch the work merges
// into (origin/HEAD), main or the card's stage's, recorded
// before the agent can move it. The commit identity goes into the repo
// config so the agent's own commits carry it too.
func prepareRepo(repoDir string, e workerEnv) (base, mainHead string, err error) {
	// the adapter writes brief.json into the work tree; keep it out of the agent's own commits
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "info", "exclude"), []byte("/brief.json\n"), 0o600); err != nil {
		return "", "", err
	}
	if mainHead, err = e.git(repoDir, "rev-parse", "--verify", "refs/remotes/origin/HEAD^{commit}"); err != nil {
		return "", "", err
	}
	steps := [][]string{{"config", "user.name", botName}, {"config", "user.email", botEmail}}
	if e.repoSHA != "" {
		steps = append(steps, []string{"checkout", "-q", e.repoSHA})
	}
	steps = append(steps, []string{"checkout", "-q", "-B", e.branch})
	for _, args := range steps {
		if _, err := e.git(repoDir, args...); err != nil {
			return "", "", err
		}
	}
	base, err = e.git(repoDir, "rev-parse", "HEAD")
	return base, mainHead, err
}

// mergesAlso is the commit of e.also in the clone, "" for no such branch.
func (e workerEnv) mergesAlso(repoDir string) (string, error) {
	if e.also == "" {
		return "", nil
	}
	return e.git(repoDir, "rev-parse", "--verify", "refs/remotes/origin/"+e.also+"^{commit}")
}

// cardMap is the brief's repository map of the card's directories in the
// clone, read at the session's start commit before the agent runs and
// before brief.json lands in the work tree.
func cardMap(repoDir string, dirs []string) (string, error) {
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return worker.RepoMap(inroot.FS(root), dirs), nil
}

const (
	botName  = "factory-agent"
	botEmail = "factory-agent@factory.local"
)

// commitAndPush never runs a token-bearing git in the agent's repo, whose
// config, hooks and work tree the agent controls. A fresh worker repo
// fetches the agent's HEAD, the start and mainHead (main at the clone) by
// their ids, stages the agent's work tree on top under the worker's own
// config (so no agent filter, hook or fsmonitor runs), commits any
// leftovers, and pushes to the task URL if the result moved past base,
// with the credential pushToken gets for the commit: a push refused as a
// dead credential re-asks — each ask's token factoryd mints fresh — so the
// push retries, the work does not (issue 1836). A push that fails on the
// way to Forgejo is tried again (pushWaits) until ctx ends: it is forced,
// so one that landed unseen lands again as it is. killAgent runs before
// pushToken, so no agent process is alive once a token is in the worker.
// Returns the pushed commit, empty when there was nothing to push.
func commitAndPush(ctx context.Context, agentRepo string, e workerEnv, base, mainHead string, killAgent func() error, pushToken func(commit string) (pushCred, error)) (string, error) {
	own, err := os.MkdirTemp(filepath.Dir(agentRepo), ".push-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(own)
	if _, err := e.git(own, "init", "-q"); err != nil {
		return "", err
	}
	// the adapter writes brief.json into the work tree; it must never be committed
	if err := os.WriteFile(filepath.Join(own, ".git", "info", "exclude"), []byte("/brief.json\n"), 0o600); err != nil {
		return "", err
	}
	// the start commit and main too: an agent that reset its branch may no
	// longer have them in its HEAD's history
	refs := []string{"+HEAD:refs/heads/agent", "+" + base + ":refs/heads/start", "+" + mainHead + ":refs/heads/main"}
	if e.trunk != "" {
		refs = append(refs, "+"+e.trunk+":refs/heads/trunk")
	}
	if _, err := e.git(own, append([]string{"fetch", "-q", "--no-tags", uploadPack, agentRepo}, refs...)...); err != nil {
		return "", err
	}
	tree, err := stageWorkTree(own, agentRepo, e)
	if err != nil {
		return "", err
	}
	baseTree, err := e.git(own, "rev-parse", base+"^{tree}")
	if err != nil {
		return "", err
	}
	agent, err := e.git(own, "rev-parse", "refs/heads/agent")
	if err != nil {
		return "", err
	}
	bases := worker.ReadMainBases(pushRulesGit{context.Background(), e}, own, base, mainHead, agent)
	bases.Into = e.into
	// a session that leaves its start's tree has nothing to push, unless it
	// merged main's newer commits onto the branch's own: that merge commit
	// is what lets the pull request merge, also when its tree is the start's
	start, tip := pulledMain(pushRulesGit{context.Background(), e}, own, bases)
	idle := !e.startWip && (tip == "" || start == base)
	if tree == baseTree && idle {
		return "", nil
	}
	if err := killAgent(); err != nil {
		return "", fmt.Errorf("stop agent processes: %w", err)
	}
	// The fetch ran upload-pack under the agent's repo config, so the worker
	// repo's config is not trusted either: the commit and the token-bearing
	// push run from a fresh repo made after every agent process is dead,
	// borrowing the worker repo's objects only.
	send, err := os.MkdirTemp(filepath.Dir(agentRepo), ".send-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(send)
	// a plain repo, not bare: the line-bound rule's read-tree merge needs
	// a work tree to run in
	if _, err := e.git("", "init", "-q", send); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(send, ".git", "objects", "info", "alternates"), []byte(filepath.Join(own, ".git", "objects")+"\n"), 0o600); err != nil {
		return "", err
	}
	if tree, err = worker.SyncOnMain(pushRulesGit{context.Background(), e}, send, bases, base, agent, tree); err != nil {
		return "", err
	}
	if tree == baseTree && idle {
		return "", nil
	}
	parents, guard := sessionParents(e, send, base, bases)
	guardTree, err := e.git(send, "rev-parse", guard+"^{tree}")
	if err != nil {
		return "", err
	}
	// a session that only pulled main has nothing of its own to push. One
	// that merged main onto this branch's own commits pushes the merge even
	// when its resolution leaves the tree identical to main's: the branch's
	// history stays the task's while its content is main's.
	if tree == guardTree && !slices.Contains(parents, base) {
		return "", nil
	}
	if took, err := mergedTrunk(e, send, base, agent); err != nil {
		return "", err
	} else if took != "" {
		parents = append(parents, "-p", took)
	}
	// one commit of the worker's own: the agent's commits, and the mentions
	// or closing keywords their messages may carry, stay out
	message, err := commitMessage(e, send, base, agent, mainHead, revertUnderWay(agentRepo))
	if err != nil {
		return "", err
	}
	head, err := e.runGit(send, botIdentity, append(append([]string{"commit-tree", tree}, parents...), "-m", message)...)
	if err != nil {
		return "", err
	}
	if head, guard, err = worker.SyncMerge(pushRulesGit{context.Background(), e}, send, head, tree, base, guard, mainHead, botIdentity, message); err != nil {
		return "", err
	}
	if err := refuseWorkflowDirChange(e, send, guard, head); err != nil {
		return "", err
	}
	if err := refuseMisnamedMigrations(e, send, guard, head); err != nil {
		return "", err
	}
	if err := worker.RefuseRemovingMigrations(pushRulesGit{context.Background(), e}, send, guard, e.trunk, head); err != nil {
		return "", err
	}
	if err := worker.RefusePinChange(pushRulesGit{context.Background(), e}, e.pinFiles, send, base, tip, head); err != nil {
		return "", err
	}
	var cred pushCred
	var waits retry.Waits
	for asks := 0; ; asks++ {
		if cred, err = pushToken(head); err != nil {
			return "", err
		}
		if asks == 0 {
			waits = pushWaits()
		}
		e.pushToken = cred.token
		// the forced refspec: an interim push (factoryd's POST /wip half) may
		// have replaced the task branch's tip with a WIP commit since the
		// session's start, and the end push — the session's own commit — lands
		// on that tip, not refused as non-fast-forward. A server that goes
		// silent, as one whose node died, ends the try after a minute
		if err = retry.Do(ctx, waits, transientFetch, func() error {
			return e.gitAuth(e.pushToken, "", "-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime=60",
				"--git-dir="+filepath.Join(send, ".git"), "push", "-q", e.pushURL, "+"+head+":refs/heads/"+e.branch)
		}); err == nil {
			break
		}
		if asks == pushReasks || !refusedPushCredential(e, err) {
			if refusedPushCredential(e, err) {
				// the retried push still refused names the credential that died:
				// Git renders a refused token as a missing repository, and the
				// record must tell the two apart (issue 1836)
				err = fmt.Errorf("push credential %s refused by %s: %w", cred.name, e.pushURL, err)
			}
			return "", err
		}
	}
	return head, nil
}

// refusedPushCredential reports a push refusal a dead credential produces.
// Git renders a token Forgejo refuses as the repository being missing, so
// the signature alone cannot tell a revoked token from a missing
// repository: the credential is refused only when the refused push also
// names the repository the token was minted for — the fork, PUSH_URL, the
// same repository the session reads at REPO_URL.
func refusedPushCredential(e workerEnv, err error) bool {
	msg := err.Error()
	if !strings.Contains(msg, "Repository not found") && !strings.Contains(msg, "Authentication failed") {
		return false
	}
	return sameRepoPath(e.pushURL, e.repoURL)
}

// sameRepoPath reports two git URLs ending in the same repository name.
func sameRepoPath(a, b string) bool {
	a, b = path.Base(a), path.Base(b)
	return a != "" && a != "." && a != "/" && a == b
}

// The push rules live in internal/factoryd/session_pushrules.go now — one rule
// set, run by the worker's end push and factoryd's interim push alike —
// and the local names stay as thin aliases delegating to factoryd's, so
// commitAndPush and its tests read as today.

// pushRulesGit is the worker's hardened git as the push rules run it,
// bounded by ctx.
type pushRulesGit struct {
	ctx context.Context
	e   workerEnv
}

func (p pushRulesGit) Git(dir string, args ...string) (string, error) {
	return p.e.runGitCtx(p.ctx, dir, nil, args...)
}

func (p pushRulesGit) RunGit(dir string, env []string, args ...string) (string, error) {
	return p.e.runGitCtx(p.ctx, dir, env, args...)
}

// sessionParents answers the pushed commit's parents and the commit whose
// workflow directories it must keep. The start commit base is the parent,
// unless the agent pulled main commits newer than the one the start is on
// (the merge base of its HEAD and main's head descends from the start's,
// as bases tell): then that newest main commit is the parent, next to the
// start when the start is a resumed session's pushed work in progress, so
// main's changes stay main's in the pull request's diff. The agent holds
// no token, so the main it can pull is the clone's.
func sessionParents(e workerEnv, send, base string, bases worker.MainBases) ([]string, string) {
	start, tip := pulledMain(pushRulesGit{context.Background(), e}, send, bases)
	switch {
	case tip == "":
		return []string{"-p", base}, base
	case start == base:
		return []string{"-p", tip}, tip
	}
	return []string{"-p", base, "-p", tip}, tip
}

// mergedTrunk is the commit of e.also that agent's HEAD holds and the start base
// lacks, "" for none: the session merged that branch itself. The pushed commit
// names it as a parent, so git knows that the card's branch holds it and brings
// the same conflict no second time.
func mergedTrunk(e workerEnv, send, base, agent string) (string, error) {
	if e.trunk == "" {
		return "", nil
	}
	took, err := e.git(send, "merge-base", agent, e.trunk)
	if err != nil {
		return "", err
	}
	had, err := e.git(send, "merge-base", base, e.trunk)
	if err != nil || took == had {
		return "", err
	}
	if _, err := e.git(send, "merge-base", "--is-ancestor", had, took); err != nil {
		return "", nil
	}
	return took, nil
}

// pulledMain is the main commit the start is on (bases' Start) and the
// newer one the agent pulled past it (bases' Fork, when that descends from
// the start's), tip "" when it pulled none or a merge base could not be
// read.
func pulledMain(g worker.PushGit, dir string, bases worker.MainBases) (start, tip string) {
	if bases.StartErr != nil {
		return "", ""
	}
	start, tip = bases.Start, bases.Fork
	if bases.ForkErr != nil || tip == start {
		return start, ""
	}
	if _, err := g.Git(dir, "merge-base", "--is-ancestor", start, tip); err != nil {
		return start, ""
	}
	return start, tip
}

// refuseWorkflowDirChange is the workflow-directory rule, now factoryd's
// (pushrules.go): no agent changes a workflow directory, and the refusal
// names the action.
func refuseWorkflowDirChange(e workerEnv, own, base, head string) error {
	return worker.RefuseWorkflowDirChange(pushRulesGit{context.Background(), e}, own, base, e.trunk, head)
}

// workflowDirGuard watches the session's file-change events and, at the
// first change under a workflow directory, sends the session one message
// naming the file and the push rule's sentence, so the agent reverts the
// change while its work is in hand instead of learning the rule only from
// the push's refusal at the session's end. Self-correction, not a stop:
// the push rule itself stays as it is.
type workflowDirGuard struct {
	repoDir string
	send    func(ctx context.Context, p prompts.Prompt) error
	log     func(string, ...any)
	mu      sync.Mutex
	warned  map[string]bool
}

func newWorkflowDirGuard(repoDir string, send func(ctx context.Context, p prompts.Prompt) error, log func(string, ...any)) *workflowDirGuard {
	return &workflowDirGuard{repoDir: repoDir, send: send, log: log, warned: map[string]bool{}}
}

// wrap returns an emitter like emit that observes every event.
func (g *workflowDirGuard) wrap(emit func(harness.Event)) func(harness.Event) {
	return func(ev harness.Event) {
		g.observe(ev)
		emit(ev)
	}
}

// observe sends the guard's message for the first event of each changed
// file under a workflow directory; a change elsewhere sends nothing.
func (g *workflowDirGuard) observe(ev harness.Event) {
	if ev.Kind != harness.EventFileChange {
		return
	}
	raw, _ := ev.Detail["path"].(string)
	if raw == "" {
		return
	}
	rel := raw
	if filepath.IsAbs(rel) {
		if !strings.HasPrefix(rel, g.repoDir+string(filepath.Separator)) {
			return
		}
		if r, err := filepath.Rel(g.repoDir, rel); err == nil {
			rel = r
		}
	}
	rel = filepath.ToSlash(rel)
	dir, ok := kernel.WorkflowPath(rel)
	if !ok {
		return
	}
	g.mu.Lock()
	sent := g.warned[rel]
	g.warned[rel] = true
	g.mu.Unlock()
	if sent {
		return
	}
	go func() {
		p, err := prompts.Build("workflow-warning", worker.WorkflowDirMessage(dir, rel))
		if err == nil {
			err = g.send(context.Background(), p)
		}
		if err != nil && !errors.Is(err, harness.ErrNotRunning) {
			g.log("workflow dir warning for %s: %v", rel, err)
		}
	}()
}

// refuseMisnamedMigrations is the migration-naming rule, now factoryd's
// (pushrules.go): it judges the added .sql files under the policy's
// migration directory globs.
func refuseMisnamedMigrations(e workerEnv, own, base, head string) error {
	return worker.RefuseMisnamedMigrations(pushRulesGit{context.Background(), e}, e.migrationGlobs, own, base, e.trunk, head)
}

var botIdentity = []string{
	"GIT_AUTHOR_NAME=" + botName, "GIT_AUTHOR_EMAIL=" + botEmail,
	"GIT_COMMITTER_NAME=" + botName, "GIT_COMMITTER_EMAIL=" + botEmail,
}

// stageWorkTree indexes the agent's work tree, starting from the agent's
// HEAD tree, in the worker's repo and returns the tree ID. Scratch
// reproduction tests stay out of the index, and a tree that holds nothing
// else writes the agent's HEAD tree, so the caller pushes nothing.
func stageWorkTree(own, agentRepo string, e workerEnv) (string, error) {
	env := []string{"GIT_DIR=" + filepath.Join(own, ".git"), "GIT_WORK_TREE=" + agentRepo}
	for _, args := range [][]string{{"read-tree", "refs/heads/agent"}, {"add", "-A"}} {
		if _, err := e.runGit(own, env, args...); err != nil {
			return "", err
		}
	}
	if err := dropScratchReproTests(own, env, e); err != nil {
		return "", err
	}
	return e.runGit(own, env, "write-tree")
}

// dropScratchReproTests removes every scratch reproduction test from the
// staging index. The work guide asks an agent to write its reproduction as
// zz_repro_*_test.go; that file is the agent's evidence, not the change, and
// committing it copies a duplicate of a real test into the diff, as
// internal/factoryd/zz_repro_unjudged_test.go did. The index, not the work
// tree, is the commit's source, so the removal never touches the checkout.
func dropScratchReproTests(own string, env []string, e workerEnv) error {
	paths, err := e.runGit(own, env, "ls-files", "--", "*zz_repro_*_test.go", ":(glob)**/zz_repro_*_test.go")
	if err != nil {
		return err
	}
	for _, path := range strings.Split(paths, "\n") {
		if path == "" {
			continue
		}
		if _, err := e.runGit(own, env, "rm", "--cached", "-q", "--", path); err != nil {
			return err
		}
	}
	return nil
}

// revertUnderWay is the commit of the revert that the agent began in repo and
// never committed, "" for none: its files are in the work tree that the push takes.
// The file is the agent's, so no more than a commit id is read of it.
func revertUnderWay(repo string) string {
	root, err := os.OpenRoot(repo)
	if err != nil {
		return ""
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Join(".git", "REVERT_HEAD"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 41))
	if id := strings.TrimSpace(string(b)); commitID.MatchString(id) {
		return id
	}
	return ""
}

var commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// commitMessage is the message of the worker's commit of agent's work since base:
// the task and the card's title, sanitised, and the trailers that attribute the
// commit, written here from the session's env and never by the agent. Of the
// agent's own messages it keeps what they revert (worker.PushMessage).
func commitMessage(e workerEnv, dir, base, agent, mainHead, underWay string) (string, error) {
	subject := e.title
	if len(subject) > 72 {
		subject = subject[:72]
	}
	subject, err := worker.PushMessage(pushRulesGit{context.Background(), e}, dir, base, agent, mainHead, underWay,
		fmt.Sprintf("factory task %s: %s", e.taskID, sanitize.Outbound(subject, nil)))
	return forge.Attribution{Role: "agent", Task: e.taskID, Session: e.sessionID, Human: e.author}.Message(subject), err
}

type diffStat struct{ Files, Insertions, Deletions int }

// checkpointer measures the agent's diff against the base commit for the
// supervisor's churn detector and progress digest. Like the push path it
// never runs git with the agent repo as its repository. store holds the
// base and main objects, fetched before the agent starts; no git runs in it
// after that, for the agent can write to it. Every measurement makes a
// fresh repo of the worker's own that borrows the store's objects, and any
// the agent adds to the store's alternates, but never its refs or config:
// its own refs name base and main, and safeGit keeps git from listing an
// alternate's refs. It fetches the agent's HEAD there the push's way and
// indexes the agent's work tree. Hooks and fsmonitor are off, diffs run
// without external diff or textconv, system and global config are ignored,
// and no token is in the environment. The agent runs under the same uid and
// could still write to a fresh repo while it exists; what it could plant
// there runs with the rights it already has.
type checkpointer struct {
	e                       workerEnv
	work, store, base, main string
	// stage runs the checkpoint's git commands but the capped reads of the
	// patch and the names. It defaults to the worker's own runGitCtx; only a
	// test replaces it, to make one staging step fail.
	stage func(ctx context.Context, dir string, env []string, args ...string) (string, error)
	// the last checkpoint emitted
	last     diffStat
	lastHead string
}

func newCheckpointer(agentRepo string, e workerEnv, base, mainHead string) (*checkpointer, error) {
	store, err := os.MkdirTemp(filepath.Dir(agentRepo), ".ckpt-base-")
	if err != nil {
		return nil, err
	}
	if _, err := e.git(store, "init", "-q"); err != nil {
		return nil, err
	}
	if _, err := e.git(store, "fetch", "-q", "--no-tags", uploadPack, agentRepo, "+HEAD:refs/heads/base", "+"+mainHead+":refs/heads/main"); err != nil {
		return nil, err
	}
	if got, err := e.git(store, "rev-parse", "refs/heads/base"); err != nil {
		return nil, err
	} else if got != base {
		return nil, fmt.Errorf("checkpoint base = %s, want %s", got, base)
	}
	return &checkpointer{e: e, work: agentRepo, store: store, base: base, main: mainHead}, nil
}

// maxPatch bounds the diff text a checkpoint carries, and maxCheckpointFiles
// the changed file names beside it.
const (
	maxPatch           = 8 << 10
	maxCheckpointFiles = 40
	// maxCheckpointName bounds each name in bytes, so the event's line,
	// every byte of it escaped, stays far under the 1 MiB factoryd reads of
	// one survives
	maxCheckpointName = 256
)

// diff's head is the agent's HEAD, "" when it could not be read.
func (c *checkpointer) diff(ctx context.Context) (session diffStat, patch string, files []string, head string, err error) {
	tmp, err := os.MkdirTemp(filepath.Dir(c.work), ".ckpt-")
	if err != nil {
		return diffStat{}, "", nil, "", err
	}
	defer os.RemoveAll(tmp)
	run := c.stage
	if run == nil {
		run = c.e.runGitCtx
	}
	env, err := c.index(ctx, tmp, run)
	if err != nil {
		return diffStat{}, "", nil, "", err
	}
	// A file the agent removes between read-tree and add makes git add -A
	// exit 128 (fatal: unable to stat). Ignore it: the index reflects the
	// work tree as it was at the moment of staging, a valid snapshot, and
	// the diff against the base below stays correct.
	_, _ = run(ctx, tmp, env, "add", "-A")
	diff := []string{"diff", "--cached", "--no-ext-diff", "--no-textconv", "-M", "--no-color"}
	short, err := run(ctx, tmp, env, append(diff, "--shortstat", c.base)...)
	if err != nil {
		return diffStat{}, "", nil, "", err
	}
	head = c.agentHead(ctx, run, tmp)
	patch, cut, err := c.e.runGitCapped(ctx, tmp, env, maxPatch, append(diff, c.base)...)
	if err != nil {
		return diffStat{}, "", nil, "", err
	}
	if cut {
		patch += "\n… (diff truncated)"
	}
	// --no-renames after -M lists both paths of a move
	names, cut, err := c.e.runGitCapped(ctx, tmp, env, maxGitOutput, append(diff, "--name-only", "-z", "--no-renames", c.base)...)
	if err != nil {
		return diffStat{}, "", nil, "", err
	}
	files = strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	if cut {
		files = files[:len(files)-1]
	}
	if len(files) > 0 && files[0] == "" {
		files = nil
	}
	files = files[:min(len(files), maxCheckpointFiles)]
	for i, f := range files {
		files[i] = textutil.Truncate(f, maxCheckpointName)
	}
	return parseShortstat(short), patch, files, head, nil
}

// index makes tmp a repository that borrows the store's objects, its index
// the base's tree, and returns the environment that points git at it and
// at the agent's work tree.
func (c *checkpointer) index(ctx context.Context, tmp string, run func(context.Context, string, []string, ...string) (string, error)) ([]string, error) {
	if _, err := c.e.runGitCtx(ctx, tmp, nil, "init", "-q"); err != nil {
		return nil, err
	}
	gitDir := filepath.Join(tmp, ".git")
	if err := os.WriteFile(filepath.Join(gitDir, "objects", "info", "alternates"), []byte(filepath.Join(c.store, ".git", "objects")+"\n"), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(gitDir, "info", "exclude"), []byte("/brief.json\n"), 0o600); err != nil {
		return nil, err
	}
	env := []string{"GIT_DIR=" + gitDir, "GIT_WORK_TREE=" + c.work}
	_, err := run(ctx, tmp, env, "read-tree", c.base)
	return env, err
}

// tree is the id of the agent's work tree as git would commit it.
func (c *checkpointer) tree(ctx context.Context) (string, error) {
	tmp, err := os.MkdirTemp(filepath.Dir(c.work), ".ckpt-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	env, err := c.index(ctx, tmp, c.e.runGitCtx)
	if err != nil {
		return "", err
	}
	if _, err := c.e.runGitCtx(ctx, tmp, env, "add", "-A"); err != nil {
		return "", err
	}
	return c.e.runGitCtx(ctx, tmp, env, "write-tree")
}

// agentHead is the agent's HEAD when it is a commit to keep (keptHead),
// else "".
func (c *checkpointer) agentHead(ctx context.Context, run func(context.Context, string, []string, ...string) (string, error), tmp string) string {
	// the fetch's haves, so only the agent's new objects transfer
	for ref, id := range map[string]string{"refs/heads/base": c.base, "refs/heads/main": c.main} {
		if _, err := run(ctx, tmp, nil, "update-ref", ref, id); err != nil {
			return ""
		}
	}
	if _, err := run(ctx, tmp, nil, "fetch", "-q", "--no-tags", uploadPack, c.work, "+HEAD:refs/heads/agent"); err != nil {
		return ""
	}
	agent, err := run(ctx, tmp, nil, "rev-parse", "refs/heads/agent")
	if err != nil || !keptHead(func(args ...string) (string, error) { return run(ctx, tmp, nil, args...) }, c.work, c.e.branch, c.base, agent) {
		return ""
	}
	return agent
}

// keptHead says whether head, the agent's HEAD fetched into git's own
// repository, is a commit the agent keeps: on the session's branch, past
// base and descending from it, with no rebase, merge, cherry-pick, revert
// or bisect under way in the agent's repo. A checkout of main or of an
// older commit, or a rebase's step, is none. repo is only stat'ed, its
// HEAD read through upload-pack.
func keptHead(git func(args ...string) (string, error), repo, branch, base, head string) bool {
	for _, f := range []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"} {
		if _, err := os.Lstat(filepath.Join(repo, ".git", f)); err == nil {
			return false
		}
	}
	if head == base {
		return false
	}
	if _, err := git("merge-base", "--is-ancestor", base, head); err != nil {
		return false
	}
	refs, err := git("ls-remote", "--symref", uploadPack, repo, "HEAD")
	return err == nil && slices.Contains(strings.Split(refs, "\n"), "ref: refs/heads/"+branch+"\tHEAD")
}

var shortstatPart = regexp.MustCompile(`(\d+) (file|insertion|deletion)`)

// parseShortstat reads git diff --shortstat: " 3 files changed, 40
// insertions(+), 7 deletions(-)", parts absent when zero.
func parseShortstat(s string) diffStat {
	var d diffStat
	for _, m := range shortstatPart.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.Atoi(m[1])
		switch m[2] {
		case "file":
			d.Files = n
		case "insertion":
			d.Insertions = n
		case "deletion":
			d.Deletions = n
		}
	}
	return d
}

// checkpointEvery is how often the worker measures the diff; a checkpoint
// event goes out only when the numbers changed.
const checkpointEvery = 15 * time.Second

func (c *checkpointer) loop(ctx context.Context, every time.Duration, emit func(harness.Event), log func(string, ...any)) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := c.checkpoint(ctx, emit); err != nil && ctx.Err() == nil {
			log("checkpoint: %v", err)
		}
	}
}

// checkpoint measures the diff once and emits it when the numbers or the
// head changed since the last one it emitted.
func (c *checkpointer) checkpoint(ctx context.Context, emit func(harness.Event)) error {
	measure, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	stat, patch, files, head, err := c.diff(measure)
	if err != nil {
		return err
	}
	// a commit moves HEAD and leaves the diff as it was: it is a change too,
	// which factoryd's interim push takes
	if stat == c.last && head == c.lastHead {
		return nil
	}
	c.last, c.lastHead = stat, head
	emit(harness.Event{Time: time.Now(), Kind: harness.EventCheckpoint, Detail: map[string]any{
		"diff":  map[string]any{"files": stat.Files, "insertions": stat.Insertions, "deletions": stat.Deletions},
		"patch": patch,
		"files": files,
		"head":  head,
	}})
	return nil
}
