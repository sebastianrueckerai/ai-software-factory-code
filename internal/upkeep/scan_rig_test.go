package upkeep_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const (
	scanRunnerImage = "registry.example/runner@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	scanWorkerImage = "registry.example/worker@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	scanStoreHost   = "git.example.org"
	scanForgeHost   = "forgejo-http.forgejo.svc"
	scanSecretDir   = "/var/run/secrets/upstream"
	scanWorkDir     = "/tmp/scan"
	scanOrg         = "upstream"
	scanPackage     = "osv-database"
)

var scanPodPath = regexp.MustCompile(`^/api/v1/namespaces/([^/]+)/pods$`)

// scanBao answers the site admin's login and nothing else.
type scanBao struct{ user, password string }

func (b scanBao) KV(_ context.Context, path string) (map[string]string, error) {
	if path != "factory/forgejo-admin" {
		return nil, fmt.Errorf("no secret %s", path)
	}
	return map[string]string{"username": b.user, "password": b.password}, nil
}

// scanPod is one pod the factory created: its namespace, its spec as
// created, the Secret it mounts and the egress policy of its run, each read
// while the pod existed. The run deletes its namespace, and the fake deletes
// its contents with it.
type scanPod struct {
	ns, name string
	spec     map[string]any
	secret   map[string]string
	policy   map[string]any
}

