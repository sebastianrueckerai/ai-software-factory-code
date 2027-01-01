package upkeep_test

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// factoryd's boot: BootSweep's namespaces are still Terminating when the
// forced sweep runs, and the tokens of those runs go.
func TestTheBootSweepRevokesTheTokenOfATerminatingRun(t *testing.T) {
	r := newUpstreamRig(t)
	suffix := fmt.Sprintf("%d-aaaa", time.Now().Unix())
	upstreamNamespace(r, "factory-agents-upstream-"+suffix, true)
	upstreamMint(t, r, r.forge.BotUser, "upstream-agentdoc-"+suffix)
	r.pod.Sweep(context.Background(), true)
	if got := r.tokenNames(r.forge.BotUser); len(got) != 0 {
		t.Errorf("live tokens %v, want the Terminating run's token revoked", got)
	}
}
