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

const (
	ciOnPulls = "on:\n  pull_request:\njobs:\n  b:\n    runs-on: x\n"
	ciOnPush  = "on:\n  push:\njobs:\n  b:\n    runs-on: x\n"
)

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

// A pull request whose head has no check merges as the bot with the
// attribution, and the vet sees the pull request it reads.
func TestLandMergesAPullRequestWithoutChecks(t *testing.T) {
	t.Parallel()
	f, c, head, n := landRig(t, nil)
	var seen forge.PullRequestRef
	why := c.LandPullRequest(context.Background(), sfr, n, landAttr, "land t1", func(pr forge.PullRequestRef) string { seen = pr; return "" })
	if why != "" {
		t.Fatal(why)
	}
	if seen.Number != n || seen.HeadSHA != head || !seen.Mergeable {
		t.Fatalf("vet saw %+v", seen)
	}
	if got, _ := f.File("sf/r", "main", "b.txt"); got != "b\n" {
		t.Fatalf("main b.txt = %q", got)
	}
	msg := f.Message("sf/r", f.Branch("sf/r", "main"))
	if !strings.Contains(msg, "land t1") || !strings.Contains(msg, "Factory-Role: schema-copy") || !strings.Contains(msg, "Factory-Task: t1") {
		t.Fatalf("merge message %q", msg)
	}
	if s, _ := c.PullRequestState(context.Background(), "sf", "r", n); !s.Merged || s.MergedBy != f.BotUser {
		t.Fatalf("state %+v", s)
	}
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

// A pending check is waited for through the poll: the pull request merges
// once the check turns green, and the wait ends with the context when it
// never does.
func TestLandWaitsForPendingChecks(t *testing.T) {
	t.Parallel()
	t.Run("turns green", func(t *testing.T) {
		t.Parallel()
		f, c, head, n := landRig(t, nil)
		f.AddStatus("sf/r", head, "ci/build", "pending")
		go func() {
			time.Sleep(time.Second)
			f.AddStatus("sf/r", head, "ci/build", "success")
		}()
		start := time.Now()
		if why := c.LandPullRequest(context.Background(), sfr, n, landAttr, "s", nil); why != "" {
			t.Fatal(why)
		}
		if time.Since(start) < time.Second || len(mergeCalls(f)) != 1 {
			t.Fatalf("landed after %s with merges %v", time.Since(start), mergeCalls(f))
		}
	})
	t.Run("never ends", func(t *testing.T) {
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
	})
}

// A head without a status waits for one only where a workflow runs on pull
// requests; a repository whose workflows run on push alone, or has none,
// merges at once; a workflow list that does not read keeps the wait.
func TestLandWaitsForAStatusOnlyWhereAWorkflowRunsOnPullRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
		waits bool
	}{
		{"no workflow", nil, false},
		{"push only", map[string]string{".forgejo/workflows/ci.yml": ciOnPush}, false},
		{"a non-workflow file", map[string]string{".forgejo/workflows/README.md": "on pull_request\n"}, false},
		{"gitea directory on pull request", map[string]string{".gitea/workflows/ci.yaml": ciOnPulls}, true},
		{"forgejo directory on pull request", map[string]string{".forgejo/workflows/ci.yml": ciOnPulls}, true},
		{"second workflow on pull request", map[string]string{".forgejo/workflows/a.yml": ciOnPush, ".forgejo/workflows/b.yml": ciOnPulls}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, c, _, n := landRig(t, tc.files)
			// The deadline ends a wait; a merge at once runs a real git
			// merge in the fake, which a loaded CI runner may hold past it.
			deadline := time.Minute
			if tc.waits {
				deadline = 700 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			defer cancel()
			why := c.LandPullRequest(ctx, sfr, n, landAttr, "s", nil)
			if tc.waits {
				if !strings.Contains(why, "did not read") || !strings.Contains(why, "deadline") || len(mergeCalls(f)) != 0 {
					t.Fatalf("why = %q, merges %v; want the wait ended by the deadline", why, mergeCalls(f))
				}
				return
			}
			if why != "" || len(mergeCalls(f)) != 1 {
				t.Fatalf("why = %q, merges %v; want a merge at once", why, mergeCalls(f))
			}
		})
	}
	t.Run("workflow list unreadable", func(t *testing.T) {
		t.Parallel()
		f, c, _, n := landRig(t, nil)
		f.Fail("GET /api/v1/repos/sf/r/contents/.forgejo/workflows", http.StatusInternalServerError, `{"message":"down"}`)
		ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
		defer cancel()
		if why := c.LandPullRequest(ctx, sfr, n, landAttr, "s", nil); !strings.Contains(why, "deadline") || len(mergeCalls(f)) != 0 {
			t.Fatalf("why = %q, merges %v", why, mergeCalls(f))
		}
	})
	t.Run("status arrives in the grace", func(t *testing.T) {
		t.Parallel()
		f, c, head, n := landRig(t, map[string]string{".forgejo/workflows/ci.yml": ciOnPulls})
		go func() {
			time.Sleep(time.Second)
			f.AddStatus("sf/r", head, "ci/build", "success")
		}()
		if why := c.LandPullRequest(context.Background(), sfr, n, landAttr, "s", nil); why != "" {
			t.Fatal(why)
		}
		if len(mergeCalls(f)) != 1 {
			t.Fatalf("merges %v", mergeCalls(f))
		}
	})
}

// A pull request main has moved under is waited for: it merges when main
// lets go within the wait, and says it is not mergeable when it does not.
func TestLandWaitsForMergeable(t *testing.T) {
	t.Parallel()
	clash := func(t *testing.T) (*forgetest.Forgejo, *forge.Forgejo, int64) {
		f, c := newForge(t)
		newRepo(t, f, "sf/r", map[string]string{"clash.txt": "base\n"})
		_, n := branchPull(f, "sf/r", "factory/t1", map[string]string{"clash.txt": "branch\n"})
		f.Commit("sf/r", "main", "main's line", map[string]string{"clash.txt": "main\n"})
		return f, c, n
	}
	t.Run("main lets go", func(t *testing.T) {
		t.Parallel()
		f, c, n := clash(t)
		go func() {
			time.Sleep(time.Second)
			f.Commit("sf/r", "main", "main takes the branch's line", map[string]string{"clash.txt": "branch\n"})
		}()
		if why := c.LandPullRequest(context.Background(), sfr, n, landAttr, "s", nil); why != "" {
			t.Fatal(why)
		}
		if len(mergeCalls(f)) != 1 {
			t.Fatalf("merges %v", mergeCalls(f))
		}
	})
	t.Run("the deadline ends the wait", func(t *testing.T) {
		t.Parallel()
		f, c, n := clash(t)
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		why := c.LandPullRequest(ctx, sfr, n, landAttr, "s", func(forge.PullRequestRef) string { t.Error("vet of a pull request that does not merge"); return "" })
		if !strings.HasPrefix(why, "pull request #1 did not read: ") || !strings.Contains(why, "deadline") {
			t.Fatalf("why = %q", why)
		}
		if len(mergeCalls(f)) != 0 {
			t.Fatal("merged a conflict")
		}
	})
	t.Run("it never merges", func(t *testing.T) {
		t.Parallel()
		f, c, n := clash(t)
		why := c.LandPullRequest(context.Background(), sfr, n, landAttr, "s", nil)
		if why != "Forgejo still reported pull request #1 as not mergeable after 10s" {
			t.Fatalf("why = %q", why)
		}
		if len(mergeCalls(f)) != 0 {
			t.Fatal("merged a conflict")
		}
	})
}
