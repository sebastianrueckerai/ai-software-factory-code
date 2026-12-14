package projects_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

func registerMainRule(r *registerRig) map[string]any {
	return r.forge.Repo(registerRepo).Protections["main"]
}

func registerSecretNames(r *registerRig) []string {
	var out []string
	for name := range r.forge.Repo(registerRepo).Secrets {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// Registration makes the organisation, repository, CI user, team, tokens,
// hook, collaborators, protection, deploy key, Actions secrets and cluster
// objects from nothing; main's first commit brings deploy; a third run
// changes nothing.
func TestRegisterMakesTheProjectAndSettles(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	p := r.register(t)
	r.wantLines(t, "row: created", "organisation demo-app: created", "repository demo-app/demo-app: created", "user ci-demo-app: created",
		"team ci: created", "token pull of ci-demo-app: minted ([read:package])",
		"token git-demo-app of factory-projects: minted ([read:repository] on demo-app/demo-app)",
		"token project-demo-app of factory-merge: minted ([write:repository] on demo-app/demo-app)",
		"token project-demo-app of factory-gate: minted ([write:repository] on demo-app/demo-app)",
		"token project-demo-app of factory-chat: minted ([write:repository write:issue] on demo-app/demo-app)",
		"token registry of ci-demo-app: minted ([write:package]) into REGISTRY_USER and REGISTRY_PASSWORD",
		"webhook: created", "collaborator factory-agent: created", "collaborator factory-merge: no change", "collaborator factory-gate: no change",
		"collaborator factory-chat: no change", "collaborator sebastian: created", "protection main: created",
		"branch deploy: "+string(forge.NoMain), "protection deploy: "+string(forge.NoMain),
		"deploy key: created", "actions secret FACTORY_READ_TOKEN: created", "actions secrets STAGING_URL, STAGING_SECRETS: created",
		"namespace demo-staging: created", "demo-prod resourcequota: created", "flux gitrepository: created", "demo-prod flux kustomization: created")

	if org := r.forge.Org("demo-app"); org == nil || org.Owner != projectsUser {
		t.Fatalf("organisation = %+v, want owned by %s", org, projectsUser)
	}
	teams := r.forge.Teams("demo-app")
	if len(teams) != 1 || teams[0].Name != "ci" || !reflect.DeepEqual(teams[0].UnitsMap, map[string]string{"repo.packages": "write"}) ||
		!slices.Equal(teams[0].Members, []string{"ci-demo-app"}) {
		t.Fatalf("teams = %+v, want ci with package write and its CI user", teams)
	}
	for _, c := range []struct {
		user, name string
		scopes     []string
		repos      []string
		held       string
	}{
		{"ci-demo-app", "pull", []string{"read:package"}, nil, p.PullToken},
		{projectsUser, "git-demo-app", []string{"read:repository"}, []string{registerRepo}, p.GitToken},
		{"factory-merge", "project-demo-app", []string{"write:repository"}, []string{registerRepo}, p.MergeToken},
		{"factory-gate", "project-demo-app", []string{"write:repository"}, []string{registerRepo}, p.GateToken},
		{"factory-chat", "project-demo-app", []string{"write:repository", "write:issue"}, []string{registerRepo}, p.ChatToken},
	} {
		var secrets []string
		for _, tok := range r.forge.Tokens(c.user) {
			if tok.Name != c.name {
				continue
			}
			secrets = append(secrets, tok.Secret)
			if !slices.Equal(tok.Scopes, c.scopes) || !slices.Equal(slices.Clone(tok.Repositories), c.repos) && len(c.repos) > 0 {
				t.Errorf("token %s of %s: scopes %v on %v, want %v on %v", c.name, c.user, tok.Scopes, tok.Repositories, c.scopes, c.repos)
			}
		}
		if len(secrets) != 1 || c.held != secrets[0] {
			t.Errorf("row holds %q for %s of %s, Forgejo's token is %v", c.held, c.name, c.user, secrets)
		}
	}
	repo := r.forge.Repo(registerRepo)
	if want := []string{"DEPLOY_KEY", "FACTORY_READ_TOKEN", "FACTORY_SSH_HOST_KEY", "REGISTRY_PASSWORD", "REGISTRY_USER", "STAGING_SECRETS", "STAGING_URL"}; !slices.Equal(registerSecretNames(r), want) {
		t.Errorf("Actions secrets = %v, want %v", registerSecretNames(r), want)
	}
	if repo.Secrets["REGISTRY_USER"] != "ci-demo-app" {
		t.Errorf("REGISTRY_USER = %q", repo.Secrets["REGISTRY_USER"])
	}
	var registry string
	for _, tok := range r.forge.Tokens("ci-demo-app") {
		if tok.Name == "registry" {
			registry = tok.Secret
		}
	}
	if registry == "" || repo.Secrets["REGISTRY_PASSWORD"] != registry {
		t.Errorf("REGISTRY_PASSWORD = %q, the registry token is %q", repo.Secrets["REGISTRY_PASSWORD"], registry)
	}
	if len(repo.Hooks) != 1 || repo.Hooks[0].Config["url"] != r.reg.WebhookURL || !repo.Hooks[0].Active {
		t.Errorf("hooks = %+v, want one active hook to %s", repo.Hooks, r.reg.WebhookURL)
	}
	if want := (map[string]string{"factory-agent": "write", "factory-merge": "write", "factory-gate": "write", "factory-chat": "write", "sebastian": "write"}); !reflect.DeepEqual(repo.Collaborators, want) {
		t.Errorf("collaborators = %v, want %v", repo.Collaborators, want)
	}
	main := registerMainRule(r)
	if !reflect.DeepEqual(main["push_whitelist_usernames"], []any{"sebastian", "factory-merge"}) || !reflect.DeepEqual(main["approvals_whitelist_username"], []any{"sebastian", "factory-gate"}) ||
		main["required_approvals"] != float64(0) {
		t.Errorf("main's protection = %v: want auto to need no approval, sebastian and the merge bot to push, the gate to approve", main)
	}
	if len(repo.Keys) != 1 || repo.Keys[0].Title != "factory-roll" || repo.Keys[0].ReadOnly {
		t.Errorf("deploy keys = %+v", repo.Keys)
	}
	if got := r.forge.Branches(registerRepo); len(got) != 0 {
		t.Fatalf("branches = %v before main's first commit", got)
	}
	if _, ok := r.kube.Object("/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/demo-prod/kustomizations/demo-app"); !ok {
		t.Error("no Flux kustomization for prod")
	}

	sha := r.forge.Commit(registerRepo, "main", "first", map[string]string{"README.md": "demo\n"})
	r.log.Reset()
	r.register(t)
	r.wantLines(t, "branch deploy: created", "protection deploy: created")
	deploy := r.forge.Repo(registerRepo).Protections["deploy"]
	if r.forge.Branch(registerRepo, "deploy") != sha || deploy["push_whitelist_deploy_keys"] != true || deploy["protected_file_patterns"] != factoryd.ProtectedWorkflows {
		t.Errorf("deploy = %q, protection %v: want main's commit, pushable by the deploy key, workflows protected", r.forge.Branch(registerRepo, "deploy"), deploy)
	}

	calls, stored := len(r.forge.Calls()), r.row(t)
	r.log.Reset()
	r.register(t)
	r.wantSettled(t)
	if got := r.forge.Calls(); len(got) != calls {
		t.Errorf("a third run wrote %v", got[calls:])
	}
	if !reflect.DeepEqual(r.row(t), stored) {
		t.Error("a third run changed the row")
	}
}

// A row with no file and a name nothing holds are refused.
func TestRegisterRefusesARowWithoutAFileAndAnUnknownName(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"gone"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reg.Register(t.Context(), "gone", false); err == nil || !strings.Contains(err.Error(), "registration makes a factory project's objects") {
		t.Fatalf("registering a row without a file = %v", err)
	}
	if _, err := r.reg.Register(t.Context(), "nothing", false); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("registering a name nothing holds = %v", err)
	}
}

// A project whose file names objects seed is registered by the infra
// repository, not here.
func TestRegisterRefusesASeedProject(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	_, err := r.reg.Register(t.Context(), "ai-software-factory-infra", false)
	if err == nil || !strings.Contains(err.Error(), `registration makes a factory project's objects; the configuration's projects/ai-software-factory-infra.yaml says objects "seed"`) {
		t.Fatalf("err = %v", err)
	}
	if got := r.forge.Calls(); len(got) != 0 {
		t.Fatalf("wrote %v", got)
	}
}

// While the admin's login is unreadable, the Forgejo steps wait, the cluster
// steps go on, and the error is kept; the next reconcile that works clears it.
func TestProjectFileWaitsForRegistration(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.kv.err = errors.New("openbao kv factory/forgejo-admin: openbao answered 403: permission denied")
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	err := r.reconcile(t)
	const want = "registration: the Forgejo admin's login: openbao kv factory/forgejo-admin: openbao answered 403"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to hold %q", err, want)
	}
	const waits = "waiting: registration makes it with the Forgejo admin's login from OpenBao"
	r.wantLines(t, "repository demo-app/demo-app: "+waits, "demo-staging secret forgejo-registry: "+waits, "flux source: "+waits, "namespace demo-prod: created")
	if got := r.forge.Calls(); len(got) != 0 {
		t.Fatalf("wrote %v", got)
	}
	if got := r.reg.ReconcileError("demo-app"); !strings.HasPrefix(got, want) {
		t.Fatalf("ReconcileError = %q", got)
	}
	r.kv.err = nil
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if got := r.reg.ReconcileError("demo-app"); got != "" {
		t.Fatalf("after a reconcile that worked, ReconcileError = %q", got)
	}
}

