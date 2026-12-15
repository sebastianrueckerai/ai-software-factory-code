package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// tree copies the policy package's fixture tree into a temporary
// directory, with the generated schemas under schema/.
func tree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files, err := policy.ReadDir("../../internal/policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"schema", "--out", filepath.Join(dir, "schema"), "--commit", commit}, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("schema exit %d", code)
	}
	for name, b := range files {
		write(t, filepath.Join(dir, name), string(b))
	}
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// commit is the code commit the tests' schema copies name.
const commit = "0123456789abcdef0123456789abcdef01234567"

func TestConfigCheck(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := tree(t)
	if code := run([]string{"config", "check", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("valid tree: exit %d: %s", code, stderr.String())
	}
	if want := dir + ": ok, 4 projects, 2 processes, 1 template\nopen cards per track: checked by the running factoryd only\n"; stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}

	for name, tc := range map[string]struct {
		change func(dir string)
		want   []string
	}{
		"invalid enum and unknown key": {func(dir string) {
			write(t, filepath.Join(dir, "projects/ai-software-factory-infra.yaml"), "# yaml-language-server: $schema=../schema/project.schema.json\nrepository: sf/ai-software-factory-infra\nmerge_rule: human\nobjects: flux\nagents: none\n")
			b, _ := os.ReadFile(filepath.Join(dir, "processes/spec.yaml"))
			write(t, filepath.Join(dir, "processes/spec.yaml"), strings.Replace(string(b), "enabled: true}", "enabled: true, retries: 2}", 1))
		}, []string{`projects/ai-software-factory-infra.yaml: project ai-software-factory-infra: objects "flux"`, "processes/spec.yaml: yaml: unmarshal errors:"}},
		"ladder model left out": {func(dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "policy.yaml"))
			write(t, filepath.Join(dir, "policy.yaml"), strings.Replace(string(b), "models: [small, big]", "models: [small]", 1))
		}, []string{`policy.yaml: capability class "coder" does not allow the ladder model "big" (track direct of processes/maintenance.yaml starts it)`}},
		"a looser project file": {func(dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "projects/demo-app.yaml"))
			write(t, filepath.Join(dir, "projects/demo-app.yaml"), strings.Replace(string(b), "max_lease_hours: 2", "max_lease_hours: 48", 1))
		}, []string{"projects/demo-app.yaml: project demo-app: envelope.max_lease_hours 48 is looser than policy.yaml's envelope_default.max_lease_hours 4"}},
		"the old workflow file": {func(dir string) {
			write(t, filepath.Join(dir, "workflow.yaml"), "# yaml-language-server: $schema=schema/workflow.schema.json\nstages: []\n")
			write(t, filepath.Join(dir, "schema/workflow.schema.json"), "{}\n")
		}, []string{`workflow.yaml: unknown file "workflow.yaml": the tree holds policy.yaml, commands.yaml, processes/<name>.yaml, projects/<name>.yaml, templates/<name>/, routines/<name>.md and schema/`,
			"schema/workflow.schema.json is not a schema factoryd writes"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tree(t)
			tc.change(dir)
			var stdout, stderr bytes.Buffer
			if code := run([]string{"config", "check", dir}, &stdout, &stderr); code != 1 {
				t.Fatalf("exit %d, want 1; stderr %s", code, stderr.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
				}
			}
		})
	}
	if code := run([]string{"config", "check", filepath.Join(dir, "absent")}, &stdout, &stderr); code != 1 {
		t.Errorf("absent directory: exit %d, want 1", code)
	}
}
