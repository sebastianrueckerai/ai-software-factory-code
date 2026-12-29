package policy_test

import (
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestClassify(t *testing.T) {
	d, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		changed    []string
		class      string
		paths      []string
		migrations []string
	}{
		"no paths is the default":                      {nil, "normal", nil, nil},
		"plain code":                                   {[]string{"internal/factoryd/workflow.go", "README.md"}, "normal", []string{"README.md", "internal/factoryd/workflow.go"}, nil},
		"a workflow file is forbidden":                 {[]string{"README.md", ".forgejo/workflows/pr.yml"}, "forbidden", []string{".forgejo/workflows/pr.yml"}, nil},
		"a nested .github dir is not":                  {[]string{"docs/.github/x.yml"}, "normal", []string{"docs/.github/x.yml"}, nil},
		"the directory entry itself":                   {[]string{".gitea"}, "forbidden", []string{".gitea"}, nil},
		"a rename out counts its old name":             {[]string{".github/workflows/ci.yml", "ci.yml"}, "forbidden", []string{".github/workflows/ci.yml"}, nil},
		"a migration":                                  {[]string{"internal/factoryd/migrations/0016_x.sql", "internal/factoryd/store.go"}, "migration", []string{"internal/factoryd/migrations/0016_x.sql"}, []string{"internal/factoryd/migrations/0016_x.sql"}},
		"deep ** under migrations":                     {[]string{"internal/gateway/migrations/a/b.sql"}, "migration", []string{"internal/gateway/migrations/a/b.sql"}, []string{"internal/gateway/migrations/a/b.sql"}},
		"* is one segment":                             {[]string{"internal/a/b/migrations/x.sql"}, "normal", []string{"internal/a/b/migrations/x.sql"}, nil},
		"high by Dockerfile* and go.sum":               {[]string{"Dockerfile.runner", "go.sum"}, "high", []string{"Dockerfile.runner", "go.sum"}, nil},
		"a Dockerfile at any depth is high":            {[]string{"cmd/x/Dockerfile.dev", "README.md"}, "high", []string{"cmd/x/Dockerfile.dev"}, nil},
		"Dockerfile* names a file, not a dir":          {[]string{"docs/Dockerfiles/x.md"}, "normal", []string{"docs/Dockerfiles/x.md"}, nil},
		"migrations flagged under a more severe class": {[]string{"internal/policy/schema.sql", ".forgejo/x"}, "forbidden", []string{".forgejo/x"}, []string{"internal/policy/schema.sql"}},
		"k8s is high, over normal":                     {[]string{"k8s/factoryd.yaml", "main.go"}, "high", []string{"k8s/factoryd.yaml"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := d.Risk.Classify(tc.changed)
			if c.Class.Name != tc.class || !reflect.DeepEqual(c.Paths, tc.paths) || !reflect.DeepEqual(c.Migrations, tc.migrations) {
				t.Fatalf("Classify(%v) = %+v, want class %s paths %v migrations %v", tc.changed, c, tc.class, tc.paths, tc.migrations)
			}
		})
	}
}

// auto merges without a human only on class normal, and a class's approvers
// keep a human on its merge, so they need human: true and distinct logins.
func TestRiskClassRefusals(t *testing.T) {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	for name, tc := range map[string]struct{ classes, want string }{
		"normal auto":      {"{name: high, outcome: requires_approval}, {name: normal, outcome: auto}", ""},
		"normal forbidden": {"{name: normal, outcome: forbidden}", ""},
		"high auto":        {"{name: high, outcome: auto}, {name: normal, outcome: requires_approval}", "outcome auto is allowed on class normal only"},
		"migration auto":   {"{name: migration, outcome: auto, migration: true}, {name: normal, outcome: requires_approval}", "outcome auto is allowed on class normal only"},
		"large auto":       {"{name: large, outcome: auto}, {name: normal, outcome: requires_approval}", "outcome auto is allowed on class normal only"},
		"approvers":        {"{name: prompts, outcome: requires_approval, human: true, approvers: [sebastian]}, {name: normal, outcome: auto}", ""},
		"approvers unheld": {"{name: prompts, outcome: requires_approval, approvers: [sebastian]}, {name: normal, outcome: auto}", "risk class prompts has approvers with human: false"},
		"approver twice":   {"{name: prompts, outcome: requires_approval, human: true, approvers: [a, a]}, {name: normal, outcome: auto}", `risk class prompts approvers "a": distinct Forgejo user names`},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := Parse([]byte(base + "risk: {classes: [" + tc.classes + "], default: normal}\n" + rest))
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Parse error = %v, want it to contain %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v, want it accepted", err)
			}
			if name == "approvers" && !slices.Equal(d.Risk.ApproversOf("prompts"), []string{"sebastian"}) {
				t.Errorf("ApproversOf(prompts) = %v, want [sebastian]", d.Risk.ApproversOf("prompts"))
			}
		})
	}
}

