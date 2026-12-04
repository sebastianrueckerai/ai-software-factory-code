package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// scriptedKernel answers each call, counted from 1: kills names its
// lines, fail its error, and block makes the call wait for its context's
// end. It keeps the pod UID each call named.
type scriptedKernel struct {
	mu      sync.Mutex
	calls   int
	expired int // calls whose context had ended when they came
	uids    []string
	kills   func(call int) []KernelKill
	fail    func(call int) error
	block   func(call int) bool
}

func (k *scriptedKernel) KernelLines(ctx context.Context, _, _ time.Time, podUID string) ([]KernelKill, error) {
	k.mu.Lock()
	k.calls++
	call := k.calls
	k.uids = append(k.uids, podUID)
	if ctx.Err() != nil {
		k.expired++
	}
	k.mu.Unlock()
	if k.block != nil && k.block(call) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if k.fail != nil {
		if err := k.fail(call); err != nil {
			return nil, err
		}
	}
	if k.kills == nil {
		return nil, nil
	}
	return k.kills(call), nil
}

func (k *scriptedKernel) called() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls
}

// deathRig is a runner whose session pods run on node sf-1 (boot b-1,
// Ready) with UID deathUID, beside a cluster store and a kernel source.
type deathRig struct {
	taskID  string
	r       *Runner
	kube    *fakeKube
	store   *fakeStore
	cluster *fakeClusterStore
	kernel  *scriptedKernel
	objects *fakeObjectStore
}

func newDeathRig(t *testing.T, taskID string, pod func(p *fakePod)) deathRig {
	t.Helper()
	kube := newFakeKube()
	kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
	kube.onCreatePod = func() {
		p := kube.podOrder[len(kube.podOrder)-1]
		p.uid, p.node = deathUID, "sf-1"
		if pod != nil {
			pod(p)
		}
	}
	objects := &fakeObjectStore{}
	r, _, store := newTestRunner(t, Task{ID: taskID, Status: "running", Objective: "x", Repository: "sf/repo", Track: "direct"}, kube, objects)
	g := deathRig{taskID: taskID, r: r, kube: kube, store: store, cluster: newFakeClusterStore(), kernel: &scriptedKernel{}, objects: objects}
	r.cfg.Cluster, r.cfg.Kernel, r.deathWait = g.cluster, g.kernel, 200*time.Millisecond
	return g
}

func (g deathRig) run(t *testing.T, body string) SessionResult {
	t.Helper()
	res, err := runSession(t, nil, g.r, SessionInput{TaskID: g.taskID, Attempt: 1, Model: "m"}, nil, body)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// stored is the death record the cluster store holds for the session.
func (g deathRig) stored(t *testing.T, taskID, session string) DeathRecord {
	t.Helper()
	rec, ok, err := g.cluster.SessionDeath(context.Background(), taskID, session)
	if err != nil || !ok {
		t.Fatalf("death of %s/%s: %v, %v; want it stored", taskID, session, ok, err)
	}
	return rec
}

func stoppedResultLine(summary string) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Summary: summary, Stopped: true}})
	return string(b)
}

var modelCall = envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()}) + "\n"

// placeSpy keeps the live row as each write of the pod's place left it,
// the owners of the stops written to it and the row's stop after each.
type placeSpy struct {
	Store
	mu       sync.Mutex
	puts     []LiveSession
	rows     []LiveSession
	stops    []string
	stopping []*time.Time
}

func (s *placeSpy) SetLiveSessionStopping(ctx context.Context, taskID, owner string, at time.Time) error {
	err := s.Store.SetLiveSessionStopping(ctx, taskID, owner, at)
	l, _, _ := s.Store.LiveSession(ctx, taskID)
	s.mu.Lock()
	s.stops = append(s.stops, owner)
	s.stopping = append(s.stopping, l.StoppingAt)
	s.mu.Unlock()
	return err
}

func (s *placeSpy) PutLiveSession(ctx context.Context, l LiveSession) error {
	s.mu.Lock()
	s.puts = append(s.puts, l)
	s.mu.Unlock()
	return s.Store.PutLiveSession(ctx, l)
}

func (s *placeSpy) SetLiveSessionPod(ctx context.Context, taskID, owner, uid, node, boot string, running, deadline time.Time) error {
	err := s.Store.SetLiveSessionPod(ctx, taskID, owner, uid, node, boot, running, deadline)
	l, _, _ := s.Store.LiveSession(ctx, taskID)
	s.mu.Lock()
	s.rows = append(s.rows, l)
	s.mu.Unlock()
	return err
}

// The pod's place is known once it runs: the row written at the pod's
// creation names none and no run, and once the pod left Pending the row
// names its UID, its node, the node's boot and when it ran, the rest of it
// as it was: the rig's agent time passes the activity's window, so the
// deadline stays at the window's end.
func TestPodStartRecordsItsPlace(t *testing.T) {
	g := newDeathRig(t, "t5p", nil)
	spy := &placeSpy{Store: g.store}
	g.r.store = spy
	g.run(t, resultLine(true, "no changes to push"))
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.puts) != 1 || spy.puts[0].PodUID != "" || spy.puts[0].Node != "" || spy.puts[0].BootID != "" || spy.puts[0].RunningAt != nil {
		t.Fatalf("rows put %+v, want the creation's alone, with no place and no run yet", spy.puts)
	}
	want := spy.puts[0]
	want.PodUID, want.Node, want.BootID = deathUID, "sf-1", "b-1"
	if len(spy.rows) == 1 && spy.rows[0].RunningAt != nil && !spy.rows[0].RunningAt.Before(want.StartedAt) {
		want.RunningAt = spy.rows[0].RunningAt
	}
	if len(spy.rows) != 1 || !reflect.DeepEqual(spy.rows[0], want) {
		t.Fatalf("the row after the start = %+v, want %+v", spy.rows, want)
	}
}

// A pod the node's memory guard killed ends Error 137 with no result: the
// kernel line names its UID, so the session is the platform's death, its
// record is stored, and the timeline's end and its fact row name the cause.
func TestAGuardKillIsAPlatformDeath(t *testing.T) {
	g := newDeathRig(t, "t5g", func(p *fakePod) {
		p.containers = []ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"}, {Name: "worker", State: "terminated", Reason: "Error", ExitCode: 137}}
	})
	at := time.Now().Add(time.Second)
	g.kernel.kills = func(int) []KernelKill {
		return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at, Seq: 711},
			{Source: "guard", Node: "sf-1", PodUID: "another-pod", At: at, Seq: 712}}
	}
	res := g.run(t, modelCall)
	if res.Outcome != OutcomePlatformKilled || res.Death == nil || res.Death.Class != DeathPlatform || res.Death.Rule != RuleGuardKill {
		t.Fatalf("result = %+v, death %+v; want platform_killed by guard_kill", res, res.Death)
	}
	want := "Your previous session did not fail on its own. The node's memory guard killed its pod on sf-1 at "
	if len(res.Death.Lines) != 1 || !strings.HasPrefix(res.Death.Lines[0], want) {
		t.Fatalf("lines = %q, want the class line", res.Death.Lines)
	}
	if rec := g.stored(t, "t5g", res.SessionID); rec.Rule != RuleGuardKill || rec.PodUID != deathUID || rec.Node != "sf-1" || rec.KillSource != "guard" || rec.ExitCode != 137 {
		t.Fatalf("stored = %+v, want the guard kill of %s on sf-1", rec, deathUID)
	}
	end := timelineStep(t, g.objects, "t5g", "session_end")
	if end["outcome"] != string(OutcomePlatformKilled) || end["cause"] != "the node's memory guard killed the pod" {
		t.Fatalf("session_end = %v, want platform_killed with its cause", end)
	}
	var fact *Event
	for i, e := range g.store.events {
		if e.Kind == EventSessionEnd {
			fact = &g.store.events[i]
		}
	}
	if fact == nil || fact.Detail["cause"] != "the node's memory guard killed the pod" {
		t.Fatalf("session_end fact = %+v, want the cause", fact)
	}
}

