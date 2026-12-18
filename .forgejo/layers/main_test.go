package main

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The base tree: an engine with a Runner of two methods, a store
// interface of one, one Pg name and one internal test file;
// a client and a kernel package that import nothing of the module.
var baseTree = map[string]string{
	"go.mod":                           "module example.com/m\n\ngo 1.26.0\n",
	"internal/factoryd/runner.go":      "package factoryd\n\ntype Runner struct{}\n\nfunc (r *Runner) A() {}\nfunc (Runner) B() {}\n\ntype Store interface {\n\tTask() error\n}\n\ntype PGStore struct{}\n\nfunc (s *PGStore) Task() error { return nil }\n\nvar PgOld = 1\n",
	"internal/factoryd/runner_test.go": "package factoryd\n",
	"internal/kube/kube.go":            "package kube\n",
	"internal/kernel/kernel.go":        "package kernel\n",
	"internal/ask/ask.go":              "package ask\n",
	"internal/roll/roll.go":            "package roll\n",
	"internal/metrics/metrics.go":      "package metrics\n",
	"internal/words/casekinds/kind.go": "package casekinds\n",
	layersFile:                         layersJSON,
	"cmd/factoryd/main.go":             "package main\n\nimport _ \"example.com/m/internal/factoryd\"\n\nfunc main() {}\n",
}