// The site admin's login from OpenBao's kv is the basic auth of the admin's
// calls, read once.
func TestAdminLoginIsTheKVsAndReadOnce(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.kv.data = map[string]string{"username": "sebastian", "password": "sebastian-pw"}
	r.forge.User("sebastian").Admin = true
	r.register(t)
	if !slices.Contains(r.forge.Calls(), "POST /api/v1/admin/users/factory-projects/orgs basic sebastian") || r.kv.reads != 1 {
		t.Fatalf("calls %v, kv reads %d", r.forge.Calls(), r.kv.reads)
	}
}

// A reconcile of a factory project whose row has no tokens registers it
// first, then goes on with the Forgejo steps and the cluster's, with the
// minted tokens.
func TestReconcileRegistersAnUnregisteredProject(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile("template: mini\n"))
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	logs := r.log.String()
	at := -1
	for _, want := range []string{"organisation demo-app: created", "repository demo-app/demo-app: created", "user ci-demo-app: created", "team ci: created",
		"token pull of ci-demo-app: minted", "token git-demo-app of factory-projects: minted", "token project-demo-app of factory-merge: minted",
		"token project-demo-app of factory-gate: minted", "token project-demo-app of factory-chat: minted", "seed: created ", "demo-staging secret forgejo-registry: created",
		"flux gitrepository: created"} {
		i := strings.Index(logs, "project demo-app: "+want)
		if i < at {
			t.Fatalf("%q missing or out of order:\n%s", want, logs)
		}
		at = i
	}
	row := r.row(t)
	if row.PullToken == "" || row.GitToken == "" || row.MergeToken == "" || row.GateToken == "" || row.ChatToken == "" {
		t.Fatalf("row tokens %+v", row)
	}
	if r.minted() != 6 || r.kv.reads != 1 {
		t.Fatalf("minted %d tokens, kv reads %d, want 6 and 1", r.minted(), r.kv.reads)
	}
}