// infraRisk is the risk block of the infra repository's factory/policy.yaml.
const infraRisk = `risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: prompts, outcome: requires_approval, human: true, approvers: [sebastian]}
    - {name: runner, outcome: requires_approval}
    # factoryd's own mechanical pull requests (schema copy, template update,
    # revert, roll) carry code reviewed in the code repository and stay automatic
    - {name: policy, outcome: requires_approval, human: true}
    - {name: removal, outcome: requires_approval, migration: true, human: true}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: architecture, outcome: architect}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: auto}
  rules:
    - {class: architecture, paths: [".forgejo/layers/**"]}
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: removal, paths: ["**/migrations/**/*_removal.sql"]}
    - {class: migration, paths: ["**/migrations/**", "internal/policy/schema.sql"]}
    - {class: runner, paths: ["check", "scripts/pg-test.sh", "tool-versions", "biome.json", "biome.jsonc", "tsconfig.json", "internal/console/tsconfig.json", ".shellcheckrc", ".hadolint.yaml", ".squawk.toml", ".gitleaks.toml", "**/biome.json", "**/biome.jsonc", "**/.shellcheckrc", ".gitleaksignore"]}
    - {class: policy, paths: ["factory/**", "**/AGENTS.md", "**/CLAUDE.md", "**/opencode.json", "**/opencode.jsonc"]}
    - {class: policy, paths: ["k8s/platform/openbao/**", "scripts/openbao-parts", "clusters/**"]}
    - {class: prompts, paths: ["internal/prompts/**", "internal/writingguide/**"]}
    - {class: architecture, paths: ["architecture/**"]}
    - {class: high, paths: ["k8s/platform/node-update/versions-talos.env", "k8s/platform/node-update/versions-kubernetes.env", "k8s/platform/node-update/versions-job.env"]}
    - {class: high, paths: ["k8s/platform/part-guard/versions.env"]}
    - {class: policy, paths: ["k8s/platform/node-update/**", "k8s/platform/part-guard/**", "k8s/platform/kustomization.yaml", "clusters/**", "talos/**", "scripts/guarded-check", "scripts/config-check", ".githooks/**"]}
    - class: high
      paths: ["k8s/**", "deploy/**", "**/Dockerfile*",
        "**/go.mod", "**/go.sum", "**/go.work", "**/go.work.sum",
        "**/package.json", "**/package-lock.json", "**/npm-shrinkwrap.json", "**/yarn.lock", "**/pnpm-lock.yaml",
        "**/Cargo.toml", "**/Cargo.lock",
        "**/bun.lock", "**/bun.lockb",
        "**/pyproject.toml", "**/requirements*.txt", "**/requirements/*.txt", "**/poetry.lock", "**/uv.lock", "**/Pipfile", "**/Pipfile.lock",
        "**/Gemfile", "**/Gemfile.lock", "**/pom.xml", "**/build.gradle*", "**/settings.gradle*", "**/gradle.lockfile",
        "**/*.csproj", "**/packages.lock.json", "**/Directory.Packages.props", "**/composer.json", "**/composer.lock",
        "**/CODEOWNERS",
        ".*/**"]
  default: normal
`

// The copy above is the infra repository's block: with INFRA_FACTORY_DIR
// set to its factory/ directory, the two must be equal.
func TestInfraRiskIsTheCopy(t *testing.T) {
	dir := os.Getenv("INFRA_FACTORY_DIR")
	if dir == "" {
		t.Skip("INFRA_FACTORY_DIR unset")
	}
	files, err := policy.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	copied, err := Parse([]byte(base + infraRisk + rest))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tree.Document.Risk, copied.Risk) {
		t.Fatalf("infra risk = %+v\nthe copy = %+v", tree.Document.Risk, copied.Risk)
	}
}

