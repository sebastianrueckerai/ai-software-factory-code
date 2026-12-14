package engine_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// leaseBook answers the runner's lease reads with the addresses its map
// holds per task.
type leaseBook struct {
	addr map[string][]string
}

func (l *leaseBook) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

func (l *leaseBook) LiveAddresses(context.Context) (map[string][]string, error) {
	return l.addr, nil
}

// AdmitLeases keeps every agent namespace's egress in step with its task's
// live leases: a lease's address joins the policy's egress on port 22 and
// an ended one leaves it on the next pass.
func TestAdmitLeasesKeepsTheEgressInStepWithTheRegistry(t *testing.T) {
	ctx := context.Background()
	leases := &leaseBook{addr: map[string][]string{"t1": {"203.0.113.7"}}}
	w := newWorld(t, 1, func(_ *policy.Tree, cfg *factoryd.RunnerConfig) {
		cfg.Leases = leases
	})
	if err := w.kube.CreateNamespace(ctx, "factory-agents-t1", map[string]string{"factory.ai/task": "t1"}); err != nil {
		t.Fatal(err)
	}
	if err := w.r.AdmitLeases(ctx); err != nil {
		t.Fatal(err)
	}
	spec, err := w.kube.CiliumNetworkPolicySpec(ctx, "factory-agents-t1", "worker-egress")
	if err != nil {
		t.Fatalf("the egress policy: %v", err)
	}
	if got := string(mustJSON(t, spec)); !contains(got, "203.0.113.7/32", `"port":"22"`) {
		t.Fatalf("the egress policy admits none of the lease: %s", got)
	}
	// the lease ended: the next pass repairs the policy
	leases.addr = map[string][]string{}
	if err := w.r.AdmitLeases(ctx); err != nil {
		t.Fatal(err)
	}
	spec, err = w.kube.CiliumNetworkPolicySpec(ctx, "factory-agents-t1", "worker-egress")
	if err != nil {
		t.Fatalf("the egress policy after the lease ended: %v", err)
	}
	if got := string(mustJSON(t, spec)); contains(got, "203.0.113.7") {
		t.Fatalf("the ended lease's address stayed admitted: %s", got)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func contains(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