// A pod that reached its own memory limit is the session's own use: it
// stays an attempt, and its line names the limit and the command it was
// killed in. opencode emits a bash call as a running tool call and an
// EventCommand only when it completes; a call the sandbox killed the worker
// in never completes. The line names the open call's command, else the last
// completed one.
func TestOwnMemoryLimitStaysAnAttempt(t *testing.T) {
	completed := func(id, cmd string) string {
		return envLine(harness.Event{Kind: harness.EventCommand, Time: time.Now(),
			Detail: map[string]any{"call_id": id, "command": cmd, "status": "completed", "exit": 0}}) + "\n"
	}
	running := func(id, cmd string) string {
		return envLine(harness.Event{Kind: harness.EventToolCall, Time: time.Now(),
			Detail: map[string]any{"call_id": id, "tool": "bash", "status": "running", "args": map[string]any{"command": cmd}}}) + "\n"
	}
	errored := func(id, cmd string) string {
		return envLine(harness.Event{Kind: harness.EventToolCall, Time: time.Now(),
			Detail: map[string]any{"call_id": id, "tool": "bash", "status": "error", "args": map[string]any{"command": cmd}}}) + "\n"
	}
	for name, tc := range map[string]struct{ logs, command, line string }{
		"killed in a running call": {completed("c1", "gofmt -l .") + running("c2", "go test -race ./..."), "go test -race ./...",
			"Your previous session's pod reached its 4 GiB memory limit while it ran `go test -race ./...`, and the kernel killed it."},
		"the running call completed first": {running("c1", "gofmt -l .") + completed("c1", "gofmt -l ."), "gofmt -l .",
			"Your previous session's pod reached its 4 GiB memory limit while it ran `gofmt -l .`, and the kernel killed it."},
		"a call that ended in error": {running("c1", "sleep 9999") + errored("c1", "sleep 9999") + running("c2", "go vet ./...") + completed("c2", "go vet ./..."), "go vet ./...",
			"Your previous session's pod reached its 4 GiB memory limit while it ran `go vet ./...`, and the kernel killed it."},
		"no command at all": {"", "", "Your previous session's pod reached its 4 GiB memory limit, and the kernel killed it."},
	} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t6k", func(p *fakePod) {
				p.containers = []ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"},
					{Name: "worker", State: "terminated", Reason: "OOMKilled", ExitCode: 137, MemoryLimit: "4Gi"}}
			})
			res := g.run(t, tc.logs)
			d := res.Death
			if res.Outcome != OutcomeNoPush || d == nil || d.Class != DeathOwnLimit || d.Rule != RuleMemoryLimit {
				t.Fatalf("result = %+v, death %+v; want no_push with an own memory limit", res, d)
			}
			if d.Reason != "OOMKilled" || d.ExitCode != 137 || d.Container != "worker" || d.Limit != "4Gi" || d.LastCommand != tc.command {
				t.Fatalf("death = %+v, want the worker's OOMKilled 137 at 4Gi in %q", d, tc.command)
			}
			if len(d.Lines) != 1 || d.Lines[0] != tc.line {
				t.Fatalf("lines = %q, want %q", d.Lines, tc.line)
			}
			if end := timelineStep(t, g.objects, "t6k", "session_end"); end["cause"] != "the pod reached its memory limit" {
				t.Fatalf("session_end = %v, want the memory limit as its cause", end)
			}
		})
	}
}

// The kubelet's eviction for a volume's own limit is the session's own use.
func TestTmpEvictionIsOwnLimit(t *testing.T) {
	const msg = `Usage of EmptyDir volume "tmp" exceeds the limit "4Gi". `
	g := newDeathRig(t, "t5t", func(p *fakePod) { p.reason, p.message = "Evicted", msg })
	res := g.run(t, modelCall)
	if res.Outcome != OutcomeNoPush || res.Summary != "evicted" || res.Death == nil ||
		res.Death.Class != DeathOwnLimit || res.Death.Rule != RuleStorageLimit || res.Death.Resource != "tmp" || res.Death.Limit != "4Gi" {
		t.Fatalf("result = %+v, death %+v; want no_push on the tmp volume's 4Gi", res, res.Death)
	}
}

// The kubelet's eviction for the node's pressure is the platform's.
func TestNodePressureEvictionIsPlatform(t *testing.T) {
	const msg = "The node was low on resource: ephemeral-storage. Threshold quantity: 10Gi, available: 9Gi."
	g := newDeathRig(t, "t5n", func(p *fakePod) { p.reason, p.message = "Evicted", msg })
	res := g.run(t, modelCall)
	if res.Outcome != OutcomePlatformKilled || res.Summary != "evicted" || res.Death == nil ||
		res.Death.Rule != RuleNodePressure || res.Death.Resource != "ephemeral-storage" {
		t.Fatalf("result = %+v, death %+v; want platform_killed on the node's ephemeral storage", res, res.Death)
	}
}

// A container's termination message is the tail of its log, whatever the
// worker printed: no end names it. The next session's findings and the
// summary a platform end carries as the free path's stop reason keep the
// container's parsed end alone, and an eviction keeps no kubelet text.
func TestATerminationMessageReachesNoPrompt(t *testing.T) {
	const leak = `{"type":"event","detail":{"output":"TOKEN=ghp_secretvalue"}}`
	for name, tc := range map[string]struct {
		pod     func(p *fakePod)
		guard   bool
		outcome SessionOutcome
		summary string
	}{
		"own memory limit": {pod: func(p *fakePod) {
			p.containers = []ContainerState{{Name: "worker", State: "terminated", Reason: "OOMKilled", ExitCode: 137, Message: leak}}
		}, outcome: OutcomeNoPush, summary: "pod exited without a result: container worker terminated with OOMKilled (exit code 137)"},
		"guard kill": {pod: func(p *fakePod) {
			p.containers = []ContainerState{{Name: "worker", State: "terminated", Reason: "Error", ExitCode: 137, Message: leak}}
		}, guard: true, outcome: OutcomePlatformKilled, summary: "pod exited without a result: container worker terminated with Error (exit code 137)"},
		"eviction": {pod: func(p *fakePod) {
			p.reason, p.message = "Evicted", "The node was low on resource: memory. "+leak
		}, outcome: OutcomePlatformKilled, summary: "evicted"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t5m", tc.pod)
			if tc.guard {
				at := time.Now().Add(time.Second)
				g.kernel.kills = func(int) []KernelKill {
					return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at, Seq: 9}}
				}
			}
			res := g.run(t, modelCall)
			if res.Outcome != tc.outcome || res.Summary != tc.summary {
				t.Fatalf("result = %q %q, want %q %q", res.Outcome, res.Summary, tc.outcome, tc.summary)
			}
			told := strings.Join(slices.Concat([]string{res.Summary}, res.Findings, res.Death.Lines), "\n")
			if strings.Contains(told, "ghp_") || strings.Contains(told, "TOKEN") {
				t.Fatalf("summary, findings and lines = %q, want no word of the container's message", told)
			}
		})
	}
}

// A worker that reports its own failure and pushed nothing ended without a
// push: its death is read from the end's evidence and stored. No cluster
// cause ended it, and Forgejo's restart in its life explains its git
// errors: the line rides on to the next session with the death, and
// cluster_facts answers the record.
func TestAReportedFailureGetsItsDeath(t *testing.T) {
	ctx := context.Background()
	g := newDeathRig(t, "t5r", nil)
	from, until := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	if _, err := g.cluster.AddPlatformIncidents(ctx, []PlatformIncident{{Key: "restart/forgejo-pod/forgejo/x", At: from, Until: &until,
		Kind: IncidentRestart, Subject: ServiceForgejo, Node: "sf-2", Namespace: "forgejo", PodUID: "forgejo-pod"}}); err != nil {
		t.Fatal(err)
	}
	res := g.run(t, modelCall+resultLine(false, "git push failed: connection refused"))
	line := "Forgejo restarted from " + clock(from) + " to " + clock(until) + " UTC during your previous session. Git errors in that window came from the restart."
	if res.Outcome != OutcomeNoPush || res.Death == nil || res.Death.Class != DeathUnknown || !slices.Equal(res.Death.Lines, []string{line}) {
		t.Fatalf("result = %+v, death %+v; want no_push with no cluster cause and the line %q", res, res.Death, line)
	}
	if rec := g.stored(t, "t5r", res.SessionID); rec.Class != DeathUnknown || len(rec.Restarts) != 1 || rec.Restarts[0].Service != ServiceForgejo {
		t.Fatalf("stored = %+v, want the unknown record with Forgejo's restart", rec)
	}
	text, err := ClusterFactsReader{Store: g.cluster}.SessionText(ctx, "t5r", res.SessionID, time.Now(), false)
	if err != nil || !strings.HasPrefix(text, "class: unknown\nrule: none\n") || !strings.Contains(text, "- forgejo ") || !strings.Contains(text, line) {
		t.Fatalf("cluster_facts = %q, %v; want the record with Forgejo's restart and the line", text, err)
	}
}