// What can reach the nodes' credential, OpenBao's unseal key or the backups of
// the cluster's parts waits for a human. The files that hold the wanted
// versions alone stay with the update cards. With INFRA_FACTORY_DIR set, the
// files of the two jobs that stand in the infra repository are held to it too,
// so a versions file no rule names is found.
func TestInfraRiskKeepsAHumanOnWhatUpdatesTheCluster(t *testing.T) {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	d, err := Parse([]byte(base + infraRisk + rest))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"k8s/platform/node-update/versions-talos.env":      "high",
		"k8s/platform/node-update/versions-kubernetes.env": "high",
		"k8s/platform/node-update/versions-job.env":        "high",
		"k8s/platform/node-update/update.sh":               "policy",
		"k8s/platform/part-guard/guard.sh":                 "policy",
		"k8s/platform/openbao/helmrelease.yaml":            "policy",
		"k8s/platform/kustomization.yaml":                  "policy",
		"k8s/platform/litellm/helmrelease.yaml":            "high",
		"clusters/sf/platform.yaml":                        "policy",
		"talos/patches.yaml":                               "policy",
		"scripts/openbao-parts":                            "policy",
		"scripts/guarded-check":                            "policy",
		"scripts/config-check":                             "policy",
		"scripts/cronjob-check":                            "normal",
		".githooks/pre-push":                               "policy",
	}
	if dir := os.Getenv("INFRA_FACTORY_DIR"); dir != "" {
		root := filepath.Dir(dir)
		for _, job := range []string{"node-update", "part-guard"} {
			files, err := filepath.Glob(filepath.Join(root, "k8s/platform", job, "*"))
			if err != nil || len(files) == 0 {
				t.Fatalf("the files of %s: %v, %v", job, files, err)
			}
			for _, f := range files {
				class := "policy"
				if versions, _ := path.Match("versions*.env", filepath.Base(f)); versions {
					class = "high"
				}
				want[path.Join("k8s/platform", job, filepath.Base(f))] = class
			}
		}
	}
	for p, class := range want {
		if c := d.Risk.Classify([]string{p}); c.Class.Name != class {
			t.Errorf("Classify(%s) = %s, want %s", p, c.Class.Name, class)
		}
	}
	// a version beside the script that applies it waits for a human
	if got := d.Risk.HumanPaths([]string{"k8s/platform/node-update/versions-talos.env", "k8s/platform/node-update/update.sh"}); !slices.Equal(got, []string{"k8s/platform/node-update/update.sh"}) {
		t.Errorf("HumanPaths = %v, want the script alone", got)
	}
}

// In the infra block the rule program is the architecture's, as the
// first matching rule decides, and the rest of .forgejo stays forbidden.
func TestInfraRiskGivesTheRuleProgramToTheArchitect(t *testing.T) {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	d, err := Parse([]byte(base + infraRisk + rest))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		changed []string
		class   string
		paths   []string
	}{
		{[]string{".forgejo/layers/main.go", "main.go"}, "normal", []string{"main.go"}},
		{[]string{".forgejo/layers/go.mod"}, "normal", nil},
		{[]string{".forgejo/layers/main.go", ".forgejo/workflows/pr.yml"}, "forbidden", []string{".forgejo/workflows/pr.yml"}},
		{[]string{".forgejo/layersx/main.go"}, "forbidden", []string{".forgejo/layersx/main.go"}},
	} {
		if c := d.Risk.Classify(tc.changed); c.Class.Name != tc.class || !slices.Equal(c.Paths, tc.paths) {
			t.Errorf("Classify(%v) = class %s paths %v, want class %s paths %v", tc.changed, c.Class.Name, c.Paths, tc.class, tc.paths)
		}
	}
	changed := []string{".forgejo/layers/main.go", ".forgejo/layers/main_test.go", ".forgejo/workflows/pr.yml", "architecture/layers.json", "main.go"}
	if got, want := d.Risk.ArchitectPaths(changed), []string{".forgejo/layers/main.go", ".forgejo/layers/main_test.go", "architecture/layers.json"}; !slices.Equal(got, want) {
		t.Errorf("ArchitectPaths = %v, want %v", got, want)
	}
}

