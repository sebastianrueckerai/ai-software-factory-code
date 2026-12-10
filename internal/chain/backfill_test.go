package chain_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// unmapped writes a carry row of full's pull request pr at run id with no
// forge number, as rows written before the number was kept.
func (r *pollRig) unmapped(full string, pr int64, sha string, id int64) {
	r.t.Helper()
	if err := r.store.RecordChainRun(context.Background(), full, pr, sha, id, 0, "success"); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pollRig) runReads(full string) int {
	return r.calls("GET /api/v1/repos/" + full + "/actions/runs")
}

// The backfill walks the runs API once at start and gives the rows
// written before the number was kept their forge numbers; a second start
// reads nothing more than its tick, the rows already speak them.
func TestBackfillGivesOldRowsTheirForgeNumbers(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	run := r.push(pollCode, c1, "success")
	r.unmapped(pollCode, 11, c1, run.ID)

	stop := r.run()
	await(t, "the first tick", r.hasRows(pollCode, 2))
	stop()
	r.wantRows(pollCode, row{0, c1, run.ID, run.Index, "success"}, row{11, c1, run.ID, run.Index, "success"})
	if n := r.runReads(pollCode); n != 2 {
		t.Fatalf("read the runs %d times, want 2: the backfill and the tick", n)
	}

	r.poller = r.newPoller()
	stop = r.run()
	await(t, "the second start's tick", func() bool { return r.runReads(pollCode) == 3 })
	stop()
}

// The backfill stops paging a repository once a page's oldest run falls
// below the oldest id it still lacks; the row stays without its number,
// and that is logged. A repository no project names is logged, and a
// page it cannot read too.
func TestBackfillStopsBelowTheOldestRunItLacks(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t, pollCode, pollDemo)
	r.setChain(pollCode, policyNone())
	r.setChain(pollDemo, policyNone())
	var newest int64
	for range 25 {
		newest = r.push(pollCode, r.forge.Branch(pollCode, "main"), "success").ID
	}
	r.unmapped(pollCode, 11, "c1", newest)
	r.unmapped(pollCode, 12, "c2", newest+1000)
	r.unmapped("sf/gone", 13, "c3", 7)
	r.unmapped(pollDemo, 14, "c4", 9)
	r.forge.Fail("GET /api/v1/repos/sf/demo/actions/runs", http.StatusInternalServerError, `{"message":"broken"}`)

	stop := r.run()
	await(t, "the backfill logged", func() bool { return out.count("runs below the runs list") == 2 })
	stop()

	if n := r.runReads(pollCode); n != 1 {
		t.Fatalf("read %d pages of the runs, want 1: page 1's oldest is below the oldest id lacked", n)
	}
	for _, want := range []string{"sf/gone: 1 chain runs without their forge numbers and no project", "sf/demo: backfill page 1"} {
		if out.count(want) != 1 {
			t.Fatalf("log lacks %q:\n%s", want, out.String())
		}
	}
}

// A backfill whose store read or write fails logs and lets the poller run.
func TestAFailingBackfillLetsThePollerRun(t *testing.T) {
	for _, fault := range []string{"UnmappedChainRuns", "SetChainRunIndex"} {
		out := captureLog(t)
		r := newPollRig(t)
		run := r.push(pollCode, r.merge(pollCode, "a.go"), "success")
		r.unmapped(pollCode, 11, run.CommitSHA, run.ID)
		r.faults(fault)

		stop := r.run()
		await(t, "the first tick", r.hasRows(pollCode, 2))
		stop()

		want := map[string]string{"UnmappedChainRuns": "backfill the forge's run numbers", "SetChainRunIndex": "backfill run"}[fault]
		if out.count(want) != 1 {
			t.Fatalf("%s: log lacks %q:\n%s", fault, want, out.String())
		}
	}
}

// A project list the backfill cannot read is logged.
func TestABackfillWithoutTheProjectListLogs(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t)
	r.unmapped(pollCode, 11, "c1", 5)
	r.projects.mu.Lock()
	r.projects.err = errProjects
	r.projects.mu.Unlock()

	stop := r.run()
	await(t, "the backfill logged", func() bool { return out.count("backfill the forge's run numbers") == 1 })
	stop()
}

var errProjects = errorString("projects unreadable")

type errorString string

func (e errorString) Error() string { return string(e) }

func policyNone() policy.ChainConfig { return policy.ChainConfig{Mode: "none"} }
