package policy_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Registration's rules on a factory project's file (review-task65's among
// them), and what a seed project may not say.
func TestProjectConfigValidate(t *testing.T) {
	demo := func() policy.ProjectConfig {
		return policy.ProjectConfig{Repository: "demo-app/demo-app", MergeRule: policy.MergeAuto, Autonomy: policy.AutonomyAutonomous, Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder,
			Namespaces: []string{"demo-staging", "demo-prod"},
			Environments: []policy.Environment{{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.example.org"},
				{Namespace: "demo-prod", Path: "deploy/prod", Hostname: "demo.example.org"}},
			Quota: &policy.Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"}, Secrets: []string{"demo-write-token/token"}}
	}
	if err := demo().Validate("demo-app"); err != nil {
		t.Fatalf("demo-app: %v", err)
	}
	for autonomy, want := range map[string]bool{"": false, policy.AutonomyManual: false, policy.AutonomyAssisted: false, policy.AutonomyAutonomous: true} {
		p := demo()
		p.Autonomy = autonomy
		err := p.Validate("demo-app")
		if (err == nil) != want || (err != nil && !strings.Contains(err.Error(), "set autonomy: autonomous for full auto, or merge_rule: human")) {
			t.Errorf("merge_rule auto at autonomy %q: %v, want ok %v", autonomy, err, want)
		}
		p.MergeRule = policy.MergeHuman
		if err := p.Validate("demo-app"); err != nil {
			t.Errorf("merge_rule human at autonomy %q: %v", autonomy, err)
		}
	}
	withEgress := demo()
	withEgress.Egress = []string{"api.example.com", "hooks.example.org"}
	if err := withEgress.Validate("demo-app"); err != nil {
		t.Fatalf("demo-app with egress: %v", err)
	}
	withChat := policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Tokens: &policy.SeedTokens{Read: policy.SecretConfig, Chat: policy.SecretChat}}
	if err := withChat.Validate("x"); err != nil {
		t.Fatalf("seed with tokens.chat forgejo-chat: %v", err)
	}
	for name, tc := range map[string]struct {
		file   string
		change func(*policy.ProjectConfig)
		want   string
	}{
		"name upper":    {"Demo", func(p *policy.ProjectConfig) {}, "the file name"},
		"name factory":  {"factory-x", func(p *policy.ProjectConfig) { p.Repository = "factory-x/factory-x" }, "not factory-*"},
		"name flux":     {"flux-system", func(p *policy.ProjectConfig) { p.Repository = "flux-system/flux-system" }, "not factory-*, flux-system, sf or upstream"},
		"name sf":       {"sf", func(p *policy.ProjectConfig) { p.Repository = "sf/sf" }, "not factory-*, flux-system, sf or upstream"},
		"name upstream": {"upstream", func(p *policy.ProjectConfig) { p.Repository = "upstream/upstream" }, "not factory-*, flux-system, sf or upstream"},
		"too long":      {strings.Repeat("a", 38), func(p *policy.ProjectConfig) {}, "the file name"},
		"repository":    {"demo-app", func(p *policy.ProjectConfig) { p.Repository = "demo-app" }, "owner/name in lower case"},
		"in sf":         {"demo-app", func(p *policy.ProjectConfig) { p.Repository = "sf/demo-app" }, "its own organisation"},
		// review-task65 I2: Forgejo folds case, so this would name the infra repo
		"folded":            {"demo-app", func(p *policy.ProjectConfig) { p.Repository = "sf/AI-Software-Factory-Infra" }, "owner/name in lower case"},
		"kube namespace":    {"demo-app", func(p *policy.ProjectConfig) { p.Namespaces = []string{"kube-system"}; p.Environments = nil }, `namespace "kube-system"`},
		"factory namespace": {"demo-app", func(p *policy.ProjectConfig) { p.Namespaces = []string{"factory"}; p.Environments = nil }, `namespace "factory"`},
		"task namespace":    {"demo-app", func(p *policy.ProjectConfig) { p.Namespaces = []string{"factory-agents-x"}; p.Environments = nil }, `namespace "factory-agents-x"`},
		"twice":             {"demo-app", func(p *policy.ProjectConfig) { p.Namespaces = []string{"a", "a"}; p.Environments = nil }, `namespace "a": a distinct DNS label`},
		"env path abs":      {"demo-app", func(p *policy.ProjectConfig) { p.Environments[0].Path = "/deploy" }, "path"},
		"host twice":        {"demo-app", func(p *policy.ProjectConfig) { p.Environments[1].Hostname = p.Environments[0].Hostname }, "a distinct DNS name"},
		"env twice":         {"demo-app", func(p *policy.ProjectConfig) { p.Environments[1].Namespace = "demo-staging" }, `environment "demo-staging": given twice`},
		"quota":             {"demo-app", func(p *policy.ProjectConfig) { p.Quota.CPU = "two" }, "quota.cpu"},
		"egress wildcard":   {"demo-app", func(p *policy.ProjectConfig) { p.Egress = []string{"*"} }, `egress "*": a distinct DNS name`},
		"egress address":    {"demo-app", func(p *policy.ProjectConfig) { p.Egress = []string{"10.0.0.1"} }, `egress "10.0.0.1": a distinct DNS name`},
		"egress twice":      {"demo-app", func(p *policy.ProjectConfig) { p.Egress = []string{"api.example.com", "api.example.com"} }, `egress "api.example.com": a distinct DNS name`},
		"seed egress": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Egress: []string{"api.example.com"}, Tokens: &policy.SeedTokens{Read: policy.SecretConfig}}
		}, "objects seed: egress"},
		"seed quota": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Quota: &policy.Quota{"1", "1Gi", "1Gi"}, Tokens: &policy.SeedTokens{Read: policy.SecretConfig}}
		}, "objects seed: environments, quota and secrets"},
		"seed secrets": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Secrets: []string{"a/b"}, Tokens: &policy.SeedTokens{Read: policy.SecretConfig}}
		}, "objects seed: environments, quota and secrets"},
		"approver no login": {"demo-app", func(p *policy.ProjectConfig) { p.Approvers = []string{"no spaces here"} }, `approvers "no spaces here": distinct Forgejo user names`},
		"approver twice":    {"demo-app", func(p *policy.ProjectConfig) { p.Approvers = []string{"bob", "bob"} }, `approvers "bob": distinct Forgejo user names`},
		"approver dots":     {"demo-app", func(p *policy.ProjectConfig) { p.Approvers = []string{"x."} }, `approvers "x.": distinct Forgejo user names`},
		"seed unknown merge": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, Tokens: &policy.SeedTokens{Read: policy.SecretConfig, Actions: policy.SecretCIRegistrar, Merge: "root"}}
		}, `tokens.merge "root"`},
		// it reads the repository and re-runs no job there
		"seed actions names the config token": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Tokens: &policy.SeedTokens{Read: policy.SecretConfig, Actions: policy.SecretConfig}}
		}, `tokens.actions "forgejo-config": want one of [forgejo-ci-registrar forgejo-merge forgejo-chat]`},
		"seed unknown gate": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeAuto, Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, Tokens: &policy.SeedTokens{Read: policy.SecretConfig, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge, Gate: "root"}}
		}, `tokens.gate "root": want forgejo-gate`},
		// each token key takes its own secrets: the gate's approves, the
		// merge token merges, and neither stands in for the other
		"seed gate names the merge token": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeAuto, Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, Tokens: &policy.SeedTokens{Read: policy.SecretConfig, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge, Gate: policy.SecretMerge}}
		}, `tokens.gate "forgejo-merge": want forgejo-gate`},
		"seed chat names the gate token": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Tokens: &policy.SeedTokens{Read: policy.SecretConfig, Chat: policy.SecretGate}}
		}, `tokens.chat "forgejo-gate": want forgejo-chat`},
		"seed merge names the gate token": {"x", func(p *policy.ProjectConfig) {
			*p = policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeAuto, Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, Tokens: &policy.SeedTokens{Read: policy.SecretConfig, Actions: policy.SecretCIRegistrar, Merge: policy.SecretGate}}
		}, `tokens.merge "forgejo-gate": want one of [forgejo-ci-registrar forgejo-merge forgejo-config]`},
	} {
		t.Run(name, func(t *testing.T) {
			p := demo()
			tc.change(&p)
			if err := p.Validate(tc.file); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
	seed := policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Namespaces: []string{"factory"},
		Tokens: &policy.SeedTokens{Read: policy.SecretConfig}}
	if err := seed.Validate("x"); err != nil {
		t.Fatalf("a seed project in a factory namespace: %v", err)
	}
}

// A customer project is its own Forgejo organisation, so its companions
// are that organisation's repositories: its gate holds no key to another
// owner's.
func TestACustomerCompanionOfAnotherOwnerIsRefused(t *testing.T) {
	acme := policy.ProjectConfig{Repository: "acme/acme", MergeRule: policy.MergeHuman, Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder,
		Companions: []policy.Companion{{Repository: "other/lib"}}}
	err := acme.Validate("acme")
	if err == nil || !strings.Contains(err.Error(), "companion other/lib belongs to another owner: a project reads only repositories of its own owner") {
		t.Fatalf("err = %v, want one naming the companion of another owner", err)
	}
}

func TestProjectPartsValidate(t *testing.T) {
	infra := func(parts ...policy.Part) policy.ProjectConfig {
		return policy.ProjectConfig{Repository: "sf/x", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, Tokens: &policy.SeedTokens{Read: policy.SecretConfig}, Parts: parts,
			Routines: []policy.Routine{{Name: "update", Title: "Update", Files: policy.FilesPullRequest, Pass: policy.PassUpdate, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}}}}
	}
	cache, paths := policy.Part{Name: "cache", Paths: []string{"k8s/cache"}}, []string{"k8s/db"}
	if err := infra(cache, policy.Part{Name: "db", Paths: paths, Needs: "cache", Data: policy.DataMajor, Restore: policy.RestoreProven},
		policy.Part{Name: "flux", Paths: []string{"k8s/flux"}, Data: policy.DataPatch}, policy.Part{Name: "talos", Paths: []string{"k8s/talos"}, NodeJob: true}, policy.Part{Name: "runner", ByHand: true}).Validate("x"); err != nil {
		t.Fatalf("a project without agents that updates its parts: %v", err)
	}
	for name, tc := range map[string]struct {
		parts []policy.Part
		want  string
	}{
		"no parts and no agents":          {nil, "Only a project with parts runs it without agents"},
		"no paths":                        {[]policy.Part{{Name: "db"}}, "part db: no paths: only a part with by_hand may have none"},
		"by hand with data":               {[]policy.Part{{Name: "db", ByHand: true, Data: policy.DataMinor}}, "part db: by_hand says that a human moves the part, so leave data, restore and node_job out"},
		"data at no version step":         {[]policy.Part{{Name: "db", Paths: paths, Data: "digest"}}, `part db: data "digest": write patch, minor or major`},
		"a restore that is not proven":    {[]policy.Part{{Name: "db", Paths: paths, Data: policy.DataMinor, Restore: "planned"}}, `part db: restore "planned": write proven, or leave it out while no restore was proven`},
		"a restore without data":          {[]policy.Part{{Name: "db", Paths: paths, Restore: policy.RestoreProven}}, "part db: restore says that the part's data comes back, and the part names no data"},
		"a node job with data":            {[]policy.Part{{Name: "talos", Paths: paths, NodeJob: true, Data: policy.DataMinor}}, "part talos: node_job moves the nodes, which hold no part's data: leave data out"},
		"a node job of another part":      {[]policy.Part{{Name: "db", Paths: paths, NodeJob: true}}, "part db: node_job: the job node-update moves only talos and kubernetes"},
		"needs a part that a human moves": {[]policy.Part{{Name: "runner", ByHand: true}, {Name: "db", Paths: paths, Needs: "runner"}}, `part db: needs "runner", which is no part above it that the factory moves`},
	} {
		t.Run(name, func(t *testing.T) {
			if err := infra(tc.parts...).Validate("x"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

func TestACustomerCompanionOfItsOwnerPasses(t *testing.T) {
	acme := policy.ProjectConfig{Repository: "acme/acme", MergeRule: policy.MergeHuman, Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder,
		Companions: []policy.Companion{{Repository: "acme/zu"}, {Repository: "acme/lib", Sandbox: true}}}
	if err := acme.Validate("acme"); err != nil {
		t.Fatalf("a customer project with companions of its own owner: %v", err)
	}
	if got, want := acme.ReadRepositories(), []string{"acme/acme", "acme/lib", "acme/zu"}; !slices.Equal(got, want) {
		t.Errorf("ReadRepositories = %v, want %v", got, want)
	}
}

// A main run with a prod environment ends with a job of up to 45 minutes, so its
// stall bound is an hour. A bound in the project file stays.
func TestTheStallBoundLeavesRoomForThePromoteJob(t *testing.T) {
	staging, prod := policy.Environment{Path: "deploy/staging"}, policy.Environment{Path: "deploy/prod"}
	for name, tc := range map[string]struct {
		envs []policy.Environment
		file time.Duration
		want time.Duration
	}{
		"staging alone":    {[]policy.Environment{staging}, 0, 30 * time.Minute},
		"prod":             {[]policy.Environment{staging, prod}, 0, time.Hour},
		"the file's bound": {[]policy.Environment{staging, prod}, 24 * time.Hour, 24 * time.Hour},
	} {
		p := policy.ProjectConfig{Environments: tc.envs, Chain: policy.ChainConfig{Stall: tc.file}}
		if got := p.ResolvedChain().Stall; got != tc.want {
			t.Errorf("%s: stall %s, want %s", name, got, tc.want)
		}
	}
}