// In the infra block a settings file of an analysis program is the
// runner's, also one whose name starts with a dot, which the class high
// would take else. The architecture's rule data stays out of the class.
func TestInfraRiskClassesOfSettingsFilesAndRuleData(t *testing.T) {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	d, err := Parse([]byte(base + infraRisk + rest))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		changed []string
		class   string
		paths   []string
	}{
		{[]string{".shellcheckrc", "internal/console/tsconfig.json", "biome.jsonc", "main.go"}, "runner", []string{".shellcheckrc", "biome.jsonc", "internal/console/tsconfig.json"}},
		{[]string{"scripts/.shellcheckrc"}, "runner", []string{"scripts/.shellcheckrc"}},
		{[]string{"web/biome.jsonc", "main.go"}, "runner", []string{"web/biome.jsonc"}},
		{[]string{".gitleaksignore"}, "runner", []string{".gitleaksignore"}},
		{[]string{".editorconfig", "main.go"}, "high", []string{".editorconfig"}},
		{[]string{"web/tsconfig.json"}, "normal", []string{"web/tsconfig.json"}},
		{[]string{"architecture/layers.json", "main.go"}, "normal", []string{"main.go"}},
	} {
		if c := d.Risk.Classify(tc.changed); c.Class.Name != tc.class || !slices.Equal(c.Paths, tc.paths) {
			t.Errorf("Classify(%v) = class %s paths %v, want class %s paths %v", tc.changed, c.Class.Name, c.Paths, tc.class, tc.paths)
		}
	}
	if got := d.Risk.ArchitectPaths([]string{"architecture/layers.json", "main.go"}); !slices.Equal(got, []string{"architecture/layers.json"}) {
		t.Errorf("ArchitectPaths = %v, want the rule data alone", got)
	}
}

// A change under factory/, the infra tree's policy tree, is class policy and waits for a human
// even where the merge rule is auto. Other paths keep their class.
func TestClassifyPolicyTreeKeptForHuman(t *testing.T) {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	d, err := Parse([]byte(base + infraRisk + rest))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Risk.HumanClasses(); !slices.Contains(got, "policy") {
		t.Errorf("HumanClasses = %v, want it to list policy", got)
	}
	for p, want := range map[string]string{
		"factory/policy.yaml":          "policy",
		"factory/projects/infra.yaml":  "policy",
		"factory/schema/project.json":  "policy",
		"factory/processes/build.yaml": "policy",
		"tofu/main.tf":                 "normal",
		"clusters/prod/app.yaml":       "policy",
		"docs/factory/notes.md":        "normal",
		"factory.md":                   "normal",
		"tofu/prod/go.mod":             "high",
		".forgejo/workflows/ci.yml":    "forbidden",
	} {
		c := d.Risk.Classify([]string{p})
		if c.Class.Name != want {
			t.Errorf("Classify(%s) = %s, want %s", p, c.Class.Name, want)
		}
		if want == "policy" && c.Class.Outcome != policy.OutcomeRequiresApproval {
			t.Errorf("Classify(%s) outcome %s, want %s", p, c.Class.Outcome, policy.OutcomeRequiresApproval)
		}
	}
	if c := d.Risk.Classify([]string{"tofu/main.tf", "factory/policy.yaml"}); c.Class.Name != "policy" || !slices.Equal(c.Paths, []string{"factory/policy.yaml"}) {
		t.Errorf("mixed change = %s %v, want policy on factory/policy.yaml", c.Class.Name, c.Paths)
	}
}

