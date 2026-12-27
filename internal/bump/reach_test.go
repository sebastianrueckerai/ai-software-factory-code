package bump

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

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
			changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": lines("v1.37.0", "b")}, nil, nil)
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
	changed, report := Bump(context.Background(), w, files, nil, nil)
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
			changed, report := Bump(context.Background(), w, files, nil, nil)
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
	changed, report := Bump(context.Background(), w, map[string]string{"upstream-images.txt": "docker.io/alpine/k8s:1.36.8@" + digestOf("a") + " minor-of registry.k8s.io/kube-apiserver\n"}, nil, nil)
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
	changed, report := Bump(context.Background(), w, files("1.36.4", "a", strings.Repeat("c", 64)), nil, nil)
	if want := files("1.38.1", "b", sumOf(body)); !reflect.DeepEqual(changed, want) || len(report.Failed) != 0 {
		t.Errorf("changed\n%v\nfailed %q\nwant\n%v", changed, report.Failed, want)
	}
}
