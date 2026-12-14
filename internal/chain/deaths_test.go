package chain_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// kernelLines stands in for the nodes' kernel logs: the kills it holds,
// or a source that never answers.
type kernelLines struct {
	mu    sync.Mutex
	kills []kube.KernelKill
	block bool
	took  time.Duration
}

func (k *kernelLines) KernelLines(ctx context.Context, _, _ time.Time, uid string) ([]kube.KernelKill, error) {
	if k.block {
		began := time.Now()
		<-ctx.Done()
		k.mu.Lock()
		k.took = time.Since(began)
		k.mu.Unlock()
		return nil, ctx.Err()
	}
	var out []kube.KernelKill
	for _, kill := range k.kills {
		if kill.PodUID == uid {
			out = append(out, kill)
		}
	}
	return out, nil
}

func deathStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "chain_ci"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.DB().ExecContext(context.Background(), `TRUNCATE pod_deaths, platform_incidents CASCADE`); err != nil {
		t.Fatal(err)
	}
	return s
}

// endPod puts job id's runner pod on node n1, started at 00:00:10, in
// phase with its runner container killed.
func (r *ciRig) endPod(id int64, phase string) {
	r.t.Helper()
	p := "/api/v1/namespaces/" + ns(id) + "/pods/" + ciRunnerPod
	o := r.object(p)
	spec(o)["nodeName"] = "n1"
	o["status"] = map[string]any{"phase": phase, "startTime": "2000-01-01T00:00:10Z",
		"containerStatuses": []any{map[string]any{"name": "runner", "state": map[string]any{"terminated": map[string]any{"reason": "Error", "exitCode": 137}}}}}
	b, _ := json.Marshal(o)
	r.api.Put(p, string(b))
}

// A runner pod's end is a death record under its runner's registration
// UUID: a Failed pod, a Succeeded pod the kernel killed, and a pod deleted
// outside the factory. A Succeeded pod with no kill, and one that never
// ran, get none.
func TestARunnerPodsPlatformEndIsRecorded(t *testing.T) {
	kill := kube.KernelKill{Source: "guard", Node: "n1", PodUID: "uid-ci-runner", At: time.Date(2000, 1, 1, 0, 0, 40, 0, time.UTC)}
	for name, tc := range map[string]struct {
		phase string // "" deletes the pod
		kill  bool
		event bool
		rule  kube.DeathRule // "" stores none
	}{
		"failed with a guard kill":    {"Failed", true, false, kube.RuleGuardKill},
		"succeeded with a guard kill": {"Succeeded", true, false, kube.RuleGuardKill},
		"succeeded":                   {"Succeeded", false, false, ""},
		"deleted":                     {"", false, true, kube.RuleDeleted},
		"never ran":                   {"", false, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			store := deathStore(t)
			k := &kernelLines{}
			if tc.kill {
				k.kills = []kube.KernelKill{kill}
			}
			r := newCIRig(t)
			r.cfg.Cluster, r.cfg.Kernel = store, k
			j := r.job(15, "check", "pr-untrusted")
			r.run(func() {
				uuid := r.secretData(ns(15), ciRegSecret)["uuid"]
				if tc.phase != "" {
					r.endPod(15, tc.phase)
				} else if _, err := r.kube.Delete(context.Background(), "/api/v1/namespaces/"+ns(15)+"/pods/"+ciRunnerPod); err != nil {
					t.Fatal(err)
				}
				if tc.event {
					r.api.Put("/api/v1/namespaces/"+ns(15)+"/events/e1", `{"kind":"Event","involvedObject":{"kind":"Pod","name":"ci-runner"},"reason":"Started","type":"Normal","lastTimestamp":"2000-01-01T00:00:10Z"}`)
				}
				r.setJob(j, "failure", 0)
				r.poll()
				rec, ok, err := store.CIDeath(context.Background(), uuid)
				if err != nil || r.namespace(15) != nil {
					t.Fatalf("death read %v, namespace %v", err, r.namespace(15) != nil)
				}
				if tc.rule == "" {
					if ok {
						t.Fatalf("stored %+v, want none", rec)
					}
					return
				}
				if !ok || rec.Class != kube.DeathPlatform || rec.Rule != tc.rule {
					t.Fatalf("record %+v, %v; want class platform, rule %s", rec, ok, tc.rule)
				}
				if tc.phase != "" && (rec.PodUID != "uid-ci-runner" || !rec.Started.Equal(time.Date(2000, 1, 1, 0, 0, 10, 0, time.UTC))) {
					t.Fatalf("record %+v, want the pod's UID and start", rec)
				}
			})
		})
	}
}

// A death whose write fails logs the store's error through the spawner's
// scrubber: it can quote a secret the factory holds.
func TestADeathThatCannotBeStoredIsLoggedScrubbed(t *testing.T) {
	store := deathStore(t)
	store.Close()
	r := newCIRig(t)
	r.cfg.Cluster, r.cfg.Kernel, r.cfg.Scrub = store, &kernelLines{}, redact.New("database is closed")
	r.job(15, "check", "pr-untrusted")
	r.run(func() {
		r.endPod(15, "Failed")
		r.poll()
		if out := r.logs.String(); strings.Contains(out, "database is closed") || !strings.Contains(out, "store the death of runner") {
			t.Fatalf("log:\n%s", out)
		}
	})
}

// A kernel source that never answers holds no teardown: its read ends the
// margin before the bound, 8 seconds, the pod's events are still read,
// and the record keeps what the pod shows.
func TestTheDeathReadIsBounded(t *testing.T) {
	store := deathStore(t)
	k := &kernelLines{block: true}
	r := newCIRig(t)
	r.cfg.Cluster, r.cfg.Kernel = store, k
	j := r.job(15, "check", "pr-untrusted")
	r.run(func() {
		uuid := r.secretData(ns(15), ciRegSecret)["uuid"]
		r.endPod(15, "Failed")
		r.api.Put("/api/v1/namespaces/"+ns(15)+"/events/e1", `{"kind":"Event","involvedObject":{"kind":"Pod","name":"ci-runner"},"reason":"Killing","type":"Normal","lastTimestamp":"2000-01-01T00:00:50Z"}`)
		r.setJob(j, "failure", 0)
		r.poll()
		rec, ok, err := store.CIDeath(context.Background(), uuid)
		k.mu.Lock()
		took := k.took
		k.mu.Unlock()
		if err != nil || !ok || rec.ExitCode != 137 || len(rec.Events) != 1 || r.namespace(15) != nil || took != 8*time.Second {
			t.Fatalf("record %+v, %v, %v; namespace %v; the kernel read took %s, want 8s", rec, ok, err, r.namespace(15) != nil, took)
		}
	})
}
