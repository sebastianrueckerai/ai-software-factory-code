package projects_test

import (
	"context"
	"sync"
	"testing"
	"time"
)

// runLoop runs the Registrar's loop with the version and returns its stop.
func (r *registerRig) runLoop(t *testing.T, version func() int64, every time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.reg.ReconcileLoop(ctx, version, 5*time.Millisecond, every)
	}()
	t.Cleanup(func() { cancel(); <-done })
}

// eventually waits, up to a minute, for ok to hold.
func (r *registerRig) eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s\n%s", what, r.log)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

const clusterQuotaPath = "/api/v1/namespaces/demo-prod/resourcequotas/project"

const clusterQuotaByHand = `{"apiVersion":"v1","kind":"ResourceQuota","metadata":{"name":"project","namespace":"demo-prod","labels":{"factory/project":"demo-app"}},"spec":{"hard":{"requests.cpu":"64"}}}`

// The loop reconciles at its start, so a hand edit of the cluster is set
// back; within the interval after it, and at a new policy version at once.
func TestReconcileLoopSetsBackAHandEdit(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	want := r.specJSON(t, clusterQuotaPath)

	r.kube.Put(clusterQuotaPath, clusterQuotaByHand)
	var mu sync.Mutex
	version, reads := int64(1), 0
	get := func() int64 { mu.Lock(); defer mu.Unlock(); reads++; return version }
	readsSoFar := func() int { mu.Lock(); defer mu.Unlock(); return reads }
	r.runLoop(t, get, time.Hour)
	r.eventually(t, "the quota set back at the loop's start", func() bool { return r.specJSON(t, clusterQuotaPath) == want })

	// the interval is an hour: only a new version reconciles again. The
	// loop reads the version once per pass, so a second read after the
	// edit means a whole pass ran past it.
	r.kube.Put(clusterQuotaPath, clusterQuotaByHand)
	after := readsSoFar()
	r.eventually(t, "a whole pass after the edit", func() bool { return readsSoFar() >= after+2 })
	if got := r.specJSON(t, clusterQuotaPath); got == want {
		t.Fatalf("the loop reconciled again within its interval and without a new version")
	}
	mu.Lock()
	version = 2
	mu.Unlock()
	r.eventually(t, "the quota set back at version 2", func() bool { return r.specJSON(t, clusterQuotaPath) == want })
}
