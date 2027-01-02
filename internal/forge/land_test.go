package forge_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	f.ProtectMain("sf/r")
	c.Seeded = map[string]string{policy.SecretMerge: "merge-tok", policy.SecretGate: "gate-tok"}
	c.Projects = func(context.Context, string) (kernel.Project, bool, error) {
		return kernel.Project{Tokens: policy.SeedTokens{Merge: policy.SecretMerge, Gate: policy.SecretGate}}, true, nil
	}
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

// restarts refuses the connection while it answers true for the request.
type restarts func(*http.Request) bool

func (away restarts) RoundTrip(req *http.Request) (*http.Response, error) {
	if away(req) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	return http.DefaultTransport.RoundTrip(req)
}

// Forgejo goes three times for 5 minutes: as the landing starts, while a check
// is pending and as the merge is sent. The first read succeeds at 300 s. The
// polls come every 15 s from there; those from 315 to 600 s find nobody, and
// the one at 615 s reads the check that passed at 400 s. The merge is sent
// then, and the next read that answers is at 615 + 300 s.
func TestLandWaitsThroughRestartsOfForgejo(t *testing.T) {
	t.Parallel()
	f, c, head, n := landRig(t, nil)
	f.AddStatus("sf/r", head, "ci/build", "pending")
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		passed, mergeAway := false, time.Time{}
		c.HTTP = &http.Client{Transport: restarts(func(req *http.Request) bool {
			at := time.Since(began)
			if at >= 400*time.Second && !passed {
				passed = true
				f.AddStatus("sf/r", head, "ci/build", "success")
			}
			if strings.HasSuffix(req.URL.Path, "/merge") && mergeAway.IsZero() {
				mergeAway = time.Now().Add(5 * time.Minute)
			}
			return at < 5*time.Minute || at > 301*time.Second && at < 605*time.Second || time.Now().Before(mergeAway)
		})}
		if why := c.LandPullRequest(t.Context(), sfr, n, landAttr, "s", nil); why != "" {
			t.Fatalf("why = %q, want a merge", why)
		}
		if took := time.Since(began); took != 915*time.Second {
			t.Errorf("landed after %s, want 915 s", took)
		}
	})
	if got := mergeCalls(f); len(got) != 1 {
		t.Fatalf("merge calls %v, want one", got)
	}
}

// A Forgejo that stays away for the 6 minutes of the first read leaves the
// merge to a human.
func TestLandGivesUpOnAForgejoThatStaysAway(t *testing.T) {
	t.Parallel()
	_, c, _, n := landRig(t, nil)
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		c.HTTP = &http.Client{Transport: restarts(func(*http.Request) bool { return true })}
		why := c.LandPullRequest(t.Context(), sfr, n, landAttr, "s", nil)
		if !strings.Contains(why, "did not read") || time.Since(began) != 6*time.Minute {
			t.Fatalf("why = %q after %s, want that it did not read after 6 min", why, time.Since(began))
		}
	})
}

// The minute of grace for a head without a status starts again once Forgejo is
// back: a check that reports and fails 30 s after a gap of 5 minutes refuses.
func TestTheGraceForAFirstStatusStartsAgainAfterARestart(t *testing.T) {
	t.Parallel()
	f, c, head, _ := landRig(t, map[string]string{".forgejo/workflows/pr.yml": "on: pull_request\n"})
	synctest.Test(t, func(t *testing.T) {
		began, told := time.Now(), false
		c.HTTP = &http.Client{Transport: restarts(func(*http.Request) bool {
			at := time.Since(began)
			if at >= 330*time.Second && !told {
				told = true
				f.AddStatus("sf/r", head, "ci/build", "failure")
			}
			return at < 5*time.Minute
		})}
		if why := c.AwaitChecks(t.Context(), sfr, head); !strings.Contains(why, "has the state failure") {
			t.Fatalf("why = %q, want the failed check", why)
		}
	})
}

