package policy

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// A project's month cap may only tighten the policy's (fixture month_eur
// 50); 0 stops the project's spend; absent, the project has no cap of its
// own, nor has a repository no file names.
func TestProjectBudgetBounded(t *testing.T) {
	with := func(budget string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], budget...)
		return files
	}
	for name, tc := range map[string]struct{ budget, want string }{
		"negative": {"budget: {month_eur: -1}\n", "project demo-app: budget.month_eur must not be negative (0 stops the project's spend)"},
		"pool":     {"budget: {month_eur: 10, discretionary_eur: 5}\n", "field discretionary_eur not found in type policy.ProjectBudget"},
		"looser":   {"budget: {month_eur: 60}\n", "project demo-app: budget.month_eur 60 is looser than policy.yaml's budget.month_eur 50"},
		"empty":    {"budget: {}\n", "projects/demo-app.yaml: schema:"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseTree(with(tc.budget)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	for budget, want := range map[string]float64{"budget: {month_eur: 10}\n": 10, "budget: {month_eur: 0}\n": 0, "budget: {month_eur: 50}\n": 50, "": math.Inf(1)} {
		tree, err := ParseTree(with(budget))
		if err != nil {
			t.Fatalf("%q: %v", budget, err)
		}
		if name, eur := tree.ProjectCap("demo-app/demo-app"); name != "demo-app" || eur != want {
			t.Fatalf("%q: ProjectCap = (%q, %g), want (demo-app, %g)", budget, name, eur, want)
		}
	}
	tree, err := ParseTree(with("budget: {month_eur: 10}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if name, eur := tree.ProjectCap("nobody/nothing"); name != "" || !math.IsInf(eur, 1) {
		t.Fatalf("ProjectCap of a repository no file names = (%q, %g), want no cap", name, eur)
	}
	// a tree read back from Postgres is held to the same bound
	p := tree.Projects["demo-app"]
	p.Budget = &ProjectBudget{MonthEUR: 60}
	tree.Projects["demo-app"] = p
	if err := tree.Validate(); err == nil || !strings.Contains(err.Error(), "budget.month_eur 60 is looser") {
		t.Fatalf("Validate = %v, want the looser cap refused", err)
	}
}

// A project's card maximum may only tighten the policy's task_max_eur
// (here 15); the project schema lists it under budget.
func TestProjectCardMaximumBounded(t *testing.T) {
	with := func(budget string) map[string][]byte {
		files := fixtureTree(t)
		files["policy.yaml"] = []byte(strings.Replace(string(files["policy.yaml"]), "task_max_eur: 5", "task_max_eur: 15", 1))
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], budget...)
		return files
	}
	if _, err := ParseTree(with("budget: {month_eur: 50, task_max_eur: 20}\n")); err == nil ||
		!strings.Contains(err.Error(), "project demo-app: budget.task_max_eur 20 is looser than policy.yaml's budget.task_max_eur 15") {
		t.Fatalf("ParseTree error = %v, want the looser card maximum refused", err)
	}
	if _, err := ParseTree(with("budget: {month_eur: 50, task_max_eur: -1}\n")); err == nil || !strings.Contains(err.Error(), "projects/demo-app.yaml: schema:") {
		t.Fatalf("ParseTree error = %v, want the negative card maximum refused", err)
	}
	tree, err := ParseTree(with("budget: {month_eur: 50, task_max_eur: 15}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := tree.Projects["demo-app"].Budget; got == nil || got.TaskMaxEUR != 15 {
		t.Fatalf("budget = %+v, want task_max_eur 15", got)
	}
	budget := resolvedSchema(t, "project.schema.json").Schema().Properties["budget"]
	if p := budget.Properties["task_max_eur"]; p == nil || p.Description == "" || slices.Contains(budget.Required, "task_max_eur") {
		t.Fatalf("project schema budget = %+v, want an optional, described task_max_eur", budget)
	}
}

// A project's model key is "stronger" or absent; any other value refused.
func TestProjectModelStronger(t *testing.T) {
	with := func(model string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], model...)
		return files
	}
	tree, err := ParseTree(with("model: stronger\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := tree.Projects["demo-app"].Model; got != ModelStronger {
		t.Fatalf("Model = %q, want %q", got, ModelStronger)
	}
	tree, err = ParseTree(with(""))
	if err != nil {
		t.Fatal(err)
	}
	if got := tree.Projects["demo-app"].Model; got != "" {
		t.Fatalf("Model = %q, want empty (a project with no model key starts on the ladder's first rung)", got)
	}
	want := `project demo-app: model "fastest": want one of [stronger]`
	if _, err := ParseTree(with("model: fastest\n")); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ParseTree error = %v, want it to contain %q", err, want)
	}
}

