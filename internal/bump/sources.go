package bump

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// A source lists the tags a maker offers for one line: an image's tags,
// or the tags of a file's releases.
type source interface {
	tags(ctx context.Context, w *Web) ([]string, error)
}

// registryTags lists an image's tags through its registry's API, page by
// page as the Link header leads.
type registryTags struct{ name string }

func (s registryTags) tags(ctx context.Context, w *Web) ([]string, error) {
	host, repo := registryAPI(s.name)
	var all []string
	next := "/v2/" + repo + "/tags/list?n=1000"
	for next != "" {
		b, h, err := w.get(ctx, "https://"+host+next)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(b, &page); err != nil {
			return nil, fmt.Errorf("the tags of %s: %w", s.name, err)
		}
		all = append(all, page.Tags...)
		next = ""
		if m := nextPage.FindStringSubmatch(h.Get("Link")); m != nil {
			next = m[1]
		}
	}
	return all, nil
}

var nextPage = regexp.MustCompile(`<([^>]*)>;\s*rel="next"`)

// releases lists the tags of a repository's releases on GitHub or a
// Forgejo, drafts and pre-releases left out.
type releases struct {
	api string // the releases API's URL
}

func githubReleases(repo string) releases {
	return releases{"https://api.github.com/repos/" + repo + "/releases?per_page=100"}
}

func forgejoReleases(host, repo string) releases {
	return releases{"https://" + host + "/api/v1/repos/" + repo + "/releases?limit=50"}
}

func (s releases) tags(ctx context.Context, w *Web) ([]string, error) {
	b, _, err := w.get(ctx, s.api)
	if err != nil {
		return nil, err
	}
	var rs []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, fmt.Errorf("%s: %w", s.api, err)
	}
	var tags []string
	for _, r := range rs {
		if !r.Draft && !r.Prerelease {
			tags = append(tags, r.Tag)
		}
	}
	return tags, nil
}

// nodeReleases lists Node's versions from nodejs.org's index.
type nodeReleases struct{}

func (nodeReleases) tags(ctx context.Context, w *Web) ([]string, error) {
	b, _, err := w.get(ctx, "https://nodejs.org/dist/index.json")
	if err != nil {
		return nil, err
	}
	var vs []struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &vs); err != nil {
		return nil, fmt.Errorf("nodejs.org's index: %w", err)
	}
	tags := make([]string, len(vs))
	for i, v := range vs {
		tags[i] = v.Version
	}
	return tags, nil
}

// goReleases lists Go's stable versions (go1.25.14) from go.dev's download
// index, every minor's, not the newest two only.
type goReleases struct{}

func (goReleases) tags(ctx context.Context, w *Web) ([]string, error) {
	b, _, err := w.get(ctx, "https://go.dev/dl/?mode=json&include=all")
	if err != nil {
		return nil, err
	}
	var rs []struct {
		Version string `json:"version"`
		Stable  bool   `json:"stable"`
	}
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, fmt.Errorf("go.dev's index: %w", err)
	}
	var tags []string
	for _, r := range rs {
		if r.Stable {
			tags = append(tags, r.Version)
		}
	}
	return tags, nil
}

var goTarball = regexp.MustCompile(`^/dl/(go\d+(?:\.\d+)+)\.`)

// registryAPI is the host and repository of an image name's registry API.
func registryAPI(name string) (host, repo string) {
	host, repo, _ = strings.Cut(name, "/")
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	return host, repo
}

// imageSource is where an image's tags are listed: its registry, or for a
// registry that lists none the releases that name its versions.
func imageSource(name string) source {
	if host, _ := registryAPI(name); host == "factory.talos.dev" {
		return githubReleases("siderolabs/talos")
	}
	return registryTags{name}
}

// naming are the lines whose releases name the versions of images, by the name of an
// image or the package of a file on the lists: what the texts call its maker's product, and the
// read of the tags that its release tag names, by image. An image that the release
// does not name is missing.
var naming = map[string]struct {
	product string
	names   func(ctx context.Context, w *Web, tag string) (map[string]string, error)
}{
	// a Talos release is tested with one set of Kubernetes, etcd, coredns and pause
	"ghcr.io/siderolabs/talosctl": {"Talos", talosNames},
	// Cilium's agent runs with the build of envoy that its chart pins
	"quay.io/cilium/cilium": {"Cilium", ciliumNames},
	// Flux's release is one manifest, which names its controllers
	"flux2": {"Flux", fluxNames},
}

