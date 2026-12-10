package chain_test

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"gopkg.in/yaml.v3"
)

// sameJSON fails unless got, as JSON, is the JSON want.
func sameJSON(t *testing.T, what string, got any, want string) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var g, w any
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: the expectation is no JSON: %v", what, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("%s:\n%s\nwant\n%s", what, b, want)
	}
}

// codeEgress is the egress of a runner of the code repository, which is
// no project's.
const codeEgress = `{"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"ci-runner"}},
	"egressDeny":[{"toCIDR":["169.254.169.254/32"]}],
	"egress":[
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"athens"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
	{"toFQDNs":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],
	 "toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"},
	 {"matchName":"forgejo-http.forgejo.svc.cluster.local"},{"matchName":"athens.platform.svc.cluster.local"}]}}]}]}`

// A waiting job gets an ephemeral runner registered for it and a
// namespace of its own: labelled with the job and its attempt, bound to
// factoryd's role, with one pod at most, a service account, the runner's
// registration, the pull secret and no other credential. The runner pod
// is hardened, takes only the job's attempt, and reaches only Forgejo,
// the module proxy, npm and the host checkout resolves against.
func TestAWaitingJobGetsARunnerInANamespaceOfItsOwn(t *testing.T) {
	r := newCIRig(t)
	r.job(42, "check", "pr-untrusted")
	r.run(func() {
		n := r.namespace(42)
		sameJSON(t, "namespace labels", n["metadata"].(map[string]any)["labels"],
			`{"factory.ai/task":"ci-42","factory.ai/ci":"true","pod-security.kubernetes.io/enforce":"restricted","factory.ai/ci-handle":"h-42"}`)
		binding := r.object("/apis/rbac.authorization.k8s.io/v1/namespaces/" + ns(42) + "/rolebindings/factoryd")
		sameJSON(t, "role binding", map[string]any{"roleRef": binding["roleRef"], "subjects": binding["subjects"]},
			`{"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"factoryd-task"},
			"subjects":[{"kind":"ServiceAccount","name":"factoryd","namespace":"factory"}]}`)

		if got := r.registered(); !slices.Equal(got, []string{"sf/code/actions/runners ci-job-42"}) {
			t.Fatalf("registered %v, want one runner for job 42", got)
		}
		var runner struct {
			id        int64
			uuid, tok string
			ephemeral bool
		}
		repo := r.fj.Repo(ciCode)
		r.fj.Edit(func() {
			rn := repo.Actions.Runners[0]
			runner.id, runner.uuid, runner.tok, runner.ephemeral = rn.ID, rn.UUID, rn.Token, rn.Ephemeral
		})
		if !runner.ephemeral {
			t.Fatal("the runner is not ephemeral")
		}
		reg := r.object("/api/v1/namespaces/" + ns(42) + "/secrets/" + ciRegSecret)
		if reg["type"] != "Opaque" {
			t.Fatalf("registration secret type %v, want Opaque", reg["type"])
		}
		want := map[string]string{"token": runner.tok, "uuid": runner.uuid, "runner_id": strconv.FormatInt(runner.id, 10), "repo": ciCode}
		if got := r.secretData(ns(42), ciRegSecret); !reflect.DeepEqual(got, want) {
			t.Fatalf("registration %v, want %v", got, want)
		}
		pull := r.object("/api/v1/namespaces/" + ns(42) + "/secrets/forgejo-registry")
		if pull["type"] != "kubernetes.io/dockerconfigjson" || r.secretData(ns(42), "forgejo-registry")[".dockerconfigjson"] != `{"auths":{}}` {
			t.Fatalf("pull secret %v", pull)
		}
		var secrets []string
		for _, req := range r.api.Requests() {
			if req.Method == "POST" && strings.HasPrefix(req.Path, "/api/v1/namespaces/"+ns(42)+"/") {
				secrets = append(secrets, strings.TrimPrefix(req.Path, "/api/v1/namespaces/"+ns(42)+"/"))
			}
		}
		if want := []string{"resourcequotas", "limitranges", "serviceaccounts", "secrets", "secrets", "pods"}; !slices.Equal(secrets, want) {
			t.Fatalf("created in the namespace %v, want %v", secrets, want)
		}
		sameJSON(t, "quota", r.object("/api/v1/namespaces/" + ns(42) + "/resourcequotas/ci")["spec"],
			`{"hard":{"pods":"1","requests.cpu":"4","requests.memory":"5Gi","limits.cpu":"4","limits.memory":"5Gi"}}`)
		sameJSON(t, "limit range", r.object("/api/v1/namespaces/" + ns(42) + "/limitranges/ci")["spec"],
			`{"limits":[{"type":"Container","default":{"cpu":"4","memory":"5Gi"},"defaultRequest":{"cpu":"1","memory":"1Gi"},"max":{"cpu":"4","memory":"5Gi"}}]}`)
		if r.object("/api/v1/namespaces/"+ns(42)+"/serviceaccounts/ci-runner") == nil {
			t.Fatal("no ci-runner service account")
		}

		pod := r.pod(42)
		sameJSON(t, "pod labels", pod["metadata"].(map[string]any)["labels"], `{"app.kubernetes.io/name":"ci-runner","factory.ai/job":"check"}`)
		sameJSON(t, "pod spec", spec(pod), `{
			"restartPolicy":"Never","activeDeadlineSeconds":3600,"runtimeClassName":"gvisor","serviceAccountName":"ci-runner",
			"automountServiceAccountToken":false,"securityContext":{"seccompProfile":{"type":"RuntimeDefault"}},
			"imagePullSecrets":[{"name":"forgejo-registry"}],"terminationGracePeriodSeconds":30,
			"dnsConfig":{"options":[{"name":"ndots","value":"1"}]},
			"containers":[{"name":"runner","image":"reg/runner@sha256:abc",
				"command":["/bin/sh","-c","umask 0000; exec \"$0\" \"$@\"","/usr/local/bin/forgejo-runner"],
				"args":["one-job","--url","http://forgejo-http.forgejo.svc.cluster.local:3000","--uuid","$(RUNNER_UUID)",
					"--token-url","file:/var/run/secrets/ci/token","--label","pr-untrusted:host","--handle","h-42","--wait"],
				"env":[{"name":"HOME","value":"/home/runner"},{"name":"GOMAXPROCS","value":"2"},
					{"name":"RUNNER_UUID","valueFrom":{"secretKeyRef":{"name":"ci-runner-registration","key":"uuid"}}},
					{"name":"GOPATH","value":"/cache/go"},{"name":"GOMODCACHE","value":"/modcache"},{"name":"GOCACHE","value":"/cache/go-build"},
					{"name":"npm_config_cache","value":"/cache/npm"},
					{"name":"PATH","value":"/cache/go/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}],
				"resources":{"requests":{"cpu":"1","memory":"1Gi","ephemeral-storage":"7Gi"},"limits":{"cpu":"4","memory":"5Gi"}},
				"volumeMounts":[{"name":"workspace","mountPath":"/workspace"},{"name":"home","mountPath":"/home/runner"},{"name":"tmp","mountPath":"/tmp"},
					{"name":"registration","mountPath":"/var/run/secrets/ci","readOnly":true},{"name":"cache","mountPath":"/cache"},
					{"name":"modcache","mountPath":"/modcache"}],
				"workingDir":"/workspace",
				"securityContext":{"runAsNonRoot":true,"runAsUser":1000,"runAsGroup":1000,"allowPrivilegeEscalation":false,
					"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true}}],
			"initContainers":[],
			"volumes":[{"name":"workspace","emptyDir":{"sizeLimit":"1Gi"}},{"name":"home","emptyDir":{"sizeLimit":"2Gi"}},
				{"name":"tmp","emptyDir":{"sizeLimit":"4Gi"}},{"name":"registration","secret":{"secretName":"ci-runner-registration"}},
				{"name":"cache","emptyDir":{"sizeLimit":"8Gi"}},{"name":"modcache","emptyDir":{"sizeLimit":"8Gi"}}],
			"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[
				{"matchFields":[{"key":"metadata.name","operator":"In","values":["n1"]}]}]}}}}`)
		sameJSON(t, "egress", r.object("/apis/cilium.io/v2/namespaces/" + ns(42) + "/ciliumnetworkpolicies/ci-egress")["spec"], codeEgress)
	})
}

