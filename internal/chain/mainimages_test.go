package chain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/openbao"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const ciPackageUser = "factory-package-push"

// ciBao is OpenBao as the spawner uses it: role factoryd reads the Forgejo
// site admin's login, role factoryd-images makes signing tokens, and a token
// may end itself. Any other request answers 403.
type ciBao struct {
	t   *testing.T
	url string

	mu    sync.Mutex
	made  []string
	live  map[string]bool
	seals bool // no signing token is made
	down  bool // sealed: it answers nothing
}

func newCIBao(t *testing.T, fj *forgetest.Forgejo) *ciBao {
	b := &ciBao{t: t, live: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"errors":["Vault is sealed"]}`)
			return
		}
		token := r.Header.Get("X-Vault-Token")
		switch what := r.Method + " " + r.URL.Path; {
		case what == "POST /v1/auth/kubernetes/login":
			var in struct{ Role string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			fmt.Fprintf(w, `{"auth":{"client_token":"login-%s","lease_duration":3600}}`, in.Role)
		case what == "GET /v1/factory/data/forgejo-admin" && token == "login-factoryd":
			fmt.Fprintf(w, `{"data":{"data":{"username":%q,"password":%q}}}`, fj.AdminUser, fj.AdminPassword)
		case (what == "POST /v1/auth/token/create/main-images" || what == "POST /v1/auth/token/create/project-images") && token == "login-factoryd-images" && !b.seals:
			made := fmt.Sprintf("sign-%s-%d", path.Base(r.URL.Path), len(b.made)+1)
			b.made, b.live[made] = append(b.made, made), true
			fmt.Fprintf(w, `{"auth":{"client_token":%q,"lease_duration":4500}}`, made)
		case what == "POST /v1/auth/token/revoke-self" && b.live[token]:
			delete(b.live, token)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":["permission denied"]}`)
		}
	}))
	t.Cleanup(srv.Close)
	b.url = srv.URL
	return b
}

func (b *ciBao) client(role string) *openbao.Client {
	b.t.Helper()
	jwt := filepath.Join(b.t.TempDir(), "token")
	if err := os.WriteFile(jwt, []byte("jwt"), 0o600); err != nil {
		b.t.Fatal(err)
	}
	return &openbao.Client{BaseURL: b.url, AuthRole: role, TokenFile: jwt, HTTP: &http.Client{Transport: noKeepAlive(http.DefaultTransport)}}
}

// signing are how many signing tokens were made, and how many live.
func (b *ciBao) signing() (made, live int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.made), len(b.live)
}

// mainImages adds run to repository full with one waiting job, name, that
// asks for the label of main's images.
func (r *ciRig) mainImages(full string, id int64, run forgetest.Run, name string) *forgetest.Job {
	run.Status = "waiting"
	return r.fj.AddRun(full, run,
		forgetest.Job{ID: id, Name: name, Status: "waiting", RunsOn: []string{"main-images"}, Handle: fmt.Sprintf("h-%d", id)}).Jobs[0]
}

// storeTokens are the names of the package user's tokens.
func (r *ciRig) storeTokens() []string {
	var out []string
	for _, t := range r.fj.Tokens(ciPackageUser) {
		out = append(out, t.Name)
	}
	return out
}

