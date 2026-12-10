package chain_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A chain block the poller cannot use — a mode it does not know, a
// negative stall — is refused loudly, once, and the repository stays
// unrecorded while a usable block beside it records.
func TestAChainBlockThePollerCannotUseIsRefusedOnce(t *testing.T) {
	out := captureLog(t)
	third := "sf/third"
	r := newPollRig(t, pollCode, pollDemo, third)
	r.setChain(pollDemo, policy.ChainConfig{Mode: "sometimes"})
	r.setChain(third, policy.ChainConfig{Stall: -time.Minute})
	run := r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")
	r.push(pollDemo, r.forge.Branch(pollDemo, "main"), "success")
	r.push(third, r.forge.Branch(third, "main"), "success")

	r.tick()
	r.tick()

	r.wantRows(pollCode, row{0, run.CommitSHA, run.ID, run.Index, "success"})
	r.wantRows(pollDemo)
	r.wantRows(third)
	if n := out.count(`chain mode "sometimes" is neither run nor none`); n != 1 {
		t.Fatalf("logged the bad mode %d times, want 1", n)
	}
	if n := out.count("chain stall -1m0s is negative"); n != 1 {
		t.Fatalf("logged the negative stall %d times, want 1", n)
	}
}

// Mode none turns a repository's recording off: nothing is read of it.
func TestModeNoneRecordsNothing(t *testing.T) {
	r := newPollRig(t)
	r.setChain(pollCode, policy.ChainConfig{Mode: "none"})
	r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")

	r.tick()

	r.wantRows(pollCode)
	if n := r.calls("GET /api/v1/repos/sf/code/actions/runs"); n != 0 {
		t.Fatalf("read the runs %d times, want none", n)
	}
}

// A repository whose workflow list is empty degrades to none for itself,
// noted once however often it polls, and is read again on every tick.
// The first workflow it gains serves it on the next tick, and once served
// a failing list read leaves it served.
func TestARepositoryThatGainsAWorkflowIsServed(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t)
	r.addRepository(pollDemo, map[string]string{"README.md": "demo"})
	run := r.push(pollDemo, r.forge.Branch(pollDemo, "main"), "success")

	r.tick()
	r.tick()
	r.wantRows(pollDemo)
	if n := out.count(pollDemo + " has no workflow"); n != 1 {
		t.Fatalf("noted the missing workflow %d times, want 1", n)
	}

	sha := r.forge.Commit(pollDemo, "main", "ci", map[string]string{".gitea/workflows/ci.yaml": "on: push\n"})
	run2 := r.push(pollDemo, sha, "success")
	r.tick()
	r.wantRows(pollDemo, row{0, sha, run2.ID, run2.Index, "success"})

	r.forge.Fail("GET /api/v1/repos/sf/demo/contents/{path...}", http.StatusInternalServerError, `{"message":"broken"}`)
	sha3 := r.merge(pollDemo, "c.go")
	run3 := r.push(pollDemo, sha3, "success")
	r.tick()
	r.wantRows(pollDemo, row{0, sha3, run3.ID, run3.Index, "success"})
	_ = run
}

// A repository the projects token cannot see answers its workflow list
// with a 404 like one without workflows. It is a configuration fault:
// logged every poll, alerted once, never cached; access restored, the
// chain records.
func TestAnInvisibleRepositoryAlertsEveryPollUntilItIsSeen(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t)
	r.forge.AddRepo(pollDemo, map[string]string{".forgejo/workflows/ci.yml": "on: push\n"})
	r.forge.Grant(pollDemo, r.forge.BotUser, "write")
	r.addProject(pollDemo)
	run := r.push(pollDemo, r.forge.Branch(pollDemo, "main"), "success")

	r.tick()
	r.tick()

	r.wantRows(pollDemo)
	if n := out.count(pollDemo + " is invisible to the projects token"); n != 2 {
		t.Fatalf("logged the invisible repository %d times over two polls, want 2", n)
	}
	if got := r.openAlerts(factoryd.AlertChainStalled); !slices.Equal(got, []string{pollDemo + " " + pollDemo}) {
		t.Fatalf("open chain_stalled %v, want one for %s", got, pollDemo)
	}

	r.forge.Grant(pollDemo, "factory-projects", "read")
	r.tick()
	r.wantRows(pollDemo, row{0, run.CommitSHA, run.ID, run.Index, "success"})
}

// A failing workflow list read, or a failing read of the repository
// itself after an empty list, fails the repository's poll.
func TestAFailingWatchReadFailsThePoll(t *testing.T) {
	for _, pattern := range []string{"GET /api/v1/repos/sf/demo/contents/{path...}", "GET /api/v1/repos/sf/demo"} {
		out := captureLog(t)
		r := newPollRig(t)
		r.addRepository(pollDemo, map[string]string{"README.md": "demo"})
		r.forge.Fail(pattern, http.StatusInternalServerError, `{"message":"broken"}`)

		r.tick()

		if n := out.count("chain poller: " + pollDemo + ": "); n != 1 {
			t.Fatalf("%s: logged the failed poll %d times, want 1", pattern, n)
		}
	}
}
