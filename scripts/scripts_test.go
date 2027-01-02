package scripts

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// A module of four packages: b imports a, c imports a only in its tests,
// d stands alone. A package without tests has nothing to run, so b has one.
var module = map[string]string{
	"go.mod":      "module example.com/m\n\ngo 1.22\n",
	"a/a.go":      "package a\n",
	"b/b.go":      "package b\n\nimport _ \"example.com/m/a\"\n",
	"b/b_test.go": "package b\n",
	"c/c.go":      "package c\n",
	"c/c_test.go": "package c\n\nimport _ \"example.com/m/a\"\n",
	"d/d.go":      "package d\n",
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repo is the module committed in a fresh repository, and the main ref at that commit.
func repo(t *testing.T) (dir, base string) {
	t.Helper()
	dir = t.TempDir()
	write(t, dir, module)
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	return dir, "refs/remotes/origin/main"
}

func affected(t *testing.T, dir, base string) string {
	t.Helper()
	script, err := filepath.Abs("affected-packages.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, base)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("affected-packages.sh: %v", err)
	}
	return string(out)
}

// manualReaders commits a test that opens the manual by one path string
// (d), a source that joins it (b), and two that only name it (a, c).
func manualReaders(t *testing.T, dir string) {
	t.Helper()
	// split, so that this file reads as no reader of the manual itself
	write(t, dir, map[string]string{
		"d/d_test.go": "package d\n\nconst page = \"../" + "docs/manual/policy.md\"\n",
		"b/b.go":      "package b\n\nimport (\n\t_ \"example.com/m/a\"\n\t\"path/filepath\"\n)\n\nvar Manual = filepath.Join(\"..\", " + "\"docs\", \"manual\")\n",
		"a/a_test.go": "package a\n\nconst out = \"docs/manual/policy.md\"\n",
		"c/c_test.go": "package c\n\nimport _ \"example.com/m/a\"\n\nconst other = \"../docs/" + "tests/a.md\"\n",
	})
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "readers")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
}

func TestAffectedPackages(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(t *testing.T, dir string)
		want   string
	}{
		"a package, its importer and its test importer": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"a/a.go": "package a\n\nconst X = 1\n"})
		}, "example.com/m/a example.com/m/b example.com/m/c\n"},
		"a committed change": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"d/d.go": "package d\n\nconst X = 1\n"})
			git(t, dir, "commit", "-q", "-am", "d")
		}, "example.com/m/d\n"},
		"an untracked package": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"e/e.go": "package e\n"})
		}, "example.com/m/e\n"},
		"a diff confined to k8s/": {func(t *testing.T, dir string) {
			// split, so that this file reads as no reader of k8s/ itself
			write(t, dir, map[string]string{
				"d/d_test.go": "package d\n\nconst manifest = \"../" + "k8s/probe.yaml\"\n",
				"c/c_test.go": "package c\n\nconst other = \"k8s/probe.yaml\"\n",
				"a/a_test.go": "package a\n\nconst notes = \"../docs/k8s/probe.yaml\"\n",
			})
			git(t, dir, "add", "-A")
			git(t, dir, "commit", "-q", "-m", "readers")
			git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			write(t, dir, map[string]string{"k8s/probe.yaml": "kind: ConfigMap\n"})
		}, "example.com/m/d\n"},
		"a diff confined to k8s/ that no test reads": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"k8s/probe.yaml": "kind: ConfigMap\n"})
		}, ""},
		"a manual page alone": {func(t *testing.T, dir string) {
			manualReaders(t, dir)
			write(t, dir, map[string]string{"docs/manual/policy.md": "new\n"})
		}, "example.com/m/b example.com/m/d\n"},
		"a manual page and a Go file": {func(t *testing.T, dir string) {
			manualReaders(t, dir)
			write(t, dir, map[string]string{"docs/manual/policy.md": "new\n", "a/a.go": "package a\n\nconst X = 1\n"})
		}, "example.com/m/a example.com/m/b example.com/m/c example.com/m/d\n"},
		"a manual page and another non-Go file": {func(t *testing.T, dir string) {
			manualReaders(t, dir)
			write(t, dir, map[string]string{"docs/manual/policy.md": "new\n", "docs/notes.md": "n\n"})
		}, "./...\n"},
		"a manual page that no package reads": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"docs/manual/policy.md": "new\n"})
		}, ""},
		"a Go file and a manual page that no package reads": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"docs/manual/policy.md": "new\n", "d/d.go": "package d\n\nconst X = 1\n"})
		}, "example.com/m/d\n"},
		"an embedded manual page and its importers": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{
				"docs/docs.go":          "package docs\n\nimport _ \"embed\"\n\n//go:embed manual/policy.md\nvar Policy string\n",
				"docs/manual/policy.md": "old\n",
				"e/e.go":                "package e\n\nimport _ \"example.com/m/docs\"\n",
				"e/e_test.go":           "package e\n",
			})
			git(t, dir, "add", "-A")
			git(t, dir, "commit", "-q", "-m", "embed")
			git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			write(t, dir, map[string]string{"docs/manual/policy.md": "new\n"})
		}, "example.com/m/docs example.com/m/e\n"},
		"a Go change before more k8s/ paths than a pipe holds": {func(t *testing.T, dir string) {
			files := map[string]string{"a/a.go": "package a\n\nconst X = 1\n"}
			for i := range 16000 {
				files[fmt.Sprintf("k8s/a-manifest-whose-path-is-long-enough-to-fill-a-pipe-%05d.yaml", i)] = "k: v\n"
			}
			write(t, dir, files)
		}, "./...\n"},
		"a non-Go file outside k8s/": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"docs/notes.md": "n\n"})
		}, "./...\n"},
		"a Markdown file beside Go files, which a test may read by its path": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"a/AGENTS.md": "notes\n"})
		}, "./...\n"},
		"an embedded file with a space in its name": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{
				"a/a.go":             "package a\n\nimport _ \"embed\"\n\n//go:embed \"release notes.md\"\n\nvar notes string\n",
				"a/release notes.md": "notes\n",
			})
		}, "./...\n"},
		"a directory left without Go files": {func(t *testing.T, dir string) {
			git(t, dir, "rm", "-q", "d/d.go")
		}, "./...\n"},
		"main moved after the branch point": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"k8s/probe.yaml": "kind: ConfigMap\n"})
			git(t, dir, "add", "-A")
			git(t, dir, "commit", "-q", "-m", "roll")
			git(t, dir, "checkout", "-q", "HEAD~1")
			write(t, dir, map[string]string{"d/d.go": "package d\n\nconst X = 1\n"})
			git(t, dir, "commit", "-q", "-am", "d")
			git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			git(t, dir, "checkout", "-q", "-")
		}, ""},
		"no change": {func(t *testing.T, dir string) {}, "./...\n"},
		"a subdirectory": {func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"b/b.go": "package b\n\nimport _ \"example.com/m/a\"\n\nconst X = 1\n"})
		}, "example.com/m/b\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, base := repo(t)
			tt.change(t, dir)
			run := dir
			if name == "a subdirectory" {
				run = filepath.Join(dir, "a")
			}
			if got := affected(t, run, base); got != tt.want {
				t.Errorf("selection = %q, want %q", got, tt.want)
			}
		})
	}
}

// pr.yml selects by the base's copy of the script, so a pull request's
// edit of the rule does not pick its own tests.
func TestPullRequestJobSelectsByTheBasesScript(t *testing.T) {
	raw, err := os.ReadFile("../.forgejo/workflows/pr.yml")
	if err != nil {
		t.Fatal(err)
	}
	pr := string(raw)
	if !strings.Contains(pr, `git show "$base:scripts/affected-packages.sh"`) {
		t.Error("pr.yml does not run the base's scripts/affected-packages.sh")
	}
	if strings.Contains(pr, "go list") {
		t.Error("pr.yml walks the packages itself")
	}
}

