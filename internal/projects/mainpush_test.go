package projects_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A new project's first push to main makes deploy through the project's
// reconcile; later pushes, and repositories of no factory project, do
// nothing.
func TestMainPushedMakesDeploy(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	r.register(t)
	if b := r.forge.Branches("demo-app/demo-app"); len(b) != 0 {
		t.Fatalf("branches %v before the first push", b)
	}
	clusterContains(t, "registration log", clusterLogs.String(), "project demo-app: branch deploy: waiting: main has no commit yet")

	r.forge.Commit("demo-app/demo-app", "main", "first", map[string]string{"README.md": "demo\n"})
	clusterLogs.Reset()
	if err := r.reg.MainPushed(t.Context(), "demo-app/demo-app"); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "log", clusterLogs.String(), "project demo-app: main pushed, no deploy branch yet: reconcile\n",
		"project demo-app: branch deploy: created\n", "project demo-app: protection deploy: created\n")
	if b := r.forge.Branches("demo-app/demo-app"); !slices.Contains(b, "deploy") {
		t.Errorf("branches %v lack deploy", b)
	}

	// later pushes and foreign repositories change nothing
	clusterLogs.Reset()
	for _, repo := range []string{"demo-app/demo-app", "Demo-App/Demo-App", "other/other"} {
		if err := r.reg.MainPushed(t.Context(), repo); err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
	}
	if got := clusterLogs.String(); got != "" {
		t.Errorf("a later push logged:\n%s", got)
	}
	if err := r.reg.MainPushed(t.Context(), "not a repository"); err == nil {
		t.Error("a malformed repository name was accepted")
	}
}

// A push to a project's main starts its push-main routines, by the
// repository's name in any case, and for a seed project too; a repository of
// no project starts none. A refused start is the push's error.
func TestMainPushedStartsTheProjectsRoutines(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	var mu sync.Mutex
	var started []string
	var refuse error
	r.reg.PushRoutines = func(_ context.Context, project string) error {
		mu.Lock()
		defer mu.Unlock()
		started = append(started, project)
		return refuse
	}
	// the seed project's file is in the tree; its row comes with the reconcile
	for _, repo := range []string{"sf/AI-Software-Factory-Code", "other/other"} {
		if err := r.reg.MainPushed(t.Context(), repo); err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
	}
	if !slices.Equal(started, []string{"ai-software-factory-code"}) {
		t.Fatalf("routines of %v started, want the seed project's alone", started)
	}
	if strings.Contains(clusterLogs.String(), "main pushed") {
		t.Errorf("a seed project was reconciled:\n%s", clusterLogs.String())
	}

	refuse = context.DeadlineExceeded
	if err := r.reg.MainPushed(t.Context(), "sf/ai-software-factory-code"); err != context.DeadlineExceeded {
		t.Errorf("err = %v, want the routines' refusal", err)
	}
}

// Forgejo refuses to create a branch its protection covers: a Forgejo
// rebuilt without its git storage keeps deploy's protection but not the
// branch. The reconcile goes on, keeps the protection and says so.
func TestReconcileGoesOnWhenDeployProtectionRefusesTheBranch(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	r.register(t)
	r.forge.Commit("demo-app/demo-app", "main", "first", map[string]string{"README.md": "demo\n"})
	if err := r.reg.MainPushed(t.Context(), "demo-app/demo-app"); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodDelete, r.forge.URL+"/api/v1/repos/demo-app/demo-app/branches/deploy", nil)
	req.Header.Set("Authorization", "token "+projectsToken)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting deploy: %v %v", resp, err)
	}
	r.reg.HostKey = func(context.Context) (string, error) { return "host-key", nil }
	r.forge.Fail("POST /api/v1/repos/demo-app/demo-app/branches", 403, `{"message":"protected branch"}`)
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), clusterProject(t, r)); err != nil {
		t.Fatalf("Reconcile: %v\n%s", err, clusterLogs.String())
	}
	got := clusterLogs.String()
	clusterContains(t, "log", got, "project demo-app: branch deploy: missing: its protection refuses the create; the next roll starts it\n",
		"project demo-app: protection deploy: no change\n", "project demo-app: actions secret FACTORY_SSH_HOST_KEY: created\n")
	if v := r.forge.ActionSecret("demo-app/demo-app", "FACTORY_SSH_HOST_KEY"); v != "host-key" {
		t.Errorf("FACTORY_SSH_HOST_KEY = %q", v)
	}
}

// A host key that changed in the cluster reaches FACTORY_SSH_HOST_KEY on
// the next reconcile; one that did not writes nothing.
func TestReconcileUpdatesTheSSHHostKey(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	key := "key-one"
	r.reg.HostKey = func(context.Context) (string, error) { return key, nil }
	p := r.register(t)
	if got := r.forge.ActionSecret("demo-app/demo-app", "FACTORY_SSH_HOST_KEY"); got != "key-one" {
		t.Fatalf("FACTORY_SSH_HOST_KEY = %q", got)
	}
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), clusterProject(t, r)); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "log", clusterLogs.String(), "actions secret FACTORY_SSH_HOST_KEY: no change\n")
	key = "key-two"
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "log", clusterLogs.String(), "actions secret FACTORY_SSH_HOST_KEY: updated\n")
	if got := r.forge.ActionSecret("demo-app/demo-app", "FACTORY_SSH_HOST_KEY"); got != "key-two" {
		t.Errorf("FACTORY_SSH_HOST_KEY = %q after the rotation", got)
	}
}
