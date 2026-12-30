package reproducible

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
)

var (
	addLine  = regexp.MustCompile(`^ADD\s+(?:--\S+\s+)*(https://\S+)\s+\S+$`)
	argRef   = regexp.MustCompile(`\$\{([A-Z_]+)\}`)
	checksum = regexp.MustCompile(`--checksum=sha256:([0-9a-f]{64})\b`)
)

// dockerfileARGs is the file's ARG defaults, by name: a global ARG
// before the first FROM holds for every stage, and a bare ARG in a
// stage re-names one without a value of its own.
func dockerfileARGs(lines []string) map[string]string {
	args := map[string]string{}
	for _, line := range lines {
		rest, ok := strings.CutPrefix(line, "ARG ")
		if !ok {
			continue
		}
		for _, f := range strings.Fields(rest) {
			if k, v, ok := strings.Cut(f, "="); ok {
				if _, dup := args[k]; !dup {
					args[k] = v
				}
			}
		}
	}
	return args
}

// addDownloads is every ADD download of the Dockerfile at path: its URL
// with the file's ARG defaults filled in, by its --checksum sha256.
// Every URL must be the store's copy of an upstream-files.txt line:
// /api/packages/upstream/generic/<package>/<version>/<file>.
func addDownloads(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := logicalLines(string(raw))
	args := dockerfileARGs(lines)
	downloads := map[string]string{}
	for _, line := range lines {
		m := addLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		url := argRef.ReplaceAllStringFunc(m[1], func(s string) string {
			v, ok := args[s[2:len(s)-1]]
			if !ok {
				t.Fatalf("%s: ADD %s reads %s, which no ARG of the file fills", path, m[1], s)
			}
			return v
		})
		c := checksum.FindStringSubmatch(line)
		if c == nil {
			t.Fatalf("%s: ADD %s carries no --checksum", path, url)
		}
		if prev, ok := downloads[url]; ok && prev != c[1] {
			t.Fatalf("%s: %s is pinned at two sha256", path, url)
		}
		downloads[url] = c[1]
	}
	return downloads
}

// storePath is the download's <package>/<version>/<file> in the store,
// or "" when the URL reads anywhere but the store's generic packages.
func storePath(url string) string {
	rest, ok := strings.CutPrefix(url, pins.StoreGeneric)
	if !ok || strings.Contains(rest, "?") {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ""
	}
	return rest
}

// notBuilt are the packages of upstream-files.txt that no build of this
// repository downloads: the workflows that sign images download cosign, the infra repository's follow reads four, the
// factory image's stack as a project image's entry (FactoryStack) and the
// infra repository's template golang, the runbook's machine runs four held
// ones, the check of an infra pull request ruff, and the local base's build VMs
// boot debian-cloud.
var notBuilt = []string{"cosign", "cnpg-operator", "barman-cloud-plugin", "local-path-provisioner", "flux2", "golang",
	"terraform-provider-hcloud", "tofu", "ruff", "flux", "helm", "debian-cloud"}

// buildFiles is upstream-files.txt's lines that the builds read.
func buildFiles() []pins.File {
	return slices.DeleteFunc(pins.Files(), func(f pins.File) bool { return slices.Contains(notBuilt, f.Package) })
}

// Every file the builds download with ADD is the store's copy of a line of upstream-files.txt
// at the same sha256. A download no line names has no store copy to read, and a differing
// sha256 pins bytes the line does not name.
func TestUpstreamFilesNameEveryDownload(t *testing.T) {
	listed := buildFiles()
	if len(listed) == 0 || len(listed)+len(notBuilt) != len(pins.Files()) {
		t.Fatalf("upstream-files.txt lists %d lines the builds read and the %d lines no build reads, want its %d", len(listed), len(notBuilt), len(pins.Files()))
	}
	want := map[string]string{}
	for _, f := range []string{"Dockerfile.runner", "Dockerfile.sandbox", "Dockerfile.gate"} {
		for url, sha := range addDownloads(t, filepath.Join("..", "..", f)) {
			p := storePath(url)
			if p == "" {
				t.Fatalf("%s: ADD %s reads outside the store's generic packages", f, url)
			}
			if prev, ok := want[p]; ok && prev != sha {
				t.Fatalf("%s: ADD %s is pinned at sha256 %s, a Dockerfile before it pins %s", f, url, sha, prev)
			}
			want[p] = sha
		}
	}
	if len(want) != 14 {
		t.Errorf("the builds download %d files, want the fourteen of the three Dockerfiles", len(want))
	}
	if bk := pins.FileOf("buildkit"); want[bk.StorePath()] != bk.SHA256 || bk.SHA256 == "" {
		t.Errorf("upstream-files.txt: the build VM's buildkit line %q is no download of Dockerfile.runner", bk)
	}
	seen := map[string]bool{}
	for _, l := range listed {
		p := l.StorePath()
		sha, ok := want[p]
		if !ok {
			t.Errorf("upstream-files.txt: %s names no ADD download of the Dockerfiles", l.URL)
			continue
		}
		if seen[p] {
			t.Errorf("upstream-files.txt: %s twice", l.URL)
		}
		if l.SHA256 != sha {
			t.Errorf("upstream-files.txt: %s pins sha256 %s, its download pins %s", l.URL, l.SHA256, sha)
		}
		seen[p] = true
	}
	for p := range want {
		if !seen[p] {
			t.Errorf("upstream-files.txt: no line names the store's %s", p)
		}
	}
}

