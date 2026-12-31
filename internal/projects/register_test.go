package projects_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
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
// hook, collaborators and protection from nothing, and no Actions secret; main's first commit brings deploy; a third run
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
	if got := registerSecretNames(r); len(got) != 0 {
		t.Errorf("Actions secrets = %v, want none", got)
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
	for _, k := range repo.Keys {
		if !k.ReadOnly {
			t.Errorf("the deploy key %q may write", k.Title)
		}
	}
	if got := r.forge.Branches(registerRepo); len(got) != 0 {
		t.Fatalf("branches = %v before main's first commit", got)
	}

	sha := r.forge.Commit(registerRepo, "main", "first", map[string]string{"README.md": "demo\n"})
	r.log.Reset()
	r.register(t)
	deploy := r.forge.Repo(registerRepo).Protections["deploy"]
	if r.forge.Branch(registerRepo, "deploy") != sha || deploy["push_whitelist_deploy_keys"] != false || !reflect.DeepEqual(deploy["push_whitelist_usernames"], []any{projectsUser}) || deploy["enable_push_whitelist"] != true ||
		deploy["apply_to_admins"] != true || deploy["protected_file_patterns"] != projects.ProtectedWorkflows {
		t.Errorf("deploy = %q, protection %v: want main's commit, pushable by factoryd alone, workflows protected", r.forge.Branch(registerRepo, "deploy"), deploy)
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

// The merge of the card Template update reconciles the project, whose page then
// no longer names the old workflow, and clears the way for the template's next
// change, whose pull request the next pass opens. Any other merge does neither.
func TestTheMergeOfATemplateUpdateReconcilesTheProject(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.existing(map[string]string{".forgejo/workflows/ci.yml": "on: push\n"})
	r.register(t)
	r.forge.Commit(registerRepo, "main", "old", map[string]string{".forgejo/workflows/ci.yml": "env:\n  PASSWORD: ${{ secrets.REGISTRY_PASSWORD }}\n"})
	if err := r.reconcile(t); err == nil {
		t.Fatal("the old workflow passed the reconcile")
	}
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
	if r.reg.ReconcileError("demo-app") == "" || r.forge.Branch(fork, projects.TemplateUpdateBranch) == "" {
		t.Fatal("another merge reconciled the project or deleted the branch")
	}
	merged(fork, projects.TemplateUpdateBranch)
	if got := r.reg.ReconcileError("demo-app"); got != "" || r.forge.Branch(fork, projects.TemplateUpdateBranch) != "" {
		t.Fatalf("the page shows %q; want no error, and no branch", got)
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

// A workflow on main that reads an Actions secret the factory no longer sets
// cannot deploy, and the reconcile says so.
func TestAWorkflowThatReadsAnOldSecretFailsTheReconcile(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.existing(map[string]string{".forgejo/workflows/ci.yml": "env:\n  A: ${{ secrets.MINE }}\n"})
	r.register(t)
	r.forge.Commit(registerRepo, "main", "own", map[string]string{".forgejo/workflows/own.yml": "env:\n  A: ${{ secrets['DEPLOY_KEY'] }}\n"})
	const want = "a workflow on main reads Actions secrets that the factory does not set"
	if err := r.reconcile(t); err == nil || !strings.Contains(r.reg.ReconcileError("demo-app"), want) {
		t.Errorf("reconcile %v, the page shows %q; want %q", err, r.reg.ReconcileError("demo-app"), want)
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

// --rotate mints every token again and revokes the old ones.
func TestRegisterRotates(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	before := r.register(t)
	r.forge.Reset()
	after, err := r.reg.Register(t.Context(), "demo-app", true)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if r.minted() != 5 {
		t.Fatalf("%d tokens live after a rotate, want the 5 new ones (old ones revoked)", r.minted())
	}
	for name, pair := range map[string][2]string{"pull": {before.PullToken, after.PullToken}, "git": {before.GitToken, after.GitToken}, "merge": {before.MergeToken, after.MergeToken},
		"gate": {before.GateToken, after.GateToken}, "chat": {before.ChatToken, after.ChatToken}} {
		if pair[1] == "" || pair[0] == pair[1] {
			t.Errorf("%s token before %q, after %q", name, pair[0], pair[1])
		}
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

// Each reconcile of all projects names a project whose file left the
// configuration while its row stays, with the activation of the first
// configuration without the file, however many follow, and names none once the
// file is back.
func TestTheReconcileNamesAProjectWhoseFileIsGone(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	var gone map[string]time.Time
	r.reg.GoneAlerts = func(_ context.Context, names map[string]time.Time, _ time.Time) error {
		gone = names
		return nil
	}
	reconcile := func(file string) {
		t.Helper()
		gone = nil
		r.record(t, file)
		_ = r.reg.ReconcileAll(t.Context()) // the other projects' objects are none of this test's
	}
	reconcile("")
	var left time.Time
	if err := r.store.DB().QueryRowContext(t.Context(), `SELECT activated_at FROM policy_activations ORDER BY id DESC LIMIT 1`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if len(gone) != 1 || !gone["demo-app"].Equal(left) {
			t.Fatalf("without the file the reconcile names %v, want demo-app since %s", gone, left)
		}
		reconcile("")
	}
	reconcile(registerDemoFile(""))
	if len(gone) != 0 {
		t.Fatalf("with the file back the reconcile names %v, want none", gone)
	}
}

// With rows and no configuration ever in force, no project counts as one
// whose file left it.
func TestWithNoConfigurationNoFileIsGone(t *testing.T) {
	store := &projects.Store{PGStore: factorydtest.Store(t, "projects")}
	if _, err := store.EnsureProjectRows(t.Context(), []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	asked := false
	r := &projects.Registrar{Store: store, GoneAlerts: func(_ context.Context, gone map[string]time.Time, _ time.Time) error {
		if asked = true; len(gone) != 0 {
			t.Errorf("the reconcile names %v, want none", gone)
		}
		return nil
	}}
	if err := r.ReconcileAll(t.Context()); err != nil || !asked {
		t.Fatalf("the reconcile: %v, asked %t; want the pass asked with no project", err, asked)
	}
}
