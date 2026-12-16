package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
)

type web map[string]string

func (w web) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := w[r.URL.String()]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

const opencodeLine = "opencode v1.19.5 opencode-linux-x64.tar.gz https://github.com/anomalyco/opencode/releases/download/v1.19.5/opencode-linux-x64.tar.gz 588310a336fa3b9df36b3f0225b26f679d453efaad0cf3d66c3651ef3ec1647a\n"

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"upstream-images.txt": "# no image\n", "upstream-files.txt": opencodeLine,
		"Dockerfile": "", "Dockerfile.runner": "", "cmd/fake-provider/Dockerfile": "",
		"Dockerfile.sandbox": "ARG OPENCODE_VERSION=v1.19.5\n" +
			"ADD --checksum=sha256:588310a336fa3b9df36b3f0225b26f679d453efaad0cf3d66c3651ef3ec1647a https://git.aisoftwarefactory.world/api/packages/upstream/generic/opencode/${OPENCODE_VERSION}/opencode-linux-x64.tar.gz /opencode.tar.gz\n",
		"go.mod":                            "module m\n\ngo 1.26.0\n",
		"go.sum":                            "",
		"opencode-plugin/package.json":      `{"dependencies": {"@opencode-ai/plugin": "1.19.5"}}` + "\n",
		"opencode-plugin/package-lock.json": "{\"packages\":{}}\n",
	}
	for p, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// opencodeWeb is the outside world where opencode has a newer release.
func opencodeWeb() *bump.Web {
	return &bump.Web{Client: &http.Client{Transport: web{
		"https://api.github.com/repos/anomalyco/opencode/releases?per_page=100":                     `[{"tag_name":"v1.19.6"},{"tag_name":"v1.19.5"}]`,
		"https://github.com/anomalyco/opencode/releases/download/v1.19.6/opencode-linux-x64.tar.gz": "opencode v1.19.6\n",
	}}}
}

// moving is an npm that moves the plugin's lockfile, and records each call.
func moving(dir string, calls *[]string) func(ctx context.Context, at, name string, args ...string) error {
	return func(ctx context.Context, at, name string, args ...string) error {
		*calls = append(*calls, strings.TrimPrefix(at, dir)+": "+name+" "+strings.Join(args, " "))
		switch name {
		case "npm":
			return os.WriteFile(filepath.Join(at, "package-lock.json"), []byte("locked 1.19.6\n"), 0o644)
		}
		return nil
	}
}

func read(t *testing.T, dir, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// apply with no unit writes every move, has npm move the lockfile of the
// moved plugin, and prints the pull request's text.
func TestApplyWritesEveryMoveAndPrintsTheText(t *testing.T) {
	dir := repo(t)
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"apply"}, nil, opencodeWeb(), moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if want := []string{"/opencode-plugin: npm install --package-lock-only --ignore-scripts --no-audit --no-fund"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	if read(t, dir, "opencode-plugin/package-lock.json") != "locked 1.19.6\n" || !strings.Contains(read(t, dir, "Dockerfile.sandbox"), "ARG OPENCODE_VERSION=v1.19.6\n") ||
		!strings.Contains(read(t, dir, "upstream-files.txt"), "opencode v1.19.6 ") {
		t.Errorf("the files do not hold the move")
	}
	if line := "- opencode v1.19.5 → v1.19.6\n"; !strings.Contains(stdout.String(), line) {
		t.Errorf("the text lacks %q:\n%s", line, stdout.String())
	}
}

// list prints each unit that moves as one JSON line, and its report goes
// to stderr.
func TestListPrintsEachUnitAsAJSONLine(t *testing.T) {
	dir := repo(t)
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"list"}, nil, opencodeWeb(), moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := `{"from":"v1.19.5","name":"opencode v1.19.5","to":"v1.19.6"}` + "\n"
	if stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(stderr.String(), "- opencode v1.19.5 → v1.19.6\n") {
		t.Errorf("stderr %q: want the report", stderr.String())
	}
}

// A family of go.mod's libraries is one unit, which the run tries alone
// when the combined pull request fails: list prints it with its modules,
// and apply of it moves it alone and has go mod tidy write go.sum.
func TestALibraryFamilyIsOneUnit(t *testing.T) {
	dir := repo(t)
	mod := func(pgx, otel string) string {
		return "module m\n\ngo 1.26.0\n\nrequire (\n\tgithub.com/jackc/pgx/v5 " + pgx + "\n\tgo.opentelemetry.io/otel " + otel + "\n)\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod("v5.11.0", "v1.47.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &bump.Web{Client: &http.Client{Transport: web{
		"https://proxy.golang.org/github.com/jackc/pgx/v5/@v/list":  "v5.11.0\nv5.12.0\n",
		"https://proxy.golang.org/go.opentelemetry.io/otel/@v/list": "v1.47.0\nv1.48.0\n",
	}}}
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"list"}, nil, w, moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := `{"from":"v5.11.0","name":"github.com/jackc/pgx","packages":[{"ecosystem":"Go","name":"github.com/jackc/pgx/v5"}],"to":"v5.12.0"}` + "\n" +
		`{"from":"v1.47.0","name":"go.opentelemetry.io","packages":[{"ecosystem":"Go","name":"go.opentelemetry.io/otel"}],"to":"v1.48.0"}` + "\n"
	if stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod("v5.11.0", "v1.47.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	calls, stdout = nil, bytes.Buffer{}
	if code := run(context.Background(), dir, []string{"apply", "github.com/jackc/pgx"}, nil, w, moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if got := read(t, dir, "go.mod"); got != mod("v5.12.0", "v1.47.0") {
		t.Errorf("go.mod\n%s\nwant pgx moved alone", got)
	}
	if want := []string{": go mod tidy"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}
