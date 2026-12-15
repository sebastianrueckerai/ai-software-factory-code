package kube_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/apiservertest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// apiServer is the shared API server with what the cache tests do on it.
type apiServer struct{ apiservertest.Server }

// taskNamespace is a namespace factoryd makes as for a session, with its
// RoleBinding, its default service account and the cache claim; the admin
// deletes it at the end.
func (c apiServer) taskNamespace(t *testing.T, ns, claim string) {
	t.Helper()
	ctx := context.Background()
	c.AsFactoryd()
	defer c.AsAdmin()
	if err := c.CreateNamespace(ctx, ns, map[string]string{"factory.ai/task": "t113", "pod-security.kubernetes.io/enforce": "restricted"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.AsAdmin()
		c.DeleteNamespace(context.Background(), ns)
	})
	if err := c.Create(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+ns+"/rolebindings", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "factoryd"},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "factoryd-task"},
		"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": "factory"}},
	}); err != nil {
		t.Fatal(err)
	}
	c.DefaultAccount(t, ns)
	c.AsFactoryd()
	if err := kube.RetryForbidden(ctx, func() error {
		return c.Create(ctx, "/api/v1/namespaces/"+ns+"/persistentvolumeclaims", kube.CacheClaim(claim, policy.DefaultCacheGiB))
	}); err != nil {
		t.Fatalf("factoryd's cache claim in %s: %v", ns, err)
	}
}

// volume creates, as the admin, volume name of class for the claim
// namespace/claim and sets its phase, as the provisioner and the volume
// controller would.
func (c apiServer) volume(t *testing.T, name, class, namespace, claim, phase string) {
	t.Helper()
	c.AsAdmin()
	if err := c.Create(context.Background(), "/api/v1/persistentvolumes", map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolume", "metadata": map[string]any{"name": name},
		"spec": map[string]any{"storageClassName": class, "capacity": map[string]any{"storage": "1Gi"},
			"accessModes": []any{"ReadWriteOnce"}, "persistentVolumeReclaimPolicy": "Retain",
			"hostPath": map[string]any{"path": "/tmp/" + name},
			"claimRef": map[string]any{"namespace": namespace, "name": claim, "uid": "00000000-0000-0000-0000-000000000000"}},
	}); err != nil {
		t.Fatal(err)
	}
	c.phase(t, name, phase)
}

// phase sets volume name's phase through the status subresource, as the
// admin.
func (c apiServer) phase(t *testing.T, name, phase string) {
	t.Helper()
	c.AsAdmin()
	if _, err := c.Call(context.Background(), http.MethodPatch, "/api/v1/persistentvolumes/"+name+"/status?fieldManager=volume-controller&force=true", map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolume", "metadata": map[string]any{"name": name}, "status": map[string]any{"phase": phase},
	}, nil); err != nil {
		t.Fatal(err)
	}
}

