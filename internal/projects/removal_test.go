package projects_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// kubeDeletes are the cluster's DELETE requests so far, as paths in order.
func (r *removalRig) kubeDeletes() []string {
	var out []string
	for _, q := range r.kube.Requests() {
		if q.Method == http.MethodDelete {
			out = append(out, q.Path)
		}
	}
	return out
}

func (r *removalRig) hasProject(t *testing.T) bool {
	t.Helper()
	_, ok, err := r.store.Project(context.Background(), "demo-app")
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// Removal's first step refuses by naming the state and what to do, and
// touches nothing: a file still in the configuration in force, the
// factory's own project (its file is the configuration in force), a card
// still open; with a file and an open card, the card's refusal comes first.
func TestARefusedRemovalNamesTheStateAndTouchesNothing(t *testing.T) {
	for _, c := range []struct {
		name    string
		project string
		file    bool   // demo-app's file is back in the configuration in force
		open    bool   // a running card of demo-app
		names   string // what the refusal names as the state
	}{
		{name: "a file still in force", project: "demo-app", file: true, names: "projects/demo-app.yaml"},
		{name: "the factory's own project", project: "ai-software-factory-code", names: "projects/ai-software-factory-code.yaml"},
		{name: "an open card", project: "demo-app", open: true, names: "t-open-1"},
		{name: "a file in force and an open card: the card first", project: "demo-app", file: true, open: true, names: "t-open-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			r := newRemovalRig(t)
			if c.file {
				r.record(t, registerDemoFile(""))
			}
			if c.open {
				if err := r.store.InsertTask(ctx, kernel.Task{ID: "t-open-1", Repository: "demo-app/demo-app", Kind: "agent", Status: "running", Objective: "o", Track: "direct"}, ""); err != nil {
					t.Fatal(err)
				}
			}
			writes, deletes, reads := len(r.forge.Calls()), len(r.kubeDeletes()), r.kv.read()
			lines, err := r.rem.Remove(ctx, c.project, false)
			if err == nil {
				t.Fatalf("removed:\n%s", strings.Join(lines, "\n"))
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("err = %q, want it to name %s", err, c.names)
			}
			if got := r.forge.Calls()[writes:]; len(got) != 0 {
				t.Errorf("wrote %v", got)
			}
			if got := r.kubeDeletes()[deletes:]; len(got) != 0 {
				t.Errorf("deleted %v", got)
			}
			if r.kv.read() != reads {
				t.Error("the admin's login was read for a refusal")
			}
			if !r.hasProject(t) {
				t.Error("the row went")
			}
			if !r.litellm.holds("sk-done-1") {
				t.Error("the LiteLLM keys went")
			}
		})
	}
}