// One pod checks a pull request, and one checks main. The job check runs its steps in order and each
// runs when an earlier one failed, so one run names every fault; main's two packs alone wait for a green
// check. No job or step carries continue-on-error. Main's red check is found by the job's name.
func TestOnePodRunsEachCheck(t *testing.T) {
	type job struct {
		RunsOn          string `yaml:"runs-on"`
		ContinueOnError any    `yaml:"continue-on-error"`
		Steps           []struct {
			Name            string `yaml:"name"`
			Uses            string `yaml:"uses"`
			If              string `yaml:"if"`
			ContinueOnError any    `yaml:"continue-on-error"`
		} `yaml:"steps"`
	}
	read := func(f string) map[string]job {
		raw, err := os.ReadFile("../.forgejo/workflows/" + f)
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			Jobs map[string]job `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &wf); err != nil {
			t.Fatal(err)
		}
		for name, j := range wf.Jobs {
			if j.ContinueOnError != nil {
				t.Errorf("%s: job %s carries continue-on-error", f, name)
			}
			for i, st := range j.Steps {
				if st.ContinueOnError != nil {
					t.Errorf("%s: step %d (%q) of job %s carries continue-on-error", f, i, st.Name, name)
				}
			}
		}
		return wf.Jobs
	}
	for f, want := range map[string]struct {
		runsOn string
		packs  int
	}{"pr.yml": {"pr-untrusted", 0}, "ci.yml": {"main-check", 2}} {
		check := read(f)["check"]
		if check.RunsOn != want.runsOn {
			t.Errorf("%s: check runs on %q, want %s", f, check.RunsOn, want.runsOn)
		}
		if len(check.Steps) < 20 {
			t.Fatalf("%s: check has %d steps", f, len(check.Steps))
		}
		checks := len(check.Steps) - want.packs
		for i, st := range check.Steps[2:] {
			always := "always()"
			if i+2 >= checks {
				always = ""
			}
			if st.If != always {
				t.Errorf("%s: step %d (%q) runs if %q, want %q", f, i+2, st.Name, st.If, always)
			}
		}
	}
}

// step is the script of the one step of the workflow's job check whose
// name holds name.
func step(t *testing.T, workflow, name string) string {
	t.Helper()
	return jobStep(t, workflow, "check", name)
}

// jobStep is step for any job.
func jobStep(t *testing.T, workflow, job, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../.forgejo/workflows/" + workflow)
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct{ Name, Run string } `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	for _, st := range wf.Jobs[job].Steps {
		if strings.Contains(st.Name, name) {
			return st.Run
		}
	}
	t.Fatalf("%s: job %s has no step %q", workflow, job, name)
	return ""
}

// Go takes an entry of main's pack only at the same hash, which holds the compiler's flags, the race
// detector, the module cache's folder and the checkout's path. The two checks run on one image, so main
// packs under the pull request's flags and path, and each check compiles at the path of its pack.
func TestMainPacksWhatTheChecksCompile(t *testing.T) {
	pack := step(t, "ci.yml", "for the checks of pull requests")
	for _, want := range []string{".forgejo/go-cache.sh get main\n", "cd /tmp/src\n", "go vet ./...; ", `go test -count=1 -run "^$" ./... `, ".forgejo/go-cache.sh put main\n"} {
		if !strings.Contains(pack, want) {
			t.Errorf("the pack step lacks %q", want)
		}
	}
	if strings.Contains(pack, "-race") {
		t.Error("the pack step compiles with the race detector")
	}
	for f, steps := range map[string][]string{"pr.yml": {"test the affected packages"}, "ci.yml": {"race detector"}} {
		raw, err := os.ReadFile("../.forgejo/workflows/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`\n +GOFLAGS: -gcflags=all=-dwarf=false\n`).Match(raw) {
			t.Errorf("%s compiles under other GOFLAGS than the packs", f)
		}
		for _, name := range append(steps, "go vet", "gosec", "staticcheck", "deadcode") {
			if run := step(t, f, name); !strings.Contains(run, "cd /tmp/src") {
				t.Errorf("%s: the step %q does not run at the packs' path: %s", f, name, run)
			}
		}
	}
	if run := step(t, "ci.yml", "race detector"); !strings.Contains(run, "scripts/pg-test.sh go test -race -timeout 45m ./...") {
		t.Errorf("main does not test every package with the race detector: %s", run)
	}
	if run := step(t, "ci.yml", "the infra repository's files"); !strings.Contains(run, "tar -xzm -C /tmp/src/.infra") {
		t.Errorf("the infra repository's files are not in the module and dated now, so a cached result of a test that reads them would stand: %s", run)
	}
	if run := step(t, "ci.yml", "pack the race build cache"); run != ".forgejo/go-cache.sh put race" {
		t.Errorf("main packs its race cache with %q", run)
	}
}

// goCache runs script in a clone of the module that holds go-cache.sh, with crane replaced by a stub that
// logs its calls, serves the pack in entry/ and keeps the file it appends as sent.tgz. It answers dir,
// whose cache/ is GOCACHE, and the output.
func goCache(t *testing.T, script string, manifestExit, blobExit, appendExit int, files map[string]string) (dir, out string) {
	t.Helper()
	dir = t.TempDir()
	layer := "sha256:" + strings.Repeat("b", 64)
	manifest := `{"config":{"digest":"sha256:` + strings.Repeat("a", 64) + `"},"layers":[{"digest":"` + layer + `"}]}`
	write(t, dir, files)
	write(t, dir, map[string]string{"tmp/f": "", "bin/crane": fmt.Sprintf(`#!/bin/sh
echo "$*" >>%[1]s/calls
case $1 in
  manifest) echo '%[2]s'; exit %[3]d ;;
  blob) tar -cz -C %[1]s/entry .; exit %[4]d ;;
  append) cp "$4" %[1]s/sent.tgz; exit %[5]d ;;
esac
`, dir, manifest, manifestExit, blobExit, appendExit)})
	if err := os.Chmod(filepath.Join(dir, "bin/crane"), 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("../.forgejo/go-cache.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-e", "-c", strings.ReplaceAll(script, "/tmp/", dir+"/tmp/"))
	cmd.Dir, _ = repo(t)
	write(t, cmd.Dir, map[string]string{".forgejo/go-cache.sh": string(body)})
	if err := os.Chmod(filepath.Join(cmd.Dir, ".forgejo/go-cache.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "GOCACHE="+dir+"/cache")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the step failed: %v\n%s", err, b)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache.tgz")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the pack's file stays: %v", err)
	}
	return dir, string(b)
}

const goPacks = "build-cache.forgejo.svc.cluster.local:5000/cache/go-build"

// Each check unpacks its pack into its build cache. When the store does not answer, or the bytes
// are not the ones the manifest names, the step passes with one warning and unpacks nothing.
func TestTheChecksUnpackMainsPackOrGoOnCold(t *testing.T) {
	layer := "sha256:" + strings.Repeat("b", 64)
	for f, pack := range map[string]string{"pr.yml": "main", "ci.yml": "race"} {
		for name, tc := range map[string]struct {
			manifestExit, blobExit int
			cache, out             string
		}{
			"the store answers":          {0, 0, "compiled", "Go build cache " + pack + ": " + layer + ", unpacked after "},
			"no store":                   {1, 0, "", "::warning::no Go build cache " + pack + " from main"},
			"a blob of another checksum": {0, 1, "", "::warning::no Go build cache " + pack + " from main"},
		} {
			t.Run(f+", "+name, func(t *testing.T) {
				dir, out := goCache(t, step(t, f, "the Go build cache that main packed"), tc.manifestExit, tc.blobExit, 0, map[string]string{"entry/a": "compiled"})
				if !strings.HasPrefix(out, tc.out) || strings.Count(out, "\n") != 1 {
					t.Errorf("the step says %q, want one line that begins %q", out, tc.out)
				}
				if got, _ := os.ReadFile(filepath.Join(dir, "cache/a")); string(got) != tc.cache {
					t.Errorf("the cache holds %q, want %q", got, tc.cache)
				}
				if got, _ := os.ReadFile(filepath.Join(dir, "tmp/src/go.mod")); string(got) != module["go.mod"] {
					t.Errorf("/tmp/src/go.mod holds %q, want the checkout's %q", got, module["go.mod"])
				}
				calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
				want := "manifest --insecure " + goPacks + ":" + pack + "\n"
				if tc.manifestExit == 0 {
					want += "blob --insecure " + goPacks + "@" + layer + "\n"
				}
				if string(calls) != want {
					t.Errorf("crane ran\n%swant\n%s", calls, want)
				}
			})
		}
	}
}

// A pack holds what the run used and wrote: Go dates an entry that it uses anew, and one that it left
// alone keeps the date of the unpacking, two hours back. A store that refuses the pack fails nothing.
func TestAPackHoldsWhatTheRunUsed(t *testing.T) {
	script := ".forgejo/go-cache.sh get race; touch \"$GOCACHE/00/used\"; echo x >\"$GOCACHE/00/new\"; .forgejo/go-cache.sh put race"
	dir, out := goCache(t, script, 0, 0, 0, map[string]string{"entry/00/used": "u", "entry/00/unused": "n"})
	list, err := exec.Command("tar", "-tzf", filepath.Join(dir, "sent.tgz")).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(list))
	slices.Sort(got)
	if want := []string{"./", "./00/", "./00/new", "./00/used"}; !slices.Equal(got, want) {
		t.Errorf("the pack holds %v, want %v", got, want)
	}
	if calls, _ := os.ReadFile(filepath.Join(dir, "calls")); !strings.HasSuffix(string(calls), "\nappend --insecure -f "+dir+"/cache.tgz -t "+goPacks+":race\n") {
		t.Errorf("crane ran\n%s", calls)
	}
	if !strings.Contains(out, "\nGo build cache race: ") {
		t.Errorf("the step says %q", out)
	}
	if _, out := goCache(t, script, 0, 0, 1, map[string]string{"entry/00/used": "u"}); !strings.HasSuffix(out, "\n::warning::no new Go build cache race\n") {
		t.Errorf("with a refusing store the step says %q", out)
	}
}

