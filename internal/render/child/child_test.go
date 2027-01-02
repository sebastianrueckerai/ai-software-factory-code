package child_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/child"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

// Facts starts its own program again, which is this test's.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "objects" {
		limit, err := time.ParseDuration(os.Getenv("OBJECTS_TEST_TIME"))
		if err != nil {
			limit = child.Time
		}
		code := child.Run(os.Args[2:], "", limit, os.Stdin, os.Stdout, os.Stderr)
		if n := runtime.GOMAXPROCS(0); os.Args[2] == "child" && n > 2 {
			fmt.Fprintf(os.Stderr, "the run used %d processors, and its bound of memory is for 2\n", n)
			code = 1
		}
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// objectTree is an infra tree of one ConfigMap with the value data, and of a
// release whose values make Helm warn. Kustomize warns of commonLabels.
func objectTree(t *testing.T, data string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"clusters/sf/kustomization.yaml": "resources: [release.yaml, map.yaml]\ncommonLabels: {a: b}\n",
		"clusters/sf/release.yaml": "apiVersion: source.toolkit.fluxcd.io/v1\nkind: GitRepository\nmetadata: {name: infra, namespace: b}\nspec: {url: https://store.example/sf/infra}\n---\n" +
			"apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata: {name: app, namespace: b}\nspec:\n  chart: {spec: {chart: ./app, sourceRef: {kind: GitRepository, name: infra}}}\n  values: {table: {a: 1}}\n",
		"app/Chart.yaml":         "apiVersion: v2\nname: app\nversion: 1.0.0\n",
		"app/values.yaml":        "table: 1\n",
		"app/templates/app.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\n",
		"clusters/sf/map.yaml":   "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: b}\ndata:\n  k: x\n" + data,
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
	found, err := child.Facts("")(t.Context(), risk, before, objectTree(t, "  new: y\n"))
	want := facts.Fact{Type: facts.ChangesConfig, Object: "b/ConfigMap/a", Field: "data/new", After: "y"}
	if err != nil || len(found) != 1 || found[0] != want {
		t.Fatalf("facts %v, error %v, want %v", found, err, want)
	}
	// 2,000,000 entries, written in parts: Linux counts the memory of this
	// process at the start of a child as the child's
	tooMuch := objectTree(t, "")
	large, err := os.OpenFile(filepath.Join(tooMuch, "clusters/sf/map.yaml"), os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- a file of this test
	if err != nil {
		t.Fatal(err)
	}
	for range 2000 {
		if _, err := large.WriteString(strings.Repeat("  ? [a, b, c, d]\n  : {a: b}\n", 1000)); err != nil {
			t.Fatal(err)
		}
	}
	if err := large.Close(); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ after, want string }{
		"no YAML":         {objectTree(t, "  : [\n"), "clusters/sf does not build"},
		"too much memory": {tooMuch, "reached its bound of 384 MiB of memory"},
	} {
		t.Run(name, func(t *testing.T) {
			found, err := child.Facts("")(t.Context(), risk, before, c.after)
			var refused facts.Refused
			if !errors.As(err, &refused) || !strings.Contains(err.Error(), c.want) || strings.Contains(strings.ToLower(err.Error()), "warning") || found != nil {
				t.Fatalf("facts %v, error %v, want a refusal that says %q", found, err, c.want)
			}
		})
	}
	t.Run("too much memory for the command", func(t *testing.T) {
		rules, err := json.Marshal(risk)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "objects", "facts", before, tooMuch) // #nosec G204 G702 -- this test's own program
		cmd.Stdin = bytes.NewReader(rules)
		says, err := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != 1 || !strings.HasPrefix(string(says), "the build of the objects reached its bound of 384 MiB of memory: ") {
			t.Fatalf("error %v, it says %q, want exit code 1 and the bound", err, says)
		}
	})
	// 768 = 2 x 384: the parent reads the memory every 10 ms, so a child that
	// takes up to 37 GiB a second is ended below twice the bound
	var used syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &used); err != nil {
		t.Fatal(err)
	}
	t.Logf("the largest child took %d MiB", used.Maxrss>>10)
	if used.Maxrss >= 768<<10 {
		t.Errorf("the largest child took %d MiB, want less than 768", used.Maxrss>>10)
	}
}

// A run that gets no end of its own ends at its bound of time, here while it
// waits for its input.
func TestARunOfTheObjectsEndsAtItsBoundOfTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "objects", "facts", t.TempDir(), t.TempDir()) // #nosec G204 G702 -- this test's own program
	cmd.Env = append(os.Environ(), "OBJECTS_TEST_TIME=200ms")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	var says strings.Builder
	cmd.Stderr = &says
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(says.String(), "took longer than 200ms") {
		t.Fatalf("error %v, it says %q, want exit code 1 and the bound", err, says.String())
	}
}
