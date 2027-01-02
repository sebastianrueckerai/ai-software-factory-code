package chain_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// runnerID is the id of the runner registered for job id, read from its
// namespace's registration.
func (r *ciRig) runnerID(id int64) string {
	return r.secretData(ns(id), ciRegSecret)["runner_id"]
}

// A runner whose pod succeeded or failed, as one past its deadline does,
// loses its namespace and its registration in Forgejo.
func TestAFinishedRunnerIsTornDownAndDeregistered(t *testing.T) {
	for _, phase := range []string{"Succeeded", "Failed"} {
		t.Run(phase, func(t *testing.T) {
			r := newCIRig(t)
			j := r.job(5, "check", "pr-untrusted")
			r.run(func() {
				id := r.runnerID(5)
				r.setPod(5, `{"phase":"`+phase+`"}`)
				r.setJob(j, "success", 0)
				r.poll()
				if r.namespace(5) != nil || len(r.runners(ciCode)) != 0 || !slices.Equal(r.deleted(), []string{"sf/code/actions/runners/" + id}) {
					t.Fatalf("namespace %v, runners %v, deleted %v: want both gone", r.namespace(5), r.runners(ciCode), r.deleted())
				}
			})
		})
	}
}

// A poll that tears down a runner whose pod ended wakes the cards that
// wait for room once (Freed); a poll that tears down nothing wakes none.
func TestARunnerPodThatEndedWakesTheCardsThatWaitForRoom(t *testing.T) {
	r := newCIRig(t)
	var freed atomic.Int32
	r.cfg.Freed = func(context.Context) { freed.Add(1) }
	j := r.job(5, "check", "pr-untrusted")
	r.run(func() {
		r.poll()
		if n := freed.Load(); n != 0 {
			t.Fatalf("a poll with its runner pod running woke the cards %d times", n)
		}
		r.setPod(5, `{"phase":"Succeeded"}`)
		r.setJob(j, "success", 0)
		r.poll()
		r.poll()
		if n := freed.Load(); n != 1 {
			t.Fatalf("the ended runner pod woke the cards %d times, want once", n)
		}
	})
}

// An agent's namespace carries the same pod-security label but another
// prefix: the spawner neither reads nor removes it.
func TestAnAgentsNamespaceIsNotTheSpawners(t *testing.T) {
	r := newCIRig(t)
	r.api.Put("/api/v1/namespaces/factory-agents-t1", `{"metadata":{"labels":{"factory.ai/task":"t1","pod-security.kubernetes.io/enforce":"restricted"}}}`)
	r.run(func() {
		r.poll()
		if r.object("/api/v1/namespaces/factory-agents-t1") == nil {
			t.Fatal("the agent's namespace was removed")
		}
		for _, req := range r.api.Requests() {
			if strings.Contains(req.Path, "factory-agents-t1/") {
				t.Fatalf("the spawner read %s", req.Path)
			}
		}
	})
}

// storedDeaths keeps the death records the spawner stores; its incident
// log is empty.
type storedDeaths struct {
	kube.ClusterStore
	mu  sync.Mutex
	put []kube.PodDeath
}

func (s *storedDeaths) PutPodDeath(_ context.Context, d kube.PodDeath) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.put = append(s.put, d)
	return nil
}

func (s *storedDeaths) PlatformIncidents(context.Context, time.Time, time.Time, int) ([]kube.PlatformIncident, error) {
	return nil, nil
}

func (s *storedDeaths) PodIncidents(context.Context, string) ([]kube.PlatformIncident, error) {
	return nil, nil
}

// A runner pod the scheduler deleted from under its runner may end
// Succeeded, the runner having cancelled its job cleanly: its death is
// stored all the same, named by its DisruptionTarget condition. A pod that
// ended Succeeded with no deletion stores none.
func TestARunnerPodThatEndedSucceededWhileDeletedHasItsDeathStored(t *testing.T) {
	for name, deleted := range map[string]bool{"deleted": true, "not deleted": false} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			deaths := &storedDeaths{}
			r.cfg.Cluster = deaths
			j := r.job(5, "check", "pr-untrusted")
			r.run(func() {
				r.setJob(j, "running", 601)
				pod := r.pod(5)
				if deleted {
					pod["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-24T01:13:43Z"
				}
				pod["status"] = map[string]any{"phase": "Succeeded", "conditions": []any{map[string]any{"type": "DisruptionTarget", "status": "True", "reason": kube.PreemptionByScheduler}}}
				b, _ := json.Marshal(pod)
				r.api.Put("/api/v1/namespaces/"+ns(5)+"/pods/"+ciRunnerPod, string(b))
				r.poll()
				deaths.mu.Lock()
				defer deaths.mu.Unlock()
				switch {
				case !deleted && len(deaths.put) != 0:
					t.Fatalf("stored %+v, want none", deaths.put)
				case deleted && (len(deaths.put) != 1 || deaths.put[0].Record.Rule != kube.RuleDisruption || deaths.put[0].Record.Condition != kube.PreemptionByScheduler):
					t.Fatalf("stored %+v, want one death by the scheduler's preemption", deaths.put)
				}
			})
		})
	}
}

// noKills is the nodes' kernel logs with no kill in them.
type noKills struct{}

func (noKills) KernelLines(context.Context, time.Time, time.Time, string) ([]kube.KernelKill, error) {
	return nil, nil
}

// A runner pod whose sandbox ended, with no kill that a log names, has its
// death stored with what was measured: the exit code and the reason, no cause, and
// that the nodes' kernel logs were read only when they were.
func TestARunnerPodWhoseSandboxEndedHasWhatWasMeasuredStored(t *testing.T) {
	for name, kernel := range map[string]kube.KernelSource{"the kernel logs are read": noKills{}, "there are none": nil} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			deaths := &storedDeaths{}
			r.cfg.Cluster, r.cfg.Kernel = deaths, kernel
			j := r.job(5, "check", "pr-untrusted")
			r.run(func() {
				r.setJob(j, "running", 601)
				pod := r.pod(5)
				pod["metadata"].(map[string]any)["uid"] = "53631525-c67c-4808-a351-b8184e94a14c"
				pod["status"] = map[string]any{"phase": "Failed", "containerStatuses": []any{map[string]any{"name": "runner",
					"state": map[string]any{"terminated": map[string]any{"exitCode": 128, "reason": "Error", "finishedAt": "2027-01-02T12:59:03Z"}}}}}
				b, _ := json.Marshal(pod)
				r.api.Put("/api/v1/namespaces/"+ns(5)+"/pods/"+ciRunnerPod, string(b))
				r.poll()
				deaths.mu.Lock()
				defer deaths.mu.Unlock()
				if len(deaths.put) != 1 {
					t.Fatalf("stored %+v, want one death", deaths.put)
				}
				if d := deaths.put[0].Record; d.Class != kube.DeathUnknown || d.Rule != kube.RuleNone || d.ExitCode != 128 || d.Reason != "Error" || d.KernelRead != (kernel != nil) || !d.Finished.Equal(time.Date(2027, 1, 2, 12, 59, 3, 0, time.UTC)) {
					t.Fatalf("stored %+v, want exit code 128 with no cause, the kernel logs read %v", d, kernel != nil)
				}
			})
		})
	}
}
