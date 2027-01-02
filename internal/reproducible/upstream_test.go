package reproducible

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
)

const store = "git.aisoftwarefactory.world/upstream/"

// upstreamRef is a line's reference: a name Forgejo's registry takes
// (its imageNamePattern) under a registry host, a tag, a digest.
var fileRef = regexp.MustCompile(`^https://[^\s@]+/[^/\s@]+@sha256:[0-9a-f]{64}$`)

var upstreamRef = regexp.MustCompile(`^([a-z0-9]+([._-][a-z0-9]+)*\.[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)+):([A-Za-z0-9_][A-Za-z0-9._-]{0,114})@sha256:[0-9a-f]{64}$`)

// Every line pins one image by its digest under its registry's full name, not a short name. The copy's
// tag adds 13 characters to the line's, within the 128 a tag may have.
func TestUpstreamImagesPinEachImageByDigest(t *testing.T) {
	lines := pins.Images()
	if len(lines) == 0 {
		t.Fatal("upstream-images.txt lists no image")
	}
	seen := map[string]bool{}
	for i, l := range lines {
		if l.Kind == "onto" && !slices.ContainsFunc(lines[:i], func(b pins.Image) bool { return strings.HasPrefix(b.Ref, l.Onto+"@") && b.Kind != "bootstrap" }) {
			t.Errorf("upstream-images.txt: %s goes onto %s, which no image line before it names", l.Ref, l.Onto)
		}
		if strings.HasPrefix(l.Ref, "https://") {
			if !fileRef.MatchString(l.Ref) || (l.Kind != "helm" && l.Kind != "onto") {
				t.Errorf("upstream-images.txt: %q %s is not an https URL@sha256:<64 hex> of a file and what the store makes of it", l.Ref, l.Kind)
			}
		} else if !upstreamRef.MatchString(l.Ref) || (l.Kind != "" && l.Kind != "bootstrap") {
			t.Errorf("upstream-images.txt: %q %s is not registry/path:tag@sha256:<64 hex>", l.Ref, l.Kind)
		}
		image, _, _ := strings.Cut(l.Ref, "@")
		if seen[image] {
			t.Errorf("upstream-images.txt: %s twice: one digest per tag", image)
		}
		seen[image] = true
	}
}

var fromLine = regexp.MustCompile(`^FROM\s+(\S+)`)