// layersJSON is the test tree's architecture/layers.json: the lists of the
// real one, the second form of an entry among them.
const layersJSON = `{
  "kernel": ["internal/kernel", "internal/ask"],
  "clients": ["internal/objects", "internal/kube", "internal/forge", "internal/registry"],
  "parts": ["internal/upkeep", "internal/roll", "internal/messenger", "internal/intake", "internal/projects",
    "internal/chain", "internal/agentdoc", "internal/metrics", "internal/freeze"],
  "engine": "internal/factoryd",
  "engine_imports": ["cmd/factoryd", "internal/console", {"package": "internal/facefixtures", "why": "builds fixtures"}],
  "words": "internal/words",
  "taskflow": "internal/taskflow",
  "parts_on_top": ["internal/freeze", "internal/agentdoc/capture", "internal/upkeep", "internal/projects", "internal/messenger", "internal/digest",
    "internal/monitor", "internal/intake", "internal/chain", "internal/roll"],
  "counted": ["Runner", "PGStore"]
}
`

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, baseTree)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "base"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLayers(t *testing.T) {
	for _, c := range []struct {
		name   string
		change map[string]string
		remove []string
		want   []string
	}{
		{name: "the unchanged tree passes"},
		{
			name:   "a package under internal/words imports the engine",
			change: map[string]string{"internal/words/casekinds/kind.go": "package casekinds\n\nimport _ \"example.com/m/internal/factoryd\"\n"},
			want:   []string{"internal/words/casekinds imports internal/factoryd: a package under internal/words imports no part and not the engine"},
		},
		{
			name:   "a package under internal/words imports a part",
			change: map[string]string{"internal/words/casekinds/kind.go": "package casekinds\n\nimport _ \"example.com/m/internal/roll\"\n"},
			want:   []string{"internal/words/casekinds imports internal/roll: a package under internal/words imports no part and not the engine"},
		},
		{
			name: "a package under internal/words imports a part that sits on top",
			change: map[string]string{
				"internal/freeze/freeze.go":        "package freeze\n",
				"internal/words/casekinds/kind.go": "package casekinds\n\nimport _ \"example.com/m/internal/freeze\"\n",
			},
			want: []string{"internal/words/casekinds imports internal/freeze: a package under internal/words imports no part and not the engine"},
		},
		{
			name: "the engine and the kernel import a package under internal/words",
			change: map[string]string{
				"internal/factoryd/runner.go": "package factoryd\n\nimport _ \"example.com/m/internal/words/casekinds\"\n\n" + strings.Replace(baseTree["internal/factoryd/runner.go"], "package factoryd\n\n", "", 1),
				"internal/kernel/kernel.go":   "package kernel\n\nimport _ \"example.com/m/internal/words/casekinds\"\n",
			},
		},
		{
			name:   "a method that moves from Runner to a part's type passes",
			change: map[string]string{"internal/factoryd/runner.go": strings.Replace(baseTree["internal/factoryd/runner.go"], "func (Runner) B() {}", "type Routines struct{}\n\nfunc (Routines) B() {}", 1)},
		},
		{
			name:   "an external test file passes",
			change: map[string]string{"internal/factoryd/more_test.go": "package factoryd_test\n"},
		},
		{
			name:   "the kernel imports a client",
			change: map[string]string{"internal/kernel/kernel.go": "package kernel\n\nimport _ \"example.com/m/internal/kube\"\n"},
			want:   []string{"internal/kernel imports internal/kube: the kernel imports no client"},
		},
		{
			name:   "ask imports a part",
			change: map[string]string{"internal/ask/ask.go": "package ask\n\nimport _ \"example.com/m/internal/roll\"\n"},
			want:   []string{"internal/ask imports internal/roll: the kernel imports no client, no part"},
		},
		{
			name:   "the kernel imports ask",
			change: map[string]string{"internal/kernel/kernel.go": "package kernel\n\nimport _ \"example.com/m/internal/ask\"\n"},
			want:   []string{"internal/kernel imports internal/ask: the kernel sits below ask"},
		},
		{
			name:   "a client imports a part",
			change: map[string]string{"internal/kube/kube.go": "package kube\n\nimport _ \"example.com/m/internal/roll\"\n"},
			want:   []string{"internal/kube imports internal/roll: a client imports no part"},
		},
		{
			name:   "a part imports the engine",
			change: map[string]string{"internal/metrics/metrics.go": "package metrics\n\nimport _ \"example.com/m/internal/factoryd\"\n"},
			want:   []string{"internal/metrics imports internal/factoryd: only cmd/factoryd, internal/console, internal/facefixtures and the parts that left it ("},
		},
		{
			name:   "a part that left the engine imports it",
			change: map[string]string{"internal/freeze/freeze.go": "package freeze\n\nimport _ \"example.com/m/internal/factoryd\"\n"},
		},
		{
			name: "the engine imports a part that left it",
			change: map[string]string{
				"internal/freeze/freeze.go":   "package freeze\n",
				"internal/factoryd/freeze.go": "package factoryd\n\nimport _ \"example.com/m/internal/freeze\"\n",
			},
			want: []string{"internal/factoryd imports internal/freeze: the engine imports no part that left it"},
		},
		{
			name:   "a test file of the kernel may import a client",
			change: map[string]string{"internal/kernel/kernel_test.go": "package kernel_test\n\nimport _ \"example.com/m/internal/kube\"\n"},
		},
		{
			name:   "Runner gains a method",
			change: map[string]string{"internal/factoryd/gates_merge.go": "package factoryd\n\nfunc (r *Runner) Merge() {}\n"},
			want:   []string{"Runner has 3 methods, 2 at the merge base. New: Merge (gates_merge.go)."},
		},
		{
			name:   "PGStore gains a method",
			change: map[string]string{"internal/factoryd/store_more.go": "package factoryd\n\nfunc (s *PGStore) More() error { return nil }\n"},
			want:   []string{"PGStore has 2 methods, 1 at the merge base. New: More (store_more.go)."},
		},
		{
			name:   "Store gains a method",
			change: map[string]string{"internal/factoryd/runner.go": strings.Replace(baseTree["internal/factoryd/runner.go"], "\tTask() error\n", "\tTask() error\n\tMore() error\n", 1)},
			want:   []string{"Store has 2 methods, 1 at the merge base. New: More (runner.go)."},
		},
		{
			name:   "a new Pg name",
			change: map[string]string{"internal/factoryd/pgexport.go": "package factoryd\n\nconst PgNew = 2\n"},
			want:   []string{"PgNew (internal/factoryd/pgexport.go) is a new Pg name"},
		},
		{
			name:   "a name that only starts with Pg and a small letter is no Pg name",
			change: map[string]string{"internal/factoryd/pages.go": "package factoryd\n\nfunc Pgdump() {}\n"},
		},
		{
			name:   "a new internal test file",
			change: map[string]string{"internal/factoryd/more_test.go": "package factoryd\n"},
			want:   []string{"internal/factoryd has 2 test files of its own package, 1 at the merge base: a new test file declares package factoryd_test"},
		},
		{
			name:   "an internal test file in a new directory",
			change: map[string]string{"internal/upkeep/upkeep.go": "package upkeep\n", "internal/upkeep/upkeep_test.go": "package upkeep\n"},
			want:   []string{"internal/upkeep has 1 test files of its own package, 0 at the merge base"},
		},
		{
			name:   "an internal test file that replaces a deleted one passes",
			change: map[string]string{"internal/factoryd/other_test.go": "package factoryd\n"},
			remove: []string{"internal/factoryd/runner_test.go"},
		},
		{
			name: "a package that did not exist at the base starts with the internal test files it brings",
			change: map[string]string{
				"internal/taskflow/workflow.go":    "package taskflow\n",
				"internal/taskflow/runner_test.go": "package taskflow\n",
			},
			remove: []string{"internal/factoryd/runner_test.go"},
		},
		{
			name: "a package that did not exist at the base does not start with an internal test file of a new name",
			change: map[string]string{
				"internal/taskflow/workflow.go":    "package taskflow\n",
				"internal/taskflow/stop_test.go":   "package taskflow\n",
				"internal/taskflow/runner_test.go": "package taskflow\n",
			},
			want: []string{"internal/taskflow has 2 test files of its own package, 1 at the merge base: a new test file declares package taskflow_test"},
		},
		{
			name: "the state machine imports the engine",
			change: map[string]string{
				"internal/taskflow/workflow.go": "package taskflow\n\nimport _ \"example.com/m/internal/factoryd\"\n",
			},
			want: []string{"internal/taskflow imports internal/factoryd: the state machine imports no part and not the engine"},
		},
		{
			name: "the state machine imports a part that sits on top",
			change: map[string]string{
				"internal/freeze/freeze.go":     "package freeze\n",
				"internal/taskflow/workflow.go": "package taskflow\n\nimport _ \"example.com/m/internal/freeze\"\n",
			},
			want: []string{"internal/taskflow imports internal/freeze: the state machine imports no part and not the engine"},
		},
		{
			name: "the engine imports the state machine",
			change: map[string]string{
				"internal/taskflow/workflow.go": "package taskflow\n",
				"internal/factoryd/states.go":   "package factoryd\n\nimport _ \"example.com/m/internal/taskflow\"\n",
			},
			want: []string{"internal/factoryd imports internal/taskflow: nothing under the engine imports the state machine"},
		},
		{
			name: "cmd/factoryd and the engine's tests import the state machine",
			change: map[string]string{
				"internal/taskflow/workflow.go":    "package taskflow\n",
				"cmd/factoryd/main.go":             "package main\n\nimport _ \"example.com/m/internal/factoryd\"\nimport _ \"example.com/m/internal/taskflow\"\n\nfunc main() {}\n",
				"internal/factoryd/replay_test.go": "package factoryd_test\n\nimport _ \"example.com/m/internal/taskflow\"\n",
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			write(t, dir, c.change)
			for _, r := range c.remove {
				if err := os.Remove(filepath.Join(dir, r)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := run(dir, "main")
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("refusals = %q, want %d starting %q", got, len(c.want), c.want)
			}
			for i, w := range c.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("refusal %d = %q, want it to hold %q", i, got[i], w)
				}
			}
		})
	}
}