// A worker that reported its own end, a success, a failure or its stop
// after factoryd's, was not killed, whatever its node does at the read: its
// record is unknown, its outcome stays, the next session's lines hold
// Forgejo's restart and no class sentence, and neither a kill line nor the
// node is read.
// A stop factoryd did not send on a node gone at the read is still the
// platform's.
func TestAReportedEndStaysTheWorkers(t *testing.T) {
	ctx := context.Background()
	notReady := map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1"}}
	for name, tc := range map[string]struct {
		nodes   map[string]NodeState
		ask     bool
		logs    string
		outcome SessionOutcome
		class   DeathClass
	}{
		"a failure on a NotReady node": {nodes: notReady, logs: modelCall + resultLine(false, "git push failed: connection refused"),
			outcome: OutcomeNoPush, class: DeathUnknown},
		"a failure on a gone node": {nodes: map[string]NodeState{}, logs: modelCall + resultLine(false, "git push failed: connection refused"),
			outcome: OutcomeNoPush, class: DeathUnknown},
		"a request on a NotReady node": {nodes: notReady, ask: true, logs: modelCall + sigtermLogs + stoppedResultLine("stopped; no work in progress to push"),
			outcome: OutcomeNeedsInfo, class: DeathUnknown},
		"a cluster stop on a gone node": {nodes: map[string]NodeState{}, logs: modelCall + stoppedResultLine("stopped; no work in progress to push"),
			outcome: OutcomePlatformKilled, class: DeathPlatform},
	} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t5w", nil)
			g.kube.nodeStates = tc.nodes
			g.kube.keepDeleted = true
			g.r.stopWait = 5 * time.Second
			from, until := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
			if _, err := g.cluster.AddPlatformIncidents(ctx, []PlatformIncident{{Key: "restart/forgejo-pod/forgejo/x", At: from, Until: &until,
				Kind: IncidentRestart, Subject: ServiceForgejo, Node: "sf-2", Namespace: "forgejo", PodUID: "forgejo-pod"}}); err != nil {
				t.Fatal(err)
			}
			if tc.ask {
				go func() {
					ask := AgentAsk{Kind: AskInfo, Question: "Which browser?", Tried: "the steps on Go 1.26", Needs: "the browser and its version"}
					for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
						if err := g.r.EscalateSession(ctx, "t5w", ask); !errors.Is(err, ErrNoLiveSession) {
							return
						}
					}
				}()
			}
			res := g.run(t, tc.logs)
			if res.Outcome != tc.outcome || res.Death == nil || res.Death.Class != tc.class {
				t.Fatalf("result = %q, death %+v; want %q with a %s record", res.Outcome, res.Death, tc.outcome, tc.class)
			}
			if rec := g.stored(t, "t5w", res.SessionID); rec.Class != tc.class {
				t.Fatalf("stored = %+v, want class %s", rec, tc.class)
			}
			forgejo := "Forgejo restarted from " + clock(from) + " to " + clock(until) + " UTC during your previous session. Git errors in that window came from the restart."
			lines := res.Death.Lines
			if tc.class == DeathPlatform {
				if len(lines) != 2 || !strings.HasPrefix(lines[0], "Your previous session did not fail on its own.") || lines[1] != forgejo {
					t.Fatalf("lines = %q, want the class line and %q", lines, forgejo)
				}
				return
			}
			if !slices.Equal(lines, []string{forgejo}) {
				t.Fatalf("lines = %q, want Forgejo's restart alone: %q", lines, forgejo)
			}
			if n := g.kernel.called(); n != 0 {
				t.Fatalf("kernel reads %d, want none: no kill line names a reported end", n)
			}
			g.kube.mu.Lock()
			defer g.kube.mu.Unlock()
			if g.kube.stateReads != 1 {
				t.Fatalf("node reads %d, want the start's read of its boot alone: no rule reads the node of a reported end", g.kube.stateReads)
			}
		})
	}
}

// A stop factoryd sent for a decision keeps the decision's outcome, though
// a memory guard's kill line names the pod inside the stop: the record
// keeps its platform facts for the tool, and the next session's lines say
// nothing of an end that does not count.
func TestADecidedStopKeepsItsDecision(t *testing.T) {
	for name, tc := range map[string]struct {
		ask     *AgentAsk
		outcome SessionOutcome
	}{
		"a person's replan":    {ask: &AgentAsk{Kind: AskReplan, Reason: "replanned by ana: too wide"}, outcome: OutcomeReplan},
		"the agent's escalate": {ask: &AgentAsk{Kind: AskEscalation, Question: "Which API?", Reason: "two APIs fit"}, outcome: OutcomeEscalate},
		"the wall clock":       {outcome: OutcomeWallClock},
	} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t5k", nil)
			g.kube.keepDeleted = true
			g.r.stopWait = 5 * time.Second
			at := time.Now().Add(time.Second)
			g.kernel.kills = func(int) []KernelKill {
				return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at, Seq: 7}}
			}
			if tc.ask == nil {
				setDetectors(g.r, map[string]int{policy.DetectorNoProgress: 3})
				setLimits(g.r, func(l *policy.Limits) { l.AgentTime = 300 * time.Millisecond })
			} else {
				go func() {
					for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
						if err := g.r.EscalateSession(context.Background(), "t5k", *tc.ask); !errors.Is(err, ErrNoLiveSession) {
							return
						}
					}
				}()
			}
			res := g.run(t, modelCall+sigtermLogs)
			if res.Outcome != tc.outcome || res.Death == nil || res.Death.Class != DeathPlatform || res.Death.Rule != RuleGuardKill {
				t.Fatalf("result = %q, death %+v; want %q with the guard kill on the record", res.Outcome, res.Death, tc.outcome)
			}
			if rec := g.stored(t, "t5k", res.SessionID); rec.Class != DeathPlatform || rec.Rule != RuleGuardKill {
				t.Fatalf("stored = %+v, want the guard kill for the tool", rec)
			}
			if told := strings.Join(slices.Concat(res.Findings, res.Death.Lines), "\n"); strings.Contains(told, "does not count") {
				t.Fatalf("findings and lines = %q, want nothing of an end that does not count", told)
			}
		})
	}
	// the check-in's handover rides the no_progress trip's stop and ends
	// no_push: the end is the handover's though the guard killed the pod
	// inside the stop, after the trip's own read found no cause
	t.Run("a check-in's handover", func(t *testing.T) {
		g := stalledOn(t, NodeState{Name: "sf-1", BootID: "b-1", Ready: true}, CheckinResponse{Text: `{"decision":"handover","handover":"stop here"}`})
		g.kube.keepDeleted, g.runner.stopWait = true, 5*time.Second
		at := time.Now().Add(time.Second)
		g.runner.cfg.Kernel = &scriptedKernel{kills: func(call int) []KernelKill {
			if call < 2 {
				return nil
			}
			return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at, Seq: 7}}
		}}
		res, err := runSession(t, nil, g.runner, stallInput, nil, sigtermLogs)
		if err != nil || res.Outcome != OutcomeNoPush || res.CheckIn == nil || res.CheckIn.Handover != "stop here" ||
			res.Death == nil || res.Death.Class != DeathPlatform || res.Death.Rule != RuleGuardKill || !res.Death.Decided {
			t.Fatalf("result = (%+v, %v), death %+v; want the handover's no_push with the guard kill on a decided record", res, err, res.Death)
		}
		if told := strings.Join(slices.Concat(res.Findings, res.Death.Lines), "\n"); strings.Contains(told, "does not count") {
			t.Fatalf("findings and lines = %q, want nothing of an end that does not count", told)
		}
	})
}

// takenStore answers the live row as a newer attempt's.
type takenStore struct{ Store }

func (s takenStore) LiveSession(ctx context.Context, taskID string) (LiveSession, bool, error) {
	l, ok, err := s.Store.LiveSession(ctx, taskID)
	if ok {
		l.Owner = "newer"
	}
	return l, ok, err
}

// A session that ends with an error reads no death: a cancel is the
// workflow's decision, a detach leaves the pod to the next factoryd's
// retry, and a supersede leaves it to the newer attempt.
func TestAnEndWithAnErrorReadsNoDeath(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, g deathRig) error{
		"cancelled": func(t *testing.T, g deathRig) error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			create := g.kube.onCreatePod
			g.kube.onCreatePod = func() {
				create()
				go func() { time.Sleep(20 * time.Millisecond); cancel() }()
			}
			_, err := runSession(t, ctx, g.r, SessionInput{TaskID: g.taskID, Attempt: 1, Model: "m"}, nil, hangLogs)
			return err
		},
		"detached": func(t *testing.T, g deathRig) error {
			g.detach(t, hangLogs)
			return errWorkerStop
		},
		"superseded": func(t *testing.T, g deathRig) error {
			g.r.store, g.r.tick = takenStore{g.store}, 20*time.Millisecond
			_, err := runSession(t, nil, g.r, SessionInput{TaskID: g.taskID, Attempt: 1, Model: "m"}, nil, hangLogs)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t5e", nil)
			if err := end(t, g); err == nil {
				t.Fatal("the session ended without an error")
			}
			if n := g.kernel.called(); n != 0 {
				t.Fatalf("kernel reads %d, want none: no death read", n)
			}
		})
	}
}

