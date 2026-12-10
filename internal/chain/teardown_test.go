package chain_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// A registration that cannot be rolled back is logged; the orphan sweep
// takes it once no namespace shows for it.
func TestARollbackThatFailsIsLeftToTheSweep(t *testing.T) {
	r := newCIRig(t)
	r.kubeOut.add("POST", "/api/v1/namespaces", 500, kubeStatus(500, "InternalError", "apiserver says no"), 1)
	r.fjOut.add("DELETE", "/api/v1/repos/sf/code/actions/runners/*", 500, `{"message":"down"}`, 1)
	r.job(12, "check", "pr-untrusted")
	r.run(func() {
		if !strings.Contains(r.logs.String(), "ci spawner: rollback delete runner") || !strings.Contains(r.logs.String(), "create namespace: kube POST /api/v1/namespaces") {
			t.Fatalf("log:\n%s", r.logs)
		}
		if got := r.runners(ciCode); !slices.Equal(got, []string{"ci-job-12"}) {
			t.Fatalf("runners %v, want the one the rollback could not delete", got)
		}
		r.poll()
		if got := r.runners(ciCode); !slices.Equal(got, []string{"ci-job-12"}) || r.pod(12) == nil {
			t.Fatalf("runners %v, pod %v: want the orphan swept and the job served by a new runner", got, r.pod(12) != nil)
		}
	})
}

// A role binding that cannot be created takes its namespace with it, so
// no namespace is left that no reconcile could read; a binding or a setup
// step the cluster already holds is no failure.
func TestARoleBindingThatFailsTakesItsNamespace(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		r := newCIRig(t)
		r.kubeOut.add("POST", "/apis/rbac.authorization.k8s.io/v1/namespaces/*/rolebindings", 500, kubeStatus(500, "InternalError", "no"), 1)
		r.job(55, "check", "pr-untrusted")
		r.run(func() {
			if r.namespace(55) != nil || len(r.deleted()) != 1 {
				t.Fatalf("namespace %v, deleted %v: want the namespace gone and the registration rolled back", r.namespace(55), r.deleted())
			}
		})
	})
	t.Run("refused, and its namespace cannot be deleted", func(t *testing.T) {
		r := newCIRig(t)
		r.kubeOut.add("POST", "/apis/rbac.authorization.k8s.io/v1/namespaces/*/rolebindings", 500, kubeStatus(500, "InternalError", "no"), 1)
		r.kubeOut.add("DELETE", "/api/v1/namespaces/"+ns(56), 500, kubeStatus(500, "InternalError", "no"), 1)
		r.job(56, "check", "pr-untrusted")
		r.run(func() {
			if !strings.Contains(r.logs.String(), "delete namespace "+ns(56)+" without its role binding: kube DELETE") {
				t.Fatalf("log:\n%s", r.logs)
			}
		})
	})
	t.Run("forbidden a while, then held", func(t *testing.T) {
		r := newCIRig(t)
		r.kubeOut.add("POST", "/apis/rbac.authorization.k8s.io/v1/namespaces/*/rolebindings", 403, kubeStatus(403, "Forbidden", "not yet"), 2)
		r.kubeOut.add("POST", "/api/v1/namespaces/*/resourcequotas", 409, kubeStatus(409, "AlreadyExists", "exists"), 1)
		r.kubeOut.add("POST", "/apis/rbac.authorization.k8s.io/v1/namespaces/*/rolebindings", 409, kubeStatus(409, "AlreadyExists", "exists"), 1)
		r.job(57, "check", "pr-untrusted")
		r.run(func() {
			if r.pod(57) == nil || len(r.deleted()) != 0 {
				t.Fatalf("pod %v, deleted %v: want the runner served", r.pod(57) != nil, r.deleted())
			}
		})
	})
}

