package factoryd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeKeyLiteLLM is LiteLLM's key endpoints as removal reads them: the list
// with every key's task_id metadata, and the delete.
type fakeKeyLiteLLM struct {
	mu      sync.Mutex
	keys    []liteKey
	deleted []string
}

func (l *fakeKeyLiteLLM) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer sk-master" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/key/list"):
			json.NewEncoder(w).Encode(keyList{Keys: l.keys, TotalPages: 1})
		case r.Method == http.MethodPost && r.URL.Path == "/key/delete":
			var body struct{ Keys []string }
			json.NewDecoder(r.Body).Decode(&body)
			l.deleted = append(l.deleted, body.Keys...)
			l.keys = slices.DeleteFunc(l.keys, func(k liteKey) bool { return slices.Contains(body.Keys, k.Token) })
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (l *fakeKeyLiteLLM) holds(token string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.keys, func(k liteKey) bool { return k.Token == token })
}

// removalRig is a registered demo-app (register's own tests' fakes) whose
// file has left the configuration, ready for its removal: the GitHub
// export, the packages, both forks, the mirror rows, the cards and their
// LiteLLM keys are what its life left.
type removalRig struct {
	registerRig
	litellm *fakeKeyLiteLLM
	rem     *Remover
}

func newRemovalRig(t *testing.T) *removalRig {
	t.Helper()
	rig := newRegisterRig(t)
	if _, err := rig.reg.Register(context.Background(), "demo-app", false); err != nil {
		t.Fatalf("register: %v\n%s", err, rig.logs)
	}
	// the file went from the configuration, and factoryd loaded the new
	// version: the row keeps its tokens, its file flag is gone
	p := rig.store.m["demo-app"]
	p.File = false
	rig.store.m["demo-app"] = p
	rig.fj.mirrors = []map[string]any{{"remote_name": "github", "remote_address": "https://github.com/example/demo-app.git"}}
	rig.fj.packages = []map[string]string{
		{"type": "container", "name": "demo-app", "version": "1.0.0"},
		{"type": "container", "name": "demo-app", "version": "1.0.1"},
	}
	rig.fj.sfPackages = []map[string]string{
		{"type": "container", "name": "sandbox-demo-app.x", "version": "k-1"},
		{"type": "container", "name": "sandbox-demo-app.x", "version": "sha256-1"},
		{"type": "container", "name": "sandbox-demo-app-b.y", "version": "k-2"},
		{"type": "container", "name": "sandbox-demo-app.y", "version": "k-3"},
		{"type": "container", "name": "sandbox-my-sandbox-demo-app.z", "version": "k-4"},
	}
	rig.fj.forks = map[string]bool{"factory-agent": true, "factory-projects": true}
	rig.store.mirrors = map[string]bool{"demo-app": true}
	rig.store.images = map[string]int{"demo-app": 3, "other-app": 2}
	rig.store.releases = map[string]bool{"demo-app/demo-app": true, "other-app/other-app": true}
	rig.kube.labels = map[string]map[string]string{
		"demo-staging": {ProjectLabel: "demo-app"}, "demo-prod": {ProjectLabel: "demo-app"}}
	rig.store.tasks = []Task{
		{ID: "t-done-1", Repository: "demo-app/demo-app", Status: "done", Track: "direct"},
		{ID: "t-done-2", Repository: "demo-app/demo-app", Status: "closed", Track: "direct"},
		{ID: "t-chat-demo-app-2026-12", Kind: KindChat, Repository: "demo-app/demo-app", Status: "running"},
	}
	rig.store.history = map[string]int{"events": 12, "ledger": 34, "audit": 5, "chat": 2}
	litellm := &fakeKeyLiteLLM{keys: []liteKey{
		{Token: "sk-done-1", Metadata: map[string]any{"task_id": "t-done-1"}},
		{Token: "sk-done-2", Metadata: map[string]any{"task_id": "t-done-2"}},
		{Token: "sk-other", Metadata: map[string]any{"task_id": "t-of-another-project"}},
	}}
	srv := litellm.server(t)
	rem := &Remover{Forgejo: rig.reg.Forgejo, Kube: rig.kube, Store: rig.store, OpenBao: rig.kv,
		LiteLLM:      &LiteLLMAdmin{BaseURL: srv.URL, MasterKey: "sk-master", HTTP: srv.Client()},
		ProjectsUser: "factory-projects"}
	return &removalRig{registerRig: *rig, litellm: litellm, rem: rem}
}

