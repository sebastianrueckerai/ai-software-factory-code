package follow_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// sumHex is the sha256 of b in hex.
func sumHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// dg is the digest sha256:<64 times c>.
func dg(c string) string { return "sha256:" + strings.Repeat(c, 64) }

const (
	fileSum = "33997073eb6d" + "0123456789abcdef0123456789abcdef0123456789abcdef0123" // 64 hex
	nodeSum = "4f2b175a6d53a5c617a80dba2676238a0688cef28c6da4eba35c7d844e66fcfb"
)

var copyBytes = []byte("new manifest\n")

func images() string {
	return strings.Join([]string{
		"# the list",
		"docker.io/library/golang:1.26.12-bookworm@" + dg("a") + " patch",
		"docker.io/library/golang:1.26.12@" + dg("b") + " patch",
		"docker.io/library/golang:1.25-bookworm@" + dg("c") + " patch",
		"ghcr.io/berriai/litellm:1.108.17@" + dg("d") + " patch group litellm",
		"ghcr.io/berriai/litellm-helm:1.108.17@" + dg("e") + " patch group litellm",
		"https://example.org/temporal-1.8.0.tgz@sha256:" + strings.Repeat("5", 64) + " helm",
		"https://example.org/k8s-infra-0.17.1.tgz@sha256:" + strings.Repeat("6", 64) + " helm",
		"https://example.org/dl/histogram-quantile_linux_amd64.tar.gz@sha256:" + fileSum + " onto docker.io/library/alpine:3.18.12",
		"quay.io/jetstack/cert-manager-controller:v1.21.3@" + dg("f") + " bootstrap",
		"code.forgejo.org/forgejo/forgejo:17.0.2-rootless@" + dg("7") + " bootstrap",
		"docker.io/library/registry:3@" + dg("8"),
		"docker.io/library/node:22-bookworm-slim@" + dg("1"),
		"docker.io/library/node:24-bookworm-slim@" + dg("2"),
		"",
	}, "\n")
}

func filesList() string {
	return strings.Join([]string{
		"node v24.22.3 node-v24.22.3-linux-x64.tar.xz https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz " + nodeSum,
		"cnpg v1.30.2 cnpg.yaml https://example.org/cnpg.yaml " + sumHex(copyBytes),
		"golang 1.26.12 go1.26.12.linux-amd64.tar.gz https://go.dev/dl/go1.26.12.linux-amd64.tar.gz " + strings.Repeat("3", 64),
		"",
	}, "\n")
}

type fakeStore struct {
	digest string
	copy   []byte
	err    error
}

func (s fakeStore) FileImageDigest(archive, tag string) (string, error) {
	if archive != "histogram-quantile_linux_amd64.tar.gz" || tag != "33997073eb6d" {
		return "", errors.New("unexpected " + archive + ":" + tag)
	}
	return s.digest, s.err
}

func (s fakeStore) FileCopy(f pins.File) ([]byte, error) { return s.copy, s.err }

var store = fakeStore{digest: dg("9"), copy: copyBytes}

// tree is a tree with the two lists and the given files.
func tree(files map[string]string) map[string][]byte {
	out := map[string][]byte{follow.ImagesList: []byte(images()), follow.FilesList: []byte(filesList())}
	for p, c := range files {
		out[p] = []byte(c)
	}
	return out
}

var all = []policy.Part{{Name: "all", Paths: []string{"k8s", "Dockerfile"}}}

