package kube_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const kustomizations = "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"

// KustomizationState reads the Ready condition's status and message and the
// last applied revision. A Kustomization that applied once keeps its
// revision while it fails, and a missing one is ErrNotFound.
func TestAKustomizationsStateIsItsReadyConditionAndRevision(t *testing.T) {
	s := kubetest.New(t)
	for ns, obj := range map[string]string{
		"ready": `{"status":{"conditions":[{"type":"Ready","status":"True","reason":"ReconciliationSucceeded",
			"message":"Applied revision: deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456"}],
			"lastAppliedRevision":"deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456"}}`,
		"broken": `{"status":{"conditions":[{"type":"Ready","status":"False","reason":"ReconciliationFailed",
			"message":"Secret/broken/db dry-run failed: secrets \"db\" not found"}],
			"lastAppliedRevision":"deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456",
			"lastAttemptedRevision":"deploy@sha1:0d805847b1c58eed2c5524a91e5c009f895ffdc0"}}`,
		"missing": `{"status":{"conditions":[{"type":"Reconciling","status":"True","message":"Fetching manifests"},
			{"type":"Ready","status":"False","reason":"ArtifactFailed",
			"message":"kustomization path not found: stat /tmp/kustomization-103304189/deploy/staging: no such file or directory"}]}}`,
		"progressing": `{"status":{"conditions":[{"type":"Ready","status":"Unknown","message":"Reconciliation in progress"}]}}`,
		"new":         `{}`,
	} {
		s.Put(kustomizations+ns+"/kustomizations/app", obj)
	}
	k := client(t, s)
	for ns, want := range map[string]kube.FluxState{
		"ready": {Ready: "True", Message: "Applied revision: deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456",
			Applied: "deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456"},
		"broken": {Ready: "False", Message: `Secret/broken/db dry-run failed: secrets "db" not found`,
			Applied: "deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456"},
		"missing":     {Ready: "False", Message: "kustomization path not found: stat /tmp/kustomization-103304189/deploy/staging: no such file or directory"},
		"progressing": {Ready: "Unknown", Message: "Reconciliation in progress"},
		"new":         {},
	} {
		got, err := k.KustomizationState(context.Background(), ns, "app")
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v; want %+v", ns, got, err, want)
		}
	}
	if _, err := k.KustomizationState(context.Background(), "gone", "app"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a missing Kustomization: %v, want ErrNotFound", err)
	}
}

// SuspendKustomization is one server-side apply of spec.suspend, with no
// read first; a refused patch is ErrForbidden.
func TestSuspendingAKustomizationIsOneApplyOfItsSuspend(t *testing.T) {
	s := kubetest.New(t)
	const path = kustomizations + "flux-system/kustomizations/factory"
	s.Put(path, `{"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"Kustomization","spec":{"interval":"10m","path":"./k8s"}}`)
	k := client(t, s)
	for _, suspend := range []bool{true, false} {
		before := len(s.Requests())
		if err := k.SuspendKustomization(context.Background(), "flux-system", "factory", suspend); err != nil {
			t.Fatalf("suspend %v: %v", suspend, err)
		}
		reqs := s.Requests()[before:]
		if len(reqs) != 1 || reqs[0].Method != "PATCH" || reqs[0].Query.Get("fieldManager") != "factoryd" || reqs[0].Query.Get("force") != "true" {
			t.Fatalf("suspend %v sent %+v, want one apply", suspend, reqs)
		}
		var body map[string]any
		if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
			"metadata": map[string]any{"name": "factory", "namespace": "flux-system"}, "spec": map[string]any{"suspend": suspend}}
		if !reflect.DeepEqual(body, want) {
			t.Fatalf("suspend %v sent %v, want %v", suspend, body, want)
		}
		o, _ := s.Object(path)
		if spec := o["spec"].(map[string]any); spec["suspend"] != suspend || spec["path"] != "./k8s" {
			t.Fatalf("spec after suspend %v: %v", suspend, spec)
		}
	}
	s.Fail(kubetest.Status(403, `{"kind":"Status","reason":"Forbidden"}`))
	if err := k.SuspendKustomization(context.Background(), "flux-system", "factory", true); !errors.Is(err, kube.ErrForbidden) {
		t.Fatalf("a refused patch: %v, want ErrForbidden", err)
	}
}

