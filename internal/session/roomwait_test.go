package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// nodeOfMemory is the rig's one node with that much allocatable memory.
func nodeOfMemory(mem string) string {
	return fmt.Sprintf(`{"apiVersion":"v1","kind":"Node","metadata":{"name":"sf-1"},`+
		`"status":{"allocatable":{"cpu":"4000m","memory":%q,"ephemeral-storage":"250Gi"},`+
		`"capacity":{"cpu":"4000m","memory":%q,"ephemeral-storage":"250Gi"},`+
		`"conditions":[{"type":"Ready","status":"True"}]}}`, mem, mem)
}

// A session queued for its room waits its turn and starts after the wait,
// without a pod of its own: the card goes queued with the node wait and
// creates no pod while another session leaves 3Gi of the node's 8Gi, and
// once that session ended the pod starts and the session ends pushed, its
// card running again with no wait left on it.
func TestASessionQueuedForItsRoomWaitsItsTurnAndStartsAfterTheWait(t *testing.T) {
	w := newWorld(t)
	w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("8Gi"))
	const other = "/api/v1/namespaces/factory-agents-t0/pods/worker-s-0"
	w.kube.Put(other, `{"spec":{"nodeName":"sf-1","containers":[{"resources":{"requests":{"memory":"5Gi"}}}]}}`)
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	want := sessionfacts.NodeWaitReason + "a session needs 4Gi of memory, and no node has it free. 1 session holds the nodes."
	var freed time.Time
	logs := pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" + resultLine(true, "pushed")
	res, err := w.runWith(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		[]string{logs}, nil, func(done <-chan struct{}) {
			if !pollFor(done, func() bool {
				row, _, err := w.pg.Task(context.Background(), "t1")
				return err == nil && row.Status == "queued" && row.QueueReason == want && row.QueueFactory && row.ResumedAt != nil
			}) {
				t.Errorf("the session never waited with %q", want)
				return
			}
			time.Sleep(100 * time.Millisecond)
			if pods := w.podsOf("factory-agents-t1"); len(pods) != 0 {
				t.Fatalf("%d pods of a session that only waits for a node", len(pods))
			}
			freed = time.Now()
			w.kube.Delete(other)
		})
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != activityio.OutcomePushed {
		t.Fatalf("outcome = %q, want the session started after the wait and pushed", res.Outcome)
	}
	if !res.Started.After(freed) {
		t.Fatalf("the session started %v, want after the room was freed at %v", res.Started, freed)
	}
	row, _, err := w.pg.Task(context.Background(), "t1")
	if err != nil || row.Status != "running" || row.QueueReason != "" || row.QueueFactory || row.ResumedAt != nil {
		t.Fatalf("card after the room = %s %q resumed %v, %v; want running, no wait left on it", row.Status, row.QueueReason, row.ResumedAt, err)
	}
}

// A card an earlier factoryd left queued for its room, its wait lost with
// that process, runs again once its session finds the room: the node has
// 64Gi, the session takes its 4Gi at once, and the card passes the work
// bound back to running before the session ends pushed.
func TestACardAnEarlierFactorydLeftWaitingForItsRoomRunsAgainWithItsSession(t *testing.T) {
	w := newWorld(t)
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	if parked, err := w.pg.SetResumeWait(context.Background(), "t1", sessionfacts.NodeWaitReason+"no node has 4Gi of memory free", true, time.Now()); err != nil || !parked {
		t.Fatalf("park the card as the earlier factoryd did: %v %v", parked, err)
	}
	logs := pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" + resultLine(true, "pushed")
	res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, logs)
	if err != nil || res.Outcome != activityio.OutcomePushed {
		t.Fatalf("RunSession = %q, %v; want pushed", res.Outcome, err)
	}
	row, _, err := w.pg.Task(context.Background(), "t1")
	if err != nil || row.Status != "running" || row.QueueReason != "" || row.ResumedAt != nil {
		t.Fatalf("card after its session = %s %q resumed %v, %v; want running, no wait left on it", row.Status, row.QueueReason, row.ResumedAt, err)
	}
}

