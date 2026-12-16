package upkeep_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

// factoryd's boot: BootSweep's namespaces are still Terminating when the
// forced sweep runs, and the tokens of those runs go.
func TestTheBootSweepRevokesTheTokenOfATerminatingRun(t *testing.T) {
	r := newUpstreamRig(t)
	upstreamEnsureUsers(t, r)
	suffix := fmt.Sprintf("%d-aaaa", time.Now().Unix())
	upstreamNamespace(r, "factory-agents-upstream-"+suffix, true)
	upstreamMint(t, r, upkeep.UpstreamUser, "upstream-copy-"+suffix)
	r.pod.Sweep(context.Background(), true)
	if got := r.tokenNames(upkeep.UpstreamUser); len(got) != 0 {
		t.Errorf("live tokens %v, want the Terminating run's token revoked", got)
	}
}
