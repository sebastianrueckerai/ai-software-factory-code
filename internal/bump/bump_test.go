package bump

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// readTree reads Files from dir, each that dir holds.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, p := range Files {
		b, err := os.ReadFile(filepath.Join(dir, p))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		files[p] = string(b)
	}
	return files
}

// index is a registry's answer for an image whose linux/amd64 manifest is
// digest.
func index(digest string) answer {
	return answer{body: `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"digest":"` + digest + `","platform":{"architecture":"amd64","os":"linux"}},{"digest":"sha256:f2f78569955abcecbebdd30ffd9349ac2821580d3d6e3af83b50e5d7cff13591","platform":{"architecture":"unknown","os":"unknown"}}]}`}
}

func tagList(tags ...string) answer {
	return answer{body: `{"tags":["` + strings.Join(tags, `","`) + `"]}`}
}

func releaseList(tags ...string) answer {
	list := make([]string, len(tags))
	for i, tag := range tags {
		list[i] = `{"tag_name":"` + tag + `","draft":false,"prerelease":` + map[bool]string{true: "true", false: "false"}[strings.Contains(tag, "-rc") || strings.Contains(tag, "-beta")] + `}`
	}
	return answer{body: "[" + strings.Join(list, ",") + "]"}
}

const (
	hub  = "GET https://registry-1.docker.io/v2/"
	quay = "GET https://quay.io/v2/"
	gh   = "GET https://api.github.com/repos/"
)

// goIndexOf2309 is go.dev's download index as #2309 read it, cut to the
// Go versions Docker Hub's golang tags of answersOf2309 name.
const goIndexOf2309 = `[{"version":"go1.27rc2","stable":false},{"version":"go1.27.4","stable":true},{"version":"go1.26.11","stable":true},{"version":"go1.26.10","stable":true}]`

// The answers the makers gave for the bump of 2026-11-24 (pull request
// #2309), cut to the lines of testdata/pass: the digests are the ones
// #2309 pinned, a download's body stands for its file, and the PGDG
// archive serves libpq5 19.0 as it did that evening.
// Docker Hub answers golang's reads only with the anonymous token its
// challenge names.
func answersOf2309(t *testing.T) map[string]answer {
	answers := map[string]answer{
		hub + "library/golang/tags/list?n=1000":                                      tagList("1.25-bookworm", "1.26.10", "1.26.10-bookworm", "1.26.11", "1.26.11-bookworm", "1.27.4", "1.27.4-bookworm", "1.27rc2"),
		hub + "library/golang/manifests/1.26.11":                                     index("sha256:6327cb290853a5d13091c436b88259b4f35ff70e49b1f8d9e5d1dd1757e9c6ba"),
		hub + "library/node/tags/list?n=1000":                                        tagList("22-bookworm-slim", "22.22.0-bookworm-slim", "24-bookworm-slim"),
		hub + "library/node/manifests/22-bookworm-slim":                              index("sha256:d20a7b8b4184bf74fe77499b5460a3d69e582bc733d50287e40c3fe791764851"),
		hub + "library/debian/tags/list?n=1000":                                      tagList("bookworm", "bookworm-20261104-slim", "bookworm-20261123", "bookworm-20261123-slim", "bookworm-slim"),
		hub + "library/debian/manifests/bookworm-slim":                               index("sha256:311f7a192fd9a92b165a86b32fa3aae9005b11849bfb1db2d4fd784559ee464f"),
		hub + "library/debian/manifests/bookworm-20261123-slim":                      index("sha256:311f7a192fd9a92b165a86b32fa3aae9005b11849bfb1db2d4fd784559ee464f"),
		hub + "moby/buildkit/tags/list?n=1000":                                       tagList("buildx-stable-1", "v0.33.0", "v0.34.2", "v0.35.1", "v0.35.1-rootless", "v0.36.0-rc1"),
		hub + "moby/buildkit/manifests/v0.35.1":                                      index("sha256:7583a0667093d941826bcd1d2878d6a360dfd08a82c93e6d6a6f6cce78801e12"),
		hub + "library/alpine/tags/list?n=1000":                                      tagList("3.18.12", "3.18.11"),
		quay + "cilium/cilium-envoy/tags/list?n=1000":                                tagList("v1.37.7-1791291218-293ab4c1e2b1fec84de8fc5a2e3017889aaeac4d"),
		hub + "temporalio/server/tags/list?n=1000":                                   tagList("1.31.4", "1.32.1", "1.32.2", "latest"),
		hub + "temporalio/server/manifests/1.32.2":                                   index("sha256:3e11544607762c3187c12a63e289e03beddf46c21ebb52b47ccb77db179d6313"),
		hub + "temporalio/admin-tools/tags/list?n=1000":                              tagList("1.32.1", "1.32.2"),
		hub + "temporalio/admin-tools/manifests/1.32.2":                              index("sha256:d6655e288364110b61204fbae5f103232b2c5c78e647a27bc11603d274145809"),
		quay + "cilium/cilium/tags/list?n=1000":                                      tagList("v1.19.9", "v1.20.4", "v1.20.5", "v1.21.0-pre.1"),
		quay + "cilium/cilium/manifests/v1.20.5":                                     index("sha256:a54ced05354670afb7fecd075e91130dff5cca16518da7ff3d1ef093c5c2d0ae"),
		quay + "cilium/operator-generic/tags/list?n=1000":                            tagList("v1.20.4", "v1.20.5"),
		quay + "cilium/operator-generic/manifests/v1.20.5":                           index("sha256:3362404f43b6a01cf6e370fb637dac427b7b0259ff2629faa9e5b665121a3a76"),
		gh + "SigNoz/charts/releases?per_page=100":                                   releaseList("signoz-mcp-server-1.0.0", "signoz-0.151.0", "signoz-0.150.0", "k8s-infra-0.17.1"),
		gh + "moby/buildkit/releases?per_page=100":                                   {body: recorded(t, "github-moby-buildkit.json")},
		gh + "google/go-containerregistry/releases?per_page=100":                     releaseList("v0.22.1", "v0.22.0"),
		gh + "anomalyco/opencode/releases?per_page=100":                              releaseList("v2.4.1", "v2.4.0", "v1.19.6", "v1.19.5"),
		"GET https://code.forgejo.org/api/v1/repos/forgejo/runner/releases?limit=50": {body: recorded(t, "forgejo-forgejo-runner.json")},
		"GET https://nodejs.org/dist/index.json":                                     {body: recorded(t, "nodejs-index.json")},
		"GET https://go.dev/dl/?mode=json&include=all":                               {body: goIndexOf2309},
		"GET https://apt.postgresql.org/pub/repos/apt/dists/bookworm-pgdg/main/binary-amd64/Packages.gz": {body: gzipped(t,
			"Package: libpq5\nVersion: 18.7-1.pgdg12+2\n\nPackage: libpq5\nVersion: 19.0-2.pgdg12+1\n\nPackage: libpq5\nVersion: 19.0-1.pgdg12+1\n\nPackage: libpq5\nVersion: 18.6-1.pgdg12+2\n\n"+
				"Package: postgresql-17\nVersion: 17.11-1.pgdg12+2\n\nPackage: postgresql-17\nVersion: 17.12-1.pgdg12+1\n\n"+
				"Package: postgresql-18\nVersion: 18.7-1.pgdg12+2\n\nPackage: postgresql-common\nVersion: 297.pgdg12+1\n")},
		// the downloads: each body's sha256 stands in testdata/pass/after
		"GET https://github.com/SigNoz/charts/releases/download/signoz-0.151.0/signoz-0.151.0.tgz":                {body: "signoz-0.151.0.tgz\n"},
		"GET https://github.com/moby/buildkit/releases/download/v0.35.1/buildkit-v0.35.1.linux-amd64.tar.gz":      {body: "buildkit v0.35.1\n"},
		"GET https://code.forgejo.org/forgejo/runner/releases/download/v13.2.2/forgejo-runner-13.2.2-linux-amd64": {body: "forgejo-runner v13.2.2\n"},
		"GET https://github.com/anomalyco/opencode/releases/download/v1.19.6/opencode-linux-x64.tar.gz":           {body: "opencode v1.19.6\n"},
		"GET https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz":                                     {body: "node v24.22.3\n"},
		"GET https://go.dev/dl/go1.26.11.linux-amd64.tar.gz":                                                      {body: "go1.26.11\n"},
		"GET https://auth.docker.io/token?scope=repository%3Alibrary%2Fgolang%3Apull&service=registry.docker.io":  {body: `{"token":"golang-tok"}`},
	}
	for _, k := range []string{hub + "library/golang/tags/list?n=1000", hub + "library/golang/manifests/1.26.11"} {
		a := answers[k]
		a.token, a.challenge = "golang-tok", `Bearer realm="https://auth.docker.io/token",service="registry.docker.io"`
		answers[k] = a
	}
	return answers
}

// Last week's files of testdata/pass/before become this week's of testdata/pass/after.
// The date pin follows the Debian image, held lines stay, a download's sha256 is its
// recorded body's, and each group's members move together.
func TestABumpTurnsLastWeeksPinsIntoThisWeeks(t *testing.T) {
	w, f := newWeb(answersOf2309(t))
	before, after := readTree(t, filepath.Join("testdata", "pass", "before")), readTree(t, filepath.Join("testdata", "pass", "after"))
	changed, report := Bump(context.Background(), w, before, nil, nil, Known{})
	for _, p := range Files {
		got, ok := changed[p]
		if !ok {
			got = before[p]
		}
		if got != after[p] {
			t.Errorf("%s:\n%s\nwant\n%s", p, got, after[p])
		}
	}
	want := Report{
		Moved: []string{
			"docker.io/library/golang 1.26.10 → 1.26.11",
			"golang 1.26.10 → 1.26.11",
			"docker.io/library/node 22-bookworm-slim: a new digest",
			"docker.io/library/debian bookworm-slim: a new digest",
			"DEBIAN_SNAPSHOT 20261108T000000Z → 20261123T000000Z",
			"docker.io/moby/buildkit v0.34.2 → v0.35.1",
			"buildkit v0.34.2 → v0.35.1",
			"signoz-0.149.0 → signoz-0.151.0",
			"quay.io/cilium/cilium v1.20.4 → v1.20.5",
			"quay.io/cilium/operator-generic v1.20.4 → v1.20.5",
			"forgejo-runner v13.2.1 → v13.2.2",
			"opencode v1.19.5 → v1.19.6",
			"node v24.22.2 → v24.22.3",
			"postgresql-17 17.11-1.pgdg12+2 → 17.12-1.pgdg12+1",
			"libpq5 18.6-1.pgdg12+2 → 18.7-1.pgdg12+2",
			"postgresql-common 293.pgdg12+1 → 297.pgdg12+1",
		},
		HeldKept: 2,
		Newer:    []string{"docker.io/library/golang 1.27.4", "golang go1.27.4", "opencode v2.4.1", "node v26.13.1", "libpq5 19.0-2.pgdg12+1"},
		Groups: []Move{
			{"go", "1.26.10", "1.26.11", nil},
			{"docker.io/library/node:22-bookworm-slim", "22-bookworm-slim", "22-bookworm-slim@d20a7b8b4184", nil},
			{"docker.io/library/debian:bookworm-slim", "bookworm-slim", "bookworm-slim@311f7a192fd9", nil},
			{"buildkit", "v0.34.2", "v0.35.1", nil},
			{"https://github.com/SigNoz/charts/releases/download/signoz-0.149.0/signoz-0.149.0.tgz", "signoz-0.149.0", "signoz-0.151.0", nil},
			{"cilium", "v1.20.4", "v1.20.5", nil},
			{"forgejo-runner v13.2.1", "v13.2.1", "v13.2.2", nil},
			{"opencode v1.19.5", "v1.19.5", "v1.19.6", nil},
			{"node v24.22.2", "v24.22.2", "v24.22.3", nil},
			{PostgreSQL, "postgresql-17 17.11-1.pgdg12+2", "postgresql-17 17.12-1.pgdg12+1", nil},
		},
	}
	if !reflect.DeepEqual(report, want) {
		t.Errorf("report\n%#v\nwant\n%#v", report, want)
	}
	for _, a := range f.asked {
		if strings.Contains(a, "alpine/manifests") || strings.Contains(a, "cilium-envoy/manifests") {
			t.Errorf("asked %s: a held line asks for its tags only", a)
		}
	}
}

// A line whose download moves while its version label stays would put
// other bytes under a version the store already holds, which it never
// serves: the line stays and says why.
func TestAFileLineWhoseBytesMoveUnderItsVersionStays(t *testing.T) {
	const line = "cosign stable cosign-linux-amd64 https://github.com/sigstore/cosign/releases/download/v3.1.4/cosign-linux-amd64 1580a4aaf1d72f6c3ef898c9e776a1a5f767eb493ed8f5821b9f88a8e766c3bd\n"
	w, _ := newWeb(map[string]answer{
		gh + "sigstore/cosign/releases?per_page=100":                                         releaseList("v3.1.5", "v3.1.4"),
		"GET https://github.com/sigstore/cosign/releases/download/v3.1.5/cosign-linux-amd64": {body: "cosign v3.1.5\n"},
	})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-files.txt": line}, nil, nil, Known{})
	want := []string{"cosign stable: https://github.com/sigstore/cosign/releases/download/v3.1.5/cosign-linux-amd64 is other bytes under the same version, which the store never serves"}
	if len(changed) != 0 || len(report.Moved) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, moved %q, failed %q; want the line as it is and %q", changed, report.Moved, report.Failed, want)
	}
}