// Every form of value, behind: the line below the marker becomes what the
// list says, and the move names before and after.
func TestRunRewritesEachShape(t *testing.T) {
	old := dg("0")
	for _, tc := range []struct {
		name, marker, line, want string
		move                     follow.Move
	}{
		{"values tag with digest", "# pin ghcr.io/berriai/litellm",
			`      tag: "1.102.4@` + old + `"`, `      tag: "1.108.17@` + dg("d") + `"`,
			follow.Move{"ghcr.io/berriai/litellm", "1.102.4", "1.108.17", "1.108.17"}},
		{"full reference with the store prefix", "# pin ghcr.io/berriai/litellm",
			`image: git.example/upstream/ghcr.io/berriai/litellm:1.102.4@` + old, `image: git.example/upstream/ghcr.io/berriai/litellm:1.108.17@` + dg("d"),
			follow.Move{"ghcr.io/berriai/litellm", "1.102.4", "1.108.17", "1.108.17"}},
		{"runner label string", "# pin ghcr.io/berriai/litellm",
			`  - ubuntu-latest:docker://x/litellm:1.1.1@` + old, `  - ubuntu-latest:docker://x/litellm:1.108.17@` + dg("d"),
			follow.Move{"ghcr.io/berriai/litellm", "1.1.1", "1.108.17", "1.108.17"}},
		{"a dockerfile FROM with an alias", "# pin docker.io/library/golang:1.25-bookworm",
			`FROM ${UPSTREAM}docker.io/library/golang:1.25-bookworm@` + old + ` AS go`, `FROM ${UPSTREAM}docker.io/library/golang:1.25-bookworm@` + dg("c") + ` AS go`,
			follow.Move{"docker.io/library/golang:1.25-bookworm", "1.25-bookworm@000000000000", "1.25-bookworm@cccccccccccc", "1.25-bookworm"}},
		{"pattern with a digit run", "# pin docker.io/library/golang:1.26.*-bookworm",
			`FROM golang:1.26.11-bookworm@` + old, `FROM golang:1.26.12-bookworm@` + dg("a"),
			follow.Move{"docker.io/library/golang:1.26.*-bookworm", "1.26.11-bookworm", "1.26.12-bookworm", "1.26.12-bookworm"}},
		{"pattern of the plain tag", "# pin docker.io/library/golang:1.26.*",
			`FROM golang:1.26.11@` + old, `FROM golang:1.26.12@` + dg("b"),
			follow.Move{"docker.io/library/golang:1.26.*", "1.26.11", "1.26.12", "1.26.12"}},
		{"floating tag, digest moves", "# pin docker.io/library/registry",
			`image: reg/registry:3@` + old, `image: reg/registry:3@` + dg("8"),
			follow.Move{"docker.io/library/registry", "3@000000000000", "3@888888888888", "3"}},
		{"digest alone of an OCI chart", "# pin ghcr.io/berriai/litellm-helm",
			`  ref: {digest: "` + old + `"}`, `  ref: {digest: "` + dg("e") + `"}`,
			follow.Move{"ghcr.io/berriai/litellm-helm", "sha256:000000000000", "sha256:eeeeeeeeeeee", "1.108.17"}},
		{"kustomize images digest", "# pin quay.io/jetstack/cert-manager-controller",
			`- {name: quay.io/jetstack/cert-manager-controller, digest: "` + old + `"}`, `- {name: quay.io/jetstack/cert-manager-controller, digest: "` + dg("f") + `"}`,
			follow.Move{"quay.io/jetstack/cert-manager-controller", "sha256:000000000000", "sha256:ffffffffffff", "v1.21.3"}},
		{"tag and digest as two keys, the chart's own suffix left out", "# pin code.forgejo.org/forgejo/forgejo",
			`image: {tag: "17.0.1", digest: "` + old + `"}`, `image: {tag: "17.0.2", digest: "` + dg("7") + `"}`,
			follow.Move{"code.forgejo.org/forgejo/forgejo", "17.0.1", "17.0.2", "17.0.2-rootless"}},
		{"chart version", "# pin chart temporal",
			`      version: 1.7.0`, `      version: 1.8.0`,
			follow.Move{"chart temporal", "1.7.0", "1.8.0", "1.8.0"}},
		{"chart with a dash in its name", "# pin chart k8s-infra",
			`      version: "0.16.0"`, `      version: "0.17.1"`,
			follow.Move{"chart k8s-infra", "0.16.0", "0.17.1", "0.17.1"}},
		{"file-derived image", "# pin image-of histogram-quantile_linux_amd64.tar.gz",
			`          image: {tag: "111111111111@` + old + `"}`, `          image: {tag: "33997073eb6d@` + dg("9") + `"}`,
			follow.Move{"image-of histogram-quantile_linux_amd64.tar.gz", "111111111111", "33997073eb6d", "33997073eb6d"}},
		{"file version", "# pin file node",
			`ARG NODE_VERSION=v24.20.0`, `ARG NODE_VERSION=v24.22.3`,
			follow.Move{"file node", "v24.20.0", "v24.22.3", "v24.22.3"}},
		{"file URL", "# pin file node",
			`url: https://nodejs.org/dist/v24.20.0/node-v24.20.0-linux-x64.tar.xz`, `url: https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz`,
			follow.Move{"file node", "https://nodejs.org/dist/v24.20.0/node-v24.20.0-linux-x64.tar.xz", "https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz", "v24.22.3"}},
		{"go.mod's toolchain under a Go comment", "// pin file golang",
			`toolchain go1.25.14`, `toolchain go1.26.12`,
			follow.Move{"file golang", "go1.25.14", "go1.26.12", "1.26.12"}},
		{"file sha256", "# pin file node",
			`ARG NODE_SHA256=` + strings.Repeat("e", 64), `ARG NODE_SHA256=` + nodeSum,
			follow.Move{"file node", "sha256:eeeeeeeeeeee", "sha256:4f2b175a6d53", "v24.22.3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := tree(map[string]string{"k8s/f.yaml": "a: 1\n  " + tc.marker + "\n" + tc.line + "\nb: 2\n"})
			res, err := follow.Run(files, all, store)
			if err != nil {
				t.Fatal(err)
			}
			want := "a: 1\n  " + tc.marker + "\n" + tc.want + "\nb: 2\n"
			if got := string(res[0].Changes["k8s/f.yaml"]); got != want {
				t.Fatalf("file:\n%s\nwant:\n%s", got, want)
			}
			if !reflect.DeepEqual(res[0].Moves, []follow.Move{tc.move}) || res[0].Behind() != 1 {
				t.Fatalf("moves %+v, want %+v", res[0].Moves, tc.move)
			}
			if m := res[0].Markers; len(m) != 1 || m[0].Have != tc.line || m[0].Want != tc.want || m[0].Line != 3 {
				t.Fatalf("markers %+v, want have %q and want %q on line 3", m, tc.line, tc.want)
			}
		})
	}
}

