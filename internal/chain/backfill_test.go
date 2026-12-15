package chain_test

import (
	"context"
	"testing"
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