// A job Forgejo lists running or done gets no runner.
func TestAJobThatDoesNotWaitGetsNoRunner(t *testing.T) {
	r := newCIRig(t)
	r.setJob(r.job(1, "check", "pr-untrusted"), "running", 9)
	r.run(func() {
		if got := r.registered(); len(got) != 0 || r.namespace(1) != nil {
			t.Fatalf("registered %v, namespace %v, want nothing for a running job", got, r.namespace(1))
		}
	})
}

// A job keeps its one runner across polls and across a restart of
// factoryd: the namespace that carries the job's id, not the process's
// memory, stops a second registration.
func TestAJobGetsOneRunnerAcrossPollsAndRestarts(t *testing.T) {
	r := newCIRig(t)
	r.job(7, "check", "pr-untrusted")
	r.run(func() {
		r.poll()
		r.restart()
		r.poll()
		if got := r.registered(); len(got) != 1 || !slices.Equal(r.namespaces(), []string{ns(7)}) {
			t.Fatalf("registered %v, namespaces %v, want one runner and one namespace", got, r.namespaces())
		}
	})
}

// At most MaxConcurrent runner namespaces live at once; a further waiting
// job stays queued in Forgejo until a runner's end frees a slot.
func TestTheLiveRunnersStayUnderTheCap(t *testing.T) {
	r := newCIRig(t)
	r.cfg.MaxConcurrent = 2
	first := r.job(1, "check", "pr-untrusted")
	r.job(2, "check", "pr-untrusted")
	r.job(3, "check", "pr-untrusted")
	r.run(func() {
		r.poll()
		if got := r.namespaces(); !slices.Equal(got, []string{ns(1), ns(2)}) {
			t.Fatalf("namespaces %v, want jobs 1 and 2 under a cap of 2", got)
		}
		if n := r.logs.count("ci spawner: job 3 (pr-untrusted) stays queued: 2 runners live, the cap"); n != 2 {
			t.Fatalf("the cap logged %d times over two polls, want 2; log:\n%s", n, r.logs)
		}
		r.setPod(1, `{"phase":"Succeeded"}`)
		r.setJob(first, "success", 0)
		r.poll()
		if got := r.namespaces(); !slices.Equal(got, []string{ns(2), ns(3)}) {
			t.Fatalf("namespaces %v, want job 1's gone and job 3's spawned in its slot", got)
		}
	})
}