// The refusals of step 1 each name the state and what to do, and touch nothing. The
// factory's own code project is refused like any other whose file is the configuration in force.
func TestRemoveRefuses(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		file   bool // the configuration in force holds projects/demo-app.yaml
		open   string
		want   []string
		object string
	}{
		{name: "a file still in force", file: true,
			want: []string{"projects/demo-app.yaml is in the configuration in force", "remove the file from the configuration repository", "the hourly reconcile registers the project again"}},
		{name: "the factory's own project", object: "ai-software-factory-code",
			want: []string{"projects/ai-software-factory-code.yaml is in the configuration in force", "the hourly reconcile registers the project again"}},
		{name: "an open card", open: "t-open-1",
			want: []string{"1 card of demo-app/demo-app still open (t-open-1)", "finish or close them first"}},
	} {
		rig := newRemovalRig(t)
		writes, deletes := len(rig.fj.writes), len(rig.kube.deletes)
		if c.name != "the factory's own project" && c.file {
			p := rig.store.m["demo-app"]
			p.File = true
			rig.store.m["demo-app"] = p
		}
		if c.open != "" {
			rig.store.tasks = append(rig.store.tasks, Task{ID: c.open, Repository: "demo-app/demo-app", Status: "running"})
		}
		object := c.object
		if object == "" {
			object = "demo-app"
		} else {
			// the factory's own project's file is in the tree: the row
			// says so, as the store's join of files and rows does
			p := demoProject()
			p.Name, p.Repository = object, object+"/"+object
			p.File = true
			rig.store.m[object] = p
		}
		_, err := rig.rem.Remove(ctx, object, false)
		if err == nil {
			t.Fatalf("%s: removed", c.name)
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: err = %q, wants %q", c.name, err, want)
			}
		}
		if n := len(rig.fj.writes); n != writes {
			t.Errorf("%s: wrote %v", c.name, rig.fj.writes[writes:])
		}
		if n := len(rig.kube.deletes); n != deletes {
			t.Errorf("%s: deleted %v", c.name, rig.kube.deletes[deletes:])
		}
		if _, ok, _ := rig.store.Project(ctx, "demo-app"); !ok {
			t.Errorf("%s: the row went", c.name)
		}
		if !rig.litellm.holds("sk-done-1") {
			t.Errorf("%s: the LiteLLM keys went", c.name)
		}
	}
}