// One pin the bump cannot resolve stays as it is and stands in the report
// with why; the other pins move.
func TestAPinThatCannotBeResolvedStaysAndIsNamed(t *testing.T) {
	answers := answersOf2309(t)
	delete(answers, gh+"anomalyco/opencode/releases?per_page=100")
	w, _ := newWeb(answers)
	before := readTree(t, filepath.Join("testdata", "pass", "before"))
	changed, report := Bump(context.Background(), w, before, nil, nil, Known{})
	want := []string{"opencode v1.19.5: GET https://api.github.com/repos/anomalyco/opencode/releases?per_page=100: 404 Not Found no recorded answer"}
	if !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("failed %q, want %q", report.Failed, want)
	}
	for _, p := range []string{"Dockerfile.sandbox", "upstream-files.txt"} {
		if !strings.Contains(changed[p], "v1.19.5") || strings.Contains(changed[p], "v1.19.6") {
			t.Errorf("%s moved opencode or nothing:\n%s", p, changed[p])
		}
	}
	if _, ok := changed["opencode-plugin/package.json"]; ok {
		t.Error("the plugin moved without its opencode line")
	}
	if !strings.Contains(changed["upstream-files.txt"], "buildkit v0.35.1") {
		t.Error("the other lines did not move")
	}
	if !strings.Contains(report.Text(), "Not resolved, kept as they were:\n- opencode v1.19.5: GET") {
		t.Errorf("the text names no failure:\n%s", report.Text())
	}
}

func sumOf(body string) string {
	h := sha256.Sum256([]byte(body))
	return hex.EncodeToString(h[:])
}

// goGroupAt is a Go group at v: the golang image, of digest image, the
// go.dev tarball, of sum tarball, and the Dockerfile and go.mod that follow.
func goGroupAt(v, image, tarball string) map[string]string {
	return map[string]string{
		"upstream-images.txt": "docker.io/library/golang:" + v + "@sha256:" + image + " patch group go\n",
		"upstream-files.txt":  "golang " + v + " go" + v + ".linux-amd64.tar.gz https://go.dev/dl/go" + v + ".linux-amd64.tar.gz " + tarball + " patch group go\n",
		"Dockerfile":          "FROM ${UPSTREAM}docker.io/library/golang:" + v + "@sha256:" + image + " AS build\n",
		"go.mod":              "module m\n\ntoolchain go" + v + "\n",
	}
}

// A bump of one group moves that group alone: the line of no group beside
// it stays and is not looked up, and the report names the one move. A bump
// of that line alone leaves group go unread.
func TestABumpOfOneGroupMovesItAlone(t *testing.T) {
	files := goGroupAt("1.26.10", strings.Repeat("a", 64), strings.Repeat("b", 64))
	k8s := "docker.io/alpine/k8s:1.36.6@sha256:" + strings.Repeat("e", 64) + " patch\n"
	files["upstream-images.txt"] += k8s
	const body = "go1.26.11\n"
	w, f := newWeb(map[string]answer{
		hub + "library/golang/tags/list?n=1000":              tagList("1.26.10", "1.26.11"),
		hub + "library/golang/manifests/1.26.11":             index("sha256:" + strings.Repeat("c", 64)),
		"GET https://go.dev/dl/?mode=json&include=all":       {body: `[{"version":"go1.26.11","stable":true},{"version":"go1.26.10","stable":true}]`},
		"GET https://go.dev/dl/go1.26.11.linux-amd64.tar.gz": {body: body},
		hub + "alpine/k8s/tags/list?n=1000":                  tagList("1.36.6", "1.36.7"),
		hub + "alpine/k8s/manifests/1.36.7":                  index("sha256:" + strings.Repeat("f", 64)),
	})
	changed, report := Bump(context.Background(), w, files, nil, []string{"go"}, Known{})
	want := goGroupAt("1.26.11", strings.Repeat("c", 64), sumOf(body))
	want["upstream-images.txt"] += k8s
	if !reflect.DeepEqual(changed, want) || !reflect.DeepEqual(report.Groups, []Move{{"go", "1.26.10", "1.26.11", nil}}) {
		t.Errorf("changed\n%v\ngroups %v\nwant\n%v\nand group go 1.26.10 to 1.26.11 alone", changed, report.Groups, want)
	}
	for _, a := range f.asked {
		if strings.Contains(a, "alpine/k8s") {
			t.Errorf("asked %s: a bump of group go reads no other line", a)
		}
	}

	w, f = newWeb(map[string]answer{
		hub + "alpine/k8s/tags/list?n=1000": tagList("1.36.6", "1.36.7"),
		hub + "alpine/k8s/manifests/1.36.7": index("sha256:" + strings.Repeat("f", 64)),
	})
	changed, report = Bump(context.Background(), w, files, nil, []string{"docker.io/alpine/k8s:1.36.6"}, Known{})
	moved := "docker.io/alpine/k8s:1.36.7@sha256:" + strings.Repeat("f", 64) + " patch\n"
	if want := map[string]string{"upstream-images.txt": goGroupAt("1.26.10", strings.Repeat("a", 64), strings.Repeat("b", 64))["upstream-images.txt"] + moved}; !reflect.DeepEqual(changed, want) ||
		!reflect.DeepEqual(report.Groups, []Move{{"docker.io/alpine/k8s:1.36.6", "1.36.6", "1.36.7", nil}}) {
		t.Errorf("changed %v, groups %v; want %v and the k8s line alone", changed, report.Groups, want)
	}
	for _, a := range f.asked {
		if strings.Contains(a, "golang") || strings.Contains(a, "go.dev") {
			t.Errorf("asked %s: a bump of the k8s line reads no other group", a)
		}
	}
}

// At 1.26.11 with go.dev at 1.26.12 and Docker Hub at 1.26.11, the Go
// group has no version newer than its own that each member has: nothing
// moves, and the text names the wait.
func TestAGroupWhoseMemberLacksTheNewVersionStays(t *testing.T) {
	files := goGroupAt("1.26.11", strings.Repeat("a", 64), strings.Repeat("b", 64))
	w, _ := newWeb(map[string]answer{
		hub + "library/golang/tags/list?n=1000":        tagList("1.26.10", "1.26.11"),
		hub + "library/golang/manifests/1.26.11":       index("sha256:" + strings.Repeat("a", 64)),
		"GET https://go.dev/dl/?mode=json&include=all": {body: `[{"version":"go1.26.12","stable":true},{"version":"go1.26.11","stable":true}]`},
	})
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	if want := []string{"group go: 1.26.12 is missing from docker.io/library/golang"}; len(changed) != 0 || len(report.Moved) != 0 || len(report.Groups) != 0 || !reflect.DeepEqual(report.Waiting, want) {
		t.Errorf("changed %v, moved %q, groups %v, waiting %q; want nothing moved and %q", changed, report.Moved, report.Groups, report.Waiting, want)
	}
}

// A group moves only to pins the store holds: a pin the copy into the
// store refused holds its whole group, and the text names why.
func TestAGroupWhoseCopyTheStoreRefusedStays(t *testing.T) {
	const old, body = "1580a4aaf1d72f6c3ef898c9e776a1a5f767eb493ed8f5821b9f88a8e766c3bd", "buildkit v0.35.1\n"
	files := map[string]string{
		"upstream-images.txt": "docker.io/moby/buildkit:v0.34.2@sha256:" + strings.Repeat("a", 64) + " group buildkit\n",
		"upstream-files.txt":  "buildkit v0.34.2 buildkit-v0.34.2.linux-amd64.tar.gz https://github.com/moby/buildkit/releases/download/v0.34.2/buildkit-v0.34.2.linux-amd64.tar.gz " + old + " group buildkit\n",
	}
	w, _ := newWeb(map[string]answer{
		hub + "moby/buildkit/tags/list?n=1000":     tagList("v0.34.2", "v0.35.1"),
		hub + "moby/buildkit/manifests/v0.35.1":    index("sha256:" + strings.Repeat("c", 64)),
		gh + "moby/buildkit/releases?per_page=100": releaseList("v0.35.1", "v0.34.2"),
		"GET https://github.com/moby/buildkit/releases/download/v0.35.1/buildkit-v0.35.1.linux-amd64.tar.gz": {body: body},
	})
	refused := map[string]string{"buildkit/v0.35.1/buildkit-v0.35.1.linux-amd64.tar.gz": "the upload failed"}
	changed, report := Bump(context.Background(), w, files, refused, nil, Known{})
	want := []string{"group buildkit: buildkit v0.34.2: the store holds no copy of buildkit/v0.35.1/buildkit-v0.35.1.linux-amd64.tar.gz: the upload failed"}
	if len(changed) != 0 || len(report.Moved) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, moved %q, failed %q; want nothing moved and %q", changed, report.Moved, report.Failed, want)
	}
	// the same with the image's new pin refused
	refused = map[string]string{"docker.io/moby/buildkit:v0.35.1@sha256:" + strings.Repeat("c", 64): "the copy failed"}
	changed, report = Bump(context.Background(), w, files, refused, nil, Known{})
	want = []string{"group buildkit: docker.io/moby/buildkit:v0.34.2@sha256:" + strings.Repeat("a", 64) + ": the store holds no copy of docker.io/moby/buildkit:v0.35.1@sha256:" + strings.Repeat("c", 64) + ": the copy failed"}
	if len(changed) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, failed %q; want nothing changed and %q", changed, report.Failed, want)
	}
}

const proxyList = "GET https://proxy.golang.org/"

// goModWith is a go.mod that requires each of reqs ("path version") and
// one module of its own build list.
func goModWith(reqs ...string) string {
	return "module m\n\ngo 1.26.0\n\nrequire (\n\t" + strings.Join(reqs, "\n\t") + "\n)\n\nrequire golang.org/x/net v0.63.0 // indirect\n"
}

// OpenTelemetry's modules are one family: each moves to the newest release
// of its major, and the family is one unit with its modules. A family
// whose lookup fails stays as it is and is named.
func TestALibraryFamilyMovesTogether(t *testing.T) {
	w, _ := newWeb(map[string]answer{
		proxyList + "go.opentelemetry.io/otel/@v/list":         {body: "v1.46.0\nv1.47.0\nv1.48.0\nv1.49.0-rc.1\n"},
		proxyList + "go.opentelemetry.io/otel/sdk/log/@v/list": {body: "v0.23.0\nv0.24.0\n"},
	})
	files := map[string]string{"go.mod": goModWith("github.com/jackc/pgx/v5 v5.11.0", "go.opentelemetry.io/otel v1.47.0", "go.opentelemetry.io/otel/sdk/log v0.23.0")}
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	if want := goModWith("github.com/jackc/pgx/v5 v5.11.0", "go.opentelemetry.io/otel v1.48.0", "go.opentelemetry.io/otel/sdk/log v0.24.0"); changed["go.mod"] != want {
		t.Errorf("go.mod\n%s\nwant\n%s", changed["go.mod"], want)
	}
	want := Report{
		Moved:  []string{"go.opentelemetry.io/otel v1.47.0 → v1.48.0", "go.opentelemetry.io/otel/sdk/log v0.23.0 → v0.24.0"},
		Failed: []string{"github.com/jackc/pgx: the module proxy lists no version of github.com/jackc/pgx/v5"},
		Groups: []Move{{"go.opentelemetry.io", "v1.47.0", "v1.48.0", []string{"go.opentelemetry.io/otel", "go.opentelemetry.io/otel/sdk/log"}}},
		Kept: []Kept{{Move: Move{Group: "github.com/jackc/pgx", From: "v5.11.0", Modules: []string{"github.com/jackc/pgx/v5"}},
			Why: "the module proxy lists no version of github.com/jackc/pgx/v5"}},
	}
	if !reflect.DeepEqual(report, want) {
		t.Errorf("report\n%#v\nwant\n%#v", report, want)
	}
}