// notReadyAtEnd is a cluster store whose incident log holds node sf-1
// going NotReady at the end of every window it is asked for.
type notReadyAtEnd struct{ *fakeClusterStore }

func (c notReadyAtEnd) PlatformIncidents(ctx context.Context, from, to time.Time, limit int) ([]PlatformIncident, error) {
	in, err := c.fakeClusterStore.PlatformIncidents(ctx, from, to, limit)
	return append(in, PlatformIncident{Key: "notready/sf-1", At: to, Kind: IncidentNodeNotReady, Subject: "sf-1", Node: "sf-1"}), err
}

// A worker that reported its own end was not killed: a NotReady of its
// node in its last minutes ended nothing, and the record names no cluster
// cause.
func TestAReportedEndReadsNoNotReadyWindow(t *testing.T) {
	g := newDeathRig(t, "t5y", nil)
	g.r.cfg.Cluster = notReadyAtEnd{g.cluster}
	res := g.run(t, modelCall+resultLine(false, "the model call failed"))
	if res.Outcome != OutcomeNoPush || res.Death == nil || res.Death.Class != DeathUnknown {
		t.Fatalf("result = %q, death %+v; want no_push with no cluster cause", res.Outcome, res.Death)
	}
}

// A failed container's own message reaches the human through factoryd's
// log, scrubbed, and no prompt: the summary and the findings name the
// container, its reason and its exit code alone.
func TestAFailedContainersMessageIsLoggedScrubbed(t *testing.T) {
	const secret = "clone-token-7c41e9b2"
	g := newDeathRig(t, "t5l", func(p *fakePod) {
		p.containers = []ContainerState{{Name: "clone", State: "terminated", Reason: "Error", ExitCode: 1,
			Message: "agent-worker: prctl PR_SET_DUMPABLE: operation not permitted, token " + secret},
			{Name: "worker", State: "waiting", Reason: "PodInitializing"}}
	})
	g.r.Scrub = redact.New(secret)
	logged := captureLog(t)
	res := g.run(t, "")
	if out := logged.String(); !strings.Contains(out, "container clone: agent-worker: prctl PR_SET_DUMPABLE: operation not permitted") || strings.Contains(out, secret) {
		t.Fatalf("log:\n%s\nwant the clone's message without the secret", out)
	}
	if told := strings.Join(slices.Concat([]string{res.Summary}, res.Findings), "\n"); strings.Contains(told, "prctl") {
		t.Fatalf("summary and findings = %q, want no word of the container's message", told)
	}
}

// A worker that reports a stop factoryd did not send got its SIGTERM from
// the cluster: a pod a preemption took is the platform's death. One with no
// cluster cause keeps its outcome, its record unknown.
func TestAClusterStopIsAPlatformDeath(t *testing.T) {
	preempted := newDeathRig(t, "t5c", func(p *fakePod) {
		p.conditions = []PodCondition{{Type: "DisruptionTarget", Status: "True", Reason: "PreemptionByScheduler"}}
	})
	res := preempted.run(t, modelCall+stoppedResultLine("stopped; no work in progress to push"))
	if res.Outcome != OutcomePlatformKilled || res.Death == nil || res.Death.Rule != RuleDisruption || res.Death.Condition != "PreemptionByScheduler" {
		t.Fatalf("result = %+v, death %+v; want platform_killed by the preemption", res, res.Death)
	}
	preempted.stored(t, "t5c", res.SessionID)

	plain := newDeathRig(t, "t5d", nil)
	res = plain.run(t, modelCall+stoppedResultLine("stopped; no work in progress to push"))
	if res.Outcome != OutcomeNoPush || res.Death == nil || res.Death.Class != DeathUnknown {
		t.Fatalf("result = %+v, death %+v; want no_push with no cluster cause", res, res.Death)
	}
}

// factoryd's own stop deletes the pod: the deletion is no platform death.
func TestTheFactorysStopIsNoPlatformDeath(t *testing.T) {
	g := newDeathRig(t, "t5s", func(p *fakePod) {
		p.containers = []ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"}, {Name: "worker", State: "terminated", Reason: "Error", ExitCode: 143}}
	})
	g.kube.keepDeleted = true
	g.r.stopWait = 5 * time.Second
	spy := &placeSpy{Store: g.store}
	g.r.store = spy
	setDetectors(g.r, map[string]int{policy.DetectorNoProgress: 3})
	setLimits(g.r, func(l *policy.Limits) { l.AgentTime = 300 * time.Millisecond })
	res := g.run(t, modelCall+sigtermLogs)
	if res.Outcome != OutcomeWallClock || res.Death == nil || res.Death.Class == DeathPlatform {
		t.Fatalf("result = %+v, death %+v; want wall_clock and no platform death", res, res.Death)
	}
	if rec := g.stored(t, "t5s", res.SessionID); rec.Class == DeathPlatform {
		t.Fatalf("stored = %+v, want no platform death", rec)
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.stops) != 1 || spy.stops[0] != "own" {
		t.Fatalf("stops written %q, want the stop on the session's row, for its owner", spy.stops)
	}
}

// A human's hold stops the session through factoryd's own stop, by the
// live ask and by the hold the session reads as it registers: the stop is
// written to the session's row for its owner before the pod is deleted,
// so the deleting pod, ended 143 on a Ready node with no kill line, is no
// platform death. The session ends held, its record decided and of no
// cluster cause. A memory guard's kill inside the stop puts the kill on
// the record and leaves the end the hold's: held, with no line of an end
// that does not count.
func TestAHeldStopIsTheFactorysOwnStop(t *testing.T) {
	const reason = "held by sebastian: out of the way"
	presses := map[string]func(g deathRig){
		"the live ask": func(g deathRig) {
			go func() {
				for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
					err := g.r.EscalateSession(context.Background(), g.taskID, AgentAsk{Kind: AskHold, Reason: reason})
					if !errors.Is(err, ErrNoLiveSession) || time.Now().After(deadline) {
						return
					}
				}
			}()
		},
		"the stop at registration": func(g deathRig) {
			card := g.store.tasks[g.taskID]
			card.Kind, card.Hold = "agent", &CardHold{Reason: "out of the way", By: "sebastian", At: time.Now()}
			g.store.tasks[g.taskID] = card
		},
	}
	for name, press := range presses {
		for _, killed := range []bool{false, true} {
			sub := name
			if killed {
				sub += ", the guard killing the pod inside it"
			}
			t.Run(sub, func(t *testing.T) {
				g := newDeathRig(t, "t5h", func(p *fakePod) {
					p.containers = []ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"}, {Name: "worker", State: "terminated", Reason: "Error", ExitCode: 143}}
				})
				class, rule := DeathUnknown, RuleNone
				if killed {
					at := time.Now().Add(time.Second)
					g.kernel.kills = func(int) []KernelKill {
						return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at, Seq: 7}}
					}
					class, rule = DeathPlatform, RuleGuardKill
				}
				g.kube.keepDeleted = true
				g.r.stopWait = 5 * time.Second
				spy := &placeSpy{Store: g.store}
				g.r.store = spy
				// the stops written when each deletion came, under the kube's lock
				var stopsAtDelete []int
				g.kube.onDeletePod = func() {
					spy.mu.Lock()
					defer spy.mu.Unlock()
					stopsAtDelete = append(stopsAtDelete, len(spy.stops))
				}
				press(g)
				res, err := runSession(t, nil, g.r, SessionInput{TaskID: g.taskID, Attempt: 1, Model: "m", HoldStop: true}, nil, modelCall+sigtermLogs)
				if err != nil {
					t.Fatal(err)
				}
				if res.Outcome != OutcomeHeld || res.Trip != string(TripHold) || res.Reason != reason {
					t.Fatalf("result = %+v, want the held stop", res)
				}
				if d := res.Death; d == nil || d.Class != class || d.Rule != rule || !d.Decided || len(d.Lines) != 0 {
					t.Fatalf("death = %+v, want %s by %s, decided, and no line", d, class, rule)
				}
				if rec := g.stored(t, g.taskID, res.SessionID); rec.Class != class || rec.Rule != rule || !rec.Decided || len(rec.Lines) != 0 {
					t.Fatalf("stored = %+v, want %s by %s, decided, and no line", rec, class, rule)
				}
				if told := strings.Join(res.Findings, "\n"); strings.Contains(told, "does not count") {
					t.Fatalf("findings = %q, want nothing of an end that does not count", told)
				}
				spy.mu.Lock()
				defer spy.mu.Unlock()
				if !slices.Equal(spy.stops, []string{"own"}) || len(spy.stopping) != 1 || spy.stopping[0] == nil {
					t.Fatalf("stops written %q, the row's stop after each %v; want one stop on the session's row, for its owner", spy.stops, spy.stopping)
				}
				g.kube.mu.Lock()
				defer g.kube.mu.Unlock()
				if len(g.kube.deletedPods) != 1 || !slices.Equal(stopsAtDelete, []int{1}) {
					t.Fatalf("deleted pods %q, stops written at each deletion %v; want the session's pod once, after its stop was written", g.kube.deletedPods, stopsAtDelete)
				}
			})
		}
	}
}

