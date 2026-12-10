package projects_test

import (
	"strings"
	"testing"
	"time"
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

// The smoke test sources STAGING_SECRETS as shell: a value is quoted, and a
// key that is no shell name gets a comment line, its generated value kept
// out of the secret and the log.
func TestStagingSecretsQuoted(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("demo-admin/ADMIN_TOKEN, demo-db/db-password", ""))
	r.putSecret("demo-staging", "demo-admin", "", nil, map[string]string{"ADMIN_TOKEN": "it's $x"})
	r.register(t)
	got := r.forge.ActionSecret("demo-app/demo-app", "STAGING_SECRETS")
	if want := "ADMIN_TOKEN='it'\\''s $x'\n# demo-db/db-password: db-password is not a shell variable name\n"; got != want {
		t.Errorf("STAGING_SECRETS = %q, want %q", got, want)
	}
	db := r.secret(t, "demo-staging", "demo-db")["db-password"]
	if len(db) != 64 || strings.Contains(got, db) || strings.Contains(clusterLogs.String(), db) {
		t.Errorf("generated %q leaked into the secret or the log", db)
	}
}

// Forgejo refuses an empty Actions secret, so a project without secrets
// gets a comment line, written once.
func TestStagingSecretsWithoutSecrets(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	r.register(t)
	r.register(t)
	if got, want := r.forge.ActionSecret("demo-app/demo-app", "STAGING_SECRETS"), "# projects/demo-app.yaml names no secrets\n"; got != want {
		t.Errorf("STAGING_SECRETS = %q, want %q", got, want)
	}
	if n := r.puts("STAGING_SECRETS"); n != 1 {
		t.Errorf("STAGING_SECRETS written %d times, want 1", n)
	}
}

// STAGING_SECRETS takes every key of each Opaque Secret Flux applied for the
// project's staging Kustomization, and no other Secret. The poll writes it
// once the project is ready, without a reconcile.
func TestStagingSecretsTakeFluxSecrets(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("demo-db/DB_PASSWORD", ""))
	flux := map[string]string{clusterFluxName: "demo-app", clusterFluxNamespace: "demo-staging"}
	r.putSecret("demo-staging", "admin-token", "Opaque", flux, map[string]string{"ADMIN_TOKEN": "y", "bad-key": "z"})
	r.putSecret("demo-staging", "registry", "kubernetes.io/dockerconfigjson", flux, map[string]string{"REGISTRY_AUTH": "r"})
	r.putSecret("demo-staging", "by-hand", "Opaque", nil, map[string]string{"BY_HAND": "h"})
	r.putSecret("demo-staging", "other", "Opaque", map[string]string{clusterFluxName: "other", clusterFluxNamespace: "demo-staging"}, map[string]string{"OTHER": "o"})
	r.register(t)
	db := r.secret(t, "demo-staging", "demo-db")["DB_PASSWORD"]
	want := "DB_PASSWORD='" + db + "'\nADMIN_TOKEN='y'\n# admin-token/bad-key: bad-key is not a shell variable name\n"
	if got := r.forge.ActionSecret("demo-app/demo-app", "STAGING_SECRETS"); got != want {
		t.Fatalf("STAGING_SECRETS = %q, want %q", got, want)
	}

	// once demo-app is ready, a Secret Flux applies later reaches CI by the
	// poll alone, after the loop's first reconcile pass
	r.forge.Commit("demo-app/demo-app", "main", "first", map[string]string{"README.md": "demo\n"})
	if err := r.reg.MainPushed(t.Context(), "demo-app/demo-app"); err != nil {
		t.Fatal(err)
	}
	if clusterProject(t, r).ReadyAt.IsZero() {
		t.Fatal("demo-app is not ready after its first push")
	}
	clusterLogs.Reset()
	r.runLoop(t, func() int64 { return 1 }, time.Hour)
	clusterEventually(t, "the loop's reconcile of demo-app", func() bool {
		return strings.Contains(clusterLogs.String(), "project demo-app: actions secrets STAGING_URL, STAGING_SECRETS: no change\n")
	})
	clusterLogs.Reset()
	r.putSecret("demo-staging", "api-keys", "Opaque", flux, map[string]string{"B_KEY": "b", "A_KEY": "a"})
	want = "DB_PASSWORD='" + db + "'\nADMIN_TOKEN='y'\n# admin-token/bad-key: bad-key is not a shell variable name\nA_KEY='a'\nB_KEY='b'\n"
	clusterEventually(t, "the poll's update line", func() bool {
		return strings.Contains(clusterLogs.String(), "project demo-app: actions secrets STAGING_URL, STAGING_SECRETS: updated\n")
	})
	if got := r.forge.ActionSecret("demo-app/demo-app", "STAGING_SECRETS"); got != want {
		t.Errorf("STAGING_SECRETS = %q, want %q", got, want)
	}
}

// A key the file names comes from the file's entry, once: a Flux Secret of
// the same key adds no second line.
func TestStagingSecretsFileWins(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("demo-admin/ADMIN_TOKEN", ""))
	flux := map[string]string{clusterFluxName: "demo-app", clusterFluxNamespace: "demo-staging"}
	r.putSecret("demo-staging", "admin-token", "Opaque", flux, map[string]string{"ADMIN_TOKEN": "from-flux"})
	r.register(t)
	got := r.forge.ActionSecret("demo-app/demo-app", "STAGING_SECRETS")
	file := r.secret(t, "demo-staging", "demo-admin")["ADMIN_TOKEN"]
	if want := "ADMIN_TOKEN='" + file + "'\n"; got != want || strings.Contains(got, "from-flux") {
		t.Errorf("STAGING_SECRETS = %q, want %q", got, want)
	}
}
