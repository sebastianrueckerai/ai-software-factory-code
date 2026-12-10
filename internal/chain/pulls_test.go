package chain_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const pullDenied = `Back-off pulling image "git.example/sf/ci-runner:1": unauthorized: authentication required`

// failPull has job id's runner pod fail its pull from the next poll on,
// and moves the clock to the poll that tears it down: the fifth, 4 minutes
// after the first that saw it.
func (r *ciRig) failPull(id int64) {
	r.t.Helper()
	r.setPod(id, `{"phase":"Pending","containerStatuses":[{"name":"runner","state":{"waiting":{"reason":"ImagePullBackOff","message":"`+strings.ReplaceAll(pullDenied, `"`, `\"`)+`"}}}]}`)
	r.wait(5 * time.Minute)
}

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

// A job whose runner pods could not pull their image three times gets no
// pod at once: each poll logs why and when the next try comes, and the
// spawner raises it as a cause of its own while the job waits. A job list
// that fails forgets no count. After fifteen minutes the job gets one
// more pod; once Forgejo no longer lists it waiting it holds nothing.
func TestAJobWhosePullsFailedThreeTimesIsRetriedSlowly(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	j := r.job(63, "check", "pr-untrusted")
	r.run(func() {
		r.failPull(63) // 5:00
		r.failPull(63) // 10:00
		if h := x.last().holds; len(h) != 0 || len(r.registered()) != 3 {
			t.Fatalf("after two: holds %+v, registered %v", h, r.registered())
		}
		r.failPull(63) // 15:00, held
		held := "ci spawner: job 63 (pr-untrusted) stays queued: its runner pod could not pull its image (ImagePullBackOff: " + pullDenied + "): the next try comes at 2000-01-01T00:30:00Z"
		want := []factoryd.RunnerHold{{Key: "pull", Words: "their image cannot be pulled", At: time.Date(2000, 1, 1, 0, 15, 0, 0, time.UTC),
			Lines: []string{"job 63: 3 runner pods could not pull their image, the last with ImagePullBackOff: " + pullDenied}}}
		if r.namespace(63) != nil || len(r.registered()) != 3 || r.logs.count(held) != 1 || fmtHolds(x.last().holds) != fmtHolds(want) || x.last().started {
			t.Fatalf("held: registered %v, holds %+v; log:\n%s", r.registered(), x.last(), r.logs)
		}
		r.fjOut.add("GET", "/api/v1/repos/sf/code/actions/runners/jobs", 500, `{"message":"down"}`, 3)
		r.poll() // 16:00, no list read
		r.poll() // 17:00
		if len(r.registered()) != 3 {
			t.Fatalf("registered %v: a failed job list bought the job a pod", r.registered())
		}
		r.wait(12 * time.Minute) // 29:00
		if len(r.registered()) != 3 {
			t.Fatalf("registered %v before the slow retry", r.registered())
		}
		r.poll() // 30:00
		if len(r.registered()) != 4 {
			t.Fatalf("registered %v at 30:00, want one more pod", r.registered())
		}
		r.setJob(j, "success", 0)
		r.poll()
		if got := x.last(); len(got.holds) != 0 || !got.started {
			t.Fatalf("no job waits: %+v", got)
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

// A smoke job's runner that cannot pull its image is held as a job's is:
// after three pods it waits fifteen minutes, and a smoke job list that
// fails forgets no count.
func TestASmokeJobWhosePullsFailedThreeTimesIsRetriedSlowly(t *testing.T) {
	r := demoRig(t, smokeJob(21, "h-21"))
	r.run(func() {
		r.failPull(21) // 5:00
		r.failPull(21) // 10:00
		r.failPull(21) // 15:00, held
		held := "ci spawner: job 21 (demo-smoke) stays queued: its runner pod could not pull its image (ImagePullBackOff: " + pullDenied + "): the next try comes at 2000-01-01T00:30:00Z"
		if r.namespace(21) != nil || len(r.registered()) != 3 || r.logs.count(held) != 1 {
			t.Fatalf("held: registered %v; log:\n%s", r.registered(), r.logs)
		}
		r.fjOut.add("GET", "/api/v1/repos/demo/demo/actions/runners/jobs?labels=demo-smoke", 500, `{"message":"down"}`, 3)
		r.wait(14 * time.Minute) // 29:00
		if len(r.registered()) != 3 {
			t.Fatalf("registered %v before the slow retry", r.registered())
		}
		r.poll() // 30:00
		if len(r.registered()) != 4 || r.namespace(21) == nil {
			t.Fatalf("registered %v at 30:00, want one more pod", r.registered())
		}
	})
}