// The program's source at the tag holds the set as text, which talosctl images
// default prints. The release's own page names it too, but not on each release:
// v1.15.0's does not.
var (
	talosFiles = []string{"pkg/machinery/constants/constants.go", "pkg/images/list.go"}
	goString   = regexp.MustCompile(`(?m)^\s*(?:const\s+)?(\w+)\s*=\s*"([^"\s]+)"\s*$`)
)

// talosNames are the tags that Talos release tag names.
func talosNames(ctx context.Context, w *Web, tag string) (map[string]string, error) {
	held := map[string]string{}
	for _, f := range talosFiles {
		b, _, err := w.get(ctx, "https://raw.githubusercontent.com/siderolabs/talos/"+tag+"/"+f)
		if err != nil {
			return nil, err
		}
		for _, m := range goString.FindAllStringSubmatch(string(b), -1) {
			held[m[1]] = m[2]
		}
	}
	names := map[string]string{}
	add := func(image, prefix, version string) {
		if held[image] != "" && held[version] != "" {
			names[held[image]] = prefix + held[version]
		}
	}
	for _, image := range []string{"KubernetesAPIServerImage", "KubernetesControllerManagerImage", "KubernetesSchedulerImage", "KubeProxyImage", "KubeletImage"} {
		add(image, "v", "DefaultKubernetesVersion")
	}
	add("EtcdImage", "", "DefaultEtcdVersion")
	add("CoreDNSImage", "", "DefaultCoreDNSVersion")
	if name, version, ok := strings.Cut(held["DefaultSandboxImage"], ":"); ok {
		names[name] = version
	}
	return names, nil
}

// ciliumNames is the envoy tag that Cilium release tag names, in the values of its
// chart in Cilium's source at the tag. The published chart has the same one.
func ciliumNames(ctx context.Context, w *Web, tag string) (map[string]string, error) {
	u := "https://raw.githubusercontent.com/cilium/cilium/" + tag + "/install/kubernetes/cilium/values.yaml"
	b, _, err := w.get(ctx, u)
	if err != nil {
		return nil, err
	}
	var values struct {
		Envoy struct {
			Image struct{ Repository, Tag string }
		}
	}
	if err := yaml.Unmarshal(b, &values); err != nil {
		return nil, fmt.Errorf("GET %s: %w", u, err)
	}
	if values.Envoy.Image.Tag == "" {
		return map[string]string{}, nil
	}
	return map[string]string{values.Envoy.Image.Repository: values.Envoy.Image.Tag}, nil
}

// fluxNames are the tags of the controllers that Flux release tag names: the image of
// each Deployment of its install.yaml, the file of the line flux2, whose image has the
// Deployment's name.
func fluxNames(ctx context.Context, w *Web, tag string) (map[string]string, error) {
	u := "https://github.com/fluxcd/flux2/releases/download/" + tag + "/install.yaml"
	b, _, err := w.get(ctx, u)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for docs := yaml.NewDecoder(bytes.NewReader(b)); ; {
		var o struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Template struct {
					Spec struct{ Containers []struct{ Image string } }
				}
			}
		}
		switch err := docs.Decode(&o); {
		case err == io.EOF:
			return names, nil
		case err != nil:
			return nil, fmt.Errorf("GET %s: %w", u, err)
		case o.Kind != "Deployment":
			continue
		}
		for _, c := range o.Spec.Template.Spec.Containers {
			if image, version, ok := strings.Cut(c.Image, ":"); ok && strings.HasSuffix(image, "/"+o.Metadata.Name) {
				names[image] = version
			}
		}
	}
}

