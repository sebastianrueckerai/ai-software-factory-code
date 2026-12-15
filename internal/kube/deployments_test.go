package kube_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// Apply brings an object to the one asked by server-side apply and tells
// whether it created, changed or left it: an apply that changes nothing
// keeps the resourceVersion.
func TestAnApplySaysWhetherItCreatedChangedOrLeftTheObject(t *testing.T) {
	s := kubetest.New(t)
	const path = "/api/v1/namespaces/demo/resourcequotas/project"
	k := client(t, s)
	quota := func(pods string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "ResourceQuota", "spec": map[string]any{"hard": map[string]any{"pods": pods}}}
	}
	for i, c := range []struct {
		obj  map[string]any
		want kube.Change
	}{{quota("10"), kube.Created}, {quota("10"), kube.Unchanged}, {quota("20"), kube.Updated}} {
		got, err := k.Apply(context.Background(), path, c.obj)
		if err != nil || got != c.want {
			t.Errorf("apply %d: %q, %v; want %q", i, got, err, c.want)
		}
	}
	if o, _ := s.Object(path); o["spec"].(map[string]any)["hard"].(map[string]any)["pods"] != "20" {
		t.Fatalf("object = %v", o)
	}
	for _, r := range s.Requests() {
		if r.Method == "PATCH" && (r.ContentType != "application/apply-patch+yaml" || r.Query.Encode() != "fieldManager=factoryd&force=true") {
			t.Fatalf("apply sent %q ?%s", r.ContentType, r.Query.Encode())
		}
	}
	s.Fail(kubetest.Status(403, "no"))
	if _, err := k.Apply(context.Background(), path, quota("1")); !errors.Is(err, kube.ErrForbidden) {
		t.Fatalf("a refused read: %v", err)
	}
	s.Fail(nil, kubetest.Status(422, "invalid"))
	if _, err := k.Apply(context.Background(), path, quota("1")); err == nil || !strings.Contains(err.Error(), "status 422") {
		t.Fatalf("a refused apply: %v", err)
	}
}

// RolledOut is kubectl rollout status's test, saying what lags.
func TestADeploymentIsRolledOutWhenEveryReplicaRunsItsNewestSpec(t *testing.T) {
	for name, tc := range map[string]struct {
		d   kube.DeploymentState
		ok  bool
		why string
	}{
		"done":              {kube.DeploymentState{Generation: 3, ObservedGeneration: 3, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}, true, ""},
		"not observed":      {kube.DeploymentState{Generation: 4, ObservedGeneration: 3, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}, false, "observed generation 3 of 4"},
		"new pod not ready": {kube.DeploymentState{Generation: 4, ObservedGeneration: 4, Replicas: 1, StatusReplicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1}, false, "1 old replicas pending termination"},
		"not updated":       {kube.DeploymentState{Generation: 4, ObservedGeneration: 4, Replicas: 2, StatusReplicas: 2, UpdatedReplicas: 1, AvailableReplicas: 2}, false, "1 of 2 replicas updated"},
		"unavailable":       {kube.DeploymentState{Generation: 4, ObservedGeneration: 4, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 0}, false, "0 of 1 updated replicas available"},
		"scaled to zero":    {kube.DeploymentState{Generation: 2, ObservedGeneration: 2}, true, ""},
	} {
		if ok, why := tc.d.RolledOut(); ok != tc.ok || why != tc.why {
			t.Errorf("%s: %v %q, want %v %q", name, ok, why, tc.ok, tc.why)
		}
	}
}

// Deployments lists a namespace's Deployments with their rollout state,
// spec.replicas read as 1 when unset, the images in spec order.
func TestDeploymentsReadTheirRolloutState(t *testing.T) {
	s := kubetest.New(t)
	image := "git.aisoftwarefactory.world/sf/demo-app@sha256:" + strings.Repeat("a", 64)
	s.Put("/apis/apps/v1/namespaces/demo-staging/deployments/demo-app", `{"metadata":{"generation":5},
		"spec":{"replicas":2,"template":{"spec":{"containers":[{"image":"`+image+`"},{"image":"side:1"}]}}},
		"status":{"observedGeneration":5,"replicas":3,"updatedReplicas":2,"availableReplicas":2}}`)
	s.Put("/apis/apps/v1/namespaces/demo-staging/deployments/one", `{"metadata":{"generation":1},"spec":{},"status":{}}`)
	s.Put("/apis/apps/v1/namespaces/other/deployments/x", `{"spec":{}}`)
	k := client(t, s)
	got, err := k.Deployments(context.Background(), "demo-staging")
	want := []kube.DeploymentState{{Name: "demo-app", Generation: 5, ObservedGeneration: 5, Replicas: 2, StatusReplicas: 3, UpdatedReplicas: 2, AvailableReplicas: 2,
		Images: []string{image, "side:1"}}, {Name: "one", Generation: 1, Replicas: 1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Deployments = %+v, %v; want %+v", got, err, want)
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.Deployments(context.Background(), "demo-staging"); err == nil {
		t.Fatal("a failed list answered deployments")
	}
}