// HumanPaths are the changed paths whose class keeps a human on the merge:
// the runner's and a class marked human, not a migration's.
func TestRiskHumanPaths(t *testing.T) {
	r := policy.Risk{Default: "normal", Classes: []policy.RiskClass{{Name: "forbidden", Outcome: policy.OutcomeForbidden}, {Name: "migration", Outcome: policy.OutcomeRequiresApproval, Migration: true},
		{Name: "runner", Outcome: policy.OutcomeRequiresApproval}, {Name: "high", Outcome: policy.OutcomeRequiresApproval, Human: true}, {Name: "normal", Outcome: policy.OutcomeAuto}},
		Rules: []policy.RiskRule{{Paths: []string{"migrations/**"}, Class: "migration"}, {Paths: []string{"internal/policy/**"}, Class: "high"}, {Paths: []string{"internal/runner/**"}, Class: "runner"}}}
	changed := []string{"migrations/001_x.sql", "cmd/main.go", "internal/policy/policy.go", "internal/runner/x.go"}
	if got := r.HumanPaths(changed); !slices.Equal(got, []string{"internal/policy/policy.go", "internal/runner/x.go"}) {
		t.Fatalf("HumanPaths = %v", got)
	}
	if got := r.HumanPaths([]string{"cmd/main.go", "docs/x.md"}); len(got) != 0 {
		t.Fatalf("HumanPaths of a change no human class holds = %v, want none", got)
	}
}

// A removal takes data away with no backup before it, so it keeps a human and stands above every class
// that merges with none. It hides neither the prompts, whose approver is named, nor what an agent reads.
func TestInfraRiskKeepsAHumanOnARemoval(t *testing.T) {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	d, err := Parse([]byte(base + infraRisk + rest))
	if err != nil {
		t.Fatal(err)
	}
	const dir = "internal/schema/migrations/factoryd/"
	const plain, removal = dir + "20261201120000_x.sql", dir + "20261202120000_x_removal.sql"
	for _, tc := range []struct {
		class   string
		changed []string
	}{
		{"removal", []string{plain, removal, "k8s/a.yaml"}},
		{"prompts", []string{removal, "internal/prompts/a.md"}},
		{"policy", []string{removal, "AGENTS.md"}},
		// a stage's merge brings the prompts beside what another card changed, and only their approver may approve it
		{"prompts", []string{"AGENTS.md", "check", "internal/prompts/a.md"}},
		{"high", []string{plain, "k8s/a.yaml"}},
		{"migration", []string{plain, "main.go"}},
	} {
		if c := d.Risk.Classify(tc.changed); c.Class.Name != tc.class {
			t.Errorf("%v is class %s, want %s", tc.changed, c.Class.Name, tc.class)
		}
	}
	if got := d.Risk.HumanPaths([]string{plain, removal}); !slices.Equal(got, []string{removal}) {
		t.Errorf("a human keeps %v, want the removal alone", got)
	}
}

// A migration class that keeps a human, or that agents may not touch, ranks where it is listed.
func TestAMigrationClassThatKeepsAHumanStaysWhereItIsListed(t *testing.T) {
	for want, first := range map[string]policy.RiskClass{
		"high":  {Name: "first", Outcome: policy.OutcomeRequiresApproval, Migration: true},
		"first": {Name: "first", Outcome: policy.OutcomeForbidden, Migration: true},
	} {
		r := policy.Risk{Default: "normal", Classes: []policy.RiskClass{first, {Name: "high", Outcome: policy.OutcomeRequiresApproval}, {Name: "normal", Outcome: policy.OutcomeAuto}},
			Rules: []policy.RiskRule{{Paths: []string{"m/**"}, Class: "first"}, {Paths: []string{"k8s/**"}, Class: "high"}}}
		if c := r.Classify([]string{"m/a.sql", "k8s/a.yaml"}); c.Class.Name != want {
			t.Errorf("a class of outcome %s beside high gives %s, want %s", first.Outcome, c.Class.Name, want)
		}
	}
}

// Every lock file whose lines no change's size counts is class high by its
// path in the infra block, at the root and below it, so a change of a lock
// file alone still waits for a human, as it did when its lines counted.
func TestInfraRiskClassesEveryLockFileHigh(t *testing.T) {
	base, rest := valid[:strings.Index(valid, "risk:")], valid[strings.Index(valid, "envelope_default:"):]
	d, err := Parse([]byte(base + infraRisk + rest))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range policy.LockFiles {
		for _, p := range []string{name, "web/app/" + name} {
			if c := d.Risk.Classify([]string{p}); c.Class.Name != "high" || !policy.LockFile(p) {
				t.Errorf("Classify(%s) = class %s, LockFile %v; want high and a lock file", p, c.Class.Name, policy.LockFile(p))
			}
		}
	}
}