// A project's model_alias_target is "scripted" or absent; an unknown or an
// empty value is refused. ModelAliases maps every alias of a key to it, and
// maps nothing for a file that leaves it out or for a repository no project
// file names.
func TestProjectModelAliasTarget(t *testing.T) {
	with := func(target string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], target...)
		return files
	}
	models := []string{"small", "big", "premium", "vision"}
	tree, err := ParseTree(with("model_alias_target: scripted\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"small": "scripted", "big": "scripted", "premium": "scripted", "vision": "scripted"}
	if got := tree.ModelAliases("demo-app/demo-app", models); !reflect.DeepEqual(got, want) {
		t.Fatalf("ModelAliases = %v, want %v", got, want)
	}
	if got := tree.ModelAliases("no-file/no-file", models); got != nil {
		t.Fatalf("ModelAliases of a repository no project file names = %v, want none", got)
	}
	if tree, err = ParseTree(with("")); err != nil {
		t.Fatal(err)
	}
	if got := tree.ModelAliases("demo-app/demo-app", models); got != nil {
		t.Fatalf("absent: ModelAliases = %v, want none", got)
	}
	for file, wantErr := range map[string]string{
		"model_alias_target: ''\n":    "validating /properties/model_alias_target: enum",
		"model_alias_target: cheap\n": `project demo-app: model_alias_target "cheap": want one of [scripted]`,
	} {
		if _, err := ParseTree(with(file)); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("ParseTree(%q) error = %v, want it to contain %q", file, err, wantErr)
		}
	}
}

func TestProjectDefaultAbsentTakesBuiltIns(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	want := ProjectDefault{Quota: Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"},
		Standing: Standing{ServerTypes: []string{}}}
	if got := d.Project(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Project() = %+v, want %+v", got, want)
	}
	env := d.DefaultEnvelope()
	if env.MonthlyEUR != 10 || !reflect.DeepEqual(env.Standing, want.Standing) {
		t.Fatalf("DefaultEnvelope() = %+v", env)
	}
}

const withProject = valid + `project_default:
  quota: {cpu: 1500m, memory: 3Gi, storage: 20Gi}
  standing: {monthly_eur: 12.5, server_types: [cx23], max_count: 1}
`

func TestProjectDefaultParsed(t *testing.T) {
	d, err := Parse([]byte(withProject))
	if err != nil {
		t.Fatal(err)
	}
	want := ProjectDefault{Quota: Quota{CPU: "1500m", Memory: "3Gi", Storage: "20Gi"},
		Standing: Standing{MonthlyEUR: 12.5, ServerTypes: []string{"cx23"}, MaxCount: 1}}
	if got := d.Project(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Project() = %+v, want %+v", got, want)
	}
	if got := d.DefaultEnvelope(); !reflect.DeepEqual(got.Standing, want.Standing) || got.MaxCount != 2 {
		t.Fatalf("DefaultEnvelope() = %+v", got)
	}
}

