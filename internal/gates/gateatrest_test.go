package gates_test

import (
	"context"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
)

// g3Counting counts the reads of every key over a real object store.
type g3Counting struct {
	objects.ObjectStore
	mu    sync.Mutex
	reads map[string]int
}

func g3NewCounting(t testing.TB, under objects.ObjectStore) *g3Counting {
	t.Helper()
	return &g3Counting{ObjectStore: under, reads: map[string]int{}}
}

func (c *g3Counting) Get(ctx context.Context, key string) ([]byte, error) {
	c.mu.Lock()
	c.reads[key]++
	c.mu.Unlock()
	return c.ObjectStore.Get(ctx, key)
}

func (c *g3Counting) count(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads[key]
}

// g3CountingRunner rebuilds the rig's runner over the counting store, so the tests can count
// the timeline the gates part reads.
func g3CountingRunner(r *rig) (*factoryd.Runner, *g3Counting) {
	r.t.Helper()
	c := g3NewCounting(r.t, r.objects)
	runner, err := factoryd.NewRunner(r.cfg, r.pg, nil, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, c, r.gateway.supervisor())
	if err != nil {
		r.t.Fatal(err)
	}
	return runner, c
}

func TestTheCriteriaPassReadsNoTimelineWhileThePlanLiesAtRest(t *testing.T) {
	r := newRig(t, nil)
	g3SeedNoCriteria(r, "done", "closed")
	g3Merge(r, "card-1")
	pass, _ := g3CountingRunner(r)
	pass.CriteriaPass(t.Context())
	if n := g3Count(r, g3Plan, kernel.EventPlanClosed); n != 1 {
		t.Fatalf("plan_closed %d times, want 1", n)
	}
	key := "sessions/" + g3Plan + "/timeline.jsonl"
	atRest, counts := g3CountingRunner(r)
	if got := counts.count(key); got != 0 {
		t.Fatalf("the rebuild read the timeline %d times before the pass", got)
	}
	atRest.CriteriaPass(t.Context())
	if got := counts.count(key); got != 0 {
		t.Fatalf("a pass over a plan at rest read its timeline %d times, want 0", got)
	}
}