// check runs in a clone of the module with go, make and pg-test.sh
// replaced by stubs that write what they were asked to run.
func checkRun(t *testing.T, args ...string) (log, out string, err error) {
	t.Helper()
	realGo, lerr := exec.LookPath("go")
	if lerr != nil {
		t.Fatal(lerr)
	}
	check, rerr := os.ReadFile("../check")
	if rerr != nil {
		t.Fatal(rerr)
	}
	script, rerr := os.ReadFile("touched-packages.sh")
	if rerr != nil {
		t.Fatal(rerr)
	}
	gosec, rerr := os.ReadFile("../.forgejo/gosec.sh")
	if rerr != nil {
		t.Fatal(rerr)
	}
	staticcheck, rerr := os.ReadFile("../.forgejo/staticcheck.sh")
	if rerr != nil {
		t.Fatal(rerr)
	}
	lint, rerr := os.ReadFile("../.forgejo/lint.sh")
	if rerr != nil {
		t.Fatal(rerr)
	}
	dir, bin, logFile := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "log")
	write(t, dir, module)
	write(t, dir, map[string]string{
		"check":                        string(check),
		"scripts/touched-packages.sh":  string(script),
		".forgejo/gosec.sh":            string(gosec),
		".forgejo/staticcheck.sh":      string(staticcheck),
		".forgejo/layers/go.mod":       "module layers\n\ngo 1.22\n",
		".forgejo/lint.sh":             string(lint),
		"scripts/pg-test.sh":           "echo \"pg-test.sh $*\" >>\"$LOG\"\n[ -z \"$PG_TEST_FAILS\" ]\n",
		"Dockerfile.runner":            "ARG GOSEC_VERSION=0\nARG BIOME_VERSION=9.9.8\n",
		"opencode-plugin/package.json": "{\n  \"devDependencies\": {\n    \"typescript\": \"9.9.7\"\n  }\n}\n",
		"tool-versions":                "STATICCHECK=v9.9.9\nSHFMT=v9.9.8\nGITLEAKS=v9.9.7\n",
		"go.mod":                       "module example.com/m\n\ngo 1.22\n\nrequire golang.org/x/tools v0.88.8 // indirect\n",
		"Dockerfile.sandbox":           "ARG GOTESTSUM_VERSION=1.13.0\n",
		"internal/schema/migrations/factoryd/20200101000000_old.sql": "SELECT 1;\n",
	})
	write(t, bin, map[string]string{
		"go": "[ \"$1\" = list ] && exec " + realGo + " \"$@\"\n" +
			"case \"$*\" in\n" +
			"*securego/gosec*) echo \"gosec ${*:3}\" | sed 's|/tmp/gosec\\.[A-Za-z0-9]*/s/||g' >>\"$LOG\";;\n" +
			"*deadcode*) echo \"deadcode $*\" >>\"$LOG\"; echo \"$DEADCODE_OUT\";;\n" +
			"*shfmt*) echo \"shfmt ${*:3}\" >>\"$LOG\";;\n" +
			"*gitleaks*) echo \"gitleaks ${*:3}\" >>\"$LOG\";;\n" +
			"*staticcheck*) echo \"staticcheck in ${PWD#\"$TREE\"}/: $*\" >>\"$LOG\"; [ -z \"$STATICCHECK_FAILS\" ] || { echo finding; exit 1; };;\n" +
			"*) echo \"go $1\" >>\"$LOG\";;\n" +
			"esac\n",
		"make":       "echo \"make $*\" >>\"$LOG\"\n",
		"shellcheck": "echo \"shellcheck $*\" >>\"$LOG\"\n",
		"hadolint":   "echo \"hadolint $*\" >>\"$LOG\"\n",
		"squawk":     "echo \"squawk $*\" >>\"$LOG\"\n",
		"kubectl":    "echo \"kubectl $*\" >>\"$LOG\"\n",
		"biome":      "[ \"$1\" = --version ] && { echo \"Version: ${BIOME_VERSION:-9.9.8}\"; exit 0; }\necho \"biome $*\" >>\"$LOG\"\n",
		"tsc":        "[ \"$1\" = --version ] && { echo \"Version 9.9.7\"; exit 0; }\necho \"tsc $1 $2 $3\" >>\"$LOG\"\n",
	})
	for _, f := range []string{"scripts/touched-packages.sh", ".forgejo/gosec.sh", ".forgejo/staticcheck.sh", ".forgejo/lint.sh", "scripts/pg-test.sh"} {
		os.Chmod(filepath.Join(dir, f), 0o755)
	}
	os.Chmod(filepath.Join(bin, "go"), 0o755)
	for _, f := range []string{"make", "shellcheck", "hadolint", "squawk", "biome", "tsc", "kubectl"} {
		os.Chmod(filepath.Join(bin, f), 0o755)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	if len(args) == 0 || args[0] != "no-origin" {
		git(t, dir, "update-ref", "refs/remotes/origin/HEAD", "HEAD")
	} else {
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "with-gotestsum" {
		write(t, bin, map[string]string{"gotestsum": "echo \"gotestsum $*\" >>\"$LOG\"\n"})
		if err := os.Chmod(filepath.Join(bin, "gotestsum"), 0o755); err != nil {
			t.Fatal(err)
		}
		args = args[1:]
	}
	var extraEnv []string
	for len(args) > 0 && strings.Contains(args[0], "=") {
		extraEnv, args = append(extraEnv, args[0]), args[1:]
	}
	changed := map[string]string{"a/a.go": "package a\n\nconst X = 1\n"}
	if len(args) > 0 && args[0] == "documentation" {
		args, changed = args[1:], map[string]string{"internal/console/AGENTS.md": "notes\n"}
	}
	if len(args) > 0 && args[0] == "migration" {
		args, changed = args[1:], map[string]string{"internal/schema/migrations/factoryd/20260101000000_new.sql": "SELECT 2;\n"}
	}
	if len(args) > 0 && args[0] == "tests-only" {
		args, changed = args[1:], map[string]string{"t/t_test.go": "package t\n"}
	}
	write(t, dir, changed)
	cmd := exec.Command("bash", append([]string{"check"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LOG="+logFile, "TREE="+dir, "TMPDIR="+t.TempDir(), "CHECK_REPORT=r.xml"), extraEnv...)
	raw, err := cmd.CombinedOutput()
	logged, _ := os.ReadFile(logFile)
	if err != nil {
		t.Logf("bash check %v: %v\n%s", args, err, raw)
	}
	return string(logged), string(raw), err
}

func TestCheckModes(t *testing.T) {
	const (
		vet   = "go vet\n"
		sc    = "staticcheck in /: run honnef.co/go/tools/cmd/staticcheck@v9.9.9 -checks SA*,U1000 ./...\n"
		scLay = "staticcheck in /.forgejo/layers/: run honnef.co/go/tools/cmd/staticcheck@v9.9.9 -checks SA*,U1000 ./...\n"
		dead  = "deadcode run golang.org/x/tools/cmd/deadcode@v0.88.8 -test ./...\n"
		layer = "go -C\n" +
			"shellcheck -x .forgejo/gosec.sh .forgejo/lint.sh .forgejo/staticcheck.sh check scripts/touched-packages.sh\n" +
			"shfmt -d -i 2 -ci .forgejo/gosec.sh .forgejo/lint.sh .forgejo/staticcheck.sh check scripts/touched-packages.sh\n" +
			"hadolint --no-color Dockerfile.runner Dockerfile.sandbox\n" +
			"gitleaks git --no-banner --no-color --redact --verbose --log-opts=refs/remotes/origin/HEAD..HEAD .\n"
		web  = "biome ci --colors=off .\ntsc -p internal/console \ntsc -p . --typeRoots\nkubectl kustomize k8s\n"
		head = vet + sc + scLay + dead
	)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, head + "gosec a b c d\n" + layer + web + "make test\n"},
		{[]string{"static"}, head + "gosec a b c d\n" + layer + web},
		{[]string{"changed"}, head + "gosec a\n" + layer + web + "pg-test.sh go test -p 2 -timeout 30m example.com/m/a\n"},
		{[]string{"tests-only", "changed"}, head + layer + web + "pg-test.sh go test -p 2 -timeout 30m example.com/m/t\n"},
		{[]string{"documentation", "changed"}, head + layer + web},
	} {
		log, _, err := checkRun(t, tt.args...)
		if err != nil {
			t.Fatalf("bash check %v: %v", tt.args, err)
		}
		if log != tt.want {
			t.Errorf("bash check %v ran %q, want %q", tt.args, log, tt.want)
		}
	}
	if log, _, err := checkRun(t, "no-origin", "changed"); err == nil || strings.Contains(log, "pg-test.sh") {
		t.Errorf("bash check changed without origin/HEAD: %v, ran %q, want a refusal before any test", err, log)
	}
}

// Each step ends with its seconds. A pass of changed ends with the line that
// names what it tested, and a failed test ends the output with its name.
func TestCheckChangedSaysWhatRan(t *testing.T) {
	const gate = "The pull request's checks run every test this change reaches.\n"
	for scope, args := range map[string][]string{
		"example.com/m/a": {"changed"},
		"no package":      {"documentation", "changed"},
	} {
		_, out, err := checkRun(t, args...)
		if err != nil {
			t.Fatalf("bash check %v: %v", args, err)
		}
		if want := "passed: static programs, build, tests of " + scope + ". " + gate; !strings.HasSuffix(out, want) {
			t.Errorf("output %q does not end with %q", out, want)
		}
		for _, step := range []string{"go vet", "gofmt", "layers", "tsc"} {
			if !regexp.MustCompile(`(?m)^` + step + `: [0-9]+s$`).MatchString(out) {
				t.Errorf("output %q has no seconds for %s", out, step)
			}
		}
	}
	_, out, err := checkRun(t, "PG_TEST_FAILS=1", "changed")
	if err == nil || !regexp.MustCompile(`\ntests: [0-9]+s\nfailed: tests\n$`).MatchString(out) {
		t.Errorf("bash check changed with a failing test: %v, output %q; want the seconds of tests, then failed: tests", err, out)
	}
}

func touched(t *testing.T, dir, base string) string {
	t.Helper()
	script, err := filepath.Abs("touched-packages.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, base)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("touched-packages.sh: %v", err)
	}
	return string(out)
}

func TestTouchedPackages(t *testing.T) {
	edit := func(files ...string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			for _, f := range files {
				write(t, dir, map[string]string{f: "package " + filepath.Base(filepath.Dir(f)) + "\n\nconst X = 1\n"})
			}
		}
	}
	data := func(name string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { write(t, dir, map[string]string{name: "n\n"}) }
	}
	for name, tt := range map[string]struct {
		rootGo bool
		change func(t *testing.T, dir string)
		want   string
	}{
		"a Go file, without its importers": {false, edit("a/a.go"), "example.com/m/a\n"},
		"a test file":                      {false, edit("b/b_test.go"), "example.com/m/b\n"},
		"a testdata file two folders deep": {false, data("a/testdata/x/y.txt"), "example.com/m/a\n"},
		"a Go file under testdata":         {false, data("a/testdata/x/y.go"), "example.com/m/a\n"},
		"two files of two packages":        {false, edit("d/d.go", "a/a.go"), "example.com/m/a example.com/m/d\n"},
		"go.sum above a root without Go":   {false, data("go.sum"), ""},
		"go.mod lands on the root package": {true, func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"go.mod": "module example.com/m\n\ngo 1.23\n"})
		}, "example.com/m\n"},
		"a folder with no Go code above it": {true, data(".forgejo/workflows/pr.yml"), "example.com/m\n"},
		"a k8s/ file":                       {false, data("k8s/probe.yaml"), ""},
		"a deleted file": {false, func(t *testing.T, dir string) {
			git(t, dir, "rm", "-q", "b/b.go")
		}, "example.com/m/b\n"},
		"a file moved to another package": {false, func(t *testing.T, dir string) {
			git(t, dir, "mv", "b/b_test.go", "d/b_test.go")
			write(t, dir, map[string]string{"d/b_test.go": "package d\n"})
		}, "example.com/m/b example.com/m/d\n"},
		"an untracked new package": {false, edit("e/e.go"), "example.com/m/e\n"},
		"a committed change": {false, func(t *testing.T, dir string) {
			edit("d/d.go")(t, dir)
			git(t, dir, "commit", "-q", "-am", "d")
		}, "example.com/m/d\n"},
		"a folder go list names no package for": {false, func(t *testing.T, dir string) {
			write(t, dir, map[string]string{"e/e.go": "//go:build never\n\npackage e\n"})
			edit("d/d.go")(t, dir)
		}, "example.com/m/d\n"},
		"no change": {false, func(t *testing.T, dir string) {}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir, base := repo(t)
			if tt.rootGo {
				write(t, dir, map[string]string{"m.go": "package m\n"})
				git(t, dir, "add", "-A")
				git(t, dir, "commit", "-q", "-m", "root")
				git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			}
			tt.change(t, dir)
			if got := touched(t, dir, base); got != tt.want {
				t.Errorf("touched = %q, want %q", got, tt.want)
			}
		})
	}
}

// The static part runs every program before it fails, keeps each program's
// output and ends with one line naming the programs that failed. deadcode
// exits 0 with its findings: any output is a failure.
func TestCheckStaticRunsEveryProgramAndNamesTheFailures(t *testing.T) {
	log, out, err := checkRun(t, "STATICCHECK_FAILS=1", "DEADCODE_OUT=unreachable func: F", "static")
	if err == nil {
		t.Fatal("bash check static passed with findings")
	}
	if want := "go vet\n"; !strings.HasPrefix(log, want) || !strings.Contains(log, "gosec a b c d\n") || !strings.Contains(log, "go -C\nshellcheck -x ") || !strings.HasSuffix(log, "kubectl kustomize k8s\n") {
		t.Errorf("bash check static ran %q, want every program to run", log)
	}
	if want := `finding\nstaticcheck: [0-9]+s\nfinding\nstaticcheck \(\.forgejo/layers\): [0-9]+s\nunreachable func: F\ndeadcode: [0-9]+s\n`; !regexp.MustCompile(want).MatchString(out) {
		t.Errorf("output %q lacks each program's own output %q", out, want)
	}
	if want := "failed: staticcheck, staticcheck (.forgejo/layers), deadcode\n"; !strings.HasSuffix(out, want) {
		t.Errorf("output %q does not end with %q", out, want)
	}
}

// A mode that the script does not have is refused with a usage line and exit 2 before any program runs.
func TestCheckRefusesAnUnknownMode(t *testing.T) {
	log, out, err := checkRun(t, "statik")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || log != "" {
		t.Errorf("bash check statik = exit %v, ran %q; want exit 2 and no program", err, log)
	}
	if want := "usage: bash check [static|changed|test|fix|measure|deep]\n"; !strings.HasSuffix(out, want) {
		t.Errorf("output %q does not end with %q", out, want)
	}
}

// squawk reads the migrations the change adds and none that ran.
func TestCheckStaticHandsSquawkTheAddedMigrations(t *testing.T) {
	log, _, err := checkRun(t, "migration", "static")
	if err != nil || !strings.Contains(log, "squawk internal/schema/migrations/factoryd/20260101000000_new.sql\n") || strings.Contains(log, "old.sql") {
		t.Errorf("bash check static ran %q, %v; want squawk over the added migration alone", log, err)
	}
}

// A biome of another version than Dockerfile.runner names fails by name, and
// its findings are not read.
func TestCheckStaticFailsABinaryOfAnotherVersion(t *testing.T) {
	log, out, err := checkRun(t, "BIOME_VERSION=1.0.0", "static")
	if err == nil {
		t.Fatal("bash check static passed with a biome of another version")
	}
	if want := "biome is version 1.0.0 here, Dockerfile.runner holds 9.9.8\n"; !strings.Contains(out, want) {
		t.Errorf("output %q lacks %q", out, want)
	}
	if strings.Contains(log, "biome ci") || !strings.HasSuffix(out, "failed: biome\n") {
		t.Errorf("biome ran its check or the failure line is not last: log %q, output %q", log, out)
	}
}

// The infra repository alone may change the namespaces it guards: the check
// passes the repository's own k8s/ and refuses an object that belongs to one of
// them, that gives their accounts a right, or that has Flux apply another path.
func TestLintRefusesAnObjectInAGuardedNamespace(t *testing.T) {
	if _, err := exec.LookPath("kubectl"); err != nil {
		t.Skip("no kubectl on PATH")
	}
	run := func(dir string) (string, error) {
		cmd := exec.Command("bash", ".forgejo/lint.sh", "guarded")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(".."); err != nil || out != "" {
		t.Fatalf("this repository's k8s/: %q, %v; want it to pass", out, err)
	}
	lint, err := os.ReadFile("../.forgejo/lint.sh")
	if err != nil {
		t.Fatal(err)
	}
	const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: state, namespace: %s}\n"
	for name, tc := range map[string]struct{ object, line string }{
		"another namespace":        {fmt.Sprintf(configMap, "factory"), ""},
		"the nodes' job":           {fmt.Sprintf(configMap, `"node-update"`), "  namespace: node-update"},
		"the guard of the parts":   {fmt.Sprintf(configMap, `"part-\u0067uard"`), "  namespace: part-guard"},
		"the unseal key":           {fmt.Sprintf(configMap, "openbao-unseal"), "  namespace: openbao-unseal"},
		"a right for all accounts": {"apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata: {name: x}\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: view}\nsubjects: [{apiGroup: rbac.authorization.k8s.io, kind: Group, name: \"system:serviceaccounts\"}]\n", "  name: system:serviceaccounts"},
		"a Flux part":              {"apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata: {name: x, namespace: flux-system}\n", "apiVersion: kustomize.toolkit.fluxcd.io/v1"},
	} {
		dir := t.TempDir()
		write(t, dir, map[string]string{".forgejo/lint.sh": string(lint), "tool-versions": "SHFMT=v9.9.8\n", "k8s/kustomization.yaml": "resources: [o.yaml]\n", "k8s/o.yaml": tc.object})
		out, err := run(dir)
		if tc.line == "" {
			if err != nil || out != "" {
				t.Errorf("%s: %q, %v; want it to pass", name, out, err)
			}
			continue
		}
		if want := "k8s/ names what only the infra repository may change:\n" + tc.line + "\nMove this object to the infra repository, where a human approves it.\n"; err == nil || out != want {
			t.Errorf("%s: %q, %v; want the refusal %q", name, out, err, want)
		}
	}
}