// A registered project's removal, register's inverse: every step in the
// removal's fixed order, each naming its object and its result, and a
// second run after a clean one touches nothing and fails nothing.
func TestRemovesWhatRegisterMade(t *testing.T) {
	rig := newRemovalRig(t)
	ctx := context.Background()
	lines, err := rig.rem.Remove(ctx, "demo-app", false)
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, strings.Join(lines, "\n"))
	}
	want := []string{
		"project demo-app: chat t-chat-demo-app-2026-12: closed",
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
		"project demo-app: rows of demo-app/demo-app: retired 3",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	// the cluster: the Kustomizations before their namespaces, then the
	// namespaces, the GitRepository and its secret
	if got := rig.kube.deletes; !slices.Equal(got, []string{
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-prod/kustomizations/demo-app",
		"/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-staging/kustomizations/demo-app",
		"/api/v1/namespaces/demo-prod",
		"/api/v1/namespaces/demo-staging",
		"/apis/source.toolkit.fluxcd.io/v1/namespaces/flux-system/gitrepositories/demo-app",
		"/api/v1/namespaces/flux-system/secrets/demo-app-git",
	}) {
		t.Fatalf("deletes out of order: %v", got)
	}
	if rig.fj.repo || !rig.fj.orgGone || !rig.fj.ciUserGone || len(rig.fj.mirrors) != 0 || len(rig.fj.packages) != 0 ||
		rig.fj.forks["factory-agent"] || rig.fj.forks["factory-projects"] || rig.fj.fork != nil {
		t.Fatalf("forgejo state: repo %v org %v ci %v mirrors %v packages %v forks %v fork %v",
			rig.fj.repo, rig.fj.orgGone, rig.fj.ciUserGone, rig.fj.mirrors, rig.fj.packages, rig.fj.forks, rig.fj.fork)
	}
	for _, un := range [4]string{"factory-projects", "factory-merge", "factory-gate", "factory-chat"} {
		for id, tok := range rig.fj.tokens {
			if tok[0] == un {
				t.Errorf("token %d of %s (%s) lives", id, un, tok[1])
			}
		}
	}
	if want := []map[string]string{
		{"type": "container", "name": "sandbox-demo-app-b.y", "version": "k-2"},
		{"type": "container", "name": "sandbox-my-sandbox-demo-app.z", "version": "k-4"},
	}; !reflect.DeepEqual(rig.fj.sfPackages, want) {
		t.Fatalf("sf's packages %v; want the other projects' %v", rig.fj.sfPackages, want)
	}
	if rig.litellm.holds("sk-done-1") || rig.litellm.holds("sk-done-2") || !rig.litellm.holds("sk-other") {
		t.Fatal("the wrong LiteLLM keys went, or another project's did")
	}
	if slices.Contains(rig.litellm.deleted, "sk-other") {
		t.Fatal("another project's key deleted")
	}
	if _, ok, _ := rig.store.Project(ctx, "demo-app"); ok {
		t.Fatal("the row lives")
	}
	if rig.store.mirrors["demo-app"] {
		t.Fatal("the mirror rows live")
	}
	if want := map[string]int{"other-app": 2}; !reflect.DeepEqual(rig.store.images, want) {
		t.Fatalf("image rows %v; want another project's %v", rig.store.images, want)
	}
	if want := map[string]bool{"other-app/other-app": true}; !reflect.DeepEqual(rig.store.releases, want) {
		t.Fatalf("releases rows %v; want another project's %v", rig.store.releases, want)
	}

	// a second run makes nothing anew: its only writes are the gone
	// checks' deletes
	writes := len(rig.fj.writes)
	lines, err = rig.rem.Remove(ctx, "demo-app", false)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		if !strings.HasSuffix(line, ": "+string(Gone)) && !strings.Contains(line, ": no push mirror") {
			t.Errorf("second run: %s", line)
		}
	}
	for _, w := range rig.fj.writes[writes:] {
		if !strings.HasPrefix(w, "DELETE ") {
			t.Errorf("second run wrote %s", w)
		}
	}
}

// A failure in step 5 stops the run there; a second run finishes the
// rest, the steps before reporting what a former run already took.
func TestRemoveFinishesAfterAStep5Failure(t *testing.T) {
	rig := newRemovalRig(t)
	ctx := context.Background()
	rig.fj.failDelete = "/api/v1/orgs/demo-app"
	lines, err := rig.rem.Remove(ctx, "demo-app", false)
	if err == nil || !strings.Contains(err.Error(), "organisation demo-app") {
		t.Fatalf("err = %v\n%s", err, strings.Join(lines, "\n"))
	}
	if slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "user ci-demo-app") }) {
		t.Fatalf("the steps after the failure ran:\n%s", strings.Join(lines, "\n"))
	}
	// step 5 stopped at the organisation: the repository, the forks and
	// the packages went, the organisation did not, and nothing after it
	if rig.fj.repo || rig.fj.orgGone || rig.fj.ciUserGone {
		t.Fatalf("partial state: repo %v orgGone %v ciUserGone %v", rig.fj.repo, rig.fj.orgGone, rig.fj.ciUserGone)
	}
	if _, ok, _ := rig.store.Project(ctx, "demo-app"); !ok {
		t.Fatal("the row went though step 5 failed")
	}
	if !rig.litellm.holds("sk-done-1") || rig.litellm.deleted != nil {
		t.Fatal("the LiteLLM keys went though step 5 failed")
	}

	rig.fj.failDelete = ""
	rig.logs.Reset()
	lines, err = rig.rem.Remove(ctx, "demo-app", false)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, strings.Join(lines, "\n"))
	}
	for _, want := range []string{
		"project demo-app: github export: no change: no push mirror",
		"project demo-app: flux gitrepository: already gone",
		"project demo-app: organisation demo-app: deleted",
		"project demo-app: user ci-demo-app: deleted",
		"project demo-app: tokens of factory-projects: deleted 1",
		"project demo-app: litellm keys: deleted 2",
		"project demo-app: row: deleted",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("second run lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if rig.litellm.holds("sk-done-1") || !rig.litellm.holds("sk-other") {
		t.Fatal("the second run deleted the wrong keys")
	}
	if _, ok, _ := rig.store.Project(ctx, "demo-app"); ok {
		t.Fatal("the row lives after the second run")
	}
}

