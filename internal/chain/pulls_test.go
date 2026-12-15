package chain_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A runner pod that failed its pull for longer than three minutes since
// the spawner first saw it gives its room back: the namespace goes and the
// job spawns again at once with a new copy of the pull secret. The wait
// counts from the poll that first saw the failure, and a pod that stops
// failing, or whose container is being created, starts it anew.
func TestARunnerThatCannotPullItsImageGivesItsRoomBack(t *testing.T) {
	r := newCIRig(t)
	r.job(61, "check", "pr-untrusted")
	r.run(func() {
		pulling := `{"phase":"Pending","containerStatuses":[{"name":"runner","state":{"waiting":{"reason":"ErrImagePull","message":"denied"}}}]}`
		r.setPod(61, pulling)
		r.wait(2 * time.Minute) // seen at 1:00
		r.setPod(61, `{"phase":"Pending","containerStatuses":[{"name":"runner","state":{"waiting":{"reason":"ContainerCreating"}}}]}`)
		r.poll() // 3:00, the count is gone
		r.setPod(61, pulling)
		r.wait(4 * time.Minute) // seen at 4:00, 3 minutes at 7:00
		if len(r.registered()) != 1 {
			t.Fatalf("registered %v: torn down before the wait from the last sighting", r.registered())
		}
		r.poll() // 8:00
		line := "ci spawner: " + ns(61) + ": the runner pod of job 61 cannot pull its image (ErrImagePull: denied): torn down, and the job spawns again with a new copy of the pull secret (try 1 of 3)"
		if len(r.registered()) != 2 || r.logs.count(line) != 1 || r.secretData(ns(61), "forgejo-registry") == nil {
			t.Fatalf("registered %v; log:\n%s", r.registered(), r.logs)
		}
	})
}

func fmtHolds(h []factoryd.RunnerHold) string {
	var b strings.Builder
	for _, x := range h {
		b.WriteString(x.Key + "|" + x.Words + "|" + x.At.UTC().String() + "|" + strings.Join(x.Lines, ";") + "\n")
	}
	return b.String()
}
