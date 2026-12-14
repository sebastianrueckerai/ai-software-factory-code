package projects_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
// still open.
func TestARefusedRemovalNamesTheStateAndTouchesNothing(t *testing.T) {
	for _, c := range []struct {
		name    string
		project string
		file    bool // demo-app's file is back in the configuration in force
		open    bool // a running card of demo-app
		want    []string
	}{
		{name: "a file still in force", project: "demo-app", file: true,
			want: []string{"projects/demo-app.yaml is in the configuration in force", "remove the file from the configuration repository", "the hourly reconcile registers the project again"}},
		{name: "the factory's own project", project: "ai-software-factory-code",
			want: []string{"projects/ai-software-factory-code.yaml is in the configuration in force", "the hourly reconcile registers the project again"}},
		{name: "an open card", project: "demo-app", open: true,
			want: []string{"1 card of demo-app/demo-app still open (t-open-1)", "finish or close them first"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			r := newRemovalRig(t)
			if c.file {
				tree, err := policy.ParseTree(r.files)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := r.store.RecordPolicy(ctx, "c3", tree); err != nil {
					t.Fatal(err)
				}
			}
			if c.open {
				if err := r.store.InsertTask(ctx, factoryd.Task{ID: "t-open-1", Repository: "demo-app/demo-app", Kind: "agent", Status: "running", Objective: "o", Track: "direct"}, ""); err != nil {
					t.Fatal(err)
				}
			}
			writes, deletes, reads := len(r.forge.Calls()), len(r.kubeDeletes()), r.kv.read()
			lines, err := r.rem.Remove(ctx, c.project, false)
			if err == nil {
				t.Fatalf("removed:\n%s", strings.Join(lines, "\n"))
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, wants %q", err, want)
				}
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

// A removal is register's inverse: every step in its fixed order, each line
// naming its object and its result, nothing of another project touched, and
// a second run after a clean one makes nothing and fails nothing.
func TestARemovalUndoesWhatRegistrationMadeAndASecondRunChangesNothing(t *testing.T) {
	ctx := context.Background()
	r := newRemovalRig(t)
	lines, err := r.rem.Remove(ctx, "demo-app", false)
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, strings.Join(lines, "\n"))
	}
	want := []string{
		"project demo-app: chat " + r.chat + ": closed",
		"project demo-app: github export https://github.com/example/demo-app.git: deleted",
		"project demo-app: demo-prod flux kustomization: deleted",
		"project demo-app: demo-staging flux kustomization: deleted",
		"project demo-app: namespace demo-prod: deleted",
		"project demo-app: namespace demo-staging: deleted",
		"project demo-app: flux gitrepository: deleted",
		"project demo-app: flux secret demo-app-git: deleted",
		"project demo-app: packages: deleted 2",
		"project demo-app: sandbox images: deleted 3",
		"project demo-app: repository demo-app/demo-app: deleted",
		"project demo-app: fork factory-agent/demo-app: deleted",
		"project demo-app: fork factory-projects/demo-app: deleted",
		"project demo-app: organisation demo-app: deleted",
		"project demo-app: user ci-demo-app: deleted",
		"project demo-app: tokens of factory-projects: deleted 1",
		"project demo-app: tokens of factory-merge: deleted 1",
		"project demo-app: tokens of factory-gate: deleted 1",
		"project demo-app: tokens of factory-chat: deleted 1",
		"project demo-app: litellm keys: deleted 2",
		"project demo-app: row: deleted",
		"project demo-app: project_mirrors rows: deleted 1",
		"project demo-app: image rows: deleted 3",
		"project demo-app: releases row: deleted 1",
		// the three cards of demo-app/demo-app: two ended, one chat
		"project demo-app: rows of demo-app/demo-app: retired 3",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	// the Kustomizations before their namespaces, then the GitRepository and its secret
	if got, want := r.kubeDeletes(), []string{
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-prod/kustomizations/demo-app",
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-staging/kustomizations/demo-app",
		"/api/v1/namespaces/demo-prod",
		"/api/v1/namespaces/demo-staging",
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/gitrepositories/demo-app",
		"/api/v1/namespaces/flux-system/secrets/demo-app-git",
	}; !slices.Equal(got, want) {
		t.Fatalf("cluster deletes %v, want %v", got, want)
	}
	for _, path := range []string{"/api/v1/namespaces/demo-prod", "/api/v1/namespaces/demo-staging", "/api/v1/namespaces/flux-system/secrets/demo-app-git"} {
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
	writes := len(r.forge.Calls())
	lines, err = r.rem.Remove(ctx, "demo-app", false)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, strings.Join(lines, "\n"))
	}
	for _, step := range []string{"work", "github export", "flux gitrepository", "flux secret demo-app-git", "packages", "sandbox images",
		"repository demo-app/demo-app", "fork factory-agent/demo-app", "fork factory-projects/demo-app", "organisation demo-app", "user ci-demo-app",
		"tokens of factory-projects", "tokens of factory-merge", "tokens of factory-gate", "tokens of factory-chat", "litellm keys", "row",
		"project_mirrors rows", "image rows", "releases row", "rows of demo-app/demo-app"} {
		if !slices.Contains(lines, "project demo-app: "+step+": already gone") {
			t.Errorf("second run lacks %q already gone:\n%s", step, strings.Join(lines, "\n"))
		}
	}
	if len(lines) != 21 {
		t.Errorf("second run has %d lines, want the 21 steps above:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, w := range r.forge.Calls()[writes:] {
		if !strings.HasPrefix(w, "DELETE ") {
			t.Errorf("second run wrote %s", w)
		}
	}
}

// A failed step stops the run there, the steps before it stand, and a
// second run finishes the rest.
func TestAFailedRemovalStepStopsTheRunAndASecondRunFinishes(t *testing.T) {
	for _, c := range []struct {
		name     string
		fail     string // the request that answers 500
		step     string // the step the error names
		stopped  string // a line the stopped run never reached
		clusters int    // the cluster deletes the first run made
		repoGone bool   // the repository went in the first run
	}{
		{name: "the push mirror", fail: "DELETE /api/v1/repos/demo-app/demo-app/push_mirrors/github", step: "github export https://github.com/example/demo-app.git",
			stopped: "project demo-app: namespace demo-prod", clusters: 0},
		{name: "the organisation", fail: "DELETE /api/v1/orgs/demo-app", step: "organisation demo-app", stopped: "project demo-app: user ci-demo-app", clusters: 6, repoGone: true},
		{name: "a token", fail: "DELETE /api/v1/users/factory-projects/tokens/{id}", step: "tokens of factory-projects", stopped: "project demo-app: tokens of factory-merge", clusters: 6, repoGone: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			r := newRemovalRig(t)
			r.forge.Fail(c.fail, http.StatusInternalServerError, `{"message":"boom"}`)
			lines, err := r.rem.Remove(ctx, "demo-app", false)
			if err == nil || !strings.Contains(err.Error(), c.step) {
				t.Fatalf("err = %v\n%s", err, strings.Join(lines, "\n"))
			}
			if slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, c.stopped) }) {
				t.Fatalf("a step after the failure ran:\n%s", strings.Join(lines, "\n"))
			}
			if n := len(r.kubeDeletes()); n != c.clusters {
				t.Errorf("the first run made %d cluster deletes, want %d", n, c.clusters)
			}
			if gone := r.forge.Repo("demo-app/demo-app") == nil; gone != c.repoGone {
				t.Errorf("repository gone = %v, want %v", gone, c.repoGone)
			}
			if !r.hasProject(t) {
				t.Error("the row went though the run failed")
			}
			if !r.litellm.holds("sk-done-1") || len(r.litellm.deletedKeys()) != 0 {
				t.Error("the LiteLLM keys went though the run failed")
			}

			r.forge.Unhandle(c.fail)
			lines, err = r.rem.Remove(ctx, "demo-app", false)
			if err != nil {
				t.Fatalf("second run: %v\n%s", err, strings.Join(lines, "\n"))
			}
			if r.hasProject(t) || r.forge.Repo("demo-app/demo-app") != nil || r.forge.Org("demo-app") != nil || r.forge.User("ci-demo-app") != nil {
				t.Error("the second run left the row, the repository, the organisation or the CI user")
			}
			for _, user := range []string{"factory-projects", "factory-merge", "factory-gate", "factory-chat"} {
				if got := r.forge.Tokens(user); slices.ContainsFunc(got, func(tok forgetest.Token) bool { return strings.HasSuffix(tok.Name, "demo-app") }) {
					t.Errorf("a token of %s lives after the second run", user)
				}
			}
			if r.litellm.holds("sk-done-1") || r.litellm.holds("sk-done-2") || !r.litellm.holds("sk-other") {
				t.Error("the second run deleted the wrong keys")
			}
			if n := len(r.kubeDeletes()); n != 6 {
				t.Errorf("%d cluster deletes after the second run, want 6", n)
			}
		})
	}
}

