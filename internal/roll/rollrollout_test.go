package roll_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
)

// rtDeployment is a Deployment of the factory's namespace as the cluster
// reports it: Flux applied it at applied, its newest ReplicaSet became
// available at ready ("" while it still rolls out), its container runs image.
// A zero applied leaves Flux's entry out.
func (w *rtWorld) rtDeployment(name, applied, ready, image string) {
	w.t.Helper()
	progressing := map[string]string{"type": "Progressing", "status": "True", "reason": "ReplicaSetUpdated", "lastUpdateTime": rtApplied}
	if ready != "" {
		progressing["reason"], progressing["lastUpdateTime"] = "NewReplicaSetAvailable", ready
	}
	managed := []map[string]string{{"manager": "kube-controller-manager", "operation": "Update", "time": rtApplied, "subresource": "status"}}
	if applied != "" {
		managed = append(managed, map[string]string{"manager": "kustomize-controller", "operation": "Apply", "time": applied})
	}
	b, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"managedFields": managed},
		"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{{"name": "c", "image": image}}}}},
		"status":   map[string]any{"conditions": []map[string]string{progressing}},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	w.kube.Put("/apis/apps/v1/namespaces/factory/deployments/"+name, string(b))
}

// rtMergedRoll runs a roll to its merge: filed, committed, its pull request
// opened and merged. It answers the roll task, its pull request, and the new
// gateway image's pinned reference.
func (w *rtWorld) rtMergedRoll() (task string, pr int64, ref string) {
	w.t.Helper()
	next := w.pins.with(1, "att-1", "factory-gateway")
	_, task = w.rolled("one", map[string]string{"a.go": "package a\n"}, next)
	if _, err := w.rollCommit(task); err != nil {
		w.t.Fatal(err)
	}
	pr = w.openPull(task)
	branch := "factory/" + task
	if err := w.fj.MergePullRequestAsBot(context.Background(), "sf", "ai-software-factory-code", pr, w.f.Branch(w.f.BotUser+"/ai-software-factory-code", branch), forge.Attribution{}, "roll"); err != nil {
		w.t.Fatal(err)
	}
	return task, pr, rtRegistry + "factory-gateway@" + next["factory-gateway"].digest("factory-gateway")
}

func (w *rtWorld) awaitRollout(task string, pr int64, bound time.Duration) (factoryd.RolloutResult, error) {
	w.t.Helper()
	var res factoryd.RolloutResult
	err := rtActivity(w.t, w.rtRunnerOf("", nil, nil), factoryd.ActivityAwaitRollout, &res, task, pr, bound)
	return res, err
}

const (
	rtApplied = "2026-10-20T10:00:00Z"
	rtReady   = "2026-10-20T10:01:00Z"
)

// A roll is confirmed once every Deployment its merge changed carries the
// new image and has its new ReplicaSet available after Flux applied it.
func TestAwaitRolloutConfirmsWhenEveryChangedDeploymentIsLive(t *testing.T) {
	w := newRtWorld(t)
	task, pr, ref := w.rtMergedRoll()
	w.rtDeployment("factoryd", rtApplied, rtReady, ref)
	w.rtDeployment("factory-gateway", rtApplied, rtReady, ref)
	res, err := w.awaitRollout(task, pr, time.Minute)
	if err != nil || !res.Confirmed || strings.Join(res.Live, ",") != "factory-gateway,factoryd" {
		t.Fatalf("rollout = %+v, %v; want both Deployments live, sorted", res, err)
	}
}

// A Deployment that still rolls out, or runs the old image, leaves the roll
// unconfirmed once the bound has passed: no error, nothing live.
func TestAwaitRolloutEndsUnconfirmedWhenTheBoundPassesFirst(t *testing.T) {
	w := newRtWorld(t)
	task, pr, ref := w.rtMergedRoll()
	w.rtDeployment("factoryd", rtApplied, "", ref)
	w.rtDeployment("factory-gateway", rtApplied, rtReady, rtRegistry+"factory-gateway@"+w.pins["factory-gateway"].digest("factory-gateway"))
	res, err := w.awaitRollout(task, pr, 0)
	if err != nil || res.Confirmed || len(res.Live) != 0 {
		t.Fatalf("rollout = %+v, %v; want unconfirmed", res, err)
	}
}

// A roll whose pull request is not merged confirms nothing.
func TestAwaitRolloutOfAnUnmergedPullRequestConfirmsNothing(t *testing.T) {
	w := newRtWorld(t)
	next := w.pins.with(1, "att-1", "factory-gateway")
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, next)
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	pr := w.openPull(task)
	res, err := w.awaitRollout(task, pr, 0)
	if err != nil || res.Confirmed {
		t.Fatalf("rollout = %+v, %v", res, err)
	}
}

// A Deployment Flux never applied cannot be judged live: past the bound the
// wait fails with the Deployment's name.
func TestAwaitRolloutFailsWhenADeploymentHasNoFluxEntry(t *testing.T) {
	w := newRtWorld(t)
	task, pr, ref := w.rtMergedRoll()
	w.rtDeployment("factoryd", "", rtReady, ref)
	w.rtDeployment("factory-gateway", rtApplied, rtReady, ref)
	_, err := w.awaitRollout(task, pr, 0)
	if err == nil || !strings.Contains(err.Error(), "has no kustomize-controller entry") {
		t.Fatalf("rollout err = %v", err)
	}
}