func TestProjectDefaultRejects(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"unknown key":       {valid + "project_default: {quota: {cpu: '1', memory: 1Gi, storage: 1Gi}, standing: {monthly_eur: 0, server_types: [], max_count: 0}, colour: red}\n", "colour"},
		"merge rule":        {strings.Replace(withProject, "project_default:\n", "project_default:\n  merge_rule: auto\n", 1), "merge_rule"},
		"quota missing":     {strings.Replace(withProject, "memory: 3Gi, ", "", 1), "quota.memory"},
		"quota not a size":  {strings.Replace(withProject, "storage: 20Gi", "storage: lots", 1), "quota.storage"},
		"standing negative": {strings.Replace(withProject, "monthly_eur: 12.5", "monthly_eur: -1", 1), "standing.monthly_eur"},
		"standing count":    {strings.Replace(withProject, "max_count: 1}", "max_count: -1}", 1), "standing.max_count"},
		"standing type":     {strings.Replace(withProject, "server_types: [cx23]", "server_types: ['']", 1), "standing.server_types"},
		"standing in task":  {strings.Replace(valid, "volume_max_gb: 20", "volume_max_gb: 20\n  standing: {monthly_eur: 1}", 1), "standing"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

func TestQuantity(t *testing.T) {
	for q, ok := range map[string]bool{"2": true, "1500m": true, "0.5": true, "4Gi": true, "10G": true, "": false, "4 Gi": false, "-1": false, "1e3": false, "Gi": false} {
		if got := Quantity(q); got != ok {
			t.Errorf("Quantity(%q) = %v, want %v", q, got, ok)
		}
	}
}

// A project's envelope and quota are its file's blocks, each absent one
// the policy's default.
func TestEnvelopeAndQuotaOf(t *testing.T) {
	tree, err := ParseTree(fixtureTree(t))
	if err != nil {
		t.Fatal(err)
	}
	d := tree.Document
	demo := Envelope{MonthlyEUR: 5, ServerTypes: []string{"cx23"}, MaxCount: 1, MaxLeaseHours: 2,
		Standing: Standing{MonthlyEUR: 3, ServerTypes: []string{"cx33"}, MaxCount: 1}}
	if got := tree.EnvelopeOf("demo-app/demo-app"); !reflect.DeepEqual(got, demo) {
		t.Fatalf("demo-app's envelope = %+v, want %+v", got, demo)
	}
	def := Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23"}, MaxCount: 2, MaxLeaseHours: 4, VolumeMaxGB: 20,
		Standing: Standing{MonthlyEUR: 5, ServerTypes: []string{"cx23", "cx33"}, MaxCount: 2}}
	for _, repo := range []string{"sf/ai-software-factory-code", "nobody/else"} {
		if got := tree.EnvelopeOf(repo); !reflect.DeepEqual(got, def) {
			t.Fatalf("%s's envelope = %+v, want the default %+v", repo, got, def)
		}
	}
	only := tree.Projects["demo-app"]
	only.Envelope = nil
	if got := d.EnvelopeOf(only); got.MonthlyEUR != 10 || !reflect.DeepEqual(got.Standing, demo.Standing) {
		t.Fatalf("a standing block alone = %+v", got)
	}
	if got := d.QuotaOf(tree.Projects["demo-app"]); got != (Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"}) {
		t.Fatalf("demo-app's quota = %+v", got)
	}
	if got := d.QuotaOf(tree.Projects["ai-software-factory-code"]); got != (Quota{CPU: "4", Memory: "8Gi", Storage: "20Gi"}) {
		t.Fatalf("code's quota = %+v", got)
	}
	if name, p, ok := tree.ProjectOf("sf/ai-software-factory-infra"); !ok || name != "ai-software-factory-infra" || p.Agents != AgentsNone {
		t.Fatalf("ProjectOf(sf/ai-software-factory-infra) = %s, %+v, %v", name, p, ok)
	}
}

// Registration's rules on a factory project's file (review-task65's among
// them), and what a seed project may not say.
func TestProjectConfigValidate(t *testing.T) {
	demo := func() ProjectConfig {
		return ProjectConfig{Repository: "demo-app/demo-app", MergeRule: MergeAuto, Autonomy: AutonomyAutonomous, Objects: ObjectsFactory, Agents: AgentsCoder,
			Namespaces: []string{"demo-staging", "demo-prod"},
			Environments: []Environment{{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.example.org"},
				{Namespace: "demo-prod", Path: "deploy/prod", Hostname: "demo.example.org"}},
			Quota: &Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"}, Secrets: []string{"demo-write-token/token"}}
	}
	if err := demo().Validate("demo-app"); err != nil {
		t.Fatalf("demo-app: %v", err)
	}
	for autonomy, want := range map[string]bool{"": false, AutonomyManual: false, AutonomyAssisted: false, AutonomyAutonomous: true} {
		p := demo()
		p.Autonomy = autonomy
		err := p.Validate("demo-app")
		if (err == nil) != want || (err != nil && !strings.Contains(err.Error(), "set autonomy: autonomous for full auto, or merge_rule: human")) {
			t.Errorf("merge_rule auto at autonomy %q: %v, want ok %v", autonomy, err, want)
		}
		p.MergeRule = MergeHuman
		if err := p.Validate("demo-app"); err != nil {
			t.Errorf("merge_rule human at autonomy %q: %v", autonomy, err)
		}
	}
	withEgress := demo()
	withEgress.Egress = []string{"api.example.com", "hooks.example.org"}
	if err := withEgress.Validate("demo-app"); err != nil {
		t.Fatalf("demo-app with egress: %v", err)
	}
	withChat := ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsNone, Tokens: &SeedTokens{Read: SecretConfig, Chat: SecretChat}}
	if err := withChat.Validate("x"); err != nil {
		t.Fatalf("seed with tokens.chat forgejo-chat: %v", err)
	}
	for name, tc := range map[string]struct {
		file   string
		change func(*ProjectConfig)
		want   string
	}{
		"name upper":    {"Demo", func(p *ProjectConfig) {}, "the file name"},
		"name factory":  {"factory-x", func(p *ProjectConfig) { p.Repository = "factory-x/factory-x" }, "not factory-*"},
		"name flux":     {"flux-system", func(p *ProjectConfig) { p.Repository = "flux-system/flux-system" }, "not factory-*, flux-system, sf or upstream"},
		"name sf":       {"sf", func(p *ProjectConfig) { p.Repository = "sf/sf" }, "not factory-*, flux-system, sf or upstream"},
		"name upstream": {"upstream", func(p *ProjectConfig) { p.Repository = "upstream/upstream" }, "not factory-*, flux-system, sf or upstream"},
		"too long":      {strings.Repeat("a", 38), func(p *ProjectConfig) {}, "the file name"},
		"repository":    {"demo-app", func(p *ProjectConfig) { p.Repository = "demo-app" }, "owner/name in lower case"},
		"in sf":         {"demo-app", func(p *ProjectConfig) { p.Repository = "sf/demo-app" }, "its own organisation"},
		// review-task65 I2: Forgejo folds case, so this would name the infra repo
		"folded":            {"demo-app", func(p *ProjectConfig) { p.Repository = "sf/AI-Software-Factory-Infra" }, "owner/name in lower case"},
		"kube namespace":    {"demo-app", func(p *ProjectConfig) { p.Namespaces = []string{"kube-system"}; p.Environments = nil }, `namespace "kube-system"`},
		"factory namespace": {"demo-app", func(p *ProjectConfig) { p.Namespaces = []string{"factory"}; p.Environments = nil }, `namespace "factory"`},
		"task namespace":    {"demo-app", func(p *ProjectConfig) { p.Namespaces = []string{"factory-agents-x"}; p.Environments = nil }, `namespace "factory-agents-x"`},
		"twice":             {"demo-app", func(p *ProjectConfig) { p.Namespaces = []string{"a", "a"}; p.Environments = nil }, `namespace "a": a distinct DNS label`},
		"env path abs":      {"demo-app", func(p *ProjectConfig) { p.Environments[0].Path = "/deploy" }, "path"},
		"host twice":        {"demo-app", func(p *ProjectConfig) { p.Environments[1].Hostname = p.Environments[0].Hostname }, "a distinct DNS name"},
		"env twice":         {"demo-app", func(p *ProjectConfig) { p.Environments[1].Namespace = "demo-staging" }, `environment "demo-staging": given twice`},
		"quota":             {"demo-app", func(p *ProjectConfig) { p.Quota.CPU = "two" }, "quota.cpu"},
		"egress wildcard":   {"demo-app", func(p *ProjectConfig) { p.Egress = []string{"*"} }, `egress "*": a distinct DNS name`},
		"egress address":    {"demo-app", func(p *ProjectConfig) { p.Egress = []string{"10.0.0.1"} }, `egress "10.0.0.1": a distinct DNS name`},
		"egress twice":      {"demo-app", func(p *ProjectConfig) { p.Egress = []string{"api.example.com", "api.example.com"} }, `egress "api.example.com": a distinct DNS name`},
		"seed egress": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsNone, Egress: []string{"api.example.com"}, Tokens: &SeedTokens{Read: SecretConfig}}
		}, "objects seed: egress"},
		"seed quota": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsNone, Quota: &Quota{"1", "1Gi", "1Gi"}, Tokens: &SeedTokens{Read: SecretConfig}}
		}, "objects seed: environments, quota and secrets"},
		"seed secrets": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsNone, Secrets: []string{"a/b"}, Tokens: &SeedTokens{Read: SecretConfig}}
		}, "objects seed: environments, quota and secrets"},
		"approver no login": {"demo-app", func(p *ProjectConfig) { p.Approvers = []string{"no spaces here"} }, `approvers "no spaces here": distinct Forgejo user names`},
		"approver twice":    {"demo-app", func(p *ProjectConfig) { p.Approvers = []string{"bob", "bob"} }, `approvers "bob": distinct Forgejo user names`},
		"approver dots":     {"demo-app", func(p *ProjectConfig) { p.Approvers = []string{"x."} }, `approvers "x.": distinct Forgejo user names`},
		"seed unknown merge": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsCoder, Tokens: &SeedTokens{Read: SecretConfig, Actions: SecretCIRegistrar, Merge: "root"}}
		}, `tokens.merge "root"`},
		"seed unknown gate": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeAuto, Objects: ObjectsSeed, Agents: AgentsCoder, Tokens: &SeedTokens{Read: SecretConfig, Actions: SecretCIRegistrar, Merge: SecretMerge, Gate: "root"}}
		}, `tokens.gate "root": want forgejo-gate`},
		// each token key takes its own secrets: the gate's approves, the
		// merge token merges, and neither stands in for the other
		"seed gate names the merge token": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeAuto, Objects: ObjectsSeed, Agents: AgentsCoder, Tokens: &SeedTokens{Read: SecretConfig, Actions: SecretCIRegistrar, Merge: SecretMerge, Gate: SecretMerge}}
		}, `tokens.gate "forgejo-merge": want forgejo-gate`},
		"seed chat names the gate token": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsNone, Tokens: &SeedTokens{Read: SecretConfig, Chat: SecretGate}}
		}, `tokens.chat "forgejo-gate": want forgejo-chat`},
		"seed merge names the gate token": {"x", func(p *ProjectConfig) {
			*p = ProjectConfig{Repository: "sf/x", MergeRule: MergeAuto, Objects: ObjectsSeed, Agents: AgentsCoder, Tokens: &SeedTokens{Read: SecretConfig, Actions: SecretCIRegistrar, Merge: SecretGate}}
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
	seed := ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsNone, Namespaces: []string{"factory"},
		Tokens: &SeedTokens{Read: SecretConfig}}
	if err := seed.Validate("x"); err != nil {
		t.Fatalf("a seed project in a factory namespace: %v", err)
	}
}

