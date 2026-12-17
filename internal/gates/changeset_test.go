package gates_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// TestAChangeSetNamesAHeadByItsTrees: the same trees name the same change set, a moved tree
// another, so a head the gates passed is told from one they did not. The change set reads the
// factory's fork, whose branch factory/t1 carries the head.
func TestAChangeSetNamesAHeadByItsTrees(t *testing.T) {
	r := newRig(t, nil)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.fj.URL+"/api/v1/repos/"+repoFull+"/forks", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(r.fj.BotUser, r.fj.BotPassword)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("fork = %d, want accepted", res.StatusCode)
	}
	fork := r.fj.BotUser + "/repo"
	head := r.fj.Commit(fork, "factory/"+r.task, "the card's work", map[string]string{"x.go": "package x\n"})
	first, err := run[string](t, r, stepnames.ActivityChangeSet, r.task, head)
	if err != nil || !strings.HasPrefix(first, "sha256:") {
		t.Fatalf("change set = %q, %v; want sha256 of the head's trees", first, err)
	}
	same := r.fj.Commit(fork, "factory/"+r.task, "no change of content", nil)
	again, err := run[string](t, r, stepnames.ActivityChangeSet, r.task, same)
	if err != nil || again != first {
		t.Fatalf("change set of the same trees = %q, %v; want %q", again, err, first)
	}
	moved := r.fj.Commit(fork, "factory/"+r.task, "one more file", map[string]string{"y.go": "package y\n"})
	other, err := run[string](t, r, stepnames.ActivityChangeSet, r.task, moved)
	if err != nil || other == "" || other == first {
		t.Fatalf("change set of a moved tree = %q, %v; want another than %q", other, err, first)
	}
}