// A family's move names every module whose version it takes out of go.mod:
// its own, the indirect one that go mod tidy moves with them, and the one
// that tidy drops. A module that keeps its version is not named, of the
// family or not.
func TestAFamilysMoveNamesTheIndirectModulesItMoves(t *testing.T) {
	const trace = "go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	mod := func(http, indirect string) string {
		return "module m\n\ngo 1.26.0\n\nrequire (\n\t" + trace + "/otlptracehttp " + http + "\n\tgo.opentelemetry.io/proto/otlp v1.11.0\n)\n\nrequire (\n" + indirect + "\tgolang.org/x/sys v0.51.0 // indirect\n)\n"
	}
	w, _ := newWeb(map[string]answer{
		proxyList + trace + "/otlptracehttp/@v/list":         {body: "v1.47.0\nv1.48.0\n"},
		proxyList + "go.opentelemetry.io/proto/otlp/@v/list": {body: "v1.11.0\n"},
	})
	after := mod("v1.48.0", "\tgithub.com/cenkalti/backoff/v7 v7.0.3 // indirect\n\t"+trace+" v1.48.0 // indirect\n")
	w.Tidy = func(context.Context, string) (string, string, error) { return after, "", nil }
	files := map[string]string{"go.mod": mod("v1.47.0", "\tgithub.com/cenkalti/backoff/v5 v5.0.3 // indirect\n\t"+trace+" v1.47.0 // indirect\n")}
	_, report := Bump(context.Background(), w, files, nil, nil, Known{})
	want := []Move{{"go.opentelemetry.io", "v1.47.0", "v1.48.0", []string{trace + "/otlptracehttp", "github.com/cenkalti/backoff/v5", trace}}}
	if !reflect.DeepEqual(report.Groups, want) {
		t.Errorf("groups %v, want %v", report.Groups, want)
	}
}

// A family whose go mod tidy fails stays as it was and is named with the
// tidy's error, and the next family's tidy starts from go.mod without it.
func TestAFamilyWhoseTidyFailsStays(t *testing.T) {
	w, _ := newWeb(map[string]answer{
		proxyList + "github.com/jackc/pgx/v5/@v/list":  {body: "v5.11.0\nv5.12.0\n"},
		proxyList + "go.opentelemetry.io/otel/@v/list": {body: "v1.47.0\nv1.48.0\n"},
	})
	var tidied []string
	w.Tidy = func(_ context.Context, goMod string) (string, string, error) {
		tidied = append(tidied, goMod)
		if strings.Contains(goMod, "pgx/v5 v5.12.0") {
			return "", "", errors.New("go mod tidy: exit status 1: dial tcp: lookup storage.googleapis.com: server misbehaving")
		}
		return goMod, "otel's go.sum\n", nil
	}
	files := map[string]string{"go.mod": goModWith("github.com/jackc/pgx/v5 v5.11.0", "go.opentelemetry.io/otel v1.47.0"), "go.sum": "main's go.sum\n"}
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	want := map[string]string{"go.mod": goModWith("github.com/jackc/pgx/v5 v5.11.0", "go.opentelemetry.io/otel v1.48.0"), "go.sum": "otel's go.sum\n"}
	if !reflect.DeepEqual(changed, want) {
		t.Errorf("changed %q, want %q", changed, want)
	}
	if want := []string{goModWith("github.com/jackc/pgx/v5 v5.12.0", "go.opentelemetry.io/otel v1.47.0"), want["go.mod"]}; !reflect.DeepEqual(tidied, want) {
		t.Errorf("tidied\n%q\nwant\n%q", tidied, want)
	}
	why := "go mod tidy: exit status 1: dial tcp: lookup storage.googleapis.com: server misbehaving"
	wantReport := Report{
		Moved:  []string{"go.opentelemetry.io/otel v1.47.0 → v1.48.0"},
		Failed: []string{"github.com/jackc/pgx v5.11.0 → v5.12.0: " + why},
		Groups: []Move{{Group: "go.opentelemetry.io", From: "v1.47.0", To: "v1.48.0", Modules: []string{"go.opentelemetry.io/otel"}}},
		Kept:   []Kept{{Move: Move{Group: "github.com/jackc/pgx", From: "v5.11.0", To: "v5.12.0", Modules: []string{"github.com/jackc/pgx/v5"}}, Why: why}},
	}
	if !reflect.DeepEqual(report, wantReport) {
		t.Errorf("report\n%#v\nwant\n%#v", report, wantReport)
	}
}

// A library moves within its major. The newest release of a newer major's
// module path is named and never taken.
func TestANewerMajorOfALibraryIsNamedAndNotTaken(t *testing.T) {
	w, _ := newWeb(map[string]answer{
		proxyList + "github.com/jackc/pgx/v5/@v/list": {body: "v5.11.0\nv5.12.0\n"},
		proxyList + "github.com/jackc/pgx/v6/@v/list": {body: "v6.0.0\nv6.0.1\nv6.1.0-rc.1\n"},
		proxyList + "gopkg.in/yaml.v3/@v/list":        {body: "v3.0.0\nv3.0.1\n"},
	})
	files := map[string]string{"go.mod": goModWith("github.com/jackc/pgx/v5 v5.11.0", "gopkg.in/yaml.v3 v3.0.1")}
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	if want := goModWith("github.com/jackc/pgx/v5 v5.12.0", "gopkg.in/yaml.v3 v3.0.1"); changed["go.mod"] != want {
		t.Errorf("go.mod\n%s\nwant\n%s", changed["go.mod"], want)
	}
	if want := []string{"github.com/jackc/pgx/v6 v6.0.1"}; !reflect.DeepEqual(report.Newer, want) {
		t.Errorf("newer %q, want %q", report.Newer, want)
	}
	if want := []Move{{"github.com/jackc/pgx", "v5.11.0", "v5.12.0", []string{"github.com/jackc/pgx/v5"}}}; !reflect.DeepEqual(report.Groups, want) {
		t.Errorf("groups %v, want %v", report.Groups, want)
	}
}

// A line of a part outside the cluster holds: the bump never moves it and
// names it when its maker has newer, a newer release for a file, a newer
// digest for an image whose tag is no version. Behind holds the lines the
// update round moves, a bootstrap image and a file, not the held image a
// chart pins.
func TestAHeldLineIsNamedWithItsNewestAndNotMoved(t *testing.T) {
	pinned, now := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	files := map[string]string{
		"upstream-images.txt": "docker.io/signoz/zookeeper:3.7.2@" + pinned + " hold\ndocker.io/library/debian:trixie-slim@" + pinned + " bootstrap hold\n",
		"upstream-files.txt":  "tofu v1.12.6 tofu_1.12.6_linux_amd64.tar.gz https://github.com/opentofu/opentofu/releases/download/v1.12.6/tofu_1.12.6_linux_amd64.tar.gz " + strings.Repeat("c", 64) + " hold\n",
	}
	w, _ := newWeb(map[string]answer{
		hub + "signoz/zookeeper/tags/list?n=1000":      tagList("3.7.2", "3.8.4"),
		hub + "library/debian/tags/list?n=1000":        tagList("trixie", "trixie-slim", "bookworm-slim"),
		hub + "library/debian/manifests/trixie-slim":   index(now),
		gh + "opentofu/opentofu/releases?per_page=100": releaseList("v1.14.0-beta1", "v1.13.11", "v1.12.13", "v1.12.6"),
	})
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	want := []string{
		"docker.io/signoz/zookeeper held at 3.7.2, newest 3.8.4",
		"docker.io/library/debian:trixie-slim held at " + pinned + ", newest " + now,
		"tofu held at v1.12.6, newest v1.13.11",
	}
	if len(changed) != 0 || len(report.Moved) != 0 || !reflect.DeepEqual(report.Held, want) {
		t.Errorf("changed %v, moved %q, held %q; want nothing changed and held %q", changed, report.Moved, report.Held, want)
	}
	behind := []Move{{Group: "docker.io/library/debian:trixie-slim", From: pinned, To: now}, {Group: "tofu", From: "v1.12.6", To: "v1.13.11"}}
	if !reflect.DeepEqual(report.Behind, behind) {
		t.Errorf("behind %+v, want %+v", report.Behind, behind)
	}
}

// DEBIAN_SNAPSHOT follows the Debian image the Dockerfiles build on: a
// Debian line no Dockerfile names takes its new digest and leaves it.
func TestADebianLineNoDockerfileNamesLeavesTheSnapshot(t *testing.T) {
	pinned, now := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	dockerfile := "ARG DEBIAN_SNAPSHOT=20261123T000000Z\nFROM docker.io/library/debian:bookworm-slim@sha256:" + strings.Repeat("c", 64) + "\n"
	files := map[string]string{"upstream-images.txt": "docker.io/library/debian:trixie-slim@" + pinned + " bootstrap\n", "Dockerfile": dockerfile}
	w, _ := newWeb(map[string]answer{
		hub + "library/debian/tags/list?n=1000":      tagList("trixie-slim", "bookworm-slim"),
		hub + "library/debian/manifests/trixie-slim": index(now),
	})
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	if want := map[string]string{"upstream-images.txt": "docker.io/library/debian:trixie-slim@" + now + " bootstrap\n"}; !reflect.DeepEqual(changed, want) {
		t.Errorf("changed %q, failed %q; want %q", changed, report.Failed, want)
	}
}

// heldLists are the held lines of a round: group kubernetes, etcd as Talos
// names it, the Talos installer, the local base's Debian, pause and tofu,
// each at the digest or sha256 of a's.
func heldLists(images, files string) map[string]string {
	return map[string]string{"upstream-images.txt": images, "upstream-files.txt": files,
		"Dockerfile": "ARG DEBIAN_SNAPSHOT=20261123T000000Z\nFROM docker.io/library/debian:bookworm-slim@sha256:" + strings.Repeat("9", 64) + "\n"}
}

// The held move takes a name:tag's tag exactly, with the tag's group, and
// a bare name's newest of its major: a newer minor of Kubernetes, a newer
// coredns than the tag it is named at, a newer major of Talos and of tofu
// stay. A line no name names stays unread, and
// the Debian line takes its digest and leaves the Dockerfiles' snapshot.
func TestAHeldMoveTakesTheNamedLinesAndTheirGroups(t *testing.T) {
	d := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	tofu := func(v string, sum string) string {
		return "tofu v" + v + " tofu_" + v + "_linux_amd64.tar.gz https://github.com/opentofu/opentofu/releases/download/v" + v + "/tofu_" + v + "_linux_amd64.tar.gz " + sum + " hold\n"
	}
	const body = "tofu v1.13.11\n"
	files := heldLists("registry.k8s.io/kube-apiserver:v1.37.0@"+d("a")+" bootstrap hold group kubernetes\n"+
		"ghcr.io/siderolabs/kubelet:v1.37.0@"+d("a")+" bootstrap hold group kubernetes\n"+
		"registry.k8s.io/etcd:3.7.1@"+d("a")+" bootstrap hold\n"+
		"registry.k8s.io/coredns/coredns:v1.14.7@"+d("a")+" bootstrap hold\n"+
		"factory.talos.dev/installer/abc:v1.14.1@"+d("a")+" bootstrap hold\n"+
		"docker.io/library/debian:trixie-slim@"+d("a")+" bootstrap hold\n"+
		"registry.k8s.io/pause:3.10.2@"+d("a")+" bootstrap hold\n", tofu("1.12.6", strings.Repeat("a", 64)))
	w, f := newWeb(map[string]answer{
		"GET https://registry.k8s.io/v2/kube-apiserver/tags/list?n=1000":                                      tagList("v1.37.0", "v1.37.1", "v1.37.4", "v1.38.0"),
		"GET https://registry.k8s.io/v2/kube-apiserver/manifests/v1.37.1":                                     index(d("b")),
		"GET https://ghcr.io/v2/siderolabs/kubelet/tags/list?n=1000":                                          tagList("v1.37.0", "v1.37.1", "v1.37.4", "v1.38.0"),
		"GET https://ghcr.io/v2/siderolabs/kubelet/manifests/v1.37.1":                                         index(d("c")),
		"GET https://registry.k8s.io/v2/etcd/tags/list?n=1000":                                                tagList("3.7.1", "3.7.4-0", "v3.7.4", "v3.7.5"),
		"GET https://registry.k8s.io/v2/etcd/manifests/v3.7.4":                                                index(d("d")),
		"GET https://registry.k8s.io/v2/coredns/coredns/tags/list?n=1000":                                     tagList("v1.14.7", "v1.15.0"),
		"GET https://registry.k8s.io/v2/coredns/coredns/manifests/v1.14.7":                                    index(d("a")),
		gh + "siderolabs/talos/releases?per_page=100":                                                         releaseList("v2.0.0", "v1.15.0-rc.0", "v1.14.8", "v1.14.1"),
		"GET https://factory.talos.dev/v2/installer/abc/manifests/v1.14.8":                                    index(d("e")),
		hub + "library/debian/tags/list?n=1000":                                                               tagList("trixie-slim", "bookworm-slim"),
		hub + "library/debian/manifests/trixie-slim":                                                          index(d("f")),
		gh + "opentofu/opentofu/releases?per_page=100":                                                        releaseList("v2.0.0", "v1.13.11", "v1.12.6"),
		"GET https://github.com/opentofu/opentofu/releases/download/v1.13.11/tofu_1.13.11_linux_amd64.tar.gz": {body: body},
	})
	changed, report := MoveHeld(context.Background(), w, files, nil, []string{
		"registry.k8s.io/kube-apiserver:v1.37.1", "registry.k8s.io/etcd:v3.7.4", "registry.k8s.io/coredns/coredns:v1.14.7", "factory.talos.dev/installer/abc", "docker.io/library/debian:trixie-slim", "tofu"})
	want := map[string]string{
		"upstream-images.txt": "registry.k8s.io/kube-apiserver:v1.37.1@" + d("b") + " bootstrap hold group kubernetes\n" +
			"ghcr.io/siderolabs/kubelet:v1.37.1@" + d("c") + " bootstrap hold group kubernetes\n" +
			"registry.k8s.io/etcd:v3.7.4@" + d("d") + " bootstrap hold\n" +
			"registry.k8s.io/coredns/coredns:v1.14.7@" + d("a") + " bootstrap hold\n" +
			"factory.talos.dev/installer/abc:v1.14.8@" + d("e") + " bootstrap hold\n" +
			"docker.io/library/debian:trixie-slim@" + d("f") + " bootstrap hold\n" +
			"registry.k8s.io/pause:3.10.2@" + d("a") + " bootstrap hold\n",
		"upstream-files.txt": tofu("1.13.11", sumOf(body)),
	}
	if !reflect.DeepEqual(changed, want) || len(report.Failed) != 0 {
		t.Errorf("changed\n%v\nfailed %q\nwant\n%v", changed, report.Failed, want)
	}
	moved := []string{
		"registry.k8s.io/kube-apiserver v1.37.0 → v1.37.1",
		"ghcr.io/siderolabs/kubelet v1.37.0 → v1.37.1",
		"registry.k8s.io/etcd 3.7.1 → v3.7.4",
		"factory.talos.dev/installer/abc v1.14.1 → v1.14.8",
		"docker.io/library/debian trixie-slim: a new digest",
		"tofu v1.12.6 → v1.13.11",
	}
	if !reflect.DeepEqual(report.Moved, moved) {
		t.Errorf("moved %q, want %q", report.Moved, moved)
	}
	for _, a := range f.asked {
		if strings.Contains(a, "pause") {
			t.Errorf("asked %s: a line no name names is not read", a)
		}
	}
}