// A namespace whose pod cannot be read counts as live: the cap fails
// closed, and the namespace stays.
func TestANamespaceWhosePodCannotBeReadCountsAsLive(t *testing.T) {
	r := newCIRig(t)
	r.cfg.MaxConcurrent = 1
	r.job(1, "check", "pr-untrusted")
	r.job(2, "check", "pr-untrusted")
	r.run(func() {
		r.kubeOut.add("GET", "/api/v1/namespaces/"+ns(1)+"/pods/ci-runner", 500, kubeStatus(500, "InternalError", "etcd down"), -1)
		r.poll()
		if got := r.namespaces(); !slices.Equal(got, []string{ns(1)}) {
			t.Fatalf("namespaces %v, want job 1's alone: its unreadable pod holds the slot", got)
		}
		if !strings.Contains(r.logs.String(), "ci spawner: reconcile "+ns(1)+" status: kube GET") {
			t.Fatalf("the failed read is not logged:\n%s", r.logs)
		}
	})
}

// A namespace the teardown deleted stays Terminating a while, its role
// binding gone: the reconcile neither reads it nor logs it, and it holds
// no slot.
func TestATerminatingNamespaceIsNeitherReadNorCounted(t *testing.T) {
	r := newCIRig(t)
	r.cfg.MaxConcurrent = 1
	r.job(1, "check", "pr-untrusted")
	r.job(2, "check", "pr-untrusted")
	r.run(func() {
		n := r.namespace(1)
		n["metadata"].(map[string]any)["deletionTimestamp"] = "2000-01-01T00:00:30Z"
		b, _ := json.Marshal(n)
		r.api.Put("/api/v1/namespaces/"+ns(1), string(b))
		r.kubeOut.add("GET", "/api/v1/namespaces/"+ns(1)+"/*", 403, kubeStatus(403, "Forbidden", "cannot get"), -1)
		r.logs.Reset()
		r.poll()
		if strings.Contains(r.logs.String(), ns(1)) {
			t.Fatalf("the Terminating namespace was read:\n%s", r.logs)
		}
		if r.namespace(2) == nil {
			t.Fatal("job 2 stayed queued behind a Terminating namespace")
		}
	})
}

