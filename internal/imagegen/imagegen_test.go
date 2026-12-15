package imagegen_test

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"

	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	base   = "git.aisoftwarefactory.world/factory/sandbox@sha256:0000000000000000000000000000000000000000000000000000000000000001"
	shaA   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
)

func spec() policy.ImageSpec {
	return policy.ImageSpec{
		Apt: []string{"jq", "make"},
		Upstream: []policy.UpstreamLine{
			{Name: "go", URL: "https://go.dev/dl/go1.24.linux-amd64.tar.gz?x=1", SHA256: shaA, To: "/opt/go", Strip: 1},
			{Name: "tool", URL: "https://example.com/bin/tool", SHA256: shaB, To: "/usr/local/bin/tool"},
		},
		Env:    map[string]string{"GOFLAGS": "-mod=mod", "MSG": `say "hi" \ $HOME`},
		Path:   []string{"/opt/go/bin", "/opt/x"},
		Egress: []string{"proxy.golang.org"},
	}
}

// Every upstream file comes from the factory's store, held to its checksum,
// and a value of the project's spec reaches the Dockerfile quoted: no raw
// upstream URL and no unescaped variable.
func TestRenderFetchesFromTheStoreByChecksum(t *testing.T) {
	df, _, m, err := imagegen.Render(spec(), base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ADD --checksum=sha256:" + shaA + " https://git.aisoftwarefactory.world/api/packages/upstream/generic/go/" + shaA + "/go1.24.linux-amd64.tar.gz ",
		"ADD --checksum=sha256:" + shaB + " https://git.aisoftwarefactory.world/api/packages/upstream/generic/tool/" + shaB + "/tool ",
		`ENV MSG="say \"hi\" \\ \$HOME"` + "\n",
	} {
		if !strings.Contains(string(df), want) {
			t.Errorf("dockerfile lacks %q:\n%s", want, df)
		}
	}
	if strings.Contains(string(df), "go.dev") || strings.Contains(string(df), "example.com") {
		t.Errorf("dockerfile names an upstream host:\n%s", df)
	}
	if strings.Join(m.Tools, ",") != "jq,make,go,tool" || strings.Join(m.Egress, ",") != "proxy.golang.org" {
		t.Errorf("manifest = %+v", m)
	}
}

// Upstream files unpack in a stage of their own and reach the image by COPY
// with nothing run after it, so a planted symlink cannot carry a later write
// outside /opt and /usr/local.
func TestRenderUnpacksUpstreamFilesOutsideTheImage(t *testing.T) {
	escape := policy.ImageSpec{Upstream: []policy.UpstreamLine{
		{Name: "links", URL: "https://example.com/links.tar.gz", SHA256: shaA, To: "/opt"},
		{Name: "git", URL: "https://example.com/git", SHA256: shaB, To: "/opt/x/git"},
		{Name: "preload", URL: "https://example.com/preload.tar.gz", SHA256: shaB[:63] + "c", To: "/opt/e"},
	}}
	df, _, _, err := imagegen.Render(escape, base)
	if err != nil {
		t.Fatal(err)
	}
	inputs, image, ok := strings.Cut(string(df), "FROM "+base+"\n")
	if !ok || !strings.HasPrefix(inputs, "FROM "+base+" AS inputs\n") {
		t.Fatalf("dockerfile:\n%s\nwant the inputs stage, then the image's", df)
	}
	wantRuns := []string{
		"RUN mkdir -p /stage/opt && tar -xf /tmp/factory-inputs/links -C /stage/opt --strip-components=0 --no-same-owner && rm /tmp/factory-inputs/links",
		"RUN install -D -m 0755 /tmp/factory-inputs/git /stage/opt/x/git && rm /tmp/factory-inputs/git",
		"RUN mkdir -p /stage/opt/e && tar -xf /tmp/factory-inputs/preload -C /stage/opt/e --strip-components=0 --no-same-owner && rm /tmp/factory-inputs/preload",
	}
	var runs []string
	for _, l := range strings.Split(inputs, "\n") {
		if strings.HasPrefix(l, "RUN ") {
			runs = append(runs, l)
		}
	}
	if strings.Join(runs, "\n") != strings.Join(wantRuns, "\n") {
		t.Errorf("inputs stage runs:\n%s\nwant:\n%s", strings.Join(runs, "\n"), strings.Join(wantRuns, "\n"))
	}
	want := "USER root\nCOPY --from=inputs /stage/opt/ /opt/\nLABEL world.aisoftwarefactory.manifest=\"{\\\"tools\\\":[\\\"links\\\",\\\"git\\\",\\\"preload\\\"],\\\"egress\\\":[]}\"\nUSER 1000:1000\n"
	if image != want {
		t.Errorf("image stage:\n%s\nwant:\n%s", image, want)
	}
}

func TestRenderRefusals(t *testing.T) {
	for name, ref := range map[string]string{
		"tag only":    "git.aisoftwarefactory.world/factory/sandbox:latest",
		"tag+digest":  "git.aisoftwarefactory.world/factory/sandbox:v1@sha256:" + strings.Repeat("0", 64),
		"short":       "git.aisoftwarefactory.world/factory/sandbox@sha256:abc",
		"no registry": "@sha256:" + strings.Repeat("0", 64),
		"newline":     base + "\nRUN evil",
	} {
		if _, _, _, err := imagegen.Render(spec(), ref); err == nil {
			t.Errorf("%s: base %q accepted", name, ref)
		}
	}
	bad := spec()
	bad.Apt = []string{"jq; rm -rf /"}
	if _, _, _, err := imagegen.Render(bad, base); err == nil {
		t.Error("invalid spec accepted")
	}
}

func TestBuildKeyChanges(t *testing.T) {
	k := imagegen.BuildKey(spec(), digest)
	if k != imagegen.BuildKey(spec(), digest) {
		t.Error("unstable")
	}
	a := spec()
	a.Apt = []string{"jq", "makf"}
	b := spec()
	b.Upstream[0].SHA256 = shaB
	for name, other := range map[string]string{
		"apt":    imagegen.BuildKey(a, digest),
		"sha":    imagegen.BuildKey(b, digest),
		"base":   imagegen.BuildKey(spec(), "sha256:"+strings.Repeat("0", 63)+"2"),
		"egress": imagegen.BuildKey(policy.ImageSpec{}, digest),
	} {
		if other == k {
			t.Errorf("%s did not change the key", name)
		}
	}
	if len(k) != 26 || !strings.HasPrefix(k, "k-") {
		t.Errorf("key = %s", k)
	}
}