func TestRuleNames(t *testing.T) {
	imp := func(path string) string { return "package x\n\nimport _ \"example.com/m/" + path + "\"\n" }
	for _, c := range []struct {
		name   string
		change map[string]string
		want   string
	}{
		{"kernel imports a client", map[string]string{"internal/kernel/kernel.go": imp("internal/kube")}, "structure/kernel-imports: "},
		{"the kernel imports ask", map[string]string{"internal/kernel/kernel.go": imp("internal/ask")}, "structure/kernel-below-ask: "},
		{"a client imports a part", map[string]string{"internal/kube/kube.go": imp("internal/roll")}, "structure/client-imports: "},
		{"a part imports the engine", map[string]string{"internal/metrics/metrics.go": imp("internal/factoryd")}, "structure/engine-importers: "},
		{"an unlisted package imports the engine", map[string]string{"internal/other/other.go": imp("internal/factoryd")}, "structure/engine-importers: "},
		{"the engine imports a part that left it", map[string]string{"internal/freeze/freeze.go": "package freeze\n", "internal/factoryd/freeze.go": "package factoryd\n\nimport _ \"example.com/m/internal/freeze\"\n"}, "structure/engine-imports-part: "},
		{"words imports the engine", map[string]string{"internal/words/casekinds/kind.go": imp("internal/factoryd")}, "structure/words-imports: "},
		{"the state machine imports the engine", map[string]string{"internal/taskflow/workflow.go": imp("internal/factoryd")}, "structure/taskflow-imports: "},
		{"the engine imports the state machine", map[string]string{"internal/taskflow/workflow.go": "package taskflow\n", "internal/factoryd/states.go": "package factoryd\n\nimport _ \"example.com/m/internal/taskflow\"\n"}, "structure/taskflow-importers: "},
		{"Runner gains a method", map[string]string{"internal/factoryd/gates_merge.go": "package factoryd\n\nfunc (r *Runner) Merge() {}\n"}, "structure/method-count: "},
		{"a new Pg name", map[string]string{"internal/factoryd/pgexport.go": "package factoryd\n\nconst PgNew = 2\n"}, "structure/pg-name: "},
		{"a new internal test file", map[string]string{"internal/factoryd/more_test.go": "package factoryd\n"}, "structure/internal-test-files: "},
		{"the face fixtures import the engine", map[string]string{"internal/facefixtures/fixtures.go": imp("internal/factoryd")}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			write(t, dir, c.change)
			got, err := run(dir, "main")
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("refusals = %q, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.HasPrefix(got[0], c.want) {
				t.Fatalf("refusals = %q, want one starting %q", got, c.want)
			}
		})
	}
}

