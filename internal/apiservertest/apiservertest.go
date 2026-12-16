// Package apiservertest gives tests the real Kubernetes API server that
// scripts/pg-test.sh starts, carrying the RBAC and admission policies of
// this checkout's k8s/factoryd.yaml. The server has no node and no
// controller: nothing schedules a pod, binds a claim or finishes a delete.
// Every test package of a run shares it; a test isolates by names of its
// own.
package apiservertest

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// Server is a client on the API server. Admin and Factoryd are directories
// holding a token as a pod's service-account mount does: a cluster
// admin's, and factoryd's service account factory/factoryd's.
type Server struct {
	*kube.InClusterKube
	Admin, Factoryd string
}

// AsAdmin makes the client's next requests the admin's.
func (s Server) AsAdmin() { kube.SaDirForTest(s.Admin) }

// AsFactoryd makes the client's next requests factoryd's.
func (s Server) AsFactoryd() { kube.SaDirForTest(s.Factoryd) }

// Start points the kube client at the server as the admin, applies what
// the tests stand on and waits until both admission policies enforce. A
// run without the server fails the test.
func Start(t *testing.T) Server {
	t.Helper()
	addr, admin := os.Getenv("FACTORYD_TEST_APISERVER"), os.Getenv("FACTORYD_TEST_APISERVER_ADMIN")
	if addr == "" || admin == "" {
		t.Fatal("FACTORYD_TEST_APISERVER not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", host)
	t.Setenv("KUBERNETES_SERVICE_PORT", port)
	old := kube.SaDirForTest(admin)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	kc, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	s := Server{InClusterKube: kc, Admin: admin, Factoryd: t.TempDir()}
	ctx := t.Context()
	for _, obj := range standIns() {
		s.apply(t, obj)
	}
	for _, crd := range []string{"gitrepositories.source.toolkit.fluxcd.io", "kustomizations.kustomize.toolkit.fluxcd.io", "ciliumnetworkpolicies.cilium.io"} {
		s.await(t, "CRD "+crd+" established", func() bool {
			var got struct {
				Status struct {
					Conditions []struct{ Type, Status string }
				}
			}
			_, err := s.Call(ctx, http.MethodGet, "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/"+crd, nil, &got)
			for _, c := range got.Status.Conditions {
				if c.Type == "Established" && c.Status == "True" {
					return err == nil
				}
			}
			return false
		})
	}
	for _, obj := range manifest(t) {
		s.apply(t, obj)
	}
	var token struct{ Status struct{ Token string } }
	if _, err := s.Call(ctx, http.MethodPost, "/api/v1/namespaces/factory/serviceaccounts/factoryd/token", map[string]any{
		"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest", "spec": map[string]any{"expirationSeconds": 3600},
	}, &token); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Factoryd, "token"), []byte(token.Status.Token), 0o600); err != nil {
		t.Fatal(err)
	}

	refusedBy := func(policy string, err error) bool {
		return err != nil && strings.Contains(err.Error(), "ValidatingAdmissionPolicy '"+policy+"'")
	}
	s.await(t, "factoryd-task-namespaces enforcing", func() bool {
		s.AsFactoryd()
		defer s.AsAdmin()
		return refusedBy("factoryd-task-namespaces", s.Create(ctx, "/api/v1/namespaces?dryRun=All", map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "apiservertest-probe"}}))
	})
	s.await(t, "factory-cache-claims enforcing", func() bool {
		return refusedBy("factory-cache-claims", s.Create(ctx, "/api/v1/namespaces/default/persistentvolumeclaims?dryRun=All", kube.CacheClaim("cache-probe", 1)))
	})
	return s
}

