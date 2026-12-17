package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The base tree: an engine with a Runner of two methods, a store
// interface of one, a fake of one, one Pg name and one internal test file;
// a client and a kernel package that import nothing of the module.
var baseTree = map[string]string{
	"go.mod":                           "module example.com/m\n\ngo 1.26.0\n",
	"internal/factoryd/runner.go":      "package factoryd\n\ntype Runner struct{}\n\nfunc (r *Runner) A() {}\nfunc (Runner) B() {}\n\ntype Store interface {\n\tTask() error\n}\n\ntype PGStore struct{}\n\nfunc (s *PGStore) Task() error { return nil }\n\nvar PgOld = 1\n",
	"internal/factoryd/runner_test.go": "package factoryd\n\ntype fakeStore struct{}\n\nfunc (f *fakeStore) Task() error { return nil }\n",
	"internal/kube/kube.go":            "package kube\n",
	"internal/kernel/kernel.go":        "package kernel\n",
	"internal/ask/ask.go":              "package ask\n",
	"internal/roll/roll.go":            "package roll\n",
	"internal/metrics/metrics.go":      "package metrics\n",
	"internal/words/casekinds/kind.go": "package casekinds\n",
	"cmd/factoryd/main.go":             "package main\n\nimport _ \"example.com/m/internal/factoryd\"\n\nfunc main() {}\n",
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
			want:   []string{"internal/metrics imports internal/factoryd: only cmd/factoryd, internal/console and the parts that left it ("},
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
			name:   "fakeStore gains a method",
			change: map[string]string{"internal/factoryd/runner_test.go": baseTree["internal/factoryd/runner_test.go"] + "\nfunc (f *fakeStore) More() error { return nil }\n"},
			want:   []string{"fakeStore has 2 methods, 1 at the merge base. New: More (runner_test.go)."},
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
			change: map[string]string{"internal/factoryd/other_test.go": "package factoryd\n\ntype fakeStore struct{}\n\nfunc (f *fakeStore) Task() error { return nil }\n"},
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