// Two reconciles of one copy of the row read before registration stored its
// tokens: the one queued behind the registering one reads the row under the
// lock and mints nothing again.
func TestQueuedReconcileDoesNotMintAgain(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	stale := r.row(t)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.reg.Reconcile(context.Background(), stale) // #nosec G104 -- the counts below judge it
		}()
	}
	wg.Wait()
	if r.minted() != 6 || r.kv.reads != 1 {
		t.Fatalf("minted %d tokens live, kv reads %d; want 6 and 1\n%s", r.minted(), r.kv.reads, r.log)
	}
}

// A factory project's last reconcile error stays until a clean reconcile.
func TestReconcileErrorKeptUntilClean(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	r.forge.Fail("GET /api/v1/repos/demo-app/demo-app/hooks", http.StatusInternalServerError, "no hooks today")
	if err := r.reconcile(t); err == nil {
		t.Fatal("the failing hook list passed")
	}
	if got := r.reg.ReconcileError("demo-app"); !strings.Contains(got, "webhook") || !strings.Contains(got, "no hooks today") {
		t.Fatalf("ReconcileError = %q", got)
	}
	r.forge.Unhandle("GET /api/v1/repos/demo-app/demo-app/hooks")
	r.forge.Commit(registerRepo, "main", "first", map[string]string{"README.md": "demo\n"})
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if got := r.reg.ReconcileError("demo-app"); got != "" {
		t.Fatalf("after a clean reconcile, ReconcileError = %q", got)
	}
}

