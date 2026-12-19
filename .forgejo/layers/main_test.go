package main

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The base tree: an engine with a Runner of two methods, a store
// interface of one, one Pg name and one internal test file, a client and
// a kernel package that import nothing of the module, and four decision
// records.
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
	"architecture/decisions/0001-a.md": "# a record\n",
	"architecture/decisions/0002-b.md": "# a record\n",
	"architecture/decisions/0003-c.md": "# a record\n",
	"architecture/decisions/0004-d.md": "# a record\n",
	"cmd/factoryd/main.go":             "package main\n\nimport _ \"example.com/m/internal/factoryd\"\n\nfunc main() {}\n",
}

// layersJSON is the test tree's architecture/layers.json: the groups and
// the rules of the real one, the second form of an entry among them.
const layersJSON = `{
  "groups": {
    "kernel": ["internal/kernel", "internal/ask"],
    "ask": ["internal/ask"],
    "clients": ["internal/objects", "internal/kube", "internal/forge", "internal/registry"],
    "parts": ["internal/upkeep", "internal/roll", "internal/messenger", "internal/intake", "internal/projects",
      "internal/chain", "internal/agentdoc", "internal/metrics", "internal/freeze"],
    "engine": ["internal/factoryd"],
    "engine_imports": ["cmd/factoryd", "internal/console", {"package": "internal/facefixtures", "why": "builds fixtures"}],
    "words": ["internal/words"],
    "taskflow": ["internal/taskflow"],
    "parts_on_top": ["internal/freeze", "internal/agentdoc/capture", "internal/upkeep", "internal/projects", "internal/messenger", "internal/digest",
      "internal/monitor", "internal/intake", "internal/chain", "internal/roll"]
  },
  "rules": {
    "structure/kernel-imports": {"record": 1, "from": ["kernel"], "not": ["clients", "parts", "engine"],
      "says": "the kernel imports no client, no part and not the engine", "action": "Move the code that needs the import to the part that uses it."},
    "structure/kernel-below-ask": {"record": 1, "from": ["kernel"], "except": ["ask"], "not": ["ask"],
      "says": "the kernel sits below ask", "action": "Move the code that needs ask into internal/ask."},
    "structure/client-imports": {"record": 1, "from": ["clients"], "not": ["parts", "engine"],
      "says": "a client imports no part and not the engine", "action": "Move the code that needs the import to the part that uses the client."},
    "structure/engine-imports-part": {"record": 1, "from": ["engine"], "not": ["parts_on_top"],
      "says": "the engine imports no part that left it", "action": "Hand the engine a function that the program's start fills, or move the name down into the engine."},
    "structure/engine-importers": {"record": 1, "except": ["engine", "engine_imports", "parts_on_top"], "not": ["engine"],
      "says": "only the groups engine_imports and parts_on_top of architecture/layers.json import the engine", "action": "Import the part that holds the name, or move the name down to it."},
    "structure/words-imports": {"record": 1, "from": ["words"], "not": ["engine", "parts", "parts_on_top"],
      "says": "a package under internal/words imports no part and not the engine", "action": "Move the code that needs the import up to the part that uses it."},
    "structure/taskflow-imports": {"record": 1, "from": ["taskflow"], "not": ["engine", "parts", "parts_on_top"],
      "says": "the state machine imports no part and not the engine",
      "action": "Move the code that needs the import up to the part that uses it, or the name it needs down into a package both import."},
    "structure/taskflow-importers": {"record": 1, "from": ["engine"], "not": ["taskflow"],
      "says": "nothing under the engine imports the state machine",
      "action": "Move the name it needs down into a package both import, or the code that needs it up to the part that uses it."},
    "structure/method-count": {"record": 2},
    "structure/pg-name": {"record": 2},
    "structure/internal-test-files": {"record": 3},
    "structure/decision-numbers": {"record": 4}
  },
  "counted": ["Runner", "PGStore"]
}
`