// A project file's approvers are the project's; a file without them, or
// a repository no file names, has the policy's.
func TestApproversOf(t *testing.T) {
	files := fixtureTree(t)
	files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], "approvers: [bob]\n"...)
	tree, err := ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string][]string{"demo-app/demo-app": {"bob"}, "linkshort/linkshort": {"sebastian"}, "nobody/else": {"sebastian"}} {
		if got := tree.ApproversOf(repo); !reflect.DeepEqual(got, want) {
			t.Errorf("ApproversOf(%s) = %v, want %v", repo, got, want)
		}
	}
}

// A project's chain block parses its mode, requires and stall; a file
// without one leaves all three at their zero values, and Resolved fills
// the defaults in, leaving what the file set as given.
func TestChainConfigDefaults(t *testing.T) {
	with := func(chain string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], chain...)
		return files
	}
	tree, err := ParseTree(with("chain: {mode: run, requires: [factory/roll], stall: 45m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := ChainConfig{Mode: "run", Requires: []string{"factory/roll"}, Stall: 45 * time.Minute}
	if got := tree.Projects["demo-app"].Chain; !reflect.DeepEqual(got, want) {
		t.Fatalf("chain = %+v, want %+v", got, want)
	}
	empty, err := ParseTree(with(""))
	if err != nil {
		t.Fatal(err)
	}
	if got := empty.Projects["demo-app"].Chain; got.Mode != "" || got.Requires != nil || got.Stall != 0 {
		t.Fatalf("a file without a chain block = %+v, want the zero values", got)
	}
	full := ChainConfig{Mode: "run", Requires: []string{"factory/roll"}, Stall: 45 * time.Minute}
	if got := full.Resolved(); !reflect.DeepEqual(got, full) {
		t.Fatalf("Resolved of a full chain = %+v, want it kept as %+v", got, full)
	}
	if got := (ChainConfig{}).Resolved(); !reflect.DeepEqual(got, ChainConfig{Mode: "run", Stall: 30 * time.Minute}) {
		t.Fatalf("Resolved of an empty chain = %+v, want mode run, no requires, stall 30m", got)
	}
}

func TestProjectImagePins(t *testing.T) {
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const key = "k-0123456789abcdef01234567"
	var c ProjectConfig
	src := "images:\n  default:\n    digest: " + digest + "\n    key: " + key + "\n    tools: [go]\n    egress: [proxy.golang.org]\n"
	if err := yaml.Unmarshal([]byte(src), &c); err != nil {
		t.Fatal(err)
	}
	want := map[string]ImagePin{"default": {Digest: digest, Key: key, Tools: []string{"go"}, Egress: []string{"proxy.golang.org"}}}
	if !reflect.DeepEqual(c.Images, want) {
		t.Fatalf("Images = %+v, want %+v", c.Images, want)
	}
	var none ProjectConfig
	if err := yaml.Unmarshal([]byte("repository: a/b\n"), &none); err != nil || none.Images != nil {
		t.Fatalf("absent block: %v, %+v", err, none.Images)
	}

	base := func() ProjectConfig {
		return ProjectConfig{Repository: "sf/x", MergeRule: MergeHuman, Objects: ObjectsSeed, Agents: AgentsNone,
			Tokens: &SeedTokens{Read: SecretConfig},
			Images: map[string]ImagePin{"default": {Digest: digest, Key: key, Tools: []string{"go"}}}}
	}
	if err := base().Validate("x"); err != nil {
		t.Fatalf("good pins: %v", err)
	}
	for name, tc := range map[string]struct {
		change func(*ProjectConfig)
		want   string
	}{
		"name": {func(p *ProjectConfig) { p.Images = map[string]ImagePin{"Bad": p.Images["default"]} }, `project x: image "Bad": name`},
		"digest": {func(p *ProjectConfig) {
			p.Images["default"] = ImagePin{Digest: "sha256:ab", Key: key, Tools: []string{"go"}}
		}, `project x: image "default": digest "sha256:ab"`},
		"key": {func(p *ProjectConfig) {
			p.Images["default"] = ImagePin{Digest: digest, Key: "k-1", Tools: []string{"go"}}
		}, `project x: image "default": key "k-1"`},
		"tools": {func(p *ProjectConfig) { p.Images["default"] = ImagePin{Digest: digest, Key: key} }, `project x: image "default": tools`},
		"egress": {func(p *ProjectConfig) {
			p.Images["default"] = ImagePin{Digest: digest, Key: key, Tools: []string{"go"}, Egress: []string{"10.0.0.1"}}
		}, `project x: image "default": egress "10.0.0.1"`},
		"too many": {func(p *ProjectConfig) {
			p.Images = map[string]ImagePin{}
			for _, n := range []string{"a", "b", "c", "d", "e"} {
				p.Images[n] = ImagePin{Digest: digest, Key: key, Tools: []string{"go"}}
			}
		}, "images: 5"},
	} {
		p := base()
		tc.change(&p)
		err := p.Validate("x")
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Count(err.Error(), "\n") != 0 {
			t.Errorf("%s: err = %v, want one error containing %q", name, err, tc.want)
		}
	}
}

// Companions are the repositories a project reads beside its own: declared
// in its file, distinct, owner/name on this Forgejo (a URL or a foreign
// host is refused), never the project's own repository; sandbox opts the
// session clone in, absent no clone.
func TestCompanionsDeclare(t *testing.T) {
	with := func(block string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], block...)
		return files
	}
	for name, tc := range map[string]struct{ block, want string }{
		"url":   {"companions: [{repository: https://git.example.com/sf/infra}]\n", `project demo-app: companion "https://git.example.com/sf/infra": owner/name in lower case`},
		"empty": {"companions: [{sandbox: true}]\n", `companion "": owner/name in lower case`},
		"twice": {"companions: [{repository: sf/one}, {repository: sf/one}]\n", `companion "sf/one": given twice`},
		"name":  {"companions: [{repository: sf/infra}, {repository: other/infra}]\n", `companion "other/infra": the same repository name as "sf/infra", and the sandbox clone goes by the name`},
		"own":   {"companions: [{repository: demo-app/demo-app}]\n", `companion "demo-app/demo-app": the project's own repository`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseTree(with(tc.block)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	tree, err := ParseTree(with("companions: [{repository: sf/ai-software-factory-infra, sandbox: true}, {repository: sf/other}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Companion{{Repository: "sf/ai-software-factory-infra", Sandbox: true}, {Repository: "sf/other"}}
	if got := tree.Projects["demo-app"].Companions; !reflect.DeepEqual(got, want) {
		t.Fatalf("companions = %+v, want %+v", got, want)
	}
	if p := resolvedSchema(t, "project.schema.json").Schema().Properties["companions"]; p == nil {
		t.Fatal("project schema has no companions property")
	}
}

// A project sorts its sessions' commands into classes for the session-time
// metric: a name and patterns over the command text, the first matching
// class wins. Without a block, the repository's check script is the check,
// its changed mode check_changed.
func TestCommandClasses(t *testing.T) {
	with := func(block string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], block...)
		return files
	}
	tree, err := ParseTree(fixtureTree(t))
	if err != nil {
		t.Fatal(err)
	}
	classOf := tree.Projects["demo-app"].CommandClassOf()
	for command, want := range map[string]string{
		"bash check":                                    "check",
		"bash check 2>&1 | tail -25":                    "check",
		"cd /workspace/repo && bash check":              "check",
		"timeout 900 ./check":                           "check",
		"bash check changed":                            "check_changed",
		"cd /workspace/repo && bash check changed 2>&1": "check_changed",
		"bash check static":                             "check",
		"go test ./internal/factoryd/":                  "",
		"cat check":                                     "",
		"bash checkout.sh":                              "",
	} {
		if got := classOf(command); got != want {
			t.Errorf("class of %q = %q, want %q", command, got, want)
		}
	}

	tree, err = ParseTree(with("commands:\n  classes:\n    - {name: test, match: ['go test', '(^|\\s)make test']}\n    - {name: check, match: ['bash check']}\n"))
	if err != nil {
		t.Fatal(err)
	}
	classOf = tree.Projects["demo-app"].CommandClassOf()
	for command, want := range map[string]string{
		"go test ./...":           "test",
		"bash check":              "check",
		"make test && bash check": "test",
		"ls":                      "",
	} {
		if got := classOf(command); got != want {
			t.Errorf("declared: class of %q = %q, want %q", command, got, want)
		}
	}

	for name, tc := range map[string]struct{ block, want string }{
		"pattern":  {"commands: {classes: [{name: test, match: ['go test (']}]}\n", `project demo-app: commands: class test: pattern "go test (": `},
		"no match": {"commands: {classes: [{name: test, match: []}]}\n", "project demo-app: commands: class test: no pattern"},
		"no name":  {"commands: {classes: [{name: '', match: [x]}]}\n", "project demo-app: commands: a class without a name"},
		"twice":    {"commands: {classes: [{name: test, match: [a]}, {name: test, match: [b]}]}\n", "project demo-app: commands: class test: given twice"},
		"other":    {"commands: {classes: [{name: other, match: [a]}]}\n", `project demo-app: commands: class other: "other" is the rest of the commands`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseTree(with(tc.block)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	if p := resolvedSchema(t, "project.schema.json").Schema().Properties["commands"]; p == nil {
		t.Fatal("project schema has no commands property")
	}
}

// A project's parts are the follow pass's groups: a unique name, a known
// lane, paths unless the lane is hand, and an https address for the notes.
// A follow routine needs a part that is not of lane hand, and runs on a
// project without agents, since no session ever starts for it.
func TestPartsAndTheFollowPass(t *testing.T) {
	const infra = "projects/ai-software-factory-infra.yaml"
	follow := "routines:\n  - {name: follow, title: t, schedule: [{cron: \"0 6 * * 2\"}], files: pull-request, pass: follow}\n"
	with := func(block string) map[string][]byte {
		files := fixtureTree(t)
		files[infra] = append(files[infra], block...)
		return files
	}
	for name, tc := range map[string]struct{ block, want string }{
		"twice":         {"parts: [{name: a, lane: alone, paths: [x]}, {name: a, lane: human, paths: [y]}]\n", "part a: given twice"},
		"lane":          {"parts: [{name: a, lane: sometimes, paths: [x]}]\n", `part a: lane "sometimes", not one of [alone human hand]`},
		"no paths":      {"parts: [{name: a, lane: human}]\n", "part a: no paths: only a hand part may have none"},
		"name":          {"parts: [{name: A b, lane: hand}]\n", `part "A b": the name`},
		"notes":         {"parts: [{name: a, lane: hand, notes: \"http://x.example/notes\"}]\n", `part a: notes "http://x.example/notes": an https address`},
		"no parts":      {follow, `routine "follow": pass follow moves the project's parts, and none is of lane alone or human`},
		"only hand":     {"parts: [{name: a, lane: hand}]\n" + follow, `routine "follow": pass follow moves the project's parts`},
		"while open":    {"parts: [{name: a, lane: alone, paths: [x]}]\nroutines:\n  - {name: follow, title: t, schedule: [{cron: \"0 6 * * 2\"}], files: pull-request, pass: follow, while_open: hold}\n", "the follow pass files no card"},
		"agent routine": {"routines:\n  - {name: audit, title: t, schedule: [{merges: 20}], files: agent}\n", "files agent, and the project's agents are none"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseTree(with(tc.block)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	tree, err := ParseTree(with("parts:\n  - {name: litellm, lane: alone, paths: [k8s/platform/litellm], notes: \"https://github.com/BerriAI/litellm/releases\", after: after words}\n  - {name: talos, lane: hand}\n" + follow))
	if err != nil {
		t.Fatalf("a follow routine with a part of lane alone on a project without agents: %v", err)
	}
	want := []Part{{Name: "litellm", Lane: LaneAlone, Paths: []string{"k8s/platform/litellm"}, Notes: "https://github.com/BerriAI/litellm/releases", After: "after words"}, {Name: "talos", Lane: LaneHand}}
	if got := tree.Projects["ai-software-factory-infra"].Parts; !reflect.DeepEqual(got, want) {
		t.Fatalf("parts = %+v, want %+v", got, want)
	}
	if p := resolvedSchema(t, "project.schema.json").Schema().Properties["parts"]; p == nil {
		t.Fatal("project schema has no parts property")
	}
}

// A project's steps block reads into StepChange by step, the same through
// YAML and JSON, and has no key that adds a tool.
func TestProjectStepsRoundTrip(t *testing.T) {
	files := fixtureTree(t)
	files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"],
		"steps:\n  coding-card: {remove_tools: [outline, uses], add_skills: [coding/code-reading]}\n  planner-spec: {add_skills: [planner/code-reading], remove_skills: [planner/x]}\n"...)
	tree, err := ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]StepChange{
		"coding-card":  {RemoveTools: []string{"outline", "uses"}, AddSkills: []string{"coding/code-reading"}},
		"planner-spec": {AddSkills: []string{"planner/code-reading"}, RemoveSkills: []string{"planner/x"}},
	}
	got := tree.Projects["demo-app"].Steps
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("steps = %+v, want %+v", got, want)
	}
	y, err := yaml.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]StepChange
	if err := yaml.Unmarshal(y, &back); err != nil || !reflect.DeepEqual(back, want) {
		t.Fatalf("YAML round trip = %+v, %v; want %+v", back, err, want)
	}
	j, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"coding-card":{"remove_tools":["outline","uses"],"add_skills":["coding/code-reading"]},"planner-spec":{"add_skills":["planner/code-reading"],"remove_skills":["planner/x"]}}`; string(j) != want {
		t.Fatalf("JSON = %s, want %s", j, want)
	}
	if got := tree.Projects["linkshort"].Steps; got != nil {
		t.Fatalf("linkshort steps = %+v, want none", got)
	}
	files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"][:len(files["projects/demo-app.yaml"])-len("  planner-spec: {add_skills: [planner/code-reading], remove_skills: [planner/x]}\n")],
		"  planner-spec: {add_tools: [web]}\n"...)
	if _, err := ParseTree(files); err == nil || !strings.Contains(err.Error(), "add_tools") {
		t.Fatalf("ParseTree with add_tools = %v, want a refusal naming add_tools", err)
	}
	step := resolvedSchema(t, "project.schema.json").Schema().Properties["steps"]
	if step == nil || step.AdditionalProperties == nil || len(step.AdditionalProperties.Properties) != 3 {
		t.Fatalf("project schema steps = %+v, want an object of the three keys of StepChange", step)
	}
}

// A project's ci.jobs sizes the runner pod of each job it names, a field it
// leaves out and a job it does not name take the default 1Gi and 1 CPU, and
// a request that is no quantity, is 0 or is above the pod's limit of 5Gi
// and 4 CPUs is refused.
func TestProjectCIJobRequests(t *testing.T) {
	with := func(lines string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], lines...)
		return files
	}
	tree, err := ParseTree(with("ci:\n  jobs:\n    test: {memory: 4400Mi, cpu: \"2\"}\n    changes: {memory: 256Mi}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ci := tree.Projects["demo-app"].CI
	for job, want := range map[string]CIJob{
		"test":    {Memory: "4400Mi", CPU: "2"},
		"changes": {Memory: "256Mi", CPU: "1"},
		"lint":    {Memory: "1Gi", CPU: "1"},
	} {
		if got := ci.Job(job); got != want {
			t.Errorf("Job(%s) = %+v, want %+v", job, got, want)
		}
	}
	if got := (*CIConfig)(nil).Job("test"); got != (CIJob{Memory: "1Gi", CPU: "1"}) {
		t.Errorf("a file without ci: Job(test) = %+v, want 1Gi and 1 CPU", got)
	}
	for field, want := range map[string]string{
		"memory: 6Gi": `ci job test: memory "6Gi": a Kubernetes quantity above 0 and at most the runner pod's limit 5Gi, or leave it out for 1Gi`,
		"memory: 4GB": `ci job test: memory "4GB": a Kubernetes quantity above 0 and at most the runner pod's limit 5Gi, or leave it out for 1Gi`,
		"cpu: \"0\"":  `ci job test: cpu "0": a Kubernetes quantity above 0 and at most the runner pod's limit 4, or leave it out for 1`,
		"cpu: 4500m":  `ci job test: cpu "4500m": a Kubernetes quantity above 0 and at most the runner pod's limit 4, or leave it out for 1`,
		"memory: 5Gi": "",
		"cpu: \"4\"":  "",
	} {
		_, err := ParseTree(with("ci:\n  jobs:\n    test: {" + field + "}\n"))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: ParseTree error = %v, want %q", field, err, want)
		}
	}
}

// A project's cache_gib caps each of its caches below the default; absent,
// the default holds, and a cap outside 1 to the default is refused.
func TestProjectCacheCap(t *testing.T) {
	with := func(line string) map[string][]byte {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], line...)
		return files
	}
	for line, want := range map[string]int{"cache_gib: 2\n": 2, "": 10} {
		tree, err := ParseTree(with(line))
		if err != nil {
			t.Fatal(err)
		}
		if got := tree.Projects["demo-app"].CacheCap(); got != want {
			t.Errorf("%q: CacheCap = %d, want %d", line, got, want)
		}
	}
	for _, n := range []string{"11", "-1"} {
		want := "project demo-app: cache_gib " + n + ": set 1 to 10 GiB, or leave it out for 10"
		if _, err := ParseTree(with("cache_gib: " + n + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("cache_gib %s: ParseTree error = %v, want it to contain %q", n, err, want)
		}
	}
}
