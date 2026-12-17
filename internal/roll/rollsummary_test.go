package roll_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// A plan card in the merge queue suspends the factory's Kustomization, so a
// change under k8s/ does not go live ahead of the plan; with no plan queued
// it resumes.
func TestAQueuedPlanCardSuspendsFluxAndTheEmptyQueueResumesIt(t *testing.T) {
	w := newRtWorld(t)
	w.kube.Put(rtKustomization, `{"spec":{"suspend":false}}`)
	ctx := context.Background()
	if err := w.store.CreateTask(ctx, kernel.Task{ID: "t-plan", IssueNumber: 41, Repository: rtCode, Kind: "agent", Track: "plan", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.CreateTask(ctx, kernel.Task{ID: "t-c", Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: "a", Repository: rtCode, Kind: "agent", Track: "direct", Status: "in-review"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SetGate(ctx, "t-c", gateresults.GateMergeQueue, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.polls(1)
	if !w.suspended() {
		t.Fatalf("Flux runs with plan #41 in the merge queue\nlog: %s", w.logged())
	}
	if !strings.Contains(w.logged(), "plan #41 has a card in the merge queue: the factory's Kustomization is suspended") {
		t.Fatalf("log: %s", w.logged())
	}
	if _, err := w.store.DB().ExecContext(ctx, `UPDATE tasks SET gate = '' WHERE id = 't-c'`); err != nil {
		t.Fatal(err)
	}
	w.polls(1)
	if w.suspended() {
		t.Fatal("Flux stays suspended with nothing queued")
	}
}