// The lists' parser takes the lines of each list's shapes, skips blanks
// and comments, and names every other line with the shape it wants; a
// line's store copy and its text follow its fields. Hand-derived fixtures.
func TestPinsParseTheLists(t *testing.T) {
	sum := strings.Repeat("a", 64)
	files, err := pins.ParseFiles("# a comment\n\n" +
		"tool v1 tool.tar.gz https://example.org/dl/v1/tool.tar.gz " + sum + "\n" +
		"short v1 tool.tar.gz https://example.org/tool.tar.gz\n" +
		"plain v1 tool.tar.gz http://example.org/tool.tar.gz " + sum + "\n" +
		"bad v1 tool.tar.gz https://example.org/tool.tar.gz abc\n" +
		"held v1 held.tar.gz https://example.org/held.tar.gz " + sum + " hold\n" +
		"kept v1 kept.tar.gz https://example.org/kept.tar.gz " + sum + " patch\n" +
		"manifest v1 m.yaml https://example.org/v1/m.yaml " + sum + " group m\n" +
		"both v1 both.yaml https://example.org/both.yaml " + sum + " hold group m\n" +
		"later v1 later.yaml https://example.org/later.yaml " + sum + " later\n" +
		"bare v1 bare.yaml https://example.org/bare.yaml " + sum + " group\n" +
		"old v1 old.yaml https://example.org/old.yaml " + sum + " with example.org/m\n" +
		"named v1 named.yaml https://example.org/named.yaml " + sum + " named-by example.org/m\n" +
		"other v1 other.tar.gz https://example.org/tool.tar.gz " + sum + "\n" +
		"a/b v1 tool.tar.gz https://example.org/tool.tar.gz " + sum)
	want := []pins.File{
		{Package: "tool", Version: "v1", Name: "tool.tar.gz", URL: "https://example.org/dl/v1/tool.tar.gz", SHA256: sum},
		{Package: "held", Version: "v1", Name: "held.tar.gz", URL: "https://example.org/held.tar.gz", SHA256: sum, Rule: "hold"},
		{Package: "kept", Version: "v1", Name: "kept.tar.gz", URL: "https://example.org/kept.tar.gz", SHA256: sum, Rule: "patch"},
		{Package: "manifest", Version: "v1", Name: "m.yaml", URL: "https://example.org/v1/m.yaml", SHA256: sum, Group: "m"},
		{Package: "both", Version: "v1", Name: "both.yaml", URL: "https://example.org/both.yaml", SHA256: sum, Rule: "hold", Group: "m"},
	}
	if !slices.Equal(files, want) {
		t.Errorf("files %+v, want %+v", files, want)
	}
	shape := "want <package> <version> <file> <https URL> <64 hex of the file's sha256>, then nothing, patch, major or hold, then nothing, step or minor-of <image>, then nothing or group <name>"
	store := "the store takes generic/<package>/<version>/<file>, the file its URL's name"
	if got, wantErr := fmt.Sprint(err), `"short v1 tool.tar.gz https://example.org/tool.tar.gz": `+shape+"\n"+
		`"plain v1 tool.tar.gz http://example.org/tool.tar.gz `+sum+`": `+shape+"\n"+
		`"bad v1 tool.tar.gz https://example.org/tool.tar.gz abc": `+shape+"\n"+
		`"later v1 later.yaml https://example.org/later.yaml `+sum+` later": `+shape+"\n"+
		`"bare v1 bare.yaml https://example.org/bare.yaml `+sum+` group": `+shape+"\n"+
		`"old v1 old.yaml https://example.org/old.yaml `+sum+` with example.org/m": `+shape+"\n"+
		`"named v1 named.yaml https://example.org/named.yaml `+sum+` named-by example.org/m": `+shape+"\n"+
		`"other v1 other.tar.gz https://example.org/tool.tar.gz `+sum+`": `+store+"\n"+
		`"a/b v1 tool.tar.gz https://example.org/tool.tar.gz `+sum+`": `+store; got != wantErr {
		t.Errorf("files error\n%s\nwant\n%s", got, wantErr)
	}
	if got := files[0].StoreURL(); got != "https://git.aisoftwarefactory.world/api/packages/upstream/generic/tool/v1/tool.tar.gz" {
		t.Errorf("StoreURL = %s", got)
	}
	for i, want := range []string{
		"tool v1 tool.tar.gz https://example.org/dl/v1/tool.tar.gz " + sum,
		"held v1 held.tar.gz https://example.org/held.tar.gz " + sum + " hold",
		"kept v1 kept.tar.gz https://example.org/kept.tar.gz " + sum + " patch",
		"manifest v1 m.yaml https://example.org/v1/m.yaml " + sum + " group m",
		"both v1 both.yaml https://example.org/both.yaml " + sum + " hold group m",
	} {
		if got := files[i].String(); got != want {
			t.Errorf("String = %s, want %s", got, want)
		}
	}
	digest := "@sha256:" + sum
	images, err := pins.ParseImages("# images\n" +
		"example.org/a:1" + digest + "\n" +
		"example.org/b:2" + digest + " bootstrap\n" +
		"https://example.org/c-1.tgz" + digest + " helm\n" +
		"https://example.org/d.bin" + digest + " onto example.org/a:1\n" +
		"example.org/e:3" + digest + " later\n" +
		"https://example.org/f.bin" + digest + " onto\n" +
		"example.org/g:4" + digest + " patch\n" +
		"example.org/h:5" + digest + " bootstrap group g\n" +
		"https://example.org/i.bin" + digest + " onto example.org/a:1 hold\n" +
		"example.org/j:6" + digest + " hold patch\n" +
		"example.org/l:8" + digest + " bootstrap hold group g\n" +
		"example.org/n:10" + digest + " patch group g\n" +
		"example.org/p:12" + digest + " bootstrap hold step group g\n" +
		"example.org/q:13" + digest + " minor-of example.org/a\n" +
		"example.org/r:14" + digest + " major step\n" +
		"example.org/s:15" + digest + " minor-of\n" +
		"example.org/m:9" + digest + " hold group\n" +
		"example.org/o:11" + digest + " group g patch\n" +
		"example.org/k:7" + digest + " bootstrap with example.org/g\n" +
		"example.org/t:16" + digest + " round group g\n" +
		"example.org/u:17" + digest + " bootstrap hold named-by example.org/a\n" +
		"example.org/v:18" + digest + " named-by example.org/a group g\n" +
		"example.org/w:19" + digest + " step named-by example.org/a\n" +
		"example.org/x:20" + digest + " patch named-by example.org/a\n" +
		"example.org/y:21" + digest + " major named-by example.org/a\n" +
		"example.org/z:22" + digest + " named-by\n" +
		"example.org/aa:23" + digest + " named-by example.org/nobody\n" +
		"example.org/bb:24" + digest + " named-by example.org/u\n" +
		"example.org/cc:25" + digest + " bootstrap hold named-by tool\n")
	wantImages := []pins.Image{
		{Ref: "example.org/a:1" + digest},
		{Ref: "example.org/b:2" + digest, Kind: "bootstrap"},
		{Ref: "https://example.org/c-1.tgz" + digest, Kind: "helm"},
		{Ref: "https://example.org/d.bin" + digest, Kind: "onto", Onto: "example.org/a:1"},
		{Ref: "example.org/g:4" + digest, Rule: "patch"},
		{Ref: "example.org/h:5" + digest, Kind: "bootstrap", Group: "g"},
		{Ref: "https://example.org/i.bin" + digest, Kind: "onto", Onto: "example.org/a:1", Rule: "hold"},
		{Ref: "example.org/l:8" + digest, Kind: "bootstrap", Rule: "hold", Group: "g"},
		{Ref: "example.org/n:10" + digest, Rule: "patch", Group: "g"},
		{Ref: "example.org/p:12" + digest, Kind: "bootstrap", Rule: "hold", Reach: "step", Group: "g"},
		{Ref: "example.org/q:13" + digest, Reach: "minor-of example.org/a"},
		{Ref: "example.org/u:17" + digest, Kind: "bootstrap", Rule: "hold", Reach: "named-by example.org/a"},
		{Ref: "example.org/cc:25" + digest, Kind: "bootstrap", Rule: "hold", Reach: "named-by tool"},
	}
	if !slices.Equal(images, wantImages) {
		t.Errorf("images %+v, want %+v", images, wantImages)
	}
	kinds := "want a reference, then nothing, bootstrap, helm or onto <name>:<tag>, then nothing, patch, major or hold, then nothing, step or minor-of <image>, then nothing or group <name>, or after nothing or hold named-by <image or package> alone"
	if got, wantErr := fmt.Sprint(err), `"example.org/e:3`+digest+` later": `+kinds+"\n"+
		`"https://example.org/f.bin`+digest+` onto": `+kinds+"\n"+
		`"example.org/j:6`+digest+` hold patch": `+kinds+"\n"+
		`"example.org/r:14`+digest+` major step": `+kinds+"\n"+
		`"example.org/s:15`+digest+` minor-of": `+kinds+"\n"+
		`"example.org/m:9`+digest+` hold group": `+kinds+"\n"+
		`"example.org/o:11`+digest+` group g patch": `+kinds+"\n"+
		`"example.org/k:7`+digest+` bootstrap with example.org/g": `+kinds+"\n"+
		`"example.org/t:16`+digest+` round group g": `+kinds+"\n"+
		`"example.org/v:18`+digest+` named-by example.org/a group g": `+kinds+"\n"+
		`"example.org/w:19`+digest+` step named-by example.org/a": `+kinds+"\n"+
		`"example.org/x:20`+digest+` patch named-by example.org/a": `+kinds+"\n"+
		`"example.org/y:21`+digest+` major named-by example.org/a": `+kinds+"\n"+
		`"example.org/z:22`+digest+` named-by": `+kinds+"\n"+
		`"example.org/aa:23`+digest+`": named-by names example.org/nobody, and no line with a version of its own is that image`+"\n"+
		`"example.org/bb:24`+digest+`": named-by names example.org/u, and no line with a version of its own is that image`; got != wantErr {
		t.Errorf("images error\n%s\nwant\n%s", got, wantErr)
	}
}

