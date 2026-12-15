package projects_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