// A held move refuses what it may not take, and moves nothing for it: a
// tag of a newer major, and before any lookup a name of no held line. A
// bump that names a held group leaves it.
func TestAHeldMoveRefusesANewerMajorAndAnUnheldName(t *testing.T) {
	d := "sha256:" + strings.Repeat("a", 64)
	files := heldLists("registry.k8s.io/etcd:3.7.1@"+d+" bootstrap hold\nregistry.k8s.io/kube-apiserver:v1.37.0@"+d+" bootstrap hold group kubernetes\ndocker.io/library/registry:3.0.0@"+d+"\n", "")
	answers := map[string]answer{
		"GET https://registry.k8s.io/v2/etcd/tags/list?n=1000":           tagList("3.7.1", "v4.0.0"),
		"GET https://registry.k8s.io/v2/kube-apiserver/tags/list?n=1000": tagList("v1.37.0", "v1.37.1"),
	}
	w, _ := newWeb(answers)
	changed, report := MoveHeld(context.Background(), w, files, nil, []string{"registry.k8s.io/etcd:v4.0.0"})
	if want := []string{"registry.k8s.io/etcd: v4.0.0 is no version of the major of 3.7.1, or older: name a tag of its major no older than 3.7.1"}; len(changed) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, failed %q; want nothing changed and %q", changed, report.Failed, want)
	}
	w, f := newWeb(answers)
	changed, report = MoveHeld(context.Background(), w, files, nil, []string{"registry.k8s.io/etcd", "docker.io/library/registry"})
	if want := []string{"docker.io/library/registry: no held line has this name: name a line as list prints it with held true"}; len(changed) != 0 || !reflect.DeepEqual(report.Failed, want) || len(f.asked) != 0 {
		t.Errorf("changed %v, failed %q, asked %q; want nothing changed or asked and %q", changed, report.Failed, f.asked, want)
	}
	w, _ = newWeb(answers)
	if changed, report = Bump(context.Background(), w, files, nil, []string{"kubernetes"}, Known{}); len(changed) != 0 || len(report.Moved) != 0 {
		t.Errorf("changed %v, moved %q: a bump moves no held group", changed, report.Moved)
	}
}

func digestOf(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// withManifests answers the manifest under base at each of tags with one digest, for a
// case that names the tag it must take by the line that comes out.
func withManifests(answers map[string]answer, base string, tags ...string) map[string]answer {
	for _, tag := range tags {
		answers[base+"/manifests/"+tag] = index(digestOf("b"))
	}
	return answers
}

// Talos and Kubernetes move one minor at a time, by one rule: from 1.37.0 a
// line of word step goes to the newest patch of 1.38 however far the makers
// are, and to the newest of 1.37 while 1.38 has none. A newer major stays.
func TestAStepLineMovesOneMinorAtATime(t *testing.T) {
	for name, tc := range map[string]struct {
		tags []string
		want string
	}{
		"two minors ahead":          {[]string{"v1.37.0", "v1.37.4", "v1.38.0", "v1.38.2", "v1.39.1"}, "v1.38.2"},
		"one minor ahead":           {[]string{"v1.37.0", "v1.37.4", "v1.38.0"}, "v1.38.0"},
		"the next minor is not out": {[]string{"v1.37.0", "v1.37.4", "v1.39.0"}, "v1.37.4"},
		"a newer major":             {[]string{"v1.37.0", "v2.0.0"}, "v1.37.0"},
	} {
		t.Run(name, func(t *testing.T) {
			lines := func(tag, d string) string {
				return "registry.k8s.io/kube-apiserver:" + tag + "@" + digestOf(d) + " bootstrap step group kubernetes\n" +
					"ghcr.io/siderolabs/kubelet:" + tag + "@" + digestOf(d) + " bootstrap step group kubernetes\n" +
					"factory.talos.dev/installer/abc:" + tag + "@" + digestOf(d) + " bootstrap step group talos\n" +
					"ghcr.io/siderolabs/talosctl:" + tag + "@" + digestOf(d) + " bootstrap step group talos\n"
			}
			answers := map[string]answer{
				"GET https://registry.k8s.io/v2/kube-apiserver/tags/list?n=1000": tagList(tc.tags...),
				"GET https://ghcr.io/v2/siderolabs/kubelet/tags/list?n=1000":     tagList(tc.tags...),
				"GET https://ghcr.io/v2/siderolabs/talosctl/tags/list?n=1000":    tagList(tc.tags...),
				gh + "siderolabs/talos/releases?per_page=100":                    releaseList(tc.tags...),
			}
			for _, image := range []string{"registry.k8s.io/v2/kube-apiserver", "ghcr.io/v2/siderolabs/kubelet", "ghcr.io/v2/siderolabs/talosctl", "factory.talos.dev/v2/installer/abc"} {
				withManifests(answers, "GET https://"+image, tc.tags...)
			}
			w, _ := newWeb(answers)
			changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": lines("v1.37.0", "b")}, nil, nil, Known{})
			got := changed["upstream-images.txt"]
			if want := lines(tc.want, "b"); tc.want != "v1.37.0" && got != want || tc.want == "v1.37.0" && got != "" || len(report.Failed) != 0 {
				t.Errorf("the lists hold\n%s\nfailed %q, want each line at %s", got, report.Failed, tc.want)
			}
		})
	}
}

// A held line of word step is named as behind with the version its next move
// goes to, the held move takes that one by its bare name, and a tag two
// minors ahead moves nothing.
func TestAHeldStepLineNamesAndTakesTheNextMinor(t *testing.T) {
	files := map[string]string{"upstream-images.txt": "registry.k8s.io/kube-apiserver:v1.37.0@" + digestOf("a") + " bootstrap hold step group kubernetes\n"}
	answers := withManifests(map[string]answer{
		"GET https://registry.k8s.io/v2/kube-apiserver/tags/list?n=1000": tagList("v1.37.0", "v1.38.2", "v1.39.1"),
	}, "GET https://registry.k8s.io/v2/kube-apiserver", "v1.38.2", "v1.39.1")
	w, _ := newWeb(answers)
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	if want := []Move{{Group: "registry.k8s.io/kube-apiserver", From: "v1.37.0", To: "v1.38.2"}}; len(changed) != 0 || !reflect.DeepEqual(report.Behind, want) {
		t.Errorf("changed %v, behind %+v; want nothing changed and behind %+v", changed, report.Behind, want)
	}
	w, _ = newWeb(answers)
	changed, report = MoveHeld(context.Background(), w, files, nil, []string{"registry.k8s.io/kube-apiserver"})
	if want := "registry.k8s.io/kube-apiserver:v1.38.2@" + digestOf("b") + " bootstrap hold step group kubernetes\n"; changed["upstream-images.txt"] != want || len(report.Failed) != 0 {
		t.Errorf("the held move gives %q, failed %q; want %q", changed["upstream-images.txt"], report.Failed, want)
	}
	w, _ = newWeb(answers)
	changed, report = MoveHeld(context.Background(), w, files, nil, []string{"registry.k8s.io/kube-apiserver:v1.39.1"})
	if want := []string{"group kubernetes: registry.k8s.io/kube-apiserver: v1.39.1 is past 1.38, the newest minor one move of its line may reach: name a tag of that minor first"}; len(changed) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, failed %q; want nothing changed and %q", changed, report.Failed, want)
	}
}

// A tool of the cluster follows the minor of the API server's line: to the
// newest patch of that minor, or of the newest one below it that its makers
// have, never past it and never back.
func TestAToolFollowsTheClustersMinor(t *testing.T) {
	for name, tc := range map[string]struct {
		cluster, tool string
		tags          []string
		want          string
	}{
		"the makers have the minor":        {"v1.38.0", "1.36.8", []string{"1.36.8", "1.36.9", "1.37.5", "1.38.0", "1.38.1", "1.39.0"}, "1.38.1"},
		"they have the one below":          {"v1.38.0", "1.36.8", []string{"1.36.8", "1.36.9", "1.37.4", "1.37.5", "1.39.0"}, "1.37.5"},
		"they have neither":                {"v1.38.0", "1.36.8", []string{"1.36.8", "1.36.9"}, "1.36.9"},
		"the tool is ahead of the cluster": {"v1.37.4", "1.38.1", []string{"1.37.5", "1.38.1", "1.38.4"}, "1.38.1"},
	} {
		t.Run(name, func(t *testing.T) {
			lines := func(tag string) string {
				return "docker.io/alpine/k8s:" + tag + "@" + digestOf("b") + " minor-of registry.k8s.io/kube-apiserver\n" +
					"registry.k8s.io/kube-apiserver:" + tc.cluster + "@" + digestOf("a") + " bootstrap hold step group kubernetes\n"
			}
			w, _ := newWeb(withManifests(map[string]answer{
				hub + "alpine/k8s/tags/list?n=1000":                              tagList(tc.tags...),
				"GET https://registry.k8s.io/v2/kube-apiserver/tags/list?n=1000": tagList(tc.cluster),
			}, hub+"alpine/k8s", tc.tags...))
			files := map[string]string{"upstream-images.txt": lines(tc.tool)}
			changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
			got, ok := changed["upstream-images.txt"]
			if !ok {
				got = files["upstream-images.txt"]
			}
			if got != lines(tc.want) || len(report.Failed) != 0 {
				t.Errorf("the list holds\n%s\nfailed %q, want the tool at %s", got, report.Failed, tc.want)
			}
		})
	}
}

// A line that follows an image no line names stays, and says what is wrong.
func TestALineThatFollowsNoLineStays(t *testing.T) {
	w, _ := newWeb(map[string]answer{hub + "alpine/k8s/tags/list?n=1000": tagList("1.36.8", "1.36.9")})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": "docker.io/alpine/k8s:1.36.8@" + digestOf("a") + " minor-of registry.k8s.io/kube-apiserver\n"}, nil, nil, Known{})
	want := []string{"docker.io/alpine/k8s:1.36.8@" + digestOf("a") + ": minor-of names registry.k8s.io/kube-apiserver, and no line of upstream-images.txt is that image"}
	if len(changed) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, failed %q; want nothing changed and %q", changed, report.Failed, want)
	}
}

