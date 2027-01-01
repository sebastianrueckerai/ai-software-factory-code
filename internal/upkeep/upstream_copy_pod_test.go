package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// upstreamSeen is a pod the run created, with the store accounts that existed
// when it did.
type upstreamSeen struct {
	upstreamPod
	Accounts []string
	// Held are the tokens of the bot while the pod ran.
	Held []forgetest.Token
}

// copyWith runs Copy over the files with every pod answering by fn.
func (r *upstreamRig) copyWith(files map[string][]byte, fn func(upstreamPod) (string, int32)) ([]string, error, []upstreamSeen) {
	var seen []upstreamSeen
	r.answer(func(p upstreamPod) (string, int32) {
		seen = append(seen, upstreamSeen{upstreamPod: p, Accounts: storeAccounts(r.forge)})
		return fn(p)
	})
	findings, err := r.pod.Copy(context.Background(), files)
	return findings, err, seen
}

func upstreamClean(upstreamPod) (string, int32) { return "", 0 }

func TestTheCopyPodRunsMainsScriptsOverTheHeadsFilesInTheRunnerImage(t *testing.T) {
	r := newUpstreamRig(t)
	r.pod.Accounts.Sweep(t.Context()) // the next one is due in 10 minutes, unless a run ends
	findings, err, seen := r.copyWith(upstreamCopyFiles(), upstreamClean)
	if err != nil || len(findings) != 0 || len(seen) != 1 {
		t.Fatalf("findings %q, err %v, %d pods", findings, err, len(seen))
	}
	p := seen[0]
	if !strings.HasPrefix(p.Namespace, "factory-agents-upstream-") || p.Name != "upstream-copy" {
		t.Errorf("pod %s/%s", p.Namespace, p.Name)
	}
	labels := p.Labels
	if labels["pod-security.kubernetes.io/enforce"] != "restricted" || labels["factory.ai/upstream-copy"] != "true" ||
		!strings.HasPrefix(fmt.Sprint(labels["factory.ai/task"]), "upstream-") {
		t.Errorf("namespace labels %v", labels)
	}
	account, _ := labels["factory.ai/store-account"].(string)
	if want := []string{account + " upstream/upstream-copy write:package " + p.Namespace}; account == "" || !slices.Equal(p.Accounts, want) {
		t.Errorf("store accounts while the pod ran: %q, want %q", p.Accounts, want)
	}
	r.pod.Accounts.Sweep(t.Context())
	if left := storeAccounts(r.forge); len(left) != 0 {
		t.Errorf("store accounts after the run: %q", left)
	}
	wantSecret := map[string]string{
		"user": account, "password": p.Secret["password"],
		"upstream-images.txt": upstreamGoLine + "\n", "upstream-files.txt": upstreamNodeLine + "\n",
		"go.mod": "module example.com/m\n", "go.sum": "example.com/x v1.0.0 h1:x=\n",
		"package.json": `{"dependencies":{}}` + "\n", "package-lock.json": `{"lockfileVersion":3}` + "\n",
		"upstream-copy": "# main's upstream-copy\n", "upstream-files": "# main's upstream-files\n",
	}
	if p.Secret["password"] == "" || p.Secret["password"] == r.forge.AdminPassword {
		t.Errorf("the Secret's password %q is empty or the site admin's", p.Secret["password"])
	}
	if !maps.Equal(p.Secret, wantSecret) {
		t.Errorf("the pod's Secret = %v, want %v", p.Secret, wantSecret)
	}
	raw, _ := json.Marshal(p.Spec)
	if strings.Contains(string(raw), p.Secret["password"]) || strings.Contains(string(raw), r.forge.AdminPassword) {
		t.Error("the stored pod spec carries a password")
	}
	spec := p.Spec["spec"].(map[string]any)
	if spec["runtimeClassName"] != "gvisor" || spec["automountServiceAccountToken"] != false {
		t.Errorf("runtimeClassName %v, automount %v", spec["runtimeClassName"], spec["automountServiceAccountToken"])
	}
	// 25 minutes: the wait's bound is the deadline and the 2 minutes of start grace
	if got := spec["activeDeadlineSeconds"]; got != float64(25*60) {
		t.Errorf("activeDeadlineSeconds = %v, want 1500", got)
	}
	c := spec["containers"].([]any)[0].(map[string]any)
	if c["image"] != upstreamRunnerImage {
		t.Errorf("image = %v, want the CI runner's %s", c["image"], upstreamRunnerImage)
	}
	cmd := c["command"].([]any)
	if len(cmd) != 3 || cmd[0] != "bash" || cmd[1] != "-c" || c["args"] != nil {
		t.Fatalf("command %v, args %v, want bash running the program", c["command"], c["args"])
	}
	program := cmd[2].(string)
	for _, want := range []string{
		`cp "$in/upstream-images.txt" upstream-images.txt`, `cp "$in/upstream-files.txt" upstream-files.txt`,
		`cp "$in/go.mod" go.mod`, `cp "$in/go.sum" go.sum`,
		`cp "$in/package.json" opencode-plugin/package.json`, `cp "$in/package-lock.json" opencode-plugin/package-lock.json`,
		`cp "$in/upstream-copy" scripts/upstream-copy`, `cp "$in/upstream-files" scripts/upstream-files`,
		"bash scripts/upstream-copy ", "bash scripts/upstream-files ",
	} {
		if !strings.Contains(program, want) {
			t.Errorf("the program lacks %q:\n%s", want, program)
		}
	}
	// the program runs main's two scripts and nothing else the Secret holds
	if runs := regexp.MustCompile(`(?m)^(bash|sh|make|\./)\S*\s+\S+`).FindAllString(program, -1); !slices.Equal(runs, []string{"bash scripts/upstream-copy", "bash scripts/upstream-files"}) {
		t.Errorf("the program runs %q, want main's two scripts alone", runs)
	}
	// go reaches Athens, which the egress admits, never proxy.golang.org,
	// whose downloads redirect to storage.googleapis.com
	if want := `[{"name":"UPSTREAM_STORE","value":"store.example/upstream"},{"name":"GOPROXY","value":"http://` + worker.AthensHost + `:3000"},{"name":"GOSUMDB","value":"sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8 http://` + worker.AthensHost + `:3000/sumdb/sum.golang.org"}]`; upstreamJSON(c["env"]) != want {
		t.Errorf("env = %s, want %s alone: the token is a file", upstreamJSON(c["env"]), want)
	}
	res := c["resources"].(map[string]any)["limits"].(map[string]any)
	if res["cpu"] == nil || res["memory"] == nil {
		t.Errorf("limits = %v, want cpu and memory", res)
	}
	sc := c["securityContext"].(map[string]any)
	if sc["runAsNonRoot"] != true || sc["runAsUser"] == float64(0) || sc["readOnlyRootFilesystem"] != true || sc["allowPrivilegeEscalation"] != false {
		t.Errorf("securityContext = %v", sc)
	}
	volumes := map[string]map[string]any{}
	for _, v := range spec["volumes"].([]any) {
		volumes[v.(map[string]any)["name"].(string)] = v.(map[string]any)
	}
	mounts := map[string]map[string]any{}
	for _, m := range c["volumeMounts"].([]any) {
		mounts[m.(map[string]any)["mountPath"].(string)] = m.(map[string]any)
	}
	secretDir, _ := upstreamSecretMount(p.upstreamPod)
	login := mounts[secretDir]
	if login == nil || login["readOnly"] != true || volumes[login["name"].(string)]["secret"].(map[string]any)["secretName"] != "upstream-copy-login" {
		t.Errorf("the Secret's mount %v of volumes %v, want upstream-copy-login read-only", login, volumes)
	}
	// the root is read-only: the work directory, crane's login, go's module cache and npm's logs live on these
	for _, dir := range []string{"/tmp", "/home/runner"} {
		if m := mounts[dir]; m == nil || volumes[m["name"].(string)]["emptyDir"] == nil {
			t.Errorf("no emptyDir at %s in %v", dir, mounts)
		}
	}
}

