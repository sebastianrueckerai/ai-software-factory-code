package chain_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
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

// A runner whose pod runs, or waits to, keeps its namespace and its
// registration.
func TestARunningRunnerIsLeftAlone(t *testing.T) {
	r := newCIRig(t)
	r.job(6, "check", "pr-untrusted")
	r.run(func() {
		r.setPod(6, `{"phase":"Running"}`)
		r.poll()
		r.setPod(6, `{"phase":"Pending"}`)
		r.poll()
		if r.namespace(6) == nil || len(r.deleted()) != 0 || !slices.Equal(r.runners(ciCode), []string{"ci-job-6"}) {
			t.Fatalf("namespace %v, deleted %v: want the running runner left alone", r.namespace(6), r.deleted())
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

// A setup that fails after the namespace exists gives the registration
// back at once; the next poll removes the half-built namespace, which
// holds no registration to give back, and serves the job anew.
func TestASetupFailureGivesTheRegistrationBack(t *testing.T) {
	r := newCIRig(t)
	r.kubeOut.add("POST", "/api/v1/namespaces/"+ns(11)+"/serviceaccounts", 500, kubeStatus(500, "InternalError", "apiserver says no"), 1)
	r.job(11, "check", "pr-untrusted")
	r.run(func() {
		if r.namespace(11) == nil || r.pod(11) != nil || len(r.registered()) != 1 || len(r.deleted()) != 1 || len(r.runners(ciCode)) != 0 {
			t.Fatalf("namespace %v, pod %v, registered %v, deleted %v: want the half-built namespace and the registration rolled back",
				r.namespace(11) != nil, r.pod(11) != nil, r.registered(), r.deleted())
		}
		if !strings.Contains(r.logs.String(), "ci spawner: spawn for job 11 of sf/code: setup namespace "+ns(11)+": setup service account: kube POST") {
			t.Fatalf("log:\n%s", r.logs)
		}
		r.poll()
		if r.pod(11) == nil || len(r.registered()) != 2 || len(r.deleted()) != 1 {
			t.Fatalf("pod %v, registered %v, deleted %v: want the job served anew and no second deregistration", r.pod(11) != nil, r.registered(), r.deleted())
		}
	})
}

// addRunner registers a runner named name in the code repository, as a
// spawn that crashed before its namespace did, or a human.
func (r *ciRig) addRunner(id int64, name string) {
	repo := r.fj.Repo(ciCode)
	r.fj.Edit(func() {
		repo.Actions.Runners = append(repo.Actions.Runners, &forgetest.Runner{ID: id, Name: name, UUID: fmt.Sprint("uuid-", id), Ephemeral: true})
	})
}

// A spawner's runner with no namespace to show for it is an orphan of a
// crash and is deregistered. A runner whose job's namespace exists stays,
// and so does one whose name is not the spawner's.
func TestAnOrphanRunnerIsDeregistered(t *testing.T) {
	r := newCIRig(t)
	r.addRunner(9001, "ci-job-99")
	r.addRunner(9002, "some-other-runner")
	r.addRunner(9003, "ci-job-x")
	r.job(6, "check", "pr-untrusted")
	r.run(func() {
		if got := r.deleted(); !slices.Equal(got, []string{"sf/code/actions/runners/9001"}) {
			t.Fatalf("deleted %v, want the orphan 9001 alone", got)
		}
		r.poll()
		if got := r.runners(ciCode); !slices.Equal(got, []string{"some-other-runner", "ci-job-x", "ci-job-6"}) {
			t.Fatalf("runners %v, want the foreign ones and the active job's", got)
		}
	})
}