// kubectl's binary has no list of versions, so it takes the version of the
// kubectl image in its group, and the Dockerfile's version and sum with it.
func TestKubectlsBinaryMovesWithItsImage(t *testing.T) {
	const body = "kubectl 1.38.1\n"
	const path = "https://git.aisoftwarefactory.world/api/packages/upstream/generic/kubectl/v${KUBECTL_VERSION}/kubectl"
	words := " minor-of registry.k8s.io/kube-apiserver group kubectl\n"
	files := func(v, d, sum string) map[string]string {
		return map[string]string{
			"upstream-images.txt": "docker.io/alpine/kubectl:" + v + "@" + digestOf(d) + words + "registry.k8s.io/kube-apiserver:v1.38.0@" + digestOf("a") + " bootstrap hold\n",
			"upstream-files.txt":  "kubectl v" + v + " kubectl https://dl.k8s.io/release/v" + v + "/bin/linux/amd64/kubectl " + sum + words,
			"Dockerfile.gate":     "ARG KUBECTL_VERSION=" + v + "\nADD --checksum=sha256:" + sum + " " + path + " /usr/local/bin/kubectl\n",
		}
	}
	w, _ := newWeb(map[string]answer{
		hub + "alpine/kubectl/tags/list?n=1000":                          tagList("1.36.4", "1.38.1", "1.39.0"),
		hub + "alpine/kubectl/manifests/1.38.1":                          index(digestOf("b")),
		"GET https://registry.k8s.io/v2/kube-apiserver/tags/list?n=1000": tagList("v1.38.0"),
		"GET https://dl.k8s.io/release/v1.38.1/bin/linux/amd64/kubectl":  {body: body},
	})
	changed, report := Bump(context.Background(), w, files("1.36.4", "a", strings.Repeat("c", 64)), nil, nil, Known{})
	if want := files("1.38.1", "b", sumOf(body)); !reflect.DeepEqual(changed, want) || len(report.Failed) != 0 {
		t.Errorf("changed\n%v\nfailed %q\nwant\n%v", changed, report.Failed, want)
	}
}

// kindOfUnit is one unit of each kind with main's version, one the finder saw
// three days ago and the newest, and what the files hold after a move to the
// older one.
type kindOfUnit struct {
	files         map[string]string
	answers       map[string]answer
	main, old, to []string // the pins
	after         map[string]string
	// gone are the answers of a maker that withdrew the older version
	gone map[string]answer
	why  string
}

func kindsOfUnits(t *testing.T) map[string]kindOfUnit {
	a, b, c, d := digestOf("a"), digestOf("b"), digestOf("c"), digestOf("d")
	const manifest = "HEAD https://registry-1.docker.io/v2/"
	line := func(v, sum string) string {
		return "gosec " + v + " gosec_" + v[1:] + ".tar.gz https://github.com/securego/gosec/releases/download/" + v + "/gosec_" + v[1:] + ".tar.gz " + sum + "\n"
	}
	file := func(v, sum string) string {
		return "gosec " + v + " https://github.com/securego/gosec/releases/download/" + v + "/gosec_" + v[1:] + ".tar.gz@sha256:" + sum
	}
	chart := func(v, sum string) string {
		return "https://github.com/SigNoz/charts/releases/download/signoz-" + v + "/signoz-" + v + ".tgz@sha256:" + sum
	}
	goPins := func(v, image, tarball string) []string {
		return []string{"docker.io/library/golang:" + v + "@sha256:" + image, "golang " + v + " https://go.dev/dl/go" + v + ".linux-amd64.tar.gz@sha256:" + tarball}
	}
	hex := func(s string) string { return strings.Repeat(s, 64) }
	pgdg := "RUN echo \"deb https://apt-archive.postgresql.org/pub/repos/apt bookworm-pgdg-archive main\"\n"
	npm := func(v string) map[string]string {
		return map[string]string{"opencode-plugin/package-lock.json": `{"packages":{"node_modules/toml":{"version":"` + v + `"}}}`, "opencode-plugin/package.json": "{}\n"}
	}
	goIndex := func(vs ...string) answer {
		return answer{body: `[{"version":"go` + strings.Join(vs, `","stable":true},{"version":"go`) + `","stable":true}]`}
	}
	return map[string]kindOfUnit{
		// the tag 3.1.1 was built again since: its older bytes are the ones seen
		"docker.io/library/alpine:3.1.0": {
			files: map[string]string{"upstream-images.txt": "docker.io/library/alpine:3.1.0@" + a + "\n", "Dockerfile": "FROM docker.io/library/alpine:3.1.0@" + a + "\n"},
			answers: map[string]answer{hub + "library/alpine/tags/list?n=1000": tagList("3.1.0", "3.1.1", "3.1.2"), hub + "library/alpine/manifests/3.1.2": index(c),
				hub + "library/alpine/manifests/3.1.1": index(d), manifest + "library/alpine/manifests/" + b: {}},
			main: []string{"docker.io/library/alpine:3.1.0@" + a}, old: []string{"docker.io/library/alpine:3.1.1@" + b}, to: []string{"docker.io/library/alpine:3.1.2@" + c},
			after: map[string]string{"upstream-images.txt": "docker.io/library/alpine:3.1.1@" + b + "\n", "Dockerfile": "FROM docker.io/library/alpine:3.1.1@" + b + "\n"},
			gone:  map[string]answer{hub + "library/alpine/tags/list?n=1000": tagList("3.1.0", "3.1.2")}, why: "its maker no longer offers docker.io/library/alpine:3.1.1@" + b,
		},
		"docker.io/library/debian:bookworm-slim": {
			files: map[string]string{"upstream-images.txt": "docker.io/library/debian:bookworm-slim@" + a + "\n", "Dockerfile": "ARG DEBIAN_SNAPSHOT=20261104T000000Z\nFROM docker.io/library/debian:bookworm-slim@" + a + "\n"},
			answers: map[string]answer{hub + "library/debian/tags/list?n=1000": tagList("bookworm-slim", "bookworm-20261104-slim", "bookworm-20261109-slim", "bookworm-20261123-slim"),
				hub + "library/debian/manifests/bookworm-slim": index(c), hub + "library/debian/manifests/bookworm-20261123-slim": index(c), hub + "library/debian/manifests/bookworm-20261109-slim": index(b),
				manifest + "library/debian/manifests/" + b: {}},
			main: []string{"docker.io/library/debian:bookworm-slim@" + a}, old: []string{"docker.io/library/debian:bookworm-slim@" + b}, to: []string{"docker.io/library/debian:bookworm-slim@" + c},
			after: map[string]string{"upstream-images.txt": "docker.io/library/debian:bookworm-slim@" + b + "\n", "Dockerfile": "ARG DEBIAN_SNAPSHOT=20261109T000000Z\nFROM docker.io/library/debian:bookworm-slim@" + b + "\n"},
			gone:  map[string]answer{manifest + "library/debian/manifests/" + b: {token: "none", challenge: "Bearer"}}, why: "docker.io/library/debian:bookworm-slim@" + b + ": HEAD",
		},
		"gosec v2.0.0": {
			files: map[string]string{"upstream-files.txt": line("v2.0.0", hex("a"))},
			answers: map[string]answer{gh + "securego/gosec/releases?per_page=100": releaseList("v2.0.2", "v2.0.1", "v2.0.0"),
				"GET https://github.com/securego/gosec/releases/download/v2.0.1/gosec_2.0.1.tar.gz": {body: "one"}, "GET https://github.com/securego/gosec/releases/download/v2.0.2/gosec_2.0.2.tar.gz": {body: "two"}},
			main: []string{file("v2.0.0", hex("a"))}, old: []string{file("v2.0.1", sumOf("one"))}, to: []string{file("v2.0.2", sumOf("two"))},
			after: map[string]string{"upstream-files.txt": line("v2.0.1", sumOf("one"))},
			gone:  map[string]answer{"GET https://github.com/securego/gosec/releases/download/v2.0.1/gosec_2.0.1.tar.gz": {body: "another"}}, why: "its maker replaced the files of this version since the finder saw it: " + file("v2.0.1", sumOf("another")) + ". Nothing moved. The new files wait 3 days, like a new version",
		},
		"https://github.com/SigNoz/charts/releases/download/signoz-0.1.0/signoz-0.1.0.tgz": {
			files: map[string]string{"upstream-images.txt": chart("0.1.0", hex("a")) + " helm\n"},
			answers: map[string]answer{gh + "SigNoz/charts/releases?per_page=100": releaseList("signoz-0.1.2", "signoz-0.1.1", "signoz-0.1.0"),
				"GET https://github.com/SigNoz/charts/releases/download/signoz-0.1.1/signoz-0.1.1.tgz": {body: "one"}, "GET https://github.com/SigNoz/charts/releases/download/signoz-0.1.2/signoz-0.1.2.tgz": {body: "two"}},
			main: []string{chart("0.1.0", hex("a"))}, old: []string{chart("0.1.1", sumOf("one"))}, to: []string{chart("0.1.2", sumOf("two"))},
			after: map[string]string{"upstream-images.txt": chart("0.1.1", sumOf("one")) + " helm\n"},
			gone:  map[string]answer{gh + "SigNoz/charts/releases?per_page=100": releaseList("signoz-0.1.2", "signoz-0.1.0")}, why: "its maker no longer offers " + chart("0.1.1", sumOf("one")),
		},
		"go": {
			files: goGroupAt("1.26.10", hex("a"), hex("a")),
			answers: map[string]answer{hub + "library/golang/tags/list?n=1000": tagList("1.26.10", "1.26.11", "1.26.12"), hub + "library/golang/manifests/1.26.12": index(c), manifest + "library/golang/manifests/" + b: {},
				"GET https://go.dev/dl/?mode=json&include=all": goIndex("1.26.12", "1.26.11", "1.26.10"), "GET https://go.dev/dl/go1.26.11.linux-amd64.tar.gz": {body: "one"}, "GET https://go.dev/dl/go1.26.12.linux-amd64.tar.gz": {body: "two"}},
			main: goPins("1.26.10", hex("a"), hex("a")), old: goPins("1.26.11", hex("b"), sumOf("one")), to: goPins("1.26.12", hex("c"), sumOf("two")),
			after: goGroupAt("1.26.11", hex("b"), sumOf("one")),
			gone:  map[string]answer{"GET https://go.dev/dl/?mode=json&include=all": goIndex("1.26.12", "1.26.10")}, why: "its maker no longer offers golang 1.26.11",
		},
		"go.opentelemetry.io": {
			files:   map[string]string{"go.mod": goModWith("go.opentelemetry.io/otel v1.1.0", "go.opentelemetry.io/otel/log v0.1.0")},
			answers: map[string]answer{proxyList + "go.opentelemetry.io/otel/@v/list": {body: "v1.1.0\nv1.1.1\nv1.1.2\n"}, proxyList + "go.opentelemetry.io/otel/log/@v/list": {body: "v0.1.0\nv0.1.1\nv0.1.2\n"}},
			main:    []string{"go.opentelemetry.io/otel v1.1.0", "go.opentelemetry.io/otel/log v0.1.0"}, old: []string{"go.opentelemetry.io/otel v1.1.1", "go.opentelemetry.io/otel/log v0.1.1"}, to: []string{"go.opentelemetry.io/otel v1.1.2", "go.opentelemetry.io/otel/log v0.1.2"},
			after: map[string]string{"go.mod": goModWith("go.opentelemetry.io/otel v1.1.1", "go.opentelemetry.io/otel/log v0.1.1")},
			gone:  map[string]answer{proxyList + "go.opentelemetry.io/otel/log/@v/list": {body: "v0.1.0\nv0.1.2\n"}}, why: "its maker no longer offers go.opentelemetry.io/otel/log v0.1.1",
		},
		PluginNPMGroup: {
			files: npm("3.0.0"), answers: map[string]answer{"GET https://registry.npmjs.org/toml": {body: `{"versions":{"3.0.0":{},"3.0.1":{},"3.0.2":{}}}`}},
			main: []string{"toml 3.0.0"}, old: []string{"toml 3.0.1"}, to: []string{"toml 3.0.2"},
			after: map[string]string{"opencode-plugin/package.json": "{\n  \"overrides\": {\n    \"toml\": \"3.0.1\"\n  }\n}\n"},
			gone:  map[string]answer{"GET https://registry.npmjs.org/toml": {body: `{"versions":{"3.0.0":{},"3.0.2":{}}}`}}, why: "its maker no longer offers toml 3.0.1",
		},
		PostgreSQL: {
			files:   map[string]string{"Dockerfile.sandbox": "ARG POSTGRESQL_VERSION=17.1-1\n" + pgdg},
			answers: map[string]answer{"GET https://apt.postgresql.org/pub/repos/apt/dists/bookworm-pgdg/main/binary-amd64/Packages.gz": {body: gzipped(t, "Package: postgresql-17\nVersion: 17.1-3\n")}},
			main:    []string{"Dockerfile.sandbox POSTGRESQL_VERSION=17.1-1"}, old: []string{"Dockerfile.sandbox POSTGRESQL_VERSION=17.1-2"}, to: []string{"Dockerfile.sandbox POSTGRESQL_VERSION=17.1-3"},
			after: map[string]string{"Dockerfile.sandbox": "ARG POSTGRESQL_VERSION=17.1-2\n" + pgdg},
		},
	}
}