// squawk reads the migrations added since the branch point: a clone with no
// branch point fails by name and does not pass with nothing read.
func TestLintSquawkFailsWithoutABranchPoint(t *testing.T) {
	lint, err := os.ReadFile("../.forgejo/lint.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{".forgejo/lint.sh": string(lint), "tool-versions": "SHFMT=v9.9.8\n"})
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	cmd := exec.Command("bash", ".forgejo/lint.sh", "squawk", "refs/remotes/origin/HEAD")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "squawk: this clone holds no branch point with refs/remotes/origin/HEAD\n") {
		t.Errorf("lint.sh squawk without a branch point = %q, %v; want a failure that names the missing branch point", out, err)
	}
}

// A program that is absent fails by name, not as a version that differs.
func TestLintNamesAnAbsentProgram(t *testing.T) {
	lint, err := os.ReadFile("../.forgejo/lint.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{".forgejo/lint.sh": string(lint), "tool-versions": "SHFMT=v9.9.8\n", "Dockerfile.runner": "ARG BIOME_VERSION=9.9.8\n"})
	cmd := exec.Command("/bin/bash", ".forgejo/lint.sh", "biome", "refs/remotes/origin/HEAD")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err == nil || string(out) != "biome is not installed\n" {
		t.Errorf("lint.sh biome without biome = %q, %v; want the one line that names it", out, err)
	}
}

// bash check measure runs the measuring program and nothing else, without
// origin/HEAD.
func TestCheckMeasureRunsTheProgramOnly(t *testing.T) {
	log, _, err := checkRun(t, "no-origin", "measure")
	if err != nil || log != "go run\n" {
		t.Errorf("bash check measure ran %q, %v; want go run alone", log, err)
	}
}

// bash check deep runs the fuzzing program and nothing else, without
// origin/HEAD, and the findings pod's test for the mode finds it in the
// script's first lines.
func TestCheckDeepRunsTheProgramOnly(t *testing.T) {
	log, _, err := checkRun(t, "no-origin", "deep")
	if err != nil || log != "go run\n" {
		t.Errorf("bash check deep ran %q, %v; want go run alone", log, err)
	}
	if out, err := exec.Command("bash", "-c", `head -n 5 ../check | grep -E '^# modes:.*[[:space:]]deep([[:space:]]|$)'`).Output(); err != nil || len(out) == 0 {
		t.Errorf("the pod's grep finds no mode deep in check's first lines: %q, %v", out, err)
	}
}

// bash check fix formats the Go files, tracked or not, lists those it changed and
// runs no analysis and no test. A finding that Biome cannot correct does not
// fail it: the stub's biome exits 1. Its modes line names the modes the script has.
func TestCheckFixFormatsTheGoFiles(t *testing.T) {
	check, err := os.ReadFile("../check")
	if err != nil {
		t.Fatal(err)
	}
	lint, err := os.ReadFile("../.forgejo/lint.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin, logFile := t.TempDir(), filepath.Join(t.TempDir(), "log")
	write(t, bin, map[string]string{"go": "echo \"go $*\" >>\"$LOG\"\n",
		"biome": "[ \"$1\" = --version ] && { echo \"Version: 9.9.8\"; exit 0; }\necho \"biome $*\" >biome.log\nexit 1\n"})
	os.Chmod(filepath.Join(bin, "go"), 0o755)
	os.Chmod(filepath.Join(bin, "biome"), 0o755)
	write(t, dir, map[string]string{"check": string(check), ".forgejo/lint.sh": string(lint), "tool-versions": "SHFMT=v9.9.8\n",
		"Dockerfile.runner": "ARG BIOME_VERSION=9.9.8\n", "a/a.go": "package a\n\nconst   X = 1\n", "b/b.go": "package b\n"})
	os.Chmod(filepath.Join(dir, ".forgejo/lint.sh"), 0o755)
	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	write(t, dir, map[string]string{"c/c.go": "package c\n\nconst   Y = 1\n"})
	cmd := exec.Command("bash", "check", "fix")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "LOG="+logFile, "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if raw, _ := os.ReadFile(filepath.Join(dir, "biome.log")); string(raw) != "biome check --write --colors=off .\n" {
		t.Errorf("bash check fix ran biome as %q, want biome check --write", raw)
	}
	if err != nil || string(out) != "a/a.go\nc/c.go\n" {
		t.Errorf("bash check fix = %q, %v; want the two files it changed", out, err)
	}
	if logged, _ := os.ReadFile(logFile); string(logged) != "go run mvdan.cc/sh/v3/cmd/shfmt@v9.9.8 -w -i 2 -ci .forgejo/lint.sh check\n" {
		t.Errorf("bash check fix ran %q, want shfmt -w over the tracked shell scripts", logged)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "a/a.go")); string(raw) != "package a\n\nconst X = 1\n" {
		t.Errorf("a/a.go = %q, want it formatted", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "c/c.go")); string(raw) != "package c\n\nconst Y = 1\n" {
		t.Errorf("c/c.go = %q, want the untracked file formatted too", raw)
	}
	if !strings.Contains(string(check), "\n# modes: static changed test fix measure deep\n") {
		t.Error("check's modes line does not name its modes")
	}
}

// checkRun logs pg-test.sh gotestsum with the image's gotestsum and the junit file. With no gotestsum
// on PATH it logs pg-test.sh go run gotest.tools/gotestsum instead.
func TestCheckTestRunsTheImagesGotestsum(t *testing.T) {
	log, _, err := checkRun(t, "with-gotestsum", "test", "./a", "TestA/sub")
	if err != nil {
		t.Fatal(err)
	}
	if want := "pg-test.sh gotestsum --junitfile r.xml -- -count=1 -timeout 30m -run ^TestA$/^sub$ ./a\n"; log != want {
		t.Errorf("bash check test with gotestsum ran %q, want %q", log, want)
	}
	if _, err := exec.LookPath("gotestsum"); err == nil {
		t.Skip("the host's PATH carries gotestsum, so check cannot fall back to go run")
	}
	log, _, err = checkRun(t, "test", "./a")
	if err != nil {
		t.Fatal(err)
	}
	if want := "pg-test.sh go run gotest.tools/gotestsum@v1.13.0 --junitfile r.xml -- -count=1 -timeout 30m ./a\n"; log != want {
		t.Errorf("bash check test without gotestsum ran %q, want %q", log, want)
	}
}

// gosecRun runs .forgejo/gosec.sh in a fresh copy of the module, with
// extra files beside it, and a gosec stub that logs where it ran and its
// arguments, prints a line per checked file, one per directory and its
// result line to stderr, and exits with code. It answers the log, the script's stderr and its error.
func gosecRun(t *testing.T, code int, extra map[string]string) (log, stderr string, err error) {
	t.Helper()
	return gosecRunIn(t, t.TempDir(), code, extra)
}

func gosecRunIn(t *testing.T, dir string, code int, extra map[string]string) (log, stderr string, err error) {
	t.Helper()
	script, aerr := filepath.Abs("../.forgejo/gosec.sh")
	if aerr != nil {
		t.Fatal(aerr)
	}
	bin, logFile := t.TempDir(), filepath.Join(t.TempDir(), "log")
	write(t, dir, module)
	write(t, dir, extra)
	write(t, bin, map[string]string{"gosec": fmt.Sprintf("echo \"$PWD $*\" >>\"$LOG\"\n"+
		"echo '[gosec] 2026/11/24 05:00:00 Checking file: '\"$PWD\"'/a/a.go' >&2\n"+
		"echo '[gosec] 2026/11/24 05:00:00 Import directory: '\"$PWD\"'/a' >&2\n"+
		"echo 'Issues : 0' >&2\nexit %d\n", code)})
	if err := os.Chmod(filepath.Join(bin, "gosec"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, filepath.Join(bin, "gosec"))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LOG="+logFile, "PWD="+dir)
	var errOut strings.Builder
	cmd.Stderr = &errOut
	err = cmd.Run()
	raw, _ := os.ReadFile(logFile)
	return string(raw), errOut.String(), err
}

// gosec runs from a short link to the checkout, inside a directory removed when the run ends, so
// go/packages never splits a file list. It checks the packages go list names and leaves out its progress lines.
func TestGosecRunsFromAShortLink(t *testing.T) {
	log, stderr, err := gosecRun(t, 0, map[string]string{".worktrees/w/w.go": "package w\n"})
	if err != nil {
		t.Fatalf("gosec.sh: %v\n%s", err, stderr)
	}
	m := regexp.MustCompile(`^(/tmp/gosec\.[A-Za-z0-9]{6})/s (.*)\n$`).FindStringSubmatch(log)
	if m == nil {
		t.Fatalf("gosec ran as %q, want from /tmp/gosec.XXXXXX/s", log)
	}
	tmp, link := m[1], m[1]+"/s"
	if want := link + "/a " + link + "/b " + link + "/c " + link + "/d"; m[2] != want {
		t.Errorf("gosec checked %q, want the packages' directories %q", m[2], want)
	}
	if _, lerr := os.Lstat(tmp); !errors.Is(lerr, os.ErrNotExist) {
		t.Errorf("%s left behind: %v", tmp, lerr)
	}
	if stderr != "Issues : 0\n" {
		t.Errorf("stderr = %q, want the result line and no progress line", stderr)
	}
	if _, _, err := gosecRun(t, 1, nil); err == nil {
		t.Error("gosec.sh passed where gosec failed")
	}
}

// A checkout at a path as short as the link's gets no link: gosec then reads the packages that go vet
// compiled there.
func TestGosecRunsInAShortCheckout(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "g")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	log, stderr, err := gosecRunIn(t, dir, 0, nil)
	if err != nil {
		t.Fatalf("gosec.sh: %v\n%s", err, stderr)
	}
	if want := fmt.Sprintf("%[1]s %[1]s/a %[1]s/b %[1]s/c %[1]s/d\n", dir); log != want {
		t.Errorf("gosec ran as %q, want %q", log, want)
	}
}

// A package whose file list from the link passes go/packages' 16383 characters is refused before gosec
// runs. The refusal names the package, its size and the action.
func TestGosecRefusesAPackagePastTheLimit(t *testing.T) {
	long := map[string]string{}
	for i := range 70 {
		long[fmt.Sprintf("p/%03d%s.go", i, strings.Repeat("x", 227))] = "package p\n"
	}
	log, stderr, err := gosecRun(t, 0, long)
	if err == nil {
		t.Fatal("gosec.sh passed with a package past the limit")
	}
	if log != "" {
		t.Errorf("gosec ran: %q", log)
	}
	if !regexp.MustCompile(`^package example\.com/m/p lists 1[0-9]{4} characters of file paths from /tmp/gosec\.[A-Za-z0-9]{6}/s, past go/packages' 16383: ` +
		`gosec would type-check it in parts\. Split the package\.\n$`).MatchString(stderr) {
		t.Errorf("stderr = %q, want the refusal of package example.com/m/p alone, with its size and the action", stderr)
	}
}

