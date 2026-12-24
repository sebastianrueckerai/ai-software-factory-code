package chain_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// serverID is the id of the one server of the project.
func (r *ciRig) serverID() int64 {
	r.t.Helper()
	servers := r.cloud.Servers()
	if len(servers) != 1 {
		r.t.Fatalf("servers %v; want one", servers)
	}
	for id := range servers {
		return id
	}
	return 0
}

// takes lets job j's runner, served by the first poll, take its job, and
// answers the runner's registration UUID.
func (r *ciRig) takes(id int64, j *forgetest.Job) string {
	r.t.Helper()
	r.setPod(id, `{"phase":"Running"}`)
	r.setJob(j, "running", 700+id)
	return r.secretData(ns(id), ciRegSecret)["uuid"]
}

// runOf is how often job j's run was cancelled and j's status, read while
// no request is served.
func (r *ciRig) runOf(j *forgetest.Job) (cancels int, status string) {
	repo := r.fj.Repo(ciCode)
	r.fj.Edit(func() {
		for _, run := range repo.Actions.Runs {
			if slices.Contains(run.Jobs, j) {
				cancels, status = run.Cancels, j.Status
			}
		}
	})
	return cancels, status
}

// lost deletes the one server of the project and lets the collector read
// it gone.
func (r *ciRig) lost() {
	r.t.Helper()
	if err := r.hc.DeleteServer(context.Background(), r.serverID()); err != nil {
		r.t.Fatal(err)
	}
	if err := r.collector.Collect(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// failingDeaths refuses every death record until healed.
type failingDeaths struct {
	storedDeaths
	healed bool
}

func (s *failingDeaths) PutPodDeath(ctx context.Context, d kube.PodDeath) error {
	s.mu.Lock()
	healed := s.healed
	s.mu.Unlock()
	if !healed {
		return errors.New("the database refuses")
	}
	return s.storedDeaths.PutPodDeath(ctx, d)
}

func (s *failingDeaths) heal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.healed = true
}

// A build job whose machine is gone while its runner runs ends at once:
// the spawner stores the death of its runner pod with the platform's cause
// (the machine is gone), then cancels the job's run, so the job ends now
// instead of hanging on a buildkitd that never answers, and the run is the
// chain's or the checks gate's to run again by that record. The runner is
// deregistered and its namespace and firewall go. Gone is what the
// collector reads: the server deleted (its row vanished), or listed off.
func TestABuildJobWhoseMachineIsGoneEndsAtOnceWithItsCauseRecorded(t *testing.T) {
	for name, lose := range map[string]func(r *ciRig, id int64){
		"deleted": func(r *ciRig, id int64) {
			if err := r.hc.DeleteServer(context.Background(), id); err != nil {
				r.t.Fatal(err)
			}
		},
		"off": func(r *ciRig, id int64) { r.cloud.SetStatus(id, "off") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			deaths := &storedDeaths{}
			r.cfg.Cluster = deaths
			j := r.job(61, "image", "pr-untrusted-build")
			r.run(func() {
				runner := r.takes(61, j)
				r.poll()
				lose(r, r.serverID())
				if err := r.collector.Collect(context.Background()); err != nil {
					t.Fatal(err)
				}
				r.poll()
				deaths.mu.Lock()
				put := slices.Clone(deaths.put)
				deaths.mu.Unlock()
				if len(put) != 1 || put[0].Kind != "ci" || put[0].Runner != runner || put[0].Record.Class != kube.DeathPlatform || put[0].Record.Rule != kube.RuleMachineGone {
					t.Fatalf("stored %+v; want one platform death of runner %s: its build machine is gone", put, runner)
				}
				if cancels, status := r.runOf(j); cancels != 1 || status != "cancelled" {
					t.Fatalf("run cancels %d, job %s; want the run cancelled once", cancels, status)
				}
				if r.namespace(61) != nil || len(r.deleted()) != 1 || len(r.cloud.Servers()) != 0 || len(r.cloud.Firewalls()) != 0 {
					t.Fatalf("namespace %v, deregistered %v, servers %v, firewalls %v; want all gone",
						r.namespace(61) != nil, r.deleted(), r.cloud.Servers(), r.cloud.Firewalls())
				}
				if want := "ci spawner: " + ns(61) + ": the build machine of job 61 is gone while its runner runs: its death is stored and its run "; !strings.Contains(r.logs.String(), want) {
					t.Fatalf("log:\n%s\nwant %q", r.logs, want)
				}
				r.poll()
				if cancels, _ := r.runOf(j); cancels != 1 || len(r.deleted()) != 1 {
					t.Fatalf("a later poll: cancels %d, deregistered %v; want nothing more", cancels, r.deleted())
				}
			})
		})
	}
}