// A cluster object the API server refuses is the reconcile's error, kept
// for the console, and the objects after it still go on.
func TestAClusterObjectThatFailsDoesNotStopTheRest(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	r.kube.Fail(kubetest.Status(http.StatusInternalServerError, "the API server refused"))
	r.log.Reset()
	err := r.reconcile(t)
	if err == nil || !strings.Contains(err.Error(), "namespace demo-staging") || !strings.Contains(err.Error(), "the API server refused") {
		t.Fatalf("err = %v", err)
	}
	if got := r.reg.ReconcileError("demo-app"); got != err.Error() {
		t.Errorf("ReconcileError = %q, want the error", got)
	}
	r.wantLines(t, "namespace demo-prod: no change", "flux gitrepository: no change")
}

// A read token that cannot be forgotten, and an Actions secret that cannot
// be set after the hash was claimed, are the reconcile's errors, and the
// second leaves no claimed hash behind.
func TestAReadTokenThatCannotBeSetIsNotLeftClaimed(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	repo := r.forge.Repo(registerRepo)
	hash := r.row(t).ReadTokenHash
	r.forge.Edit(func() { delete(repo.Secrets, "FACTORY_READ_TOKEN") })
	r.forge.Fail("PUT /api/v1/repos/demo-app/demo-app/actions/secrets/FACTORY_READ_TOKEN", http.StatusInternalServerError, "no secrets today")
	err := r.reconcile(t)
	if err == nil || !strings.Contains(err.Error(), "FACTORY_READ_TOKEN") {
		t.Fatalf("err = %v", err)
	}
	if got := r.row(t).ReadTokenHash; got != "" {
		t.Errorf("read token hash %q stays claimed after the failed secret (was %q)", got, hash)
	}
	r.forge.Unhandle("PUT /api/v1/repos/demo-app/demo-app/actions/secrets/FACTORY_READ_TOKEN")
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if repo.Secrets["FACTORY_READ_TOKEN"] == "" || r.row(t).ReadTokenHash == "" {
		t.Error("the next reconcile did not set the read token")
	}

	r.forge.Edit(func() { delete(repo.Secrets, "FACTORY_READ_TOKEN") })
	r.reg.Store = &registerRaceStore{ProjectStore: r.store, forget: errors.New("the store is gone")}
	if err := r.reconcile(t); err == nil || !strings.Contains(err.Error(), "the store is gone") {
		t.Fatalf("err = %v", err)
	}
}