// A session's pod runs on the node its room was taken on: the placer
// takes it on sf-2, the node with the most memory free (128Gi against
// sf-1's 64Gi), and the pod is pinned there, as a CI runner's pod is.
func TestASessionsPodIsPinnedToTheNodeItsRoomWasTakenOn(t *testing.T) {
	w := newWorld(t)
	w.kube.Put("/api/v1/nodes/sf-2", strings.NewReplacer("sf-1", "sf-2", "64Gi", "128Gi").Replace(nodeJSON()))
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	logs := pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" + resultLine(true, "pushed")
	if res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, logs); err != nil || res.Outcome != activityio.OutcomePushed {
		t.Fatalf("RunSession = %q, %v; want pushed", res.Outcome, err)
	}
	var created []string
	for _, r := range w.kube.Requests() {
		if r.Method == http.MethodPost && r.Path == "/api/v1/namespaces/factory-agents-t1/pods" {
			var pod struct {
				Spec struct {
					Affinity json.RawMessage `json:"affinity"`
				} `json:"spec"`
			}
			if err := json.Unmarshal(r.Body, &pod); err != nil {
				t.Fatal(err)
			}
			created = append(created, string(pod.Spec.Affinity))
		}
	}
	want := `{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchFields":[{"key":"metadata.name","operator":"In","values":["sf-2"]}]}]}}}`
	if len(created) != 1 || created[0] != want {
		t.Fatalf("the pods were created with the affinities %q, want one pinned to sf-2", created)
	}
}

// A card that waits for room stands in the line with the CI jobs by the
// time its wait began, the queue_since every reader of the line sees. An
// earlier factoryd parked the card an hour ago; a CI job has waited for
// room for half an hour. The session's wait comes after the job's start,
// yet the card waited first: it takes the node's room and the job is not
// ahead of it, so the card never shows "1 ahead in line for a node".
func TestACardsWaitForRoomKeepsItsPlaceBeforeALaterJob(t *testing.T) {
	w := newWorld(t)
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	// the run's bubble starts its clock here
	bubble := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if parked, err := w.pg.SetResumeWait(context.Background(), "t1", sessionfacts.NodeWaitReason+"no node has 4Gi of memory free", true, bubble.Add(-time.Hour)); err != nil || !parked {
		t.Fatalf("park the card as the earlier factoryd did: %v %v", parked, err)
	}
	var jobGone atomic.Bool
	job := factoryd.RoomWait{Need: kube.PodNeed{Storage: 6 << 30, CPU: 1000, Memory: 4 << 30}, Since: bubble.Add(-30 * time.Minute)}
	w.runner.Placer.Jobs = func() []factoryd.RoomWait {
		if jobGone.Load() {
			return nil
		}
		return []factoryd.RoomWait{job}
	}
	behind := sessionfacts.NodeWaitReason + "1 ahead in line for a node"
	logs := pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" + resultLine(true, "pushed")
	res, err := w.runWith(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, []string{logs}, nil, func(done <-chan struct{}) {
		if pollFor(done, func() bool {
			row, _, err := w.pg.Task(context.Background(), "t1")
			return err == nil && row.QueueReason == behind
		}) {
			t.Errorf("the card waits behind the job that began to wait after it: %q", behind)
			jobGone.Store(true)
		}
	})
	if err != nil || res.Outcome != activityio.OutcomePushed {
		t.Fatalf("RunSession = %q, %v; want pushed", res.Outcome, err)
	}
}

// A card back from a human's answer takes its slot again with its room promised: the node has
// room for one coding session, and until the resumed card's pod takes it a never-started card
// is refused on the nodes, though its project has slots left.
func TestAResumedCardsRoomIsPromisedUntilItsPodTakesIt(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("5Gi"))
	w.task(kernel.Task{ID: "t1", Kind: "agent", Status: "waiting-human", Objective: "add a README line", Repository: repo, Track: "direct", IssueNumber: 1})
	w.task(kernel.Task{ID: "t2", Kind: "agent", Status: "queued", Objective: "add a second line", Repository: repo, Track: "direct", IssueNumber: 2})
	if slot, err := w.runner.AdmitResume(ctx, "t1", time.Now()); err != nil || !slot.Granted {
		t.Fatalf("the resumed card's slot = %+v, %v; want granted", slot, err)
	}
	b := factoryd.BoundedWorkflows{Workflows: w.flows, Store: w.pg, Policy: func() policy.Tree { return policyVersion().Tree }, Placer: w.runner.Placer}
	if err := b.Start(ctx, "t2"); err != nil {
		t.Fatal(err)
	}
	row, _, err := w.pg.Task(ctx, "t2")
	if err != nil || len(w.flows.starts) != 0 || !row.QueueFactory || row.QueueReason != sessionfacts.NodeWaitReason+"a session needs 4Gi of memory, and no node has it free. 1 session holds the nodes." {
		t.Fatalf("starts %v, the second card's reason %q, %v; want none started and %q", w.flows.starts, row.QueueReason, err, sessionfacts.NodeWaitReason+"a session needs 4Gi of memory, and no node has it free. 1 session holds the nodes.")
	}
}