// The job images of a push to the code repository's main gets a build VM and
// two logins of its own as files: a store token of the account that writes
// sf's packages, named after the job, and a signing token. Its namespace may
// write the caches. It reaches Forgejo, the module proxy, its VM, the store,
// OpenBao and the cache, and no outside host. Both logins end with the pod.
func TestMainsImagesGetAVMAndTheLoginsOfTheirRun(t *testing.T) {
	r := newCIRig(t)
	r.setRepos(codeCIRepo(0, &policy.CIConfig{Jobs: map[string]policy.CIJob{"images": {Memory: "1536Mi", CPU: "1"}}}))
	j := r.mainImages(ciCode, 1, mainRun, "images")
	// with no class of its own a pod of main takes the CI class
	r.cfg.PriorityClass = "factory-ci"
	r.run(func() {
		if got := spec(r.pod(1))["priorityClassName"]; got != "factory-ci" {
			t.Errorf("the pod of main's images has the priority class %v", got)
		}
		sameJSON(t, "namespace labels", r.namespace(1)["metadata"].(map[string]any)["labels"],
			`{"factory.ai/task":"ci-1","factory.ai/ci":"true","factory.ai/ci-main":"true","factory.ai/build-machine":"true","pod-security.kubernetes.io/enforce":"restricted","factory.ai/ci-handle":"h-1"}`)
		tokens := r.fj.Tokens(ciPackageUser)
		// 946684800 is 2000-01-01T00:00:00Z, the first poll
		if len(tokens) != 1 || tokens[0].Name != "main-images-1-946684800" || !slices.Equal(tokens[0].Scopes, []string{"write:package"}) {
			t.Fatalf("store tokens %+v, want one of the job with the scope write:package", tokens)
		}
		logins := r.secretData(ns(1), "main-images")
		var config struct {
			Auths map[string]struct{ Auth []byte }
		}
		if err := json.Unmarshal([]byte(logins["config.json"]), &config); err != nil {
			t.Fatal(err)
		}
		if got := string(config.Auths["git.aisoftwarefactory.world"].Auth); len(config.Auths) != 1 || got != ciPackageUser+":"+tokens[0].Secret {
			t.Errorf("config.json holds %d logins, the store's not the run's token", len(config.Auths))
		}
		if len(logins) != 2 || logins["vault-token"] != "sign-main-images-1" {
			t.Errorf("the logins have %d files, vault-token %q", len(logins), logins["vault-token"])
		}

		pod := r.pod(1)
		if got := secretsOf(pod); !slices.Equal(got, []string{ciRegSecret, "main-images", "buildkit-client"}) {
			t.Errorf("the pod mounts the secrets %v", got)
		}
		c := container(pod)
		if !slices.Contains(mountsOf(c), "main-images /var/run/secrets/main-images ro") {
			t.Errorf("mounts %v", mountsOf(c))
		}
		if mounts := mountsOf(initsOf(pod)[0].(map[string]any)); slices.ContainsFunc(mounts, func(m string) bool { return strings.HasPrefix(m, "main-images ") }) {
			t.Errorf("the init container mounts the logins: %v", mounts)
		}
		ip, env := r.vmIP(), envOf(c)
		if env["DOCKER_CONFIG"] != "/var/run/secrets/main-images" || env["VAULT_ADDR"] != r.bao.url || env["BUILDKIT_HOST"] != "tcp://"+ip+":1234" {
			t.Errorf("env %v", env)
		}
		if spec(pod)["runtimeClassName"] != "gvisor" || spec(pod)["automountServiceAccountToken"] != false {
			t.Errorf("runtime class %v, service account token %v", spec(pod)["runtimeClassName"], spec(pod)["automountServiceAccountToken"])
		}
		sameJSON(t, "resources", c["resources"], `{"requests":{"cpu":"1","memory":"1536Mi","ephemeral-storage":"7Gi"},"limits":{"cpu":"4","memory":"5Gi"}}`)
		sameJSON(t, "egress", r.egressOf(1), `{"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"ci-runner"}},
			"egressDeny":[{"toCIDR":["169.254.169.254/32"]}],
			"egress":[
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"athens"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],
			 "toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[
			 {"matchName":"forgejo-http.forgejo.svc.cluster.local"},{"matchName":"athens.platform.svc.cluster.local"},
			 {"matchName":"build-cache.forgejo.svc.cluster.local"},{"matchName":"git.aisoftwarefactory.world"},{"matchName":"127.0.0.1"}]}}]},
			{"toCIDR":["`+ip+`/32"],"toPorts":[{"ports":[{"port":"1234","protocol":"TCP"}]}]},
			{"toEntities":["ingress"],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"openbao"}}],"toPorts":[{"ports":[{"port":"8200","protocol":"TCP"}]}]},
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"build-cache"}}],"toPorts":[{"ports":[{"port":"5000","protocol":"TCP"}]}]}]}`)

		r.setPod(1, `{"phase":"Running"}`)
		r.setJob(j, "running", 701)
		r.wait(20 * time.Minute)
		if _, live := r.bao.signing(); live != 1 || len(r.storeTokens()) != 1 {
			t.Fatalf("while the job runs: %d signing tokens, store tokens %v; want one each", live, r.storeTokens())
		}
		r.setPod(1, `{"phase":"Succeeded"}`)
		r.setJob(j, "success", 701)
		r.poll()
		if made, live := r.bao.signing(); made != 1 || live != 0 || len(r.storeTokens()) != 0 {
			t.Errorf("after the pod: %d of %d signing tokens live, store tokens %v; want none", live, made, r.storeTokens())
		}
		if r.namespace(1) != nil || len(r.cloud.Servers()) != 0 {
			t.Errorf("after the pod: namespaces %v, servers %v", r.namespaces(), r.cloud.Servers())
		}
	})
}