// FluxRollouts lists every Kustomization with the Deployments its inventory
// holds, a project environment's scoped to its namespace, and every
// HelmRelease with Flux's Ready message. Each rollout starts and settles by Flux's own
// reconcile and Ready times, and an Object Flux never Applied has none.
func TestFluxRolloutsStartAndSettleByFluxsOwnTimes(t *testing.T) {
	s := kubetest.New(t)
	const ks = "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"
	s.Put(ks+"flux-system/kustomizations/factory", `{"spec":{"interval":"10m"},
		"status":{"history":[{"firstReconciled":"2026-10-15T11:00:37Z","lastReconciled":"2026-10-15T11:00:37Z"}],
		"inventory":{"entries":[{"id":"factory_factoryd_apps_Deployment","v":"v1"}]}}}`)
	s.Put(ks+"flux-system/kustomizations/platform", `{"spec":{"interval":"10m"},
		"status":{"history":[{"firstReconciled":"2026-10-15T10:49:30Z","lastReconciled":"2026-10-15T11:00:39Z"},
		{"firstReconciled":"2026-10-15T10:35:53Z","lastReconciled":"2026-10-15T10:45:25Z"}],
		"inventory":{"entries":[{"id":"platform_sf-cluster_postgresql.cnpg.io_Cluster","v":"v1"},{"id":"other_factoryd_apps_Deployment","v":"v1"}]}}}`)
	s.Put(ks+"flux-system/kustomizations/reverted", `{"spec":{"interval":"10m0s"},
		"status":{"history":[{"firstReconciled":"2026-10-14T08:00:00Z","lastReconciled":"2026-10-15T11:00:00Z"},
		{"firstReconciled":"2026-10-15T10:20:00Z","lastReconciled":"2026-10-15T10:41:00Z"}]}}`)
	s.Put(ks+"flux-system/kustomizations/fresh", `{}`)
	s.Put(ks+"demo-staging/kustomizations/demo-app", `{"metadata":{"labels":{"`+kube.ProjectLabel+`":"demo-app"}},"spec":{"interval":"1m"},
		"status":{"history":[{"firstReconciled":"2026-10-15T10:58:00Z","lastReconciled":"2026-10-15T11:02:00Z"}]}}`)
	const hr = "/apis/helm.toolkit.fluxcd.io/v2/namespaces/"
	s.Put(hr+"platform/helmreleases/signoz", `{"metadata":{"generation":3},
		"status":{"conditions":[{"type":"Released","status":"True","observedGeneration":3,"lastTransitionTime":"2026-10-15T10:50:01Z"},
		{"type":"Ready","status":"True","observedGeneration":3,"lastTransitionTime":"2026-10-15T10:50:04Z"}],
		"history":[{"lastDeployed":"2026-10-15T10:49:31Z"},{"lastDeployed":"2026-10-15T10:36:13Z"}]}}`)
	s.Put(hr+"platform/helmreleases/upgrading", `{"metadata":{"generation":5},
		"status":{"conditions":[{"type":"Ready","status":"Unknown","observedGeneration":5,"lastTransitionTime":"2026-10-15T11:01:00Z",
		"message":"Running 'upgrade' action with timeout of 5m0s"}],"history":[{"lastDeployed":"2026-10-15T11:00:58Z"}]}}`)
	s.Put(hr+"platform/helmreleases/inflight", `{"metadata":{"generation":7},
		"status":{"conditions":[{"type":"Ready","status":"Unknown","observedGeneration":7,"lastTransitionTime":"2026-12-03T16:58:58Z",
		"message":"Running 'upgrade' action with timeout of 5m0s"}],"history":[{"lastDeployed":"2026-11-24T01:32:37Z"}]}}`)
	s.Put(hr+"platform/helmreleases/stale", `{"metadata":{"generation":2},
		"status":{"conditions":[{"type":"Ready","status":"Unknown","observedGeneration":2,"lastTransitionTime":"2026-10-15T10:00:00Z"}],
		"history":[{"lastDeployed":"2026-10-15T10:30:00Z"}]}}`)
	s.Put(hr+"platform/helmreleases/unobserved", `{"metadata":{"generation":6},
		"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":5,"lastTransitionTime":"2026-10-15T10:20:00Z"}],
		"history":[{"lastDeployed":"2026-10-15T10:19:00Z"}]}}`)
	s.Put(hr+"forgejo/helmreleases/failed", `{"metadata":{"generation":2},
		"status":{"conditions":[{"type":"Ready","status":"False","observedGeneration":2,"lastTransitionTime":"2026-10-15T10:47:10Z"}],
		"history":[{"lastDeployed":"2026-10-15T10:42:10Z"}]}}`)
	s.Put(hr+"forgejo/helmreleases/quick", `{"metadata":{"generation":1},
		"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":1,"lastTransitionTime":"2026-10-15T10:59:59Z"}],
		"history":[{"lastDeployed":"2026-10-15T11:00:01Z"}]}}`)
	s.Put(hr+"forgejo/helmreleases/new", `{"metadata":{"generation":1}}`)
	k := client(t, s)
	got, err := k.FluxRollouts(context.Background())
	want := []kube.Rollout{
		{Kind: "Kustomization", Namespace: "demo-staging", Name: "demo-app", Scope: "demo-staging",
			Applied: at("2026-10-15T10:58:00Z"), Settled: at("2026-10-15T10:58:00Z")},
		{Kind: "Kustomization", Namespace: "flux-system", Name: "factory", Applied: at("2026-10-15T11:00:37Z"), Settled: at("2026-10-15T11:00:37Z"),
			Deployments: []string{"factory/factoryd"}},
		{Kind: "Kustomization", Namespace: "flux-system", Name: "fresh"},
		{Kind: "Kustomization", Namespace: "flux-system", Name: "platform", Applied: at("2026-10-15T10:49:30Z"), Settled: at("2026-10-15T10:49:30Z"),
			Deployments: []string{"other/factoryd"}},
		{Kind: "Kustomization", Namespace: "flux-system", Name: "reverted", Applied: at("2026-10-15T10:41:00Z"), Settled: at("2026-10-15T10:51:00Z")},
		{Kind: "HelmRelease", Namespace: "forgejo", Name: "failed", Applied: at("2026-10-15T10:42:10Z"), Settled: at("2026-10-15T10:47:10Z")},
		{Kind: "HelmRelease", Namespace: "forgejo", Name: "new"},
		{Kind: "HelmRelease", Namespace: "forgejo", Name: "quick", Applied: at("2026-10-15T11:00:01Z"), Settled: at("2026-10-15T11:00:01Z"), Ready: true},
		{Kind: "HelmRelease", Namespace: "platform", Name: "inflight", Applied: at("2026-12-03T16:58:58Z"),
			Message: "Running 'upgrade' action with timeout of 5m0s"},
		{Kind: "HelmRelease", Namespace: "platform", Name: "signoz", Applied: at("2026-10-15T10:49:31Z"), Settled: at("2026-10-15T10:50:04Z"), Ready: true},
		{Kind: "HelmRelease", Namespace: "platform", Name: "stale", Applied: at("2026-10-15T10:30:00Z")},
		{Kind: "HelmRelease", Namespace: "platform", Name: "unobserved", Applied: at("2026-10-15T10:19:00Z")},
		{Kind: "HelmRelease", Namespace: "platform", Name: "upgrading", Applied: at("2026-10-15T11:01:00Z"),
			Message: "Running 'upgrade' action with timeout of 5m0s"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("FluxRollouts = %+v, %v\nwant %+v", got, err, want)
	}
	for _, r := range s.Requests() {
		if len(r.Query) != 0 {
			t.Errorf("%s read with %v, want every object", r.Path, r.Query)
		}
	}
	for i := range 2 {
		faults := make([]kubetest.Fault, i+1)
		faults[i] = kubetest.Status(500, "down")
		s.Fail(faults...)
		if _, err := k.FluxRollouts(context.Background()); err == nil {
			t.Errorf("read %d failed, rollouts answered", i+1)
		}
	}
}
