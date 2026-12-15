package projects_test

import (
	"slices"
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