// A read token whose hash the row forgot while its secret stands is set
// again, reported as updated.
func TestAForgottenReadTokenIsSetAgain(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	repo := r.forge.Repo(registerRepo)
	old := repo.Secrets["FACTORY_READ_TOKEN"]
	if err := r.store.ForgetReadToken(t.Context(), "demo-app", r.row(t).ReadTokenHash); err != nil {
		t.Fatal(err)
	}
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	r.wantLines(t, "actions secret FACTORY_READ_TOKEN: updated")
	if got := repo.Secrets["FACTORY_READ_TOKEN"]; got == "" || got == old || !r.row(t).ReadTokenMatches(got) {
		t.Errorf("secret %q (was %q), row matches it: %v", got, old, r.row(t).ReadTokenMatches(got))
	}
}

// A registered project's reconcile, alone or in ReconcileAll, never reads
// the credential.
func TestRegisteredProjectReadsNoCredential(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	r.kv.reads = 0
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	r.reg.ReconcileAll(t.Context()) // #nosec G104 -- the fixture's seed projects have no repositories here; the count below judges it
	if r.kv.reads != 0 {
		t.Fatalf("kv reads %d, want 0", r.kv.reads)
	}
}

// The admin's password reaches no log line, no error and no kept state, on
// a registration that works and on ones that fail.
func TestAdminPasswordNeverLogged(t *testing.T) {
	const password = "pw-7f3a-never-logged"
	var said []string
	for _, c := range []struct {
		name  string
		setup func(*registerRig)
	}{
		{"works", func(*registerRig) {}},
		{"foreign organisation", func(r *registerRig) { r.forge.AddOrg("demo-app", "mallory") }},
		{"no username", func(r *registerRig) { delete(r.kv.data, "username") }},
	} {
		r := newRegisterRig(t, "register", registerDemoFile(""))
		r.kv.data["password"] = password
		admin := r.forge.User("forgejo-admin")
		r.forge.Edit(func() { admin.Password = password })
		c.setup(r)
		_, err := r.reg.Register(t.Context(), "demo-app", false)
		if (c.name == "works") != (err == nil) {
			t.Fatalf("%s: err = %v", c.name, err)
		}
		row, _, _ := r.store.Project(t.Context(), "demo-app")
		said = append(said, c.name, r.log.String(), fmt.Sprint(err), r.reg.ReconcileError("demo-app"), fmt.Sprintf("%+v", row))
	}
	if all := strings.Join(said, "\n"); strings.Contains(all, password) {
		t.Fatalf("the password was said:\n%s", all)
	}
}

// A merge rule change reaches main's protection, a quota change the
// ResourceQuotas, a new webhook secret the hook, a new approver the
// collaborators and whitelists.
func TestRegistrationFollowsSettings(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	r.forge.AddUser("alice", "alice-pw")
	r.record(t, strings.NewReplacer("merge_rule: auto", "merge_rule: human", `quota: {cpu: "2", memory: 4Gi, storage: 10Gi}`, `quota: {cpu: "1", memory: 2Gi, storage: 5Gi}`).
		Replace(registerDemoFile("approvers: [sebastian, alice]\n")))
	r.reg.WebhookSecret = "re-seeded"
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	r.wantLines(t, "protection main: updated", "demo-staging resourcequota: updated", "demo-prod resourcequota: updated", "webhook: updated",
		"collaborator alice: created", "demo-staging limitrange: no change", "deploy key: no change")
	main := registerMainRule(r)
	if main["required_approvals"] != float64(1) || !reflect.DeepEqual(main["push_whitelist_usernames"], []any{"sebastian", "alice", "factory-merge"}) {
		t.Errorf("protection %v", main)
	}
	quota, _ := r.kube.Object("/api/v1/namespaces/demo-staging/resourcequotas/project")
	spec, _ := quota["spec"].(map[string]any)
	if want := map[string]any{"limits.cpu": "1", "limits.memory": "2Gi", "requests.cpu": "1", "requests.memory": "2Gi", "requests.storage": "5Gi"}; !reflect.DeepEqual(spec["hard"], want) {
		t.Errorf("staging quota = %v, want %v", spec["hard"], want)
	}
	if r.row(t).HookSecretHash != kernel.HashToken("re-seeded") {
		t.Error("the new hook secret's hash was not stored")
	}
}

