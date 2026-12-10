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
	r := newCluster(t, "cluster", clusterDemoFile("demo-write-token/token", ""))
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

	// each file secret is generated once per namespace, never alike
	st, pr := r.secret(t, "demo-staging", "demo-write-token")["token"], r.secret(t, "demo-prod", "demo-write-token")["token"]
	if len(st) != 64 || len(pr) != 64 || st == pr {
		t.Errorf("generated tokens staging %q, prod %q", st, pr)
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

// A second registration changes no cluster object.
func TestRegistrationObjectsStayPut(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("demo-write-token/token", ""))
	r.register(t)
	before := r.secret(t, "demo-staging", "demo-write-token")["token"]
	r.register(t)
	if got := r.secret(t, "demo-staging", "demo-write-token")["token"]; got != before {
		t.Errorf("generated token %q after the second run, was %q", got, before)
	}
}

// A deploy key or DEPLOY_KEY that went missing is made anew, both halves.
func TestDeployKeyHeals(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	p := r.register(t)
	repo := r.forge.Repo("demo-app/demo-app")
	old := repo.Secrets["DEPLOY_KEY"]
	if len(repo.Keys) != 1 || old == "" {
		t.Fatalf("after registration: keys %v, DEPLOY_KEY %q", repo.Keys, old)
	}
	delete(repo.Secrets, "DEPLOY_KEY")
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "log", clusterLogs.String(), "deploy key: updated")
	if len(repo.Keys) != 1 || repo.Secrets["DEPLOY_KEY"] == "" || repo.Secrets["DEPLOY_KEY"] == old {
		t.Errorf("keys %v, DEPLOY_KEY unchanged: %v", repo.Keys, repo.Secrets["DEPLOY_KEY"] == old)
	}

	// the key without its secret's partner: the public half goes too
	repo.Keys = nil
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "log", clusterLogs.String(), "deploy key: updated")
	if len(repo.Keys) != 1 || repo.Keys[0].Title != "factory-roll" || repo.Keys[0].ReadOnly {
		t.Errorf("keys = %+v", repo.Keys)
	}
}

// A project file's egress hosts are all its namespaces reach outside the
// cluster, on 443 only, by name. The DNS rule gets a visibility rule that
// still allows every lookup.
func TestProjectEgressReachesOnlyTheFilesHosts(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", "egress: [api.example.com, hooks.example.org]\n"))
	r.register(t)
	for _, ns := range []string{"demo-staging", "demo-prod"} {
		spec := r.spec(t, "/apis/cilium.io/v2/namespaces/"+ns+"/ciliumnetworkpolicies/project")
		b, _ := json.Marshal(spec["egress"])
		clusterContains(t, ns+" egress", string(b),
			`{"toFQDNs":[{"matchName":"api.example.com"},{"matchName":"hooks.example.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`,
			`{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchPattern":"*"}]}}]}`)
		if want := "world"; strings.Contains(string(b), want) {
			t.Errorf("%s egress reaches %s: %s", ns, want, b)
		}
	}
}

// A file with namespaces and no environments gets the namespaces' objects
// and no Flux source, secret or Kustomization.
func TestRegistrationWithoutEnvironmentsMakesNoFluxObjects(t *testing.T) {
	file := strings.Replace(clusterDemoFile("", ""), "environments:\n  - {namespace: demo-staging, path: deploy/staging, hostname: demo-staging.example.org}\n  - {namespace: demo-prod, path: deploy/prod}\n", "", 1)
	r := newCluster(t, "cluster", file)
	r.register(t)
	if _, ok := r.kube.Object("/api/v1/namespaces/demo-prod"); !ok {
		t.Error("no namespace demo-prod")
	}
	for _, path := range []string{
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/gitrepositories/demo-app",
		"/api/v1/namespaces/flux-system/secrets/demo-app-git",
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-prod/kustomizations/demo-app",
	} {
		if _, ok := r.kube.Object(path); ok {
			t.Errorf("%s exists", path)
		}
	}
}
