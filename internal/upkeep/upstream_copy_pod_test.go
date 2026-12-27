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

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// upstreamSeen is a pod the run created, with the tokens the copy's user held
// when it did.
type upstreamSeen struct {
	upstreamPod
	Tokens []string
	// Held are the tokens of the bot while the pod ran.
	Held []forgetest.Token
}

// copyWith runs Copy over the files with every pod answering by fn.
func (r *upstreamRig) copyWith(files map[string][]byte, fn func(upstreamPod) (string, int32)) ([]string, error, []upstreamSeen) {
	var seen []upstreamSeen
	r.answer(func(p upstreamPod) (string, int32) {
		seen = append(seen, upstreamSeen{upstreamPod: p, Tokens: r.tokenNames(upkeep.UpstreamUser)})
		return fn(p)
	})
	findings, err := r.pod.Copy(context.Background(), files)
	return findings, err, seen
}

func upstreamClean(upstreamPod) (string, int32) { return "", 0 }

func TestTheCopyPodRunsMainsScriptsOverTheHeadsFilesInTheRunnerImage(t *testing.T) {
	r := newUpstreamRig(t)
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
	token := r.forge.Tokens(upkeep.UpstreamUser)
	if len(token) != 0 {
		t.Fatalf("tokens left after the run: %v", token)
	}
	wantSecret := map[string]string{
		"user": upkeep.UpstreamUser, "password": p.Secret["password"],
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
	if len(seen[0].Tokens) != 1 {
		t.Errorf("tokens while the pod ran: %v, want one", seen[0].Tokens)
	}
}

// The run's context ends, as an activity's deadline or a worker's stop ends
// it: the error carries the pod's state, scrubbed, and the token and the
// namespace go on contexts of their own.
func TestACopyWhoseContextEndsRevokesItsTokenDeletesItsNamespaceAndNamesThePodsState(t *testing.T) {
	r := newUpstreamRig(t)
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
	if live := r.tokenNames(upkeep.UpstreamUser); len(live) != 0 {
		t.Errorf("live tokens %v, want the run's token revoked", live)
	}
	if ns == "" || r.live(ns) {
		t.Errorf("namespace %q live = %v", ns, r.live(ns))
	}
}

// A copy whose site admin's login cannot be read, or whose user cannot be
// made, ends with the scrubbed reason and the lines the egress refused.

// A pod of the factory's own upkeep starts only once no part moves. A pass does
// not wait for that and says why; the activity of a routine waits.
func TestAnUpstreamPodWaitsForThePauseOfAMove(t *testing.T) {
	r := newUpstreamRig(t)
	const why = "waits for the update of forgejo, card #40: no session, check or merge starts until it ends"
	r.answer(upstreamClean)
	asked := 0
	var left []string // each start that the pause let go
	r.pod.Begin = func(_ context.Context, pod string) (func(), string, error) {
		if asked++; asked < 4 {
			return nil, why, nil
		}
		return func() { left = append(left, pod) }, "", nil
	}
	if _, err := r.pod.Copy(t.Context(), upstreamCopyFiles()); err == nil || err.Error() != "the copy pod did not start: it "+why || asked != 1 {
		t.Fatalf("a pass got %v after %d asks, want why its pod did not start", err, asked)
	}
	if ns := r.kube.Requests(); slices.ContainsFunc(ns, func(q kubetest.Request) bool { return q.Method == "POST" }) {
		t.Fatal("the held pod made objects in the cluster")
	}
	env := new(testsuite.WorkflowTestSuite).NewTestActivityEnvironment()
	env.RegisterActivityWithOptions(func(ctx context.Context) error {
		_, err := r.pod.Copy(ctx, upstreamCopyFiles())
		return err
	}, activity.RegisterOptions{Name: "copy"})
	if _, err := env.ExecuteActivity("copy"); err != nil || asked != 4 || len(left) != 1 || !strings.HasSuffix(left[0], "/upstream-copy") {
		t.Fatalf("an activity got %v after %d asks and released %q, want its pod at the fourth", err, asked, left)
	}
}