// The fake's failDelete answers 500 for every delete the removal makes. A push mirror and a
// token fail their step, the later steps stay, and a second run finishes the rest.
func TestRemoveFinishesAfterEarlierDeleteFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fail    string // the path whose delete answers 500
		object  string // the step the failure stops
		cluster int    // the cluster deletes the first run made
	}{
		{name: "a push mirror delete", fail: "/push_mirrors/", object: "github export https://github.com/example/demo-app.git", cluster: 0},
		{name: "a token delete", fail: "/users/factory-projects/tokens/", object: "tokens of factory-projects", cluster: 6},
	} {
		rig := newRemovalRig(t)
		ctx := context.Background()
		rig.fj.failDelete = tc.fail
		lines, err := rig.rem.Remove(ctx, "demo-app", false)
		if err == nil || !strings.Contains(err.Error(), tc.object) {
			t.Fatalf("%s: err = %v\n%s", tc.name, err, strings.Join(lines, "\n"))
		}
		if n := len(rig.kube.deletes); n != tc.cluster {
			t.Errorf("%s: the first run made %d cluster deletes, want %d", tc.name, n, tc.cluster)
		}
		if _, ok, _ := rig.store.Project(ctx, "demo-app"); !ok {
			t.Errorf("%s: the row went though the run failed", tc.name)
		}
		if !rig.litellm.holds("sk-done-1") {
			t.Errorf("%s: the LiteLLM keys went though the run failed", tc.name)
		}

		rig.fj.failDelete = ""
		lines, err = rig.rem.Remove(ctx, "demo-app", false)
		if err != nil {
			t.Fatalf("%s: second run: %v\n%s", tc.name, err, strings.Join(lines, "\n"))
		}
		if _, ok, _ := rig.store.Project(ctx, "demo-app"); ok {
			t.Errorf("%s: the row lives after the second run", tc.name)
		}
		if rig.litellm.holds("sk-done-1") || rig.litellm.holds("sk-done-2") || !rig.litellm.holds("sk-other") {
			t.Errorf("%s: the second run deleted the wrong keys", tc.name)
		}
		if rig.fj.repo || !rig.fj.orgGone || !rig.fj.ciUserGone || len(rig.fj.mirrors) != 0 || len(rig.fj.packages) != 0 {
			t.Errorf("%s: forgejo state after the second run: repo %v orgGone %v ciUserGone %v mirrors %v packages %v",
				tc.name, rig.fj.repo, rig.fj.orgGone, rig.fj.ciUserGone, rig.fj.mirrors, rig.fj.packages)
		}
	}
}