// The run of a job whose machine went is cancelled only once its death is
// stored: a store that fails leaves the job running for the next poll, so
// every cancel the spawner makes carries its record.
func TestAMachineGoneCancelsNothingUntilItsDeathIsStored(t *testing.T) {
	r := newCIRig(t)
	deaths := &failingDeaths{}
	r.cfg.Cluster = deaths
	j := r.job(62, "image", "pr-untrusted-build")
	r.run(func() {
		r.takes(62, j)
		r.poll()
		r.lost()
		r.poll()
		if cancels, status := r.runOf(j); cancels != 0 || status != "running" || r.namespace(62) == nil {
			t.Fatalf("cancels %d, job %s, namespace %v; want the job left running while its death cannot be stored", cancels, status, r.namespace(62) != nil)
		}
		deaths.heal()
		r.poll()
		if cancels, _ := r.runOf(j); cancels != 1 || r.namespace(62) != nil {
			t.Fatalf("cancels %d, namespace %v; want the run cancelled once the death is stored", cancels, r.namespace(62) != nil)
		}
	})
}

// A runner whose machine went before it took its job has run nothing: its
// namespace goes, the job stays waiting, and the next poll gives it a new
// machine at once. No death and no cancel.
func TestARunnerThatLostItsMachineBeforeItsJobIsReplaced(t *testing.T) {
	r := newCIRig(t)
	deaths := &storedDeaths{}
	r.cfg.Cluster = deaths
	j := r.job(63, "image", "pr-untrusted-build")
	r.run(func() {
		r.setPod(63, `{"phase":"Running"}`)
		r.poll()
		r.lost()
		r.poll()
		deaths.mu.Lock()
		stored := len(deaths.put)
		deaths.mu.Unlock()
		if cancels, status := r.runOf(j); cancels != 0 || status != "waiting" || stored != 0 {
			t.Fatalf("cancels %d, job %s, deaths %d; want the job waiting, nothing cancelled or stored", cancels, status, stored)
		}
		if r.namespace(63) == nil || r.creates() != 2 {
			t.Fatalf("namespace %v, servers made %d; want the job served anew on a second machine", r.namespace(63) != nil, r.creates())
		}
	})
}

// A cancel Forgejo refuses after the death was stored leaves the job for
// the next poll, its runner and machine row as they stand; that poll stores
// the death again and cancels.
func TestAMachineGoneWhoseCancelFailsIsCancelledAtTheNextPoll(t *testing.T) {
	r := newCIRig(t)
	deaths := &storedDeaths{}
	r.cfg.Cluster = deaths
	j := r.job(64, "image", "pr-untrusted-build")
	r.run(func() {
		r.takes(64, j)
		r.poll()
		r.lost()
		r.fjOut.add("POST", "/api/v1/repos/sf/code/actions/runs/*/cancel", 500, `{"message":"boom"}`, 1)
		r.poll()
		deaths.mu.Lock()
		stored := len(deaths.put)
		deaths.mu.Unlock()
		if cancels, status := r.runOf(j); cancels != 0 || status != "running" || stored != 1 || r.namespace(64) == nil || len(r.deleted()) != 0 {
			t.Fatalf("cancels %d, job %s, deaths %d, namespace %v, deregistered %v; want the death stored and the job left for the next poll",
				cancels, status, stored, r.namespace(64) != nil, r.deleted())
		}
		r.poll()
		if cancels, _ := r.runOf(j); cancels != 1 || r.namespace(64) != nil {
			t.Fatalf("cancels %d, namespace %v; want the run cancelled at the next poll", cancels, r.namespace(64) != nil)
		}
	})
}

// A registry restored to a time before a running job's machine was made
// knows neither its server nor its firewall: the collector deletes both as
// unknown, and the job, whose namespace says it has a machine, ends as one
// whose machine is gone.
func TestARunningJobWhoseMachineARestoredRegistryNeverHadEndsAtOnce(t *testing.T) {
	r := newCIRig(t)
	deaths := &storedDeaths{}
	r.cfg.Cluster = deaths
	j := r.job(65, "image", "pr-untrusted-build")
	r.run(func() {
		r.takes(65, j)
		r.poll()
		r.stop()
		r.reg = cloudres.NewMemory()
		r.start()
		if err := r.collector.Collect(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(r.cloud.Servers()) != 0 || len(r.cloud.Firewalls()) != 0 {
			t.Fatalf("servers %v, firewalls %v; want both deleted as unknown", r.cloud.Servers(), r.cloud.Firewalls())
		}
		r.poll()
		deaths.mu.Lock()
		stored := len(deaths.put)
		deaths.mu.Unlock()
		if cancels, _ := r.runOf(j); cancels != 1 || stored != 1 || r.namespace(65) != nil {
			t.Fatalf("cancels %d, deaths %d, namespace %v; want the death stored, the run cancelled and the namespace gone", cancels, stored, r.namespace(65) != nil)
		}
	})
}
