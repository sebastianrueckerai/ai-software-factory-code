package forge_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The waits of LandPullRequest are unexported (a poll of 15 s, a 20 minute
// bound on pending checks, a minute of grace for a head without status, a
// 10 s wait for mergeable), so these tests reach them through a context
// deadline, a status or a main that changes during the wait. Unreachable:
// the expiry of the grace, which answers "" after a minute, and the expiry
// of the pending bound, which answers after 20 minutes.

var landAttr = forge.Attribution{Role: "schema-copy", Task: "t1"}

// landRig is a repository with one pull request of factory/t1 into main.
func landRig(t *testing.T, files map[string]string) (f *forgetest.Forgejo, c *forge.Forgejo, head string, n int64) {
	t.Helper()
	f, c = newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a.txt": "a\n", "clash.txt": "base\n"})
	f.Grant("sf/r", projectsUser, "read")
	if files != nil {
		f.Commit("sf/r", "main", "workflows", files)
	}
	head, n = branchPull(f, "sf/r", "factory/t1", map[string]string{"b.txt": "b\n"})
	return
}

func mergeCalls(f *forgetest.Forgejo) []string {
	var out []string
	for _, l := range f.Calls(http.MethodPost) {
		if strings.Contains(l, "/merge") {
			out = append(out, l)
		}
	}
	return out
}

// The vet's reason is the answer, and nothing merges.
func TestLandStopsAtTheVetsReason(t *testing.T) {
	t.Parallel()
	f, c, _, n := landRig(t, nil)
	why := c.LandPullRequest(context.Background(), sfr, n, landAttr, "s", func(forge.PullRequestRef) string { return "the diff touches policy" })
	if why != "the diff touches policy" {
		t.Fatalf("why = %q", why)
	}
	if got := mergeCalls(f); len(got) != 0 {
		t.Fatalf("merged anyway: %v", got)
	}
}

// A failed check refuses the merge naming the check, its head and state;
// a check that passed does not.
func TestLandRefusesAFailedCheckAndMergesAPassedOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state string
		why   string
	}{
		{"failure", "the check “ci/build” of its head %s has the state failure"},
		{"error", "the check “ci/build” of its head %s has the state error"},
		{"success", ""},
	} {
		t.Run(tc.state, func(t *testing.T) {
			t.Parallel()
			f, c, head, n := landRig(t, nil)
			f.AddStatus("sf/r", head, "ci/build", tc.state)
			why := c.LandPullRequest(context.Background(), sfr, n, landAttr, "s", nil)
			want := tc.why
			if want != "" {
				want = strings.Replace(want, "%s", textutil.ShortSHA(head), 1)
			}
			if why != want {
				t.Fatalf("why = %q, want %q", why, want)
			}
			if merged := len(mergeCalls(f)) == 1; merged != (tc.state == "success") {
				t.Fatalf("merge calls %v", mergeCalls(f))
			}
		})
	}
}

// A pending check is waited for, never merged past: the wait ends with the
// context when the check never leaves pending.
func TestLandWaitsForPendingChecks(t *testing.T) {
	t.Parallel()
	f, c, head, n := landRig(t, nil)
	f.AddStatus("sf/r", head, "ci/build", "pending")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	why := c.LandPullRequest(ctx, sfr, n, landAttr, "s", nil)
	if !strings.HasPrefix(why, "the checks of its head "+textutil.ShortSHA(head)+" did not read: ") || !strings.Contains(why, "deadline") {
		t.Fatalf("why = %q", why)
	}
	if got := mergeCalls(f); len(got) != 0 {
		t.Fatal("merged a pending head")
	}
}