// A project file's approvers, not the policy's, become the project's
// collaborators and main's whitelists, so Forgejo takes their approving
// review for the merge bot's merge.
func TestRegistrationTakesTheProjectsApprovers(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile("approvers: [bob]\n"))
	r.forge.AddUser("bob", "bob-pw")
	r.register(t)
	main := registerMainRule(r)
	if !reflect.DeepEqual(main["approvals_whitelist_username"], []any{"bob", "factory-gate"}) || !reflect.DeepEqual(main["push_whitelist_usernames"], []any{"bob", "factory-merge"}) ||
		!reflect.DeepEqual(main["merge_whitelist_usernames"], []any{"bob", "factory-merge"}) {
		t.Errorf("protection main = %v, want bob whitelisted", main)
	}
	if c := r.forge.Repo(registerRepo).Collaborators; c["bob"] != "write" || c["sebastian"] != "" {
		t.Errorf("collaborators = %v, want bob and not the policy's sebastian", c)
	}
	r.wantLines(t, "collaborator bob: created")
}

// A project registered before the merge gate or the chat bot had its user
// gets that user's token on the next reconcile, and no other token is minted.
func TestReconcileGivesARegisteredProjectItsBotTokens(t *testing.T) {
	for _, c := range []struct {
		user, column string
		scopes       []string
		token        func(kernel.Project) string
	}{
		{"factory-gate", "gate_token", []string{"write:repository"}, func(p kernel.Project) string { return p.GateToken }},
		{"factory-chat", "chat_token", []string{"write:repository", "write:issue"}, func(p kernel.Project) string { return p.ChatToken }},
	} {
		t.Run(c.user, func(t *testing.T) {
			r := newRegisterRig(t, "register", registerDemoFile(""))
			before := r.register(t)
			r.exec(t, "UPDATE projects SET "+c.column+" = '' WHERE name = 'demo-app'")
			rq, err := http.NewRequest(http.MethodDelete, r.forge.URL+"/api/v1/users/"+c.user+"/tokens/project-demo-app", nil)
			if err != nil {
				t.Fatal(err)
			}
			rq.SetBasicAuth(c.user, c.user+"-pw")
			if res, err := http.DefaultClient.Do(rq); err != nil || res.StatusCode != http.StatusNoContent {
				t.Fatalf("revoking %s's token: %v, %v", c.user, res, err)
			}
			r.forge.Reset()
			r.log.Reset()
			if err := r.reconcile(t); err != nil {
				t.Fatalf("%v\n%s", err, r.log)
			}
			after := r.row(t)
			toks := r.forge.Tokens(c.user)
			if len(toks) != 1 || !slices.Equal(toks[0].Scopes, c.scopes) || c.token(after) != toks[0].Secret {
				t.Fatalf("%s's tokens %+v, row holds %q", c.user, toks, c.token(after))
			}
			after.GateToken, before.GateToken, after.ChatToken, before.ChatToken = "", "", "", ""
			after.UpdatedAt = before.UpdatedAt
			if !reflect.DeepEqual(after, before) {
				t.Errorf("another token moved: %+v, before %+v", after, before)
			}
			var posts int
			for _, call := range r.forge.Calls("POST") {
				if strings.Contains(call, "/tokens") {
					posts++
				}
			}
			if posts != 1 {
				t.Errorf("tokens minted: %d, calls %v", posts, r.forge.Calls())
			}
			r.wantLines(t, "token project-demo-app of "+c.user+": minted ("+fmt.Sprint(c.scopes)+" on demo-app/demo-app)", "collaborator "+c.user+": no change")
			if !reflect.DeepEqual(registerMainRule(r)["approvals_whitelist_username"], []any{"sebastian", "factory-gate"}) {
				t.Errorf("main's approvers %v", registerMainRule(r)["approvals_whitelist_username"])
			}
		})
	}
}