// The run's context ends, as an activity's deadline or a worker's stop ends
// it: the error carries the pod's state, scrubbed, and the namespace goes on a
// context of its own. The next sweep takes the store account.
func TestACopyWhoseContextEndsLeavesNoAccountAndNoNamespaceAndNamesThePodsState(t *testing.T) {
	r := newUpstreamRig(t)
	r.pod.Accounts.Sweep(t.Context())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ns string
	r.onPod(func(p upstreamPod) {
		ns = p.Namespace
		r.kube.Put("/api/v1/namespaces/"+p.Namespace+"/pods/"+p.Name, `{"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes are available"}]}}`)
		r.kube.Put("/api/v1/namespaces/"+p.Namespace+"/events/e1", `{"involvedObject":{"kind":"Pod","name":"upstream-copy"},"reason":"FailedCreatePodSandBox","message":"gvisor: bearer abcdefgh12345678abcdefgh12345678abcd","lastTimestamp":"2026-12-01T10:00:00Z"}`)
		// the context ends while the run waits on its pod, not while it creates it
		polled := func() bool {
			for _, q := range r.kube.Requests() {
				if q.Method == "GET" && strings.HasSuffix(q.Path, "/pods/"+p.Name) {
					return true
				}
			}
			return false
		}
		for !polled() {
			time.Sleep(time.Millisecond)
		}
		cancel()
	})
	_, err := r.pod.Copy(ctx, upstreamCopyFiles())
	if err == nil {
		t.Fatal("a cancelled run ended without an error")
	}
	if strings.Contains(err.Error(), "abcdefgh12345678abcdefgh12345678abcd") {
		t.Errorf("error %q carries the event's secret", err)
	}
	if m := upstreamContains(err.Error(), "waiting for the copy pod", "phase Pending", "Unschedulable: 0/3 nodes are available", "newest event FailedCreatePodSandBox: gvisor"); len(m) != 0 {
		t.Errorf("error %q lacks %q", err, m)
	}
	r.pod.Accounts.Sweep(t.Context())
	if left := storeAccounts(r.forge); len(left) != 0 {
		t.Errorf("store accounts %q, want the run's gone", left)
	}
	if ns == "" || r.live(ns) {
		t.Errorf("namespace %q live = %v", ns, r.live(ns))
	}
}