// The removal keeps the project's history: its tasks, events, ledger,
// audit and chat rows stay, only the projects row and the mirror rows go,
// and the running chat task ends closed.
func TestRemoveKeepsTheHistory(t *testing.T) {
	rig := newRemovalRig(t)
	ctx := context.Background()
	before := slices.Clone(rig.store.tasks)
	history := map[string]int{}
	for k, v := range rig.store.history {
		history[k] = v
	}
	if _, err := rig.rem.Remove(ctx, "demo-app", false); err != nil {
		t.Fatal(err)
	}
	if got, err := rig.store.ProjectTasks(ctx, "demo-app/demo-app"); err != nil || len(got) != 0 {
		t.Fatalf("the registration's key still holds tasks after the removal: %v, %v", got, err)
	}
	got := rig.store.tasks
	for i := range before {
		if before[i].Kind == KindChat {
			before[i].Status = "closed"
		}
		retired := before[i].Repository != "demo-app/demo-app" || strings.HasPrefix(got[i].Repository, "demo-app/demo-app@removed-")
		if got[i].ID != before[i].ID || got[i].Status != before[i].Status || !retired {
			t.Fatalf("task %d after the removal: %+v, want %+v", i, got[i], before[i])
		}
	}
	if !mapsEqual(rig.store.history, history) {
		t.Fatalf("the history rows after the removal: %v, want %v", rig.store.history, history)
	}
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// --dry-run lists the steps and their targets and acts on nothing.
func TestRemoveDryRun(t *testing.T) {
	rig := newRemovalRig(t)
	reads, writes, deletes := rig.kv.reads, len(rig.fj.writes), len(rig.kube.deletes)
	lines, err := rig.rem.Remove(context.Background(), "demo-app", true)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, strings.Join(lines, "\n"))
	}
	for _, want := range []string{
		"project demo-app: chat t-chat-demo-app-2026-12: would close",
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
	if len(rig.fj.writes) != writes || len(rig.kube.deletes) != deletes || !rig.fj.repo || rig.fj.orgGone {
		t.Fatalf("dry run acted: writes %v deletes %v repo %v orgGone %v", rig.fj.writes[writes:], rig.kube.deletes[deletes:], rig.fj.repo, rig.fj.orgGone)
	}
	if rig.litellm.deleted != nil {
		t.Fatalf("dry run deleted LiteLLM keys %v", rig.litellm.deleted)
	}
	if _, ok, _ := rig.store.Project(context.Background(), "demo-app"); !ok {
		t.Fatal("dry run deleted the row")
	}
	if !rig.store.releases["demo-app/demo-app"] {
		t.Fatal("dry run deleted the releases row")
	}
	if chat := rig.store.tasks[2]; chat.Status != "running" {
		t.Fatalf("dry run ended the chat: %s", chat.Status)
	}
	// no admin's login was read: a dry run needs none
	if n := rig.kv.reads - reads; n != 0 {
		t.Fatalf("dry run read OpenBao %d times", n)
	}
	// the ordering note: the Kustomization target names the step's own
	// object, the dry run names it before its namespace
	ks := slices.Index(lines, "project demo-app: demo-staging flux kustomization: would delete /apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-staging/kustomizations/demo-app")
	ns := slices.Index(lines, "project demo-app: namespace demo-staging: would delete /api/v1/namespaces/demo-staging")
	if ks < 0 || ns < 0 || ks > ns {
		t.Fatalf("the dry run's order: kustomization at %d, namespace at %d:\n%s", ks, ns, strings.Join(lines, "\n"))
	}
}

