package session_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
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
// creates no pod, and once the node has room the pod starts and the
// session ends pushed, its card running again with no wait left on it.
func TestASessionQueuedForItsRoomWaitsItsTurnAndStartsAfterTheWait(t *testing.T) {
	w := newWorld(t)
	w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("3Gi"))
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	want := sessionfacts.NodeWaitReason + "no node has 4Gi of memory free"
	var freed time.Time
	logs := pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" + resultLine(true, "pushed")
	res, err := w.runWith(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		[]string{logs}, nil, func(done <-chan struct{}) {
			if !pollFor(done, func() bool {
				row, _, err := w.pg.Task(context.Background(), "t1")
				return err == nil && row.Status == "queued" && row.QueueReason == want && row.ResumedAt != nil
			}) {
				return
			}
			time.Sleep(100 * time.Millisecond)
			if pods := w.podsOf("factory-agents-t1"); len(pods) != 0 {
				t.Fatalf("%d pods of a session that only waits for a node", len(pods))
			}
			freed = time.Now()
			w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("5Gi"))
		})
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	t.Logf("MUTANT-PROBE outcome=%q err=%v started=%v", res.Outcome, err, res.Started)
	if o, ok := w.kube.Object("/api/v1/nodes/sf-1"); ok {
		st, _ := o["status"].(map[string]any)
		t.Logf("MUTANT-PROBE node allocatable=%v", st["allocatable"])
	} else {
		t.Logf("MUTANT-PROBE node MISSING")
	}
	if res.Outcome != activityio.OutcomePushed {
		t.Fatalf("outcome = %q, want the session started after the wait and pushed", res.Outcome)
	}
	if !res.Started.After(freed) {
		t.Fatalf("the session started %v, want after the room was freed at %v", res.Started, freed)
	}
	row, _, err := w.pg.Task(context.Background(), "t1")
	if err != nil || row.Status != "running" || row.QueueReason != "" || row.ResumedAt != nil {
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
	if parked, err := w.pg.SetResumeWait(context.Background(), "t1", sessionfacts.NodeWaitReason+"no node has 4Gi of memory free", time.Now()); err != nil || !parked {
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