// The first lines of the rules, as the program prints them.
const (
	kernelHead          = "structure/kernel-imports: the kernel imports no client, no part and not the engine (decision 0001). Move the code that needs the import to the part that uses it."
	belowAskHead        = "structure/kernel-below-ask: the kernel sits below ask (decision 0001). Move the code that needs ask into internal/ask."
	clientHead          = "structure/client-imports: a client imports no part and not the engine (decision 0001). Move the code that needs the import to the part that uses the client."
	engineImportsHead   = "structure/engine-imports-part: the engine imports no part that left it (decision 0001). Hand the engine a function that the program's start fills, or move the name down into the engine."
	engineImportersHead = "structure/engine-importers: only the groups engine_imports and parts_on_top of architecture/layers.json import the engine (decision 0001). Import the part that holds the name, or move the name down to it."
	wordsHead           = "structure/words-imports: a package under internal/words imports no part and not the engine (decision 0001). Move the code that needs the import up to the part that uses it."
	taskflowHead        = "structure/taskflow-imports: the state machine imports no part and not the engine (decision 0001). Move the code that needs the import up to the part that uses it, or the name it needs down into a package both import."
	taskflowersHead     = "structure/taskflow-importers: nothing under the engine imports the state machine (decision 0001). Move the name it needs down into a package both import, or the code that needs it up to the part that uses it."
	methodHead          = "structure/method-count: the engine's shared types and its interface Store get no new method (decision 0002). A new method goes on the type of its part, the part its file name's prefix names, and the store's SQL goes on that part's store type."
	pgHead              = "structure/pg-name: no new top-level name starts with Pg and a capital (decision 0002). The store's names go to the part that owns the table, and a test of a part's store is that part's test."
	internalHead        = "structure/internal-test-files: a package has no more test files of its own package than at the merge base (decision 0003). A new test file declares the package name with the suffix _test and tests exported names."
	numbersHead         = "structure/decision-numbers: the decision records have numbers from 0001 without a gap, and no number twice (decision 0004). Give the later of two records with one number the next free number, and close a gap by renumbering the record after it."
	exactHead           = "rule/exact-model-name: only the gateway's model map names an exact model. Code names a model class: small, big, premium or vision."
)

// found is the refusal of a rule: its first line and a line for each
// place.
func found(head string, places ...string) []string {
	return []string{head + "\n  " + strings.Join(places, "\n  ")}
}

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