// A registration that cannot be read is not one never written: the
// namespace stays, its runner registered, until a poll reads it.
func TestAnUnreadableRegistrationKeepsTheNamespaceForTheNextPoll(t *testing.T) {
	r := newCIRig(t)
	j := r.job(8, "check", "pr-untrusted")
	r.run(func() {
		r.setPod(8, `{"phase":"Succeeded"}`)
		r.setJob(j, "success", 0)
		r.kubeOut.add("GET", "/api/v1/namespaces/"+ns(8)+"/secrets/"+ciRegSecret, 403, kubeStatus(403, "Forbidden", "cannot get secrets"), -1)
		r.poll()
		if r.namespace(8) == nil || len(r.deleted()) != 0 || !strings.Contains(r.logs.String(), "ci spawner: read registration secret for "+ns(8)+": kubernetes: forbidden") {
			t.Fatalf("namespace %v, deleted %v: want both kept; log:\n%s", r.namespace(8) != nil, r.deleted(), r.logs)
		}
		r.kubeOut.clear()
		r.poll()
		if r.namespace(8) != nil || len(r.deleted()) != 1 {
			t.Fatalf("namespace %v, deleted %v: want both gone once the read works", r.namespace(8) != nil, r.deleted())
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

// A sweep whose reads or deletes fail logs and leaves the runner for the
// next poll.
func TestASweepThatFailsLeavesTheRunnerForTheNextPoll(t *testing.T) {
	r := newCIRig(t)
	r.addRunner(9001, "ci-job-99")
	r.fjOut.add("GET", "/api/v1/repos/sf/code/actions/runners", 500, `{"message":"down"}`, 1)
	r.run(func() {
		r.kubeOut.add("GET", "/api/v1/namespaces?factory.ai/task=ci-99", 500, kubeStatus(500, "InternalError", "no"), 1)
		r.poll()
		r.fjOut.add("DELETE", "/api/v1/repos/sf/code/actions/runners/9001", 500, `{"message":"down"}`, 1)
		r.poll()
		for _, line := range []string{"ci spawner: sweep orphan runners of sf/code: list:", "ci spawner: sweep orphan runner 9001:",
			"ci spawner: sweep delete orphan runner 9001:"} {
			if r.logs.count(line) != 1 {
				t.Errorf("%q logged %d times, want once", line, r.logs.count(line))
			}
		}
		if got := r.runners(ciCode); !slices.Equal(got, []string{"ci-job-99"}) {
			t.Fatalf("runners %v, want the orphan kept through three failed sweeps", got)
		}
		r.poll()
		if got := r.runners(ciCode); len(got) != 0 {
			t.Fatalf("runners %v, want the orphan swept", got)
		}
	})
}

// putRegistration replaces the data of job id's registration.
func (r *ciRig) putRegistration(id int64, data map[string]string) {
	enc := map[string]string{}
	for k, v := range data {
		enc[k] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	b, _ := json.Marshal(map[string]any{"type": "Opaque", "data": enc})
	r.api.Put("/api/v1/namespaces/"+ns(id)+"/secrets/"+ciRegSecret, string(b))
}

// A namespace from before projects names no repository: its runner is
// the code repository's. A runner of a repository no longer served is
// left to itself, and a registration that names no runner id
// deregisters nothing.
func TestTheRunnerOfATornDownNamespaceIsDeregisteredWhereItWasRegistered(t *testing.T) {
	t.Run("a namespace from before projects", func(t *testing.T) {
		r := newCIRig(t)
		j := r.job(5, "check", "pr-untrusted")
		r.run(func() {
			id := r.runnerID(5)
			r.putRegistration(5, map[string]string{"runner_id": id, "uuid": "u"})
			r.setPod(5, `{"phase":"Succeeded"}`)
			r.setJob(j, "success", 0)
			r.poll()
			if got := r.deleted(); !slices.Equal(got, []string{"sf/code/actions/runners/" + id}) {
				t.Fatalf("deleted %v, want the runner deregistered from the code repository", got)
			}
		})
	})
	t.Run("a repository no longer served", func(t *testing.T) {
		r := newCIRig(t)
		r.job(5, "check", "pr-untrusted")
		r.run(func() {
			id := r.runnerID(5)
			r.setRepos()
			r.poll()
			if r.namespace(5) != nil || len(r.deleted()) != 0 ||
				!strings.Contains(r.logs.String(), "ci spawner: "+ns(5)+": runner "+id+` of "sf/code": not a repository served now, left to itself`) {
				t.Fatalf("namespace %v, deleted %v; log:\n%s", r.namespace(5) != nil, r.deleted(), r.logs)
			}
		})
	})
	t.Run("no runner id", func(t *testing.T) {
		r := newCIRig(t)
		j := r.job(5, "check", "pr-untrusted")
		r.run(func() {
			id := r.runnerID(5)
			r.putRegistration(5, map[string]string{"repo": ciCode, "uuid": "u"})
			r.setPod(5, `{"phase":"Failed"}`)
			r.setJob(j, "failure", 0)
			r.poll()
			// the teardown deregisters nothing, and the orphan sweep of the
			// same pass takes the runner whose namespace is gone
			if r.namespace(5) != nil || !slices.Equal(r.deleted(), []string{"sf/code/actions/runners/" + id}) ||
				strings.Contains(r.logs.String(), "delete runner registration") {
				t.Fatalf("namespace %v, deleted %v; log:\n%s", r.namespace(5) != nil, r.deleted(), r.logs)
			}
		})
	})
	t.Run("a namespace whose delete fails", func(t *testing.T) {
		r := newCIRig(t)
		j := r.job(5, "check", "pr-untrusted")
		r.run(func() {
			r.setPod(5, `{"phase":"Succeeded"}`)
			r.setJob(j, "success", 0)
			r.kubeOut.add("DELETE", "/api/v1/namespaces/"+ns(5), 500, kubeStatus(500, "InternalError", "no"), 1)
			r.fjOut.add("DELETE", "/api/v1/repos/sf/code/actions/runners/*", 500, `{"message":"down"}`, 1)
			r.poll()
			for _, line := range []string{"ci spawner: delete namespace " + ns(5) + ": kube DELETE", "ci spawner: delete runner registration for " + ns(5) + ":"} {
				if !strings.Contains(r.logs.String(), line) {
					t.Errorf("no %q in the log:\n%s", line, r.logs)
				}
			}
		})
	})
}

// A runner whose job Forgejo lists neither waiting nor running would wait
// to its deadline for a job that was cancelled: it is torn down. While a
// job list cannot be read, no runner is.
func TestARunnerWhoseJobIsNoLongerListedIsTornDown(t *testing.T) {
	r := newCIRig(t)
	j := r.job(13, "check", "pr-untrusted")
	r.run(func() {
		r.setPod(13, `{"phase":"Running"}`)
		r.setJob(j, "cancelled", 0)
		r.fjOut.add("GET", "/api/v1/repos/sf/code/actions/runners/jobs", 500, `{"message":"down"}`, 1)
		r.poll()
		if r.namespace(13) == nil {
			t.Fatal("torn down while a job list was unread")
		}
		r.poll()
		if r.namespace(13) != nil || len(r.deleted()) != 1 || r.logs.count("ci spawner: "+ns(13)+": its job is neither waiting nor running: torn down") != 1 {
			t.Fatalf("namespace %v, deleted %v; log:\n%s", r.namespace(13) != nil, r.deleted(), r.logs)
		}
	})
}

// A runner bound to an attempt of its job that was cancelled and re-run
// waits on a dead attempt: it is torn down, and the next poll binds a
// runner to the attempt that waits.
func TestARunnerBoundToAnotherAttemptIsReplaced(t *testing.T) {
	r := newCIRig(t)
	j := r.job(15, "check", "pr-untrusted")
	r.run(func() {
		r.fj.Edit(func() { j.Handle = "h-15b" })
		r.poll()
		if r.namespace(15) != nil || r.logs.count("ci spawner: "+ns(15)+": bound to attempt h-15, its job now waits as h-15b: torn down") != 1 {
			t.Fatalf("namespace %v; log:\n%s", r.namespace(15) != nil, r.logs)
		}
		r.poll()
		if args := fmt.Sprint(container(r.pod(15))["args"]); !strings.Contains(args, "--handle h-15b --wait") {
			t.Fatalf("args %s, want the runner bound to h-15b", args)
		}
	})
}

// A waiting job that names no attempt has none to bind a runner to: it
// gets none, logged once. A job whose served check cannot be read gets
// none either.
func TestAJobWithoutAnAttemptGetsNoRunner(t *testing.T) {
	r := newCIRig(t)
	j := r.job(14, "check", "pr-untrusted")
	r.fj.Edit(func() { j.Handle = "" })
	r.job(16, "check", "pr-untrusted")
	r.kubeOut.add("GET", "/api/v1/namespaces?factory.ai/task=ci-16", 500, kubeStatus(500, "InternalError", "no"), 1)
	r.run(func() {
		r.poll()
		if line := "ci spawner: job 14 (pr-untrusted) names no handle to bind a runner to: not served"; r.logs.count(line) != 1 {
			t.Fatalf("%q logged %d times over two polls, want once", line, r.logs.count(line))
		}
		if r.namespace(14) != nil || r.logs.count("ci spawner: check job 16 served:") != 1 || r.namespace(16) == nil {
			t.Fatalf("namespaces %v; log:\n%s", r.namespaces(), r.logs)
		}
	})
}

// Each reconcile pass runs the sweeps the spawner was given, after its
// own.
func TestEachPassRunsTheSweepsGiven(t *testing.T) {
	r := newCIRig(t)
	var passes []string
	r.before = append(r.before, func(s *factoryd.CISpawner) {
		s.SweepEachPass(func(context.Context) { passes = append(passes, "a") })
		s.SweepEachPass(func(context.Context) { passes = append(passes, "b") })
	})
	r.run(func() {
		r.poll()
		if !slices.Equal(passes, []string{"a", "b", "a", "b"}) {
			t.Fatalf("sweeps ran %v, want both in each of two passes", passes)
		}
	})
}

// A reconcile whose namespace list fails logs it and reads no pod.
func TestAnUnreadableNamespaceListIsLogged(t *testing.T) {
	r := newCIRig(t)
	r.kubeOut.add("GET", "/api/v1/namespaces?pod-security.kubernetes.io/enforce=restricted", 500, kubeStatus(500, "InternalError", "no"), 2)
	r.run(func() {
		if !strings.Contains(r.logs.String(), "ci spawner: reconcile list: kube GET") || !strings.Contains(r.logs.String(), "ci spawner: sweep list: kube GET") {
			t.Fatalf("log:\n%s", r.logs)
		}
	})
}

// A poll whose repositories cannot be read logs it and serves nothing.
func TestAPollWithoutItsRepositoriesServesNothing(t *testing.T) {
	r := newCIRig(t)
	r.job(1, "check", "pr-untrusted")
	r.reposErr = errors.New("the store is down")
	r.run(func() {
		if r.namespace(1) != nil || len(r.registered()) != 0 || !strings.Contains(r.logs.String(), "ci spawner: repositories: the store is down") {
			t.Fatalf("namespace %v, registered %v; log:\n%s", r.namespace(1) != nil, r.registered(), r.logs)
		}
	})
}
