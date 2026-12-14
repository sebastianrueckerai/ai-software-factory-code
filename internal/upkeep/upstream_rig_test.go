package upkeep_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const (
	upstreamRunnerImage = "git.example/sf/ci-runner@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	upstreamWorkerImage = "git.example/sf/opencode-worker@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	upstreamStoreHost   = "store.example"
	upstreamCommit      = "c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de"
	upstreamGoLine      = "docker.io/library/golang:1.26.11@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	upstreamNodeLine    = "node v24.22.3 node-v24.22.3-linux-x64.tar.xz https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

// upstreamBao answers the Forgejo site admin's login the pod reads.
type upstreamBao struct{ kv map[string]string }

func (b upstreamBao) KV(_ context.Context, path string) (map[string]string, error) {
	if path != factoryd.AdminSecret {
		return nil, errors.New("no secret " + path)
	}
	return b.kv, nil
}

// upstreamPod is a pod the pod under test created, as the cluster holds it.
type upstreamPod struct {
	Namespace string
	Name      string
	Spec      map[string]any
	// Secret is the files of the pod's login Secret.
	Secret map[string]string
	// Labels are the labels of the pod's namespace.
	Labels map[string]any
	// Policy is the spec of the run's egress policy.
	Policy map[string]any
}

// upstreamRig is a pod over a fake cluster and a fake Forgejo. The cluster
// never runs a pod, so answer plays the kubelet.
type upstreamRig struct {
	t     *testing.T
	kube  *kubetest.Server
	forge *forgetest.Forgejo
	pod   *factoryd.UpstreamPod
}

func newUpstreamRig(t *testing.T) *upstreamRig {
	t.Helper()
	kube := kubetest.New(t)
	fake := forgetest.New(t)
	fake.AddOrg("upstream", fake.AdminUser)
	kube.Put("/api/v1/namespaces/factory/secrets/forgejo-registry", `{"data":{".dockerconfigjson":"`+base64.StdEncoding.EncodeToString([]byte("{}"))+`"}}`)
	return &upstreamRig{t: t, kube: kube, forge: fake, pod: &factoryd.UpstreamPod{
		Kube:        upstreamKube(t, kube),
		Forgejo:     &forge.Forgejo{BaseURL: fake.URL, BotUser: fake.BotUser, BotPassword: fake.BotPassword},
		OpenBao:     upstreamBao{kv: map[string]string{"username": fake.AdminUser, "password": fake.AdminPassword}},
		Namespace:   "factory",
		PullSecret:  "forgejo-registry",
		RunnerImage: upstreamRunnerImage,
		WorkerImage: upstreamWorkerImage,
		Commit:      upstreamCommit,
		StoreHost:   upstreamStoreHost,
		Poll:        time.Millisecond,
	}}
}

func upstreamKube(t *testing.T, s *kubetest.Server) *kube.InClusterKube {
	t.Helper()
	old := kube.SaDirForTest(s.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

var upstreamPodPath = regexp.MustCompile(`^/api/v1/namespaces/(factory-agents-upstream-[^/]+)/pods$`)

// onPod calls fn, off the test's goroutine, with each pod the pod under test
// creates, once it exists with its Secret.
func (r *upstreamRig) onPod(fn func(upstreamPod)) {
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	done := map[string]bool{}
	go func() {
		for ctx.Err() == nil {
			for _, q := range r.kube.Requests() {
				m := upstreamPodPath.FindStringSubmatch(q.Path)
				if q.Method != "POST" || m == nil || done[m[1]] {
					continue
				}
				done[m[1]] = true
				var body struct {
					Metadata struct{ Name string }
				}
				if json.Unmarshal(q.Body, &body) != nil {
					continue
				}
				fn(r.podOf(m[1], body.Metadata.Name))
			}
			time.Sleep(time.Millisecond)
		}
	}()
}

func (r *upstreamRig) podOf(ns, name string) upstreamPod {
	spec := upstreamCopyOf(r.kube.Object("/api/v1/namespaces/" + ns + "/pods/" + name))
	secret := map[string]string{}
	if o, ok := r.kube.Object("/api/v1/namespaces/" + ns + "/secrets/upstream-copy-login"); ok {
		files, _ := o["stringData"].(map[string]any)
		for k, v := range files {
			secret[k], _ = v.(string)
		}
	}
	cnp, _ := r.kube.Object("/apis/cilium.io/v2/namespaces/" + ns + "/ciliumnetworkpolicies/upstream-egress")
	policy, _ := cnp["spec"].(map[string]any)
	nso, _ := r.kube.Object("/api/v1/namespaces/" + ns)
	meta, _ := nso["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	return upstreamPod{Namespace: ns, Name: name, Spec: spec, Secret: secret, Policy: policy, Labels: labels}
}

// end gives the pod its log and its end: Succeeded for exit 0, else Failed.
func (r *upstreamRig) end(p upstreamPod, log string, exit int32) {
	r.endWith(p, log, exit, nil)
}

// endWith is end with more fields of the pod's status.
func (r *upstreamRig) endWith(p upstreamPod, log string, exit int32, status map[string]any) {
	path := "/api/v1/namespaces/" + p.Namespace + "/pods/" + p.Name
	phase := "Succeeded"
	if exit != 0 {
		phase = "Failed"
	}
	st := map[string]any{"phase": phase, "containerStatuses": []any{map[string]any{"state": map[string]any{"terminated": map[string]any{"exitCode": exit}}}}}
	maps.Copy(st, status)
	p.Spec["status"] = st
	raw, err := json.Marshal(p.Spec)
	if err != nil {
		r.t.Error(err)
		return
	}
	r.kube.SetLog(path, log)
	r.kube.Put(path, string(raw))
}

// answer ends each pod with what fn returns.
func (r *upstreamRig) answer(fn func(upstreamPod) (log string, exit int32)) {
	r.onPod(func(p upstreamPod) {
		log, exit := fn(p)
		r.end(p, log, exit)
	})
}

// namespaces are the namespaces of the runs so far, from the creates the
// cluster received.
func (r *upstreamRig) namespaces() []string {
	var out []string
	for _, q := range r.kube.Requests() {
		if q.Method == "POST" && q.Path == "/api/v1/namespaces" {
			var body struct {
				Metadata struct{ Name string }
			}
			if json.Unmarshal(q.Body, &body) == nil {
				out = append(out, body.Metadata.Name)
			}
		}
	}
	return out
}

// live is whether the cluster still holds the namespace.
func (r *upstreamRig) live(ns string) bool {
	_, ok := r.kube.Object("/api/v1/namespaces/" + ns)
	return ok
}

func (r *upstreamRig) tokenNames(user string) []string {
	var out []string
	for _, tok := range r.forge.Tokens(user) {
		out = append(out, tok.Name)
	}
	return out
}

func upstreamHeadFiles() map[string][]byte {
	return map[string][]byte{
		"upstream-images.txt":               []byte(upstreamGoLine + "\n"),
		"upstream-files.txt":                []byte(upstreamNodeLine + "\n"),
		"go.mod":                            []byte("module example.com/m\n"),
		"go.sum":                            []byte("example.com/x v1.0.0 h1:x=\n"),
		"opencode-plugin/package.json":      []byte(`{"dependencies":{}}` + "\n"),
		"opencode-plugin/package-lock.json": []byte(`{"lockfileVersion":3}` + "\n"),
	}
}

// upstreamCopyFiles are what the pass hands the pod: the head's six files and
// main's two scripts.
func upstreamCopyFiles() map[string][]byte {
	files := upstreamHeadFiles()
	files["scripts/upstream-copy"] = []byte("# main's upstream-copy\n")
	files["scripts/upstream-files"] = []byte("# main's upstream-files\n")
	return files
}

func upstreamContains(s string, wants ...string) []string {
	var missing []string
	for _, w := range wants {
		if !strings.Contains(s, w) {
			missing = append(missing, w)
		}
	}
	return missing
}

// upstreamSecretMount is where the pod mounts its login Secret and the
// program it runs.
func upstreamSecretMount(p upstreamPod) (dir, program string) {
	spec := p.Spec["spec"].(map[string]any)
	c := spec["containers"].([]any)[0].(map[string]any)
	volume := ""
	for _, v := range spec["volumes"].([]any) {
		m := v.(map[string]any)
		if s, ok := m["secret"].(map[string]any); ok && s["secretName"] == "upstream-copy-login" {
			volume, _ = m["name"].(string)
		}
	}
	for _, m := range c["volumeMounts"].([]any) {
		if mm := m.(map[string]any); mm["name"] == volume {
			dir, _ = mm["mountPath"].(string)
		}
	}
	program, _ = c["command"].([]any)[2].(string)
	return dir, program
}

func upstreamJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func upstreamWrite(t *testing.T, dir, name, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func upstreamAdmin(r *upstreamRig) forge.AdminAuth {
	return forge.AdminAuth{User: r.forge.AdminUser, Password: r.forge.AdminPassword}
}

// upstreamEnsureUsers makes the copy's user, as the first run does.
func upstreamEnsureUsers(t *testing.T, r *upstreamRig) {
	t.Helper()
	if _, err := r.pod.Forgejo.AdminEnsureUser(context.Background(), upstreamAdmin(r), factoryd.UpstreamUser); err != nil {
		t.Fatal(err)
	}
}

// upstreamMint leaves a token of user, as a run that died did.
func upstreamMint(t *testing.T, r *upstreamRig, user, name string) {
	t.Helper()
	if _, err := r.pod.Forgejo.AdminMintToken(context.Background(), upstreamAdmin(r), user, name, []string{"write:package"}, nil); err != nil {
		t.Fatal(err)
	}
}

// upstreamRequireAdminLogin fails when a token call came with another login
// than the site admin's.
func upstreamRequireAdminLogin(t *testing.T, r *upstreamRig) {
	t.Helper()
	for _, q := range r.forge.Requests() {
		if strings.Contains(q.Path, "/tokens") && q.Auth != "basic "+r.forge.AdminUser {
			t.Errorf("%s %s with %q, want the site admin's login", q.Method, q.Path, q.Auth)
		}
	}
}

// upstreamNamespace makes the labelled namespace of a run, terminating or not.
func upstreamNamespace(r *upstreamRig, name string, terminating bool) {
	meta := `"labels":{"factory.ai/upstream-copy":"true"}`
	if terminating {
		meta += `,"deletionTimestamp":"2026-12-01T10:00:00Z"`
	}
	r.kube.Put("/api/v1/namespaces/"+name, `{"metadata":{`+meta+`}}`)
}

// upstreamCopyOf is a deep copy of an object the fake holds, which the test
// may then change.
func upstreamCopyOf(o map[string]any, _ bool) map[string]any {
	raw, _ := json.Marshal(o)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}