// deadPod is a pod that ended Error 137 on sf-1, which is Ready.
func deadPod() (*fakeKube, deathInput) {
	kube := newFakeKube()
	kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
	kube.pods["ns/worker-s1"] = &fakePod{ns: "ns", name: "worker-s1", phase: "Failed", uid: deathUID, node: "sf-1",
		containers: []ContainerState{{Name: "worker", State: "terminated", Reason: "Error", ExitCode: 137}}}
	now := time.Now()
	return kube, deathInput{ns: "ns", pod: "worker-s1", boot: "b-1", started: now.Add(-10 * time.Minute), ended: now}
}

// A pod that ended 137 with no cause yet waits for a kill line up to the
// bound, asking at each poll, and is unknown after it; a kill line that
// arrives in the wait names the kill, and so does one the incident pass
// records meanwhile. The wait stops at the kernel source's first error,
// at once or partway, ends at the bound however slow a read is, and does
// not start for a stop factoryd sent or a context whose deadline leaves no
// room. A reader that does not wait still reads once. Every read names the
// pod's UID, and a wait that ends quiet asks no read whose time is up, so
// it logs no kernel error.
func TestTheKillWaitEnds(t *testing.T) {
	kube, in := deadPod()
	failed := errors.New("signoz: login refused")
	guard := []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: in.ended.Add(-time.Second), Seq: 9}}
	after := func(n int) func(int) bool { return func(call int) bool { return call >= n } }
	for name, tc := range map[string]struct {
		kernel            *scriptedKernel
		wait              time.Duration
		ctx               func() (context.Context, context.CancelFunc)
		stopped, recorded bool
		rule              DeathRule
		calls             int // 0: three or more
		atLeast, atMost   time.Duration
	}{
		"quiet": {kernel: &scriptedKernel{}, wait: 300 * time.Millisecond, rule: RuleNone, atLeast: 300 * time.Millisecond, atMost: 2 * time.Second},
		"a line in the wait": {kernel: &scriptedKernel{kills: func(call int) []KernelKill {
			if call < 2 {
				return nil
			}
			return guard
		}}, wait: time.Hour, rule: RuleGuardKill, calls: 2, atMost: 5 * time.Second},
		"recorded meanwhile": {kernel: &scriptedKernel{}, wait: time.Hour, recorded: true, rule: RuleGuardKill, calls: 2, atMost: 5 * time.Second},
		"failing at once":    {kernel: &scriptedKernel{fail: func(int) error { return failed }}, wait: time.Hour, rule: RuleNone, calls: 1, atMost: time.Second},
		"failing partway": {kernel: &scriptedKernel{fail: func(call int) error {
			if call == 2 {
				return failed
			}
			return nil
		}, kills: func(call int) []KernelKill {
			if call < 3 {
				return nil
			}
			return guard
		}}, wait: time.Hour, rule: RuleNone, calls: 2, atMost: 5 * time.Second},
		"slow partway": {kernel: &scriptedKernel{block: after(2)}, wait: 300 * time.Millisecond, rule: RuleNone, calls: 2,
			atLeast: 300 * time.Millisecond, atMost: 800 * time.Millisecond},
		"slow at once": {kernel: &scriptedKernel{block: after(1)}, wait: 300 * time.Millisecond, rule: RuleNone, calls: 1,
			atLeast: 300 * time.Millisecond, atMost: 800 * time.Millisecond},
		"factoryd's stop": {kernel: &scriptedKernel{}, wait: time.Hour, stopped: true, rule: RuleNone, calls: 1, atMost: time.Second},
		"near the deadline": {kernel: &scriptedKernel{}, wait: time.Hour, rule: RuleNone, calls: 1, atMost: time.Second,
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 20*time.Second)
			}},
		"no wait": {kernel: &scriptedKernel{kills: func(int) []KernelKill { return guard }}, wait: 0, rule: RuleGuardKill, calls: 1, atMost: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if tc.ctx != nil {
				ctx, cancel = tc.ctx()
			}
			defer cancel()
			d := deathReader{kube: kube, kernel: tc.kernel, wait: tc.wait, poll: 100 * time.Millisecond, margin: deathMargin}
			if tc.recorded {
				cluster := newFakeClusterStore()
				d.cluster = cluster
				tc.kernel.kills = func(call int) []KernelKill {
					if call == 1 {
						cluster.AddPlatformIncidents(context.Background(), []PlatformIncident{{Key: kmsgKey(guard[0]), At: guard[0].At, Kind: IncidentGuardKill,
							Subject: deathUID, Node: "sf-1", PodUID: deathUID}})
					}
					return nil
				}
			}
			in := in
			in.stoppedByFactory = tc.stopped
			var logged bytes.Buffer
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			began := time.Now()
			r := d.read(ctx, in)
			took, calls := time.Since(began), tc.kernel.called()
			if name == "quiet" && (tc.kernel.expired != 0 || strings.Contains(logged.String(), "read the kernel lines")) {
				t.Fatalf("%d reads came after their time was up; log:\n%s", tc.kernel.expired, logged.String())
			}
			if r.Rule != tc.rule || tc.calls == 0 && calls < 3 || tc.calls != 0 && calls != tc.calls || took < tc.atLeast || took > tc.atMost {
				t.Fatalf("%s after %s and %d calls; want %s in [%s, %s] after %d calls (0: three or more)", r.Rule, took, calls, tc.rule, tc.atLeast, tc.atMost, tc.calls)
			}
			if r.Rule == RuleNone && r.Class != DeathUnknown {
				t.Fatalf("class %s, want unknown", r.Class)
			}
			for _, uid := range tc.kernel.uids {
				if uid != deathUID {
					t.Fatalf("a kernel read named %q, want the pod's UID %s", uid, deathUID)
				}
			}
		})
	}
}

// A node object that is gone at the end is the platform's: the node was
// replaced or deleted under the pod.
func TestAGoneNodeIsAPlatformDeath(t *testing.T) {
	kube, in := deadPod()
	kube.pods["ns/worker-s1"].containers[0].ExitCode = 1
	delete(kube.nodeStates, "sf-1")
	if r := (deathReader{kube: kube}).read(context.Background(), in); r.Class != DeathPlatform || r.Rule != RuleNodeNotReady || r.Node != "sf-1" {
		t.Fatalf("death = %+v, want node_not_ready on sf-1", r)
	}
}