// scripts/upstream-files uploads only what the store lacks, checks each download against its
// line's sha256 and fails on a mismatch, naming the file. Go modules and npm packages ride as
// one tarball each, and no dependency code runs to fill them.
func TestUpstreamFilesUploadWhatTheStoreLacks(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(body string) string {
		return fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	}
	heldsum, newsum := sum("held bytes"), sum("new bytes")
	gosum, locksum := sum("go.sum bytes\n"), sum("lock bytes\n")
	write("files", "held v1 held.txt https://example.org/held.txt "+heldsum+"\n"+
		"new v2 new.tar.gz https://example.org/new.tar.gz "+newsum+"\n")
	write("go.sum", "go.sum bytes\n")
	if err := os.MkdirAll(filepath.Join(dir, "opencode-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join("opencode-plugin", "package-lock.json"), "lock bytes\n")
	const generic = "https://git.aisoftwarefactory.world/api/packages/upstream/generic"
	curl := "#!/bin/sh\necho \"curl $*\" >> " + dir + "/calls\n" +
		"out=; verb=GET; up=; prev=\n" +
		"for a; do [ \"$prev\" = -o ] && out=$a; [ \"$prev\" = -X ] && verb=$a; [ \"$prev\" = --upload-file ] && up=$a; prev=$a; done\n" +
		"case \"$a\" in\n" +
		generic + "/*)\n" +
		"  name=$(printf %s \"${a##*generic/}\" | tr / _)\n" +
		"  if [ \"$verb\" = PUT ]; then cp \"$up\" " + dir + "/state/$name; exit 0; fi\n" +
		"  [ -f " + dir + "/state/$name ] || exit 22\n" +
		"  if [ -n \"$out\" ]; then cp " + dir + "/state/$name \"$out\"; else cat " + dir + "/state/$name; fi ;;\n" +
		"https://example.org/held.txt) printf 'held bytes' > \"$out\" ;;\n" +
		"https://example.org/new.tar.gz) printf 'new bytes' > \"$out\" ;;\n" +
		"https://example.org/rot.bin) printf 'rot bytes' > \"$out\" ;;\n" +
		"*) exit 22 ;;\n" +
		"esac\n"
	goStub := "#!/bin/sh\necho \"go $* GOTOOLCHAIN=$GOTOOLCHAIN GOFLAGS=$GOFLAGS\" >> " + dir + "/calls\n" +
		"case \"$1 $2\" in\n" +
		"\"env GOMODCACHE\") echo " + dir + "/modcache ;;\n" +
		"\"mod download\") ;;\n" +
		"*) exit 1 ;;\n" +
		"esac\n"
	npmStub := "#!/bin/sh\necho \"npm $*\" >> " + dir + "/calls\n" +
		"cache=; prev=\n" +
		"for a; do [ \"$prev\" = --cache ] && cache=$a; prev=$a; done\n" +
		"mkdir -p \"$cache/_cacache/content-v2\"\n" +
		"printf 'x' > \"$cache/_cacache/content-v2/sha256\"\n"
	for name, body := range map[string]string{"curl": curl, "go": goStub, "npm": npmStub} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"state", filepath.Join("modcache", "cache", "download", "example.com", "mod", "@v")} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join("state", "held_v1_held.txt"), "held bytes")
	write(filepath.Join("modcache", "cache", "download", "example.com", "mod", "@v", "list"), "v1.0.0\n")
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "upstream-files"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(list string) string {
		t.Helper()
		cmd := exec.Command(script, list)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "REGISTRY_USER=u", "REGISTRY_PASSWORD=p")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("upstream-files: %v: %s", err, out)
		}
		calls, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		return string(calls)
	}
	first := run("files")
	for _, want := range []string{
		generic + "/held/v1/held.txt",
		generic + "/new/v2/new.tar.gz",
		generic + "/go-modules/" + gosum + "/go-modules.tar.gz",
		generic + "/npm-cache/" + locksum + "/npm-cache.tar.gz",
		"-X PUT --upload-file ",
		"go mod download GOTOOLCHAIN=local GOFLAGS=-mod=mod\n",
		"go env GOMODCACHE GOTOOLCHAIN=local GOFLAGS=-mod=mod\n",
		"npm ci --ignore-scripts --cache ",
		"https://example.org/new.tar.gz",
	} {
		if !strings.Contains(first, want) {
			t.Errorf("the copy's calls name no %s:\n%s", want, first)
		}
	}
	if strings.Contains(first, "https://example.org/held.txt") {
		t.Errorf("the store's held file was downloaded:\n%s", first)
	}
	second := run("files")
	for _, l := range strings.Split(strings.TrimPrefix(second, first), "\n") {
		switch {
		case l == "":
		case strings.HasPrefix(l, "curl ") && !strings.Contains(l, "-X PUT"):
		default:
			t.Errorf("the second run works beyond a read of the store: %s", l)
		}
	}
	// a wrong sha256 fails the copy naming the file
	write("rot", "rot v3 rot.bin https://example.org/rot.bin "+newsum+"\n")
	cmd := exec.Command(script, "rot")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "REGISTRY_USER=u", "REGISTRY_PASSWORD=p")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "rot.bin") {
		t.Errorf("upstream-files on a wrong sha256: %v: %s, want rot.bin named", err, out)
	}
	// the store holds other bytes under the line's version: the copy
	// fails naming it, and fetches nothing
	write(filepath.Join("state", "moved_v4_moved.zip"), "old bytes")
	write("moved", "moved v4 moved.zip https://example.org/new.tar.gz "+newsum+"\n")
	before, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(script, "moved")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "REGISTRY_USER=u", "REGISTRY_PASSWORD=p")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "moved v4 moved.zip: the store holds sha256 "+sum("old bytes")+", the line pins "+newsum) {
		t.Errorf("upstream-files on a store copy of other bytes: %v: %s, want moved.zip named with both sums", err, out)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.TrimPrefix(string(calls), string(before)), "https://example.org/") {
		t.Errorf("a file the store holds was fetched:\n%s", calls)
	}
}