// fileSource is where the versions of a file's URL are listed, and the tag
// the URL holds: a GitHub or Forgejo release download, nodejs.org's dist,
// or a Go tarball of go.dev. A URL of none has no versions: its line keeps its URL.
func fileSource(raw string) (source, string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", false
	}
	parts := strings.Split(u.EscapedPath(), "/")
	switch {
	case u.Host == "go.dev" && goTarball.MatchString(u.Path):
		return goReleases{}, goTarball.FindStringSubmatch(u.Path)[1], true
	case u.Host == "nodejs.org" && len(parts) > 3 && parts[1] == "dist":
		return nodeReleases{}, parts[2], true
	case len(parts) > 5 && parts[3] == "releases" && parts[4] == "download":
		tag, err := url.PathUnescape(parts[5])
		if err != nil {
			return nil, "", false
		}
		repo := parts[1] + "/" + parts[2]
		if u.Host == "github.com" {
			return githubReleases(repo), tag, true
		}
		return forgejoReleases(u.Host, repo), tag, true
	}
	return nil, "", false
}

var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// amd64Digest is the digest of name:tag's linux/amd64 manifest, as
// `crane digest --platform linux/amd64` gives it: an index's entry for the
// platform, or a single manifest's own (an OCI chart's).
func amd64Digest(ctx context.Context, w *Web, name, tag string) (string, error) {
	host, repo := registryAPI(name)
	b, h, err := w.get(ctx, "https://"+host+"/v2/"+repo+"/manifests/"+tag, manifestTypes...)
	if err != nil {
		return "", err
	}
	var m struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", fmt.Errorf("the manifest of %s:%s: %w", name, tag, err)
	}
	if m.Manifests == nil {
		if d := h.Get("Docker-Content-Digest"); d != "" {
			return d, nil
		}
		s := sha256.Sum256(b)
		return "sha256:" + hex.EncodeToString(s[:]), nil
	}
	for _, e := range m.Manifests {
		if e.Platform.OS == "linux" && e.Platform.Architecture == "amd64" {
			return e.Digest, nil
		}
	}
	return "", fmt.Errorf("%s:%s has no linux/amd64 image", name, tag)
}

// debianSnapshot is the snapshot.debian.org time a Debian image name:tag
// (bookworm-slim) at digest was made from: the date of the newest dated tag
// (bookworm-20261123-slim) that names the same image, at midnight.
func debianSnapshot(ctx context.Context, w *Web, name, tag, digest string) (string, error) {
	codename, rest, _ := strings.Cut(tag, "-")
	if rest != "" {
		rest = "-" + regexp.QuoteMeta(rest)
	}
	dated := regexp.MustCompile("^" + regexp.QuoteMeta(codename) + `-(\d{8})` + rest + "$")
	tags, err := registryTags{name}.tags(ctx, w)
	if err != nil {
		return "", err
	}
	var dates []string
	for _, t := range tags {
		if m := dated.FindStringSubmatch(t); m != nil {
			dates = append(dates, m[1])
		}
	}
	slices.Sort(dates)
	// the newest first: the image is one of the newest
	for _, d := range slices.Backward(dates) {
		got, err := amd64Digest(ctx, w, name, strings.Replace(tag, codename, codename+"-"+d, 1))
		if err != nil {
			return "", err
		}
		if got == digest {
			return d + "T000000Z", nil
		}
	}
	return "", fmt.Errorf("no dated tag of %s:%s names its image %s", name, tag, digest)
}

// pgdgVersions are the versions of each package the PGDG archive's dist
// serves now (bookworm-pgdg), oldest first.
func pgdgVersions(ctx context.Context, w *Web, dist string) (map[string][]string, error) {
	u := "https://apt.postgresql.org/pub/repos/apt/dists/" + dist + "/main/binary-amd64/Packages.gz"
	b, _, err := w.get(ctx, u)
	if err != nil {
		return nil, err
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	served := map[string][]string{}
	sc := bufio.NewScanner(io.LimitReader(z, maxAnswer))
	sc.Buffer(nil, 1<<20)
	pkg := ""
	for sc.Scan() {
		if p, ok := strings.CutPrefix(sc.Text(), "Package: "); ok {
			pkg = p
		} else if v, ok := strings.CutPrefix(sc.Text(), "Version: "); ok {
			served[pkg] = append(served[pkg], v)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	for _, vs := range served {
		slices.SortFunc(vs, func(a, b string) int {
			if debianLess(a, b) {
				return -1
			}
			return 1
		})
	}
	return served, nil
}