// A workflow of any branch can name the label of main's images. A job that is
// not the job images of ci.yml, or whose run no push to the code
// repository's main started, gets the pod of any other job: no login, no VM.
func TestAnotherJobThatNamesTheImagesLabelGetsNoLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		full, job string
		change    func(run *forgetest.Run)
	}{
		"a pull request":             {ciCode, "images", func(run *forgetest.Run) { run.Event, run.TriggerEvent = "pull_request", "pull_request" }},
		"a push to another branch":   {ciCode, "images", func(run *forgetest.Run) { run.EventPayload = `{"ref":"refs/heads/main2"}` }},
		"a run by hand on main":      {ciCode, "images", func(run *forgetest.Run) { run.Event, run.TriggerEvent = "", "workflow_dispatch" }},
		"another workflow of main":   {ciCode, "images", func(run *forgetest.Run) { run.WorkflowID = "other.yml" }},
		"main's check":               {ciCode, "check", func(*forgetest.Run) {}},
		"a push to a project's main": {demo, "images", func(*forgetest.Run) {}},
	} {
		t.Run(name, func(t *testing.T) {
			r := demoRig(t)
			r.setRepos(codeCIRepo(0, nil), demoRepo)
			run := mainRun
			tc.change(&run)
			r.mainImages(tc.full, 1, run, tc.job)
			r.jobIn(tc.full, forgetest.Job{ID: 2, Name: tc.job, Status: "waiting", RunsOn: []string{"pr-untrusted"}, Handle: "h-2"})
			r.run(func() {
				want := strings.NewReplacer("ci-2", "ci-1", "h-2", "h-1", "pr-untrusted:host", "main-images:host")
				sameJSON(t, "pod", spec(r.pod(1)), want.Replace(mustString(t, spec(r.pod(2)))))
				sameJSON(t, "namespace labels", r.namespace(1)["metadata"].(map[string]any)["labels"],
					want.Replace(mustString(t, r.namespace(2)["metadata"].(map[string]any)["labels"])))
				sameJSON(t, "egress", r.egressOf(1), mustString(t, r.egressOf(2)))
				made, _ := r.bao.signing()
				if r.secretData(ns(1), "main-images") != nil || made != 0 || len(r.storeTokens()) != 0 || r.creates() != 0 {
					t.Errorf("signing tokens %d, store tokens %v, servers %d; want none", made, r.storeTokens(), r.creates())
				}
			})
		})
	}
}