// The incident log names the pod's kills, which a kernel source without
// them does not, once each; the restarts of the pod's life, a kill of the
// service's own pod within a minute naming the cause; and the pod's events,
// with no message.
func TestTheIncidentLogNamesKillsAndRestarts(t *testing.T) {
	ctx := context.Background()
	kube, in := deadPod()
	kube.podEvents = map[string][]PodEvent{"ns/worker-s1": {{Reason: "Killing", Type: "Normal", Message: "Stopping container worker", At: in.ended}}}
	kill := KernelKill{Source: "guard", Node: "sf-1", PodUID: deathUID, At: in.started.Add(5 * time.Minute), Seq: 40}
	forgejoAt, until := in.started.Add(3*time.Minute), in.started.Add(4*time.Minute)
	cluster := newFakeClusterStore()
	if _, err := cluster.AddPlatformIncidents(ctx, []PlatformIncident{
		{Key: kmsgKey(kill), At: kill.At, Kind: IncidentGuardKill, Subject: deathUID, Node: "sf-1", PodUID: deathUID},
		{Key: "kmsg/sf-2/7/x", At: forgejoAt.Add(-20 * time.Second), Kind: IncidentGuardKill, Subject: "forgejo-pod", Node: "sf-2", PodUID: "forgejo-pod"},
		{Key: "restart/forgejo-pod/forgejo/x", At: forgejoAt, Until: &until, Kind: IncidentRestart, Subject: ServiceForgejo, Node: "sf-2", Namespace: "forgejo", PodUID: "forgejo-pod"},
		{Key: "restart/litellm-pod/litellm/x", At: in.started.Add(-time.Hour), Until: &forgejoAt, Kind: IncidentRestart, Subject: ServiceLiteLLM, PodUID: "litellm-pod"},
		{Key: "restart/old/forgejo/x", At: in.started.Add(-3 * time.Hour), Until: ptr(in.started.Add(-2 * time.Hour)), Kind: IncidentRestart, Subject: ServiceForgejo, PodUID: "old"},
	}); err != nil {
		t.Fatal(err)
	}
	kernel := &scriptedKernel{kills: func(int) []KernelKill { return []KernelKill{kill} }}
	r := deathReader{kube: kube, cluster: cluster, kernel: kernel}.read(ctx, in)
	if !r.Started.Equal(in.started) {
		t.Fatalf("started = %v, want the session's start %v", r.Started, in.started)
	}
	if r.Rule != RuleGuardKill {
		t.Fatalf("rule = %s, want guard_kill", r.Rule)
	}
	want := []ServiceRestart{{Service: ServiceLiteLLM, From: in.started.Add(-time.Hour), Until: forgejoAt},
		{Service: ServiceForgejo, From: forgejoAt, Until: until, Cause: "guard"}}
	if !reflect.DeepEqual(r.Restarts, want) {
		t.Fatalf("restarts = %+v, want %+v", r.Restarts, want)
	}
	if lines := GateLines(r, "", true); len(lines) != 3 || !strings.Contains(lines[2], "Forgejo restarted from") || !strings.Contains(lines[2], "The node's memory guard killed it.") {
		t.Fatalf("lines = %q, want the class line and both restarts", lines)
	}
	if want := []PodEvent{{Reason: "Killing", Type: "Normal", At: in.ended}}; !reflect.DeepEqual(r.Events, want) {
		t.Fatalf("events = %+v, want %+v: no message", r.Events, want)
	}

	stored := deathReader{kube: kube, cluster: cluster}.read(ctx, in)
	if stored.Rule != RuleGuardKill {
		t.Fatalf("with the incident log alone: %s, want guard_kill", stored.Rule)
	}
}

// A pod gone when factoryd came back is the platform's death: its record is
// stored under the dead session's id, and the fresh session that starts over
// reads its line. A pod factoryd itself was stopping when it went is no
// platform death: its record names no cause, and no line rides on.
func TestReattachFindsThePodGone(t *testing.T) {
	for name, stopping := range map[string]bool{"gone": false, "gone in factoryd's stop": true} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t2", nil)
			first := g.detach(t, hangLogs)
			g.kube.mu.Lock()
			delete(g.kube.pods, first.Namespace+"/"+first.Pod)
			g.kube.mu.Unlock()
			if stopping {
				if err := g.store.SetLiveSessionStopping(context.Background(), "t2", first.Owner, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			res, err := runSessionIn(t, g.r, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, []string{pushedLine("c2") + "\n" + resultLine(true, "pushed")}, func(env *testsuite.TestActivityEnvironment) {
				env.SetHeartbeatDetails(sessionProgress{SessionID: first.SessionID, Running: true, Events: 1})
			})
			if err != nil || res.Outcome != OutcomePushed || res.SessionID == first.SessionID {
				t.Fatalf("result = (%+v, %v), want a fresh session's push", res, err)
			}
			rec := g.stored(t, "t2", first.SessionID)
			findings, _ := timelineStep(t, g.objects, "t2", "session_start")["findings"].([]any)
			if stopping {
				if rec.Class != DeathUnknown || len(rec.Lines) != 0 || slices.ContainsFunc(findings, func(f any) bool { return strings.HasPrefix(f.(string), "Your previous session") }) {
					t.Fatalf("stored = %+v, findings %q; want no cause and no line", rec, findings)
				}
				return
			}
			if rec.Class != DeathPlatform || rec.Rule != RuleGoneAfterRestart || rec.PodUID != deathUID || len(rec.Lines) != 1 {
				t.Fatalf("stored = %+v, want gone_after_restart of the old pod", rec)
			}
			if !slices.Contains(findings, any(rec.Lines[0])) {
				t.Fatalf("the fresh session's findings %q, want %q", findings, rec.Lines[0])
			}
		})
	}
}

// detach runs a session whose pod logs body until factoryd stops, which
// detaches from the pod, and answers the live row it left: the place of
// the pod and its owner.
func (g deathRig) detach(t *testing.T, body string) LiveSession {
	t.Helper()
	stop := make(chan struct{})
	create := g.kube.onCreatePod
	g.kube.onCreatePod = func() {
		create()
		if len(g.kube.podOrder) == 1 {
			go func() { time.Sleep(20 * time.Millisecond); close(stop) }()
		}
	}
	if _, err := runSessionIn(t, g.r, SessionInput{TaskID: g.taskID, Attempt: 1, Model: "m"}, []string{body}, func(env *testsuite.TestActivityEnvironment) {
		env.SetWorkerStopChannel(stop)
	}); err == nil || !strings.Contains(err.Error(), "factoryd stopping") {
		t.Fatalf("err = %v, want the detach", err)
	}
	first := g.store.liveSessions[g.taskID]
	if first.PodUID != deathUID || first.Node != "sf-1" || first.BootID != "b-1" {
		t.Fatalf("live row = %+v, want the pod's place", first)
	}
	return first
}

// failingCluster is a cluster store whose every read and write fails with
// err.
type failingCluster struct {
	*fakeClusterStore
	err error
}

func (c failingCluster) PlatformIncidents(context.Context, time.Time, time.Time, int) ([]PlatformIncident, error) {
	return nil, c.err
}

func (c failingCluster) PodIncidents(context.Context, string) ([]PlatformIncident, error) {
	return nil, c.err
}

func (c failingCluster) PutPodDeath(context.Context, PodDeath) error { return c.err }

// A store error can quote a secret the factory holds: the death's reads log
// it through the runner's scrubber, as the record's write does.
func TestTheDeathReadLogsItsStoreErrorsScrubbed(t *testing.T) {
	const secret = "pg-password-4f9e2a7c"
	g := newDeathRig(t, "t5x", func(p *fakePod) {
		p.containers = []ContainerState{{Name: "worker", State: "terminated", Reason: "Error", ExitCode: 1}}
	})
	g.r.Scrub = redact.New(secret)
	g.r.cfg.Cluster = failingCluster{fakeClusterStore: g.cluster, err: errors.New("connect as factoryd with " + secret + ": refused")}
	logged := captureLog(t)
	g.run(t, modelCall)
	if out := logged.String(); strings.Contains(out, secret) || !strings.Contains(out, "read the incidents of its life") {
		t.Fatalf("log:\n%s\nwant the store's errors without the secret", out)
	}
}

// A factoryd that detached while the pod was still Pending left the row
// without the pod's place: the reattach writes it once the pod runs, so a
// later end can read the node's boot.
func TestReattachRecordsThePlaceTheRowLacks(t *testing.T) {
	g := newDeathRig(t, "t2", nil)
	first := g.detach(t, modelCall+cutLogs+resultLine(false, "the model call failed")+"\n")
	placeless := first
	placeless.PodUID, placeless.Node, placeless.BootID = "", "", ""
	g.store.liveSessions["t2"] = placeless
	spy := &placeSpy{Store: g.store}
	g.r.store = spy
	res, err := runSessionIn(t, g.r, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, func(env *testsuite.TestActivityEnvironment) {
		env.SetHeartbeatDetails(sessionProgress{SessionID: first.SessionID, Running: true, Events: 1})
	})
	if err != nil || res.SessionID != first.SessionID {
		t.Fatalf("result = (%+v, %v), want the reattached session's end", res, err)
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.rows) != 1 || spy.rows[0].PodUID != deathUID || spy.rows[0].Node != "sf-1" || spy.rows[0].BootID != "b-1" {
		t.Fatalf("rows after the place's writes %+v, want one naming %s on sf-1 at boot b-1", spy.rows, deathUID)
	}
}