// A session's pod the scheduler refuses room on the node it is pinned to
// never starts: at the first read of its start 30 seconds after the
// refusal began, within 2 seconds more, the session ends not started,
// naming the refusal, not at its start's wait of 10 minutes, and its pod
// is deleted, so the workflow takes room for the next session's pod again.
func TestASessionsPodRefusedRoomOnItsNodeEndsNotStarted(t *testing.T) {
	w := newWorld(t)
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	// the rig starts the pod after this one: this one stays Pending
	w.pods = []string{""}
	var pod string
	var refused, ended time.Time
	res, err := w.runWith(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil, nil, func(done <-chan struct{}) {
		if !pollFor(done, func() bool { return len(w.podsOf("factory-agents-t1")) == 1 }) {
			return
		}
		pod, refused = w.podsOf("factory-agents-t1")[0], time.Now()
		o, _ := w.kube.Object(pod)
		o["status"] = map[string]any{"phase": "Pending", "conditions": []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
			"message": "0/3 nodes are available: 1 Insufficient memory, 2 node(s) didn't satisfy plugin(s) [NodeAffinity].", "lastTransitionTime": refused.UTC().Format(time.RFC3339)}}}
		b, _ := json.Marshal(o)
		w.kube.Put(pod, string(b))
		<-done
		ended = time.Now()
	})
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != activityio.OutcomeNotStarted || !strings.Contains(res.Summary, "Unschedulable: 0/3 nodes are available: 1 Insufficient memory") {
		t.Fatalf("RunSession = %q %q, want not started on the refusal", res.Outcome, res.Summary)
	}
	if took := ended.Sub(refused); took > 32*time.Second {
		t.Fatalf("the session ended %s after the refusal began, want within 32s", took)
	}
	if _, ok := w.kube.Object(pod); ok {
		t.Fatalf("the refused pod %s is left", pod)
	}
}

// In an activity the workflow scheduled after its wait step, a session's
// pod the scheduler refuses room on its node fails the activity room lost,
// so the workflow waits for room again and counts no pod that never
// started. The pod is deleted, and sf-1, the rig's one node of 64Gi, counts
// as short of the pod's 4Gi of memory: a pod of 4Gi finds no room, one of
// 1Gi still does.
func TestARefusedPodOfAWaitedSessionLosesItsRoomAndHoldsTheNodeShort(t *testing.T) {
	w := newWorld(t)
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	w.pods = []string{""}
	var pod, whyBig string
	var big, small bool
	_, err := w.runWith(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small", RoomWaited: true}, nil, nil, func(done <-chan struct{}) {
		if !pollFor(done, func() bool { return len(w.podsOf("factory-agents-t1")) == 1 }) {
			return
		}
		pod = w.podsOf("factory-agents-t1")[0]
		o, _ := w.kube.Object(pod)
		o["status"] = map[string]any{"phase": "Pending", "conditions": []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
			"message": "0/3 nodes are available: 1 Insufficient memory, 2 node(s) didn't satisfy plugin(s) [NodeAffinity].", "lastTransitionTime": time.Now().UTC().Format(time.RFC3339)}}}
		b, _ := json.Marshal(o)
		w.kube.Put(pod, string(b))
		<-done
		// the placer's clock is the bubble's: its reads come before the
		// refusal's hold ends
		ctx := context.Background()
		_, release, why, _, _ := w.runner.Placer.Take(ctx, "x/worker-s-x", kube.PodNeed{Memory: 4 << 30}, time.Time{})
		big, whyBig = release != nil, why
		_, release, _, _, _ = w.runner.Placer.Take(ctx, "y/worker-s-y", kube.PodNeed{Memory: 1 << 30}, time.Time{})
		small = release != nil
	})
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Type() != sessionfacts.ErrRoomLost || !strings.Contains(err.Error(), "the scheduler refused pod worker-") {
		t.Fatalf("RunSession: %v, want room lost on the refusal", err)
	}
	if _, ok := w.kube.Object(pod); ok {
		t.Fatalf("the refused pod %s is left", pod)
	}
	if big || whyBig != "a session needs 4Gi of memory, and no node has it free." || !small {
		t.Fatalf("after the refusal a pod of 4Gi placed %v (%q), one of 1Gi %v; want none for 4Gi, as no node has 4Gi of memory free, and room for 1Gi", big, whyBig, small)
	}
}

