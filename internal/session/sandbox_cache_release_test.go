package session_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A released cache volume is swept at the session's end: the volumes of
// the cache class that Retain let go are deleted, a bound one and another
// class's stay, so the nodes keep their disks and no project loses its
// cache.
func TestAReleasedCacheVolumeIsSweptAtTheSessionsEnd(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	pv := func(name, class, phase string) string {
		w.kube.Put("/api/v1/persistentvolumes/"+name,
			`{"kind":"PersistentVolume","apiVersion":"v1","metadata":{"name":"`+name+`"},"spec":{"storageClassName":"`+class+`"},"status":{"phase":"`+phase+`"}}`)
		return name
	}
	lost, kept, other := pv("pv-released-cache", "factory-cache", "Released"), pv("pv-bound-cache", "factory-cache", "Bound"), pv("pv-released-local", "local-path", "Released")
	if _, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "README.md"}})+"\n"+doneLine()); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if _, ok := w.kube.Object("/api/v1/persistentvolumes/" + lost); ok {
		t.Fatalf("the released %s cache volume survived the session's sweep", lost)
	}
	for _, name := range []string{kept, other} {
		if _, ok := w.kube.Object("/api/v1/persistentvolumes/" + name); !ok {
			t.Fatalf("the sweep deleted %s, want it kept", name)
		}
	}
}
