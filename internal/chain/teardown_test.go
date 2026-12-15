package chain_test

import (
	"slices"
	"strings"
	"testing"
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
