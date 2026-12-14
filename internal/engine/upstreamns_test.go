package engine_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// An upstream copy's namespace is no card's: the lease pass leaves its egress policy, which
// admits the hosts its scripts dial, as its pod set it.
func TestAdmitLeasesLeavesAnUpstreamCopyNamespaceAlone(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, func(_ *policy.Tree, cfg *factoryd.RunnerConfig) {
		cfg.Leases = &leaseBook{addr: map[string][]string{}}
	})
	for ns, task := range map[string]string{"factory-agents-upstream-1700000000-abcd": "upstream-1700000000-abcd", "factory-agents-t1": "t1"} {
		if err := w.kube.CreateNamespace(ctx, ns, map[string]string{"factory.ai/task": task}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.r.AdmitLeases(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.kube.CiliumNetworkPolicySpec(ctx, "factory-agents-t1", "worker-egress"); err != nil {
		t.Fatalf("the task's egress policy: %v", err)
	}
	if spec, err := w.kube.CiliumNetworkPolicySpec(ctx, "factory-agents-upstream-1700000000-abcd", "worker-egress"); err == nil {
		t.Fatalf("the copy's namespace was given an egress policy: %v", spec)
	}
}