// A stop an earlier factoryd sent lost its decision with that factoryd. A
// memory guard's kill inside it ends the session free, with the class line:
// the reattached session whose log ends without a result is
// platform_killed, and a pod gone at the reattach hands its line to the
// fresh session. The pod's deletion stays factoryd's own, so the kill
// line, not the pod's absence, names the cause.
func TestAStopTheFactorydBeforeSentGoesFree(t *testing.T) {
	const line = "Your previous session did not fail on its own. The node's memory guard killed its pod on sf-1 at "
	for name, gone := range map[string]bool{"the reattached pod": false, "the pod gone at the reattach": true} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t2", nil)
			g.kube.keepDeleted = true
			first := g.detach(t, modelCall+cutLogs)
			if err := g.store.SetLiveSessionStopping(context.Background(), "t2", first.Owner, time.Now()); err != nil {
				t.Fatal(err)
			}
			at := time.Now()
			g.kernel.kills = func(int) []KernelKill {
				return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at, Seq: 5}}
			}
			key := first.Namespace + "/" + first.Pod
			g.kube.mu.Lock()
			if gone {
				delete(g.kube.pods, key)
			} else {
				g.kube.pods[key].deleted, g.kube.pods[key].phase = true, "Failed"
			}
			g.kube.mu.Unlock()
			var bodies []string
			if gone {
				bodies = []string{pushedLine("c2") + "\n" + resultLine(true, "pushed")}
			}
			res, err := runSessionIn(t, g.r, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, bodies, func(env *testsuite.TestActivityEnvironment) {
				env.SetHeartbeatDetails(sessionProgress{SessionID: first.SessionID, Running: true, Events: 1})
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := g.stored(t, "t2", first.SessionID)
			if rec.Class != DeathPlatform || rec.Rule != RuleGuardKill || rec.Decided || len(rec.Lines) != 1 || !strings.HasPrefix(rec.Lines[0], line) {
				t.Fatalf("stored = %+v, want the guard kill, free, with its class line", rec)
			}
			if gone {
				findings, _ := timelineStep(t, g.objects, "t2", "session_start")["findings"].([]any)
				if res.SessionID == first.SessionID || !slices.Contains(findings, any(rec.Lines[0])) {
					t.Fatalf("the fresh session %s's findings %q, want the class line", res.SessionID, findings)
				}
				return
			}
			if res.SessionID != first.SessionID || res.Outcome != OutcomePlatformKilled || !slices.Equal(res.Death.Lines, rec.Lines) {
				t.Fatalf("result = %q of %s, lines %q; want the reattached session platform_killed with the class line", res.Outcome, res.SessionID, res.Death.Lines)
			}
		})
	}
}