// Every gosec run goes through .forgejo/gosec.sh, which no agent branch may
// change, from the checkout: bash check, pr.yml's check job and main's
// CI.
func TestEveryGosecRunGoesThroughTheScript(t *testing.T) {
	for _, f := range []string{"../check", "../.forgejo/workflows/pr.yml", "../.forgejo/workflows/ci.yml"} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if body := string(raw); !strings.Contains(body, ".forgejo/gosec.sh ") || strings.Contains(body, "scripts/gosec.sh") ||
			regexp.MustCompile(`gosec(@v\S+"?)? +(-\S+ +)*\./\.\.\.`).MatchString(body) {
			t.Errorf("%s runs gosec past .forgejo/gosec.sh", f)
		}
	}
	if _, err := os.Stat("gosec.sh"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("scripts/gosec.sh exists: %v", err)
	}
}

// storeToken answers a job's request for the store's bearer and records it. The login of the run comes in a file,
// since every process of the pod can read a command line. It fails any other use of curl but the download of cosign, whose stand-in it writes.
const storeToken = `case "$*" in
  "-fsS -K /"*" http://store.internal:3000/v2/token?service=container_registry")
    [ "$(cat "$3")" = 'header = "Authorization: Basic cnVuOmxvZ2lu"' ] && echo "new bearer" >>"$DIR/calls" && echo '{"token":"a.bearer"}' ;;
  *) [ "$4" = -o ] && printf '#!/bin/sh\necho "cosign $VAULT_TOKEN $*" >>"$DIR/calls"\n' >"$5" ;;
esac`

// storeLogin is what factoryd writes for a run that pushes: the login run:login of the store's public name.
const storeLogin = `{"auths":{"git.aisoftwarefactory.world":{"auth":"cnVuOmxvZ2lu"}}}`

// loginOf is a stub's line that puts before its call what DOCKER_CONFIG holds: "no login", or crane's bearer.
const loginOf = `if [ -z "$(ls -A "$DOCKER_CONFIG")" ]; then login="no login"; else login=$(cat "$DOCKER_CONFIG/config.json"); fi
`

const bearerLogin = `{"auths":{"store.internal:3000":{"registrytoken":"a.bearer"}}}`

