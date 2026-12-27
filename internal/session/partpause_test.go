package session_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

const pausedFor = "waits for the move of part forgejo, card #40: no session starts until it ends"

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

// Under the pause no card starts, no resumed card takes its slot and no
// session of a running card gets room, whatever the nodes have free. A card
// of the project canary does. Once the move's card ends, however it ends,
// the pause holds nothing.
func TestAPartsPauseStartsNoSession(t *testing.T) {
	ctx := context.Background()
	w, b := pausedWorld(t)
	w.task(kernel.Task{ID: "t-new", Kind: "agent", Status: "queued", Objective: "new", Repository: repo, Track: "direct", IssueNumber: 1})
	w.task(kernel.Task{ID: "t-back", Kind: "agent", Status: "waiting-human", Objective: "back", Repository: repo, Track: "direct", IssueNumber: 2})
	w.task(kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Objective: "run", Repository: repo, Track: "direct", IssueNumber: 3})
	w.task(kernel.Task{ID: "t-canary", Kind: "agent", Status: "queued", Objective: "canary", Repository: "canary/canary", Source: kernel.SourceCanary, Track: "direct", IssueNumber: 1})
	need := kube.PodNeed{Memory: 1 << 30}
	take := func(id string) (bool, string) {
		t.Helper()
		_, release, why, _, err := w.runner.Placer.Take(ctx, "factory-agents-"+id+"/worker-s-2", need, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if release != nil {
			release()
		}
		return release != nil, why
	}
	reason := func(id string) string {
		t.Helper()
		c, _, err := w.pg.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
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
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = 't-part'`); err != nil {
		t.Fatal(err)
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
}

// A green card keeps its place in the merge queue under the pause, and takes
// its turn after it.
func TestAPartsPauseHoldsTheMergeQueue(t *testing.T) {
	ctx := context.Background()
	w, _ := pausedWorld(t)
	w.task(kernel.Task{ID: "t-green", Kind: "agent", Status: "in-review", Objective: "green", Repository: repo, Source: kernel.SourceBump, Track: "direct", IssueNumber: 1})
	if ahead, err := w.runner.EnterQueue(ctx, "t-green"); err != nil || ahead != 1 {
		t.Fatalf("%d ahead, %v; want the pause as the one entry ahead", ahead, err)
	}
	if c, _, err := w.pg.Task(ctx, "t-green"); err != nil || c.Gate != gateresults.GateMergeQueue {
		t.Fatalf("gate %q, %v; want the merge queue", c.Gate, err)
	}
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-part'`); err != nil {
		t.Fatal(err)
	}
	if ahead, err := w.runner.EnterQueue(ctx, "t-green"); err != nil || ahead != 0 {
		t.Fatalf("%d ahead, %v; want its turn once the move ended", ahead, err)
	}
}

// A session is busy from the promise of its room on, and while its pod waits
// for a node, so a quiet read under the pause means that none starts.
func TestBusyCountsPromisedAndPendingSessions(t *testing.T) {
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
