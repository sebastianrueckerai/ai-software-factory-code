package budget_absent_or_zero

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	profilePath = "internal/prompts/profiles/card-editor.yaml"
	budgetsTest = "TestBudgets"
)

// testRun is one go test run: each test's verdict and what it printed.
type testRun struct {
	verdict map[string]string // each test that ran: pass, fail or skip
	out     map[string]string // what each test printed; "" is the package's own
	all     string            // all the run printed
}

// goTest runs the tests run names in pkg of the tree at dir, as the
// command line does, each file of swapped (a path from the tree's root)
// replaced by its text: a profile replaced there reaches the build
// through go test -overlay, and the tree changes in no place.
func goTest(t *testing.T, dir string, swapped map[string]string, pkg, run string) testRun {
	t.Helper()
	args := []string{"test", "-count=1", "-buildvcs=false", "-json"}
	if len(swapped) > 0 {
		replace := map[string]string{}
		for path, text := range swapped {
			to := filepath.Join(t.TempDir(), filepath.Base(path))
			if err := os.WriteFile(to, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			key := filepath.Join(dir, path)
			replace[key] = to
			// The same file under a path without its links, for a tree
			// the go command reads that way.
			if resolved, err := filepath.EvalSymlinks(key); err == nil {
				replace[resolved] = to
			}
		}
		doc, err := json.Marshal(map[string]any{"Replace": replace})
		if err != nil {
			t.Fatal(err)
		}
		overlay := filepath.Join(t.TempDir(), "overlay.json")
		if err := os.WriteFile(overlay, doc, 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "-overlay="+overlay)
	}
	args = append(args, "-run", run, pkg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PWD="+dir)
	out, err := cmd.CombinedOutput()
	r := testRun{verdict: map[string]string{}, out: map[string]string{}, all: string(out)}
	suffix := "/" + strings.TrimPrefix(pkg, "./")
	for _, line := range strings.Split(r.all, "\n") {
		var ev struct{ Action, Package, Test, Output string }
		if json.Unmarshal([]byte(line), &ev) != nil || !strings.HasSuffix("/"+ev.Package, suffix) {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			if ev.Test != "" {
				r.verdict[ev.Test] = ev.Action
			}
		case "output":
			r.out[ev.Test] += ev.Output
		}
	}
	if ctx.Err() != nil {
		t.Fatalf("go test -run %s in %s did not end in five minutes:\n%s", run, pkg, tail(r.all))
	}
	if len(r.verdict) == 0 {
		t.Fatalf("go test -run %s in %s ran no test (%v):\n%s", run, pkg, err, tail(r.all))
	}
	return r
}

// budgetYaml is the card editor's profile of the tree at root with its
// budget_words line set to value, and dropped for "".
func budgetYaml(t *testing.T, root, value string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, profilePath))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	found := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "budget_words:") {
			found++
			if value == "" {
				continue
			}
			line = "budget_words: " + value
		}
		out = append(out, line)
	}
	if found != 1 {
		t.Fatalf("%s holds %d budget_words lines, want one:\n%s", profilePath, found, b)
	}
	return strings.Join(out, "\n")
}

// tail is the end of what a run printed.
func tail(out string) string {
	if len(out) > 3000 {
		return out[len(out)-3000:]
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "check")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no repository root above %s", dir)
		}
		dir = parent
	}
}

// A card editor profile without budget_words, or with 0, fails
// TestBudgets with a message naming the step: neither panics.
func TestBudgetAbsentOrZero(t *testing.T) {
	root := repoRoot(t)
	for _, tc := range []struct{ name, value, label string }{
		{"budget_words absent", "", "absent"},
		{"budget_words 0", "0", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := goTest(t, root, map[string]string{profilePath: budgetYaml(t, root, tc.value)}, "./internal/console", "^"+budgetsTest)
			if strings.Contains(r.all, "panic:") {
				t.Errorf("go test ./internal/console -run TestBudgets panics with budget_words %s:\n%s", tc.label, tail(r.all))
			}
			for test, verdict := range r.verdict {
				if verdict == "fail" && strings.Contains(r.out[test], "step card-editor") {
					return
				}
			}
			t.Errorf("go test ./internal/console -run TestBudgets with budget_words %s fails in no test naming step card-editor (verdicts %v):\n%s", tc.label, r.verdict, tail(r.all))
		})
	}
}
