package session_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const pausedFor = "waits for the update of forgejo, card #40: no session, check or merge starts until it ends"

// pausedWorld is a world whose move of the part forgejo, card #40, pauses
// the sessions.
func pausedWorld(t *testing.T) (*world, factoryd.BoundedWorkflows) {
	t.Helper()
	w := newWorld(t)
	w.runner.Placer.Pauses = w.pg
	w.task(kernel.Task{ID: "t-part", Kind: "agent", Status: "in-review", Objective: "move forgejo", Repository: "sf/infra", Source: kernel.SourcePart, Track: "direct", IssueNumber: 40})
	if _, err := w.pg.StartPause(context.Background(), "t-part", "forgejo", time.Now()); err != nil {
		t.Fatal(err)
	}
	return w, factoryd.BoundedWorkflows{Workflows: w.flows, Store: w.pg, Policy: func() policy.Tree { return policyVersion().Tree }, Placer: w.runner.Placer}
}

// Under the pause no card starts, no resumed card takes its slot, and no
// session, no gate's runner pod and no CI job gets room, whatever the nodes have
// free. A card and a job of the project canary do, and so does a job of the
// move's own repository, whose checks the move waits for. Once the move's card
// ends, however it ends, the pause holds nothing.
func TestAPartsPauseStartsNoSession(t *testing.T) {
	ctx := context.Background()
	w, b := pausedWorld(t)
	w.task(kernel.Task{ID: "t-new", Kind: "agent", Status: "queued", Objective: "new", Repository: repo, Track: "direct", IssueNumber: 1})
	w.task(kernel.Task{ID: "t-back", Kind: "agent", Status: "waiting-human", Objective: "back", Repository: repo, Track: "direct", IssueNumber: 2})
	w.task(kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Objective: "run", Repository: repo, Track: "direct", IssueNumber: 3})
	w.task(kernel.Task{ID: "t-canary", Kind: "agent", Status: "queued", Objective: "canary", Repository: "canary/canary", Source: kernel.SourceCanary, Track: "direct", IssueNumber: 1})
	need := kube.PodNeed{Memory: 1 << 30}
	took := func(_ string, release func(), why string, queued factoryd.Queue, err error) (bool, string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if release != nil {
			release()
		} else if queued != factoryd.Paused {
			t.Errorf("a held pod is queued as %v, want as paused", queued)
		}
		return release != nil, why
	}
	take := func(id string) (bool, string) {
		t.Helper()
		return took(w.runner.Placer.Take(ctx, "factory-agents-"+id+"/worker-s-2", need, time.Now()))
	}
	gate := func(id string) (bool, string) {
		t.Helper()
		return took(w.runner.Placer.Take(ctx, "factory-agents-"+id+"/repro-1", need, time.Now()))
	}
	job := func(repository string) (bool, string) {
		t.Helper()
		return took(w.runner.Placer.TakeJob(ctx, repository, "factory-agents-ci-7/ci-runner", need, time.Now()))
	}
	reason := func(id string) string {
		t.Helper()
		c, _, err := w.pg.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if c.QueueFactory != (c.QueueReason == pausedFor) {
			t.Errorf("card %s says %q and that the factory holds it: %v", id, c.QueueReason, c.QueueFactory)
		}
		return c.QueueReason
	}
	for _, id := range []string{"t-new", "t-canary"} {
		if err := b.Start(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(w.flows.starts, []string{"t-canary"}) || reason("t-new") != pausedFor {
		t.Errorf("starts %v, the new card says %q; want the canary alone, and %q", w.flows.starts, reason("t-new"), pausedFor)
	}
	if slot, err := w.runner.AdmitResume(ctx, "t-back", time.Now()); err != nil || slot.Granted || reason("t-back") != pausedFor {
		t.Errorf("the resumed card's slot %+v, %v, reason %q; want refused for %q", slot, err, reason("t-back"), pausedFor)
	}
	if ok, why := take("t-run"); ok || why != pausedFor {
		t.Errorf("the running card's next session got room %v, %q; want none for %q", ok, why, pausedFor)
	}
	if ok, why := take("t-canary"); !ok {
		t.Errorf("the canary's session got no room: %q", why)
	}
	if ok, why := gate("t-run"); ok || why != pausedFor {
		t.Errorf("the gate's pod got room %v, %q; want none for %q", ok, why, pausedFor)
	}
	if ok, why := gate("t-canary"); !ok {
		t.Errorf("the canary's gate got no room: %q", why)
	}
	if ok, why := job(repo); ok || why != pausedFor {
		t.Errorf("the CI job got room %v, %q; want none for %q", ok, why, pausedFor)
	}
	for _, free := range []string{"canary/canary", "sf/infra"} {
		if ok, why := job(free); !ok {
			t.Errorf("a CI job of %s got no room: %q", free, why)
		}
	}
	const upkeep = "factory-agents-upstream-1/upstream-copy"
	if _, release, why, err := w.runner.Placer.Begin(ctx, upkeep, kube.PodNeed{}); err != nil || release != nil || why != pausedFor {
		t.Errorf("the factory's own pod may start %v, %q, %v; want it held for %q", release != nil, why, err, pausedFor)
	}
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = 't-part'`); err != nil {
		t.Fatal(err)
	}
	if _, release, why, err := w.runner.Placer.Begin(ctx, upkeep, kube.PodNeed{}); err != nil || release == nil {
		t.Errorf("the factory's own pod is still held: %q, %v", why, err)
	}
	if slot, err := w.runner.AdmitResume(ctx, "t-back", time.Now()); err != nil || !slot.Granted {
		t.Errorf("the resumed card's slot %+v, %v; want it granted once the move's card failed", slot, err)
	}
	if err := b.Start(ctx, "t-new"); err != nil || !slices.Contains(w.flows.starts, "t-new") {
		t.Errorf("starts %v, %v, reason %q; want the new card once the move's card failed", w.flows.starts, err, reason("t-new"))
	}
	if ok, why := take("t-run"); !ok {
		t.Errorf("the running card still gets no room: %q", why)
	}
	if ok, why := job(repo); !ok {
		t.Errorf("the CI job still gets no room: %q", why)
	}
}

// A session that the pause holds back keeps no room from one of the project
// canary, though it began to wait earlier: the node has room for one of them. The
// factory's own canary is first in line anyway, so the card here is another's.
func TestAHeldSessionKeepsNoRoomFromTheCanary(t *testing.T) {
	w, _ := pausedWorld(t)
	w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("5Gi"))
	w.task(kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Objective: "run", Repository: repo, Track: "direct", IssueNumber: 3})
	w.task(kernel.Task{ID: "t-canary", Kind: "agent", Status: "running", Objective: "canary", Repository: "canary/canary", Source: kernel.SourceWebhook, Track: "direct", IssueNumber: 1})
	awaitRoom := func(ctx context.Context, id string) error {
		env := w.actEnv()
		env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
		_, err := env.ExecuteActivity(stepnames.ActivityAwaitRoom, id, time.Time{})
		return err
	}
	ctx, stop := context.WithCancel(t.Context())
	held := make(chan error, 1)
	go func() { held <- awaitRoom(ctx, "t-run") }()
	defer func() { stop(); <-held }()
	short, end := context.WithTimeout(t.Context(), 15*time.Second)
	defer end()
	if !pollFor(short.Done(), func() bool {
		c, _, err := w.pg.Task(t.Context(), "t-run")
		return err == nil && c.QueueReason == pausedFor && c.QueueFactory
	}) {
		t.Fatal("the held card never showed the pause")
	}
	if err := awaitRoom(short, "t-canary"); err != nil {
		t.Fatalf("the canary's session waits behind the held one: %v", err)
	}
}

// A session, a gate's runner pod and a CI job are busy from the promise of their
// room on, and while their pod waits for a node, so a quiet read under the pause
// means that none starts. A pod of the factory's own upkeep is too, from its
// start on. Another pod is not.
func TestBusyCountsPromisedAndPendingPods(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	busy := func() []string {
		t.Helper()
		b, err := w.runner.Placer.Busy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if b := busy(); len(b) != 0 {
		t.Fatalf("busy %v on empty nodes", b)
	}
	_, release, _, _, err := w.runner.Placer.Take(ctx, "factory-agents-t1/worker-s-1", kube.PodNeed{Memory: 1 << 30}, time.Now())
	if err != nil || release == nil {
		t.Fatal(err)
	}
	if b := busy(); !slices.Equal(b, []string{"factory-agents-t1"}) {
		t.Fatalf("busy %v, want the promised session", b)
	}
	release()
	w.kube.Put("/api/v1/namespaces/factory-agents-t2/pods/worker-s-1", `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"worker-s-1","namespace":"factory-agents-t2"},"spec":{"containers":[{"name":"w"}]},"status":{"phase":"Pending"}}`)
	if b := busy(); !slices.Equal(b, []string{"factory-agents-t2"}) {
		t.Fatalf("busy %v, want the session whose pod no node holds yet", b)
	}
	for _, pod := range []string{"factory-agents-t3/repro-1", "factory-agents-ci-7/ci-runner", "platform/litellm-0"} {
		ns, name, _ := strings.Cut(pod, "/")
		w.kube.Put("/api/v1/namespaces/"+ns+"/pods/"+name, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"`+name+`","namespace":"`+ns+`"},"spec":{"nodeName":"sf-1","containers":[{"name":"w"}]},"status":{"phase":"Running"}}`)
	}
	if _, release, _, _, err := w.runner.Placer.TakeJob(ctx, repo, "factory-agents-ci-8/ci-runner", kube.PodNeed{Memory: 1 << 20}, time.Now()); err != nil || release == nil {
		t.Fatal(err)
	}
	if b := busy(); !slices.Equal(b, []string{"factory-agents-ci-7", "factory-agents-ci-8", "factory-agents-t2", "factory-agents-t3"}) {
		t.Fatalf("busy %v, want the session, the gate's pod and both CI jobs", b)
	}
	_, begun, _, err := w.runner.Placer.Begin(ctx, "factory-agents-upstream-1/vulnerability-scan", kube.PodNeed{})
	if err != nil || begun == nil {
		t.Fatal(err)
	}
	w.kube.Put("/api/v1/namespaces/factory-agents-upstream-2/pods/upstream-update", `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"upstream-update","namespace":"factory-agents-upstream-2"},"spec":{"nodeName":"sf-1","containers":[{"name":"w"}]},"status":{"phase":"Running"}}`)
	if b := busy(); !slices.Equal(b[4:], []string{"factory-agents-upstream-1", "factory-agents-upstream-2"}) {
		t.Fatalf("busy %v, want the scan that begins and the update that runs", b)
	}
	begun()
	if b := busy(); len(b) != 5 {
		t.Fatalf("busy %v, want the scan gone", b)
	}
}

