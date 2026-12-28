package bump

import (
	"context"
	"maps"
	"reflect"
	"strings"
	"testing"
)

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
	if len(report.Behind) != 2 || len(report.Held) != 3 || !strings.HasPrefix(report.Held[2], "the 6 lines that follow ghcr.io/siderolabs/talosctl: not looked up: the versions that Talos v1.15.2 names: ") {
		t.Errorf("behind %+v, held %q; want the two lines of Talos and why the others are unknown", report.Behind, report.Held)
	}
	answers = talosWeb()
	delete(answers, gh+"siderolabs/talos/releases?per_page=100")
	w, _ = newWeb(answers)
	_, report = Bump(context.Background(), w, images(before("hold ", "hold ")), nil, nil, Known{})
	if len(report.Behind) != 1 || len(report.Held) != 3 || report.Held[2] != "the 6 lines that follow ghcr.io/siderolabs/talosctl: not looked up, since the lookup of its group failed" {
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

// Only Talos's releases are read, so a line that follows another image stays with it.
func TestALineThatFollowsAnotherImageStays(t *testing.T) {
	w, _ := newWeb(nil)
	list := "quay.io/cilium/cilium:v1.20.6@" + digestOf("a") + "\nquay.io/cilium/cilium-envoy:v1.39.6@" + digestOf("a") + " named-by quay.io/cilium/cilium\n"
	changed, report := Bump(context.Background(), w, images(list), nil, nil, Known{})
	if want := "quay.io/cilium/cilium-envoy carries named-by quay.io/cilium/cilium, and only a release of ghcr.io/siderolabs/talosctl is read for the versions it names"; len(changed) != 0 || len(report.Failed) == 0 || !strings.Contains(report.Failed[0], want) {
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
