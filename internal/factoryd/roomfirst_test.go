package factoryd

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

type oneNode struct{}

func (oneNode) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.PodRequest, error) {
	return []kube.NodeStorage{{Name: "a", AllocatableMemory: 4 << 30}}, nil, nil
}

// Node a holds one 4Gi pod. The session of an ordinary card resumed and waits
// longer than the repair card of a red main. The ordinary one leaves the room
// to the repair card, which takes it.
func TestTheRepairCardsSessionStandsFirstAmongWaitingSessions(t *testing.T) {
	ctx := context.Background()
	p := &Placer{Kube: oneNode{}, Repos: func(context.Context) ([]CIRepo, error) { return nil, nil }}
	need := kube.PodNeed{Memory: 4 << 30}
	var q roomQueue
	q.markResumed("c")
	since := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	c := q.enter(kernel.Task{ID: "c"}, "ns-c/worker-s-c", need, since)
	fix := q.enter(kernel.Task{ID: "fix", Source: kernel.SourceMainFix}, "ns-fix/worker-s-fix", need, since.Add(time.Minute))
	if _, release, why := q.try(ctx, c, p); release != nil || why == "" {
		t.Fatalf("the ordinary card: placed %v, why %q; want it waits", release != nil, why)
	}
	if node, release, why := q.try(ctx, fix, p); release == nil || node != "a" {
		t.Fatalf("the repair card: node %q, %q; want a", node, why)
	}
}

// The repair card holds no work slot, so it comes back from its wait for room
// past the work bound.
func TestTheRepairCardResumesIntoNoSlot(t *testing.T) {
	at := time.Now()
	card := kernel.Task{Kind: "agent", Status: "queued", ResumedAt: &at}
	if !resumesIntoSlot(card) {
		t.Fatal("an ordinary card back from a wait resumes into no slot")
	}
	card.Source = kernel.SourceMainFix
	if resumesIntoSlot(card) {
		t.Fatal("the repair card resumes into a slot")
	}
}