// A copy marker replaces the file it names with the store's bytes of the
// list's line; offline it is known behind by its sha256 alone, and a copy as
// the list pins it is not behind.
func TestRunCopy(t *testing.T) {
	files := tree(map[string]string{
		"k8s/cnpg/kustomization.yaml": "resources:\n# pin copy cnpg\n- cnpg.yaml\n",
		"k8s/cnpg/cnpg.yaml":          "old manifest sha256:" + strings.Repeat("0", 64) + "\n",
	})
	res, err := follow.Run(files, all, store)
	if err != nil {
		t.Fatal(err)
	}
	r := res[0]
	if string(r.Changes["k8s/cnpg/cnpg.yaml"]) != string(copyBytes) || len(r.Changes) != 1 {
		t.Fatalf("changes %v, want the copy replaced by the store's bytes", r.Changes)
	}
	wantMove := follow.Move{"copy cnpg", "sha256:" + sumHex(files["k8s/cnpg/cnpg.yaml"])[:12], "v1.30.2", "v1.30.2"}
	if !reflect.DeepEqual(r.Moves, []follow.Move{wantMove}) {
		t.Fatalf("moves %+v, want %+v", r.Moves, wantMove)
	}
	if m := r.Markers[0]; m.Have != sumHex(files["k8s/cnpg/cnpg.yaml"]) || m.Want != sumHex(copyBytes) {
		t.Fatalf("marker %+v", m)
	}

	// offline: behind is known from the sha256, no bytes come
	res, err = follow.Run(files, all, follow.Offline{})
	if err != nil || res[0].Behind() != 1 || len(res[0].Changes) != 0 {
		t.Fatalf("offline: %+v, %v; want one move, no change", res[0], err)
	}

	// the copy as the list pins it is not behind
	files["k8s/cnpg/cnpg.yaml"] = copyBytes
	res, err = follow.Run(files, all, store)
	if err != nil || res[0].Behind() != 0 || len(res[0].Changes) != 0 {
		t.Fatalf("current copy: %+v, %v", res[0], err)
	}
}

