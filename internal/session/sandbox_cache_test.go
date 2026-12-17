package session_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

func rawOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// workerPodOf is the session's worker pod spec as it was created with.
func workerPodOf(t *testing.T, w *world) map[string]any {
	t.Helper()
	if len(w.podSpecs) == 0 {
		t.Fatal("the session built no pod")
	}
	return w.podSpecs[len(w.podSpecs)-1]
}

// The session's sandbox carries its project's cache and no other's: the
// worker mounts the project's claim on /cache, its command runs the copy
// the harness left under the cache's umask, and no claim of another
// project's name is created in the namespace.
func TestASessionsSandboxCarriesItsProjectsCacheAlone(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if _, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "README.md"}})+"\n"+doneLine()); err != nil {
		t.Fatalf("RunSession: %v", err)
	}

	spec := workerPodOf(t, w)
	raw := rawOf(t, spec)
	claim := "cache-agent-sf-ai-software-factory-code"
	if !strings.Contains(raw, `{"name":"cache","persistentVolumeClaim":{"claimName":"`+claim+`"}}`) {
		t.Fatalf("the pod carries no project cache volume:\n%s", raw)
	}
	if !strings.Contains(raw, `{"mountPath":"/cache","name":"cache"}`) {
		t.Fatalf("the worker does not mount the project's cache on /cache:\n%s", raw)
	}
	if strings.Contains(raw, "cache-agent-sf-repo-two") {
		t.Fatalf("the pod carries another project's cache:\n%s", raw)
	}
	for _, rq := range w.kube.Requests() {
		if rq.Method == "POST" && strings.HasSuffix(rq.Path, "/persistentvolumeclaims") {
			if !strings.Contains(string(rq.Body), `"name":"`+claim+`"`) {
				t.Fatalf("the namespace got claim %s: %s", rq.Path, rq.Body)
			}
		}
	}
	var worker string
	for _, c := range spec["containers"].([]any) {
		m := c.(map[string]any)
		if m["name"] == "worker" {
			worker = rawOf(t, m["command"])
		}
	}
	if !strings.Contains(worker, "umask 0000") || !strings.Contains(worker, "/factory/bin/agent-worker") {
		t.Fatalf("the worker runs %s, want the harness copy under the cache's umask", worker)
	}
}
