package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
		"Dockerfile": "", "Dockerfile.runner": "", "cmd/fake-provider/Dockerfile": "", "Dockerfile.gate": "",
		"Dockerfile.sandbox": "ARG OPENCODE_VERSION=v1.19.5\n" +
			"ADD --checksum=sha256:588310a336fa3b9df36b3f0225b26f679d453efaad0cf3d66c3651ef3ec1647a https://git.aisoftwarefactory.world/api/packages/upstream/generic/opencode/${OPENCODE_VERSION}/opencode-linux-x64.tar.gz /opencode.tar.gz\n",
		"go.mod":                            "module m\n\ngo 1.26.0\n",
		"go.sum":                            "",
		".forgejo/layers/go.mod":            "module layers\n\ngo 1.26.0\n",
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

// opencodeUnread is opencode's line of the list in a world that answers 404
// for its releases.
const opencodeUnread = `{"failed":"opencode v1.19.5: GET https://api.github.com/repos/anomalyco/opencode/releases?per_page=100: 404 Not Found ","from":"v1.19.5","name":"opencode v1.19.5"}` + "\n"

// opencodeWeb is the outside world where opencode has a newer release.
func opencodeWeb() *bump.Web {
	return &bump.Web{Client: &http.Client{Transport: web{
		"https://api.github.com/repos/anomalyco/opencode/releases?per_page=100":                     `[{"tag_name":"v1.19.6"},{"tag_name":"v1.19.5"}]`,
		"https://github.com/anomalyco/opencode/releases/download/v1.19.6/opencode-linux-x64.tar.gz": "opencode v1.19.6\n",
		"https://registry.npmjs.org/@opencode-ai/plugin":                                            `{"time":{"1.19.5":"2026-11-01T10:00:00Z","1.19.6":"` + pluginAt + `"}}`,
	}}}
}

// pluginAt is when the plugin's new version came to the npm registry.
const pluginAt = "2026-11-02T10:00:00.500Z"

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
	if code := run(context.Background(), dir, []string{"apply"}, false, nil, bump.Known{}, opencodeWeb(), moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "/opencode-plugin: npm install --package-lock-only --ignore-scripts --no-audit --no-fund --before=") {
		t.Errorf("calls %q, want npm alone", calls)
	}
	if read(t, dir, "opencode-plugin/package-lock.json") != "locked 1.19.6\n" || !strings.Contains(read(t, dir, "Dockerfile.sandbox"), "ARG OPENCODE_VERSION=v1.19.6\n") ||
		!strings.Contains(read(t, dir, "upstream-files.txt"), "opencode v1.19.6 ") {
		t.Errorf("the files do not hold the move")
	}
	if line := "- opencode v1.19.5 → v1.19.6\n"; !strings.Contains(stdout.String(), line) {
		t.Errorf("the text lacks %q:\n%s", line, stdout.String())
	}
}

// npm picks no version by itself that is younger than 3 days, or than an hour
// after the plugin's new version where that is younger: npm refuses a version
// published after --before. A registry that names no time moves nothing.
func TestNpmPicksNoYoungVersion(t *testing.T) {
	const day = 24 * time.Hour
	for name, tc := range map[string]struct{ ago, before time.Duration }{
		"the plugin is a month old": {30 * day, 3 * day},
		"the plugin is a day old":   {day, day - time.Hour},
		"the registry has no time":  {},
	} {
		t.Run(name, func(t *testing.T) {
			dir, now := repo(t), time.Now()
			w := opencodeWeb()
			at := now.Add(-tc.ago).UTC().Format(time.RFC3339)
			times := `{"time":{"1.19.6":"` + at + `"}}`
			if tc.ago == 0 {
				times = `{"time":{}}`
			}
			w.Client.Transport.(web)["https://registry.npmjs.org/@opencode-ai/plugin"] = times
			var calls []string
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), dir, []string{"apply"}, false, nil, bump.Known{}, w, moving(dir, &calls), &stdout, &stderr)
			if tc.ago == 0 {
				if code != 1 || len(calls) != 0 || !strings.Contains(stderr.String(), "no time of version 1.19.6") {
					t.Fatalf("exit %d, calls %q: %s", code, calls, stderr.String())
				}
				return
			}
			_, stamp, _ := strings.Cut(calls[0], "--before=")
			got, err := time.Parse(time.RFC3339, stamp)
			if d := now.Sub(got) - tc.before; code != 0 || err != nil || d < -time.Minute || d > time.Minute {
				t.Fatalf("exit %d, --before=%s, %v; want %s ago", code, stamp, err, tc.before)
			}
		})
	}
}