// NewCISpawner refuses a configuration without its repositories, image,
// Forgejo address or factory namespace, a Forgejo address that is not
// absolute, and one without build VMs or a placer.
func TestAnIncompleteConfigurationIsRefused(t *testing.T) {
	r := newCIRig(t)
	builds, err := factoryd.NewBuildVMs(factoryd.BuildVMConfig{Lease: time.Hour, AllowedSources: []string{ciNodeIP}}, r.hc, r.reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	full := func() factoryd.CIConfig {
		return factoryd.CIConfig{FactoryNamespace: "factory", Repos: r.reposNow, RunnerImage: ciImage, GitBaseURL: ciGitBase,
			Placer: &factoryd.Placer{Kube: r.kube, Repos: r.reposNow}}
	}
	for name, c := range map[string]struct {
		edit func(*factoryd.CIConfig)
		want string
	}{
		"no repositories":     {func(c *factoryd.CIConfig) { c.Repos = nil }, "FactoryNamespace, Repos, RunnerImage, GitBaseURL are required"},
		"no image":            {func(c *factoryd.CIConfig) { c.RunnerImage = "" }, "FactoryNamespace, Repos, RunnerImage, GitBaseURL are required"},
		"no namespace":        {func(c *factoryd.CIConfig) { c.FactoryNamespace = "" }, "FactoryNamespace, Repos, RunnerImage, GitBaseURL are required"},
		"no Forgejo":          {func(c *factoryd.CIConfig) { c.GitBaseURL = "" }, "FactoryNamespace, Repos, RunnerImage, GitBaseURL are required"},
		"a relative Forgejo":  {func(c *factoryd.CIConfig) { c.GitBaseURL = "forgejo:3000" }, `GitBaseURL "forgejo:3000" is not an absolute URL`},
		"a Forgejo not a URL": {func(c *factoryd.CIConfig) { c.GitBaseURL = "http://[::1" }, `GitBaseURL "http://[::1" is not an absolute URL`},
		"no placer":           {func(c *factoryd.CIConfig) { c.Placer = nil }, "build VMs and the placer are required"},
	} {
		cfg := full()
		c.edit(&cfg)
		if _, err := factoryd.NewCISpawner(cfg, r.forgejo, r.kube, builds); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if _, err := factoryd.NewCISpawner(full(), r.forgejo, r.kube, nil); err == nil || !strings.Contains(err.Error(), "build VMs and the placer are required") {
		t.Errorf("no build VMs: %v", err)
	}
	if _, err := factoryd.NewCISpawner(full(), r.forgejo, r.kube, builds); err != nil {
		t.Errorf("the full configuration: %v", err)
	}
}

// pullRequestWorkflow is the pull-request workflow of this repository.
func pullRequestWorkflow(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../.forgejo/workflows/pr.yml")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The pull-request workflow's job check ends itself before its pod's
// deadline, an hour by default, so the runner fails it with a log that
// says so: its timeout-minutes leaves the pod 5 minutes to start, check
// out and report.
func TestThePullRequestCheckEndsBeforeItsPod(t *testing.T) {
	var wf struct {
		Jobs map[string]struct {
			TimeoutMinutes int `yaml:"timeout-minutes"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(pullRequestWorkflow(t), &wf); err != nil {
		t.Fatal(err)
	}
	r := newCIRig(t)
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		deadline := time.Duration(spec(r.pod(1))["activeDeadlineSeconds"].(float64)) * time.Second
		got := time.Duration(wf.Jobs["check"].TimeoutMinutes) * time.Minute
		if deadline != time.Hour || got <= 0 || got+5*time.Minute > deadline {
			t.Fatalf("job check's timeout-minutes %v, the pod's deadline %v: want an hour's deadline and the check 5 minutes inside it", got, deadline)
		}
	})
}

// The pull-request workflow's GOMEMLIMIT is its one value, and leaves
// the runner pod's memory limit room beside the Go processes it bounds:
// Postgres, the runner, gVisor's memory and the build's page cache.
func TestThePullRequestJobsKeepGoUnderThePodLimit(t *testing.T) {
	var wf struct {
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			Env   map[string]string `yaml:"env"`
			Steps []struct {
				Env map[string]string `yaml:"env"`
				Run string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(pullRequestWorkflow(t), &wf); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`^([0-9]+)MiB$`).FindStringSubmatch(wf.Env["GOMEMLIMIT"])
	if m == nil {
		t.Fatalf("pr.yml env GOMEMLIMIT = %q, want a number of MiB", wf.Env["GOMEMLIMIT"])
	}
	for name, job := range wf.Jobs {
		set := job.Env["GOMEMLIMIT"] != ""
		for _, st := range job.Steps {
			set = set || st.Env["GOMEMLIMIT"] != "" || strings.Contains(st.Run, "GOMEMLIMIT")
		}
		if set {
			t.Errorf("job %s sets GOMEMLIMIT itself: the workflow's one value is the bound", name)
		}
	}
	soft, _ := strconv.ParseInt(m[1], 10, 64)
	r := newCIRig(t)
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		limit := container(r.pod(1))["resources"].(map[string]any)["limits"].(map[string]any)["memory"].(string)
		var gi int64
		if _, err := fmt.Sscanf(limit, "%dGi", &gi); err != nil || gi<<30 <= 4*gib {
			t.Fatalf("the pod's memory limit %s, want a whole number of Gi above the 4Gi that vet of the largest package outgrew", limit)
		}
		if soft > (gi<<10)*6/10 {
			t.Fatalf("GOMEMLIMIT %d MiB is above 60 percent of the pod's %s", soft, limit)
		}
	})
}
