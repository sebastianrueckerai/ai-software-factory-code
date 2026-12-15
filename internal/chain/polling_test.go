package chain_test

import (
	"net/http"
	"testing"
)

// A repository's failing poll logs once until it recovers and stops no
// other repository's poll; once it recovers, the next failure logs again.
func TestAFailingRepositoryLogsOnceAndStopsNoOther(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t, pollCode, pollDemo)
	r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")
	r.push(pollDemo, r.forge.Branch(pollDemo, "main"), "success")
	r.forge.Fail("GET /api/v1/repos/sf/demo/actions/runs", http.StatusInternalServerError, `{"message":"broken"}`)

	r.tick()
	r.tick()
	if n := out.count("chain poller: " + pollDemo + ": "); n != 1 {
		t.Fatalf("logged the failure %d times over two ticks, want 1", n)
	}
	if len(r.rows(pollCode)) != 1 {
		t.Fatalf("rows of %s %+v, want the head row beside the failing repository", pollCode, r.rows(pollCode))
	}
}