// Every Dockerfile of the repository is one the weekly update moves, and every image a
// Dockerfile builds on and main CI's buildkitd come from the store by a line of
// upstream-images.txt. No build reaches an upstream registry, and a pull request's build neither.
func TestOutsideImagesComeFromTheStore(t *testing.T) {
	listed := map[string]bool{}
	for _, l := range pins.Images() {
		if l.Kind != "bootstrap" {
			listed[l.Ref] = true
		}
	}
	out, err := exec.Command("git", "-C", filepath.Join("..", ".."), "ls-files", ":(glob)Dockerfile*", ":(glob)**/Dockerfile*", ":(exclude,glob)**/testdata/**").Output()
	if err != nil {
		t.Fatal(err)
	}
	if tracked := strings.Fields(string(out)); !reflect.DeepEqual(slices.Sorted(slices.Values(tracked)), slices.Sorted(slices.Values(bump.Dockerfiles))) {
		t.Errorf("the repository's Dockerfiles are %v and the weekly update's (bump.Dockerfiles in internal/bump/bump.go) %v: a Dockerfile outside it keeps its pins as they were", tracked, bump.Dockerfiles)
	}
	for _, file := range bump.Dockerfiles {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			froms := 0
			stages := map[string]bool{"scratch": true}
			upstreamArg := ""
			for _, line := range logicalLines(string(raw)) {
				if v, ok := strings.CutPrefix(line, "ARG UPSTREAM="); ok && froms == 0 {
					upstreamArg = v
				}
				m := fromLine.FindStringSubmatch(line)
				if m == nil {
					continue
				}
				froms++
				if fields := strings.Fields(line); len(fields) == 4 && strings.EqualFold(fields[2], "AS") {
					stages[fields[3]] = true
				}
				if stages[m[1]] {
					continue
				}
				ref, ok := strings.CutPrefix(m[1], "${UPSTREAM}")
				if !ok || !listed[ref] {
					t.Errorf("%s: FROM %s: want ${UPSTREAM} and a line of upstream-images.txt not marked bootstrap", file, m[1])
				}
			}
			if upstreamArg != store {
				t.Errorf("%s: ARG UPSTREAM=%q before the first FROM, want %q", file, upstreamArg, store)
			}
		})
	}
	ci, err := os.ReadFile(filepath.Join("..", "..", ".forgejo", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Needs any `yaml:"needs"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(ci, &workflow); err != nil {
		t.Fatal(err)
	}
	// scripts/bootstrap-images reads the buildkitd pin from the list as it
	// runs: one moby/buildkit line to read
	buildkitLines := 0
	for ref := range listed {
		if strings.HasPrefix(ref, "docker.io/moby/buildkit:") {
			buildkitLines++
		}
	}
	if buildkitLines != 1 {
		t.Errorf("upstream-images.txt: %d moby/buildkit lines, want 1", buildkitLines)
	}
	if needs := workflow.Jobs["check"].Needs; needs != "current" {
		t.Errorf("ci.yml: the check job needs %v, want current, which waits for the store", needs)
	}
	// main's run waits until the store holds what each Dockerfile reads
	waits := regexp.MustCompile(`\.forgejo/store-holds\.sh (.*)`).FindSubmatch(ci)
	if waits == nil {
		t.Fatal("ci.yml: no step waits for the store")
	}
	if got := strings.Fields(string(waits[1])); !reflect.DeepEqual(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(bump.Dockerfiles))) {
		t.Errorf("ci.yml waits for what %v read, want every Dockerfile: %v", got, bump.Dockerfiles)
	}
	pr, err := os.ReadFile(filepath.Join("..", "..", ".forgejo", "workflows", "pr.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(pr), "UPSTREAM=") {
		t.Error("pr.yml overrides UPSTREAM: a pull request's build takes the outside images from their upstreams")
	}
	_, imageBuild, _ := strings.Cut(string(pr), "\n  image-build:\n")
	// The two steps of image-build that call buildctl each give it a new, empty folder, and the job names no
	// token and no file of a login.
	if got := regexp.MustCompile(`.*(DOCKER_CONFIG|config\.json|FORGEJO_TOKEN|GITHUB_TOKEN|github\.token|secrets\.|"auths"|auth login).*`).FindAllString(imageBuild, -1); !reflect.DeepEqual(got, []string{
		"          export DOCKER_CONFIG=$(mktemp -d)", "          export DOCKER_CONFIG=$(mktemp -d)"}) {
		t.Errorf("image-build of pr.yml can give buildctl a store login:\n%s", strings.Join(got, "\n"))
	}
	// its one checkout is the build context, which the build machine can read, so it leaves the job's token out of .git/config
	if strings.Count(imageBuild, "actions/checkout") != 1 ||
		!strings.Contains(imageBuild, "      - uses: actions/checkout@v4\n        with:\n          persist-credentials: false\n      - name:") {
		t.Error("image-build of pr.yml: the checkout keeps the job's token in the build context")
	}
}

// The copy reads the store before the upstream. A line the store holds costs no upstream call, so a main
// push passes while an upstream is down, and a missing line is copied by its digest under a tag no other digest takes.
func TestUpstreamCopyCopiesWhatTheStoreLacks(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "list")
	const (
		a   = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		b   = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		c   = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		old = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
		s   = "git.aisoftwarefactory.world/upstream/"
	)
	body := "# a comment\n\n" +
		"docker.io/library/debian:bookworm-slim@" + a + "\n" +
		"ghcr.io/fluxcd/source-controller:v1.9.5@" + b + " bootstrap\n" +
		"code.forgejo.org/forgejo/runner:12.7.3@" + c + "\n"
	if err := os.WriteFile(list, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	crane := "#!/bin/sh\necho \"$*\" >> " + log + "\n" +
		"case \"$*\" in\n" +
		"\"manifest " + s + "docker.io/library/debian@" + a + "\") exit 0 ;;\n" +
		"\"digest " + s + "docker.io/library/debian:bookworm-slim\") echo " + a + " ;;\n" +
		"\"digest " + s + "ghcr.io/fluxcd/source-controller:v1.9.5\") echo " + old + " ;;\n" +
		"manifest*|digest*) exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "crane"), []byte(crane), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", "scripts", "upstream-copy"), list)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("upstream-copy: %v: %s", err, out)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := "manifest " + s + "docker.io/library/debian@" + a + "\n" +
		"digest " + s + "docker.io/library/debian:bookworm-slim\n" +
		"manifest " + s + "ghcr.io/fluxcd/source-controller@" + b + "\n" +
		"copy ghcr.io/fluxcd/source-controller@" + b + " " + s + "ghcr.io/fluxcd/source-controller:v1.9.5-bbbbbbbbbbbb\n" +
		"digest " + s + "ghcr.io/fluxcd/source-controller:v1.9.5\n" +
		"tag " + s + "ghcr.io/fluxcd/source-controller@" + b + " v1.9.5\n" +
		"manifest " + s + "code.forgejo.org/forgejo/runner@" + c + "\n" +
		"copy code.forgejo.org/forgejo/runner@" + c + " " + s + "code.forgejo.org/forgejo/runner:12.7.3-cccccccccccc\n" +
		"digest " + s + "code.forgejo.org/forgejo/runner:12.7.3\n" +
		"tag " + s + "code.forgejo.org/forgejo/runner@" + c + " 12.7.3\n"
	if string(got) != want {
		t.Errorf("crane calls:\n%s\nwant:\n%s", got, want)
	}
	if err := os.WriteFile(list, []byte("docker.io/library/debian:bookworm-slim\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(filepath.Join("..", "..", "scripts", "upstream-copy"), list).CombinedOutput(); err == nil || !strings.Contains(string(out), "want name:tag@sha256:<digest>") {
		t.Errorf("upstream-copy on a line without a digest: %v: %s, want a refusal", err, out)
	}
}

// Flux installs a chart by its version alone, so a chart that the store holds
// under a line's name must be the line's bytes. A pull request can fill a
// version first: the store then holds other bytes, and the line fails.
func TestUpstreamCopyRefusesAnotherChartUnderTheSameVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte("#!/bin/sh\nprintf 'the chart'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(line string) (string, error) {
		list := filepath.Join(dir, "list")
		if err := os.WriteFile(list, []byte(line+" helm\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(filepath.Join("..", "..", "scripts", "upstream-copy"), list)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "REGISTRY_USER=u", "REGISTRY_PASSWORD=p")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	const (
		url = "https://charts.example/signoz-0.151.0.tgz@sha256:"
		// printf 'the chart' | sha256sum
		held = "34b4feaa1c0b1b0a454fc14939000646a1118cce9d4136e962d80a0743f0ae0e"
	)
	if out, err := run(url + held); err != nil || out != "" {
		t.Errorf("the line whose bytes the store holds: %v, %q, want silence", err, out)
	}
	if out, err := run(url + strings.Repeat("a", 64)); err == nil || !strings.Contains(out, "the store holds sha256 "+held+" of signoz-0.151.0.tgz") {
		t.Errorf("a line of other bytes: %v, %q, want a refusal that names what the store holds", err, out)
	}
}