// Run refuses a tree it cannot follow safely, naming file and line, and
// accepts the near misses beside each refusal: a marker that names no line or
// more than one, a marker outside its parts or in a hand part, a digest with
// no marker over it, a value newer than the list, a copy that leaves the tree
// or that the store holds other bytes of.
func TestRunRefusesWhatItCannotFollow(t *testing.T) {
	old := dg("0")
	hand := append([]policy.Part{{Name: "hand", ByHand: true, Paths: []string{"hand"}}}, all...)
	for _, tc := range []struct {
		name  string
		files map[string]string
		parts []policy.Part
		store follow.Store
		want  string // the place the refusal names; "" for none
	}{
		{"a key with no line", map[string]string{"k8s/f.yaml": "# pin ghcr.io/none/none\nimage: x:1@" + old + "\n"}, all, store, "k8s/f.yaml:1"},
		{"a key of several lines", map[string]string{"k8s/f.yaml": "# pin docker.io/library/golang\nimage: x:1@" + old + "\n"}, all, store, "k8s/f.yaml:1"},
		{"a value of no shape", map[string]string{"k8s/f.yaml": "# pin ghcr.io/berriai/litellm\nimage: latest\n"}, all, store, "k8s/f.yaml:1"},
		{"a marker outside every part", map[string]string{"other/f.yaml": "# pin chart temporal\nversion: 1.7.0\n"}, all, store, "other/f.yaml:1"},
		{"a marker in a hand part", map[string]string{"hand/f.yaml": "# pin chart temporal\nversion: 1.7.0\n"}, hand, store, "hand/f.yaml:1"},
		{"a marker in two parts", map[string]string{"k8s/f.yaml": "# pin chart temporal\nversion: 1.7.0\n"},
			[]policy.Part{{Name: "one", Paths: []string{"k8s"}}, {Name: "two", Paths: []string{"k8s/f.yaml"}}}, store, "k8s/f.yaml:1"},
		{"an unmarked digest", map[string]string{"k8s/f.yaml": "a: 1\nimage: x:1@" + dg("1") + "\n"}, all, store, "k8s/f.yaml:2"},
		{"an all-zero placeholder beside a real digest", map[string]string{"k8s/f.yaml": "digest: \"" + old + "\" other: " + dg("4") + "\n"}, all, store, "k8s/f.yaml:1"},
		{"a downgrade", map[string]string{"k8s/f.yaml": "# pin chart temporal\nversion: 1.9.0\n"}, all, store, "k8s/f.yaml:1"},
		{"a copy that leaves the tree", map[string]string{"k8s/f.yaml": "# pin copy cnpg\n- ../../x.yaml\n"}, all, store, "k8s/f.yaml:1"},
		{"a copy the store holds other bytes of", map[string]string{"k8s/f.yaml": "# pin copy cnpg\n- cnpg.yaml\n", "k8s/cnpg.yaml": "old\n"},
			all, fakeStore{copy: []byte("other\n")}, "cnpg"},
		{"a copy the store cannot give", map[string]string{"k8s/f.yaml": "# pin copy cnpg\n- cnpg.yaml\n", "k8s/cnpg.yaml": "old\n"},
			all, fakeStore{err: errors.New("boom")}, "cnpg"},

		{"digests no marker needs", map[string]string{
			"hand/talos.yaml":         "image: x@" + dg("1") + "\n",
			"k8s/cnpg.yaml":           "sha256:" + strings.Repeat("2", 64) + "\n",
			"k8s/f.yaml":              "# pin copy cnpg\n- cnpg.yaml\n",
			"k8s/blob.bin":            "\x00image: x@" + dg("1") + "\n",
			"k8s/own.yaml":            "image: git.aisoftwarefactory.world/sf/factory-gateway:main@" + dg("3") + "\n",
			"k8s/zero.yaml":           "digest: \"" + old + "\"\n",
			"factory/projects/p.yaml": "  chromium:\n    digest: " + dg("6") + "\n",
		}, hand, follow.Offline{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := follow.Run(tree(tc.files), tc.parts, tc.store)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal %v, want one naming %s", err, tc.want)
			}
		})
	}
}

