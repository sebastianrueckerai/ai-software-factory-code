package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

// objectFacts starts its own program again, which is this test's.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "objects" {
		os.Exit(runObjects(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// objectTree is an infra tree of one ConfigMap with the value data.
func objectTree(t *testing.T, data string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"clusters/sf/kustomization.yaml": "resources: [map.yaml]\n",
		"clusters/sf/map.yaml":           "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: b}\ndata:\n  k: x\n" + data,
	} {
		p := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o750), os.WriteFile(p, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The gate's child names the facts, and its end is a refusal for the writer of
// the change, also when it reaches its bound of memory. Neither is ever an
// answer without facts.
func TestTheChildThatBuildsTheObjectsAnswersOrRefuses(t *testing.T) {
	risk := policy.Risk{Classes: []policy.RiskClass{{Name: "cluster", SecondAudit: true}, {Name: "normal"}}, Default: "normal",
		Objects: &policy.RiskObjects{Repository: "sf/infra", Root: "clusters/sf", Store: "store.example"}}
	before := objectTree(t, "")
	found, err := objectFacts(t.Context(), risk, before, objectTree(t, "  new: y\n"))
	want := facts.Fact{Type: facts.ChangesConfig, Object: "b/ConfigMap/a", Field: "data/new", After: "y"}
	if err != nil || len(found) != 1 || found[0] != want {
		t.Fatalf("facts %v, error %v, want %v", found, err, want)
	}
	for name, c := range map[string]struct{ data, want string }{
		"no YAML":         {"  : [\n", "clusters/sf does not build"},
		"too much memory": {strings.Repeat("  ? [a, b, c, d]\n  : {a: b}\n", 2_000_000), "at its bound of 384 MiB of memory (exit status 2"},
	} {
		t.Run(name, func(t *testing.T) {
			found, err := objectFacts(t.Context(), risk, before, objectTree(t, c.data))
			var refused facts.Refused
			if !errors.As(err, &refused) || !strings.Contains(err.Error(), c.want) || found != nil {
				t.Fatalf("facts %v, error %v, want a refusal that says %q", found, err, c.want)
			}
		})
	}
}