// The job images builds each image of main with its layer cache copied through
// the pod, and the build machine gets no login. The image comes back as an OCI layout, which crane pushes
// to the store's address inside the cluster. The job copies the new cache back, and signs each by the digest
// pushed and under its name, with OpenBao's key and the run's token. The new cache goes into
// the old one's folder, whose index.json is gone by then: crane pushes a folder
// whose index names one cache. A cache that cannot be read or written fails
// nothing.
func TestMainBuildsPushesAndSignsEveryImage(t *testing.T) {
	dir := t.TempDir()
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	stubs := map[string]string{
		"buildctl": loginOf + `echo "$login: buildctl $*" >>"$DIR/calls"
while [ $# -gt 0 ]; do
  case $1 in
    --export-cache) dest=${2#*dest=}; [ ! -e "${dest%%,*}/index.json" ] || exit 1 ;;
    --output) layout=${2#*dest=} && mkdir "${layout%%,*}" ;;
    --oci-layout) [ -d "${2#*=}" ] || exit 1 ;;
    --metadata-file) printf '{\n  "containerimage.config.digest": "` + digest("c") + `",\n  "containerimage.digest": "` + digest("d") + `"\n}\n' >"$2" ;;
  esac
  shift
done`,
		"crane": loginOf + `case "$*" in *store.internal*) echo "$login: crane $*" ;; *) echo "crane $*" ;; esac >>"$DIR/calls"
case "$1 $3 $4" in
  "digest store:5000/cache/gate:main "*) exit 1 ;;
  digest*) echo ` + digest("a") + ` ;;
  pull*) mkdir "$5" && touch "$5/index.json" ;;
  "push "*"/cache/fake-provider:main") exit 1 ;;
  "push "*"/image store.internal:3000/"*) [ -d "$3" ] && echo "${4%:*}@${PUSHED:-` + digest("d") + `}" ;;
esac`,
		"curl":      storeToken,
		"sha256sum": `cat >/dev/null`,
		"go":        `touch capture.bin`,
	}
	for name, body := range stubs {
		write(t, dir, map[string]string{"bin/" + name: "#!/bin/bash\n" + body + "\n"})
		if err := os.Chmod(filepath.Join(dir, "bin", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, dir, map[string]string{"tmp/f": "", "workspace/f": "", "logins/vault-token": "run-token\n", "logins/config.json": storeLogin})
	checkout, _ := repo(t)
	write(t, checkout, map[string]string{".forgejo/go-cache.sh": "#!/bin/sh\n", "upstream-files.txt": "cosign v1 cosign-linux https://example.invalid/cosign " + strings.Repeat("e", 64) + "\n",
		"image-inputs.txt": "gateway go.mod\nsandbox-base go.mod\nsandbox go.mod\nrunner go.mod\nfake-provider go.mod\ngate go.mod\n"})
	epoch := strings.TrimSpace(git(t, checkout, "log", "-1", "--pretty=%ct", "--", "go.mod"))
	if err := os.Chmod(filepath.Join(checkout, ".forgejo/go-cache.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, checkout, "add", ".forgejo/go-cache.sh")
	git(t, checkout, "commit", "-q", "-m", "the cache script")
	start := func(name string, env ...string) (string, error) {
		script := strings.NewReplacer("/tmp/", dir+"/tmp/", "/workspace", dir+"/workspace").Replace(jobStep(t, "ci.yml", "images", name))
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
		cmd.Dir = checkout
		cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "DIR="+dir, "CACHE=store:5000/cache", "REGISTRY=store.internal:3000", "GITHUB_SHA=abcdef1234567",
			"BUILDKIT_TLS_DIR=/tls", "BUILDKIT_TLS_SERVERNAME=buildkitd", "DOCKER_CONFIG="+dir+"/logins", "FORGEJO_SERVER_URL=http://forge")
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	run := func(name string) string {
		out, err := start(name)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		return out
	}
	out := run("build and push the images")
	run("the baked plugins act on the pinned opencode")
	run("sign the images")
	raw, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	calls := string(raw)
	store := "git.aisoftwarefactory.world/sf/"
	var signed []string
	for _, im := range []struct{ image, file, extra string }{
		{"factory-gateway", "Dockerfile", ""},
		{"sandbox-base", "Dockerfile.sandbox", " --opt target=base"},
		{"opencode-worker", "Dockerfile.sandbox", ""},
		{"ci-runner", "Dockerfile.runner", ""},
		{"fake-provider", "cmd/fake-provider/Dockerfile", ""},
		{"gate", "Dockerfile.gate", ""},
	} {
		cached := `--import-cache type=local,src=\S+/cache,digest=` + digest("a") + ` `
		if im.image == "gate" {
			cached = ""
		}
		build := regexp.MustCompile(`(?m)^no login: buildctl --tlsdir /tls --tlsservername buildkitd build --progress=plain --frontend dockerfile\.v0 --local context=\. --local dockerfile=\. ` +
			regexp.QuoteMeta("--opt filename="+im.file+" --opt build-arg:SOURCE_DATE_EPOCH="+epoch+" --opt attest:provenance=mode=min"+im.extra+" ") + cached +
			`--export-cache type=local,dest=\S+/cache,mode=max,ignore-error=true --metadata-file \S+ --output type=oci,dest=(\S+/image),tar=false,rewrite-timestamp=true$`)
		built := build.FindStringSubmatch(calls)
		if built == nil {
			t.Errorf("%s: no build %s", im.image, build)
			continue
		}
		if push := "\nnew bearer\n" + bearerLogin + ": crane push --insecure " + built[1] + " store.internal:3000/sf/" + im.image + ":abcdef1\n"; !strings.Contains(calls, push) {
			t.Errorf("%s: the calls\n%s\nlack%s", im.image, calls, push)
		}
		if !regexp.MustCompile(`(?m)^crane push --insecure \S+/cache store:5000/cache/` + im.image + `:main$`).MatchString(calls) {
			t.Errorf("%s: its layer cache is not written", im.image)
		}
		signed = append(signed, "cosign run-token sign --yes --key hashivault://factory-images --signing-config "+dir+"/tmp/signing-config.json -a image=sf/"+im.image+" "+
			store+im.image+"@"+digest("d"))
	}
	var tags, tests []string
	for line := range strings.Lines(calls) {
		if strings.Contains(line, "crane tag ") {
			tags = append(tags, line)
		}
		if strings.Contains(line, "buildctl") && !strings.HasPrefix(line, "no login: buildctl ") {
			t.Errorf("a call of buildctl has a login that the build machine can ask for: %s", line)
		}
		if strings.Contains(line, "--oci-layout") {
			tests = append(tests, line)
		}
	}
	if want := []string{bearerLogin + ": crane tag --insecure store.internal:3000/sf/factory-gateway@" + digest("d") + " main\n"}; !slices.Equal(tags, want) {
		t.Errorf("the tags %q, want %q", tags, want)
	}
	if want := " --oci-layout worker=" + dir + "/workspace/worker --opt context:worker=oci-layout://worker@" + digest("d") + "\n"; len(tests) != 1 ||
		!strings.HasPrefix(tests[0], "no login: buildctl ") || !strings.HasSuffix(tests[0], want) {
		t.Errorf("the plugins' test ran as %q, want one build without a login that ends%s", tests, want)
	}
	if want := "\n" + strings.Join(signed, "\n") + "\n"; !strings.HasSuffix(calls, want) {
		t.Errorf("the calls\n%s\nend without%s", calls, want)
	}
	for _, want := range []string{"::warning::no layer cache of gate: it builds from zero\n", "::warning::no new layer cache of fake-provider\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the build says %q, want %q in it", out, want)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "workspace/tmp.*")); len(left) != 0 {
		t.Errorf("the caches and the pushed images stay on the pod's disk: %v", left)
	}

	// a digest of crane's that is not BuildKit's ends the job before the tag main and before the list to sign
	for _, f := range []string{"calls", "tmp/pushed"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	out, err = start("build and push the images", "PUSHED="+digest("e"))
	want := "BuildKit built factory-gateway@" + digest("d") + ", and crane pushed store.internal:3000/sf/factory-gateway@" + digest("e") +
		". The image changed on its way to the store, so this job signs nothing. Run the job again. A second failure means a fault in buildctl or crane: compare their lines in upstream-files.txt with those of the last green run.\n"
	if err == nil || !strings.HasSuffix(out, want) {
		t.Errorf("with another digest: %v\n%s\nwant the end %q", err, out, want)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "calls")); err != nil || strings.Contains(string(raw), "crane tag") {
		t.Errorf("with another digest the calls are %v\n%s\nwant no tag", err, raw)
	}
	if _, err := os.Stat(filepath.Join(dir, "tmp/pushed")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("with another digest an image stands in the list to sign: %v", err)
	}
}

// The pod of a job that signs holds two logins as files, so no step of it is
// an action, whose code comes from outside. DOCKER_CONFIG names their folder, so every call of buildctl
// replaces it.
func TestJobsThatSignRunNoAction(t *testing.T) {
	for file, job := range map[string]string{"ci.yml": "images", "project-image.yml": "project-image"} {
		runsNoAction(t, file, job)
		raw, err := os.ReadFile("../.forgejo/workflows/" + file)
		if err != nil {
			t.Fatal(err)
		}
		calls := regexp.MustCompile(`.*buildctl -.*`).FindAllString(string(raw), -1)
		if len(calls) == 0 {
			t.Errorf("%s: no call of buildctl", file)
		}
		for _, call := range calls {
			if !regexp.MustCompile(`^ *DOCKER_CONFIG=(\$nologin|\$\(mktemp -d\)) (timeout [0-9]+ )?buildctl -`).MatchString(call) {
				t.Errorf("%s: a call of buildctl without an empty login folder: %s", file, call)
			}
		}
	}
}

func runsNoAction(t *testing.T, file, name string) {
	t.Helper()
	raw, err := os.ReadFile("../.forgejo/workflows/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Uses  string
			Steps []struct{ Name, Uses, Run string }
		}
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	job := wf.Jobs[name]
	if job.Uses != "" || len(job.Steps) == 0 {
		t.Errorf("%s: the job %s uses %q and has %d steps", file, name, job.Uses, len(job.Steps))
	}
	for i, st := range job.Steps {
		if st.Uses != "" || st.Run == "" {
			t.Errorf("%s: step %d %q uses %q, want a command of this file", file, i+1, st.Name, st.Uses)
		}
	}
}

// The job images fetches the run's commit with its history, also when main has
// moved on, and leaves the job's token nowhere in the checkout.
func TestMainsImagesFetchTheRunsCommit(t *testing.T) {
	forge := t.TempDir()
	origin := filepath.Join(forge, "sf", "code.git")
	write(t, origin, map[string]string{"f": "1\n"})
	git(t, origin, "init", "-q")
	git(t, origin, "add", "-A")
	git(t, origin, "commit", "-q", "-m", "one")
	git(t, origin, "commit", "-q", "--allow-empty", "-m", "two")
	sha := strings.TrimSpace(git(t, origin, "rev-parse", "HEAD"))
	git(t, origin, "commit", "-q", "--allow-empty", "-m", "three")
	dir := t.TempDir()
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", jobStep(t, "ci.yml", "images", "the run's commit"))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "FORGEJO_TOKEN=job-token", "FORGEJO_SERVER_URL=file://"+forge, "FORGEJO_REPOSITORY=sf/code", "GITHUB_SHA="+sha)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := strings.Fields(git(t, dir, "rev-list", "HEAD")); len(got) != 2 || got[0] != sha {
		t.Errorf("the checkout has the commits %v, want two with %s first", got, sha)
	}
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "job-token") || strings.Contains(string(b), base64.StdEncoding.EncodeToString([]byte("x-access-token:job-token"))) {
			t.Errorf("%s holds the job's token", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// pgRun starts pg-test.sh on the shell command under base as TMPDIR, in a
// process group of its own, once the command has printed its first line.
func pgRun(t *testing.T, base, command string) (*exec.Cmd, io.WriteCloser) {
	t.Helper()
	cmd := exec.Command("bash", "pg-test.sh", "sh", "-c", command)
	cmd.Env = append(os.Environ(), "TMPDIR="+base)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatalf("pg-test.sh %q printed no line: %v", command, err)
	}
	return cmd, stdin
}

// pgDirs are the directories pg-test.sh left under base.
func pgDirs(t *testing.T, base string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(base, "pg-test.*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// alive reports whether process pid runs: it exists and is no zombie.
func alive(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

// A run killed outright, as a tool's timeout kills its process group,
// skips its trap: its server runs on and its directory stays. The next run
// ends both, and leaves a run still going alone.
func TestPGTestEndsTheServersOfKilledRuns(t *testing.T) {
	// the script's PATH: its PostgreSQL 17 first
	t.Setenv("PATH", "/usr/lib/postgresql/17/bin:"+os.Getenv("PATH"))
	if _, err := exec.LookPath("initdb"); err != nil {
		t.Fatal("no initdb on PATH: run `scripts/pg-test.sh go test ./scripts`")
	}
	base, err := os.MkdirTemp("", "pgt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if os.Geteuid() == 0 {
		// run as root, the script runs the server as nobody
		if err := os.Chmod(base, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	killed, _ := pgRun(t, base, "echo up; exec sleep 600")
	if err := syscall.Kill(-killed.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	killed.Wait()
	left := pgDirs(t, base)
	if len(left) != 1 || !strings.HasPrefix(filepath.Base(left[0]), fmt.Sprintf("pg-test.%d.", killed.Process.Pid)) {
		t.Fatalf("directories after the kill = %v, want one named pg-test.%d.*", left, killed.Process.Pid)
	}
	pidFile, err := os.ReadFile(filepath.Join(left[0], "data", "postmaster.pid"))
	if err != nil {
		t.Fatal(err)
	}
	server, err := strconv.Atoi(strings.SplitN(string(pidFile), "\n", 2)[0])
	if err != nil || !alive(server) {
		t.Fatalf("the killed run's server %q is not running: %v", pidFile, err)
	}

	live, stdin := pgRun(t, base, "echo up; read line || true")
	next := exec.Command("bash", "pg-test.sh", "true")
	next.Env = append(os.Environ(), "TMPDIR="+base)
	if out, err := next.CombinedOutput(); err != nil {
		t.Fatalf("the next run: %v\n%s", err, out)
	}
	if alive(server) {
		t.Errorf("the killed run's server %d still runs after the next run", server)
	}
	if dirs := pgDirs(t, base); len(dirs) != 1 || !strings.HasPrefix(filepath.Base(dirs[0]), fmt.Sprintf("pg-test.%d.", live.Process.Pid)) {
		t.Errorf("directories after the next run = %v, want the live run's pg-test.%d.* alone", dirs, live.Process.Pid)
	}

	stdin.Close()
	if err := live.Wait(); err != nil {
		t.Fatalf("the live run: %v", err)
	}
	if dirs := pgDirs(t, base); len(dirs) != 0 {
		t.Errorf("directories after every run ended = %v, want none", dirs)
	}
}

// No workflow names a secret: the repository holds none for CI, since every
// login is a file that factoryd made for the one run. And none names the label
// of the standing runner, which nothing serves. Main's check, which runs the
// repository's code, leaves the job's own token out of its commands and its
// checkout. The two jobs that sign name it in their fetch alone.
func TestNoWorkflowNamesASecretOrTheStandingRunner(t *testing.T) {
	files, err := filepath.Glob("../.forgejo/workflows/*")
	if err != nil || len(files) != 3 {
		t.Fatalf("workflows %v, %v; want three", files, err)
	}
	tokens := map[string]int{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Env  yaml.Node
			Jobs map[string]yaml.Node
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		doc.Jobs["the workflow's env"] = doc.Env
		for job, node := range doc.Jobs {
			// the comments, which may say secret, stay out
			var v any
			if err := node.Decode(&v); err != nil {
				t.Fatal(err)
			}
			body, err := yaml.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if m := regexp.MustCompile(`(?im)^.*(\bsecrets\b|ubuntu-latest).*$`).FindString(regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAllString(string(body), "")); m != "" {
				t.Errorf("%s, %s: %s", f, job, m)
			}
			tokens[filepath.Base(f)+" "+job] = len(regexp.MustCompile(`(?i)\b(github|forge|forgejo|gitea)\.token\b|\b(GITHUB|FORGEJO|GITEA)_TOKEN\b`).FindAllString(string(body), -1))
		}
	}
	for job, want := range map[string]int{"ci.yml current": 0, "ci.yml check": 0, "ci.yml images": 1, "project-image.yml project-image": 1} {
		if got, ok := tokens[job]; !ok || got != want {
			t.Errorf("%s names the job's token %d times, want %d", job, got, want)
		}
	}
	raw, err := os.ReadFile("../.forgejo/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var ci struct {
		Jobs map[string]yaml.Node `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &ci); err != nil {
		t.Fatal(err)
	}
	check := ci.Jobs["check"]
	body, err := yaml.Marshal(&check)
	if err != nil {
		t.Fatal(err)
	}
	if n, off := strings.Count(string(body), "uses: actions/checkout@"), strings.Count(string(body), "persist-credentials: false"); n != 1 || off != 1 {
		t.Errorf("main's check has %d checkouts, %d of them with persist-credentials: false; want one with it", n, off)
	}
}

// main's CI runs in the queue ci-main, so the nodes never hold two
// race-detector runs of the whole suite at once.
func TestMainRunsInOneQueue(t *testing.T) {
	b, err := os.ReadFile("../.forgejo/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "concurrency:\n  group: ci-main\n  cancel-in-progress: false\n") {
		t.Error("ci.yml runs outside the queue ci-main")
	}
}

// The pre-push hook runs bash check static on the pushed commit in a worktree of the clone, where git
// works and origin/HEAD resolves, removes the worktree, and marks a commit that passed.
func TestPrePushChecksThePushedCommitInAWorktree(t *testing.T) {
	hook, err := os.ReadFile("../.githooks/pre-push")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		exit   string
		wantOK bool
	}{"passes": {"0", true}, "fails": {"3", false}} {
		dir := t.TempDir()
		stub := "#!/usr/bin/env bash\ncd \"$(dirname \"$0\")\"\ngit rev-parse -q --verify refs/remotes/origin/HEAD >/dev/null || exit 9\n" +
			"echo \"$1 $(git rev-parse HEAD) $(pwd -P)\" >\"$LOG\"\nexit " + tc.exit + "\n"
		write(t, dir, map[string]string{"check": stub, ".githooks/pre-push": string(hook), "mark": "pushed\n"})
		os.Chmod(filepath.Join(dir, "check"), 0o755)
		git(t, dir, "init", "-q", "-b", "main")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "base")
		git(t, dir, "update-ref", "refs/remotes/origin/HEAD", "HEAD")
		sha := git(t, dir, "rev-parse", "HEAD")
		write(t, dir, map[string]string{"mark": "dirty\n"})
		logFile := filepath.Join(t.TempDir(), "log")
		cmd := exec.Command("bash", ".githooks/pre-push")
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader("refs/heads/main " + sha + " refs/heads/main " + strings.Repeat("0", 40) + "\n")
		cmd.Env = append(os.Environ(), "LOG="+logFile, "TMPDIR="+t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if (err == nil) != tc.wantOK {
			t.Errorf("%s: hook = %v\n%s", name, err, out)
		}
		logged, _ := os.ReadFile(logFile)
		fields := strings.Fields(string(logged))
		if len(fields) != 3 || fields[0] != "static" || fields[1] != sha || fields[2] == dir {
			t.Errorf("%s: check ran as %q, want static on %s outside %s", name, logged, sha, dir)
		}
		if n := strings.Count(git(t, dir, "worktree", "list"), "\n"); n != 0 {
			t.Errorf("%s: the hook left a worktree behind", name)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git", "checked", sha)); (err == nil) != tc.wantOK {
			t.Errorf("%s: the commit's mark: %v, want it only when the check passed", name, err)
		}
	}
}

// A gate run: gate.sh in a process group of its own, its output in a file
// of its own and its end in a channel. A file, not a pipe: the gate's
// programs hold their stderr after the gate ends, and Wait would wait for
// the pipe.
type gateRun struct {
	cmd  *exec.Cmd
	log  string
	done chan struct{}
}

func (g *gateRun) output() string {
	raw, _ := os.ReadFile(g.log)
	return string(raw)
}

func (g *gateRun) ended() bool {
	select {
	case <-g.done:
		return true
	default:
		return false
	}
}

// waitBindable waits until a program without SO_REUSEADDR, as git daemon,
// can bind 127.0.0.1:port: a refused push leaves the port in TIME_WAIT for
// a minute, so the run before this one blocks it.
func waitBindable(t *testing.T, port int) {
	t.Helper()
	for deadline := time.Now().Add(70 * time.Second); ; time.Sleep(time.Second) {
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		err = syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: port})
		syscall.Close(fd)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("127.0.0.1:%d stays bound for 70 s (%v): a listener holds it, or a refused push ended less than a minute ago", port, err)
		}
	}
}

// startGate runs gate.sh with the stand-in API in its kubeconfig, its keys
// under dir/keys and env on top of a bare environment: each run names its
// FORGEJO_SSH and its served copies. The gate, its programs and the
// processes they start end with the test, as a process group.
func startGate(t *testing.T, api, dir string, env ...string) *gateRun {
	t.Helper()
	script, err := filepath.Abs("../gate/gate.sh")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{"kubeconfig": "apiVersion: v1\nkind: Config\nclusters:\n- name: s\n  cluster:\n    server: " + api +
		"\ncontexts:\n- name: c\n  context:\n    cluster: s\n    user: \"\"\ncurrent-context: c\nusers: []\n"})
	logFile, err := os.CreateTemp(dir, "gate-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	g := &gateRun{cmd: exec.Command("sh", script), log: logFile.Name(), done: make(chan struct{})}
	g.cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "KUBECONFIG=" + filepath.Join(dir, "kubeconfig"),
		"GATE_KEYS=" + filepath.Join(dir, "keys"), "GATE_KNOWN_HOSTS=" + filepath.Join(dir, "known_hosts"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
	}, env...)
	g.cmd.Stdout, g.cmd.Stderr = logFile, logFile
	g.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := g.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		g.cmd.Wait()
		close(g.done)
	}()
	t.Cleanup(func() {
		syscall.Kill(-g.cmd.Process.Pid, syscall.SIGKILL)
		<-g.done
	})
	return g
}

// up waits until the gate's two ports answer. A gate that ends first fails
// the test with its output.
func (g *gateRun) up(t *testing.T) {
	t.Helper()
	for _, port := range []string{"8001", "9418"} {
		g.portUp(t, port)
	}
	if g.ended() {
		t.Fatalf("the gate ended behind its ports:\n%s", g.output())
	}
}

// portUp waits until the gate answers on 127.0.0.1:port. A gate that ends
// first fails the test with its output.
func (g *gateRun) portUp(t *testing.T, port string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
		if err == nil {
			conn.Close()
			return
		}
		if g.ended() || time.Now().After(deadline) {
			t.Fatalf("port %s does not answer (gate ended: %v):\n%s", port, g.ended(), g.output())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitLine waits until the gate's output holds line. A gate that ends first
// fails the test with its output.
func (g *gateRun) waitLine(t *testing.T, line string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(g.output(), line); {
		if g.ended() || time.Now().After(deadline) {
			t.Fatalf("the gate did not log %q (gate ended: %v):\n%s", line, g.ended(), g.output())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stop ends the gate and everything it started.
func (g *gateRun) stop(t *testing.T) {
	t.Helper()
	syscall.Kill(-g.cmd.Process.Pid, syscall.SIGKILL)
	<-g.done
}

// waitEnded waits until the gate ended. A gate that runs on fails the test
// with its output.
func (g *gateRun) waitEnded(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !g.ended(); {
		if time.Now().After(deadline) {
			t.Fatalf("the gate runs on:\n%s", g.output())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// gitRun runs git in dir without the user's configuration, as the gate's
// git runs, and answers its output and its error.
func gitRun(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	return cmd.CombinedOutput()
}

// throughTheGate answers the status and the body of a request to the gate's
// proxy.
func throughTheGate(t *testing.T, method, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://127.0.0.1:8001"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// The gate's SigNoz proxy: gate.sh reads the key into caddy's environment and
// starts caddy on gate/Caddyfile, whose copy here names a stand-in SigNoz and
// a port of this test. A GET or POST on a listed path reaches the stand-in
// with the key in SIGNOZ-API-KEY and no credential of the client's, and every
// other method and path answers 403 and never reaches it. A GATE_SIGNOZ
// without the key keeps caddy waiting and the gate up: TestTheGateRefusesWrites,
// which comes after this test, since its refused push leaves port 9418 in
// TIME_WAIT for a minute and nothing here does.
func TestTheGateProxiesSigNozWithTheKey(t *testing.T) {
	for _, program := range []string{"kubectl", "caddy"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("no %s on PATH", program)
		}
	}
	waitBindable(t, 9418)
	api := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(api.Close)
	var mu sync.Mutex
	var seen []string
	signoz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s %s key=%q auth=%q cookie=%q", r.Method, r.URL.RequestURI(), r.Header.Get("SIGNOZ-API-KEY"), r.Header.Get("Authorization"), r.Header.Get("Cookie")))
		mu.Unlock()
		fmt.Fprintf(w, "the stand-in saw %s %s\n", r.Method, r.URL.RequestURI())
	}))
	t.Cleanup(signoz.Close)

	// the Caddyfile as the image holds it, on the stand-in and a free port
	cfg, err := os.ReadFile(filepath.Join("..", "gate", "Caddyfile"))
	if err != nil {
		t.Fatal(err)
	}
	free := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		return addr
	}
	_, port, err := net.SplitHostPort(free())
	if err != nil {
		t.Fatal(err)
	}
	for _, swap := range [][2]string{{"signoz.platform.svc.cluster.local:8080", strings.TrimPrefix(signoz.URL, "http://")}, {":8080 {", ":" + port + " {"}} {
		if n := strings.Count(string(cfg), swap[0]); n != 1 {
			t.Fatalf("gate/Caddyfile names %q %d times, want once:\n%s", swap[0], n, cfg)
		}
		cfg = []byte(strings.Replace(string(cfg), swap[0], swap[1], 1))
	}
	key := "x+y/z0123456789abcdefghijklmnopqrstuvwxyz01234="
	dir := t.TempDir()
	// the key comes after the gate started, as the objects job's does on a cold rebuild
	write(t, dir, map[string]string{"Caddyfile": string(cfg)})
	gate := startGate(t, api.URL, dir, "GATE_GIT_DIR="+filepath.Join(dir, "git"), "GATE_REPOS=owner/name", "FORGEJO_SSH="+free(),
		"GATE_SIGNOZ=1", "GATE_CADDYFILE="+filepath.Join(dir, "Caddyfile"), "GATE_KEY_WAIT=0.2", "GATE_KEY_CHECK=0.3")
	gate.up(t)
	gate.waitLine(t, "gate: "+filepath.Join(dir, "keys", "signoz")+" is missing or empty: signoz waits for it\n")
	write(t, dir, map[string]string{"keys/signoz": key})
	gate.portUp(t, port)
	gate.waitLine(t, "gate: caddy starts\n")

	through := func(method, path string, headers map[string]string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, "http://127.0.0.1:"+port+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}

	// the listed paths pass to the stand-in with the key of the file, in
	// place of whatever credential the client sent
	var want []string
	for _, call := range [][2]string{{"GET", "/api/v5/query_range"}, {"POST", "/api/v5/query_range"}, {"GET", "/api/v1/logs"}, {"POST", "/api/v1/logs"},
		{"GET", "/api/v1/logs/abc?limit=1"}, {"POST", "/api/v1/traces"}, {"GET", "/api/v1/traces/abc/spans"}, {"GET", "/api/v1/alerts"},
		{"GET", "/api/v1/fields/keys?signal=logs"}, {"GET", "/api/v1/fields/values?signal=logs&name=k8s.namespace.name"},
		{"GET", "/api/v3/autocomplete/attribute_keys?dataSource=logs"}, {"GET", "/api/v3/autocomplete/attribute_values?dataSource=logs"},
		{"GET", "/api/v1/services/list"}, {"POST", "/api/v1/services"}, {"POST", "/api/v1/listErrors"}} {
		code, body := through(call[0], call[1], map[string]string{"SIGNOZ-API-KEY": "the client's key", "Authorization": "Bearer the client's bearer", "Cookie": "accessToken=the client's"})
		if code != 200 || body != "the stand-in saw "+call[0]+" "+call[1]+"\n" {
			t.Errorf("%s %s through the proxy = %d %q, want the stand-in's answer", call[0], call[1], code, body)
		}
		want = append(want, fmt.Sprintf("%s %s key=%q auth=%q cookie=%q", call[0], call[1], key, "", ""))
	}
	// every other method and path is refused at the gate, a path that only
	// starts like a listed one included
	for _, call := range [][2]string{{"DELETE", "/api/v1/alerts"}, {"PUT", "/api/v1/logs"}, {"PATCH", "/api/v1/traces/abc"}, {"HEAD", "/api/v1/alerts"},
		{"OPTIONS", "/api/v1/logs"}, {"GET", "/api/v1/rules"}, {"GET", "/api/v1/channels"}, {"GET", "/api/v1/users"}, {"POST", "/api/v1/service_accounts"},
		{"GET", "/api/v1/logsarchive"}, {"GET", "/api/v1/tracesearch"},
		{"GET", "/api/v1/logs/../rules"}, {"GET", "/api/v5/query_range/../labels"}, {"GET", "/"},
		{"POST", "/api/v1/count_errors"}, {"GET", "/api/v1/services/other"}, {"GET", "/api/v1/fields"}, {"DELETE", "/api/v1/services"}} {
		if code, body := through(call[0], call[1], nil); code != 403 {
			t.Errorf("%s %s through the proxy = %d %q, want 403", call[0], call[1], code, body)
		}
	}
	mu.Lock()
	got := strings.Join(seen, "\n")
	mu.Unlock()
	if got != strings.Join(want, "\n") {
		t.Errorf("the stand-in saw:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if gate.ended() {
		t.Errorf("the gate ended:\n%s", gate.output())
	}
	// every read lands in the gate's log, which reaches SigNoz, and the key
	// never does
	gate.waitLine(t, `"uri":"/api/v5/query_range"`)
	if strings.Contains(gate.output(), key) {
		t.Errorf("the gate's log holds the key:\n%s", gate.output())
	}

	// a key replaced under the running caddy ends the gate, so the pod starts again
	write(t, dir, map[string]string{"keys/signoz": key + "-rotated"})
	gate.waitLine(t, "gate: "+filepath.Join(dir, "keys", "signoz")+" changed: the pod starts again\n")
	gate.waitEnded(t)
	if code := gate.cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the gate ended with code %d, want 1:\n%s", code, gate.output())
	}
}

// The gate serves reads and refuses writes: kubectl proxy answers a DELETE
// with 403 and passes a GET to the API, git daemon refuses a push because
// receive-pack is not enabled and serves a clone, and a fetch that fails is
// logged while the gate runs on, and a shell exit of the loop, an unset
// variable, ends the gate. A GATE_SIGNOZ or GATE_PG whose key is missing
// leaves caddy or pgbouncer waiting for it and the gate up.
func TestTheGateRefusesWrites(t *testing.T) {
	if _, err := exec.LookPath("kubectl"); err != nil {
		t.Skip("no kubectl on PATH")
	}
	waitBindable(t, 9418)
	var mu sync.Mutex
	var seen []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		fmt.Fprintf(w, "the stand-in saw %s %s\n", r.Method, r.URL.Path)
	}))
	t.Cleanup(api.Close)
	// a closed port stands in for Forgejo's: each fetch of the gate fails
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	forgejo := listener.Addr().String()
	listener.Close()

	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	git(t, dir, "init", "-q", "-b", "main", "src")
	git(t, src, "commit", "-q", "--allow-empty", "-m", "base")
	head := git(t, src, "rev-parse", "HEAD")
	served := filepath.Join(dir, "git", "owner", "name.git")
	git(t, dir, "clone", "-q", "--mirror", src, served)
	git(t, served, "remote", "set-url", "origin", "ssh://git@"+forgejo+"/owner/name.git")
	write(t, dir, map[string]string{"keys/owner_name": "unused: the port refuses before ssh reads it\n", "known_hosts": ""})

	gitDir, repos := filepath.Join(dir, "git"), "GATE_REPOS=owner/name"

	// a key that is missing leaves its program waiting and the gate up. The run
	// comes first: the refused push of the last run leaves the daemon's port
	// in TIME_WAIT for a minute, and no daemon binds it again before that.
	keys := filepath.Join(dir, "keys")
	gate := startGate(t, api.URL, dir, repos, "GATE_GIT_DIR="+gitDir, "FORGEJO_SSH="+forgejo, "GATE_SIGNOZ=1", "GATE_PG=1", "GATE_PG_HOST=127.0.0.1")
	gate.up(t)
	gate.waitLine(t, "gate: "+filepath.Join(keys, "signoz")+" is missing or empty: signoz waits for it\n")
	gate.waitLine(t, "gate: "+filepath.Join(keys, "pg")+" is missing or empty: pg waits for it\n")
	if code, body := throughTheGate(t, "GET", "/api/v1/namespaces/x/pods"); code != 200 || gate.ended() {
		t.Errorf("without the keys the gate answers %d %q and ended: %v, want its proxy up and the gate running:\n%s", code, body, gate.ended(), gate.output())
	}
	gate.stop(t)

	// the loop meets an unset variable, a shell exit: it ends, logs the code
	// dash gives (2) and the gate ends with it
	gate = startGate(t, api.URL, dir, repos, "GATE_GIT_DIR="+filepath.Join(dir, "git-unset"))
	gate.waitLine(t, "gate: the fetch loop ended with code 2: the pod starts again\n")
	gate.waitEnded(t)
	if code := gate.cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the gate ended with code %d, want 1:\n%s", code, gate.output())
	}
	gate.stop(t)

	gate = startGate(t, api.URL, dir, repos, "GATE_GIT_DIR="+gitDir, "FORGEJO_SSH="+forgejo)
	gate.up(t)
	mu.Lock()
	seen = nil
	mu.Unlock()

	// kubectl proxy filters the method itself: the stand-in never sees it
	if code, body := throughTheGate(t, "DELETE", "/api/v1/namespaces/x"); code != 403 && code != 405 {
		t.Errorf("DELETE through the gate = %d %q, want 403 or 405", code, body)
	}
	code, body := throughTheGate(t, "GET", "/api/v1/namespaces/x/pods")
	if code != 200 || body != "the stand-in saw GET /api/v1/namespaces/x/pods\n" {
		t.Errorf("GET through the gate = %d %q, want the stand-in's answer", code, body)
	}
	mu.Lock()
	requests := strings.Join(seen, ", ")
	mu.Unlock()
	if requests != "GET /api/v1/namespaces/x/pods" {
		t.Errorf("the stand-in saw %q, want the GET alone", requests)
	}

	if out, err := gitRun(src, "push", "git://127.0.0.1:9418/owner/name", "HEAD:refs/heads/x"); err == nil || !strings.Contains(string(out), "service not enabled") {
		t.Errorf("git push through the gate = %v, %q, want a failure that says service not enabled", err, out)
	}
	clone := filepath.Join(dir, "clone")
	if out, err := gitRun(dir, "clone", "-q", "git://127.0.0.1:9418/owner/name", clone); err != nil {
		t.Fatalf("git clone through the gate: %v\n%s", err, out)
	}
	if got := git(t, clone, "rev-parse", "HEAD"); got != head {
		t.Errorf("the clone's HEAD = %s, want the served commit %s", got, head)
	}

	// the fetch loop meets a refused connection, logs it and goes on
	gate.waitLine(t, "gate: owner/name: fetch failed, the next try is in 60 s\n")
}

// A database takes the migrations in the order of their names. An added one that is older than one of
// the branch it merges into is refused with the rename that fits, whether the branch started before that
// one landed or holds it already. Each directory has an order of its own.
func TestLintRefusesAMigrationOlderThanTheBases(t *testing.T) {
	lint, err := os.ReadFile("../.forgejo/lint.sh")
	if err != nil {
		t.Fatal(err)
	}
	const set, other = "internal/schema/migrations/factoryd/", "internal/schema/migrations/gateway/"
	dir := t.TempDir()
	write(t, dir, map[string]string{".forgejo/lint.sh": string(lint), "tool-versions": "SHFMT=v9.9.8\n", set + "0036_old.sql": "SELECT 1;\n"})
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "checkout", "-q", "-b", "card")
	write(t, dir, map[string]string{set + "20261201120000_card.sql": "SELECT 1;\n", other + "20261101120000_first.sql": "SELECT 1;\n"})
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "card")
	run := func() (string, error) {
		cmd := exec.Command("bash", ".forgejo/lint.sh", "migrations", "main")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(); err != nil || out != "" {
		t.Fatalf("newer than the base's: %q, %v; want no finding", out, err)
	}
	git(t, dir, "checkout", "-q", "main")
	write(t, dir, map[string]string{set + "20261202120000_other.sql": "SELECT 1;\n"})
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "other")
	git(t, dir, "checkout", "-q", "card")
	want := set + "20261201120000_card.sql: this migration is older than " + set + "20261202120000_other.sql, which the branch it merges into holds. " +
		"Rename the file so that its time is newer: <UTC yyyymmddhhmmss>_<slug>.sql\n"
	if out, err := run(); err == nil || out != want {
		t.Errorf("before the branch takes main: %q, %v; want %q", out, err, want)
	}
	git(t, dir, "merge", "-q", "--no-edit", "main")
	if out, err := run(); err == nil || out != want {
		t.Errorf("with main in the branch: %q, %v; want %q", out, err, want)
	}
	git(t, dir, "mv", set+"20261201120000_card.sql", set+"20261203120000_card.sql")
	if out, err := run(); err != nil || out != "" {
		t.Errorf("after the rename: %q, %v; want no finding", out, err)
	}
}

// A stage's card that merges main itself brings main's migration, which may be older than one of the stage.
// Main holds it, so no card renames it. The card's own older one is refused still.
func TestLintTakesAMigrationAsMainHoldsIt(t *testing.T) {
	lint, err := os.ReadFile("../.forgejo/lint.sh")
	if err != nil {
		t.Fatal(err)
	}
	const set = "internal/schema/migrations/factoryd/"
	dir := t.TempDir()
	write(t, dir, map[string]string{".forgejo/lint.sh": string(lint), "tool-versions": "SHFMT=v9.9.8\n"})
	git(t, dir, "init", "-q", "-b", "stage")
	write(t, dir, map[string]string{set + "20261205120000_stage.sql": "SELECT 1;\n"})
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "the stage")
	git(t, dir, "checkout", "-q", "-b", "card")
	write(t, dir, map[string]string{set + "20261201120000_mains.sql": "SELECT 1;\n"})
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "main merged in")
	run := func() (string, error) {
		cmd := exec.Command("bash", ".forgejo/lint.sh", "migrations", "stage")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(); err == nil {
		t.Fatalf("with no main to compare: %q, want the older one refused", out)
	}
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	if out, err := run(); err != nil || out != "" {
		t.Errorf("main's migration: %q, %v; want no finding", out, err)
	}
	write(t, dir, map[string]string{set + "20261202120000_own.sql": "SELECT 1;\n"})
	if out, err := run(); err == nil || !strings.HasPrefix(out, set+"20261202120000_own.sql: this migration is older than ") || strings.Contains(out, "mains.sql:") {
		t.Errorf("the card's own older one: %q, %v; want it alone refused", out, err)
	}
}

// The build of a project's image renders its Dockerfile with the live
// factoryd's program. The build machine gets no login: it reads the base from the layout that the
// pod pulled. crane pushes the image under its key, and signs it by the digest pushed
// and under its name with the key of the projects' images. A key that differs
// from the one asked for builds nothing, and a digest of crane's that is not BuildKit's signs nothing.
func TestAProjectsImageIsBuiltPushedAndSigned(t *testing.T) {
	digest := "sha256:" + strings.Repeat("d", 64)
	base := "sha256:" + strings.Repeat("b", 64)
	named := "git.aisoftwarefactory.world/sf/sandbox-base@" + base
	built := `factoryd image key -file DIR/tmp/images.yaml -name web -base ` + base + `
factoryd image render -file DIR/tmp/images.yaml -name web -base ` + named + ` -out DIR/tmp/img
new bearer
` + bearerLogin + `: crane pull --insecure --format=oci store.internal:3000/sf/sandbox-base@` + base + ` WORK/base
no login: buildctl --tlsdir /tls --tlsservername buildkitd build --progress=plain --frontend dockerfile.v0 --local context=DIR/tmp/img --local dockerfile=DIR/tmp/img --opt build-arg:SOURCE_DATE_EPOCH=0 --opt attest:provenance=mode=min --metadata-file DIR/tmp/built.json --oci-layout base=WORK/base --opt context:` + named + `=oci-layout://base@` + base + ` --output type=oci,dest=WORK/image,tar=false,rewrite-timestamp=true
new bearer
` + bearerLogin + `: crane push --insecure WORK/image store.internal:3000/sf/sandbox-demo.web:k-1
`
	for name, tc := range map[string]struct{ store, key, pushed, calls, says string }{
		"the key asked for":      {"git.aisoftwarefactory.world", "k-1", digest, built + "cosign run-token sign --yes --key hashivault://project-images --signing-config DIR/tmp/signing-config.json -a image=sf/sandbox-demo.web git.aisoftwarefactory.world/sf/sandbox-demo.web@" + digest + "\n", ""},
		"another digest pushed":  {"git.aisoftwarefactory.world", "k-1", base, built, "BuildKit built " + digest + ", and crane pushed store.internal:3000/sf/sandbox-demo.web@" + base + ". The image changed on its way to the store, so this job signs nothing. Run the job again. A second failure means a fault in buildctl or crane: compare their lines in upstream-files.txt with those of the last green run.\n"},
		"another key":            {"git.aisoftwarefactory.world", "k-2", digest, "factoryd image key -file DIR/tmp/images.yaml -name web -base " + base + "\n", "the build key is k-1, factoryd asked for k-2\n"},
		"a base of another host": {"store.example", "k-1", digest, "", "the base is not the sandbox base image of the factory\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for path, body := range map[string]string{
				"factoryd/factoryd": `echo "factoryd $*" >>"$DIR/calls"; [ "$2" != key ] || echo k-1`,
				"bin/buildctl": loginOf + `echo "$login: buildctl $*" >>"$DIR/calls"
printf '{\n  "containerimage.digest": "` + digest + `"\n}\n' >"$DIR/tmp/built.json"`,
				"bin/crane":     loginOf + `echo "$login: crane $*" >>"$DIR/calls"; [ "$1" = pull ] || echo "${4%:*}@$PUSHED"`,
				"bin/curl":      storeToken,
				"bin/sha256sum": `cat >/dev/null`,
			} {
				write(t, dir, map[string]string{path: "#!/bin/bash\n" + body + "\n"})
				if err := os.Chmod(filepath.Join(dir, path), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write(t, dir, map[string]string{"tmp/f": "", "workspace/f": "", "logins/vault-token": "run-token\n", "logins/config.json": storeLogin,
				"work/upstream-files.txt": "cosign v1 cosign-linux https://example.invalid/cosign " + strings.Repeat("e", 64) + "\n"})
			says := ""
			for _, step := range []string{"render", "build and push", "sign"} {
				script := strings.NewReplacer("/tmp/", dir+"/tmp/", "/var/run/factoryd/", dir+"/factoryd/", "/workspace", dir+"/workspace").Replace(jobStep(t, "project-image.yml", "project-image", step))
				cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
				cmd.Dir = filepath.Join(dir, "work")
				cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "DIR="+dir, "PROJECT=demo", "IMAGE=web", "FILE=eA==", "BASE="+tc.store+"/sf/sandbox-base@"+base, "KEY="+tc.key,
					"BUILDKIT_TLS_DIR=/tls", "BUILDKIT_TLS_SERVERNAME=buildkitd", "DOCKER_CONFIG="+dir+"/logins", "FORGEJO_SERVER_URL=http://forge",
					"REGISTRY=store.internal:3000", "PUSHED="+tc.pushed)
				if out, err := cmd.CombinedOutput(); err != nil {
					if says = string(out); says == "" {
						says = err.Error()
					}
					break
				}
			}
			if says != tc.says {
				t.Errorf("the job ends with %q, want %q", says, tc.says)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil && tc.calls != "" {
				t.Fatal(err)
			}
			if got := strings.ReplaceAll(regexp.MustCompile(regexp.QuoteMeta(dir)+`/workspace/tmp\.\w+`).ReplaceAllString(string(raw), "WORK"), dir, "DIR"); got != tc.calls {
				t.Errorf("the calls\n%s\nwant\n%s", got, tc.calls)
			}
		})
	}
}