// container is the pod's one container.
func (p scanPod) container() map[string]any {
	return p.spec["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
}

// scanRig is an UpstreamPod over the fakes of Kubernetes and Forgejo, with
// a cluster that ends each pod at once as run says.
type scanRig struct {
	t     *testing.T
	Kube  *kubetest.Server
	Forge *forgetest.Forgejo
	Pod   *factoryd.UpstreamPod

	mu   sync.Mutex
	run  func(scanPod) (log string, exit int32)
	pods []scanPod
}

// newScanRig starts the fakes and a watcher that ends each pod the factory
// creates with run's log and exit.
func newScanRig(t *testing.T) *scanRig {
	t.Helper()
	k := kubetest.New(t)
	old := kube.SaDirForTest(k.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", k.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", k.Port)
	kube, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	f := forgetest.New(t)
	f.AddOrg(scanOrg, f.AdminUser)
	r := &scanRig{t: t, Kube: k, Forge: f}
	r.Pod = &factoryd.UpstreamPod{
		Kube: kube, OpenBao: scanBao{f.AdminUser, f.AdminPassword}, Forgejo: &forge.Forgejo{BaseURL: f.URL, BotUser: f.BotUser, BotPassword: f.BotPassword},
		Namespace: "factory", RunnerImage: scanRunnerImage, WorkerImage: scanWorkerImage, StoreHost: scanStoreHost, Poll: 2 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		seen := 0
		for ctx.Err() == nil {
			reqs := k.Requests()
			for ; seen < len(reqs); seen++ {
				if m := scanPodPath.FindStringSubmatch(reqs[seen].Path); m != nil && reqs[seen].Method == http.MethodPost {
					r.end(m[1], reqs[seen].Body)
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return r
}

// end ends the pod created with body as r.run says.
func (r *scanRig) end(ns string, body []byte) {
	var spec map[string]any
	if err := json.Unmarshal(body, &spec); err != nil {
		r.t.Errorf("a pod created with %s: %v", body, err)
		return
	}
	name := spec["metadata"].(map[string]any)["name"].(string)
	p := scanPod{ns: ns, name: name, spec: spec, secret: map[string]string{}}
	if sec, ok := r.Kube.Object("/api/v1/namespaces/" + ns + "/secrets/upstream-copy-login"); ok {
		for k, v := range sec["stringData"].(map[string]any) {
			p.secret[k] = v.(string)
		}
	}
	if cnp, ok := r.Kube.Object("/apis/cilium.io/v2/namespaces/" + ns + "/ciliumnetworkpolicies/upstream-egress"); ok {
		p.policy, _ = cnp["spec"].(map[string]any)
	}
	r.mu.Lock()
	run := r.run
	r.pods = append(r.pods, p)
	r.mu.Unlock()
	log, exit := "", int32(0)
	if run != nil {
		log, exit = run(p)
	}
	phase := "Succeeded"
	if exit != 0 {
		phase = "Failed"
	}
	spec["status"] = map[string]any{"phase": phase, "containerStatuses": []any{map[string]any{"state": map[string]any{"terminated": map[string]any{"exitCode": exit}}}}}
	obj, _ := json.Marshal(spec)
	path := "/api/v1/namespaces/" + ns + "/pods/" + name
	r.Kube.Put(path, string(obj))
	r.Kube.SetLog(path, log)
}

// Run sets what each pod prints and exits with.
func (r *scanRig) Run(f func(scanPod) (string, int32)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.run = f
}

// Pods are the pods created so far.
func (r *scanRig) Pods() []scanPod {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pods)
}

// Egress is the policy the pod's run was given.
func (r *scanRig) Egress(p scanPod) map[string]any {
	r.t.Helper()
	if p.policy == nil {
		r.t.Fatalf("no egress policy in %s", p.ns)
	}
	return p.policy
}

// scanTarLog is files as a pod prints its result between the markers: a
// gzipped tar in base64 lines of 76.
func scanTarLog(t *testing.T, before, start, end string, files map[string]string, links map[string]string) string {
	t.Helper()
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, files[name]); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(links)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: links[name], Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	s := base64.StdEncoding.EncodeToString(z.Bytes())
	var b strings.Builder
	b.WriteString(before + start + "\n")
	for len(s) > 76 {
		b.WriteString(s[:76] + "\n")
		s = s[76:]
	}
	return b.String() + s + "\n" + end + "\n"
}

const (
	scanForgeRule = `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]}`
	scanEdgeRule  = `{"toEntities":["ingress"],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`
	scanAthens    = "athens.platform.svc.cluster.local"
	scanAthenRule = `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"athens"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]}`
)

func scanDNSRule(names string) string {
	return `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[` + names + `]}}]}`
}

func scanFQDNRule(names string) string {
	return `{"toFQDNs":[` + names + `],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`
}

func scanPolicy(pod string, rules ...string) string {
	return `{"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"` + pod + `"}},"egress":[` + strings.Join(rules, ",") + `]}`
}

// scanSameJSON fails the test when got is not the policy want, whatever the
// order of the keys.
func scanSameJSON(t *testing.T, what string, got map[string]any, want string) {
	t.Helper()
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	g, _ := json.Marshal(got)
	wb, _ := json.Marshal(w)
	if string(g) != string(wb) {
		t.Errorf("%s\n got %s\nwant %s", what, g, wb)
	}
}

// scanExec runs the pod's program on this machine as the pod would: its
// Secret as files under a directory standing for the mount, its env, and
// the secret directory, rewrites and extra env of the test. It returns the
// program's stdout and exit.
func scanExec(t *testing.T, p scanPod, rewrite func(string) string, env ...string) (string, int32) {
	t.Helper()
	in := t.TempDir()
	for name, v := range p.secret {
		if err := os.WriteFile(filepath.Join(in, name), []byte(v), 0o644); err != nil {
			t.Errorf("the secret %s: %v", name, err)
		}
	}
	cmd := p.container()["command"].([]any)
	program := strings.ReplaceAll(cmd[2].(string), scanSecretDir, in)
	if rewrite != nil {
		program = rewrite(program)
	}
	c := exec.Command("bash", "-c", program)
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1"}
	for _, e := range p.container()["env"].([]any) {
		kv := e.(map[string]any)
		c.Env = append(c.Env, kv["name"].(string)+"="+strings.ReplaceAll(kv["value"].(string), scanSecretDir, in))
	}
	c.Env = append(c.Env, env...)
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	err := c.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0
	case errors.As(err, &ee):
		return out.String() + errs.String(), int32(ee.ExitCode())
	}
	t.Errorf("the program: %v", err)
	return "", -1
}

// scanNeed skips the test when a tool the programs call is missing.
func scanNeed(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
}

// scanGit makes a repository of files with one commit and returns its path
// and the commit.
func scanGit(t *testing.T, files map[string]string) (dir, commit string) {
	t.Helper()
	dir = t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for p, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "main")
	return dir, git("rev-parse", "HEAD")
}

// scanCopy makes the store hold version with files.
func scanCopy(r *scanRig, version string, files ...string) {
	if len(files) == 0 {
		r.Forge.AddPackage(scanOrg, "generic", scanPackage, version)
	}
	for _, f := range files {
		r.Forge.AddPackageFile(scanOrg, "generic", scanPackage, version, f, "")
	}
}

const (
	scanListPattern  = "GET /api/v1/packages/" + scanOrg
	scanFilesPattern = "GET /api/v1/packages/" + scanOrg + "/generic/" + scanPackage + "/{version}/files"
)

// scanDeleted are the versions the store was told to delete, oldest first.
func scanDeleted(r *scanRig) []string {
	var out []string
	for _, c := range r.Forge.Calls(http.MethodDelete) {
		if v, ok := strings.CutPrefix(strings.Fields(c)[1], "/api/v1/packages/"+scanOrg+"/generic/"+scanPackage+"/"); ok {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// scanVersions are the versions the store holds, oldest first.
func scanVersions(r *scanRig) []string {
	var out []string
	for _, p := range r.Forge.Packages(scanOrg) {
		out = append(out, p.Version)
	}
	slices.Sort(out)
	return out
}

// scanDownloads are the package downloads the store served.
func scanDownloads(r *scanRig) []string {
	var out []string
	for _, c := range r.Forge.Calls(http.MethodGet) {
		if strings.HasPrefix(strings.Fields(c)[1], "/api/packages/") {
			out = append(out, strings.Join(strings.Fields(c)[:2], " "))
		}
	}
	return out
}
