package projects_test

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Registration makes each namespace of the file with its labels, quota,
// limits, deny-by-default network policy, the two role bindings and the
// project's Flux service account, the pull secret with the project's pull
// token, the file's secrets, and in flux-system the git secret, the source
// and one Kustomization per environment.
func TestRegistrationObjects(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	labels := map[string]any{"factory/project": "demo-app"}

	for _, ns := range []string{"demo-staging", "demo-prod"} {
		o, ok := r.kube.Object("/api/v1/namespaces/" + ns)
		if !ok {
			t.Fatalf("no namespace %s", ns)
		}
		if got := o["metadata"].(map[string]any)["labels"]; !reflect.DeepEqual(got, map[string]any{"factory/project": "demo-app", "pod-security.kubernetes.io/enforce": "restricted"}) {
			t.Errorf("%s labels = %v", ns, got)
		}
		if got, want := r.specJSON(t, "/api/v1/namespaces/"+ns+"/resourcequotas/project"),
			`{"hard":{"limits.cpu":"2","limits.memory":"4Gi","requests.cpu":"2","requests.memory":"4Gi","requests.storage":"10Gi"}}`; got != want {
			t.Errorf("%s quota = %s, want %s", ns, got, want)
		}
		if got, want := r.specJSON(t, "/api/v1/namespaces/"+ns+"/limitranges/project"),
			`{"limits":[{"default":{"cpu":"500m","memory":"512Mi"},"defaultRequest":{"cpu":"50m","memory":"64Mi"},"type":"Container"}]}`; got != want {
			t.Errorf("%s limits = %s, want %s", ns, got, want)
		}
		rb, _ := r.kube.Object("/apis/rbac.authorization.k8s.io/v1/namespaces/" + ns + "/rolebindings/factoryd")
		if !reflect.DeepEqual(rb["roleRef"], map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "factoryd-project"}) ||
			!reflect.DeepEqual(rb["subjects"], []any{map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": "factory"}}) {
			t.Errorf("%s factoryd rolebinding = %v", ns, rb)
		}
		flux, _ := r.kube.Object("/apis/rbac.authorization.k8s.io/v1/namespaces/" + ns + "/rolebindings/flux")
		if flux["roleRef"].(map[string]any)["name"] != "factory-project-deployer" ||
			!reflect.DeepEqual(flux["subjects"], []any{map[string]any{"kind": "ServiceAccount", "name": "flux", "namespace": ns}}) {
			t.Errorf("%s flux rolebinding = %v", ns, flux)
		}
		sa, ok := r.kube.Object("/api/v1/namespaces/" + ns + "/serviceaccounts/flux")
		if !ok || !reflect.DeepEqual(sa["metadata"].(map[string]any)["labels"], labels) {
			t.Errorf("%s service account flux = %v", ns, sa)
		}
		if got := r.specJSON(t, "/apis/cilium.io/v2/namespaces/"+ns+"/ciliumnetworkpolicies/project"); got == "" {
			t.Errorf("%s has no network policy", ns)
		}
	}

	// the pull secret holds the project's pull login for the registry host
	for _, ns := range []string{"demo-staging", "demo-prod"} {
		o, _ := r.kube.Object("/api/v1/namespaces/" + ns + "/secrets/forgejo-registry")
		if o["type"] != "kubernetes.io/dockerconfigjson" {
			t.Errorf("%s pull secret type = %v", ns, o["type"])
		}
		raw, _ := base64.StdEncoding.DecodeString(o["data"].(map[string]any)[".dockerconfigjson"].(string))
		var cfg struct {
			Auths map[string]struct{ Username, Password string }
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		if a := cfg.Auths["git.example"]; a.Username != "ci-demo-app" || a.Password == "" || len(cfg.Auths) != 1 {
			t.Errorf("%s pull config = %s", ns, raw)
		}
	}

	// each file secret is generated once per namespace, never alike, and kept
	st, pr := r.secret(t, "demo-staging", "demo-write-token")["token"], r.secret(t, "demo-prod", "demo-write-token")["token"]
	if len(st) != 64 || len(pr) != 64 || st == pr {
		t.Errorf("generated tokens staging %q, prod %q", st, pr)
	}
	r.register(t)
	if got := r.secret(t, "demo-staging", "demo-write-token")["token"]; got != st {
		t.Errorf("generated token %q after a second registration, was %q", got, st)
	}

	git := r.secret(t, "flux-system", "demo-app-git")
	if git["username"] != "factory-projects" || git["password"] == "" {
		t.Errorf("flux git secret = %v", git)
	}
	if got, want := r.specJSON(t, "/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/gitrepositories/demo-app"),
		`{"interval":"1m","ref":{"branch":"deploy"},"secretRef":{"name":"demo-app-git"},"url":"https://git.example/demo-app/demo-app"}`; got != want {
		t.Errorf("git repository = %s, want %s", got, want)
	}
	for ns, path := range map[string]string{"demo-staging": "./deploy/staging", "demo-prod": "./deploy/prod"} {
		want := `{"interval":"1m","path":"` + path + `","prune":true,"serviceAccountName":"flux","sourceRef":{"kind":"GitRepository","name":"demo-app","namespace":"flux-system"},"targetNamespace":"` + ns + `"}`
		if got := r.specJSON(t, "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"+ns+"/kustomizations/demo-app"); got != want {
			t.Errorf("%s kustomization = %s, want %s", ns, got, want)
		}
	}
}

// A project's namespaces reach outside the cluster only the file's egress
// hosts, on 443, by name; the DNS rule allows every lookup. Staging admits on
// 8080 only the project's smoke runners, by the project label of their
// namespace; production admits none.
func TestAProjectsNetworkReachesOnlyItsHostsAndAdmitsOnlyItsSmokeRunners(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile("egress: [api.example.com, hooks.example.org]\n"))
	r.register(t)
	for _, ns := range []string{"demo-staging", "demo-prod"} {
		spec := r.spec(t, "/apis/cilium.io/v2/namespaces/"+ns+"/ciliumnetworkpolicies/project")
		b, _ := json.Marshal(spec["egress"])
		for _, rule := range []string{
			`{"toFQDNs":[{"matchName":"api.example.com"},{"matchName":"hooks.example.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`,
			`{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchPattern":"*"}]}}]}`,
		} {
			if !strings.Contains(string(b), rule) {
				t.Errorf("%s egress lacks %s: %s", ns, rule, b)
			}
		}
		if want := "world"; strings.Contains(string(b), want) {
			t.Errorf("%s egress reaches %s: %s", ns, want, b)
		}
	}
	const rule = `{"fromEndpoints":[{"matchLabels":{"app.kubernetes.io/name":"ci-runner","factory.ai/ci-role":"smoke","k8s:io.cilium.k8s.namespace.labels.factory.ai/ci-project":"demo-app"}}],"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"}]}]}`
	staging := r.specJSON(t, "/apis/cilium.io/v2/namespaces/demo-staging/ciliumnetworkpolicies/project")
	prod := r.specJSON(t, "/apis/cilium.io/v2/namespaces/demo-prod/ciliumnetworkpolicies/project")
	if !strings.Contains(staging, `"ingress":[`) || !strings.HasSuffix(staging, rule+`]}`) {
		t.Errorf("staging ingress does not end in the smoke runners' rule:\n%s", staging)
	}
	if strings.Contains(prod, "ci-runner") {
		t.Errorf("production admits a CI runner:\n%s", prod)
	}
}
