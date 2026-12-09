package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
		"upstream-images.txt": "# no image\n",
		"upstream-files.txt":  opencodeLine,
		"Dockerfile":          "", "Dockerfile.runner": "",
		"Dockerfile.sandbox": "ARG OPENCODE_VERSION=v1.19.5\n" +
			"ADD --checksum=sha256:588310a336fa3b9df36b3f0225b26f679d453efaad0cf3d66c3651ef3ec1647a https://git.aisoftwarefactory.world/api/packages/upstream/generic/opencode/${OPENCODE_VERSION}/opencode-linux-x64.tar.gz /opencode.tar.gz\n",
		"go.mod":                            "module m\n\ngo 1.26.0\n\nrequire golang.org/x/vuln v1.9.0 // indirect\n",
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

// moving is a go and npm that move govulncheck's module and the plugin's
// lockfile, and record each call.
func moving(dir string, calls *[]string) func(ctx context.Context, at, name string, args ...string) error {
	return func(ctx context.Context, at, name string, args ...string) error {
		*calls = append(*calls, strings.TrimPrefix(at, dir)+": "+name+" "+strings.Join(args, " "))
		switch name {
		case "go":
			return os.WriteFile(filepath.Join(at, "go.mod"), []byte("module m\n\ngo 1.26.0\n\nrequire golang.org/x/vuln v1.10.0 // indirect\n"), 0o644)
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

// apply with no unit writes every move, has go move govulncheck's module
// and npm the lockfile of the moved plugin, and prints the pull request's
// text.
func TestApplyWritesEveryMoveAndPrintsTheText(t *testing.T) {
	dir := repo(t)
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"apply"}, nil, opencodeWeb(), moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if want := []string{": go get -tool golang.org/x/vuln/cmd/govulncheck@latest", "/opencode-plugin: npm install --package-lock-only --ignore-scripts --no-audit --no-fund"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	if read(t, dir, "opencode-plugin/package-lock.json") != "locked 1.19.6\n" || !strings.Contains(read(t, dir, "Dockerfile.sandbox"), "ARG OPENCODE_VERSION=v1.19.6\n") ||
		!strings.Contains(read(t, dir, "upstream-files.txt"), "opencode v1.19.6 ") {
		t.Errorf("the files do not hold the move")
	}
	for _, line := range []string{"- opencode v1.19.5 → v1.19.6\n", "- golang.org/x/vuln v1.9.0 → v1.10.0, govulncheck's module\n"} {
		if !strings.Contains(stdout.String(), line) {
			t.Errorf("the text lacks %q:\n%s", line, stdout.String())
		}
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
	want := `{"from":"v1.19.5","name":"opencode v1.19.5","to":"v1.19.6"}` + "\n" + `{"from":"v1.9.0","name":"govulncheck","to":"v1.10.0"}` + "\n"
	if stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(stderr.String(), "- opencode v1.19.5 → v1.19.6\n") {
		t.Errorf("stderr %q: want the report", stderr.String())
	}
}

// apply of one unit runs no go step unless that unit is govulncheck's
// module: the opencode line moves alone, with its plugin's lockfile.
func TestApplyOfOneUnitLeavesGovulncheck(t *testing.T) {
	dir := repo(t)
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"apply", "opencode v1.19.5"}, nil, opencodeWeb(), moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if want := []string{"/opencode-plugin: npm install --package-lock-only --ignore-scripts --no-audit --no-fund"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	if !strings.Contains(read(t, dir, "go.mod"), "golang.org/x/vuln v1.9.0") || strings.Contains(stdout.String(), "govulncheck") {
		t.Errorf("govulncheck moved: %s", stdout.String())
	}
}

// A go or npm step that fails is named in the text; the move stands.
func TestAFailedGoStepIsNamedAndTheMoveStands(t *testing.T) {
	dir := repo(t)
	w := &bump.Web{Client: &http.Client{Transport: web{
		"https://api.github.com/repos/anomalyco/opencode/releases?per_page=100": `[{"tag_name":"v1.19.5"}]`,
	}}}
	cmd := func(ctx context.Context, at, name string, args ...string) error {
		return errors.New("go get -tool golang.org/x/vuln/cmd/govulncheck@latest: exit status 1: proxy.golang.org: no such host")
	}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"apply"}, nil, w, cmd, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Not resolved, kept as they were:\n- go get -tool golang.org/x/vuln/cmd/govulncheck@latest: exit status 1: proxy.golang.org: no such host\n") {
		t.Errorf("text %q", stdout.String())
	}
}

// A call that names neither list nor apply, or a list with a unit, is
// refused with the usage.
func TestAWrongCallShowsTheUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"bump"}, {"list", "go"}} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), repo(t), args, nil, opencodeWeb(), nil, &stdout, &stderr); code != 2 || !strings.HasPrefix(stderr.String(), "usage: ") {
			t.Errorf("%q: exit %d, %q", args, code, stderr.String())
		}
	}
}

// The go group's line names the Go standard library, which its toolchain
// moves, and another group's names no package.
func TestListLineNamesTheGoGroupsPackage(t *testing.T) {
	for _, tc := range []struct {
		m    bump.Move
		want string
	}{
		{bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}, `{"from":"1.26.10","name":"go","packages":[{"ecosystem":"Go","name":"stdlib"}],"to":"1.26.11"}`},
		{bump.Move{Group: "opencode v1.19.5", From: "v1.19.5", To: "v1.19.6"}, `{"from":"v1.19.5","name":"opencode v1.19.5","to":"v1.19.6"}`},
		{bump.Move{Group: bump.PluginNPMGroup, From: "cross-spawn 7.0.6", To: "cross-spawn 7.1.1"}, `{"from":"cross-spawn 7.0.6","name":"plugin-npm","packages":[{"ecosystem":"npm","name":"cross-spawn"},{"ecosystem":"npm","name":"effect"},{"ecosystem":"npm","name":"toml"},{"ecosystem":"npm","name":"zod"}],"to":"cross-spawn 7.1.1"}`},
	} {
		if b, _ := json.Marshal(listLine(tc.m)); string(b) != tc.want {
			t.Errorf("listLine(%v) = %s, want %s", tc.m, b, tc.want)
		}
	}
}
