package upkeep_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func upstreamRunName(prefix string, age time.Duration, tag string) string {
	return fmt.Sprintf("%s%d-%s", prefix, time.Now().Add(-age).Unix(), tag)
}

func TestTheSweepDeletesOnlyNamespacesOlderThanTheLongestRun(t *testing.T) {
	r := newUpstreamRig(t)
	// the longest run is 25 minutes with 2 of start grace; the sweep waits 5 more: 32
	old := upstreamRunName("factory-agents-upstream-", 40*time.Minute, "aaaa")
	justUnder := upstreamRunName("factory-agents-upstream-", 30*time.Minute, "bbbb")
	young := upstreamRunName("factory-agents-upstream-", 0, "cccc")
	for _, ns := range []string{old, justUnder, young} {
		upstreamNamespace(r, ns, false)
	}
	r.pod.Sweep(context.Background(), false)
	for ns, want := range map[string]bool{old: false, justUnder: true, young: true} {
		if got := r.live(ns); got != want {
			t.Errorf("namespace %s live = %v, want %v", ns, got, want)
		}
	}
}

// A login whose token list fails leaves the other login's sweep whole: its
// leftover token is revoked.
func TestTheSweepRevokesEachLoginsLeftoversOnItsOwn(t *testing.T) {
	for _, failing := range []string{factoryd.UpstreamUser, "factory-agent"} {
		t.Run(failing, func(t *testing.T) {
			r := newUpstreamRig(t)
			upstreamEnsureUsers(t, r)
			r.pod.Forgejo.BotUser = "factory-agent"
			copyTok, docTok := "upstream-copy-1-aaaa", "upstream-agentdoc-1-bbbb"
			upstreamMint(t, r, factoryd.UpstreamUser, copyTok)
			upstreamMint(t, r, "factory-agent", docTok)
			r.forge.Fail("GET /api/v1/users/"+failing+"/tokens", 500, `{"message":"down"}`)
			r.pod.Sweep(context.Background(), true)
			left := map[string][]string{
				factoryd.UpstreamUser: {copyTok},
				"factory-agent":       {docTok},
			}
			for user, want := range left {
				got := r.tokenNames(user)
				if user != failing {
					want = nil
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s holds %v, want %v", user, got, want)
				}
			}
		})
	}
}

// factoryd's boot: BootSweep's namespaces are still Terminating when the
// forced sweep runs, and the tokens of those runs go.
func TestTheBootSweepRevokesTheTokenOfATerminatingRun(t *testing.T) {
	r := newUpstreamRig(t)
	upstreamEnsureUsers(t, r)
	suffix := fmt.Sprintf("%d-aaaa", time.Now().Unix())
	upstreamNamespace(r, "factory-agents-upstream-"+suffix, true)
	upstreamMint(t, r, factoryd.UpstreamUser, "upstream-copy-"+suffix)
	r.pod.Sweep(context.Background(), true)
	if got := r.tokenNames(factoryd.UpstreamUser); len(got) != 0 {
		t.Errorf("live tokens %v, want the Terminating run's token revoked", got)
	}
}