// The removal keeps the project's history: its cards, events and chat
// messages stay under a key no registration holds, only the projects row
// and the mirror, image and release rows go, and the running chat ends closed.
func TestARemovalKeepsTheHistoryUnderAKeyNoRegistrationHolds(t *testing.T) {
	ctx := context.Background()
	r := newRemovalRig(t)
	db := r.store.DB()
	for _, q := range []string{
		`INSERT INTO events (repository, task_id, kind, actor, via) VALUES ('demo-app/demo-app', 't-done-1', 'task_done', 'factoryd', 'factoryd')`,
		`INSERT INTO chat_messages (repository, login, role, content) VALUES ('demo-app/demo-app', 'sebastian', 'user', 'hello')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.rem.Remove(ctx, "demo-app", false); err != nil {
		t.Fatal(err)
	}
	if got, err := r.store.ProjectTasks(ctx, "demo-app/demo-app"); err != nil || len(got) != 0 {
		t.Fatalf("the registration's key still holds cards after the removal: %v, %v", got, err)
	}
	for id, status := range map[string]string{"t-done-1": "done", "t-done-2": "closed", r.chat: "closed"} {
		got, ok, err := r.store.Task(ctx, id)
		if err != nil || !ok || got.Status != status || !strings.HasPrefix(got.Repository, "demo-app/demo-app@removed-") {
			t.Errorf("card %s = %q %q, %v, %v; want it %s under a retired key", id, got.Status, got.Repository, ok, err, status)
		}
	}
	for _, table := range []string{"events", "chat_messages"} {
		var kept, live int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE repository LIKE 'demo-app/demo-app@removed-%'), count(*) FILTER (WHERE repository = 'demo-app/demo-app') FROM `+table).Scan(&kept, &live); err != nil {
			t.Fatal(err)
		}
		if kept < 1 || live != 0 {
			t.Errorf("%s: %d rows under the retired key, %d under the live one; want some kept and none live", table, kept, live)
		}
	}
}

