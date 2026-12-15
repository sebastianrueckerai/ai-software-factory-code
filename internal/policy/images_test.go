package policy_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const goodSHA = "3046e0404fdc60fb80307e7a47824ba07477364178a4d09baa8548496dd6d43b"

func oneImage(spec policy.ImageSpec) policy.ImagesFile {
	return policy.ImagesFile{Images: map[string]policy.ImageSpec{"img": spec}}
}

func oneUpstream(u policy.UpstreamLine) policy.ImagesFile {
	if u.Name == "" {
		u.Name = "tool"
	}
	if u.URL == "" {
		u.URL = "https://example.com/tool"
	}
	if u.SHA256 == "" {
		u.SHA256 = goodSHA
	}
	if u.To == "" {
		u.To = "/usr/local/bin/tool"
	}
	return oneImage(policy.ImageSpec{Upstream: []policy.UpstreamLine{u}})
}

func wantOne(t *testing.T, got []string, parts ...string) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("findings = %q, want exactly one", got)
	}
	for _, p := range parts {
		if !strings.Contains(got[0], p) {
			t.Errorf("finding %q lacks %q", got[0], p)
		}
	}
}

// Every value of an image spec lands in a Dockerfile or the sandbox's
// network: each refusal names the image and the field.
func TestImagesFileRefusals(t *testing.T) {
	curl := func(spec policy.ImageSpec) policy.ImagesFile {
		spec.Apt = append(spec.Apt, "curl")
		return oneImage(spec)
	}
	for _, c := range []struct {
		name  string
		file  policy.ImagesFile
		field string
	}{
		{"no tool", oneImage(policy.ImageSpec{Egress: []string{"pypi.org"}}), "upstream"},
		{"apt version", oneImage(policy.ImageSpec{Apt: []string{"chromium=120"}}), "apt"},
		{"short sha", oneUpstream(policy.UpstreamLine{SHA256: "abc"}), "sha256"},
		{"http", oneUpstream(policy.UpstreamLine{URL: "http://example.com/tool"}), "url"},
		{"percent newline", oneUpstream(policy.UpstreamLine{URL: "https://example.com/a%0aRUN%20evil"}), "url"},
		{"newline in to", oneUpstream(policy.UpstreamLine{To: "/opt/a\nRUN x"}), "to"},
		{"git's place", oneUpstream(policy.UpstreamLine{To: "/usr/bin/git"}), "to"},
		{"preload", oneUpstream(policy.UpstreamLine{To: "/etc/ld.so.preload"}), "to"},
		{"strip on plain file", oneUpstream(policy.UpstreamLine{Strip: 1}), "strip"},
		{"env preload", curl(policy.ImageSpec{Env: map[string]string{"LD_PRELOAD": "v"}}), "env"},
		{"env proxy", curl(policy.ImageSpec{Env: map[string]string{"HTTPS_PROXY": "v"}}), "env"},
		{"env newline", curl(policy.ImageSpec{Env: map[string]string{"GOOD": "a\nb"}}), "env"},
		{"path relative", curl(policy.ImageSpec{Path: []string{"bin"}}), "path"},
		{"path colon", curl(policy.ImageSpec{Path: []string{"/a:b"}}), "path"},
		{"egress address", curl(policy.ImageSpec{Egress: []string{"1.2.3.4"}}), "egress"},
		{"egress wildcard", curl(policy.ImageSpec{Egress: []string{"*.example.com"}}), "egress"},
		{"egress localhost", curl(policy.ImageSpec{Egress: []string{"localhost"}}), "egress"},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantOne(t, c.file.Validate(), `image "img"`, c.field)
		})
	}
}