// The answer of the merge is lost at 15 s while Forgejo merges on until 40 s,
// and it refuses the second merge at 16 s. The pull request reads as open at
// 16, 21 and 31 s and as merged at 46 s, so no human is asked.
func TestLandFindsAMergeWhoseAnswerWasLost(t *testing.T) {
	t.Parallel()
	f, c, head, n := landRig(t, nil)
	f.AddStatus("sf/r", head, "ci/build", "success")
	synctest.Test(t, func(t *testing.T) {
		began, merges := time.Now(), 0
		c.HTTP = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
			if !strings.HasSuffix(req.URL.Path, "/merge") {
				return http.DefaultTransport.RoundTrip(req)
			}
			if merges++; merges > 1 {
				return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: io.NopCloser(strings.NewReader(`{"message":"the merge runs"}`))}, nil
			}
			late := req.Clone(context.WithoutCancel(req.Context()))
			late.Body, _ = req.GetBody()
			go func() {
				time.Sleep(40 * time.Second)
				if res, err := http.DefaultTransport.RoundTrip(late); err != nil {
					t.Error(err)
				} else {
					res.Body.Close()
				}
			}()
			time.Sleep(15 * time.Second)
			return nil, context.DeadlineExceeded
		})}
		if why := c.LandPullRequest(t.Context(), sfr, n, landAttr, "s", nil); why != "" {
			t.Fatalf("why = %q, want the merge found", why)
		}
		if took := time.Since(began); took != 46*time.Second || merges != 2 {
			t.Errorf("landed after %s and %d merge calls, want 46 s and 2", took, merges)
		}
	})
}

// Where main asks for one approval and factory-merge alone may merge, the
// landing is approved by factory-gate at the head and merged by factory-merge.
// Without one of the two tokens it waits for a human and merges nothing.
func TestLandApprovesAsTheGateAndMergesAsTheMergeAccount(t *testing.T) {
	t.Parallel()
	f, c, head, n := landRig(t, nil)
	if why := c.LandPullRequest(t.Context(), sfr, n, landAttr, "s", nil); why != "" {
		t.Fatalf("why = %q, want a merge", why)
	}
	pull := f.Issue("sf/r", n).Pull
	if len(pull.Reviews) != 1 || pull.Reviews[0] != (forgetest.Review{User: "factory-gate", State: "APPROVED", CommitID: head, Body: "The factory's own change: s"}) || pull.MergedBy != "factory-merge" {
		t.Fatalf("reviews %+v, merged by %q; want factory-gate's at %s and factory-merge", pull.Reviews, pull.MergedBy, head)
	}
	for secret, want := range map[string]string{
		policy.SecretGate:  "the gate's approval of pull request #1 failed: the factory holds no gate token for sf/r: its project file names none, or its registration has not run. Approve and merge it by hand",
		policy.SecretMerge: "the merge failed: the factory holds no merge token for sf/r: its project file names none, or its registration has not run",
	} {
		f, c, _, n := landRig(t, nil)
		delete(c.Seeded, secret)
		if why := c.LandPullRequest(t.Context(), sfr, n, landAttr, "s", nil); why != want || len(mergeCalls(f)) != 0 {
			t.Errorf("without %s: why = %q, merges %v; want %q and none", secret, why, mergeCalls(f), want)
		}
	}
}

// An approval of a head that moved is a refusal in the words of HeadMoved.
func TestAnApprovalOfAHeadThatMovedIsRefused(t *testing.T) {
	t.Parallel()
	f, c, head, n := landRig(t, nil)
	moved := f.Commit("sf/r", "factory/t1", "moves", map[string]string{"b.txt": "b2\n"})
	if err := c.ApproveOwn(t.Context(), sfr, n, head, "checked"); !errors.Is(err, kube.ErrRefused) || err.Error() != movedFrom(head, moved) {
		t.Fatalf("err = %v, want %q", err, movedFrom(head, moved))
	}
}

func movedFrom(head, moved string) string {
	return "the head of pull request #1 is " + textutil.ShortSHA(moved) + ", and the pass pushed " + textutil.ShortSHA(head) + ": a push since then is not checked"
}

// A push that lands while the checks are read ends the landing: no human is
// asked to approve a head that no check saw, and the gate's approval of the
// checked head lets nobody merge the new one.
func TestLandStopsAtAPushDuringItsChecks(t *testing.T) {
	t.Parallel()
	f, c, head, n := landRig(t, nil)
	f.AddStatus("sf/r", head, "ci/build", "success")
	moved := ""
	c.HTTP = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		if moved == "" && strings.HasSuffix(req.URL.Path, "/status") {
			moved = f.Commit("sf/r", "factory/t1", "moves", map[string]string{"b.txt": "b2\n"})
		}
		return http.DefaultTransport.RoundTrip(req)
	})}
	if why := c.LandPullRequest(t.Context(), sfr, n, landAttr, "s", nil); why != movedFrom(head, moved) || len(mergeCalls(f)) != 0 {
		t.Fatalf("why = %q, merges %v; want %q and none", why, mergeCalls(f), movedFrom(head, moved))
	}
	if err := c.MergeOwn(t.Context(), sfr, n, moved, landAttr, "s"); !errors.Is(err, kube.ErrRefused) || !strings.Contains(err.Error(), "enough approvals") {
		t.Fatalf("a merge of the new head: %v, want it refused for its approval", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