// factoryd owns who administers a factory project's repository. A write
// collaborator stays, and an admin who is no bot or approver leaves. The chat
// user stays and is put back to write.
func TestReconcileRemovesOnlyAdminsItDoesNotKeep(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile("approvers: [bob]\n"))
	for _, u := range []string{"bob", "mallory", "dave"} {
		r.forge.AddUser(u, u+"-pw")
	}
	r.register(t)
	repo := r.forge.Repo(registerRepo)
	r.forge.Edit(func() {
		repo.Collaborators = map[string]string{"factory-agent": "admin", "factory-merge": "admin", "factory-gate": "admin", "factory-chat": "admin", "bob": "write", "mallory": "admin", "dave": "write"}
	})
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	want := map[string]string{"factory-agent": "admin", "factory-merge": "admin", "factory-gate": "admin", "factory-chat": "write", "bob": "write", "dave": "write"}
	if !reflect.DeepEqual(repo.Collaborators, want) {
		t.Fatalf("collaborators = %v, want %v", repo.Collaborators, want)
	}
	r.wantLines(t, "collaborator factory-chat: updated", "collaborators: removed mallory")
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	r.wantLines(t, "collaborators: no change")
}

// registerRaceStore lets another factoryd claim the read token between this one's
// read of the row and its claim.
type registerRaceStore struct {
	factoryd.ProjectStore
	other  func()
	forget error
}

func (s *registerRaceStore) ForgetReadToken(ctx context.Context, name, hash string) error {
	if s.forget != nil {
		return s.forget
	}
	return s.ProjectStore.ForgetReadToken(ctx, name, hash)
}

func (s *registerRaceStore) ClaimReadToken(ctx context.Context, name, hash string) (bool, error) {
	if s.other != nil {
		s.other()
		s.other = nil
	}
	return s.ProjectStore.ClaimReadToken(ctx, name, hash)
}

// Two reconciles racing on a missing FACTORY_READ_TOKEN: only the one that
// stores its hash sets the secret, so they never disagree.
func TestReadTokenRace(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	ctx := t.Context()
	if err := r.store.ForgetReadToken(ctx, "demo-app", kernel.HashToken(r.forge.Repo(registerRepo).Secrets["FACTORY_READ_TOKEN"])); err != nil {
		t.Fatal(err)
	}
	repo := r.forge.Repo(registerRepo)
	r.forge.Edit(func() { delete(repo.Secrets, "FACTORY_READ_TOKEN") })
	r.reg.Store = &registerRaceStore{ProjectStore: r.store, other: func() {
		if ok, err := r.store.ClaimReadToken(ctx, "demo-app", kernel.HashToken("theirs")); err != nil || !ok {
			t.Errorf("the other claim = %v, %v", ok, err)
		}
		r.forge.Edit(func() { repo.Secrets["FACTORY_READ_TOKEN"] = "theirs" })
	}}
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	r.wantLines(t, "actions secret FACTORY_READ_TOKEN: set by another reconcile")
	if repo.Secrets["FACTORY_READ_TOKEN"] != "theirs" || !r.row(t).ReadTokenMatches("theirs") {
		t.Fatalf("secret %q, row's hash matches theirs: %v", repo.Secrets["FACTORY_READ_TOKEN"], r.row(t).ReadTokenMatches("theirs"))
	}
}

// A row without a file is left alone.
func TestReconcileSkipsARowWithoutAFile(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"gone"}); err != nil {
		t.Fatal(err)
	}
	p, ok, err := r.store.Project(t.Context(), "gone")
	if err != nil || !ok || p.File {
		t.Fatalf("row gone = %+v, %v, %v", p, ok, err)
	}
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if got := r.forge.Calls(); len(got) != 0 || len(r.kube.Requests()) != 0 || !strings.Contains(r.log.String(), "project gone: no file projects/gone.yaml in the configuration: nothing reconciled") {
		t.Fatalf("a row without a file touched: %v, %d cluster requests\n%s", got, len(r.kube.Requests()), r.log)
	}
}

