package roll_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// rtFailedRoll files a roll for a green commit with new images, fails its
// task, lets the roller settle it and moves its settling an hour back, past
// the retry's backoff.
func (w *rtWorld) rtFailedRoll() (sha string, pins rtPins) {
	w.t.Helper()
	pins = w.pins.with(1, "att-1", "factory-gateway")
	sha, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, pins)
	w.rtSetStatus(task, "failed")
	w.polls(1)
	if r, ok := w.request(sha); !ok || r.State != factoryd.RollFailed {
		w.t.Fatalf("request = %+v, %v; want failed\nlog: %s", r, ok, w.logged())
	}
	if st, d := w.status(sha); st != "failure" || !strings.Contains(d, "roll task failed") {
		w.t.Fatalf("status = %q %q", st, d)
	}
	if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE roll_requests SET settled_at = now() - interval '1 hour' WHERE sha = $1`, sha); err != nil {
		w.t.Fatal(err)
	}
	return sha, pins
}

// A failed roll on a quiet main is tried again once its backoff passed: the
// same commit gets a new roll task and its request is open again.
func TestAFailedRollOnAQuietMainIsRetriedAfterTheBackoff(t *testing.T) {
	w := newRtWorld(t)
	sha, _ := w.rtFailedRoll()
	w.polls(1)
	r, ok := w.request(sha)
	if !ok || r.State != factoryd.RollOpened {
		t.Fatalf("request = %+v, %v; want opened again\nlog: %s", r, ok, w.logged())
	}
	failed, err := w.store.FailedRolls(context.Background(), rtCode)
	if err != nil || len(failed) != 0 {
		t.Fatalf("FailedRolls = %+v, %v", failed, err)
	}
	if st, _ := w.status(sha); st != "pending" {
		t.Fatalf("status = %q, want pending", st)
	}
}

// The backoff holds the retry back: a roll that failed just now waits.
func TestAFailedRollWaitsOutItsBackoff(t *testing.T) {
	w := newRtWorld(t)
	sha, _ := w.rtFailedRoll()
	if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE roll_requests SET settled_at = now() WHERE sha = $1`, sha); err != nil {
		t.Fatal(err)
	}
	w.polls(2)
	if r, _ := w.request(sha); r.State != factoryd.RollFailed {
		t.Fatalf("request state %q, want failed within the backoff", r.State)
	}
}