// The canary of a node runs on that node, cordoned as it is, and the event
// names the node the cluster ran it on. Any other card's session keeps off a
// cordoned node, whatever its events say.
func TestANodesCanaryRunsOnItsCordonedNode(t *testing.T) {
	cordoned := strings.Replace(strings.ReplaceAll(nodeJSON(), "sf-1", "sf-2"), `"status":`, `"spec":{"unschedulable":true,"taints":[{"key":"node.kubernetes.io/unschedulable","effect":"NoSchedule"}]},"status":`, 1)
	logs := pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" + resultLine(true, "pushed")
	type pod struct {
		Spec struct {
			Affinity    json.RawMessage `json:"affinity"`
			Tolerations []struct{ Key, Effect string }
		} `json:"spec"`
	}
	run := func(source string) (*world, pod) {
		t.Helper()
		w := newWorld(t)
		w.kube.Put("/api/v1/nodes/sf-2", cordoned)
		seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
		w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a line", Repository: repo, SHA: seed, Track: "direct", Source: source})
		if _, err := w.pg.Record(context.Background(), kernel.Event{Repository: repo, TaskID: "t1", Kind: kernel.EventCanaryFiled, Actor: "x", Via: kernel.ViaFactoryd, Detail: map[string]any{"node": "sf-2"}}); err != nil {
			t.Fatal(err)
		}
		if res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, logs); err != nil || res.Outcome != activityio.OutcomePushed {
			t.Fatalf("RunSession = %q, %v; want pushed", res.Outcome, err)
		}
		var p pod
		for _, r := range w.kube.Requests() {
			if r.Method == http.MethodPost && r.Path == "/api/v1/namespaces/factory-agents-t1/pods" {
				if err := json.Unmarshal(r.Body, &p); err != nil {
					t.Fatal(err)
				}
			}
		}
		return w, p
	}
	w, canary := run(kernel.SourceCanary)
	if !strings.Contains(string(canary.Spec.Affinity), `"values":["sf-2"]`) || len(canary.Spec.Tolerations) != 1 || canary.Spec.Tolerations[0].Key != "node.kubernetes.io/unschedulable" {
		t.Errorf("the canary's pod: affinity %s, tolerations %v; want sf-2 and its cordon tolerated", canary.Spec.Affinity, canary.Spec.Tolerations)
	}
	ran, err := w.pg.TaskEventsOfKind(context.Background(), "t1", kernel.EventCanaryRan, 5)
	if err != nil || len(ran) != 1 {
		t.Fatalf("canary_ran %v, %v; want one", ran, err)
	}
	_, other := run(kernel.SourceWebhook)
	if !strings.Contains(string(other.Spec.Affinity), `"values":["sf-1"]`) || len(other.Spec.Tolerations) != 0 {
		t.Errorf("an ordinary card's pod: affinity %s, tolerations %v; want sf-1 alone", other.Spec.Affinity, other.Spec.Tolerations)
	}
}