// refusals runs the program on a fresh tree, with the paths of remove
// removed and change written into it.
func refusals(t *testing.T, change map[string]string, remove ...string) []string {
	t.Helper()
	dir := repo(t)
	for _, r := range remove {
		if err := os.RemoveAll(filepath.Join(dir, r)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, dir, change)
	got, err := run(dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func imp(pkg, path string) string {
	return "package " + pkg + "\n\nimport _ \"example.com/m/" + path + "\"\n"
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
			name:   "a package under internal/words imports the engine, which breaks two rules",
			change: map[string]string{"internal/words/casekinds/kind.go": imp("casekinds", "internal/factoryd")},
			want: slices.Concat(found(engineImportersHead, "internal/words/casekinds imports internal/factoryd"),
				found(wordsHead, "internal/words/casekinds imports internal/factoryd")),
		},
		{
			name:   "a package under internal/words imports a part",
			change: map[string]string{"internal/words/casekinds/kind.go": imp("casekinds", "internal/roll")},
			want:   found(wordsHead, "internal/words/casekinds imports internal/roll"),
		},
		{
			name: "a package under internal/words imports a part that sits on top",
			change: map[string]string{
				"internal/freeze/freeze.go":        "package freeze\n",
				"internal/words/casekinds/kind.go": imp("casekinds", "internal/freeze"),
			},
			want: found(wordsHead, "internal/words/casekinds imports internal/freeze"),
		},
		{
			name: "the engine and the kernel import a package under internal/words",
			change: map[string]string{
				"internal/factoryd/runner.go": "package factoryd\n\nimport _ \"example.com/m/internal/words/casekinds\"\n\n" + strings.Replace(baseTree["internal/factoryd/runner.go"], "package factoryd\n\n", "", 1),
				"internal/kernel/kernel.go":   imp("kernel", "internal/words/casekinds"),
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
			change: map[string]string{"internal/kernel/kernel.go": imp("kernel", "internal/kube")},
			want:   found(kernelHead, "internal/kernel imports internal/kube"),
		},
		{
			name:   "the kernel imports the engine, which breaks two rules",
			change: map[string]string{"internal/kernel/kernel.go": imp("kernel", "internal/factoryd")},
			want:   slices.Concat(found(engineImportersHead, "internal/kernel imports internal/factoryd"), found(kernelHead, "internal/kernel imports internal/factoryd")),
		},
		{
			name:   "ask imports a part",
			change: map[string]string{"internal/ask/ask.go": imp("ask", "internal/roll")},
			want:   found(kernelHead, "internal/ask imports internal/roll"),
		},
		{
			name:   "the kernel imports ask",
			change: map[string]string{"internal/kernel/kernel.go": imp("kernel", "internal/ask")},
			want:   found(belowAskHead, "internal/kernel imports internal/ask"),
		},
		{
			name:   "a client imports a part",
			change: map[string]string{"internal/kube/kube.go": imp("kube", "internal/roll")},
			want:   found(clientHead, "internal/kube imports internal/roll"),
		},
		{
			name:   "a part imports the engine",
			change: map[string]string{"internal/metrics/metrics.go": imp("metrics", "internal/factoryd")},
			want:   found(engineImportersHead, "internal/metrics imports internal/factoryd"),
		},
		{
			name: "three packages import the engine: one refusal with three places",
			change: map[string]string{
				"internal/metrics/metrics.go": imp("metrics", "internal/factoryd"),
				"internal/a/a.go":             imp("a", "internal/factoryd"),
				"internal/b/b.go":             imp("b", "internal/factoryd"),
			},
			want: found(engineImportersHead, "internal/a imports internal/factoryd", "internal/b imports internal/factoryd", "internal/metrics imports internal/factoryd"),
		},
		{
			name: "a package below the engine is the engine",
			change: map[string]string{
				"internal/factoryd/workflow/workflow.go": "package workflow\n",
				"internal/metrics/metrics.go":            imp("metrics", "internal/factoryd/workflow"),
			},
			want: found(engineImportersHead, "internal/metrics imports internal/factoryd/workflow"),
		},
		{
			name:   "the face fixtures import the engine",
			change: map[string]string{"internal/facefixtures/fixtures.go": imp("facefixtures", "internal/factoryd")},
		},
		{
			name:   "a part that left the engine imports it",
			change: map[string]string{"internal/freeze/freeze.go": imp("freeze", "internal/factoryd")},
		},
		{
			name: "the engine imports a part that left it",
			change: map[string]string{
				"internal/freeze/freeze.go":   "package freeze\n",
				"internal/factoryd/freeze.go": imp("factoryd", "internal/freeze"),
			},
			want: found(engineImportsHead, "internal/factoryd imports internal/freeze"),
		},
		{
			name:   "a test file of the kernel may import a client",
			change: map[string]string{"internal/kernel/kernel_test.go": imp("kernel_test", "internal/kube")},
		},
		{
			name:   "Runner gains a method",
			change: map[string]string{"internal/factoryd/gates_merge.go": "package factoryd\n\nfunc (r *Runner) Merge() {}\n"},
			want:   found(methodHead, "Runner has 3 methods, 2 at the merge base, new: Merge (gates_merge.go)"),
		},
		{
			name:   "PGStore gains a method",
			change: map[string]string{"internal/factoryd/store_more.go": "package factoryd\n\nfunc (s *PGStore) More() error { return nil }\n"},
			want:   found(methodHead, "PGStore has 2 methods, 1 at the merge base, new: More (store_more.go)"),
		},
		{
			name:   "Store gains a method",
			change: map[string]string{"internal/factoryd/runner.go": strings.Replace(baseTree["internal/factoryd/runner.go"], "\tTask() error\n", "\tTask() error\n\tMore() error\n", 1)},
			want:   found(methodHead, "Store has 2 methods, 1 at the merge base, new: More (runner.go)"),
		},
		{
			name:   "a new Pg name",
			change: map[string]string{"internal/factoryd/pgexport.go": "package factoryd\n\nconst PgNew = 2\n"},
			want:   found(pgHead, "PgNew in internal/factoryd/pgexport.go"),
		},
		{
			name:   "a name that only starts with Pg and a small letter is no Pg name",
			change: map[string]string{"internal/factoryd/pages.go": "package factoryd\n\nfunc Pgdump() {}\n"},
		},
		{
			name:   "a new internal test file",
			change: map[string]string{"internal/factoryd/more_test.go": "package factoryd\n"},
			want:   found(internalHead, "internal/factoryd has 2, 1 at the merge base"),
		},
		{
			name:   "an internal test file in a new directory",
			change: map[string]string{"internal/upkeep/upkeep.go": "package upkeep\n", "internal/upkeep/upkeep_test.go": "package upkeep\n"},
			want:   found(internalHead, "internal/upkeep has 1, 0 at the merge base"),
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
			want: found(internalHead, "internal/taskflow has 2, 1 at the merge base"),
		},
		{
			name:   "the state machine imports the engine, which breaks two rules",
			change: map[string]string{"internal/taskflow/workflow.go": imp("taskflow", "internal/factoryd")},
			want:   slices.Concat(found(engineImportersHead, "internal/taskflow imports internal/factoryd"), found(taskflowHead, "internal/taskflow imports internal/factoryd")),
		},
		{
			name: "the state machine imports a part that sits on top",
			change: map[string]string{
				"internal/freeze/freeze.go":     "package freeze\n",
				"internal/taskflow/workflow.go": imp("taskflow", "internal/freeze"),
			},
			want: found(taskflowHead, "internal/taskflow imports internal/freeze"),
		},
		{
			name: "the engine imports the state machine",
			change: map[string]string{
				"internal/taskflow/workflow.go": "package taskflow\n",
				"internal/factoryd/states.go":   imp("factoryd", "internal/taskflow"),
			},
			want: found(taskflowersHead, "internal/factoryd imports internal/taskflow"),
		},
		{
			name: "cmd/factoryd and the engine's tests import the state machine",
			change: map[string]string{
				"internal/taskflow/workflow.go":    "package taskflow\n",
				"cmd/factoryd/main.go":             "package main\n\nimport _ \"example.com/m/internal/factoryd\"\nimport _ \"example.com/m/internal/taskflow\"\n\nfunc main() {}\n",
				"internal/factoryd/replay_test.go": imp("factoryd_test", "internal/taskflow"),
			},
		},
		{
			name: "two rules with their refusals in the order of their names",
			change: map[string]string{
				"internal/kube/kube.go":         imp("kube", "internal/roll"),
				"internal/factoryd/pgexport.go": "package factoryd\n\nconst PgNew = 2\n",
			},
			want: slices.Concat(found(clientHead, "internal/kube imports internal/roll"), found(pgHead, "PgNew in internal/factoryd/pgexport.go")),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := refusals(t, c.change, c.remove...); !slices.Equal(got, c.want) {
				t.Fatalf("refusals\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

// Each fault of the rule file ends the program with one line that names
// it, also while every rule is off.
func TestTheRuleFile(t *testing.T) {
	rule := func(name string) string {
		return regexp.MustCompile(`"` + regexp.QuoteMeta(name) + `": \{[^}]*\}`).FindString(layersJSON)
	}
	without := func(name string) string { return strings.Replace(layersJSON, rule(name)+",\n", "", 1) }
	edit := func(name, old, new string) string {
		return strings.Replace(layersJSON, rule(name), strings.Replace(rule(name), old, new, 1), 1)
	}
	for _, c := range []struct {
		name string
		file string
		want string
	}{
		{"a missing file", "", "architecture/layers.json: open "},
		{"malformed JSON", "{", "architecture/layers.json: unexpected EOF"},
		{"an unknown key", strings.Replace(layersJSON, `"counted"`, `"counter"`, 1), `unknown field "counter"`},
		{"an unknown key of a rule", edit("structure/kernel-imports", `"says"`, `"sayz"`), `unknown field "sayz"`},
		{"no counted", strings.Replace(layersJSON, `"counted": ["Runner", "PGStore"]`, `"off": {}`, 1), `key "counted" is missing, empty or holds an empty name`},
		{"an entry that is neither string nor object", strings.Replace(layersJSON, `"internal/ask"]`, "3]", 1), "want a string or an object"},
		{"an object without a package", strings.Replace(layersJSON, `"package": "internal/facefixtures", `, "", 1),
			`architecture/layers.json: the group engine_imports is empty or holds an empty name. Give it one package at least, or remove it.`},
		{"no group engine", strings.Replace(layersJSON, `"engine": ["internal/factoryd"],`, `"core": ["internal/factoryd"],`, 1),
			`architecture/layers.json: the rule structure/client-imports names the group "engine" in not, and groups has none of that name. Add the group, or name one of ask, clients, core, engine_imports, kernel, parts, parts_on_top, taskflow, words.`},
		{"no group engine for the method count", strings.ReplaceAll(layersJSON, `"engine"`, `"core"`),
			`architecture/layers.json: groups has no group engine, which structure/method-count reads: the packages where the types of counted sit. Add it.`},
		{"a rule name without structure/", strings.Replace(layersJSON, `"structure/kernel-imports"`, `"kernel-imports"`, 1),
			`architecture/layers.json: rules: "kernel-imports" is no rule name. Name a rule as structure/ and lower-case letters, digits and hyphens.`},
		{"a group that does not exist", edit("structure/kernel-imports", `"from": ["kernel"]`, `"from": ["kernels"]`),
			`architecture/layers.json: the rule structure/kernel-imports names the group "kernels" in from, and groups has none of that name. Add the group, or name one of ask, clients, engine, engine_imports, kernel, parts, parts_on_top, taskflow, words.`},
		{"a group of except that does not exist", edit("structure/kernel-below-ask", `"except": ["ask"]`, `"except": ["asks"]`),
			`the rule structure/kernel-below-ask names the group "asks" in except, and groups has none of that name.`},
		{"no not", edit("structure/kernel-imports", `"not": ["clients", "parts", "engine"]`, `"not": []`),
			`architecture/layers.json: the rule structure/kernel-imports has no not. Name the groups whose packages its packages may not import.`},
		{"no says", edit("structure/kernel-imports", `"says": "the kernel imports no client, no part and not the engine", `, ``),
			`architecture/layers.json: the rule structure/kernel-imports has no says. Say in one sentence what it protects.`},
		{"no action", edit("structure/kernel-imports", `, "action": "Move the code that needs the import to the part that uses it."`, ``),
			`architecture/layers.json: the rule structure/kernel-imports has no action. Say in one sentence what a card that breaks it does.`},
		{"says with a full stop", edit("structure/kernel-imports", `not the engine"`, `not the engine."`),
			`architecture/layers.json: the rule structure/kernel-imports: says ends with a full stop. Remove it: the program writes the decision after it.`},
		{"no record", edit("structure/kernel-imports", `"record": 1, `, ``),
			`architecture/layers.json: the rule structure/kernel-imports names no decision record. Give it record, the number of the record that holds its reason.`},
		{"a record with no file", edit("structure/kernel-imports", `"record": 1`, `"record": 9`),
			`architecture/layers.json: the rule structure/kernel-imports names the decision record 0009, and architecture/decisions has no file with that number. Write the record, or name the record that holds the rule's reason.`},
		{"a rule with only record that the program does not carry", strings.Replace(layersJSON, `"structure/pg-name": {"record": 2},`, `"structure/pg-name": {"record": 2}, "structure/new-thing": {"record": 2},`, 1),
			`architecture/layers.json: the rule structure/new-thing has only record, and the program carries no rule of that name as code. Give it not, says and action, or remove it.`},
		{"a rule the program carries with more than record", edit("structure/pg-name", `{"record": 2}`, `{"record": 2, "says": "no Pg"}`),
			`architecture/layers.json: the program carries the rule structure/pg-name as code. Give it record alone.`},
		{"a rule the program carries left out", without("structure/pg-name"),
			`architecture/layers.json: rules has no rule structure/pg-name, which the program carries as code. Add it with record, the number of the record that holds its reason.`},
		{"an off key that is no rule of rules", strings.Replace(layersJSON, `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": {"structure/no-such-rule": ["t-plan1"]}`, 1),
			`architecture/layers.json: off: "structure/no-such-rule" is no rule of rules. Name a rule that rules holds, or all.`},
		{"a fault while every rule is off", strings.Replace(edit("structure/kernel-imports", `"record": 1`, `"record": 9`), `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": {"all": ["t-plan1"]}`, 1),
			`names the decision record 0009, and architecture/decisions has no file with that number`},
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
			if _, err := run(dir, "main"); err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "\n") {
				t.Fatalf("run error = %v, want one line that holds %q", err, c.want)
			}
		})
	}
}

// One change brings a new kind of rule and the rule that uses it: the
// changed program judges the rule file that names the new rule and finds
// it sound, and the program before the change refuses that file. So the
// pull request's own copy of the program must judge it.
func TestANewKindOfRuleAndItsRuleComeInOneChange(t *testing.T) {
	const rule = `"structure/new-kind": {"record": 2},`
	dir := repo(t)
	write(t, dir, map[string]string{layersFile: strings.Replace(layersJSON, `"structure/pg-name": {"record": 2},`, `"structure/pg-name": {"record": 2}, `+rule, 1)})
	want := "architecture/layers.json: the rule structure/new-kind has only record, and the program carries no rule of that name as code. Give it not, says and action, or remove it."
	if _, err := run(dir, "main"); err == nil || err.Error() != want {
		t.Fatalf("the program before the change: %v, want %q", err, want)
	}
	program := t.TempDir()
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	const anchor = "var codeRules = map[string]struct{ says, action string }{\n"
	if !strings.Contains(string(src), anchor) {
		t.Fatalf("main.go lacks %q", anchor)
	}
	changed := strings.Replace(string(src), anchor, anchor+"\t\"structure/new-kind\": {\"a new kind holds\", \"Do what it asks.\"},\n", 1)
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	write(t, program, map[string]string{"main.go": changed, "go.mod": string(mod)})
	cmd := exec.Command("go", "run", ".", dir, "main")
	cmd.Dir = program
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("the changed program: %v\n%s\nwant it silent", err, out)
	}
}

// The rules are the file's: a rule added to it refuses with no change of
// the program, a rule removed from it refuses nothing, and a package moved
// between groups moves its rules.
func TestTheRulesComeFromTheFile(t *testing.T) {
	added := strings.Replace(layersJSON, `"structure/method-count"`, `"structure/kube-alone": {"record": 3, "from": ["clients"], "not": ["kernel"],
      "says": "a client stands alone", "action": "Copy what it needs."},
    "structure/method-count"`, 1)
	removed := regexp.MustCompile(`"structure/client-imports": \{[^}]*\},\n\s*`).ReplaceAllString(layersJSON, "")
	moved := strings.Replace(layersJSON, `"internal/kube",`, `"internal/other",`, 1)
	for _, c := range []struct {
		name   string
		change map[string]string
		want   []string
	}{
		{"an added rule", map[string]string{layersFile: added, "internal/kube/kube.go": imp("kube", "internal/kernel")},
			found("structure/kube-alone: a client stands alone (decision 0003). Copy what it needs.", "internal/kube imports internal/kernel")},
		{"a removed rule", map[string]string{layersFile: removed, "internal/kube/kube.go": imp("kube", "internal/roll")}, nil},
		{"a moved package", map[string]string{layersFile: moved, "internal/kube/kube.go": imp("kube", "internal/roll"), "internal/other/other.go": imp("other", "internal/roll")},
			found(clientHead, "internal/other imports internal/roll")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := refusals(t, c.change); !slices.Equal(got, c.want) {
				t.Fatalf("refusals\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

// A rule that is off refuses nothing: its own name with a plan's id, or
// all. An empty list holds nothing off.
func TestARuleThatIsOffRefusesNothing(t *testing.T) {
	broken := map[string]string{
		"internal/kernel/kernel.go":     imp("kernel", "internal/kube"),
		"internal/factoryd/pgexport.go": "package factoryd\n\nconst PgNew = 2\n",
	}
	kernel, pg := found(kernelHead, "internal/kernel imports internal/kube"), found(pgHead, "PgNew in internal/factoryd/pgexport.go")
	for _, c := range []struct {
		name string
		off  string
		want []string
	}{
		{"no rule is off", `{}`, slices.Concat(kernel, pg)},
		{"the kernel's rule is off", `{"structure/kernel-imports": ["t-plan1"]}`, pg},
		{"an empty list holds nothing off", `{"structure/kernel-imports": []}`, slices.Concat(kernel, pg)},
		{"all is off", `{"all": ["t-plan1", "t-plan2"]}`, nil},
		{"an empty all holds nothing off", `{"all": [], "structure/pg-name": ["t-plan1"]}`, kernel},
	} {
		t.Run(c.name, func(t *testing.T) {
			change := plus(broken, layersFile, withOff(c.off))
			if got := refusals(t, change); !slices.Equal(got, c.want) {
				t.Fatalf("refusals\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func withOff(off string) string {
	return strings.Replace(layersJSON, `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": `+off, 1)
}

// plus is m with one more file.
func plus(m map[string]string, name, body string) map[string]string {
	out := map[string]string{name: body}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// The decision records run from 0001 without a gap, and no number twice.
// Every rule of the fixture names a record that each case holds.
func TestDecisionNumbers(t *testing.T) {
	for _, c := range []struct {
		name   string
		files  []string
		record string
		off    bool
		places []string
	}{
		{"one to three", []string{"0001-a.md", "0002-b.md", "0003-c.md", "README.md"}, "1", false, nil},
		{"a gap", []string{"0001-a.md", "0003-c.md", "0004-d.md"}, "1", false, []string{"0003-c.md follows a gap at 0002"}},
		{"no first record", []string{"0002-b.md"}, "2", false, []string{"0002-b.md follows a gap at 0001"}},
		{"a number twice", []string{"0001-a.md", "0002-b.md", "0002-c.md"}, "1", false, []string{"0002-b.md, 0002-c.md share 0002"}},
		{"a number twice and a gap", []string{"0001-a.md", "0001-b.md", "0003-c.md"}, "1", false, []string{"0001-a.md, 0001-b.md share 0001", "0003-c.md follows a gap at 0002"}},
		{"a gap while the rule is off", []string{"0001-a.md", "0003-c.md"}, "1", true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := regexp.MustCompile(`"record": \d+`).ReplaceAllString(layersJSON, `"record": `+c.record)
			if c.off {
				file = strings.Replace(file, `"counted": ["Runner", "PGStore"]`, `"counted": ["Runner", "PGStore"], "off": {"structure/decision-numbers": ["t-plan1"]}`, 1)
			}
			files := map[string]string{layersFile: file}
			for _, f := range c.files {
				files[path.Join(decisionsDir, f)] = "# a record\n"
			}
			var want []string
			if len(c.places) > 0 {
				want = found(strings.Replace(numbersHead, "(decision 0004)", "(decision 000"+c.record+")", 1), c.places...)
			}
			if got := refusals(t, files, decisionsDir); !slices.Equal(got, want) {
				t.Fatalf("refusals\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestExactModelName(t *testing.T) {
	at := func(file string, n int, name string) string {
		return file + ":" + strconv.Itoa(n) + " names \"" + name + "\""
	}
	src := func(lit string) string { return "package kube\n\nvar x = " + lit + "\n" }
	for _, c := range []struct {
		name   string
		change map[string]string
		want   []string
	}{
		{"a literal in a non-test file", map[string]string{"internal/kube/kube.go": src(`"glm-5.1"`)}, found(exactHead, at("internal/kube/kube.go", 3, "glm-5.1"))},
		{"a literal in a test file", map[string]string{"internal/kube/kube_test.go": strings.Replace(src(`"gpt-4o"`), "package kube", "package kube_test", 1)}, nil},
		{"a literal under testdata", map[string]string{"internal/kube/testdata/x.go": src(`"gpt-4o"`)}, nil},
		{"a literal under a dot folder", map[string]string{".forgejo/x/x.go": src(`"gpt-4o"`)}, nil},
		{"a comment", map[string]string{"internal/kube/kube.go": "package kube\n\n// gpt-4o\n/* claude-opus-4 */\nvar x = 1\n"}, nil},
		{"a raw string literal", map[string]string{"internal/kube/kube.go": "package kube\n\nvar x = `a\nb gemini-2.5-pro c`\n"}, found(exactHead, at("internal/kube/kube.go", 4, "gemini-2.5-pro"))},
		{"two names in one literal", map[string]string{"internal/kube/kube.go": src(`"grok-3, GPT-4."`)}, found(exactHead, at("internal/kube/kube.go", 3, "grok-3"), at("internal/kube/kube.go", 3, "GPT-4"))},
		{"words that are no model name", map[string]string{"internal/kube/kube.go": src(`"claude mcp add; glm gpt o1 llama claude- xgpt-4 qwen mistral"`)}, nil},
		{"glm", map[string]string{"internal/kube/kube.go": src(`"glm-4"`)}, found(exactHead, at("internal/kube/kube.go", 3, "glm-4"))},
		{"gpt", map[string]string{"internal/kube/kube.go": src(`"gpt-5"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gpt-5"))},
		{"o mini", map[string]string{"internal/kube/kube.go": src(`"o3-mini"`)}, found(exactHead, at("internal/kube/kube.go", 3, "o3-mini"))},
		{"o preview", map[string]string{"internal/kube/kube.go": src(`"o1-preview"`)}, found(exactHead, at("internal/kube/kube.go", 3, "o1-preview"))},
		{"claude by name", map[string]string{"internal/kube/kube.go": src(`"claude-opus-4-1"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-opus-4-1"))},
		{"claude by number", map[string]string{"internal/kube/kube.go": src(`"claude-3-haiku"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-3-haiku"))},
		{"gemini", map[string]string{"internal/kube/kube.go": src(`"gemini-2"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gemini-2"))},
		{"deepseek", map[string]string{"internal/kube/kube.go": src(`"deepseek-chat"`)}, found(exactHead, at("internal/kube/kube.go", 3, "deepseek-chat"))},
		{"qwen with a digit", map[string]string{"internal/kube/kube.go": src(`"qwen3-coder"`)}, found(exactHead, at("internal/kube/kube.go", 3, "qwen3-coder"))},
		{"qwen with a hyphen", map[string]string{"internal/kube/kube.go": src(`"Qwen-72B"`)}, found(exactHead, at("internal/kube/kube.go", 3, "Qwen-72B"))},
		{"llama", map[string]string{"internal/kube/kube.go": src(`"llama3"`)}, found(exactHead, at("internal/kube/kube.go", 3, "llama3"))},
		{"llama with a hyphen", map[string]string{"internal/kube/kube.go": src(`"llama-3.1"`)}, found(exactHead, at("internal/kube/kube.go", 3, "llama-3.1"))},
		{"mistral", map[string]string{"internal/kube/kube.go": src(`"mistral-large"`)}, found(exactHead, at("internal/kube/kube.go", 3, "mistral-large"))},
		{"grok", map[string]string{"internal/kube/kube.go": src(`"grok-4"`)}, found(exactHead, at("internal/kube/kube.go", 3, "grok-4"))},
		{"kimi", map[string]string{"internal/kube/kube.go": src(`"kimi-k2"`)}, found(exactHead, at("internal/kube/kube.go", 3, "kimi-k2"))},
		{"minimax", map[string]string{"internal/kube/kube.go": src(`"minimax-m2"`)}, found(exactHead, at("internal/kube/kube.go", 3, "minimax-m2"))},
		{"an interpreted string with a newline escape", map[string]string{"internal/kube/kube.go": src(`"x\ny gpt-4"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gpt-4"))},
		{"a raw string with the name on its third line", map[string]string{"internal/kube/kube.go": "package kube\n\nvar x = `a\nb\nc grok-4`\n"}, found(exactHead, at("internal/kube/kube.go", 5, "grok-4"))},
		{"no model: claude-code", map[string]string{"internal/kube/kube.go": src(`"claude-code"`)}, nil},
		{"no model: /tmp/claude-1000/x", map[string]string{"internal/kube/kube.go": src(`"/tmp/claude-1000/x"`)}, nil},
		{"no model: mistral-key", map[string]string{"internal/kube/kube.go": src(`"mistral-key"`)}, nil},
		{"no model: github.com/anthropics/claude-agent-sdk-go", map[string]string{"internal/kube/kube.go": src(`"github.com/anthropics/claude-agent-sdk-go"`)}, nil},
		{"no model: claude-1000", map[string]string{"internal/kube/kube.go": src(`"claude-1000"`)}, nil},
		{"no model: deepseek-key", map[string]string{"internal/kube/kube.go": src(`"deepseek-key"`)}, nil},
		{"no model: minimax-key", map[string]string{"internal/kube/kube.go": src(`"minimax-key"`)}, nil},
		{"no model: o3", map[string]string{"internal/kube/kube.go": src(`"o3"`)}, nil},
		{"a model name: claude-2", map[string]string{"internal/kube/kube.go": src(`"claude-2"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-2"))},
		{"a model name: claude-2.1", map[string]string{"internal/kube/kube.go": src(`"claude-2.1"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-2.1"))},
		{"a model name: claude-3-opus", map[string]string{"internal/kube/kube.go": src(`"claude-3-opus"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-3-opus"))},
		{"a model name: claude-3-5-sonnet", map[string]string{"internal/kube/kube.go": src(`"claude-3-5-sonnet"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-3-5-sonnet"))},
		{"a model name: claude-instant-1", map[string]string{"internal/kube/kube.go": src(`"claude-instant-1"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-instant-1"))},
		{"a model name: claude-haiku", map[string]string{"internal/kube/kube.go": src(`"claude-haiku"`)}, found(exactHead, at("internal/kube/kube.go", 3, "claude-haiku"))},
		{"a model name: mistral-nemo", map[string]string{"internal/kube/kube.go": src(`"mistral-nemo"`)}, found(exactHead, at("internal/kube/kube.go", 3, "mistral-nemo"))},
		{"a model name: mistral-7b", map[string]string{"internal/kube/kube.go": src(`"mistral-7b"`)}, found(exactHead, at("internal/kube/kube.go", 3, "mistral-7b"))},
		{"a model name: deepseek-reasoner", map[string]string{"internal/kube/kube.go": src(`"deepseek-reasoner"`)}, found(exactHead, at("internal/kube/kube.go", 3, "deepseek-reasoner"))},
		{"a model name: deepseek-v3", map[string]string{"internal/kube/kube.go": src(`"deepseek-v3"`)}, found(exactHead, at("internal/kube/kube.go", 3, "deepseek-v3"))},
		{"a model name: deepseek-r1", map[string]string{"internal/kube/kube.go": src(`"deepseek-r1"`)}, found(exactHead, at("internal/kube/kube.go", 3, "deepseek-r1"))},
		{"a model name: minimax-abab6", map[string]string{"internal/kube/kube.go": src(`"minimax-abab6"`)}, found(exactHead, at("internal/kube/kube.go", 3, "minimax-abab6"))},
		{"a model name: MiniMax-M2", map[string]string{"internal/kube/kube.go": src(`"MiniMax-M2"`)}, found(exactHead, at("internal/kube/kube.go", 3, "MiniMax-M2"))},
		{"a model name: sonnet-4.5", map[string]string{"internal/kube/kube.go": src(`"sonnet-4.5"`)}, found(exactHead, at("internal/kube/kube.go", 3, "sonnet-4.5"))},
		{"a model name: opus-4", map[string]string{"internal/kube/kube.go": src(`"opus-4"`)}, found(exactHead, at("internal/kube/kube.go", 3, "opus-4"))},
		{"a model name: haiku-3", map[string]string{"internal/kube/kube.go": src(`"haiku-3"`)}, found(exactHead, at("internal/kube/kube.go", 3, "haiku-3"))},
		{"a model name: gemini-pro", map[string]string{"internal/kube/kube.go": src(`"gemini-pro"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gemini-pro"))},
		{"a model name: gemini-flash", map[string]string{"internal/kube/kube.go": src(`"gemini-flash"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gemini-flash"))},
		{"a model name: gemini-ultra", map[string]string{"internal/kube/kube.go": src(`"gemini-ultra"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gemini-ultra"))},
		{"a model name: gpt4", map[string]string{"internal/kube/kube.go": src(`"gpt4"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gpt4"))},
		{"a model name: gpt-4", map[string]string{"internal/kube/kube.go": src(`"gpt-4"`)}, found(exactHead, at("internal/kube/kube.go", 3, "gpt-4"))},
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
		got := refusals(t, map[string]string{"internal/kube/kube.go": "package kube\n\nvar x = \"gpt-4\"\n", layersFile: withOff(off)})
		if want := found(exactHead, `internal/kube/kube.go:3 names "gpt-4"`); !slices.Equal(got, want) {
			t.Fatalf("off %s: refusals\n%q\nwant\n%q", off, got, want)
		}
	}
	dir := repo(t)
	write(t, dir, map[string]string{layersFile: withOff(`{"rule/exact-model-name": ["t-plan1"]}`)})
	if _, err := run(dir, "main"); err == nil || !strings.Contains(err.Error(), `off: "rule/exact-model-name" is no rule of rules`) {
		t.Fatalf("run error = %v, want the off key refused by name", err)
	}
}

// The repository's own rule file loads: each rule names a record that
// architecture/decisions holds, and the file holds every rule the program
// carries as code. Whether the tree breaks a rule is the program's run to
// say, in the same job.
func TestTheRealRuleFileLoads(t *testing.T) {
	if _, err := loadRules("../.."); err != nil {
		t.Fatal(err)
	}
}