// A copy whose site admin's login cannot be read, or whose user cannot be
// made, ends with the scrubbed reason and the lines the egress refused.

// A pod of the factory's own upkeep starts only once no part moves. A held run
// says why at once and leaves nothing in the cluster.
func TestAnUpstreamPodStartsOnlyWhileNoPartMoves(t *testing.T) {
	r := newUpstreamRig(t)
	why := "waits for the update of forgejo, card #40: no session, check or merge starts until it ends"
	r.answer(upstreamClean)
	var left []string // each start that the pause let go
	r.pod.Begin = func(_ context.Context, pod string, _ kube.PodNeed) (string, func(), string, error) {
		return "", func() { left = append(left, pod) }, why, nil
	}
	if _, err := r.pod.Copy(t.Context(), upstreamCopyFiles()); err == nil || err.Error() != "the copy pod did not start: it "+why {
		t.Fatalf("a held run got %v, want why its pod did not start", err)
	}
	if ns := r.kube.Requests(); slices.ContainsFunc(ns, func(q kubetest.Request) bool { return q.Method == "POST" }) {
		t.Fatal("the held pod made objects in the cluster")
	}
	why = ""
	if _, err := r.pod.Copy(t.Context(), upstreamCopyFiles()); err != nil || len(left) != 1 || !strings.HasSuffix(left[0], "/upstream-copy") {
		t.Fatalf("a run after the pause got %v and released %q, want its pod", err, left)
	}
}

// A copy takes room on a node for what its pod requests and goes there. The copy
// of main's inputs ranks with main's CI pods, so a pod of the platform
// that needs room takes an ordinary CI pod's first. A pull request's copy names no class.
func TestACopyGoesWhereItTookRoomAndMainsRanksWithMainsPods(t *testing.T) {
	for name, tc := range map[string]struct {
		copy  func(u *upkeep.UpstreamPod) error
		class any
	}{
		"main":           {func(u *upkeep.UpstreamPod) error { _, err := u.CopyMain(t.Context(), upstreamCopyFiles()); return err }, "factory-ci-main"},
		"a pull request": {func(u *upkeep.UpstreamPod) error { _, err := u.Copy(t.Context(), upstreamCopyFiles()); return err }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUpstreamRig(t)
			var spec map[string]any
			r.answer(func(p upstreamPod) (string, int32) {
				spec = p.Spec["spec"].(map[string]any)
				return "", 0
			})
			r.pod.MainPriority = "factory-ci-main"
			var took kube.PodNeed
			r.pod.Begin = func(_ context.Context, _ string, need kube.PodNeed) (string, func(), string, error) {
				took = need
				return "sf-2", func() {}, "", nil
			}
			if err := tc.copy(r.pod); err != nil {
				t.Fatal(err)
			}
			if want := (kube.PodNeed{Storage: 3 << 30, CPU: 250, Memory: 512 << 20}); took != want {
				t.Errorf("it took room for %+v, want %+v", took, want)
			}
			if spec["priorityClassName"] != tc.class {
				t.Errorf("priority class %v, want %v", spec["priorityClassName"], tc.class)
			}
			want := `{"nodeAffinity":{"preferredDuringSchedulingIgnoredDuringExecution":[{"preference":{"matchFields":[{"key":"metadata.name","operator":"In","values":["sf-2"]}]},"weight":100}]}}`
			if got := upstreamJSON(spec["affinity"]); got != want {
				t.Errorf("affinity %s, want %s", got, want)
			}
		})
	}
}