func TestTheListsComeFromTheFile(t *testing.T) {
	for _, c := range []struct {
		name string
		file string
		want string
	}{
		{"a missing file", "", "architecture/layers.json: "},
		{"malformed JSON", "{", "architecture/layers.json: "},
		{"an unknown key", strings.Replace(layersJSON, `"counted"`, `"counter"`, 1), `unknown field "counter"`},
		{"a missing key", strings.Replace(layersJSON, `"words": "internal/words",`, "", 1), `key "words" is missing, empty`},
		{"an entry that is neither string nor object", strings.Replace(layersJSON, `"internal/ask"`, "3", 1), "want a string or an object"},
		{"an object without a package", strings.Replace(layersJSON, `"package": "internal/facefixtures", `, "", 1), `key "engine_imports" is missing, empty or holds an empty name`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			if c.file == "" {
				if err := os.Remove(filepath.Join(dir, layersFile)); err != nil {
					t.Fatal(err)
				}
			} else {
				write(t, dir, map[string]string{layersFile: c.file})
			}
			if _, err := run(dir, "main"); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("run error = %v, want it to hold %q", err, c.want)
			}
		})
	}
}

func TestAListedPackageChangesTheRules(t *testing.T) {
	dir := repo(t)
	write(t, dir, map[string]string{
		layersFile:                strings.Replace(layersJSON, `"internal/kube",`, `"internal/other",`, 1),
		"internal/kube/kube.go":   "package kube\n\nimport _ \"example.com/m/internal/roll\"\n",
		"internal/other/other.go": "package other\n\nimport _ \"example.com/m/internal/roll\"\n",
	})
	got, err := run(dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "structure/client-imports: internal/other imports internal/roll") {
		t.Fatalf("refusals = %q, want the one of internal/other", got)
	}
}

