package upkeep_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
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

func TestTheSweepListsTokensWhenDueOrForced(t *testing.T) {
	r := newUpstreamRig(t)
	upstreamEnsureUsers(t, r)
	r.pod.Sweep(context.Background(), true)
	upstreamMint(t, r, factoryd.UpstreamUser, "upstream-copy-1-aaaa")
	r.pod.Sweep(context.Background(), false)
	if len(r.tokenNames(factoryd.UpstreamUser)) != 1 {
		t.Fatal("a pass inside the interval listed the tokens")
	}
	r.pod.Sweep(context.Background(), true)
	if got := r.tokenNames(factoryd.UpstreamUser); len(got) != 0 {
		t.Errorf("a forced sweep left the orphan: %v", got)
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

// Before the first run the copy's user does not exist: the sweep logs
// nothing for that normal state and revokes nothing.
func TestTheSweepTreatsAMissingUserAsNoTokens(t *testing.T) {
	r := newUpstreamRig(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r.pod.Sweep(context.Background(), true)
	if got := logs.String(); strings.Contains(got, "list the runs' tokens") || strings.Contains(got, "not found") {
		t.Errorf("a sweep without the copy's user logged %q", got)
	}
	for _, c := range r.forge.Calls("DELETE") {
		t.Errorf("a revoke %s with nothing to revoke", c)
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

// The scan and update pods' tokens ride the same sweep: every login the
// pods run as, by each pod's prefix.
func TestTheSweepRevokesTheLeftoverTokensOfEveryPodsLogin(t *testing.T) {
	r := newUpstreamRig(t)
	upstreamEnsureUsers(t, r)
	bot := r.forge.BotUser
	live := upstreamRunName("", 0, "live")
	upstreamNamespace(r, "factory-agents-upstream-"+live, false)
	for user, prefixes := range map[string][]string{
		factoryd.UpstreamUser: {"upstream-copy-", "database-copy-"},
		bot:                   {"upstream-agentdoc-", "upstream-update-", "vulnerability-scan-"},
	} {
		for _, p := range prefixes {
			upstreamMint(t, r, user, p+"1-gone")
			upstreamMint(t, r, user, p+live)
		}
	}
	r.pod.Sweep(context.Background(), true)
	for user, prefixes := range map[string][]string{
		factoryd.UpstreamUser: {"upstream-copy-", "database-copy-"},
		bot:                   {"upstream-agentdoc-", "upstream-update-", "vulnerability-scan-"},
	} {
		want := make([]string, 0, len(prefixes))
		for _, p := range prefixes {
			want = append(want, p+live)
		}
		slices.Sort(want)
		got := r.tokenNames(user)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s holds %v, want the live run's tokens %v", user, got, want)
		}
	}
}
