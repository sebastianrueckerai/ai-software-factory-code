package bump

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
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
	return answer{body: `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"digest":"` + digest + `","platform":{"architecture":"amd64","os":"linux"}},` +
		`{"digest":"sha256:f2f78569955abcecbebdd30ffd9349ac2821580d3d6e3af83b50e5d7cff13591","platform":{"architecture":"unknown","os":"unknown"}}]}`}
}

func tagList(tags ...string) answer {
	return answer{body: `{"tags":["` + strings.Join(tags, `","`) + `"]}`}
}

func releaseList(tags ...string) answer {
	var b strings.Builder
	b.WriteString("[")
	for i, tag := range tags {
		if i > 0 {
			b.WriteString(",")
		}
		pre := strings.Contains(tag, "-rc") || strings.Contains(tag, "-beta")
		b.WriteString(`{"tag_name":"` + tag + `","draft":false,"prerelease":` + map[bool]string{true: "true", false: "false"}[pre] + `}`)
	}
	return answer{body: b.String() + "]"}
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
func answersOf2309(t *testing.T) map[string]answer {
	return map[string]answer{
		hub + "library/golang/tags/list?n=1000":                                                tagList("1.25-bookworm", "1.26.10", "1.26.10-bookworm", "1.26.11", "1.26.11-bookworm", "1.27.4", "1.27.4-bookworm", "1.27rc2"),
		hub + "library/golang/manifests/1.26.11":                                               index("sha256:6327cb290853a5d13091c436b88259b4f35ff70e49b1f8d9e5d1dd1757e9c6ba"),
		hub + "library/node/tags/list?n=1000":                                                  tagList("22-bookworm-slim", "22.22.0-bookworm-slim", "24-bookworm-slim"),
		hub + "library/node/manifests/22-bookworm-slim":                                        index("sha256:d20a7b8b4184bf74fe77499b5460a3d69e582bc733d50287e40c3fe791764851"),
		hub + "library/debian/tags/list?n=1000":                                                tagList("bookworm", "bookworm-20261104-slim", "bookworm-20261123", "bookworm-20261123-slim", "bookworm-slim"),
		hub + "library/debian/manifests/bookworm-slim":                                         index("sha256:311f7a192fd9a92b165a86b32fa3aae9005b11849bfb1db2d4fd784559ee464f"),
		"HEAD https://registry-1.docker.io/v2/library/debian/manifests/bookworm-slim":          {header: map[string]string{"Docker-Content-Digest": "sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"}},
		"HEAD https://registry-1.docker.io/v2/library/debian/manifests/bookworm-20261123-slim": {header: map[string]string{"Docker-Content-Digest": "sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"}},
		hub + "moby/buildkit/tags/list?n=1000":                                                 tagList("buildx-stable-1", "v0.33.0", "v0.34.2", "v0.35.1", "v0.35.1-rootless", "v0.36.0-rc1"),
		hub + "moby/buildkit/manifests/v0.35.1":                                                index("sha256:7583a0667093d941826bcd1d2878d6a360dfd08a82c93e6d6a6f6cce78801e12"),
		hub + "library/alpine/tags/list?n=1000":                                                tagList("3.18.12", "3.18.11"),
		quay + "cilium/cilium-envoy/tags/list?n=1000":                                          tagList("v1.37.7-1791291218-293ab4c1e2b1fec84de8fc5a2e3017889aaeac4d"),
		hub + "temporalio/server/tags/list?n=1000":                                             tagList("1.31.4", "1.32.1", "1.32.2", "latest"),
		hub + "temporalio/server/manifests/1.32.2":                                             index("sha256:3e11544607762c3187c12a63e289e03beddf46c21ebb52b47ccb77db179d6313"),
		hub + "temporalio/admin-tools/tags/list?n=1000":                                        tagList("1.32.1", "1.32.2"),
		hub + "temporalio/admin-tools/manifests/1.32.2":                                        index("sha256:d6655e288364110b61204fbae5f103232b2c5c78e647a27bc11603d274145809"),
		quay + "cilium/cilium/tags/list?n=1000":                                                tagList("v1.19.9", "v1.20.4", "v1.20.5", "v1.21.0-pre.1"),
		quay + "cilium/cilium/manifests/v1.20.5":                                               index("sha256:a54ced05354670afb7fecd075e91130dff5cca16518da7ff3d1ef093c5c2d0ae"),
		quay + "cilium/operator-generic/tags/list?n=1000":                                      tagList("v1.20.4", "v1.20.5"),
		quay + "cilium/operator-generic/manifests/v1.20.5":                                     index("sha256:3362404f43b6a01cf6e370fb637dac427b7b0259ff2629faa9e5b665121a3a76"),
		gh + "SigNoz/charts/releases?per_page=100":                                             releaseList("signoz-mcp-server-1.0.0", "signoz-0.151.0", "signoz-0.150.0", "k8s-infra-0.17.1"),
		gh + "moby/buildkit/releases?per_page=100":                                             {body: recorded(t, "github-moby-buildkit.json")},
		gh + "google/go-containerregistry/releases?per_page=100":                               releaseList("v0.22.1", "v0.22.0"),
		gh + "anomalyco/opencode/releases?per_page=100":                                        releaseList("v2.4.1", "v2.4.0", "v1.19.6", "v1.19.5"),
		"GET https://code.forgejo.org/api/v1/repos/forgejo/runner/releases?limit=50":           {body: recorded(t, "forgejo-forgejo-runner.json")},
		"GET https://nodejs.org/dist/index.json":                                               {body: recorded(t, "nodejs-index.json")},
		"GET https://go.dev/dl/?mode=json&include=all":                                         {body: goIndexOf2309},
		"GET https://vuln.go.dev/index/db.json.gz":                                             {body: recorded(t, "vuln-index-db.json.gz")},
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
		"GET https://vuln.go.dev/vulndb.zip":                 {body: vulnZip(t, "2026-11-24T15:56:00Z", "index/db.json", "index/modules.json", "index/vulns.json")},
		"GET https://go.dev/dl/go1.26.11.linux-amd64.tar.gz": {body: "go1.26.11\n"},
	}
}

// Last week's files of testdata/pass/before become this week's of
// testdata/pass/after, which are #2309's but where the rule differs:
// DEBIAN_SNAPSHOT is the date of the Debian image (bookworm-20261123-slim)
// where #2309 wrote 20261122T000000Z by hand, cilium-envoy holds where
// #2309 moved it with Cilium's chart, a download's sha256 is its recorded
// body's, and the buildkit image stands at its file's version in group
// buildkit. Each group's members
// move together: the golang image and the go.dev file to 1.26.11, the
// buildkit image and file to v0.35.1, cilium and operator-generic to
// v1.20.5, and temporal stays.
func TestABumpTurnsLastWeeksPinsIntoThisWeeks(t *testing.T) {
	w, f := newWeb(answersOf2309(t))
	before, after := readTree(t, filepath.Join("testdata", "pass", "before")), readTree(t, filepath.Join("testdata", "pass", "after"))
	changed, report := Bump(context.Background(), w, before, nil, nil)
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
			"govulndb 20261105T234957Z → 20261124T155600Z-d2ea60770940",
			"opencode v1.19.5 → v1.19.6",
			"node v24.22.2 → v24.22.3",
			"postgresql-17 17.11-1.pgdg12+2 → 17.12-1.pgdg12+1",
			"libpq5 18.6-1.pgdg12+2 → 18.7-1.pgdg12+2",
			"postgresql-common 293.pgdg12+1 → 297.pgdg12+1",
		},
		HeldKept: 2,
		Newer:    []string{"docker.io/library/golang 1.27.4", "golang go1.27.4", "opencode v2.4.1", "node v26.13.1", "libpq5 19.0-2.pgdg12+1"},
		Groups: []Move{
			{"go", "1.26.10", "1.26.11"},
			{"docker.io/library/node:22-bookworm-slim", "22-bookworm-slim", "22-bookworm-slim"},
			{"docker.io/library/debian:bookworm-slim", "bookworm-slim", "bookworm-slim"},
			{"buildkit", "v0.34.2", "v0.35.1"},
			{"https://github.com/SigNoz/charts/releases/download/signoz-0.149.0/signoz-0.149.0.tgz", "signoz-0.149.0", "signoz-0.151.0"},
			{"cilium", "v1.20.4", "v1.20.5"},
			{"forgejo-runner v13.2.1", "v13.2.1", "v13.2.2"},
			{"govulndb 20261105T234957Z", "20261105T234957Z", "20261124T155600Z-d2ea60770940"},
			{"opencode v1.19.5", "v1.19.5", "v1.19.6"},
			{"node v24.22.2", "v24.22.2", "v24.22.3"},
			{PostgreSQL, "postgresql-17 17.11-1.pgdg12+2", "postgresql-17 17.12-1.pgdg12+1"},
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

// Run 8 of the bump (pull request #2326): vuln.go.dev's index still named
// 2026-11-24T15:56:00Z, the version main pinned with the sha256 of the zip
// the store keeps under it, but vuln.go.dev had rebuilt the zip with the
// same entries in another order (index/vulns.json first in the store's
// copy, index/db.json first in the new one, both 3680074 bytes): other
// bytes under one version. The pin stays, and the zip is not fetched.
func TestAVulnDBVersionTheIndexStillNamesKeepsItsPin(t *testing.T) {
	const sum = "217647abd48cf32d8df308fe5fa58cfac42aad05190c0dc36ee3f7639ba0e4df"
	files := map[string]string{
		"upstream-files.txt": "govulndb 20261124T155600Z vulndb.zip https://vuln.go.dev/vulndb.zip " + sum + "\n",
		"Dockerfile.runner":  "ARG GOVULNDB_VERSION=20261124T155600Z\nADD --checksum=sha256:" + sum + " https://git.aisoftwarefactory.world/api/packages/upstream/generic/govulndb/${GOVULNDB_VERSION}/vulndb.zip /vulndb.zip\n",
	}
	w, f := newWeb(map[string]answer{
		"GET https://vuln.go.dev/index/db.json.gz": {body: recorded(t, "vuln-index-db.json.gz")},
		"GET https://vuln.go.dev/vulndb.zip":       {body: vulnZip(t, "2026-11-24T15:56:00Z", "index/db.json", "index/modules.json", "index/vulns.json")},
	})
	changed, report := Bump(context.Background(), w, files, nil, nil)
	if len(changed) != 0 || len(report.Moved) != 0 || len(report.Failed) != 0 {
		t.Errorf("changed %v, moved %q, failed %q: want the pin as it is", changed, report.Moved, report.Failed)
	}
	if slices.Contains(f.asked, "GET https://vuln.go.dev/vulndb.zip") {
		t.Error("the zip of the version the pin names was fetched")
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
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-files.txt": line}, nil, nil)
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
	changed, report := Bump(context.Background(), w, before, nil, nil)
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

// The text lists what moved, then the held lines that have news and how
// many have none, then the groups that wait for a member, the newer lines
// and what failed.
func TestTheReportReadsInItsOrder(t *testing.T) {
	r := Report{Moved: []string{"quay.io/cilium/cilium v1.20.5 → v1.20.6"},
		Held:     []string{"quay.io/cilium/cilium-envoy held at v1.39.6-1, newest v1.39.7-1"},
		HeldKept: 3,
		Waiting:  []string{"group go: 1.26.12 is missing from docker.io/library/golang"},
		Newer:    []string{"opencode v2.4.1"},
		Failed:   []string{"node v24.22.3: GET https://nodejs.org/dist/index.json: 503 Service Unavailable"}}
	want := "The factory's lookup moved the pins below to the newest release of their lines: upstream-bump, run in the update pod.\n" +
		"\nMoved:\n- quay.io/cilium/cilium v1.20.5 → v1.20.6\n" +
		"\nHeld by rule (hold in the lists), not moved:\n- quay.io/cilium/cilium-envoy held at v1.39.6-1, newest v1.39.7-1\n- held lines with nothing newer: 3\n" +
		"\nA group moves only to a version that each of its lines has. These groups wait for a line:\n- group go: 1.26.12 is missing from docker.io/library/golang\n" +
		"\nNewer lines exist, which the rules of upstream-images.txt or a pin's major leave:\n- opencode v2.4.1\n" +
		"\nNot resolved, kept as they were:\n- node v24.22.3: GET https://nodejs.org/dist/index.json: 503 Service Unavailable\n"
	if got := r.Text(); got != want {
		t.Errorf("Text =\n%s\nwant\n%s", got, want)
	}
}

func sumOf(body string) string {
	h := sha256.Sum256([]byte(body))
	return hex.EncodeToString(h[:])
}

// A held line is looked up and never moved. The text names it when its
// maker has a newer version (held at, newest) or when the lookup fails,
// and only counts the held lines with nothing newer.
func TestAHeldLineIsLookedUpAndNeverMoved(t *testing.T) {
	list := "docker.io/a/one:1.2.3@sha256:aa hold\n" +
		"docker.io/a/two:2.0.0@sha256:bb hold\n" +
		"docker.io/a/three:4.5.6@sha256:cc hold\n" +
		"docker.io/a/four:5.0.0@sha256:dd hold\n"
	w, _ := newWeb(map[string]answer{
		hub + "a/one/tags/list?n=1000":   tagList("1.2.3", "1.2.4", "1.3.0"),
		hub + "a/two/tags/list?n=1000":   tagList("2.0.0", "3.0.0"),
		hub + "a/three/tags/list?n=1000": tagList("4.5.6", "4.5.5"),
	})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": list}, nil, nil)
	wantHeld := []string{
		"docker.io/a/one held at 1.2.3, newest 1.3.0",
		"docker.io/a/two held at 2.0.0, newest 3.0.0",
		"docker.io/a/four 5.0.0: not looked up: GET https://registry-1.docker.io/v2/a/four/tags/list?n=1000: 404 Not Found no recorded answer",
	}
	if len(changed) != 0 || !reflect.DeepEqual(report.Held, wantHeld) || report.HeldKept != 1 || len(report.Failed) != 0 {
		t.Errorf("changed %v, held %q kept %d failed %q; want nothing changed, %q, 1 and none", changed, report.Held, report.HeldKept, report.Failed, wantHeld)
	}
}

// A held line of upstream-files.txt is looked up the same way, and its
// download is not fetched.
func TestAHeldFileLineNamesItsNewestRelease(t *testing.T) {
	const line = "cosign v3.1.4 cosign-linux-amd64 https://github.com/sigstore/cosign/releases/download/v3.1.4/cosign-linux-amd64 1580a4aaf1d72f6c3ef898c9e776a1a5f767eb493ed8f5821b9f88a8e766c3bd hold\n"
	w, f := newWeb(map[string]answer{gh + "sigstore/cosign/releases?per_page=100": releaseList("v3.1.5", "v3.1.4")})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-files.txt": line}, nil, nil)
	if want := []string{"cosign held at v3.1.4, newest v3.1.5"}; len(changed) != 0 || !reflect.DeepEqual(report.Held, want) || len(report.Moved) != 0 {
		t.Errorf("changed %v, held %q, moved %q; want the line as it is and %q", changed, report.Held, report.Moved, want)
	}
	for _, a := range f.asked {
		if strings.Contains(a, "/download/") {
			t.Errorf("asked %s: a held line fetches no file", a)
		}
	}
}

// A file line and the image lines of its group move together: the
// manifest of a maker's release moves with the image the release ships.
// Each member is looked up. A file whose URL names no release takes the
// group's version in place of its own, in its URL and its version.
func TestAFileLineMovesWithTheImagesOfItsGroup(t *testing.T) {
	const (
		cnpg   = "ghcr.io/cloudnative-pg/cloudnative-pg"
		barman = "ghcr.io/cloudnative-pg/plugin-barman-cloud"
		lpp    = "docker.io/rancher/local-path-provisioner"
		oldSum = "1580a4aaf1d72f6c3ef898c9e776a1a5f767eb493ed8f5821b9f88a8e766c3bd"
	)
	images := cnpg + ":1.30.1@sha256:" + strings.Repeat("a", 64) + " bootstrap group cnpg\n" +
		barman + ":v0.15.0@sha256:" + strings.Repeat("b", 64) + " bootstrap group barman-cloud\n" +
		lpp + ":v0.0.36@sha256:" + strings.Repeat("e", 64) + " bootstrap group local-path-provisioner\n"
	files := "cnpg-operator 1.30.1 cnpg-1.30.1.yaml https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v1.30.1/cnpg-1.30.1.yaml " + oldSum + " group cnpg\n" +
		"barman-cloud-plugin v0.15.0 manifest.yaml https://github.com/cloudnative-pg/plugin-barman-cloud/releases/download/v0.15.0/manifest.yaml " + oldSum + " group barman-cloud\n" +
		"local-path-provisioner v0.0.36 local-path-storage.yaml https://raw.githubusercontent.com/rancher/local-path-provisioner/v0.0.36/deploy/local-path-storage.yaml " + oldSum + " group local-path-provisioner\n"
	const cnpgBody, barmanBody, lppBody = "cnpg 1.30.2\n", "barman v0.16.0\n", "local-path v0.0.37\n"
	w, _ := newWeb(map[string]answer{
		"GET https://ghcr.io/v2/cloudnative-pg/cloudnative-pg/tags/list?n=1000":                                       tagList("1.30.1", "1.30.2"),
		"GET https://ghcr.io/v2/cloudnative-pg/cloudnative-pg/manifests/1.30.2":                                       index("sha256:" + strings.Repeat("c", 64)),
		"GET https://ghcr.io/v2/cloudnative-pg/plugin-barman-cloud/tags/list?n=1000":                                  tagList("v0.15.0", "v0.16.0"),
		"GET https://ghcr.io/v2/cloudnative-pg/plugin-barman-cloud/manifests/v0.16.0":                                 index("sha256:" + strings.Repeat("d", 64)),
		hub + "rancher/local-path-provisioner/tags/list?n=1000":                                                       tagList("v0.0.36", "v0.0.37"),
		hub + "rancher/local-path-provisioner/manifests/v0.0.37":                                                      index("sha256:" + strings.Repeat("f", 64)),
		gh + "cloudnative-pg/cloudnative-pg/releases?per_page=100":                                                    releaseList("v1.30.2", "v1.30.1"),
		gh + "cloudnative-pg/plugin-barman-cloud/releases?per_page=100":                                               releaseList("v0.16.0", "v0.15.0"),
		"GET https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v1.30.2/cnpg-1.30.2.yaml":             {body: cnpgBody},
		"GET https://github.com/cloudnative-pg/plugin-barman-cloud/releases/download/v0.16.0/manifest.yaml":           {body: barmanBody},
		"GET https://raw.githubusercontent.com/rancher/local-path-provisioner/v0.0.37/deploy/local-path-storage.yaml": {body: lppBody},
	})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": images, "upstream-files.txt": files}, nil, nil)
	wantImages := cnpg + ":1.30.2@sha256:" + strings.Repeat("c", 64) + " bootstrap group cnpg\n" +
		barman + ":v0.16.0@sha256:" + strings.Repeat("d", 64) + " bootstrap group barman-cloud\n" +
		lpp + ":v0.0.37@sha256:" + strings.Repeat("f", 64) + " bootstrap group local-path-provisioner\n"
	wantFiles := "cnpg-operator 1.30.2 cnpg-1.30.2.yaml https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v1.30.2/cnpg-1.30.2.yaml " + sumOf(cnpgBody) + " group cnpg\n" +
		"barman-cloud-plugin v0.16.0 manifest.yaml https://github.com/cloudnative-pg/plugin-barman-cloud/releases/download/v0.16.0/manifest.yaml " + sumOf(barmanBody) + " group barman-cloud\n" +
		"local-path-provisioner v0.0.37 local-path-storage.yaml https://raw.githubusercontent.com/rancher/local-path-provisioner/v0.0.37/deploy/local-path-storage.yaml " + sumOf(lppBody) + " group local-path-provisioner\n"
	if changed["upstream-images.txt"] != wantImages || changed["upstream-files.txt"] != wantFiles {
		t.Errorf("images\n%s\nwant\n%s\nfiles\n%s\nwant\n%s", changed["upstream-images.txt"], wantImages, changed["upstream-files.txt"], wantFiles)
	}
	if len(report.Failed) != 0 || len(report.Waiting) != 0 {
		t.Errorf("failed %q, waiting %q", report.Failed, report.Waiting)
	}
}

// goGroup is a Go group at 1.26.10: the golang image, the go.dev tarball
// and the Dockerfile and go.mod that follow the image.
func goGroup() map[string]string {
	return map[string]string{
		"upstream-images.txt": "docker.io/library/golang:1.26.10@sha256:" + strings.Repeat("a", 64) + " patch group go\n",
		"upstream-files.txt":  "golang 1.26.10 go1.26.10.linux-amd64.tar.gz https://go.dev/dl/go1.26.10.linux-amd64.tar.gz " + strings.Repeat("b", 64) + " patch group go\n",
		"Dockerfile":          "FROM ${UPSTREAM}docker.io/library/golang:1.26.10@sha256:" + strings.Repeat("a", 64) + " AS build\n",
		"go.mod":              "module m\n\ntoolchain go1.26.10\n",
	}
}

// go.dev serves Go 1.26.12 before Docker Hub has its image: the Go group
// moves to 1.26.11, the newest version that each member has, and its text
// names the version it waits for and the member that lacks it.
func TestAGroupMovesToTheNewestVersionEveryMemberHas(t *testing.T) {
	const body = "go1.26.11\n"
	w, f := newWeb(map[string]answer{
		hub + "library/golang/tags/list?n=1000":              tagList("1.26.10", "1.26.11"),
		hub + "library/golang/manifests/1.26.11":             index("sha256:" + strings.Repeat("c", 64)),
		"GET https://go.dev/dl/?mode=json&include=all":       {body: `[{"version":"go1.26.12","stable":true},{"version":"go1.26.11","stable":true},{"version":"go1.26.10","stable":true}]`},
		"GET https://go.dev/dl/go1.26.11.linux-amd64.tar.gz": {body: body},
	})
	changed, report := Bump(context.Background(), w, goGroup(), nil, nil)
	want := map[string]string{
		"upstream-images.txt": "docker.io/library/golang:1.26.11@sha256:" + strings.Repeat("c", 64) + " patch group go\n",
		"upstream-files.txt":  "golang 1.26.11 go1.26.11.linux-amd64.tar.gz https://go.dev/dl/go1.26.11.linux-amd64.tar.gz " + sumOf(body) + " patch group go\n",
		"Dockerfile":          "FROM ${UPSTREAM}docker.io/library/golang:1.26.11@sha256:" + strings.Repeat("c", 64) + " AS build\n",
		"go.mod":              "module m\n\ntoolchain go1.26.11\n",
	}
	if !reflect.DeepEqual(changed, want) {
		t.Errorf("changed\n%v\nwant\n%v", changed, want)
	}
	if w := []string{"group go: 1.26.12 is missing from docker.io/library/golang"}; !reflect.DeepEqual(report.Waiting, w) || len(report.Failed) != 0 {
		t.Errorf("waiting %q, failed %q; want %q and none", report.Waiting, report.Failed, w)
	}
	if want := []Move{{Group: "go", From: "1.26.10", To: "1.26.11"}}; !reflect.DeepEqual(report.Groups, want) {
		t.Errorf("groups %v, want %v: the group moves to the version each member has", report.Groups, want)
	}
	if slices.Contains(f.asked, "GET https://go.dev/dl/go1.26.12.linux-amd64.tar.gz") {
		t.Error("the tarball of a version the group does not take was fetched")
	}
}

// A bump of one group moves that group alone: the line of no group beside
// it stays and is not looked up, and the report names the one move. A bump
// of that line alone leaves group go unread.
func TestABumpOfOneGroupMovesItAlone(t *testing.T) {
	files := goGroup()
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
	changed, report := Bump(context.Background(), w, files, nil, []string{"go"})
	want := map[string]string{
		"upstream-images.txt": "docker.io/library/golang:1.26.11@sha256:" + strings.Repeat("c", 64) + " patch group go\n" + k8s,
		"upstream-files.txt":  "golang 1.26.11 go1.26.11.linux-amd64.tar.gz https://go.dev/dl/go1.26.11.linux-amd64.tar.gz " + sumOf(body) + " patch group go\n",
		"Dockerfile":          "FROM ${UPSTREAM}docker.io/library/golang:1.26.11@sha256:" + strings.Repeat("c", 64) + " AS build\n",
		"go.mod":              "module m\n\ntoolchain go1.26.11\n",
	}
	if !reflect.DeepEqual(changed, want) || !reflect.DeepEqual(report.Groups, []Move{{"go", "1.26.10", "1.26.11"}}) {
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
	changed, report = Bump(context.Background(), w, files, nil, []string{"docker.io/alpine/k8s:1.36.6"})
	moved := "docker.io/alpine/k8s:1.36.7@sha256:" + strings.Repeat("f", 64) + " patch\n"
	if want := map[string]string{"upstream-images.txt": goGroup()["upstream-images.txt"] + moved}; !reflect.DeepEqual(changed, want) ||
		!reflect.DeepEqual(report.Groups, []Move{{"docker.io/alpine/k8s:1.36.6", "1.36.6", "1.36.7"}}) {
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
	files := goGroup()
	for p, s := range files {
		files[p] = strings.ReplaceAll(s, "1.26.10", "1.26.11")
	}
	w, _ := newWeb(map[string]answer{
		hub + "library/golang/tags/list?n=1000":        tagList("1.26.10", "1.26.11"),
		hub + "library/golang/manifests/1.26.11":       index("sha256:" + strings.Repeat("a", 64)),
		"GET https://go.dev/dl/?mode=json&include=all": {body: `[{"version":"go1.26.12","stable":true},{"version":"go1.26.11","stable":true}]`},
	})
	changed, report := Bump(context.Background(), w, files, nil, nil)
	if want := []string{"group go: 1.26.12 is missing from docker.io/library/golang"}; len(changed) != 0 || len(report.Moved) != 0 || len(report.Groups) != 0 || !reflect.DeepEqual(report.Waiting, want) {
		t.Errorf("changed %v, moved %q, groups %v, waiting %q; want nothing moved and %q", changed, report.Moved, report.Groups, report.Waiting, want)
	}
}

// go.mod's toolchain takes the version of group go, not of another golang
// line: a held golang 1.25.3 above the group leaves the toolchain at the
// group's 1.26.10.
func TestTheToolchainTakesTheGoGroupsVersion(t *testing.T) {
	files := goGroup()
	files["upstream-images.txt"] = "docker.io/library/golang:1.25.3@sha256:" + strings.Repeat("d", 64) + " hold\n" + files["upstream-images.txt"]
	files["go.mod"] = "module m\n\ntoolchain go1.26.9\n"
	w, _ := newWeb(map[string]answer{
		hub + "library/golang/tags/list?n=1000":        tagList("1.25.3", "1.26.10"),
		hub + "library/golang/manifests/1.26.10":       index("sha256:" + strings.Repeat("a", 64)),
		"GET https://go.dev/dl/?mode=json&include=all": {body: `[{"version":"go1.26.10","stable":true},{"version":"go1.25.3","stable":true}]`},
	})
	changed, report := Bump(context.Background(), w, files, nil, nil)
	if want := map[string]string{"go.mod": "module m\n\ntoolchain go1.26.10\n"}; !reflect.DeepEqual(changed, want) || len(report.Failed) != 0 {
		t.Errorf("changed %v, failed %q; want %v and none", changed, report.Failed, want)
	}
}

// A member whose lookup or download fails holds its whole group: the
// golang image would move, but the go.dev tarball does not answer, so no
// line, no Dockerfile and no go.mod moves, and the text names the group,
// the member and why.
func TestAMemberThatCannotMoveHoldsItsGroup(t *testing.T) {
	w, _ := newWeb(map[string]answer{
		hub + "library/golang/tags/list?n=1000":        tagList("1.26.10", "1.26.11"),
		hub + "library/golang/manifests/1.26.11":       index("sha256:" + strings.Repeat("c", 64)),
		"GET https://go.dev/dl/?mode=json&include=all": {body: `[{"version":"go1.26.11","stable":true},{"version":"go1.26.10","stable":true}]`},
	})
	changed, report := Bump(context.Background(), w, goGroup(), nil, nil)
	want := []string{"group go: golang 1.26.10: GET https://go.dev/dl/go1.26.11.linux-amd64.tar.gz: 404 Not Found no recorded answer"}
	if len(changed) != 0 || len(report.Moved) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, moved %q, failed %q; want nothing moved and %q", changed, report.Moved, report.Failed, want)
	}
}

// A group whose members stand at two versions, or whose members without
// hold carry two rules, does not move: it moves whole only from one
// version, by one rule.
func TestAGroupOfMembersAtTwoVersionsStays(t *testing.T) {
	w, _ := newWeb(map[string]answer{})
	for name, tc := range map[string]struct{ list, want string }{
		"two versions": {"docker.io/a/one:1.2.3@sha256:aa group g\ndocker.io/a/two:1.2.4@sha256:bb group g\n",
			"group g: docker.io/a/one stands at 1.2.3 and docker.io/a/two at 1.2.4: the lines of a group stand at one version"},
		"two rules": {"docker.io/a/one:1.2.3@sha256:aa patch group g\ndocker.io/a/two:1.2.3@sha256:bb group g\n",
			`group g: docker.io/a/one carries the rule "patch" and docker.io/a/two the rule "": the lines of a group carry one rule`},
		"two rules beside a hold": {"docker.io/a/one:1.2.3@sha256:aa patch group g\ndocker.io/a/two:1.2.3@sha256:bb hold group g\ndocker.io/a/three:1.2.3@sha256:cc group g\n",
			`group g: docker.io/a/one carries the rule "patch" and docker.io/a/three the rule "": the lines of a group carry one rule`},
	} {
		changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": tc.list}, nil, nil)
		if len(changed) != 0 || !reflect.DeepEqual(report.Failed, []string{tc.want}) {
			t.Errorf("%s: changed %v, failed %q; want nothing changed and %q", name, changed, report.Failed, tc.want)
		}
	}
}

// A download moves whole or not at all: a Dockerfile that reads the file
// by a version ARG it does not set keeps the old sum in its ADD, and the
// file's group stays.
func TestADownloadWhoseArgIsMissingStaysWhole(t *testing.T) {
	const old, body = "1580a4aaf1d72f6c3ef898c9e776a1a5f767eb493ed8f5821b9f88a8e766c3bd", "buildkit v0.35.1\n"
	add := "ADD --checksum=sha256:" + old + " https://git.aisoftwarefactory.world/api/packages/upstream/generic/buildkit/v${BUILDKIT_VERSION}/buildkit-v${BUILDKIT_VERSION}.linux-amd64.tar.gz /buildkit.tar.gz\n"
	files := map[string]string{
		"upstream-files.txt": "buildkit v0.34.2 buildkit-v0.34.2.linux-amd64.tar.gz https://github.com/moby/buildkit/releases/download/v0.34.2/buildkit-v0.34.2.linux-amd64.tar.gz " + old + "\n",
		"Dockerfile.runner":  "ARG BUILDKIT_VERSION=0.33.0\n" + add,
	}
	w, _ := newWeb(map[string]answer{
		gh + "moby/buildkit/releases?per_page=100":                                                           releaseList("v0.35.1", "v0.34.2"),
		"GET https://github.com/moby/buildkit/releases/download/v0.35.1/buildkit-v0.35.1.linux-amd64.tar.gz": {body: body},
	})
	changed, report := Bump(context.Background(), w, files, nil, nil)
	want := []string{`buildkit v0.34.2: Dockerfile.runner: no line "ARG BUILDKIT_VERSION=0.34.2" to move`}
	if len(changed) != 0 || len(report.Moved) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, moved %q, failed %q; want nothing moved and %q", changed, report.Moved, report.Failed, want)
	}
}

// A held line holds its whole group, whose other lines carry no rule: no
// line moves, each is looked up as a held line, and the text says once
// that the group holds and no error.
func TestAHeldLineHoldsItsGroup(t *testing.T) {
	list := "docker.io/a/one:1.2.3@sha256:aa group g\n" +
		"docker.io/a/two:1.2.3@sha256:bb hold group g\n" +
		"docker.io/a/three:1.2.3@sha256:cc group g\n"
	w, _ := newWeb(map[string]answer{
		hub + "a/one/tags/list?n=1000":   tagList("1.2.3", "1.3.0"),
		hub + "a/two/tags/list?n=1000":   tagList("1.2.3"),
		hub + "a/three/tags/list?n=1000": tagList("1.2.3"),
	})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": list}, nil, nil)
	wantHeld := []string{"group g holds every line, since hold is on docker.io/a/two", "docker.io/a/one held at 1.2.3, newest 1.3.0"}
	if len(changed) != 0 || len(report.Moved) != 0 || !reflect.DeepEqual(report.Held, wantHeld) || report.HeldKept != 2 || len(report.Failed) != 0 {
		t.Errorf("changed %v, moved %q, held %q kept %d, failed %q; want nothing moved, %q, 2 and no error", changed, report.Moved, report.Held, report.HeldKept, report.Failed, wantHeld)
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
	changed, report := Bump(context.Background(), w, files, refused, nil)
	want := []string{"group buildkit: buildkit v0.34.2: the store holds no copy of buildkit/v0.35.1/buildkit-v0.35.1.linux-amd64.tar.gz: the upload failed"}
	if len(changed) != 0 || len(report.Moved) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, moved %q, failed %q; want nothing moved and %q", changed, report.Moved, report.Failed, want)
	}
	// the same with the image's new pin refused
	refused = map[string]string{"docker.io/moby/buildkit:v0.35.1@sha256:" + strings.Repeat("c", 64): "the copy failed"}
	changed, report = Bump(context.Background(), w, files, refused, nil)
	want = []string{"group buildkit: docker.io/moby/buildkit:v0.34.2@sha256:" + strings.Repeat("a", 64) + ": the store holds no copy of docker.io/moby/buildkit:v0.35.1@sha256:" + strings.Repeat("c", 64) + ": the copy failed"}
	if len(changed) != 0 || !reflect.DeepEqual(report.Failed, want) {
		t.Errorf("changed %v, failed %q; want nothing changed and %q", changed, report.Failed, want)
	}
}

// The repository's own lists: each group has two lines or more, which
// carry one rule and stand at one version, so the bump can move each
// group whole. The bump keeps them so.
func TestTheListsGroupsStandAtOneVersion(t *testing.T) {
	files := map[string]string{}
	for p, b := range pins.ListFiles() {
		files[p] = string(b)
	}
	p := &pass{files: files}
	for _, g := range p.groups() {
		if g.name == "" {
			continue
		}
		if len(g.members) < 2 {
			t.Errorf("group %s has one line", g.name)
		}
		if err := g.uniform(); err != nil {
			t.Errorf("group %s: %v", g.name, err)
		}
	}
	if len(p.report.Failed) != 0 {
		t.Errorf("the lists: %q", p.report.Failed)
	}
}

// patch keeps a file line in its minor, as it does an image line: the go
// tool of the ts-go template moves to the newest 1.25 and names the 1.26.
func TestAPatchFileLineStaysInItsMinor(t *testing.T) {
	const old = "1580a4aaf1d72f6c3ef898c9e776a1a5f767eb493ed8f5821b9f88a8e766c3bd"
	const body = "go1.25.14\n"
	w, _ := newWeb(map[string]answer{
		"GET https://go.dev/dl/?mode=json&include=all":       {body: `[{"version":"go1.26.2","stable":true},{"version":"go1.25.14","stable":true},{"version":"go1.25.13","stable":true},{"version":"go1.26rc1","stable":false}]`},
		"GET https://go.dev/dl/go1.25.14.linux-amd64.tar.gz": {body: body},
	})
	list := "go 1.25.13 go1.25.13.linux-amd64.tar.gz https://go.dev/dl/go1.25.13.linux-amd64.tar.gz " + old + " patch\n"
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-files.txt": list}, nil, nil)
	want := "go 1.25.14 go1.25.14.linux-amd64.tar.gz https://go.dev/dl/go1.25.14.linux-amd64.tar.gz " + sumOf(body) + " patch\n"
	if changed["upstream-files.txt"] != want || !reflect.DeepEqual(report.Newer, []string{"go go1.26.2"}) {
		t.Errorf("files\n%s\nnewer %q; want\n%s\nand go go1.26.2", changed["upstream-files.txt"], report.Newer, want)
	}
}

// A golang line at the newest 1.26 go.dev's index lists stays byte for
// byte: no move, no failure, and the 1.27 named as a newer line.
func TestAGolangLineAtItsNewestPatchStays(t *testing.T) {
	const list = "golang 1.26.11 go1.26.11.linux-amd64.tar.gz https://go.dev/dl/go1.26.11.linux-amd64.tar.gz 9849f4e04ee35303714e34fbc3ac8ab44ea3e448a95aa182f91e3b9b79c710ec patch\n"
	w, f := newWeb(map[string]answer{"GET https://go.dev/dl/?mode=json&include=all": {body: goIndexOf2309}})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-files.txt": list}, nil, nil)
	if len(changed) != 0 || len(report.Moved) != 0 || len(report.Failed) != 0 || !reflect.DeepEqual(report.Newer, []string{"golang go1.27.4"}) {
		t.Errorf("changed %v, moved %q, failed %q, newer %q; want the line as it is and golang go1.27.4", changed, report.Moved, report.Failed, report.Newer)
	}
	for _, a := range f.asked {
		if strings.Contains(a, "/dl/go1.") {
			t.Errorf("asked %s: a line that stays fetches no tarball", a)
		}
	}
}

// A line that names major moves to the newest version of any major: the
// two lines are alike but for the word, and both have 1.38.1 and 2.0.0. The
// line without the word stays inside its major (the part that holds state
// has no such word, so its major is never moved); the line with it takes 2.0.0.
func TestAMajorLineMovesToANewerMajor(t *testing.T) {
	list := "docker.io/a/plain:1.38.0@sha256:" + strings.Repeat("a", 64) + "\n" +
		"docker.io/a/free:1.38.0@sha256:" + strings.Repeat("b", 64) + " major\n"
	w, _ := newWeb(map[string]answer{
		hub + "a/plain/tags/list?n=1000": tagList("1.38.0", "1.38.1", "2.0.0"),
		hub + "a/plain/manifests/1.38.1": index("sha256:" + strings.Repeat("c", 64)),
		hub + "a/free/tags/list?n=1000":  tagList("1.38.0", "1.38.1", "2.0.0"),
		hub + "a/free/manifests/2.0.0":   index("sha256:" + strings.Repeat("d", 64)),
	})
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": list}, nil, nil)
	want := "docker.io/a/plain:1.38.1@sha256:" + strings.Repeat("c", 64) + "\n" +
		"docker.io/a/free:2.0.0@sha256:" + strings.Repeat("d", 64) + " major\n"
	if !reflect.DeepEqual(changed, map[string]string{"upstream-images.txt": want}) {
		t.Errorf("changed %q, want %q", changed, want)
	}
	if wantNewer := []string{"docker.io/a/plain 2.0.0"}; !reflect.DeepEqual(report.Newer, wantNewer) {
		t.Errorf("newer %q, want %q: the plain line's major is named, the major line has none left", report.Newer, wantNewer)
	}
}

// pluginLock is a package-lock.json whose packages hold only the npm
// packages of the plugin unit, each at its version.
func pluginLock(versions map[string]string) string {
	var b strings.Builder
	b.WriteString(`{"name":"opencode-plugin","lockfileVersion":3,"packages":{"":{}`)
	for _, p := range PluginNpmPkgs {
		fmt.Fprintf(&b, `,"node_modules/%s":{"version":"%s"}`, p, versions[p])
	}
	return b.String() + "}}"
}

// pluginJSON is opencode-plugin's package.json, its scripts kept through
// a rewrite, with the overrides named, each as a "name": "version" line.
func pluginJSON(overrides ...string) string {
	var b strings.Builder
	b.WriteString("{\n  \"dependencies\": {\n    \"@opencode-ai/plugin\": \"1.19.6\"\n  }")
	if len(overrides) > 0 {
		b.WriteString(",\n  \"overrides\": {\n    " + strings.Join(overrides, ",\n    ") + "\n  }")
	}
	b.WriteString(",\n  \"scripts\": {\n    \"ci\": \"npm ci && npm test\"\n  }\n}\n")
	return b.String()
}

// npmAnswer is the npm registry's answer on a package: its versions, as an
// install reads them.
func npmAnswer(versions ...string) answer {
	var b strings.Builder
	b.WriteString(`{"dist-tags":{"latest":"9.9.9"},"versions":{`)
	for i, v := range versions {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"` + v + `":{}`)
	}
	return answer{body: b.String() + "}}"}
}

// npmWeb answers the npm registry on the four packages: cross-spawn, toml
// and zod have a release above the pinned line, effect a release above its
// prerelease series.
func npmWeb() *Web {
	w, _ := newWeb(map[string]answer{
		"GET https://registry.npmjs.org/cross-spawn": npmAnswer("6.0.7", "7.0.6", "7.1.1", "7.1.2", "8.0.0"),
		"GET https://registry.npmjs.org/effect":      npmAnswer("3.17.0", "4.0.0-beta.83", "4.0.0-beta.103", "4.0.0-beta.107", "4.0.0", "4.2.1"),
		"GET https://registry.npmjs.org/toml":        npmAnswer("4.3.0", "5.0.0", "5.0.1", "6.0.0"),
		"GET https://registry.npmjs.org/zod":         npmAnswer("3.25.76", "4.1.8", "4.6.6", "4.6.7", "5.0.0-rc.1"),
	})
	return w
}

// The plugin's npm packages move to the newest release of the line each
// stands on, by overrides in package.json: a release takes no other major
// and no prerelease, a prerelease no release. toml 5.0.1 is an override by
// hand, a fix in another line.
func TestThePluginNpmUnitMovesEachPackageInsideItsLine(t *testing.T) {
	const (
		from = "cross-spawn 7.0.6, effect 4.0.0-beta.83, zod 4.1.8"
		to   = "cross-spawn 7.1.2, effect 4.0.0-beta.107, zod 4.6.7"
	)
	files := readTree(t, filepath.Join("testdata", "pass", "after"))
	files["opencode-plugin/package.json"] = pluginJSON(`"toml": "5.0.1"`)
	files["opencode-plugin/package-lock.json"] = pluginLock(map[string]string{
		"cross-spawn": "7.0.6", "effect": "4.0.0-beta.83", "toml": "5.0.1", "zod": "4.1.8",
	})
	changed, report := Bump(context.Background(), npmWeb(), files, nil, []string{PluginNPMGroup})
	want := pluginJSON(`"cross-spawn": "7.1.2"`, `"effect": "4.0.0-beta.107"`, `"toml": "5.0.1"`, `"zod": "4.6.7"`)
	if changed["opencode-plugin/package.json"] != want {
		t.Errorf("package.json:\n%s\nwant\n%s", changed["opencode-plugin/package.json"], want)
	}
	if !slices.Contains(report.Groups, Move{Group: PluginNPMGroup, From: from, To: to}) {
		t.Errorf("groups %#v, want the unit %s → %s", report.Groups, from, to)
	}
}

// The plugin's npm packages at the newest of their lines move nothing,
// whatever newer line the registry names: the overrides hold, so the
// plugin's own vulnerable pins cannot come back.
func TestThePluginNpmUnitAtItsNewestStays(t *testing.T) {
	files := readTree(t, filepath.Join("testdata", "pass", "after"))
	files["opencode-plugin/package.json"] = pluginJSON(`"cross-spawn": "7.1.2"`, `"effect": "4.0.0-beta.107"`, `"toml": "5.0.1"`, `"zod": "4.6.7"`)
	files["opencode-plugin/package-lock.json"] = pluginLock(map[string]string{
		"cross-spawn": "7.1.2", "effect": "4.0.0-beta.107", "toml": "5.0.1", "zod": "4.6.7",
	})
	changed, report := Bump(context.Background(), npmWeb(), files, nil, []string{PluginNPMGroup})
	if _, ok := changed["opencode-plugin/package.json"]; ok {
		t.Errorf("package.json moved at its newest: %s", changed["opencode-plugin/package.json"])
	}
	if len(report.Groups) != 0 || len(report.Failed) != 0 {
		t.Errorf("report %#v, want no unit and no failure", report)
	}
}