// A unit of every kind names the pins of its newest version and of main's, and
// the newest version that the finder knows long enough. By that version's pins
// it moves to it, with each place that follows, and to no other bytes. A version
// that its maker withdrew is named no more, and a move to it changes nothing.
func TestAUnitOfEveryKindMovesToAnOlderVersionByItsPins(t *testing.T) {
	join := func(pins []string) string { return strings.Join(pins, "\n") }
	for unit, k := range kindsOfUnits(t) {
		t.Run(unit, func(t *testing.T) {
			bump := func(answers map[string]answer, known Known) (map[string]string, Report) {
				w, _ := newWeb(answers)
				return Bump(context.Background(), w, k.files, nil, []string{unit}, known)
			}
			// the unit had another name when the finder saw these
			seen := map[string][]Seen{"its older name": {{To: "new", Pins: join(k.to)}, {To: "old", Pins: join(k.old), Old: true}, {To: "main", Pins: join(k.main), Old: true}, {To: "before", Pins: "x", Old: true}}}
			_, report := bump(k.answers, Known{Seen: seen})
			want := Exact{Pins: join(k.to), Main: join(k.main), Aged: &Seen{To: "old", Pins: join(k.old), Old: true}}
			if got := report.Exact[unit]; !reflect.DeepEqual(got, want) {
				t.Fatalf("exact %+v (aged %+v), want %+v; failed %q", got, got.Aged, want, report.Failed)
			}
			// main's own version is the newest the finder knows long enough
			_, report = bump(k.answers, Known{Seen: map[string][]Seen{unit: seen["its older name"][2:]}})
			if got := report.Exact[unit]; got.Aged != nil {
				t.Errorf("aged %+v, want none newer than main's", got.Aged)
			}

			pinned := Known{Pins: map[string]string{unit: join(k.old)}}
			changed, report := bump(k.answers, pinned)
			if !reflect.DeepEqual(changed, k.after) || len(report.Groups) != 1 {
				t.Errorf("changed %q, groups %v, failed %q; want %q", changed, report.Groups, report.Failed, k.after)
			}
			if k.gone == nil {
				return
			}
			answers := maps.Clone(k.answers)
			maps.Copy(answers, k.gone)
			if changed, report = bump(answers, pinned); len(changed) != 0 || len(report.Kept) != 1 || !strings.Contains(report.Kept[0].Why, k.why) {
				t.Errorf("withdrawn: changed %q, kept %+v; want nothing moved and %q", changed, report.Kept, k.why)
			}
		})
	}
}

// A version that its registry no longer has gives way to an older one. One that
// the registry cannot be asked about does not: it may stand there still, and an
// open card would go back.
func TestARegistryThatIsAwayBringsNoOlderVersion(t *testing.T) {
	a, b, c, d := digestOf("a"), digestOf("b"), digestOf("c"), digestOf("d")
	const unit = "docker.io/library/alpine:3.1.0"
	ref := func(tag, digest string) string { return "docker.io/library/alpine:" + tag + "@" + digest }
	head := func(digest string) string {
		return "HEAD https://registry-1.docker.io/v2/library/alpine/manifests/" + digest
	}
	older := &Seen{To: "3.1.1", Pins: ref("3.1.1", c), Old: true}
	for name, tc := range map[string]struct {
		newer  map[string]answer
		want   *Seen
		failed int
	}{
		"gone": {want: older},
		"away": {newer: map[string]answer{head(b): {token: "none", challenge: "Bearer"}}, failed: 1},
	} {
		t.Run(name, func(t *testing.T) {
			answers := map[string]answer{hub + "library/alpine/tags/list?n=1000": tagList("3.1.0", "3.1.1", "3.1.2", "3.1.3"), hub + "library/alpine/manifests/3.1.3": index(d), head(c): {}}
			maps.Copy(answers, tc.newer)
			w, _ := newWeb(answers)
			_, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": ref("3.1.0", a) + "\n"}, nil, nil,
				Known{Seen: map[string][]Seen{unit: {{To: "3.1.2", Pins: ref("3.1.2", b), Old: true}, *older, {To: "3.1.0", Pins: ref("3.1.0", a), Old: true}}}})
			if got := report.Exact[unit].Aged; !reflect.DeepEqual(got, tc.want) || len(report.Failed) != tc.failed {
				t.Errorf("aged %+v, failed %q; want %+v and %d failed", got, report.Failed, tc.want, tc.failed)
			}
		})
	}
}

// Main took another place for the unit since the card was filed, so the card's
// pins no longer fit: nothing moves, and the reason says what comes next.
func TestPinsThatNoLongerFitTheUnitMoveNothing(t *testing.T) {
	k := kindsOfUnits(t)["go"]
	w, _ := newWeb(k.answers)
	changed, report := Bump(context.Background(), w, k.files, nil, []string{"go"}, Known{Pins: map[string]string{"go": k.old[0]}})
	const want = "main changed this unit since the card was filed: it now has 2 pinned places, and the card names 1. The next run files a new card"
	if len(changed) != 0 || len(report.Kept) != 1 || !strings.Contains(report.Kept[0].Why, want) {
		t.Fatalf("changed %q, kept %+v; want nothing moved and %q", changed, report.Kept, want)
	}
}

const talosAt = "GET https://raw.githubusercontent.com/siderolabs/talos/"

// talosRelease is Talos's source at tag, cut to the lines that name its images, as
// v1.15.0 has them, and the manifests of the images it names.
func talosRelease(answers map[string]answer, tag, kubernetes, etcd, coredns, pause string) {
	answers[talosAt+tag+"/pkg/machinery/constants/constants.go"] = answer{body: `package constants

const (
	// DefaultKubernetesVersion is the default target version of the control plane.
	// renovate: datasource=github-releases depName=kubernetes/kubernetes
	DefaultKubernetesVersion = "` + kubernetes + `"

	// KubeletImage is the enforced kubelet image to use.
	KubeletImage = "ghcr.io/siderolabs/kubelet"
	KubeProxyImage = "registry.k8s.io/kube-proxy"
	KubernetesAPIServerImage = "registry.k8s.io/kube-apiserver"
	KubernetesControllerManagerImage = "registry.k8s.io/kube-controller-manager"
	KubernetesSchedulerImage = "registry.k8s.io/kube-scheduler"
	CoreDNSImage = "registry.k8s.io/coredns/coredns"
	DefaultCoreDNSVersion = "` + coredns + `"
	DefaultEtcdVersion = "` + etcd + `"
	EtcdImage = "registry.k8s.io/etcd"
	FailurePauseTimeout = 35 * time.Minute
)
`}
	answers[talosAt+tag+"/pkg/images/list.go"] = answer{body: "package images\n\nconst DefaultSandboxImage = \"registry.k8s.io/pause:" + pause + "\"\n"}
	for image, v := range map[string]string{"ghcr.io/v2/siderolabs/talosctl": tag, "factory.talos.dev/v2/installer/abc": tag,
		"registry.k8s.io/v2/kube-apiserver": "v" + kubernetes, "registry.k8s.io/v2/kube-scheduler": "v" + kubernetes, "ghcr.io/v2/siderolabs/kubelet": "v" + kubernetes,
		"registry.k8s.io/v2/etcd": etcd, "registry.k8s.io/v2/coredns/coredns": coredns, "registry.k8s.io/v2/pause": pause} {
		withManifests(answers, "GET https://"+image, v)
		answers["HEAD https://"+image+"/manifests/"+digestOf("b")] = answer{}
	}
}

// nodeLines are the lists' lines of the nodes, the followers first as the list has
// them, at digest d and with hold on Talos and on its followers where asked.
func nodeLines(d, talos, kubernetes, etcd, coredns, pause, holdTalos, hold string) string {
	line := func(ref, words string) string {
		return ref + "@" + digestOf(d) + " bootstrap " + words + "\n"
	}
	named := hold + "named-by ghcr.io/siderolabs/talosctl"
	return line("registry.k8s.io/kube-apiserver:v"+kubernetes, named) +
		line("registry.k8s.io/kube-scheduler:v"+kubernetes, named) +
		line("registry.k8s.io/coredns/coredns:"+coredns, named) +
		line("registry.k8s.io/etcd:"+etcd, named) +
		line("registry.k8s.io/pause:"+pause, named) +
		line("ghcr.io/siderolabs/kubelet:v"+kubernetes, named) +
		line("factory.talos.dev/installer/abc:"+talos, holdTalos+"step group talos") +
		line("ghcr.io/siderolabs/talosctl:"+talos, holdTalos+"step group talos")
}

// talosTags are the makers' lists, with Talos at tags and a Kubernetes and an etcd
// newer than any release of Talos names.
func talosTags(tags ...string) map[string]answer {
	return map[string]answer{
		gh + "siderolabs/talos/releases?per_page=100":                 releaseList(tags...),
		"GET https://ghcr.io/v2/siderolabs/talosctl/tags/list?n=1000": tagList(tags...),
		"GET https://ghcr.io/v2/siderolabs/kubelet/tags/list?n=1000":  tagList("v1.38.0", "v1.38.2", "v1.38.9"),
		"GET https://registry.k8s.io/v2/etcd/tags/list?n=1000":        tagList("v3.7.5", "v3.7.6", "v3.7.9"),
	}
}

func images(list string) map[string]string { return map[string]string{imagesList: list} }

// before and after are the nodes at Talos v1.15.0 and at v1.15.2, which names
// Kubernetes 1.38.2, etcd v3.7.6, coredns v1.15.1 and pause 3.10.3.
func before(holdTalos, hold string) string {
	return nodeLines("a", "v1.15.0", "1.38.0", "v3.7.5", "v1.15.0", "3.10.2", holdTalos, hold)
}

func after(holdTalos, hold string) string {
	return nodeLines("b", "v1.15.2", "1.38.2", "v3.7.6", "v1.15.1", "3.10.3", holdTalos, hold)
}

func talosWeb() map[string]answer {
	a := talosTags("v1.15.0", "v1.15.1", "v1.15.2")
	talosRelease(a, "v1.15.2", "1.38.2", "v3.7.6", "v1.15.1", "3.10.3")
	return a
}

// A Talos release brings the versions it names, in one move, though Kubernetes
// 1.38.9 and etcd v3.7.9 exist. Nobody asks for the versions of those lines.
func TestATalosReleaseMovesTheLinesItNames(t *testing.T) {
	w, f := newWeb(talosWeb())
	changed, report := Bump(context.Background(), w, images(before("", "")), nil, nil, Known{})
	if changed[imagesList] != after("", "") || len(report.Failed) != 0 || !reflect.DeepEqual(report.Groups, []Move{{Group: "talos", From: "v1.15.0", To: "v1.15.2"}}) {
		t.Errorf("the list holds\n%s\nfailed %q, moves %+v; want\n%s", changed[imagesList], report.Failed, report.Groups, after("", ""))
	}
	for _, a := range f.asked {
		if strings.Contains(a, "kubelet/tags") || strings.Contains(a, "etcd/tags") {
			t.Errorf("asked %s: a line that follows Talos has no version of its own to look for", a)
		}
	}
}

// Talos at its newest release leaves its lines, whatever their own makers have, and
// its release is not read again.
func TestANewerKubernetesAloneMovesNothing(t *testing.T) {
	list := nodeLines("b", "v1.15.0", "1.38.0", "v3.7.5", "v1.15.0", "3.10.2", "", "")
	a := talosTags("v1.15.0")
	withManifests(a, "GET https://ghcr.io/v2/siderolabs/talosctl", "v1.15.0")
	withManifests(a, "GET https://factory.talos.dev/v2/installer/abc", "v1.15.0")
	w, _ := newWeb(a)
	if changed, report := Bump(context.Background(), w, images(list), nil, nil, Known{}); len(changed) != 0 || len(report.Failed) != 0 || len(report.Groups) != 0 {
		t.Errorf("changed %q, failed %q, moves %+v; want nothing", changed, report.Failed, report.Groups)
	}
}

// A release that does not name a version for each line moves none of them, Talos
// neither, and the text says which one and why.
func TestATalosReleaseThatNamesNoVersionForALineMovesNothing(t *testing.T) {
	list := talosAt + "v1.15.2/pkg/images/list.go"
	for name, tc := range map[string]struct {
		edit func(map[string]answer)
		why  string
	}{
		"no pause": {func(a map[string]answer) { a[list] = answer{body: "package images\n"} }, "Talos v1.15.2 names no version of registry.k8s.io/pause"},
		"an older etcd": {func(a map[string]answer) { talosRelease(a, "v1.15.2", "1.38.2", "v3.7.4", "v1.15.1", "3.10.3") },
			"Talos v1.15.2 names v3.7.4 of registry.k8s.io/etcd, which is older than v3.7.5 on the list"},
		"no source": {func(a map[string]answer) { delete(a, list) },
			"the versions that Talos v1.15.2 names: " + strings.TrimSpace(list) + ": 404 Not Found no recorded answer"},
		"a version its registry lacks": {func(a map[string]answer) { delete(a, "GET https://registry.k8s.io/v2/etcd/manifests/v3.7.6") },
			"registry.k8s.io/etcd:v3.7.5@" + digestOf("a") + ": GET https://registry.k8s.io/v2/etcd/manifests/v3.7.6: 404 Not Found no recorded answer"},
	} {
		t.Run(name, func(t *testing.T) {
			answers := talosWeb()
			tc.edit(answers)
			w, _ := newWeb(answers)
			changed, report := Bump(context.Background(), w, images(before("", "")), nil, nil, Known{})
			if len(changed) != 0 || !reflect.DeepEqual(report.Failed, []string{"group talos: " + tc.why}) || !strings.Contains(report.Text(), tc.why) {
				t.Errorf("changed %q, failed %q; want nothing and %q", changed, report.Failed, tc.why)
			}
		})
	}
}