// An organisation of that name that factory-projects does not own is
// someone else's: registration stops before anything is written.
func TestRegisterRefusesAForeignOrganisation(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.forge.AddOrg("demo-app", "mallory")
	_, err := r.reg.Register(t.Context(), "demo-app", false)
	if err == nil || !strings.Contains(err.Error(), "factory-projects does not own it") {
		t.Fatalf("err = %v", err)
	}
	if got := r.forge.Calls(); len(got) != 0 {
		t.Fatalf("wrote %v", got)
	}
}

// --rotate mints every token again, revokes the old ones and rewrites the
// registry secrets.
func TestRegisterRotates(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	before := r.register(t)
	oldRegistry := r.forge.Repo(registerRepo).Secrets["REGISTRY_PASSWORD"]
	r.forge.Reset()
	after, err := r.reg.Register(t.Context(), "demo-app", true)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if r.minted() != 6 {
		t.Fatalf("%d tokens live after a rotate, want the 6 new ones (old ones revoked)", r.minted())
	}
	for name, pair := range map[string][2]string{"pull": {before.PullToken, after.PullToken}, "git": {before.GitToken, after.GitToken}, "merge": {before.MergeToken, after.MergeToken},
		"gate": {before.GateToken, after.GateToken}, "chat": {before.ChatToken, after.ChatToken}} {
		if pair[1] == "" || pair[0] == pair[1] {
			t.Errorf("%s token before %q, after %q", name, pair[0], pair[1])
		}
	}
	if got := r.forge.Repo(registerRepo).Secrets["REGISTRY_PASSWORD"]; got == "" || got == oldRegistry {
		t.Errorf("REGISTRY_PASSWORD = %q, was %q", got, oldRegistry)
	}
	if !slices.Contains(r.forge.Calls("PUT"), "PUT /api/v1/repos/demo-app/demo-app/collaborators/factory-chat basic forgejo-admin") {
		t.Errorf("factory-chat's collaboration was not set again: %v", r.forge.Calls("PUT"))
	}
}

// Registration adopts only the CI user and team it made.
func TestRegisterRefusesForeignCIUserOrTeam(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	mallory := r.forge.AddUser("ci-demo-app", "mallory-pw")
	r.forge.Edit(func() { mallory.Email = "mallory@example.com" })
	if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil || !strings.Contains(err.Error(), "a user ci-demo-app exists that registration did not make") {
		t.Fatalf("foreign user = %v", err)
	}
	if r.minted() != 0 {
		t.Fatalf("minted for a foreign user: %d", r.minted())
	}

	r = newRegisterRig(t, "register", registerDemoFile(""))
	r.forge.AddOrg("demo-app", projectsUser)
	r.forge.AddTeam("demo-app", forgetest.Team{Name: "ci", Permission: "write", UnitsMap: map[string]string{"repo.code": "write", "repo.packages": "write"}})
	if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil || !strings.Contains(err.Error(), "a team ci exists in demo-app with more than package write") {
		t.Fatalf("foreign team = %v", err)
	}
	if teams := r.forge.Teams("demo-app"); r.minted() != 0 || len(teams) != 1 || len(teams[0].Members) != 0 {
		t.Fatalf("used a foreign team: %d tokens, teams %+v", r.minted(), teams)
	}
}

// ReconcileAll gives each file its row, logs it once, and passes a row
// without a file by.
func TestReconcileAllMakesTheRows(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"gone"}); err != nil {
		t.Fatal(err)
	}
	r.reg.ReconcileAll(t.Context()) // #nosec G104 -- the fixture's seed projects have no repositories here
	if n := strings.Count(r.log.String(), "project demo-app: row: created from projects/demo-app.yaml\n"); n != 1 ||
		!strings.Contains(r.log.String(), "project gone: no file projects/gone.yaml") {
		t.Fatalf("rows made %d times:\n%s", n, r.log)
	}
	if r.row(t).PullToken == "" {
		t.Fatal("ReconcileAll did not register the project")
	}
	r.log.Reset()
	r.reg.ReconcileAll(t.Context()) // #nosec G104 -- as above
	if strings.Contains(r.log.String(), "row: created") {
		t.Fatalf("a second pass created a row again:\n%s", r.log)
	}
}