// A dry run acts on nothing. A removal is register's inverse: the cluster's
// objects in order, the gate's namespace with them, the forge's
// repositories, users and tokens, the LiteLLM keys and the rows of this
// project go, nothing of another project is touched, and a second run
// after a clean one makes nothing and fails nothing.
func TestARemovalUndoesWhatRegistrationMadeAndADryRunOrASecondRunChangesNothing(t *testing.T) {
	ctx := context.Background()
	r := newRemovalRig(t)
	reads, writes, deletes := r.kv.read(), len(r.forge.Calls()), len(r.kubeDeletes())
	if lines, err := r.rem.Remove(ctx, "demo-app", true); err != nil {
		t.Fatalf("dry run: %v\n%s", err, strings.Join(lines, "\n"))
	}
	if got := r.forge.Calls()[writes:]; len(got) != 0 {
		t.Fatalf("dry run wrote %v", got)
	}
	if got := r.kubeDeletes()[deletes:]; len(got) != 0 {
		t.Fatalf("dry run deleted %v", got)
	}
	if r.kv.read() != reads || len(r.litellm.deletedKeys()) != 0 || !r.hasProject(t) {
		t.Fatal("dry run read the admin's login, deleted keys or deleted the row")
	}
	if chat, _, err := r.store.Task(ctx, r.chat); err != nil || chat.Status != "running" {
		t.Fatalf("dry run ended the chat: %s, %v", chat.Status, err)
	}

	lines, err := r.rem.Remove(ctx, "demo-app", false)
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, strings.Join(lines, "\n"))
	}
	if chat, _, err := r.store.Task(ctx, r.chat); err != nil || chat.Status != "closed" {
		t.Fatalf("the chat after the removal: %s, %v; want closed", chat.Status, err)
	}
	// the Kustomizations before their namespaces, then the gate's namespace,
	// the GitRepository and its secret
	if got, want := r.kubeDeletes(), []string{
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-prod/kustomizations/demo-app",
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-staging/kustomizations/demo-app",
		"/api/v1/namespaces/demo-prod",
		"/api/v1/namespaces/demo-staging",
		"/api/v1/namespaces/factory-agents-gate-demo-app",
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/gitrepositories/demo-app",
		"/api/v1/namespaces/flux-system/secrets/demo-app-git",
	}; !slices.Equal(got, want) {
		t.Fatalf("cluster deletes %v, want %v", got, want)
	}
	for _, path := range []string{"/api/v1/namespaces/demo-prod", "/api/v1/namespaces/demo-staging", "/api/v1/namespaces/factory-agents-gate-demo-app",
		"/api/v1/namespaces/flux-system/secrets/demo-app-git"} {
		if _, ok := r.kube.Object(path); ok {
			t.Errorf("%s lives", path)
		}
	}
	for _, repo := range []string{"demo-app/demo-app", "factory-agent/demo-app", "factory-projects/demo-app"} {
		if r.forge.Repo(repo) != nil {
			t.Errorf("repository %s lives", repo)
		}
	}
	if r.forge.Org("demo-app") != nil || r.forge.User("ci-demo-app") != nil || len(r.forge.Packages("demo-app")) != 0 {
		t.Error("the organisation, the CI user or the packages live")
	}
	for _, user := range []string{"factory-projects", "factory-merge", "factory-gate", "factory-chat"} {
		for _, tok := range r.forge.Tokens(user) {
			if strings.HasSuffix(tok.Name, "demo-app") {
				t.Errorf("token %s of %s lives", tok.Name, user)
			}
		}
	}
	var sf []string
	for _, p := range r.forge.Packages("sf") {
		sf = append(sf, p.Name+":"+p.Version)
	}
	if want := []string{"sandbox-demo-app-b.y:k-2", "sandbox-my-sandbox-demo-app.z:k-4"}; !slices.Equal(sf, want) {
		t.Fatalf("sf's packages %v; want the other projects' %v", sf, want)
	}
	if r.litellm.holds("sk-done-1") || r.litellm.holds("sk-done-2") || !r.litellm.holds("sk-other") {
		t.Fatal("the wrong LiteLLM keys went, or another project's did")
	}
	if got := r.litellm.deletedKeys(); !slices.Equal(got, []string{"sk-done-1", "sk-done-2"}) {
		t.Fatalf("deleted keys %v", got)
	}
	if r.hasProject(t) {
		t.Fatal("the row lives")
	}
	for table, want := range map[string]int{"project_mirrors WHERE project = 'demo-app'": 0, "image_pins WHERE project = 'demo-app'": 0,
		"image_builds WHERE project = 'demo-app'": 0, "releases WHERE repository = 'demo-app/demo-app'": 0,
		"image_pins WHERE project = 'other-app'": 2, "image_builds WHERE project = 'other-app'": 1, "releases WHERE repository = 'other-app/other-app'": 1} {
		var n int
		if err := r.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != want {
			t.Errorf("rows of %s = %d, %v; want %d", table, n, err, want)
		}
	}

	// the second run makes nothing anew: it only deletes what is not there
	writes = len(r.forge.Calls())
	lines, err = r.rem.Remove(ctx, "demo-app", false)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, strings.Join(lines, "\n"))
	}
	for _, w := range r.forge.Calls()[writes:] {
		if !strings.HasPrefix(w, "DELETE ") {
			t.Errorf("second run wrote %s", w)
		}
	}
}

// A project registered again in the month of its removal gets a chat task of
// its own: the removed registration's closed chat keeps its id and its history.
func TestAProjectRegisteredAgainAfterItsRemovalGetsItsOwnChat(t *testing.T) {
	ctx := context.Background()
	r := newRemovalRig(t)
	if _, err := r.rem.Remove(ctx, "demo-app", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.DB().ExecContext(ctx, `INSERT INTO projects (name, created_at) VALUES ('demo-app', now() + interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	chat, err := r.store.EnsureChatTask(ctx, "demo-app", "demo-app/demo-app", 1, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if chat.ID == r.chat || chat.Status != "running" || chat.Repository != "demo-app/demo-app" {
		t.Fatalf("new chat %s %s on %s, old %s; want its own running chat on the live name", chat.ID, chat.Status, chat.Repository, r.chat)
	}
	if old, _, err := r.store.Task(ctx, r.chat); err != nil || old.Status != "closed" {
		t.Fatalf("the removed registration's chat: %s, %v; want closed", old.Status, err)
	}
}