// hold on Talos holds its followers, and hold on one follower holds Talos. The held
// lines are named with what the next move takes, which the held move of Talos's
// name then writes.
func TestAHeldTalosHoldsTheLinesItNames(t *testing.T) {
	behind := func(from, to string, names ...string) (out []Move) {
		for _, n := range names {
			out = append(out, Move{Group: n, From: from, To: to})
		}
		return out
	}
	followers := append(append(append(behind("v1.38.0", "v1.38.2", "registry.k8s.io/kube-apiserver", "registry.k8s.io/kube-scheduler"),
		Move{Group: "registry.k8s.io/coredns/coredns", From: "v1.15.0", To: "v1.15.1"}, Move{Group: "registry.k8s.io/etcd", From: "v3.7.5", To: "v3.7.6"}),
		Move{Group: "registry.k8s.io/pause", From: "3.10.2", To: "3.10.3"}), behind("v1.38.0", "v1.38.2", "ghcr.io/siderolabs/kubelet")...)
	talos := behind("v1.15.0", "v1.15.2", "factory.talos.dev/installer/abc", "ghcr.io/siderolabs/talosctl")
	for name, tc := range map[string]struct {
		talos, rest string
		behind      []Move
	}{
		"both hold":          {"hold ", "hold ", append(talos, followers...)},
		"Talos holds":        {"hold ", "", append(talos, followers...)},
		"the followers hold": {"", "hold ", followers},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := newWeb(talosWeb())
			changed, report := Bump(context.Background(), w, images(before(tc.talos, tc.rest)), nil, nil, Known{})
			if len(changed) != 0 || len(report.Failed) != 0 || !reflect.DeepEqual(report.Behind, tc.behind) {
				t.Errorf("changed %q, failed %q, behind %+v; want nothing and %+v", changed, report.Failed, report.Behind, tc.behind)
			}
		})
	}
	w, _ := newWeb(talosWeb())
	changed, report := MoveHeld(context.Background(), w, images(before("hold ", "hold ")), nil, []string{"factory.talos.dev/installer/abc:v1.15.2"})
	if changed[imagesList] != after("hold ", "hold ") || len(report.Failed) != 0 {
		t.Errorf("the held move gives\n%s\nfailed %q; want\n%s", changed[imagesList], report.Failed, after("hold ", "hold "))
	}
	w, f := newWeb(talosWeb())
	changed, report = MoveHeld(context.Background(), w, images(before("hold ", "hold ")), nil, []string{"registry.k8s.io/etcd:v3.7.9"})
	if want := []string{"registry.k8s.io/etcd:v3.7.9: this line takes the version that the release of ghcr.io/siderolabs/talosctl names: name that line, and this one moves with it"}; len(changed) != 0 || !reflect.DeepEqual(report.Failed, want) || len(f.asked) != 0 {
		t.Errorf("changed %q, failed %q after %q; want nothing, %q and no lookup", changed, report.Failed, f.asked, want)
	}
}

// A held Talos at its newest release has nothing behind, whatever Kubernetes's own
// makers have, and one whose release, or whose versions, nobody can read says so.
func TestAHeldTalosNamesNoVersionThatItsNextMoveDoesNotTake(t *testing.T) {
	w, _ := newWeb(talosTags("v1.15.0"))
	if _, report := Bump(context.Background(), w, images(before("hold ", "hold ")), nil, nil, Known{}); len(report.Behind) != 0 || len(report.Held) != 0 || report.HeldKept != 8 {
		t.Errorf("behind %+v, held %q, %d kept; want the 8 lines counted alone", report.Behind, report.Held, report.HeldKept)
	}
	answers := talosWeb()
	delete(answers, talosAt+"v1.15.2/pkg/images/list.go")
	w, _ = newWeb(answers)
	_, report := Bump(context.Background(), w, images(before("hold ", "hold ")), nil, nil, Known{})
	if len(report.Behind) != 2 || len(report.Held) != 3 || !strings.HasPrefix(report.Held[2], "what follows ghcr.io/siderolabs/talosctl: not looked up: the versions that Talos v1.15.2 names: ") {
		t.Errorf("behind %+v, held %q; want the two lines of Talos and why the others are unknown", report.Behind, report.Held)
	}
	answers = talosWeb()
	delete(answers, gh+"siderolabs/talos/releases?per_page=100")
	w, _ = newWeb(answers)
	_, report = Bump(context.Background(), w, images(before("hold ", "hold ")), nil, nil, Known{})
	if len(report.Behind) != 1 || len(report.Held) != 3 || report.Held[2] != "what follows ghcr.io/siderolabs/talosctl: not looked up, since the lookup of its group failed" {
		t.Errorf("behind %+v, held %q; want talosctl alone and why the others are unknown", report.Behind, report.Held)
	}
}

// The version that is old enough brings what it names itself, not what the newest
// names, and a card's pins move the lines to it. When the source of Talos cannot be read, no
// older version takes its place.
func TestTheLinesFollowAnOlderTalosByItsPins(t *testing.T) {
	at := func(d, talos, kubernetes, etcd string) string {
		var refs []string
		list := strings.Split(strings.TrimSpace(nodeLines(d, talos, kubernetes, etcd, "v1.15.0", "3.10.2", "", "")), "\n")
		for _, l := range append(list[6:], list[:6]...) {
			refs = append(refs, strings.Fields(l)[0])
		}
		return strings.Join(refs, "\n")
	}
	answers := talosWeb()
	talosRelease(answers, "v1.15.1", "1.38.1", "v3.7.5", "v1.15.0", "3.10.2")
	mid, oldest := &Seen{To: "v1.15.1", Pins: at("b", "v1.15.1", "1.38.1", "v3.7.5"), Old: true}, Seen{To: "v1.15.0", Pins: at("a", "v1.15.0", "1.38.0", "v3.7.5"), Old: true}
	w, _ := newWeb(answers)
	_, report := Bump(context.Background(), w, images(before("", "")), nil, nil, Known{Seen: map[string][]Seen{"talos": {{To: "v1.15.2", Pins: "x"}, *mid, oldest}}})
	if got := report.Exact["talos"]; got.Main != oldest.Pins || !reflect.DeepEqual(got.Aged, mid) {
		t.Errorf("exact %+v, failed %q; want main %q and aged %+v", got, report.Failed, oldest.Pins, mid)
	}
	w, _ = newWeb(answers)
	changed, report := Bump(context.Background(), w, images(before("", "")), nil, []string{"talos"}, Known{Pins: map[string]string{"talos": mid.Pins}})
	if want := nodeLines("b", "v1.15.1", "1.38.1", "v3.7.5", "v1.15.0", "3.10.2", "", ""); changed[imagesList] != want {
		t.Errorf("by its pins the list holds\n%s\nfailed %q; want\n%s", changed[imagesList], report.Failed, want)
	}
	away := maps.Clone(answers)
	away[talosAt+"v1.15.1/pkg/images/list.go"] = answer{token: "none", challenge: "Bearer"}
	w, _ = newWeb(away)
	_, report = Bump(context.Background(), w, images(before("", "")), nil, nil, Known{Seen: map[string][]Seen{"talos": {{To: "v1.15.2", Pins: "x"}, *mid, oldest}}})
	if report.Exact["talos"].Aged != nil || len(report.Failed) != 1 || !strings.HasPrefix(report.Failed[0], "talos: the versions that Talos v1.15.1 names: ") {
		t.Errorf("aged %+v, failed %q; want none and the read that failed", report.Exact["talos"].Aged, report.Failed)
	}
}

// Only the releases of Talos, Cilium and Flux are read, so a line that follows another image stays with it.
func TestALineThatFollowsAnotherImageStays(t *testing.T) {
	w, _ := newWeb(nil)
	list := "docker.io/signoz/signoz:v0.153.0@" + digestOf("a") + "\ndocker.io/signoz/zookeeper:3.7.2@" + digestOf("a") + " named-by docker.io/signoz/signoz\n"
	changed, report := Bump(context.Background(), w, images(list), nil, nil, Known{})
	if want := "docker.io/signoz/zookeeper carries named-by docker.io/signoz/signoz, and only a release of flux2 or ghcr.io/siderolabs/talosctl or quay.io/cilium/cilium is read for the versions it names"; len(changed) != 0 || len(report.Failed) == 0 || !strings.Contains(report.Failed[0], want) {
		t.Errorf("changed %q, failed %q; want nothing and %q", changed, report.Failed, want)
	}
}

// ciliumLines are Cilium's lines at digest d: the envoy line follows the image, and
// the chart and the operator are in its group.
func ciliumLines(d, v, envoy, hold string) string {
	line := func(ref, words string) string { return ref + "@" + digestOf(d) + " bootstrap " + hold + words + "\n" }
	return line("quay.io/cilium/cilium:v"+v, "step group cilium") +
		line("quay.io/cilium/cilium-envoy:"+envoy, "named-by quay.io/cilium/cilium") +
		line("quay.io/cilium/operator-generic:v"+v, "step group cilium") +
		line("quay.io/cilium/charts/cilium:"+v, "step group cilium")
}

// The envoy tags of Cilium v1.20.5 and v1.20.6, one version and two builds, and
// later ones that no release names.
const (
	envoyOf5  = "v1.39.6-1794557904-dee711ff0e84b106edd0abcdd71961af1b870359"
	envoyOf6  = "v1.39.6-1797429936-be3ad306cce229ce1db92133f22896ce20ebaae8"
	envoyNext = "v1.39.7-1798000000-ffffffffffffffffffffffffffffffffffffffff"
	ciliumSrc = "GET https://raw.githubusercontent.com/cilium/cilium/v1.20.6/install/kubernetes/cilium/values.yaml"
)

// ciliumWeb is Cilium at the versions vs, whose release v1.20.6 has values.
func ciliumWeb(values string, vs ...string) map[string]answer {
	var tags []string
	for _, v := range vs {
		tags = append(tags, "v"+v)
	}
	a := map[string]answer{
		quay + "cilium/cilium/tags/list?n=1000":           tagList(tags...),
		quay + "cilium/operator-generic/tags/list?n=1000": tagList(tags...),
		quay + "cilium/charts/cilium/tags/list?n=1000":    tagList(vs...),
		quay + "cilium/cilium-envoy/tags/list?n=1000":     tagList(envoyOf5, envoyOf6, envoyNext),
		ciliumSrc: {body: values},
	}
	withManifests(a, "GET https://quay.io/v2/cilium/cilium", tags...)
	withManifests(a, "GET https://quay.io/v2/cilium/operator-generic", tags...)
	withManifests(a, "GET https://quay.io/v2/cilium/charts/cilium", vs...)
	withManifests(a, "GET https://quay.io/v2/cilium/cilium-envoy", envoyOf5, envoyOf6, envoyNext)
	return a
}

// ciliumValues are the lines of the chart's values that name images, as v1.20.6 has
// them, with envoy at tag.
func ciliumValues(tag string) string {
	return `image:
  repository: "quay.io/cilium/cilium"
  tag: "v1.20.6"
envoy:
  # -- Envoy container image.
  image:
    # @schema
    override: ~
    repository: "quay.io/cilium/cilium-envoy"
    tag: "` + tag + `"
    pullPolicy: "IfNotPresent"
`
}

// A Cilium release takes the envoy line to the tag it names, though a newer envoy
// exists, with the operator and the chart, in one move.
func TestACiliumReleaseMovesTheEnvoyItNames(t *testing.T) {
	w, _ := newWeb(ciliumWeb(ciliumValues(envoyOf6), "1.20.5", "1.20.6"))
	changed, report := Bump(context.Background(), w, images(ciliumLines("a", "1.20.5", envoyOf5, "")), nil, nil, Known{})
	if want := ciliumLines("b", "1.20.6", envoyOf6, ""); changed[imagesList] != want || !reflect.DeepEqual(report.Groups, []Move{{Group: "cilium", From: "v1.20.5", To: "v1.20.6"}}) {
		t.Errorf("the list holds\n%s\nfailed %q, moves %+v; want\n%s", changed[imagesList], report.Failed, report.Groups, want)
	}
	// a newer envoy alone
	w, _ = newWeb(ciliumWeb("", "1.20.6"))
	if changed, report := Bump(context.Background(), w, images(ciliumLines("b", "1.20.6", envoyOf6, "")), nil, nil, Known{}); len(changed) != 0 || len(report.Failed) != 0 {
		t.Errorf("a newer envoy alone: changed %q, failed %q; want nothing", changed, report.Failed)
	}
}

