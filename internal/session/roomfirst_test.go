package session_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The node holds one 4Gi pod. The session of an ordinary card resumed and waits
// longer than the repair card of a red main. The ordinary one leaves the room
// to the repair card, which takes it.
func TestTheRepairCardsSessionStandsFirstAmongWaitingSessions(t *testing.T) {
	w := newWorld(t)
	w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("5Gi"))
	const other = "/api/v1/namespaces/factory-agents-t0/pods/worker-s-0"
	w.kube.Put(other, `{"spec":{"nodeName":"sf-1","containers":[{"resources":{"requests":{"memory":"5Gi"}}}]}}`)
	w.task(kernel.Task{ID: "t-c", Kind: "agent", Status: "running", Objective: "run", Repository: repo, Track: "direct", IssueNumber: 1})
	w.task(kernel.Task{ID: "t-fix", Kind: "agent", Status: "running", Objective: "repair main", Repository: repo, Source: kernel.SourceMainFix, Track: "direct", IssueNumber: 2})
	// a card that holds its slot passes, marked as resumed
	if slot, err := w.runner.AdmitResume(t.Context(), "t-c", time.Now()); err != nil || !slot.Granted {
		t.Fatalf("the ordinary card's slot = %+v, %v; want granted", slot, err)
	}
	ctx, stop := context.WithCancel(t.Context())
	wait := func(id string) chan error {
		done := make(chan error, 1)
		env := w.actEnv()
		env.SetTestTimeout(time.Minute)
		env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
		go func() {
			_, err := env.ExecuteActivity(stepnames.ActivityAwaitRoom, id, time.Time{})
			done <- err
		}()
		return done
	}
	waits := func(id string) {
		t.Helper()
		short, end := context.WithTimeout(t.Context(), 15*time.Second)
		defer end()
		if !pollFor(short.Done(), func() bool {
			c, _, err := w.pg.Task(t.Context(), id)
			return err == nil && c.Status == "queued" && strings.HasPrefix(c.QueueReason, sessionfacts.NodeWaitReason)
		}) {
			t.Fatalf("card %s never showed its wait for room", id)
		}
	}
	ordinary := wait("t-c")
	defer func() { stop(); <-ordinary }()
	waits("t-c")
	fix := wait("t-fix")
	waits("t-fix")
	w.kube.Delete(other)
	select {
	case err := <-fix:
		if err != nil {
			t.Fatalf("the repair card: %v", err)
		}
	case <-time.After(25 * time.Second):
		c, _, _ := w.pg.Task(t.Context(), "t-fix")
		stop()
		<-fix
		t.Fatalf("the repair card got no room: %q", c.QueueReason)
	}
	select {
	case err := <-ordinary:
		ordinary <- err
		t.Fatalf("the ordinary card's wait ended (%v), want it waits", err)
	default:
	}
}

// The repair card holds no work slot, so it comes back from its wait for room
// past the work bound.
func TestTheRepairCardResumesIntoNoSlot(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.kube.Put("/api/v1/nodes/sf-1", nodeOfMemory("16Gi"))
	for i := range 5 {
		w.task(kernel.Task{ID: fmt.Sprintf("t-run%d", i), Kind: "agent", Status: "running", Objective: "run", Repository: repo, Track: "direct", IssueNumber: int64(3 + i)})
	}
	for i, source := range []string{"", kernel.SourceMainFix} {
		id := []string{"t-card", "t-fix"}[i]
		w.task(kernel.Task{ID: id, Kind: "agent", Status: "running", Objective: "back", Repository: repo, Source: source, Track: "direct", IssueNumber: int64(1 + i)})
		if parked, err := w.pg.SetResumeWait(ctx, id, sessionfacts.NodeWaitReason+"a session needs 4Gi of memory", true, time.Now()); err != nil || !parked {
			t.Fatalf("park %s: %v %v", id, parked, err)
		}
	}
	if slot, err := w.runner.AdmitResume(ctx, "t-card", time.Now()); err != nil || slot.Granted {
		t.Fatalf("an ordinary card back from a wait = %+v, %v; want refused while the 5 slots are held", slot, err)
	}
	if slot, err := w.runner.AdmitResume(ctx, "t-fix", time.Now()); err != nil || !slot.Granted {
		t.Fatalf("the repair card = %+v, %v; want granted past the work bound", slot, err)
	}
}