// list prints each unit that moves as one JSON line, and its report goes
// to stderr.
func TestListPrintsEachUnitAsAJSONLine(t *testing.T) {
	dir := repo(t)
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"list"}, false, nil, bump.Known{}, opencodeWeb(), moving(dir, &calls), &stdout, &stderr); code != 0 {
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

// With the versions the finder saw, list names the pins of the newest version
// and of main's, and the newest version that is old enough. Given those pins,
// apply moves the unit to that version.
func TestListAndApplyTakeTheVersionsTheFinderSaw(t *testing.T) {
	const url = "https://github.com/anomalyco/opencode/releases/download/%[1]s/opencode-linux-x64.tar.gz"
	pin := func(v, sum string) string { return fmt.Sprintf("opencode %[1]s "+url+"@sha256:%[2]s", v, sum) }
	sum := func(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }
	world := &bump.Web{Client: &http.Client{Transport: web{
		"https://api.github.com/repos/anomalyco/opencode/releases?per_page=100": `[{"tag_name":"v1.19.7"},{"tag_name":"v1.19.6"},{"tag_name":"v1.19.5"}]`,
		fmt.Sprintf(url, "v1.19.6"): "six", fmt.Sprintf(url, "v1.19.7"): "seven",
		"https://registry.npmjs.org/@opencode-ai/plugin": `{"time":{"1.19.6":"` + pluginAt + `","1.19.7":"` + pluginAt + `"}}`,
	}}}
	main, old := pin("v1.19.5", strings.Fields(opencodeLine)[4]), pin("v1.19.6", sum("six"))
	const unit = "opencode v1.19.5"
	dir := repo(t)
	var calls []string
	var stdout, stderr bytes.Buffer
	seen := bump.Known{Seen: map[string][]bump.Seen{unit: {{To: "v1.19.6", Pins: old, Old: true}, {To: "v1.19.5", Pins: main, Old: true}}}}
	if code := run(context.Background(), dir, []string{"list"}, false, nil, seen, world, moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := fmt.Sprintf(`{"aged":{"pins":%q,"to":"v1.19.6"},"from":"v1.19.5","main":%q,"name":%q,"pins":%q,"to":"v1.19.7"}`+"\n", old, main, unit, pin("v1.19.7", sum("seven")))
	if stdout.String() != want {
		t.Errorf("list printed %s, want %s", stdout.String(), want)
	}
	dir = repo(t)
	if code := run(context.Background(), dir, []string{"apply", unit}, false, nil, bump.Known{Pins: map[string]string{unit: old}}, world, moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(read(t, dir, "upstream-files.txt"), "opencode v1.19.6 ") || !strings.Contains(read(t, dir, "opencode-plugin/package.json"), `"1.19.6"`) {
		t.Errorf("the files hold %s and %s, want 1.19.6", read(t, dir, "upstream-files.txt"), read(t, dir, "opencode-plugin/package.json"))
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
	if code := run(context.Background(), dir, []string{"list"}, false, nil, bump.Known{}, w, moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	// this world serves no releases of opencode: its unit is named as one
	// whose lookup failed, with no version to move to
	want := `{"from":"v5.11.0","name":"github.com/jackc/pgx","packages":[{"ecosystem":"Go","name":"github.com/jackc/pgx/v5"}],"to":"v5.12.0"}` + "\n" +
		`{"from":"v1.47.0","name":"go.opentelemetry.io","packages":[{"ecosystem":"Go","name":"go.opentelemetry.io/otel"}],"to":"v1.48.0"}` + "\n" + opencodeUnread
	if stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod("v5.11.0", "v1.47.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	calls, stdout = nil, bytes.Buffer{}
	if code := run(context.Background(), dir, []string{"apply", "github.com/jackc/pgx"}, false, nil, bump.Known{}, w, moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if got := read(t, dir, "go.mod"); got != mod("v5.12.0", "v1.47.0") {
		t.Errorf("go.mod\n%s\nwant pgx moved alone", got)
	}
	if want := []string{": go mod tidy"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

// A family whose go mod tidy fails is no unit: list prints it with failed,
// the tidy's error, and apply leaves go.mod and go.sum as they were and
// names it in the text.
func TestAFamilyWhoseTidyFailsStaysAndIsNamed(t *testing.T) {
	dir := repo(t)
	mod := "module m\n\ngo 1.26.0\n\nrequire golang.org/x/net v0.63.0\n"
	for p, s := range map[string]string{"go.mod": mod, "go.sum": "main's go.sum\n"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w := &bump.Web{Client: &http.Client{Transport: web{"https://proxy.golang.org/golang.org/x/net/@v/list": "v0.63.0\nv0.65.0\n"}}}
	failing := func(ctx context.Context, at, name string, args ...string) error {
		if err := os.WriteFile(filepath.Join(at, "go.sum"), []byte("half a go.sum\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return errors.New("go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving")
	}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"list"}, false, nil, bump.Known{}, w, failing, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := opencodeUnread + `{"failed":"go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving","from":"v0.63.0","name":"golang.org/x/net","packages":[{"ecosystem":"Go","name":"golang.org/x/net"}],"to":"v0.65.0"}` + "\n"
	if stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	stdout.Reset()
	if code := run(context.Background(), dir, []string{"apply", "golang.org/x/net"}, false, nil, bump.Known{}, w, failing, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if read(t, dir, "go.mod") != mod || read(t, dir, "go.sum") != "main's go.sum\n" {
		t.Errorf("go.mod\n%s\ngo.sum\n%s\nwant both as they were", read(t, dir, "go.mod"), read(t, dir, "go.sum"))
	}
	line := "Not resolved, kept as they were:\n- golang.org/x/net v0.63.0 → v0.65.0: go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving\n"
	if !strings.Contains(stdout.String(), line) || strings.Contains(stdout.String(), "Moved:") {
		t.Errorf("text %q: want no move and %q", stdout.String(), line)
	}
}

// The update pod reaches every host that a line of upstream-files.txt
// downloads from, but for a held line, which the update never moves: the
// bump asks a line's host for the new file's hash.
func TestTheUpdateFileAdmitsTheHostsOfTheFilesList(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "factory", "update.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := policy.ParseUpdateFile(raw)
	list, err := os.ReadFile(filepath.Join("..", "..", "upstream-files.txt"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := pins.ParseFiles(string(list))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range files {
		if line.Rule == pins.RuleHold {
			continue
		}
		u, err := url.Parse(line.URL)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(f.Egress, func(h string) bool { ok, _ := filepath.Match(h, u.Host); return ok }) {
			t.Errorf("upstream-files.txt downloads %s from %s, and factory/update.yaml's egress does not admit that host", line.Package, u.Host)
		}
	}
}

// The update file's commands leave the pod's module proxy, Athens, in
// place: go mod tidy over proxy.golang.org follows a download's redirect to
// storage.googleapis.com, which the update pod does not reach.
func TestTheUpdateFileKeepsThePodsModuleProxy(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "factory", "update.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f, problems := policy.ParseUpdateFile(raw)
	for _, arg := range slices.Concat(f.List, f.Apply) {
		if strings.HasPrefix(arg, "GOPROXY=") || strings.HasPrefix(arg, "GOSUMDB=") {
			t.Errorf("factory/update.yaml sets %s: the pod's env names the module proxy its egress admits", arg)
		}
	}
	if len(problems) != 0 {
		t.Errorf("factory/update.yaml: %q", problems)
	}
}

// A failed command's error holds its output's tail with each URL's query
// cut.
func TestAFailedCommandCutsTheQueryOfAURL(t *testing.T) {
	err := command(context.Background(), t.TempDir(), "sh", "-c", `echo 'Get "https://storage.googleapis.com/m.zip?Expires=1&Signature=abc": dial tcp'; exit 1`)
	if want := `sh -c echo 'Get "https://storage.googleapis.com/m.zip?Expires=1&Signature=abc": dial tcp'; exit 1: exit status 1: Get "https://storage.googleapis.com/m.zip?…": dial tcp`; err == nil || err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
}

// -held apply moves the held lines it names, writes them and prints each
// moved line and the round's arguments. The update pod's path cannot turn
// it on: its update file's apply names no flag, a flag among the units is
// refused, and apply that names a held group leaves it.
func TestOnlyTheHeldFlagMovesAHeldLine(t *testing.T) {
	dir := repo(t)
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	amd64 := func(c string) string {
		return `{"manifests":[{"digest":"` + digest(c) + `","platform":{"architecture":"amd64","os":"linux"}}]}`
	}
	list := "factory.talos.dev/installer/abc:v1.14.1@" + digest("a") + " bootstrap hold\nregistry.k8s.io/kube-apiserver:v1.37.0@" + digest("a") + " bootstrap hold group kubernetes\n"
	if err := os.WriteFile(filepath.Join(dir, "upstream-images.txt"), []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &bump.Web{Client: &http.Client{Transport: web{
		"https://api.github.com/repos/siderolabs/talos/releases?per_page=100": `[{"tag_name":"v1.14.8"},{"tag_name":"v1.14.1"}]`,
		"https://factory.talos.dev/v2/installer/abc/manifests/v1.14.8":        amd64("b"),
		"https://registry.k8s.io/v2/kube-apiserver/tags/list?n=1000":          `{"tags":["v1.37.0","v1.37.1"]}`,
		"https://registry.k8s.io/v2/kube-apiserver/manifests/v1.37.1":         amd64("c"),
	}}}
	update, err := os.ReadFile(filepath.Join("..", "..", "factory", "update.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if f, problems := policy.ParseUpdateFile(update); len(problems) != 0 || slices.Contains(f.Apply, "-held") {
		t.Errorf("factory/update.yaml: apply %q, problems %q: the update pod's apply names no -held", f.Apply, problems)
	}
	var calls []string
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), dir, []string{"apply", "-held", "registry.k8s.io/kube-apiserver"}, false, nil, bump.Known{}, w, moving(dir, &calls), &stdout, &stderr); code != 2 {
		t.Errorf("a flag among apply's units: exit %d, want 2", code)
	}
	if code := run(context.Background(), dir, []string{"apply", "kubernetes"}, false, nil, bump.Known{}, w, moving(dir, &calls), &stdout, &stderr); code != 0 || read(t, dir, "upstream-images.txt") != list {
		t.Errorf("apply kubernetes: exit %d, list\n%s\nwant the held group left: %s", code, read(t, dir, "upstream-images.txt"), stderr.String())
	}
	stdout.Reset()
	if code := run(context.Background(), dir, []string{"apply", "factory.talos.dev/installer/abc", "registry.k8s.io/kube-apiserver"}, true, nil, bump.Known{}, w, moving(dir, &calls), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if want := "factory.talos.dev/installer/abc v1.14.1 → v1.14.8\nregistry.k8s.io/kube-apiserver v1.37.0 → v1.37.1\nround v1.14.8 v1.37.1\n"; stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	if want := "factory.talos.dev/installer/abc:v1.14.8@" + digest("b") + " bootstrap hold\nregistry.k8s.io/kube-apiserver:v1.37.1@" + digest("c") + " bootstrap hold group kubernetes\n"; read(t, dir, "upstream-images.txt") != want {
		t.Errorf("list\n%s\nwant\n%s", read(t, dir, "upstream-images.txt"), want)
	}
	if len(calls) != 0 {
		t.Errorf("calls %q: no held line moves go.mod or the plugin", calls)
	}
}