// A dry run lists the steps and their targets and acts on nothing.
func TestADryRunNamesEveryStepAndActsOnNothing(t *testing.T) {
	ctx := context.Background()
	r := newRemovalRig(t)
	reads, writes, deletes := r.kv.read(), len(r.forge.Calls()), len(r.kubeDeletes())
	lines, err := r.rem.Remove(ctx, "demo-app", true)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, strings.Join(lines, "\n"))
	}
	for _, want := range []string{
		"project demo-app: chat " + r.chat + ": would close",
		"project demo-app: github export https://github.com/example/demo-app.git: would delete mirror github",
		"project demo-app: demo-prod flux kustomization: would delete /apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-prod/kustomizations/demo-app",
		"project demo-app: namespace demo-prod: would delete /api/v1/namespaces/demo-prod",
		"project demo-app: flux gitrepository: would delete /apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/gitrepositories/demo-app",
		"project demo-app: packages: would delete demo-app's packages",
		"project demo-app: sandbox images: would delete sf/sandbox-demo-app.*",
		"project demo-app: repository demo-app/demo-app: would delete",
		"project demo-app: fork factory-agent/demo-app: would delete",
		"project demo-app: fork factory-projects/demo-app: would delete",
		"project demo-app: organisation demo-app: would delete",
		"project demo-app: user ci-demo-app: would delete",
		"project demo-app: tokens of factory-projects: would delete git-demo-app",
		"project demo-app: tokens of factory-merge: would delete project-demo-app",
		"project demo-app: tokens of factory-gate: would delete project-demo-app",
		"project demo-app: tokens of factory-chat: would delete project-demo-app",
		"project demo-app: litellm keys: would delete the keys of 3 tasks",
		"project demo-app: row: would delete",
		"project demo-app: project_mirrors rows: would delete",
		"project demo-app: image rows: would delete",
		"project demo-app: releases row: would delete",
		"project demo-app: rows of demo-app/demo-app: would retire",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("dry run lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	ks := slices.Index(lines, "project demo-app: demo-staging flux kustomization: would delete /apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-staging/kustomizations/demo-app")
	ns := slices.Index(lines, "project demo-app: namespace demo-staging: would delete /api/v1/namespaces/demo-staging")
	if ks < 0 || ns < 0 || ks > ns {
		t.Fatalf("the dry run names a Kustomization before its namespace: at %d and %d", ks, ns)
	}
	if got := r.forge.Calls()[writes:]; len(got) != 0 {
		t.Fatalf("dry run wrote %v", got)
	}
	if got := r.kubeDeletes()[deletes:]; len(got) != 0 {
		t.Fatalf("dry run deleted %v", got)
	}
	if r.kv.read() != reads {
		t.Fatal("dry run read the admin's login")
	}
	if got := r.litellm.deletedKeys(); len(got) != 0 {
		t.Fatalf("dry run deleted keys %v", got)
	}
	if !r.hasProject(t) {
		t.Fatal("dry run deleted the row")
	}
	var releases int
	if err := r.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM releases WHERE repository = 'demo-app/demo-app'`).Scan(&releases); err != nil || releases != 1 {
		t.Fatalf("releases rows of demo-app = %d, %v after a dry run; want 1", releases, err)
	}
	if chat, _, err := r.store.Task(ctx, r.chat); err != nil || chat.Status != "running" {
		t.Fatalf("dry run ended the chat: %s, %v", chat.Status, err)
	}
}

// An unknown project has no row to refuse on: the removal runs against the
// project's conventional repository and finds nothing of it.
func TestRemovingAProjectNoOneRegisteredFindsNothingAndFailsNothing(t *testing.T) {
	ctx := context.Background()
	r := newRemovalRig(t)
	lines, err := r.rem.Remove(ctx, "never-registered", false)
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, strings.Join(lines, "\n"))
	}
	if !slices.Contains(lines, "project never-registered: row: already gone") || !r.hasProject(t) {
		t.Fatalf("lines:\n%s\nor demo-app's row went", strings.Join(lines, "\n"))
	}
}

// A project whose repository holds no GitHub export has none to turn off,
// and its removal goes on to the cluster.
func TestARemovalOfAProjectWithoutAGitHubExportSaysSo(t *testing.T) {
	r := newRemovalRig(t)
	repo := r.forge.Repo("demo-app/demo-app")
	r.forge.Edit(func() { repo.Mirrors = nil })
	lines, err := r.rem.Remove(context.Background(), "demo-app", false)
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, strings.Join(lines, "\n"))
	}
	if !slices.Contains(lines, "project demo-app: github export: no change: no push mirror") {
		t.Fatalf("lines lack the export's no change:\n%s", strings.Join(lines, "\n"))
	}
	if r.hasProject(t) {
		t.Fatal("the row lives")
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