// An earlier factoryd sent a held card's session its stop and died; its
// pod is gone at the reattach. The end goes free with its class line,
// which the fresh session is given. The hold stops that session as it
// registers: it ends held, decided, and its result hands the free line to
// no one, so the session after the release never reads it.
func TestAHeldCardsFreeEndAfterARestartStopsAtTheFreshSession(t *testing.T) {
	const line = "Your previous session did not fail on its own. The node's memory guard killed its pod on sf-1 at "
	g := newDeathRig(t, "t2", nil)
	g.kube.keepDeleted = true
	first := g.detach(t, modelCall+cutLogs)
	card := g.store.tasks["t2"]
	card.Kind, card.Hold = "agent", &CardHold{Reason: "out of the way", By: "sebastian", At: time.Now()}
	g.store.tasks["t2"] = card
	if err := g.store.SetLiveSessionStopping(context.Background(), "t2", first.Owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	g.kernel.kills = func(int) []KernelKill {
		return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at, Seq: 5}}
	}
	g.kube.mu.Lock()
	delete(g.kube.pods, first.Namespace+"/"+first.Pod)
	g.kube.mu.Unlock()
	res, err := runSessionIn(t, g.r, SessionInput{TaskID: "t2", Attempt: 1, Model: "m", HoldStop: true}, []string{modelCall + sigtermLogs}, func(env *testsuite.TestActivityEnvironment) {
		env.SetHeartbeatDetails(sessionProgress{SessionID: first.SessionID, Running: true, Events: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := g.stored(t, "t2", first.SessionID)
	if rec.Class != DeathPlatform || rec.Rule != RuleGuardKill || rec.Decided || len(rec.Lines) != 1 || !strings.HasPrefix(rec.Lines[0], line) ||
		!strings.HasSuffix(rec.Lines[0], " That session does not count against the card.") {
		t.Fatalf("stored = %+v, want the guard kill, free, with its class line", rec)
	}
	findings, _ := timelineStep(t, g.objects, "t2", "session_start")["findings"].([]any)
	if res.SessionID == first.SessionID || !slices.Contains(findings, any(rec.Lines[0])) {
		t.Fatalf("the fresh session %s's findings %q, want the class line", res.SessionID, findings)
	}
	if res.Outcome != OutcomeHeld || res.Trip != string(TripHold) || res.Death == nil || !res.Death.Decided || len(res.Death.Lines) != 0 {
		t.Fatalf("result = %+v, death %+v; want the fresh session held, decided, with no line", res, res.Death)
	}
	if told := strings.Join(slices.Concat(res.Findings, []string{res.Summary, res.LastMessage}), "\n"); strings.Contains(told, "does not count") {
		t.Fatalf("the held result hands on %q, want nothing of the free end", told)
	}
}

// A factoryd that died inside its own stop leaves the pod deleting: the
// next one reattaches and reads the worker's stopped result. The stop the
// row records is factoryd's own, so the worker reported its end: the
// deletion, and a node NotReady at the read, are no platform death.
func TestReattachToAPodFactorydWasStopping(t *testing.T) {
	for name, ready := range map[string]bool{"node ready": true, "node not ready": false} {
		t.Run(name, func(t *testing.T) {
			g := newDeathRig(t, "t2", nil)
			g.kube.keepDeleted = true
			first := g.detach(t, modelCall+cutLogs+stoppedResultLine("stopped; no work in progress to push")+"\n")
			if err := g.store.SetLiveSessionStopping(context.Background(), "t2", first.Owner, time.Now()); err != nil {
				t.Fatal(err)
			}
			g.kube.mu.Lock()
			g.kube.pods[first.Namespace+"/"+first.Pod].deleted = true
			g.kube.nodeStates["sf-1"] = NodeState{Name: "sf-1", BootID: "b-1", Ready: ready}
			g.kube.mu.Unlock()
			res, err := runSessionIn(t, g.r, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, func(env *testsuite.TestActivityEnvironment) {
				env.SetHeartbeatDetails(sessionProgress{SessionID: first.SessionID, Running: true, Events: 1})
			})
			if err != nil || res.SessionID != first.SessionID || res.Outcome != OutcomeNoPush || res.Death == nil || res.Death.Class != DeathUnknown || len(res.Death.Lines) != 0 {
				t.Fatalf("result = (%+v, %v), death %+v; want the reattached session's no_push with no cluster cause and no line", res, err, res.Death)
			}
		})
	}
}

// A node that went NotReady at the session's end is the platform's, though
// it answers again: the incident log holds the flip, and it outranks the
// pod's own memory kill. A flip earlier than the end's last 15 minutes, of
// another node, or before the session leaves the kill the cause, and so
// does any flip the node came back from when the read is of a live pod or
// of one factoryd stopped: there the end's evidence alone counts.
func TestANodeNotReadyDuringTheSessionIsPlatform(t *testing.T) {
	ctx := context.Background()
	kube, in := deadPod()
	in.started = in.ended.Add(-2 * time.Hour)
	memcg := &scriptedKernel{kills: func(int) []KernelKill {
		return []KernelKill{{Source: "kernel", Node: "sf-1", PodUID: deathUID, Constraint: "CONSTRAINT_MEMCG", At: in.ended.Add(-time.Minute), Seq: 3}}
	}}
	for name, tc := range map[string]struct {
		node          string
		at            time.Time
		live, stopped bool
		class         DeathClass
		rule          DeathRule
	}{
		"its node 5 minutes before the end":                    {"sf-1", in.ended.Add(-5 * time.Minute), false, false, DeathPlatform, RuleNodeNotReady},
		"its node 40 minutes before the end":                   {"sf-1", in.ended.Add(-40 * time.Minute), false, false, DeathOwnLimit, RuleMemoryLimit},
		"another node at the end":                              {"sf-2", in.ended.Add(-5 * time.Minute), false, false, DeathOwnLimit, RuleMemoryLimit},
		"its node before the session":                          {"sf-1", in.started.Add(-time.Hour), false, false, DeathOwnLimit, RuleMemoryLimit},
		"its node 5 minutes before a live read":                {"sf-1", in.ended.Add(-5 * time.Minute), true, false, DeathOwnLimit, RuleMemoryLimit},
		"its node 5 minutes before the end of factoryd's stop": {"sf-1", in.ended.Add(-5 * time.Minute), false, true, DeathOwnLimit, RuleMemoryLimit},
	} {
		cluster := newFakeClusterStore()
		if _, err := cluster.AddPlatformIncidents(ctx, []PlatformIncident{{Key: "notready/" + tc.node, At: tc.at, Kind: IncidentNodeNotReady, Subject: tc.node, Node: tc.node}}); err != nil {
			t.Fatal(err)
		}
		read := in
		read.live, read.stoppedByFactory = tc.live, tc.stopped
		if r := (deathReader{kube: kube, cluster: cluster, kernel: memcg}).read(ctx, read); r.Class != tc.class || r.Rule != tc.rule {
			t.Errorf("%s: %s %s, want %s %s", name, r.Class, r.Rule, tc.class, tc.rule)
		}
	}
}

// The stored record holds no raw message text: the pod's events keep no
// message, and an eviction keeps the resource its message names, never the
// message. The result the workflow takes, which rides the trip into the
// case facts, carries the class, the rule and the lines, and no events.
func TestTheEventsStayOnTheStoredRecord(t *testing.T) {
	const msg = "The node was low on resource: memory. Threshold quantity: 100Mi, available: 50Mi. TOKEN=ghp_secretvalue"
	var kube *fakeKube
	g := newDeathRig(t, "t5e", func(p *fakePod) {
		p.reason, p.message = "Evicted", msg
		kube.podEvents = map[string][]PodEvent{p.ns + "/" + p.name: {{Reason: "Evicted", Type: "Warning", Message: msg, Count: 1}}}
	})
	kube = g.kube
	res := g.run(t, modelCall)
	stored := g.stored(t, "t5e", res.SessionID)
	if want := []PodEvent{{Reason: "Evicted", Type: "Warning", Count: 1}}; !reflect.DeepEqual(stored.Events, want) {
		t.Fatalf("stored events = %+v, want %+v: the eviction with no message", stored.Events, want)
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "ghp_") || strings.Contains(string(raw), "Threshold") || stored.Resource != "memory" {
		t.Fatalf("stored record = %s, want the resource memory and no word of the eviction's message", raw)
	}
	if d := res.Death; d == nil || d.Events != nil || d.Class != DeathPlatform || d.Rule != RuleNodePressure ||
		len(d.Lines) != 1 || !slices.Equal(d.Lines, stored.Lines) {
		t.Fatalf("the result's death = %+v, want the stored one's class, rule and lines without its events", d)
	}
}

// A death with no cluster cause is stored, and the card's timeline stays as
// it was: no cause on the end's line or its fact row.
func TestAnUnknownDeathKeepsTheTimelinePlain(t *testing.T) {
	g := newDeathRig(t, "t5u", func(p *fakePod) {
		p.containers = []ContainerState{{Name: "worker", State: "terminated", Reason: "Error", ExitCode: 1}}
	})
	res := g.run(t, modelCall)
	if res.Outcome != OutcomeNoPush || res.Death == nil || res.Death.Class != DeathUnknown {
		t.Fatalf("result = %+v, death %+v; want no_push with no cluster cause", res, res.Death)
	}
	if rec := g.stored(t, "t5u", res.SessionID); rec.Class != DeathUnknown {
		t.Fatalf("stored = %+v, want the unknown record", rec)
	}
	if end := timelineStep(t, g.objects, "t5u", "session_end"); end["cause"] != nil {
		t.Fatalf("session_end = %v, want no cause", end)
	}
	for _, e := range g.store.events {
		if e.Kind == EventSessionEnd && e.Detail["cause"] != nil {
			t.Fatalf("session_end fact = %+v, want no cause", e)
		}
	}
}

// A result recorded before the death record holds the memory kill under
// its old key: it decodes, with no death.
func TestAnOldResultWithAKillDecodes(t *testing.T) {
	var res SessionResult
	if err := json.Unmarshal([]byte(`{"Outcome":"no_push","killed":{"reason":"OOMKilled","exit_code":137}}`), &res); err != nil || res.Death != nil || res.Outcome != OutcomeNoPush {
		t.Fatalf("decoded %+v, %v; want no_push with no death", res, err)
	}
}

// The death of a session rides the stop that follows it into the trip's
// input; a run from before the change id carries none, and a later
// session with no death clears it.
func TestTripFactsCarryTheDeath(t *testing.T) {
	death := &DeathRecord{Class: DeathOwnLimit, Rule: RuleMemoryLimit, Reason: "OOMKilled", ExitCode: 137, Container: "worker", LastCommand: "go test -race ./..."}
	stopped := func() SessionResult {
		return checkinStopped("s2", OutcomeCheckinHuman, &CheckInOutcome{Decision: RungHandUp, Reason: "the session died twice",
			Record: &CheckInRecord{Moment: CheckInDead, Session: "s2", ParentSession: "s1"}})
	}
	carried := stopped()
	carried.Death = death
	for name, tc := range map[string]struct {
		pinned  bool
		stopped SessionResult
		want    *DeathRecord
	}{
		"gated":             {false, carried, death},
		"before the change": {true, carried, nil},
		"cleared":           {false, stopped(), nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := newWorkflowHarness(t)
			h.taskConfig = askTaskConfig()
			if tc.pinned {
				h.env.OnGetVersion("session-kill", workflow.DefaultVersion, versionSessionKill).Return(workflow.DefaultVersion)
			}
			deadSessions(h, SessionResult{Outcome: OutcomeNoPush, SessionID: "s1", Summary: "stopped", Death: death}, tc.stopped, pushed("s3", "c3"))
			h.onChecks(ChecksResult{State: ChecksSuccess})
			h.signalAfter(time.Hour, SignalHumanComment, TaskSignal{Author: "sebastian", Body: "go on", Comment: 602})
			h.signalAfter(3*time.Hour, SignalPRMerged, TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(t); final != "done" || len(h.trips) == 0 {
				t.Fatalf("final = %q, trips %d", final, len(h.trips))
			}
			if got := h.trips[0].Death; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the stop's death = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A session's end with a cause shows it after the outcome's words.
func TestDigestShowsTheCause(t *testing.T) {
	g := newDigestRig(nil)
	g.line(t, 5, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
	g.line(t, 10, "session_end", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1, "outcome": "platform_killed",
		"cause": "the node's memory guard killed the pod", "started": rfc3339(digestAt(5))})
	g.session(t, 15, 20, 2, "no_push")
	got := g.digest(t).Render()
	if !strings.Contains(got, "→ platform killed: the node's memory guard killed the pod\n") || !strings.Contains(got, "→ no push\n") {
		t.Fatalf("Render =\n%s\nwant the cause after the platform death's words and none after the plain end", got)
	}
}

// Rung 1 reads the last session's death: a memory limit as the sandbox's
// kill with its reason, exit code and command, another cause by its phrase,
// with the command when one is known, and no cluster cause not at all.
func TestRungOneNamesTheDeath(t *testing.T) {
	r := new(Runner)
	in := ActInput{Rung: 1, Res: Resolution{Action: ActContinue, Note: "go"}}
	for name, tc := range map[string]struct {
		death           *DeathRecord
		statement, note string
	}{
		"memory": {&DeathRecord{Class: DeathOwnLimit, Rule: RuleMemoryLimit, Reason: "OOMKilled", ExitCode: 137, LastCommand: "go test -race ./..."},
			"The sandbox killed the last session for its memory (OOMKilled, exit code 137) while it ran: go test -race ./...",
			"The sandbox killed the last session for its memory while it ran: go test -race ./..."},
		"guard": {&DeathRecord{Class: DeathPlatform, Rule: RuleGuardKill, LastCommand: "make build"},
			"The last session ended: the node's memory guard killed the pod while it ran: make build",
			"The last session ended: the node's memory guard killed the pod while it ran: make build"},
		"storage, no command": {&DeathRecord{Class: DeathOwnLimit, Rule: RuleStorageLimit},
			"The last session ended: the pod passed its storage limit.", "The last session ended: the pod passed its storage limit."},
		"unknown": {&DeathRecord{Class: DeathUnknown, Rule: RuleNone, LastCommand: "make build"}, "", ""},
	} {
		f := CaseFacts{Death: tc.death}
		statement := r.rungStatement(Case{Kind: CaseSessionCap, Problem: "PROBLEM"}, f, "DIGEST", nil, 1)
		_, after := r.sessionParts(f, in)
		switch {
		case tc.statement == "" && (strings.Contains(statement, "The last session ended") || strings.Contains(statement, "The sandbox killed")):
			t.Errorf("%s: statement names the death:\n%s", name, statement)
		case tc.statement != "" && !strings.Contains(statement, "\n"+tc.statement+"\n"):
			t.Errorf("%s: statement\n%s\nwant the line %q", name, statement, tc.statement)
		case tc.note == "" && len(after) != 0, tc.note != "" && (len(after) != 1 || after[0] != tc.note):
			t.Errorf("%s: note parts %q, want %q", name, after, tc.note)
		}
	}
}