// claimedVolumes are the volumes whose claim lives in namespace, but for
// those being deleted.
func (c apiServer) claimedVolumes(t *testing.T, namespace string) []kube.PersistentVolume {
	t.Helper()
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string `json:"name"`
				DeletionTimestamp string `json:"deletionTimestamp"`
			} `json:"metadata"`
			Spec struct {
				StorageClassName string `json:"storageClassName"`
				ClaimRef         struct {
					Namespace string `json:"namespace"`
				} `json:"claimRef"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if _, err := c.Call(context.Background(), http.MethodGet, "/api/v1/persistentvolumes", nil, &list); err != nil {
		t.Fatal(err)
	}
	var out []kube.PersistentVolume
	for _, it := range list.Items {
		if it.Spec.ClaimRef.Namespace == namespace && it.Metadata.DeletionTimestamp == "" {
			out = append(out, kube.PersistentVolume{Name: it.Metadata.Name, StorageClass: it.Spec.StorageClassName, Phase: it.Status.Phase})
		}
	}
	return out
}

func testRun() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Runs the cache claim and the sweep of released cache volumes as factoryd's service account
// against the RBAC and admission policies of k8s/factoryd.yaml, then tries what they must refuse.
func TestCacheRightsOnAnAPIServer(t *testing.T) {
	c := apiServer{apiservertest.Start(t)}
	ctx := context.Background()
	run := testRun()
	ns, plain := "factory-agents-t113-"+run, "t113-plain-"+run
	claim, cache, static := "cache-t113-"+run, "t113-cache-"+run, "t113-static-"+run
	t.Cleanup(func() {
		c.AsAdmin()
		c.DeleteNamespace(context.Background(), plain)
	})
	refused := func(name string, err error) {
		t.Helper()
		// an expression that fails to evaluate refuses too, but by a policy bug
		if err == nil || strings.Contains(err.Error(), "fails to evaluate") ||
			!(errors.Is(err, kube.ErrForbidden) || strings.Contains(err.Error(), "ValidatingAdmissionPolicy 'factory")) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}

	c.taskNamespace(t, ns, claim)
	claims := "/api/v1/namespaces/" + ns + "/persistentvolumeclaims"
	c.AsFactoryd()
	refused("factoryd: a claim not named cache-*", c.Create(ctx, claims, kube.CacheClaim("other", policy.DefaultCacheGiB)))
	other := kube.CacheClaim("cache-other", policy.DefaultCacheGiB)
	other["spec"].(map[string]any)["storageClassName"] = "local-path"
	refused("factoryd: a cache claim of another class", c.Create(ctx, claims, other))
	for field, value := range map[string]any{
		"volumeName":    "pvc-somebody-elses",
		"selector":      map[string]any{"matchLabels": map[string]any{"a": "b"}},
		"dataSource":    map[string]any{"kind": "PersistentVolumeClaim", "name": claim},
		"dataSourceRef": map[string]any{"kind": "PersistentVolumeClaim", "name": claim},
	} {
		pinned := kube.CacheClaim("cache-pinned-"+strings.ToLower(field), policy.DefaultCacheGiB)
		pinned["spec"].(map[string]any)[field] = value
		refused("factoryd: a cache claim with "+field, c.Create(ctx, claims, pinned))
	}

	// anyone else, in factoryd's namespaces or their own (review-task113 I1)
	c.AsAdmin()
	refused("admin: a factory-cache claim in a factory-agents namespace", c.Create(ctx, claims, kube.CacheClaim("cache-ci-ai-software-factory-code", policy.DefaultCacheGiB)))
	if err := c.CreateNamespace(ctx, plain, map[string]string{"pod-security.kubernetes.io/enforce": "restricted"}); err != nil {
		t.Fatal(err)
	}
	plainClaims := "/api/v1/namespaces/" + plain + "/persistentvolumeclaims"
	refused("admin: a factory-cache claim in its own namespace", c.Create(ctx, plainClaims, kube.CacheClaim("cache-ci-ai-software-factory-code", policy.DefaultCacheGiB)))
	beta := kube.CacheClaim("cache-beta", policy.DefaultCacheGiB)
	delete(beta["spec"].(map[string]any), "storageClassName")
	beta["metadata"].(map[string]any)["annotations"] = map[string]any{"volume.beta.kubernetes.io/storage-class": "factory-cache"}
	refused("admin: a factory-cache claim by the beta annotation", c.Create(ctx, plainClaims, beta))
	local := kube.CacheClaim("data", policy.DefaultCacheGiB)
	local["spec"].(map[string]any)["storageClassName"] = "local-path"
	if err := c.Create(ctx, plainClaims, local); err != nil {
		t.Errorf("admin: a local-path claim: %v, want admitted", err)
	}

	// the sweep: a bound cache volume stays, a released one goes, and a
	// released volume of another class stays
	c.volume(t, cache, kube.CacheClass, ns, claim, "Bound")
	c.volume(t, static, "local-path", plain, "gone", "Released")
	c.AsFactoryd()
	refused("factoryd: delete a bound cache volume", c.DeletePersistentVolume(ctx, cache))
	if err := c.DeleteNamespace(ctx, ns); err != nil {
		t.Fatal(err)
	}
	c.phase(t, cache, "Released")
	c.AsFactoryd()
	refused("factoryd: delete a released volume of another class", c.DeletePersistentVolume(ctx, static))
	kube.DeleteReleasedCaches(ctx, c)
	c.AsAdmin()
	if pvs := c.claimedVolumes(t, ns); len(pvs) != 0 {
		t.Errorf("volumes of %s after the sweep: %+v, want the released cache volume deleted", ns, pvs)
	}
	if !slices.ContainsFunc(c.claimedVolumes(t, plain), func(pv kube.PersistentVolume) bool { return pv.Name == static }) {
		t.Error("the sweep deleted another class's volume")
	}
}

// limitsPodSpec is an otherwise-compliant task pod (gVisor, no automounted
// token, non-root): the resources on its container, and on its init
// container when withInit, are the only thing each case varies.
func limitsPodSpec(mainLimits, initLimits map[string]any, withInit bool) map[string]any {
	restricted := map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}}
	main := map[string]any{"name": "main", "image": "busybox:1.37", "command": []any{"sh", "-c", "true"}, "securityContext": restricted}
	if mainLimits != nil {
		main["resources"] = map[string]any{"limits": mainLimits}
	}
	spec := map[string]any{
		"restartPolicy":                "Never",
		"runtimeClassName":             "gvisor",
		"automountServiceAccountToken": false,
		"securityContext": map[string]any{
			"runAsNonRoot": true, "runAsUser": 1000, "runAsGroup": 1000,
			"seccompProfile": map[string]any{"type": "RuntimeDefault"},
		},
		"containers": []any{main},
	}
	if withInit {
		ic := map[string]any{"name": "init", "image": "busybox:1.37", "command": []any{"sh", "-c", "true"}, "securityContext": restricted}
		if initLimits != nil {
			ic["resources"] = map[string]any{"limits": initLimits}
		}
		spec["initContainers"] = []any{ic}
	}
	return map[string]any{"spec": spec}
}

// factoryd-task-namespaces refuses a task pod whose container or init container carries no
// cpu and memory limits, even in a namespace with no LimitRange to default them. A namespace
// with one would mask the rule, as the LimitRange sets limits before this policy runs.
func TestTaskPodWithoutLimitsRefused(t *testing.T) {
	c := apiServer{apiservertest.Start(t)}
	run := testRun()
	ns := "factory-agents-t131-" + run
	c.taskNamespace(t, ns, "cache-t131-"+run)
	c.AsFactoryd()
	const refusedMsg = "every container and initContainer of a task pod must set cpu and memory limits"
	refusedWith := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), refusedMsg) {
			t.Errorf("%s: %v, want refused with %q", name, err, refusedMsg)
		}
	}

	cases := []struct {
		name                   string
		mainLimits, initLimits map[string]any
		withInit               bool
		refused                bool
	}{
		{"no limits at all", nil, nil, false, true},
		{"limits on the container, none on its init container",
			map[string]any{"cpu": "500m", "memory": "512Mi"}, nil, true, true},
		{"cpu only, on both", map[string]any{"cpu": "500m"}, map[string]any{"cpu": "500m"}, true, true},
		{"cpu and memory on both",
			map[string]any{"cpu": "500m", "memory": "512Mi"}, map[string]any{"cpu": "500m", "memory": "512Mi"}, true, false},
	}
	for i, tc := range cases {
		name := "limits-" + strconv.Itoa(i) + "-" + run
		err := c.CreatePod(context.Background(), ns, name, limitsPodSpec(tc.mainLimits, tc.initLimits, tc.withInit))
		if tc.refused {
			refusedWith(tc.name, err)
			continue
		}
		if err != nil {
			t.Errorf("%s: %v, want admitted", tc.name, err)
			continue
		}
		c.AsAdmin()
		if err := c.DeletePod(context.Background(), ns, name); err != nil {
			t.Errorf("%s: cleanup: %v", tc.name, err)
		}
		c.AsFactoryd()
	}
}