// A rule that is off refuses nothing: its own name with a plan's id, or
// all. An empty list holds nothing off.
func TestARuleThatIsOffRefusesNothing(t *testing.T) {
	kernelImport := map[string]string{"internal/kernel/kernel.go": "package kernel\n\nimport _ \"example.com/m/internal/kube\"\n"}
	pg := map[string]string{"internal/factoryd/pgexport.go": "package factoryd\n\nconst PgNew = 2\n"}
	withOff := func(off string) string {
		return strings.Replace(layersJSON, `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": `+off, 1)
	}
	for _, c := range []struct {
		name string
		off  string
		want []string
	}{
		{"no rule is off", `{}`, []string{"structure/kernel-imports: ", "structure/pg-name: "}},
		{"the kernel's rule is off", `{"structure/kernel-imports": ["t-plan1"]}`, []string{"structure/pg-name: "}},
		{"an empty list holds nothing off", `{"structure/kernel-imports": []}`, []string{"structure/kernel-imports: ", "structure/pg-name: "}},
		{"all is off", `{"all": ["t-plan1", "t-plan2"]}`, nil},
		{"an empty all holds nothing off", `{"all": [], "structure/pg-name": ["t-plan1"]}`, []string{"structure/kernel-imports: "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			write(t, dir, kernelImport)
			write(t, dir, pg)
			write(t, dir, map[string]string{layersFile: withOff(c.off)})
			got, err := run(dir, "main")
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("refusals = %q, want %d starting %q", got, len(c.want), c.want)
			}
			for i, w := range c.want {
				if !strings.HasPrefix(got[i], w) {
					t.Errorf("refusal %d = %q, want it to start %q", i, got[i], w)
				}
			}
		})
	}
	dir := repo(t)
	write(t, dir, map[string]string{layersFile: withOff(`{"kernel-imports": ["t-plan1"]}`)})
	if _, err := run(dir, "main"); err == nil || !strings.Contains(err.Error(), `off: "kernel-imports" is no rule name: name a rule as structure/<name>, or all`) {
		t.Fatalf("run error = %v, want the off key refused by name", err)
	}
}