// A move can change stored data when a number up to the part's data step
// moves, or when those numbers cannot be read.
func TestAMoveChangesDataFromThePartsStepOn(t *testing.T) {
	for _, tc := range []struct {
		key, before, after, level string
		want                      bool
	}{
		{"code.forgejo.org/forgejo/forgejo", "17.0.1", "17.0.2", policy.DataMinor, false},
		{"code.forgejo.org/forgejo/forgejo", "17.0.2", "17.1.0", policy.DataMinor, true},
		{"code.forgejo.org/forgejo/forgejo", "17.0.2-rootless@000000000000", "17.0.2-rootless@111111111111", policy.DataMinor, false},
		{"ghcr.io/cloudnative-pg/postgresql", "18.6-system-trixie", "18.7-system-trixie", policy.DataMajor, false},
		{"ghcr.io/cloudnative-pg/postgresql", "18.7-system-trixie", "19.0-system-trixie", policy.DataMajor, true},
		{"quay.io/openbao/openbao", "v2.7.3", "v2.8.0", policy.DataMinor, true},
		{"ghcr.io/openbao/charts/openbao", "sha256:000000000000", "sha256:111111111111", policy.DataMinor, true},
		{"docker.io/library/registry", "3@000000000000", "3@111111111111", policy.DataMinor, true},
		{"image-of quantile.tar.gz", "33997073eb6d", "33997073ffff", policy.DataMajor, true},
		{"docker.io/library/registry", "3", "4", "", false},
		{"ghcr.io/fluxcd/source-controller", "v1.9.2", "v1.9.3", policy.DataPatch, true},
		{"ghcr.io/fluxcd/source-controller", "v1.9.2@000000000000", "v1.9.2@111111111111", policy.DataPatch, false},
		{"ghcr.io/fluxcd/source-controller", "v1.9.2", "v1.10.0", policy.DataPatch, true},
		{"ghcr.io/fluxcd/source-controller", "v1.9.2", "v2.0.0", policy.DataPatch, true},
		{"docker.io/clickhouse/clickhouse-server", "25.12.11.4", "25.12.11.5", policy.DataPatch, true},
		{"ghcr.io/fluxcd/charts/flux", "sha256:000000000000", "sha256:111111111111", policy.DataPatch, true},
		{"ghcr.io/fluxcd/source-controller", "v1.9.2", "v2.0.0", policy.DataMajor, true},
		{"ghcr.io/fluxcd/source-controller", "v1.9.2", "v1.10.0", policy.DataMajor, false},
	} {
		if got := (follow.Move{Key: tc.key, Before: tc.before, After: tc.after}).ChangesData(tc.level); got != tc.want {
			t.Errorf("%s %s to %s with data %q: %v, want %v", tc.key, tc.before, tc.after, tc.level, got, tc.want)
		}
	}
}