// LiteLLM's delete takes the key hashes of exactly the tasks named, and a
// task whose keys are gone already deletes none.
func TestDeleteTaskKeys(t *testing.T) {
	l := &fakeKeyLiteLLM{keys: []liteKey{
		{Token: "sk-a", Metadata: map[string]any{"task_id": "t-1"}},
		{Token: "sk-b", Metadata: map[string]any{"task_id": "t-1"}},
		{Token: "sk-c", Metadata: map[string]any{"task_id": "t-2"}},
	}}
	srv := l.server(t)
	admin := &LiteLLMAdmin{BaseURL: srv.URL, MasterKey: "sk-master", HTTP: srv.Client()}
	n, err := admin.DeleteTaskKeys(context.Background(), []string{"t-1"})
	if err != nil || n != 2 || l.holds("sk-a") || l.holds("sk-b") || !l.holds("sk-c") {
		t.Fatalf("= %d, %v; a %v b %v c %v", n, err, l.holds("sk-a"), l.holds("sk-b"), l.holds("sk-c"))
	}
	if n, err := admin.DeleteTaskKeys(context.Background(), []string{"t-1"}); err != nil || n != 0 {
		t.Fatalf("a second delete of t-1 = %d, %v", n, err)
	}
	if _, err := admin.DeleteTaskKeys(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

// EndProjectWork closes the project's running chat, withdraws its live
// cases and writes a plan_closed row for each plan without one, so the
// daemon's passes stop visiting it; a dry run lists the same and changes
// nothing, a second run finds nothing, and another project is untouched.
func TestPGEndProjectWork(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "factoryd_end_project_work", "")
	now := time.Now()
	for _, tk := range []Task{
		{ID: "t-plan", Repository: "sf/a", Kind: "agent", Status: "done", Objective: "p", Track: "plan"},
		{ID: "t-plan-closed", Repository: "sf/a", Kind: "agent", Status: "closed", Objective: "p", Track: "plan"},
		{ID: "t-plan-b", Repository: "sf/b", Kind: "agent", Status: "done", Objective: "p", Track: "plan"},
	} {
		if err := s.InsertTask(ctx, tk, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddPlanRevision(ctx, tk.ID, json.RawMessage(`{"summary": "x"}`), "s-"+tk.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ('sf/a', 't-plan-closed', 'plan_closed', 'factoryd', 'factoryd', '{"criteria": 1}')`); err != nil {
		t.Fatal(err)
	}
	chatA, err := s.EnsureChatTask(ctx, "a", "sf/a", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	chatB, err := s.EnsureChatTask(ctx, "b", "sf/b", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	caseA, _, err := s.OpenCase(ctx, Case{TaskID: "t-plan", Repository: "sf/a", Kind: CasePlanCriteria, StateKey: "k", Problem: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.OpenCase(ctx, Case{TaskID: "t-plan-b", Repository: "sf/b", Kind: CasePlanCriteria, StateKey: "k", Problem: "p"}); err != nil {
		t.Fatal(err)
	}
	state := func() (chat string, live int, closed bool) {
		got, _, err := s.Task(ctx, chatA.ID)
		if err != nil {
			t.Fatal(err)
		}
		cases, err := s.OpenCasesIn(ctx, "sf/a")
		if err != nil {
			t.Fatal(err)
		}
		_, closed, err = s.PlanClosed(ctx, "t-plan")
		if err != nil {
			t.Fatal(err)
		}
		return got.Status, len(cases), closed
	}

	for _, dry := range []bool{true, false} {
		w, err := s.EndProjectWork(ctx, "sf/a", RemovedReason, dry)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.Chats, []string{chatA.ID}) || len(w.Cases) != 1 || w.Cases[0].ID != caseA.ID || !slices.Equal(w.Plans, []string{"t-plan"}) {
			t.Fatalf("dry %v: work %+v; want chat %s, case %d, plan t-plan", dry, w, chatA.ID, caseA.ID)
		}
		chat, live, closed := state()
		if dry && (chat != "running" || live != 1 || closed) {
			t.Fatalf("the dry run changed: chat %s, live cases %d, plan closed %v", chat, live, closed)
		}
		if !dry && (chat != "closed" || live != 0 || !closed) {
			t.Fatalf("after the run: chat %s, live cases %d, plan closed %v; want closed, 0, true", chat, live, closed)
		}
	}
	if w, err := s.EndProjectWork(ctx, "sf/a", RemovedReason, false); err != nil || len(w.Chats)+len(w.Cases)+len(w.Plans) != 0 {
		t.Fatalf("second run: %+v, %v; want nothing", w, err)
	}
	b, _, err := s.Task(ctx, chatB.ID)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := s.OpenCasesIn(ctx, "sf/b")
	if err != nil {
		t.Fatal(err)
	}
	if _, closed, err := s.PlanClosed(ctx, "t-plan-b"); err != nil || closed || b.Status != "running" || len(cases) != 1 {
		t.Fatalf("another project changed: chat %s, live cases %d, plan closed %v (%v)", b.Status, len(cases), closed, err)
	}
}

// A removal retires the rows of the project's registration: they keep
// their history under the key <repository>@removed-<time>, which no
// registration holds. Registered again, the project's issue #2 reaches no
// task of the old registration, the heal pass opens no case from the old
// plan's pending ask, and the old rows stay readable by id. Another
// project's rows keep their key.
func TestPGRetireProjectRows(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "factoryd_retire_project_rows", "")
	for _, tk := range []Task{
		{ID: "t-old-plan", Repository: "sf/a", IssueNumber: 2, Kind: "agent", Status: "closed", Objective: "p", Track: "plan"},
		{ID: "t-chat-a-2026-12", Repository: "sf/a", Kind: KindChat, Status: "closed", Objective: "chat"},
		{ID: "t-b-plan", Repository: "sf/b", IssueNumber: 2, Kind: "agent", Status: "closed", Objective: "p", Track: "plan"},
	} {
		if err := s.InsertTask(ctx, tk, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddPlanRevision(ctx, "t-old-plan", json.RawMessage(`{"summary": "x"}`), "s-old"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ('sf/a', 't-old-plan', 'plan_closed', 'factoryd', 'factoryd', '{"criteria": 0}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO routine_state (project, routine) VALUES ('a', 'nightly'), ('b', 'nightly')`); err != nil {
		t.Fatal(err)
	}
	ask, err := s.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalCriteriaRerun, TaskID: "t-old-plan", Project: "sf/a"})
	if err != nil {
		t.Fatal(err)
	}
	// the old plan's ask of 03:21, pending past the removal
	if _, err := s.db.ExecContext(ctx, `UPDATE approval_requests SET created_at = now() - interval '3 hours' WHERE id = $1`, ask); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.TaskByIssue(ctx, "sf/a", 2); err != nil || !ok || got.ID != "t-old-plan" {
		t.Fatalf("before the removal TaskByIssue(sf/a, 2) = %s, %v, %v; want t-old-plan", got.ID, ok, err)
	}

	at := time.Date(2026, 12, 10, 4, 3, 26, 0, time.UTC)
	n, err := s.RetireProjectRows(ctx, "a", "sf/a", at)
	if err != nil {
		t.Fatal(err)
	}
	// two tasks, one event, one approval request, one routine_state row
	if n != 5 {
		t.Fatalf("retired %d rows; want 5", n)
	}
	if n, err := s.RetireProjectRows(ctx, "a", "sf/a", at.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("a second retirement = %d, %v; want 0", n, err)
	}

	if got, ok, err := s.TaskByIssue(ctx, "sf/a", 2); err != nil || ok {
		t.Fatalf("after the removal TaskByIssue(sf/a, 2) = %s, %v, %v; want no task", got.ID, ok, err)
	}
	r, err := s.ReconcileCases(ctx, "sf/a")
	if err != nil {
		t.Fatal(err)
	}
	if r != (CaseHealReport{}) {
		t.Fatalf("heal of the new registration: %+v; want nothing", r)
	}
	if cases, err := s.CasesOf(ctx, "t-old-plan"); err != nil || len(cases) != 0 {
		t.Fatalf("cases of the old plan: %v, %v; want none", cases, err)
	}
	if err := s.InsertTask(ctx, Task{ID: "t-new", Repository: "sf/a", IssueNumber: 2, Kind: "agent", Status: "running", Objective: "n", Track: "direct"}, ""); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.TaskByIssue(ctx, "sf/a", 2); err != nil || !ok || got.ID != "t-new" {
		t.Fatalf("the new issue #2 = %s, %v, %v; want t-new", got.ID, ok, err)
	}

	const key = "sf/a@removed-20261210T040326Z"
	for _, id := range []string{"t-old-plan", "t-chat-a-2026-12"} {
		if got, ok, err := s.Task(ctx, id); err != nil || !ok || got.Repository != key {
			t.Fatalf("task %s: %q, %v, %v; want it kept under %s", id, got.Repository, ok, err, key)
		}
	}
	var project, event, routine string
	if err := s.db.QueryRowContext(ctx, `SELECT project FROM approval_requests WHERE id = $1`, ask).Scan(&project); err != nil || project != key {
		t.Fatalf("approval request: %q, %v; want %s", project, err, key)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT repository FROM events WHERE task_id = 't-old-plan'`).Scan(&event); err != nil || event != key {
		t.Fatalf("plan_closed: %q, %v; want %s", event, err, key)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(project, ',' ORDER BY project) FROM routine_state`).Scan(&routine); err != nil || routine != "a@removed-20261210T040326Z,b" {
		t.Fatalf("routine_state: %q, %v; want a@removed-20261210T040326Z,b", routine, err)
	}
	if got, ok, err := s.TaskByIssue(ctx, "sf/b", 2); err != nil || !ok || got.ID != "t-b-plan" {
		t.Fatalf("another project's issue #2 = %s, %v, %v; want t-b-plan", got.ID, ok, err)
	}
}

// A project registered again in the month of its removal gets a chat task
// of its own: the old registration's closed chat keeps its id.
func TestPGChatOfARegistration(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "factoryd_chat_of_registration", "")
	if err := s.InsertTask(ctx, Task{ID: "t-chat-a-2026-12", Repository: "sf/a@removed-20261210T040326Z", Kind: KindChat, Status: "closed", Objective: "chat"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO projects (name, created_at) VALUES ('a', '2026-12-10T06:20:01Z')`); err != nil {
		t.Fatal(err)
	}
	chat, err := s.EnsureChatTask(ctx, "a", "sf/a", 5, time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if chat.ID != "t-chat-a-10T062001-2026-12" || chat.Status != "running" || chat.Repository != "sf/a" {
		t.Fatalf("chat %s %s %s; want t-chat-a-10T062001-2026-12 running on sf/a", chat.ID, chat.Status, chat.Repository)
	}
	if old, _, err := s.Task(ctx, "t-chat-a-2026-12"); err != nil || old.Status != "closed" {
		t.Fatalf("the old chat: %s, %v; want closed", old.Status, err)
	}
}