// The decision records run from 0001 without a gap, and no number twice.
func TestDecisionNumbers(t *testing.T) {
	for _, c := range []struct {
		name  string
		files []string
		off   bool
		want  []string
	}{
		{"no folder", nil, false, nil},
		{"one to three", []string{"0001-a.md", "0002-b.md", "0003-c.md", "README.md"}, false, nil},
		{"a gap", []string{"0001-a.md", "0003-c.md", "0004-d.md"}, false, []string{
			"structure/decision-numbers: architecture/decisions has no record 0002, and 0003-c.md follows: the numbers run from 0001 without a gap. Give 0003-c.md the number 0002."}},
		{"no first record", []string{"0002-b.md"}, false, []string{
			"structure/decision-numbers: architecture/decisions has no record 0001, and 0002-b.md follows: the numbers run from 0001 without a gap. Give 0002-b.md the number 0001."}},
		{"a number twice", []string{"0001-a.md", "0002-b.md", "0002-c.md"}, false, []string{
			"structure/decision-numbers: architecture/decisions holds 2 records with the number 0002: 0002-b.md, 0002-c.md. Each record has its own number: give the later one the next free number."}},
		{"a gap while the rule is off", []string{"0001-a.md", "0003-c.md"}, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			files := map[string]string{}
			for _, f := range c.files {
				files[path.Join(decisionsDir, f)] = "# a record\n"
			}
			if c.off {
				files[layersFile] = strings.Replace(layersJSON, `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": {"structure/decision-numbers": ["t-plan1"]}`, 1)
			}
			write(t, dir, files)
			got, err := run(dir, "main")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("refusals\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func TestExactModelName(t *testing.T) {
	line := func(file string, n int, name string) string {
		return "rule/exact-model-name: " + file + ":" + strconv.Itoa(n) + " names the exact model \"" + name + "\". Code names a model class (small, big, premium, vision). Only the gateway's model map names an exact model."
	}
	src := func(lit string) string { return "package kube\n\nvar x = " + lit + "\n" }
	for _, c := range []struct {
		name   string
		change map[string]string
		want   []string
	}{
		{"a literal in a non-test file", map[string]string{"internal/kube/kube.go": src(`"glm-5.1"`)}, []string{line("internal/kube/kube.go", 3, "glm-5.1")}},
		{"a literal in a test file", map[string]string{"internal/kube/kube_test.go": strings.Replace(src(`"gpt-4o"`), "package kube", "package kube_test", 1)}, nil},
		{"a literal under testdata", map[string]string{"internal/kube/testdata/x.go": src(`"gpt-4o"`)}, nil},
		{"a literal under a dot folder", map[string]string{".forgejo/x/x.go": src(`"gpt-4o"`)}, nil},
		{"a comment", map[string]string{"internal/kube/kube.go": "package kube\n\n// gpt-4o\n/* claude-opus-4 */\nvar x = 1\n"}, nil},
		{"a raw string literal", map[string]string{"internal/kube/kube.go": "package kube\n\nvar x = `a\nb gemini-2.5-pro c`\n"}, []string{line("internal/kube/kube.go", 4, "gemini-2.5-pro")}},
		{"two names in one literal", map[string]string{"internal/kube/kube.go": src(`"grok-3, GPT-4."`)}, []string{line("internal/kube/kube.go", 3, "grok-3"), line("internal/kube/kube.go", 3, "GPT-4")}},
		{"words that are no model name", map[string]string{"internal/kube/kube.go": src(`"claude mcp add; glm gpt o1 llama claude- xgpt-4 qwen mistral"`)}, nil},
		{"glm", map[string]string{"internal/kube/kube.go": src(`"glm-4"`)}, []string{line("internal/kube/kube.go", 3, "glm-4")}},
		{"gpt", map[string]string{"internal/kube/kube.go": src(`"gpt-5"`)}, []string{line("internal/kube/kube.go", 3, "gpt-5")}},
		{"o mini", map[string]string{"internal/kube/kube.go": src(`"o3-mini"`)}, []string{line("internal/kube/kube.go", 3, "o3-mini")}},
		{"o preview", map[string]string{"internal/kube/kube.go": src(`"o1-preview"`)}, []string{line("internal/kube/kube.go", 3, "o1-preview")}},
		{"claude by name", map[string]string{"internal/kube/kube.go": src(`"claude-opus-4-1"`)}, []string{line("internal/kube/kube.go", 3, "claude-opus-4-1")}},
		{"claude by number", map[string]string{"internal/kube/kube.go": src(`"claude-3-haiku"`)}, []string{line("internal/kube/kube.go", 3, "claude-3-haiku")}},
		{"gemini", map[string]string{"internal/kube/kube.go": src(`"gemini-2"`)}, []string{line("internal/kube/kube.go", 3, "gemini-2")}},
		{"deepseek", map[string]string{"internal/kube/kube.go": src(`"deepseek-chat"`)}, []string{line("internal/kube/kube.go", 3, "deepseek-chat")}},
		{"qwen with a digit", map[string]string{"internal/kube/kube.go": src(`"qwen3-coder"`)}, []string{line("internal/kube/kube.go", 3, "qwen3-coder")}},
		{"qwen with a hyphen", map[string]string{"internal/kube/kube.go": src(`"Qwen-72B"`)}, []string{line("internal/kube/kube.go", 3, "Qwen-72B")}},
		{"llama", map[string]string{"internal/kube/kube.go": src(`"llama3"`)}, []string{line("internal/kube/kube.go", 3, "llama3")}},
		{"llama with a hyphen", map[string]string{"internal/kube/kube.go": src(`"llama-3.1"`)}, []string{line("internal/kube/kube.go", 3, "llama-3.1")}},
		{"mistral", map[string]string{"internal/kube/kube.go": src(`"mistral-large"`)}, []string{line("internal/kube/kube.go", 3, "mistral-large")}},
		{"grok", map[string]string{"internal/kube/kube.go": src(`"grok-4"`)}, []string{line("internal/kube/kube.go", 3, "grok-4")}},
		{"kimi", map[string]string{"internal/kube/kube.go": src(`"kimi-k2"`)}, []string{line("internal/kube/kube.go", 3, "kimi-k2")}},
		{"minimax", map[string]string{"internal/kube/kube.go": src(`"minimax-m2"`)}, []string{line("internal/kube/kube.go", 3, "minimax-m2")}},
		{"an interpreted string with a newline escape", map[string]string{"internal/kube/kube.go": src(`"x\ny gpt-4"`)}, []string{line("internal/kube/kube.go", 3, "gpt-4")}},
		{"a raw string with the name on its third line", map[string]string{"internal/kube/kube.go": "package kube\n\nvar x = `a\nb\nc grok-4`\n"}, []string{line("internal/kube/kube.go", 5, "grok-4")}},
		{"no model: claude-code", map[string]string{"internal/kube/kube.go": src(`"claude-code"`)}, nil},
		{"no model: /tmp/claude-1000/x", map[string]string{"internal/kube/kube.go": src(`"/tmp/claude-1000/x"`)}, nil},
		{"no model: mistral-key", map[string]string{"internal/kube/kube.go": src(`"mistral-key"`)}, nil},
		{"no model: github.com/anthropics/claude-agent-sdk-go", map[string]string{"internal/kube/kube.go": src(`"github.com/anthropics/claude-agent-sdk-go"`)}, nil},
		{"no model: claude-1000", map[string]string{"internal/kube/kube.go": src(`"claude-1000"`)}, nil},
		{"no model: deepseek-key", map[string]string{"internal/kube/kube.go": src(`"deepseek-key"`)}, nil},
		{"no model: minimax-key", map[string]string{"internal/kube/kube.go": src(`"minimax-key"`)}, nil},
		{"no model: o3", map[string]string{"internal/kube/kube.go": src(`"o3"`)}, nil},
		{"a model name: claude-2", map[string]string{"internal/kube/kube.go": src(`"claude-2"`)}, []string{line("internal/kube/kube.go", 3, "claude-2")}},
		{"a model name: claude-2.1", map[string]string{"internal/kube/kube.go": src(`"claude-2.1"`)}, []string{line("internal/kube/kube.go", 3, "claude-2.1")}},
		{"a model name: claude-3-opus", map[string]string{"internal/kube/kube.go": src(`"claude-3-opus"`)}, []string{line("internal/kube/kube.go", 3, "claude-3-opus")}},
		{"a model name: claude-3-5-sonnet", map[string]string{"internal/kube/kube.go": src(`"claude-3-5-sonnet"`)}, []string{line("internal/kube/kube.go", 3, "claude-3-5-sonnet")}},
		{"a model name: claude-instant-1", map[string]string{"internal/kube/kube.go": src(`"claude-instant-1"`)}, []string{line("internal/kube/kube.go", 3, "claude-instant-1")}},
		{"a model name: claude-haiku", map[string]string{"internal/kube/kube.go": src(`"claude-haiku"`)}, []string{line("internal/kube/kube.go", 3, "claude-haiku")}},
		{"a model name: mistral-nemo", map[string]string{"internal/kube/kube.go": src(`"mistral-nemo"`)}, []string{line("internal/kube/kube.go", 3, "mistral-nemo")}},
		{"a model name: mistral-7b", map[string]string{"internal/kube/kube.go": src(`"mistral-7b"`)}, []string{line("internal/kube/kube.go", 3, "mistral-7b")}},
		{"a model name: deepseek-reasoner", map[string]string{"internal/kube/kube.go": src(`"deepseek-reasoner"`)}, []string{line("internal/kube/kube.go", 3, "deepseek-reasoner")}},
		{"a model name: deepseek-v3", map[string]string{"internal/kube/kube.go": src(`"deepseek-v3"`)}, []string{line("internal/kube/kube.go", 3, "deepseek-v3")}},
		{"a model name: deepseek-r1", map[string]string{"internal/kube/kube.go": src(`"deepseek-r1"`)}, []string{line("internal/kube/kube.go", 3, "deepseek-r1")}},
		{"a model name: minimax-abab6", map[string]string{"internal/kube/kube.go": src(`"minimax-abab6"`)}, []string{line("internal/kube/kube.go", 3, "minimax-abab6")}},
		{"a model name: MiniMax-M2", map[string]string{"internal/kube/kube.go": src(`"MiniMax-M2"`)}, []string{line("internal/kube/kube.go", 3, "MiniMax-M2")}},
		{"a model name: sonnet-4.5", map[string]string{"internal/kube/kube.go": src(`"sonnet-4.5"`)}, []string{line("internal/kube/kube.go", 3, "sonnet-4.5")}},
		{"a model name: opus-4", map[string]string{"internal/kube/kube.go": src(`"opus-4"`)}, []string{line("internal/kube/kube.go", 3, "opus-4")}},
		{"a model name: haiku-3", map[string]string{"internal/kube/kube.go": src(`"haiku-3"`)}, []string{line("internal/kube/kube.go", 3, "haiku-3")}},
		{"a model name: gemini-pro", map[string]string{"internal/kube/kube.go": src(`"gemini-pro"`)}, []string{line("internal/kube/kube.go", 3, "gemini-pro")}},
		{"a model name: gemini-flash", map[string]string{"internal/kube/kube.go": src(`"gemini-flash"`)}, []string{line("internal/kube/kube.go", 3, "gemini-flash")}},
		{"a model name: gemini-ultra", map[string]string{"internal/kube/kube.go": src(`"gemini-ultra"`)}, []string{line("internal/kube/kube.go", 3, "gemini-ultra")}},
		{"a model name: gpt4", map[string]string{"internal/kube/kube.go": src(`"gpt4"`)}, []string{line("internal/kube/kube.go", 3, "gpt4")}},
		{"a model name: gpt-4", map[string]string{"internal/kube/kube.go": src(`"gpt-4"`)}, []string{line("internal/kube/kube.go", 3, "gpt-4")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			write(t, dir, c.change)
			got, err := run(dir, "main")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("refusals\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func TestExactModelNameCannotBeHeldOff(t *testing.T) {
	for _, off := range []string{`{"all": ["t-plan1"]}`, `{"structure/pg-name": ["t-plan1"], "all": ["t-plan1"]}`} {
		dir := repo(t)
		write(t, dir, map[string]string{
			"internal/kube/kube.go": "package kube\n\nvar x = \"gpt-4\"\n",
			layersFile:              strings.Replace(layersJSON, `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": `+off, 1),
		})
		got, err := run(dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !strings.HasPrefix(got[0], "rule/exact-model-name: internal/kube/kube.go:3 ") {
			t.Fatalf("off %s: refusals = %q, want the one of the literal", off, got)
		}
	}
	dir := repo(t)
	write(t, dir, map[string]string{layersFile: strings.Replace(layersJSON, `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": {"rule/exact-model-name": ["t-plan1"]}`, 1)})
	if _, err := run(dir, "main"); err == nil || !strings.Contains(err.Error(), `"rule/exact-model-name" is no rule name`) {
		t.Fatalf("run error = %v, want the off key refused by name", err)
	}
}