// What a crash of factoryd left goes at the next start: a store token of a
// run whose namespace is gone. The account's other tokens stay.
func TestTheStoreTokenOfAGoneRunIsRevoked(t *testing.T) {
	r := newCIRig(t)
	admin := forge.AdminAuth{User: r.fj.AdminUser, Password: r.fj.AdminPassword}
	for _, name := range []string{"main-ci", "main-images-7-946684000"} {
		if _, err := r.forgejo.AdminMintToken(context.Background(), admin, ciPackageUser, name, []string{"write:package"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.run(func() {
		if got := r.storeTokens(); !slices.Equal(got, []string{"main-ci"}) {
			t.Errorf("store tokens %v, want main-ci alone", got)
		}
	})
}

// While a login cannot be made, or on a base without build machines, main's
// images wait, no VM is made, and the cause is raised after ten minutes.
func TestMainsImagesThatCannotGetTheirPodAreRaised(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(r *ciRig)
		why     string
	}{
		"no signing token":  {func(r *ciRig) { r.bao.seals = true }, "the logins of the job images: openbao signing token: "},
		"no build machines": {func(r *ciRig) { r.noMachines = true }, "it builds on a build machine, and this base has none (CI_BUILD_MACHINES)"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			var x raises
			x.hook(r)
			tc.prepare(r)
			r.mainImages(ciCode, 1, mainRun, "images")
			r.run(func() {
				r.wait(10 * time.Minute)
				h := x.last().holds
				if len(h) != 1 || h[0].Key != "unmade" || len(h[0].Lines) != 1 || !strings.Contains(h[0].Lines[0], tc.why) {
					t.Errorf("after 10 minutes: %+v, want the cause unmade with %q", h, tc.why)
				}
				if r.creates() != 0 || len(r.pods()) != 0 {
					t.Errorf("servers made %d, pods %v; want none", r.creates(), r.pods())
				}
			})
		})
	}
}

// Main's images wait in line for the one build machine. After 60 minutes, by
// when each job that holds a machine has met its deadline, the wait is raised.
func TestMainsImagesThatWaitAnHourForAMachineAreRaised(t *testing.T) {
	r := newCIRig(t)
	r.vmMax = 1
	var x raises
	x.hook(r)
	j := r.job(1, "image", "pr-untrusted-build")
	r.run(func() {
		r.takes(1, j)
		r.mainImages(ciCode, 2, mainRun, "images")
		r.poll()
		r.wait(59 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Errorf("after 59 minutes: %+v, want no cause", h)
		}
		r.poll()
		h := x.last().holds
		if len(h) != 1 || h[0].Key != "unmade" || len(h[0].Lines) != 1 || !strings.Contains(h[0].Lines[0], "job 2 (main-images) gets no runner pod: no build VM slot") {
			t.Errorf("after 60 minutes: %+v, want the cause unmade for job 2", h)
		}
	})
}

// Every roll waits for main's images, so they take the one build machine before
// a project's image that waits longer.
func TestMainsImagesTakeTheMachineBeforeAProjectsImage(t *testing.T) {
	r := newCIRig(t)
	r.vmMax = 1
	r.waits(ciCode, 1, imageRun, "project-image", "main-project-image")
	r.mainImages(ciCode, 2, mainRun, "images")
	r.run(func() {
		if r.pod(2) == nil || r.pod(1) != nil {
			t.Errorf("pods %v, want main's images alone", r.pods())
		}
	})
}

// pods are the jobs that have a runner pod.
func (r *ciRig) pods() []string {
	return slices.DeleteFunc(r.namespaces(), func(n string) bool {
		return r.object("/api/v1/namespaces/"+n+"/pods/"+ciRunnerPod) == nil
	})
}

// Main's images whose build VM is gone end at once, as a pull request's
// build does: the run is cancelled, and both logins end.
func TestMainsImagesWhoseMachineIsGoneEndAtOnce(t *testing.T) {
	r := newCIRig(t)
	j := r.mainImages(ciCode, 1, mainRun, "images")
	r.run(func() {
		r.takes(1, j)
		r.poll()
		r.lost()
		r.poll()
		if cancels, status := r.runOf(j); cancels != 1 || status != "cancelled" {
			t.Errorf("run cancels %d, job %s; want the run cancelled once", cancels, status)
		}
		r.poll()
		if _, live := r.bao.signing(); live != 0 || len(r.storeTokens()) != 0 {
			t.Errorf("%d signing tokens live, store tokens %v; want none", live, r.storeTokens())
		}
	})
}

// RevokeRunTokens is told the rest of a token's name after its prefix, and
// leaves the tokens of the runs that live and of other makers alone.
func TestRevokeRunTokensLeavesTheLiveRunsTokens(t *testing.T) {
	r := newCIRig(t)
	admin := forge.AdminAuth{User: r.fj.AdminUser, Password: r.fj.AdminPassword}
	names := []string{"run-1", "run-2", "other-2"}
	for _, name := range names {
		if _, err := r.forgejo.AdminMintToken(context.Background(), admin, ciPackageUser, name, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := chain.RevokeRunTokens(context.Background(), r.forgejo, admin, ciPackageUser, "run-", names, func(suffix string) bool { return suffix == "1" }); err != nil {
		t.Fatal(err)
	}
	if got := r.storeTokens(); !slices.Equal(got, []string{"run-1", "other-2"}) {
		t.Errorf("tokens %v, want run-1 and other-2", got)
	}
}
