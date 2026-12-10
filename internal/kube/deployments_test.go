package kube_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
		want factoryd.Change
	}{{quota("10"), factoryd.Created}, {quota("10"), factoryd.Unchanged}, {quota("20"), factoryd.Updated}} {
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
	if _, err := k.Apply(context.Background(), path, quota("1")); !errors.Is(err, factoryd.ErrForbidden) {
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
		d   factoryd.DeploymentState
		ok  bool
		why string
	}{
		"done":              {factoryd.DeploymentState{Generation: 3, ObservedGeneration: 3, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}, true, ""},
		"not observed":      {factoryd.DeploymentState{Generation: 4, ObservedGeneration: 3, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}, false, "observed generation 3 of 4"},
		"new pod not ready": {factoryd.DeploymentState{Generation: 4, ObservedGeneration: 4, Replicas: 1, StatusReplicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1}, false, "1 old replicas pending termination"},
		"not updated":       {factoryd.DeploymentState{Generation: 4, ObservedGeneration: 4, Replicas: 2, StatusReplicas: 2, UpdatedReplicas: 1, AvailableReplicas: 2}, false, "1 of 2 replicas updated"},
		"unavailable":       {factoryd.DeploymentState{Generation: 4, ObservedGeneration: 4, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 0}, false, "0 of 1 updated replicas available"},
		"scaled to zero":    {factoryd.DeploymentState{Generation: 2, ObservedGeneration: 2}, true, ""},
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
	want := []factoryd.DeploymentState{{Name: "demo-app", Generation: 5, ObservedGeneration: 5, Replicas: 2, StatusReplicas: 3, UpdatedReplicas: 2, AvailableReplicas: 2,
		Images: []string{image, "side:1"}}, {Name: "one", Generation: 1, Replicas: 1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Deployments = %+v, %v; want %+v", got, err, want)
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.Deployments(context.Background(), "demo-staging"); err == nil {
		t.Fatal("a failed list answered deployments")
	}
}

// Deployment reads one Deployment's managed fields, images and
// conditions as a roll record reads them; ErrNotFound when it is gone.
func TestADeploymentIsReadAsARollRecordReadsIt(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/apis/apps/v1/namespaces/factory/deployments/factoryd", `{"metadata":{"managedFields":[{"manager":"kustomize-controller","time":"2026-10-15T11:00:37Z"}]},
		"spec":{"template":{"spec":{"containers":[{"image":"factory-gateway@sha256:1","env":[{"value":"v"}]}]}}},
		"status":{"conditions":[{"type":"Progressing","status":"True","reason":"NewReplicaSetAvailable","lastUpdateTime":"2026-10-15T11:01:00Z"}]}}`)
	k := client(t, s)
	d, err := k.Deployment(context.Background(), "factory", "factoryd")
	if err != nil || len(d.Metadata.ManagedFields) != 1 || d.Metadata.ManagedFields[0].Manager != "kustomize-controller" ||
		!d.Metadata.ManagedFields[0].Time.Equal(at("2026-10-15T11:00:37Z")) || d.Spec.Template.Spec.Containers[0].Image != "factory-gateway@sha256:1" ||
		d.Status.Conditions[0].Reason != "NewReplicaSetAvailable" {
		t.Fatalf("Deployment = %+v, %v", d, err)
	}
	if _, err := k.Deployment(context.Background(), "factory", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a gone Deployment: %v", err)
	}
}

// PersistentVolumes lists every volume's class and phase; a volume is
// deleted by its name, a gone one ErrNotFound.
func TestPersistentVolumesAreListedAndDeletedByName(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/persistentvolumes/pv-a", `{"spec":{"storageClassName":"`+factoryd.CacheClass+`"},"status":{"phase":"Released"}}`)
	s.Put("/api/v1/persistentvolumes/pv-b", `{"spec":{"storageClassName":"local-path"},"status":{"phase":"Bound"}}`)
	k := client(t, s)
	got, err := k.PersistentVolumes(context.Background())
	want := []factoryd.PersistentVolume{{Name: "pv-a", StorageClass: factoryd.CacheClass, Phase: "Released"}, {Name: "pv-b", StorageClass: "local-path", Phase: "Bound"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("PersistentVolumes = %+v, %v", got, err)
	}
	if err := k.DeletePersistentVolume(context.Background(), "pv-a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Object("/api/v1/persistentvolumes/pv-a"); ok {
		t.Fatal("pv-a is still there")
	}
	if err := k.DeletePersistentVolume(context.Background(), "pv-a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a gone volume: %v", err)
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.PersistentVolumes(context.Background()); err == nil {
		t.Fatal("a failed list answered volumes")
	}
}
