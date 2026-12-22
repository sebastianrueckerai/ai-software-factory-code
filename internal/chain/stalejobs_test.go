package chain_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// prJob adds a pull_request run of pull request number at commit sha with
// one waiting job id, and answers the run.
func (r *ciRig) prJob(id, number int64, sha string) *forgetest.Run {
	return r.fj.AddRun(ciCode, forgetest.Run{Event: "pull_request", Status: "waiting", CommitSHA: sha, EventPayload: fmt.Sprintf(`{"number":%d}`, number)},
		forgetest.Job{ID: id, Name: "check", Status: "waiting", RunsOn: []string{"pr-untrusted"}, Handle: fmt.Sprintf("h-%d", id)})
}

// A waiting job of a closed pull request, or of a head its pull request
// moved on from, gets no runner, and its run is cancelled once, which takes
// it out of Forgejo's queue. The job of an open pull request at its head
// gets its runner.
func TestAJobOfAClosedOrMovedPullRequestIsCancelledAndGetsNoRunner(t *testing.T) {
	r := newCIRig(t)
	pull := func(branch string) (int64, string) {
		head := r.fj.Commit(ciCode, branch, branch, map[string]string{branch + ".txt": "x\n"})
		return r.fj.AddPull(ciCode, "", branch, "main", "ci-code", branch).Number, head
	}
	closedN, closedHead := pull("closed")
	r.fj.Close(ciCode, closedN, "ci-code")
	closed := r.prJob(41, closedN, closedHead)
	movedN, oldHead := pull("moved")
	r.fj.Commit(ciCode, "moved", "pushed", map[string]string{"moved.txt": "y\n"})
	moved := r.prJob(42, movedN, oldHead)
	openN, openHead := pull("open")
	r.prJob(43, openN, openHead)
	r.run(func() {
		r.poll()
		if got := r.namespaces(); !slices.Equal(got, []string{ns(43)}) {
			t.Fatalf("namespaces %v, want the open pull request's job 43 alone", got)
		}
		r.fj.Edit(func() {
			if closed.Cancels != 1 || moved.Cancels != 1 || closed.Jobs[0].Status != "cancelled" || moved.Jobs[0].Status != "cancelled" {
				t.Fatalf("cancels: closed %d (%s), moved %d (%s); want one each and the jobs cancelled",
					closed.Cancels, closed.Jobs[0].Status, moved.Cancels, moved.Jobs[0].Status)
			}
		})
	})
}
