package chain_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
// no project's; its job check also reads the build cache.
func codeEgress(check bool) string {
	dns, rule := "", ""
	if check {
		dns = `,{"matchName":"build-cache.forgejo.svc.cluster.local"}`
		rule = `,{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"build-cache"}}],"toPorts":[{"ports":[{"port":"5000","protocol":"TCP"}]}]}`
	}
	return `{"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"ci-runner"}},
	"egressDeny":[{"toCIDR":["169.254.169.254/32"]}],
	"egress":[
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"athens"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
	{"toFQDNs":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],
	 "toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"},
	 {"matchName":"forgejo-http.forgejo.svc.cluster.local"},{"matchName":"athens.platform.svc.cluster.local"}` + dns + `]}}]}` + rule + `]}`
}

// A waiting job gets an ephemeral runner registered for it and a
// namespace of its own: labelled with the job and its attempt, bound to
// factoryd's role, with one pod at most, a service account, the runner's
// registration, the pull secret and no other credential. The runner pod
// is hardened, takes only the job's attempt, and reaches only Forgejo,
// the module proxy, npm, the host checkout resolves against and, as the
// code repository's check, the build cache.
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
		sameJSON(t, "egress", r.object("/apis/cilium.io/v2/namespaces/" + ns(42) + "/ciliumnetworkpolicies/ci-egress")["spec"], codeEgress(true))
	})
}

// The build cache holds the code repository's packages: a project's job
// check does not reach it.
func TestAProjectsCheckDoesNotReachTheBuildCache(t *testing.T) {
	r := demoRig(t, forgetest.Job{ID: 21, Name: "check", Status: "waiting", RunsOn: []string{"pr-untrusted"}, Handle: "h-21"})
	r.run(func() { sameJSON(t, "egress", r.egressOf(21), projectEgress(false)) })
}

// go test runs a package per whole CPU the job requests, and at least one.
func TestTheRunnerRunsAsManyPackagesAsItRequestsCPUs(t *testing.T) {
	for cpu, want := range map[string]string{"4": "4", "3500m": "3", "2": "2", "1": "2", "500m": "2"} {
		r := newCIRig(t)
		r.setRepos(codeCIRepo(0, &policy.CIConfig{Jobs: map[string]policy.CIJob{"check": {CPU: cpu}}}))
		r.job(1, "check", "pr-untrusted")
		r.run(func() {
			r.poll()
			env := container(r.pod(1))["env"].([]any)
			i := slices.IndexFunc(env, func(e any) bool { return e.(map[string]any)["name"] == "GOMAXPROCS" })
			if got := env[i].(map[string]any)["value"]; got != want {
				t.Errorf("cpu %s: GOMAXPROCS %v, want %s", cpu, got, want)
			}
		})
	}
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

// pullRequestWorkflow is the pull-request workflow of this repository.
func pullRequestWorkflow(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../.forgejo/workflows/pr.yml")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Each workflow's job check, and each job that builds and signs, ends itself before its
// pod's deadline, an hour by default, so the runner fails it with a log that
// says so: its timeout-minutes leaves the pod 5 minutes to start, check out
// and report.
func TestEachCheckEndsBeforeItsPod(t *testing.T) {
	for _, tc := range []struct{ file, job, label string }{
		{"pr.yml", "check", "pr-untrusted"}, {"ci.yml", "check", "main-check"}, {"ci.yml", "images", "main-images"},
		{"project-image.yml", "project-image", "main-project-image"},
	} {
		file, job, label := tc.file, tc.job, tc.label
		data, err := os.ReadFile("../../.forgejo/workflows/" + file)
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			Jobs map[string]struct {
				RunsOn         string `yaml:"runs-on"`
				TimeoutMinutes int    `yaml:"timeout-minutes"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(data, &wf); err != nil {
			t.Fatal(err)
		}
		r := newCIRig(t)
		r.job(1, job, wf.Jobs[job].RunsOn)
		r.run(func() {
			if r.pod(1) == nil {
				t.Fatalf("%s: the spawner serves no job that runs on %q, want %s", file, wf.Jobs[job].RunsOn, label)
			}
			deadline := time.Duration(spec(r.pod(1))["activeDeadlineSeconds"].(float64)) * time.Second
			got := time.Duration(wf.Jobs[job].TimeoutMinutes) * time.Minute
			if deadline != time.Hour || got <= 0 || got+5*time.Minute > deadline {
				t.Fatalf("%s: job %s's timeout-minutes %v, the pod's deadline %v: want an hour's deadline and the job 5 minutes inside it", file, job, got, deadline)
			}
		})
	}
}