// A card whose run waits on a case at a rung has no pod and holds no work
// slot: of the project's 5 slots (the default work_in_progress), the one
// it held goes to the next card. When the case ends, the card takes its
// slot again through the bound, in the line of resumed cards: refused
// while the 5 slots are held, granted once the next card is done.
func TestACardThatWaitsOnACaseHoldsNoSlot(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("16Gi"))
	w.task(kernel.Task{ID: "t1", Kind: "agent", Status: "running", Objective: "add a README line", Repository: repo, Track: "direct", IssueNumber: 1})
	for i := range 4 {
		w.task(kernel.Task{ID: fmt.Sprintf("t-run%d", i), Kind: "agent", Status: "running", Objective: "run", Repository: repo, Track: "direct", IssueNumber: int64(3 + i)})
	}
	w.task(kernel.Task{ID: "t2", Kind: "agent", Status: "queued", Objective: "add a second line", Repository: repo, Track: "direct", IssueNumber: 2})
	count := func(step string, want int) {
		t.Helper()
		if n, err := w.pg.CountAdmitted(ctx, repo); err != nil || n != want {
			t.Fatalf("%s: %d cards hold a slot (%v), want %d", step, n, err, want)
		}
	}
	count("the running cards", 5)
	c, _, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t1", Repository: repo, Kind: casekinds.CaseSessionCap, StateKey: "sessions", Status: cases.CaseOpen, Problem: "The card used its sessions"})
	if err != nil {
		t.Fatal(err)
	}
	count("a case at rung 0", 5)
	if _, _, err := w.pg.StartCardRung(ctx, "t1", 0, cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	count("the case at rung 2", 4)
	b := factoryd.BoundedWorkflows{Workflows: w.flows, Store: w.pg, Policy: func() policy.Tree { return policyVersion().Tree }, Placer: w.runner.Placer}
	if err := b.Start(ctx, "t2"); err != nil || !slices.Equal(w.flows.starts, []string{"t2"}) {
		t.Fatalf("starts %v, %v; want the next card started in the freed slot", w.flows.starts, err)
	}
	if err := w.pg.ResolveCase(ctx, c.ID, cases.CaseResolution{By: kernel.ChatUser, Rung: 2, Action: cases.ActExtend}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	count("the answered card before its turn", 5)
	if slot, err := w.runner.AdmitResume(ctx, "t1", time.Now()); err != nil || slot.Granted {
		t.Fatalf("the answered card's slot = %+v, %v; want refused while the 5 slots are held", slot, err)
	}
	if row, _, err := w.pg.Task(ctx, "t1"); err != nil || row.Status != "queued" || row.QueueFactory || row.QueueReason != "resumed: work bound 5 of 5 live, 0 ahead" {
		t.Fatalf("the answered card is %s, %q (%v); want queued behind the bound", row.Status, row.QueueReason, err)
	}
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't2'`); err != nil {
		t.Fatal(err)
	}
	if slot, err := w.runner.AdmitResume(ctx, "t1", time.Now()); err != nil || !slot.Granted {
		t.Fatalf("the answered card's slot = %+v, %v; want granted once the next card is done", slot, err)
	}
	count("the card back in its slot", 5)
}
