package projects_test

import (
	"encoding/base64"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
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
// hook, collaborators, protection, deploy key and Actions secrets from
// nothing; main's first commit brings deploy; a third run
// changes nothing.
func TestRegisterMakesTheProjectAndSettles(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	p := r.register(t)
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
	if !reflect.DeepEqual(main["push_whitelist_usernames"], []any{"sebastian", "factory-merge"}) || !reflect.DeepEqual(main["merge_whitelist_usernames"], []any{"sebastian", "factory-merge"}) ||
		!reflect.DeepEqual(main["approvals_whitelist_username"], []any{"sebastian", "factory-gate"}) ||
		main["required_approvals"] != float64(0) || main["apply_to_admins"] != true || main["enable_push_whitelist"] != true {
		t.Errorf("main's protection = %v: want auto to need no approval, sebastian and the merge bot alone to push and merge, the gate to approve, admins bound", main)
	}
	// the roll's key alone is writable; the gate's is read-only
	roll := slices.DeleteFunc(slices.Clone(repo.Keys), func(k forgetest.DeployKey) bool { return k.Title != "factory-roll" })
	if len(roll) != 1 || roll[0].ReadOnly {
		t.Errorf("the roll's deploy key = %+v, want one writable", roll)
	}
	if got := r.forge.Branches(registerRepo); len(got) != 0 {
		t.Fatalf("branches = %v before main's first commit", got)
	}

	sha := r.forge.Commit(registerRepo, "main", "first", map[string]string{".forgejo/workflows/ci.yml": readsRegistry})
	r.log.Reset()
	r.register(t)
	deploy := r.forge.Repo(registerRepo).Protections["deploy"]
	if r.forge.Branch(registerRepo, "deploy") != sha || deploy["push_whitelist_deploy_keys"] != true || !reflect.DeepEqual(deploy["push_whitelist_usernames"], []any{projectsUser}) || deploy["enable_push_whitelist"] != true ||
		deploy["apply_to_admins"] != true || deploy["protected_file_patterns"] != projects.ProtectedWorkflows {
		t.Errorf("deploy = %q, protection %v: want main's commit, pushable by factoryd and the deploy key, workflows protected", r.forge.Branch(registerRepo, "deploy"), deploy)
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

// readsRegistry is a workflow from before the logins of one run.
const readsRegistry = "env:\n  PASSWORD: ${{ secrets.REGISTRY_PASSWORD }}\n"

// Once no workflow on main reads the Actions secrets that registration made,
// the reconcile deletes them with the roll's key and the store's token, reads
// back that none is left, and settles. A secret of the project's own stays.
// While a run of an earlier commit is not over, all of them stay.
func TestTheStaticLoginsGoWithTheLastWorkflowThatReadsThem(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.existing(map[string]string{".forgejo/workflows/ci.yml": readsRegistry})
	r.register(t)
	all := []string{"DEPLOY_KEY", "FACTORY_READ_TOKEN", "FACTORY_SSH_HOST_KEY", "MINE", "REGISTRY_PASSWORD", "REGISTRY_USER", "STAGING_SECRETS", "STAGING_URL"}
	repo := r.forge.Repo(registerRepo)
	r.forge.Edit(func() { repo.Secrets["MINE"] = "x" })
	if got := registerSecretNames(r); !slices.Equal(got, all) {
		t.Fatalf("Actions secrets %v, want %v", got, all)
	}
	old := r.forge.Branch(registerRepo, "main")
	run := r.forge.AddRun(registerRepo, forgetest.Run{Event: "push", TriggerEvent: "push", CommitSHA: old, Status: "running", EventPayload: `{"ref":"refs/heads/main"}`})
	r.forge.Commit(registerRepo, "main", "Template update", map[string]string{".forgejo/workflows/ci.yml": "env:\n  OWN: ${{ secrets.MINE }}\n"})
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if got := registerSecretNames(r); !slices.Equal(got, all) {
		t.Errorf("while the run of an earlier commit runs: %v, want all", got)
	}
	r.forge.Edit(func() { run.Status = "success" })
	if left, read, err := r.reg.StaticLogins(t.Context()); err != nil || read != 1 || !slices.Equal(left, []string{
		"project demo-app: Forgejo holds DEPLOY_KEY, FACTORY_READ_TOKEN, FACTORY_SSH_HOST_KEY, REGISTRY_PASSWORD, REGISTRY_USER, STAGING_SECRETS, STAGING_URL, the deploy key factory-roll, the token registry"}) {
		t.Errorf("before the removal: %q of %d projects, %v", left, read, err)
	}
	r.forge.Edit(func() { delete(repo.Secrets, "REGISTRY_PASSWORD") }) // by hand: its token goes all the same
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if left, read, err := r.reg.StaticLogins(t.Context()); err != nil || read != 1 || len(left) != 0 {
		t.Errorf("after the removal: %q of %d projects, %v", left, read, err)
	}
	if got := registerSecretNames(r); !slices.Equal(got, []string{"MINE"}) {
		t.Errorf("Actions secrets %v, want the project's own alone", got)
	}
	for _, k := range r.forge.Repo(registerRepo).Keys {
		if k.Title == "factory-roll" {
			t.Error("the roll's deploy key is still there")
		}
	}
	for _, tok := range r.forge.Tokens("ci-demo-app") {
		if tok.Name != "pull" {
			t.Errorf("the CI user holds the token %s, want pull alone", tok.Name)
		}
	}
	if p := r.row(t); p.ReadTokenHash != "" || p.PullToken == "" {
		t.Errorf("the row's read token hash %q, pull token set %v", p.ReadTokenHash, p.PullToken != "")
	}
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	r.wantSettled(t)

	// the way back: a workflow that reads them again gets them all again
	r.forge.Commit(registerRepo, "main", "Template update", map[string]string{".forgejo/workflows/ci.yml": readsRegistry})
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if got := registerSecretNames(r); !slices.Equal(got, all) {
		t.Errorf("Actions secrets %v, want %v again", got, all)
	}
	if left, _, err := r.reg.StaticLogins(t.Context()); err != nil || len(left) != 2 ||
		left[0] != "project demo-app: a workflow on main reads them: merge its card Template update, or correct the workflow" {
		t.Errorf("on the way back: %q, %v", left, err)
	}
}

// The merge of the card Template update ends the static logins and clears the
// way for the template's next change, whose pull request the next pass opens.
// Any other merge does neither.
func TestTheMergeOfATemplateUpdateReconcilesTheProject(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.existing(map[string]string{".forgejo/workflows/ci.yml": readsRegistry})
	r.register(t)
	r.reg.Cards = nil
	r.record(t, registerDemoFile("template: mini\n"))
	fork := projectsUser + "/demo-app"
	pass := func() {
		t.Helper()
		if _, err := r.reg.TemplateUpdates(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	merged := func(headRepo, branch string) {
		t.Helper()
		if err := r.reg.PullMerged(t.Context(), registerRepo, headRepo, branch); err != nil {
			t.Fatalf("%v\n%s", err, r.log)
		}
	}
	pass()
	pr := r.forge.Issue(registerRepo, 1)
	if pr == nil || pr.Pull == nil {
		t.Fatalf("no template update:\n%s", r.log)
	}
	ci, _ := r.forge.File(fork, projects.TemplateUpdateBranch, ".forgejo/workflows/ci.yml")
	r.forge.Commit(registerRepo, "main", "Template update", map[string]string{".forgejo/workflows/ci.yml": ci})
	r.forge.Edit(func() { pr.State, pr.Pull.Merged = "closed", true })

	merged(fork, "factory/other")
	merged("mallory/demo-app", projects.TemplateUpdateBranch)
	if got := registerSecretNames(r); len(got) != 7 || r.forge.Branch(fork, projects.TemplateUpdateBranch) == "" {
		t.Fatalf("after other merges: Actions secrets %v, want all seven, and the branch", got)
	}
	merged(fork, projects.TemplateUpdateBranch)
	if got := registerSecretNames(r); len(got) != 0 || r.forge.Branch(fork, projects.TemplateUpdateBranch) != "" {
		t.Fatalf("Actions secrets %v, want none, and no branch", got)
	}

	r.files["templates/mini/.forgejo/roll.sh"] = []byte("#!/bin/sh\nexit 0\n")
	r.record(t, registerDemoFile("template: mini\n"))
	pass()
	if next := r.forge.Issue(registerRepo, 2); next == nil || next.State != "open" {
		t.Fatalf("the template's next change waits for another pass:\n%s", r.log)
	}
	// the merge's webhook sent again
	merged(fork, projects.TemplateUpdateBranch)
	if r.forge.Branch(fork, projects.TemplateUpdateBranch) == "" {
		t.Error("the open pull request lost its branch")
	}
}

// A run of an earlier commit counts on whatever page Forgejo lists it.
func TestAStuckRunOnALaterPageKeepsTheStaticLogins(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.existing(map[string]string{".forgejo/workflows/ci.yml": readsRegistry})
	r.register(t)
	push := forgetest.Run{Event: "push", TriggerEvent: "push", EventPayload: `{"ref":"refs/heads/main"}`, CommitSHA: r.forge.Branch(registerRepo, "main"), Status: "running"}
	r.forge.AddRun(registerRepo, push)
	push.Status = "success"
	for range 25 {
		r.forge.AddRun(registerRepo, push)
	}
	r.forge.Commit(registerRepo, "main", "Template update", map[string]string{".forgejo/workflows/ci.yml": "on: push\n"})
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if got := registerSecretNames(r); len(got) != 7 {
		t.Errorf("Actions secrets %v, want all seven while the run goes on", got)
	}
}

// Each pass names the Actions secrets that a human set, on one line and without
// a value.
func TestEachReconcileNamesAHumansActionsSecrets(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	repo := r.forge.Repo(registerRepo)
	r.forge.Edit(func() { repo.Secrets["MINE"], repo.Secrets["OTHER"] = "value-one", "value-two" })
	for range 2 {
		r.log.Reset()
		if err := r.reconcile(t); err != nil {
			t.Fatal(err)
		}
		const want = "actions secrets MINE, OTHER, which the factory does not set and a workflow on any branch can read: no change"
		if n := strings.Count(r.log.String(), " which the factory does not set"); n != 1 || !slices.Contains(r.lines(), want) {
			t.Errorf("%d such lines, want one %q:\n%s", n, want, r.log)
		}
		if strings.Contains(r.log.String(), "value-") {
			t.Errorf("a value was logged:\n%s", r.log)
		}
	}
}

// The smoke test's masks cover a value with a quote, a percent sign or line
// breaks, whose short lines stay readable.
func TestStagingSecretsMaskEachValue(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	flux := func(name, key, value string) {
		r.kube.Put("/api/v1/namespaces/demo-staging/secrets/"+name, `{"type":"Opaque","metadata":{"name":"`+name+`","labels":{"kustomize.toolkit.fluxcd.io/name":"demo-app","kustomize.toolkit.fluxcd.io/namespace":"demo-staging"}},"data":{"`+key+`":"`+base64.StdEncoding.EncodeToString([]byte(value))+`"}}`)
	}
	flux("a", "QUOTED", "it's 5%")
	flux("b", "PEM", "{\nline one\r\nline two\rline %0D\n}\n")
	lines, masks, err := r.reg.StagingSecrets(t.Context(), "demo-app")
	if err != nil {
		t.Fatal(err)
	}
	token := r.secret(t, "demo-staging", "demo-write-token")["token"]
	if want := "::add-mask::" + token + "\n::add-mask::it's 5%\n::add-mask::line one\n::add-mask::line two\n::add-mask::line %0D\n"; masks != want {
		t.Errorf("masks %q, want %q", masks, want)
	}
	if !strings.Contains(lines, "QUOTED='it'\\''s 5%'\n") {
		t.Errorf("lines %q", lines)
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
		r := newRegisterRig(t, registerDemoFile(""))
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
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	r.forge.AddUser("alice", "alice-pw")
	r.record(t, strings.NewReplacer("merge_rule: auto", "merge_rule: human", `quota: {cpu: "2", memory: 4Gi, storage: 10Gi}`, `quota: {cpu: "1", memory: 2Gi, storage: 5Gi}`).
		Replace(registerDemoFile("approvers: [sebastian, alice]\n")))
	r.reg.WebhookSecret = "re-seeded"
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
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
	r := newRegisterRig(t, registerDemoFile("approvers: [bob]\n"))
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
	calls := len(r.forge.Calls())
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if got := r.forge.Calls(); len(got) != calls {
		t.Errorf("a settled reconcile wrote %v", got[calls:])
	}
}

// --rotate mints every token again, revokes the old ones and rewrites the
// registry secrets.
func TestRegisterRotates(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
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

// Registration adopts only the organisation, CI user and team it made: an
// organisation factory-projects does not own stops it before anything is
// written.
func TestRegisterAdoptsOnlyWhatItMade(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.forge.AddOrg("demo-app", "mallory")
	if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil {
		t.Fatal("registered into a foreign organisation")
	}
	if got := r.forge.Calls(); len(got) != 0 {
		t.Fatalf("wrote %v", got)
	}

	r = newRegisterRig(t, registerDemoFile(""))
	mallory := r.forge.AddUser("ci-demo-app", "mallory-pw")
	r.forge.Edit(func() { mallory.Email = "mallory@example.com" })
	if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil {
		t.Fatal("adopted a foreign CI user")
	}
	if r.minted() != 0 {
		t.Fatalf("minted for a foreign user: %d", r.minted())
	}

	r = newRegisterRig(t, registerDemoFile(""))
	r.forge.AddOrg("demo-app", projectsUser)
	r.forge.AddTeam("demo-app", forgetest.Team{Name: "ci", Permission: "write", UnitsMap: map[string]string{"repo.code": "write", "repo.packages": "write"}})
	if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil {
		t.Fatal("adopted a foreign team")
	}
	if teams := r.forge.Teams("demo-app"); r.minted() != 0 || len(teams) != 1 || len(teams[0].Members) != 0 {
		t.Fatalf("used a foreign team: %d tokens, teams %+v", r.minted(), teams)
	}
}