// A release that names no envoy, an older version of it or an older build of the
// same version moves nothing, and the text says why.
func TestACiliumReleaseWithoutAFittingEnvoyMovesNothing(t *testing.T) {
	for name, tc := range map[string]struct{ values, listed, why string }{
		"no tag":           {"envoy:\n  enabled: true\n", envoyOf5, "Cilium v1.20.6 names no version of quay.io/cilium/cilium-envoy"},
		"an empty tag":     {ciliumValues(""), envoyOf5, "Cilium v1.20.6 names no version of quay.io/cilium/cilium-envoy"},
		"no yaml":          {"envoy: [", envoyOf5, "the versions that Cilium v1.20.6 names: GET https://raw.githubusercontent.com/cilium/cilium/v1.20.6/install/kubernetes/cilium/values.yaml: yaml: "},
		"an older build":   {ciliumValues(envoyOf5), envoyOf6, "Cilium v1.20.6 names " + envoyOf5 + " of quay.io/cilium/cilium-envoy, which is older than " + envoyOf6 + " on the list"},
		"an older version": {ciliumValues(envoyOf6), envoyNext, "Cilium v1.20.6 names " + envoyOf6 + " of quay.io/cilium/cilium-envoy, which is older than " + envoyNext + " on the list"},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := newWeb(ciliumWeb(tc.values, "1.20.5", "1.20.6"))
			changed, report := Bump(context.Background(), w, images(ciliumLines("a", "1.20.5", tc.listed, "")), nil, nil, Known{})
			if len(changed) != 0 || len(report.Failed) != 1 || !strings.HasPrefix(report.Failed[0], "group cilium: "+tc.why) || !strings.Contains(report.Text(), tc.why) {
				t.Errorf("changed %q, failed %q; want nothing and %q", changed, report.Failed, tc.why)
			}
		})
	}
}

// hold keeps Cilium and its envoy, the list names what the next move takes, and the
// held move of Cilium's name writes it.
func TestAHeldCiliumHoldsItsEnvoy(t *testing.T) {
	files := images(ciliumLines("a", "1.20.5", envoyOf5, "hold "))
	w, _ := newWeb(ciliumWeb(ciliumValues(envoyOf6), "1.20.5", "1.20.6"))
	changed, report := Bump(context.Background(), w, files, nil, nil, Known{})
	want := []Move{{Group: "quay.io/cilium/cilium", From: "v1.20.5", To: "v1.20.6"}, {Group: "quay.io/cilium/operator-generic", From: "v1.20.5", To: "v1.20.6"},
		{Group: "quay.io/cilium/charts/cilium", From: "1.20.5", To: "1.20.6"}, {Group: "quay.io/cilium/cilium-envoy", From: envoyOf5, To: envoyOf6}}
	if len(changed) != 0 || len(report.Failed) != 0 || !reflect.DeepEqual(report.Behind, want) {
		t.Errorf("changed %q, failed %q, behind %+v; want nothing and %+v", changed, report.Failed, report.Behind, want)
	}
	w, _ = newWeb(ciliumWeb(ciliumValues(envoyOf6), "1.20.5", "1.20.6"))
	changed, report = MoveHeld(context.Background(), w, files, nil, []string{"quay.io/cilium/cilium:v1.20.6"})
	if want := ciliumLines("b", "1.20.6", envoyOf6, "hold "); changed[imagesList] != want {
		t.Errorf("the held move gives\n%s\nfailed %q; want\n%s", changed[imagesList], report.Failed, want)
	}
}

// fluxLists are Flux's lines at digest d: the release's file, of sha256 sum, leads the
// controllers, whose versions are source's and helm's.
func fluxLists(d, v, sum, source, helm, hold string) map[string]string {
	return map[string]string{
		filesList: "flux2 v" + v + " install.yaml https://github.com/fluxcd/flux2/releases/download/v" + v + "/install.yaml " + sum + strings.TrimSuffix(" "+hold, " ") + "\n",
		imagesList: "ghcr.io/fluxcd/source-controller:" + source + "@" + digestOf(d) + " bootstrap " + hold + "named-by flux2\n" +
			"ghcr.io/fluxcd/helm-controller:" + helm + "@" + digestOf(d) + " bootstrap " + hold + "named-by flux2\n",
	}
}

const (
	fluxNext = "GET https://github.com/fluxcd/flux2/releases/download/v2.10.2/install.yaml"
	fluxHub  = "GET https://ghcr.io/v2/fluxcd/"
)

// fluxInstall is an install.yaml as v2.10.2 has it: a Deployment for each controller,
// one that no list holds, and other objects that name images.
func fluxInstall(source, helm string) string {
	deployment := func(name, image string) string {
		return "---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: " + name + "\nspec:\n  template:\n    spec:\n      containers:\n      - name: manager\n        image: " + image + "\n"
	}
	return "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: flux-system\n" +
		deployment("source-controller", "ghcr.io/fluxcd/source-controller:"+source) + deployment("helm-controller", "ghcr.io/fluxcd/helm-controller:"+helm) +
		deployment("source-watcher", "ghcr.io/fluxcd/source-watcher:v2.3.2") +
		"---\nkind: DaemonSet\nmetadata:\n  name: source-controller\nspec:\n  template:\n    spec:\n      containers:\n      - image: ghcr.io/fluxcd/source-controller:v9.9.9\n"
}

// fluxWeb is Flux at v2.9.5 and v2.10.2, whose install.yaml is install, with newer
// controllers that no release names.
func fluxWeb(install string) map[string]answer {
	a := map[string]answer{
		gh + "fluxcd/flux2/releases?per_page=100":      releaseList("v2.10.2", "v2.9.5"),
		fluxHub + "source-controller/tags/list?n=1000": tagList("v1.9.5", "v1.10.3", "v1.10.4"),
		fluxHub + "helm-controller/tags/list?n=1000":   tagList("v1.6.4", "v1.7.3", "v1.7.4"),
		fluxNext: {body: install},
	}
	withManifests(a, fluxHub+"source-controller", "v1.10.3", "v1.10.4")
	return withManifests(a, fluxHub+"helm-controller", "v1.7.3", "v1.7.4")
}

func fluxSum(install string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(install))) }

// A Flux release moves its file and each controller to exactly the version that the
// Deployment of the controller's name has there, in one move, though newer controllers
// exist. With hold on the lines nothing moves, the list names what the next move takes,
// and the held move of the release's name writes it.
func TestAFluxReleaseMovesTheControllersItNames(t *testing.T) {
	install := fluxInstall("v1.10.3", "v1.7.3")
	old := strings.Repeat("a", 64)
	w, _ := newWeb(fluxWeb(install))
	changed, report := Bump(context.Background(), w, fluxLists("a", "2.9.5", old, "v1.9.5", "v1.6.4", ""), nil, nil, Known{})
	if want := fluxLists("b", "2.10.2", fluxSum(install), "v1.10.3", "v1.7.3", ""); !reflect.DeepEqual(changed, want) || !reflect.DeepEqual(report.Groups, []Move{{Group: "flux2 v2.9.5", From: "v2.9.5", To: "v2.10.2"}}) {
		t.Errorf("changed %q, failed %q, moves %+v; want %q", changed, report.Failed, report.Groups, want)
	}
	held := fluxLists("a", "2.9.5", old, "v1.9.5", "v1.6.4", "hold ")
	w, _ = newWeb(fluxWeb(install))
	changed, report = Bump(context.Background(), w, held, nil, nil, Known{})
	behind := []Move{{Group: "flux2", From: "v2.9.5", To: "v2.10.2"}, {Group: "ghcr.io/fluxcd/source-controller", From: "v1.9.5", To: "v1.10.3"}, {Group: "ghcr.io/fluxcd/helm-controller", From: "v1.6.4", To: "v1.7.3"}}
	if len(changed) != 0 || len(report.Failed) != 0 || !reflect.DeepEqual(report.Behind, behind) {
		t.Errorf("held: changed %q, failed %q, behind %+v; want nothing and %+v", changed, report.Failed, report.Behind, behind)
	}
	// hold on the release's line alone holds the controllers
	alone := fluxLists("a", "2.9.5", old, "v1.9.5", "v1.6.4", "")
	alone[filesList] = held[filesList]
	w, _ = newWeb(fluxWeb(install))
	if changed, report := Bump(context.Background(), w, alone, nil, nil, Known{}); len(changed) != 0 || len(report.Failed) != 0 || !reflect.DeepEqual(report.Behind, behind) {
		t.Errorf("a held leader: changed %q, failed %q, behind %+v; want nothing and %+v", changed, report.Failed, report.Behind, behind)
	}
	for _, name := range []string{"flux2", "flux2:v2.10.2"} {
		w, _ = newWeb(fluxWeb(install))
		changed, report = MoveHeld(context.Background(), w, held, nil, []string{name})
		if want := fluxLists("b", "2.10.2", fluxSum(install), "v1.10.3", "v1.7.3", "hold "); !reflect.DeepEqual(changed, want) {
			t.Errorf("the held move of %s gives %q, failed %q; want %q", name, changed, report.Failed, want)
		}
	}
	w, _ = newWeb(nil)
	if changed, report := MoveHeld(context.Background(), w, held, nil, []string{"ghcr.io/fluxcd/helm-controller"}); len(changed) != 0 ||
		!slices.Equal(report.Failed, []string{"ghcr.io/fluxcd/helm-controller: this line takes the version that the release of flux2 names: name that line, and this one moves with it"}) {
		t.Errorf("a controller's name: changed %q, failed %q; want the name refused", changed, report.Failed)
	}
}

// A Flux release that names no version or an older one for a controller, or that nobody
// can read, moves nothing, and the text says which line. So does a line that follows a
// package of no file line.
func TestAFluxReleaseWithoutAFittingControllerMovesNothing(t *testing.T) {
	for name, tc := range map[string]struct{ install, why string }{
		"no Deployment of its name": {strings.ReplaceAll(fluxInstall("v1.10.3", "v1.7.3"), "name: helm-controller", "name: helm"), "Flux v2.10.2 names no version of ghcr.io/fluxcd/helm-controller"},
		"no tag":                    {strings.ReplaceAll(fluxInstall("v1.10.3", "v1.7.3"), "helm-controller:v1.7.3", "helm-controller"), "Flux v2.10.2 names no version of ghcr.io/fluxcd/helm-controller"},
		"an older version":          {fluxInstall("v1.10.3", "v1.6.3"), "Flux v2.10.2 names v1.6.3 of ghcr.io/fluxcd/helm-controller, which is older than v1.6.4 on the list"},
		"no yaml":                   {"kind: [", "the versions that Flux v2.10.2 names: " + fluxNext + ": yaml: "},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := newWeb(fluxWeb(tc.install))
			changed, report := Bump(context.Background(), w, fluxLists("a", "2.9.5", strings.Repeat("a", 64), "v1.9.5", "v1.6.4", ""), nil, nil, Known{})
			if len(changed) != 0 || len(report.Failed) != 1 || !strings.HasPrefix(report.Failed[0], tc.why) || !strings.Contains(report.Text(), tc.why) {
				t.Errorf("changed %q, failed %q; want nothing and %q", changed, report.Failed, tc.why)
			}
		})
	}
	w, _ := newWeb(nil)
	lists := fluxLists("a", "2.9.5", strings.Repeat("a", 64), "v1.9.5", "v1.6.4", "")
	lists[filesList] = ""
	changed, report := Bump(context.Background(), w, lists, nil, nil, Known{})
	if want := `upstream-images.txt: "ghcr.io/fluxcd/source-controller:v1.9.5@` + digestOf("a") + `": named-by names flux2, and no line of upstream-files.txt is that package`; len(changed) != 0 || len(report.Failed) != 2 || report.Failed[0] != want {
		t.Errorf("changed %q, failed %q; want nothing and %q", changed, report.Failed, want)
	}
}

// Forgejo's word major takes it to the next release line, its image and its chart.
func TestForgejoMovesToANewMajor(t *testing.T) {
	const image, chart = "code.forgejo.org/forgejo/forgejo:", "code.forgejo.org/forgejo-helm/forgejo:"
	lines := func(d, v, c string) string {
		return chart + c + "@" + digestOf(d) + " major\n" + image + v + "-rootless@" + digestOf(d) + " bootstrap major\n"
	}
	answers := map[string]answer{
		"GET https://code.forgejo.org/v2/forgejo/forgejo/tags/list?n=1000":      tagList("17.0.5", "17.0.5-rootless", "18", "18.0.1", "18.0.1-rootless", "19.0.0-rc1-rootless"),
		"GET https://code.forgejo.org/v2/forgejo-helm/forgejo/tags/list?n=1000": tagList("17.3.5", "18.0.0"),
	}
	withManifests(answers, "GET https://code.forgejo.org/v2/forgejo/forgejo", "18.0.1-rootless")
	withManifests(answers, "GET https://code.forgejo.org/v2/forgejo-helm/forgejo", "18.0.0")
	w, _ := newWeb(answers)
	changed, report := Bump(context.Background(), w, images(lines("a", "17.0.5", "17.3.5")), nil, nil, Known{})
	if want := lines("b", "18.0.1", "18.0.0"); changed[imagesList] != want {
		t.Errorf("the list holds\n%s\nfailed %q; want\n%s", changed[imagesList], report.Failed, want)
	}
}