// DefaultAccount creates namespace ns's service account default, which
// the ServiceAccount admission plugin requires of a pod there.
func (s Server) DefaultAccount(t *testing.T, ns string) {
	t.Helper()
	s.AsAdmin()
	err := s.Create(t.Context(), "/api/v1/namespaces/"+ns+"/serviceaccounts", map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": "default"}})
	if err != nil && !errors.Is(err, kube.ErrAlreadyExists) {
		t.Fatal(err)
	}
}

func (s Server) await(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("%s: timed out", what)
}

// apply server-side applies obj as the admin.
func (s Server) apply(t *testing.T, obj map[string]any) {
	t.Helper()
	meta := obj["metadata"].(map[string]any)
	group, version, ok := strings.Cut(obj["apiVersion"].(string), "/")
	path := "/apis/" + group + "/" + version
	if !ok {
		path = "/api/" + group
	}
	if ns, ok := meta["namespace"].(string); ok {
		path += "/namespaces/" + ns
	}
	kind := strings.ToLower(obj["kind"].(string))
	switch {
	case strings.HasSuffix(kind, "y"):
		kind = strings.TrimSuffix(kind, "y") + "ies"
	case strings.HasSuffix(kind, "s"):
		kind += "es"
	default:
		kind += "s"
	}
	path += "/" + kind + "/" + meta["name"].(string) + "?fieldManager=apiservertest&force=true"
	if _, err := s.Call(t.Context(), http.MethodPatch, path, obj, nil); err != nil {
		t.Fatalf("apply %s: %v", path, err)
	}
}

// manifest is k8s/factoryd.yaml's RBAC, admission policies and service
// account; its workloads carry no rule a server without nodes enforces.
func manifest(t *testing.T) []map[string]any {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			break
		}
		if filepath.Dir(dir) == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = filepath.Dir(dir)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "k8s", "factoryd.yaml")) // #nosec G304 -- the checkout's own manifest, found from the test's directory
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var obj map[string]any
		if err := dec.Decode(&obj); errors.Is(err, io.EOF) {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		api, _ := obj["apiVersion"].(string)
		if strings.HasPrefix(api, "rbac.authorization.k8s.io/") || strings.HasPrefix(api, "admissionregistration.k8s.io/") || obj["kind"] == "ServiceAccount" {
			out = append(out, obj)
		}
	}
}

// standIns are what the cluster holds beside k8s/factoryd.yaml: its
// namespaces, the RuntimeClass, the cache class and the CRDs of the kinds
// the tests touch. The CRDs require what Flux's and Cilium's require.
// factory-cache's real definition is the infra repository's, which CI here
// cannot read: this one carries its name.
func standIns() []map[string]any {
	ns := func(name string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": name}}
	}
	obj := func(required ...string) map[string]any {
		return map[string]any{"type": "object", "required": required, "x-kubernetes-preserve-unknown-fields": true}
	}
	crd := func(group, version, kind, plural string, spec map[string]any) map[string]any {
		return map[string]any{
			"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
			"metadata": map[string]any{"name": plural + "." + group},
			"spec": map[string]any{
				"group": group, "scope": "Namespaced",
				"names": map[string]any{"kind": kind, "plural": plural, "singular": strings.ToLower(kind), "listKind": kind + "List"},
				"versions": []any{map[string]any{
					"name": version, "served": true, "storage": true,
					"schema": map[string]any{"openAPIV3Schema": map[string]any{
						"type": "object", "required": []any{"spec"},
						"properties": map[string]any{"spec": spec},
					}},
				}},
			},
		}
	}
	gitSpec := obj("interval", "url")
	ksSpec := obj("interval", "prune", "sourceRef")
	ksSpec["properties"] = map[string]any{"sourceRef": obj("kind", "name")}
	cnpSpec := obj()
	delete(cnpSpec, "required")
	cnpSpec["oneOf"] = []any{map[string]any{"required": []any{"endpointSelector"}}, map[string]any{"required": []any{"nodeSelector"}}}
	return []map[string]any{
		ns("factory"), ns("flux-system"),
		{"apiVersion": "node.k8s.io/v1", "kind": "RuntimeClass", "metadata": map[string]any{"name": "gvisor"}, "handler": "runsc"},
		{"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass", "metadata": map[string]any{"name": kube.CacheClass},
			"provisioner": "rancher.io/local-path", "reclaimPolicy": "Retain", "volumeBindingMode": "WaitForFirstConsumer"},
		crd("source.toolkit.fluxcd.io", "v1", "GitRepository", "gitrepositories", gitSpec),
		crd("kustomize.toolkit.fluxcd.io", "v1", "Kustomization", "kustomizations", ksSpec),
		crd("cilium.io", "v2", "CiliumNetworkPolicy", "ciliumnetworkpolicies", cnpSpec),
	}
}
