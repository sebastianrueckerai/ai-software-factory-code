package projects_test

import (
	"strings"
	"testing"
)

const (
	clusterFluxName      = "kustomize.toolkit.fluxcd.io/name"
	clusterFluxNamespace = "kustomize.toolkit.fluxcd.io/namespace"
	clusterStagingURL    = "http://demo-app.demo-staging.svc.cluster.local:8080"
)

// The staging namespace admits on 8080 only the project's smoke runners, by
// the project label of their namespace; production admits none.
func TestStagingAdmitsOnlyTheProjectsSmokeRunners(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	r.register(t)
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

// Registration mirrors the staging namespace's generated secrets into the
// Actions secret STAGING_SECRETS and its Service address into STAGING_URL. A
// second run writes nothing; a value set by hand is mirrored on the next.
func TestStagingSecretsMirrored(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("demo-admin/ADMIN_TOKEN", ""))
	r.register(t)
	value := r.secret(t, "demo-staging", "demo-admin")["ADMIN_TOKEN"]
	if len(value) != 64 || value == r.secret(t, "demo-prod", "demo-admin")["ADMIN_TOKEN"] {
		t.Fatalf("staging %q, prod %q", value, r.secret(t, "demo-prod", "demo-admin")["ADMIN_TOKEN"])
	}
	if got, want := r.forge.ActionSecret("demo-app/demo-app", "STAGING_SECRETS"), "ADMIN_TOKEN='"+value+"'\n"; got != want {
		t.Errorf("STAGING_SECRETS = %q, want %q", got, want)
	}
	if got := r.forge.ActionSecret("demo-app/demo-app", "STAGING_URL"); got != clusterStagingURL {
		t.Errorf("STAGING_URL = %q, want %q", got, clusterStagingURL)
	}
	clusterContains(t, "log", clusterLogs.String(), "project demo-app: actions secrets STAGING_URL, STAGING_SECRETS: created\n")

	clusterLogs.Reset()
	r.register(t)
	clusterContains(t, "log", clusterLogs.String(), "project demo-app: actions secrets STAGING_URL, STAGING_SECRETS: no change\n")
	if n := r.puts("STAGING_SECRETS"); n != 1 {
		t.Errorf("STAGING_SECRETS written %d times after an unchanged run, want 1", n)
	}

	r.putSecret("demo-staging", "demo-admin", "", nil, map[string]string{"ADMIN_TOKEN": "set-by-hand"})
	clusterLogs.Reset()
	r.register(t)
	if got := r.forge.ActionSecret("demo-app/demo-app", "STAGING_SECRETS"); got != "ADMIN_TOKEN='set-by-hand'\n" {
		t.Errorf("STAGING_SECRETS = %q after the hand edit", got)
	}
	clusterContains(t, "log", clusterLogs.String(), "project demo-app: actions secrets STAGING_URL, STAGING_SECRETS: updated\n")
	if n := r.puts("STAGING_SECRETS"); n != 2 {
		t.Errorf("STAGING_SECRETS written %d times, want 2", n)
	}
}
