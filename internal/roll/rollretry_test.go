package roll_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// rtDeploys puts the factory's three Deployments in the cluster running the
// images of pins, their new ReplicaSets available when live.
func (w *rtWorld) rtDeploys(pins rtPins, live bool) {
	w.t.Helper()
	ref := func(img string) string { return rtRegistry + img + "@" + pins[img].digest(img) }
	ready := ""
	if live {
		ready = rtReady
	}
	for dep, imgs := range map[string][]string{
		"factoryd":        {"factory-gateway", "opencode-worker", "sandbox-base", "ci-runner"},
		"factory-gateway": {"factory-gateway"},
		"fake-provider":   {"fake-provider"},
	} {
		var env []map[string]string
		for _, img := range imgs[1:] {
			env = append(env, map[string]string{"name": "X", "value": ref(img)})
		}
		progressing := map[string]string{"type": "Progressing", "status": "True", "reason": "ReplicaSetUpdated", "lastUpdateTime": rtApplied}
		if ready != "" {
			progressing["reason"], progressing["lastUpdateTime"] = "NewReplicaSetAvailable", ready
		}
		b, err := json.Marshal(map[string]any{
			"metadata": map[string]any{"managedFields": []map[string]string{{"manager": "kustomize-controller", "operation": "Apply", "time": rtApplied}}},
			"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{{"name": "c", "image": ref(imgs[0]), "env": env}}}}},
			"status":   map[string]any{"conditions": []map[string]string{progressing}},
		})
		if err != nil {
			w.t.Fatal(err)
		}
		w.kube.Put("/apis/apps/v1/namespaces/factory/deployments/"+dep, string(b))
	}
}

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

// A retried commit whose images main already pins is judged live only once
// the Deployments run those pins: until then the log says which do not, once,
// and the failed request stays; when they run, it reads skipped and live.
func TestARetriedCommitIsLiveOnlyOnceTheDeploymentsRunItsPins(t *testing.T) {
	w := newRtWorld(t)
	sha, pins := w.rtFailedRoll()
	w.f.Commit(rtCode, "main", "roll "+textutil.ShortSHA(sha)+": by hand\n\nMain CI's push run 99 published", rtManifests(pins, sha))
	w.rtDeploys(w.pins, false)
	w.polls(3)
	if r, _ := w.request(sha); r.State != factoryd.RollFailed {
		t.Fatalf("request state %q, want failed while the Deployments lag\nlog: %s", r.State, w.logged())
	}
	want := "and its earlier roll failed: it is not live yet, because the Deployments factory-gateway, factoryd, fake-provider of the factory namespace do not run main's pinned images"
	if n := strings.Count(w.logged(), "and its earlier roll failed: it is not live yet"); n != 1 || !strings.Contains(w.logged(), "the Deployments ") {
		t.Fatalf("the wait logged %d times: %s (want %q)", n, w.logged(), want)
	}
	w.rtDeploys(pins, true)
	w.polls(2)
	if r, _ := w.request(sha); r.State != factoryd.RollSkipped {
		t.Fatalf("request state %q, want skipped once live\nlog: %s", r.State, w.logged())
	}
	if st, _ := w.status(sha); st != "success" {
		t.Fatalf("status = %q, want success", st)
	}
}
