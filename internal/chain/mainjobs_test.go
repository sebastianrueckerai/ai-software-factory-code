package chain_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	// the init container that hands a job the program of the live factoryd
	copiesFactoryd = `{"name":"factoryd","image":"` + ciFactoryd + `","command":["cp","/usr/local/bin/factoryd","/var/run/factoryd/"],
		"volumeMounts":[{"name":"factoryd","mountPath":"/var/run/factoryd"}],
		"resources":{"requests":{"cpu":"1","memory":"1Gi","ephemeral-storage":"7Gi"},"limits":{"cpu":"4","memory":"5Gi"}},
		"securityContext":{"runAsNonRoot":true,"runAsUser":1000,"runAsGroup":1000,"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true}}`
	toForgejo = `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]}`
	toAthens  = `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"athens"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]}`
	toStore   = `{"toEntities":["ingress"],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`
)

var (
	// Forgejo 17 leaves the event of a dispatched run empty
	imageRun  = forgetest.Run{WorkflowID: "project-image.yml", TriggerEvent: "workflow_dispatch", EventPayload: `{"ref":"refs/heads/main","inputs":{}}`}
	configRun = forgetest.Run{WorkflowID: "config-check.yml", Event: "push", TriggerEvent: "push", EventPayload: `{"ref":"refs/heads/main"}`}
)

// waits adds run to repository full with one waiting job, name, that asks for
// label.
func (r *ciRig) waits(full string, id int64, run forgetest.Run, name, label string) *forgetest.Job {
	run.Status = "waiting"
	return r.fj.AddRun(full, run,
		forgetest.Job{ID: id, Name: name, Status: "waiting", RunsOn: []string{label}, Handle: fmt.Sprintf("h-%d", id)}).Jobs[0]
}

func dnsFor(names ...string) string {
	for i, n := range names {
		names[i] = `{"matchName":"` + n + `"}`
	}
	return `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],
		"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[` + strings.Join(names, ",") + `]}}]}`
}

func egressTo(rules ...string) string {
	return `{"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"ci-runner"}},"egressDeny":[{"toCIDR":["169.254.169.254/32"]}],"egress":[` +
		strings.Join(rules, ",") + `]}`
}

// The build of a project's image gets a build VM, the live factoryd's program,
// the login of its store account and a token that signs with the key of the projects'
// images, not the factory's own. It reaches no cache and no outside host. A
// machine that is gone ends it at once, and its logins with it.
func TestAProjectsImageGetsAVMAndTheLoginsOfItsRun(t *testing.T) {
	r := newCIRig(t)
	j := r.waits(ciCode, 1, imageRun, "project-image", "main-project-image")
	r.run(func() {
		sameJSON(t, "namespace labels", r.namespace(1)["metadata"].(map[string]any)["labels"],
			`{"factory.ai/task":"ci-1","factory.ai/ci":"true","factory.ai/ci-main":"true","factory.ai/build-machine":"true","pod-security.kubernetes.io/enforce":"restricted","factory.ai/ci-handle":"h-1","factory.ai/store-account":"`+r.accountOf(1)+`"}`)
		if got := r.secretData(ns(1), "main-images")["vault-token"]; got != "sign-project-images-1" {
			t.Errorf("the signing token is %q, want one of the role project-images", got)
		}
		if got := r.storeAccounts(); !slices.Equal(got, []string{ns(1) + ": sf/factory-package-push write:package"}) {
			t.Errorf("store accounts %q, want the run's alone", got)
		}
		pod := r.pod(1)
		if got := secretsOf(pod); !slices.Equal(got, []string{ciRegSecret, "main-images", "buildkit-client"}) {
			t.Errorf("the pod mounts the secrets %v", got)
		}
		if got := pod["metadata"].(map[string]any)["labels"].(map[string]any)["factory.ai/job"]; got != "project-image" {
			t.Errorf("the pod's label factory.ai/job is %v", got)
		}
		inits := initsOf(pod)
		if len(inits) != 2 || inits[0].(map[string]any)["name"] != "buildkitd-ready" {
			t.Fatalf("init containers %v, want buildkitd-ready first of two", inits)
		}
		sameJSON(t, "the second init container", inits[1], copiesFactoryd)
		if !slices.Contains(mountsOf(container(pod)), "factoryd /var/run/factoryd ro") {
			t.Errorf("mounts %v", mountsOf(container(pod)))
		}
		ip := r.vmIP()
		sameJSON(t, "egress", r.egressOf(1), egressTo(toForgejo, toAthens,
			dnsFor("forgejo-http.forgejo.svc.cluster.local", "athens.platform.svc.cluster.local", "git.aisoftwarefactory.world", "127.0.0.1"),
			`{"toCIDR":["`+ip+`/32"],"toPorts":[{"ports":[{"port":"1234","protocol":"TCP"}]}]}`, toStore,
			`{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"openbao"}}],"toPorts":[{"ports":[{"port":"8200","protocol":"TCP"}]}]}`))

		r.takes(1, j)
		r.poll()
		r.lost()
		r.poll()
		if cancels, status := r.runOf(j); cancels != 1 || status != "cancelled" {
			t.Errorf("without its machine: run cancels %d, job %s; want the run cancelled once", cancels, status)
		}
		r.poll()
		if _, live := r.bao.signing(); live != 0 || len(r.storeAccounts()) != 0 {
			t.Errorf("after the pod: %d signing tokens, store accounts %q; want none", live, r.storeAccounts())
		}
	})
}

// The infra repository's check of main gets a pod with the live factoryd's
// program and no login: the runner's registration is its only secret. It
// reaches Forgejo and the store and no outside host.
func TestTheInfraRepositorysCheckGetsAPodWithNoLogin(t *testing.T) {
	r := newCIRig(t)
	r.waits(ciInfra, 1, configRun, "config-check", "main-config-check")
	r.run(func() {
		pod := r.pod(1)
		if got := secretsOf(pod); !slices.Equal(got, []string{ciRegSecret}) {
			t.Errorf("the pod mounts the secrets %v", got)
		}
		inits := initsOf(pod)
		if len(inits) != 1 {
			t.Fatalf("init containers %v, want one", inits)
		}
		sameJSON(t, "the init container", inits[0], copiesFactoryd)
		sameJSON(t, "egress", r.egressOf(1), egressTo(toForgejo, toAthens,
			dnsFor("forgejo-http.forgejo.svc.cluster.local", "athens.platform.svc.cluster.local", "git.aisoftwarefactory.world"), toStore))
		if data := r.secretData(ns(1), ciRegSecret); data["repo"] != ciInfra {
			t.Errorf("the runner is registered in %q", data["repo"])
		}
		if made, _ := r.bao.signing(); made != 0 || len(r.storeAccounts()) != 0 || r.creates() != 0 {
			t.Errorf("signing tokens %d, store accounts %q, servers %d; want none", made, r.storeAccounts(), r.creates())
		}
	})
}

// The check of an infra pull request judges the configuration as the live
// factoryd loads it, so its ordinary pod gets that program too, and no login, no
// store and no mark of main.
func TestAPullRequestOfTheInfraRepositoryGetsFactorydsProgramAlone(t *testing.T) {
	r := newCIRig(t)
	r.cfg.InfraCI = func() *policy.CIConfig {
		return &policy.CIConfig{Jobs: map[string]policy.CIJob{"checks": {Memory: "2Gi", CPU: "2"}}}
	}
	r.waits(ciInfra, 1, forgetest.Run{WorkflowID: "pr.yml", Event: "pull_request", TriggerEvent: "pull_request"}, "checks", "pr-untrusted")
	r.run(func() {
		pod := r.pod(1)
		if got, inits := secretsOf(pod), initsOf(pod); !slices.Equal(got, []string{ciRegSecret}) || len(inits) != 1 {
			t.Fatalf("secrets %v, init containers %v; want the registration alone and one", got, inits)
		}
		sameJSON(t, "the init container", initsOf(pod)[0], strings.Replace(copiesFactoryd, `"cpu":"1","memory":"1Gi"`, `"cpu":"2","memory":"2Gi"`, 1))
		sameJSON(t, "the resources, as the project file sizes them", spec(pod)["containers"].([]any)[0].(map[string]any)["resources"],
			`{"requests":{"cpu":"2","memory":"2Gi","ephemeral-storage":"7Gi"},"limits":{"cpu":"4","memory":"5Gi"}}`)
		sameJSON(t, "egress", r.egressOf(1), egressTo(toForgejo, toAthens,
			`{"toFQDNs":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}`,
			dnsFor("data.forgejo.org", "registry.npmjs.org", "forgejo-http.forgejo.svc.cluster.local", "athens.platform.svc.cluster.local")))
		if got := r.namespace(1)["metadata"].(map[string]any)["labels"].(map[string]any)["factory.ai/ci-main"]; got != nil {
			t.Errorf("the namespace is labelled ci-main=%v", got)
		}
	})
}

// A workflow of any branch, and of the other repository, can name a label of
// main. Unless the run is the one that the label is for, its job gets no login
// and no build VM. It gets factoryd's program in the infra repository alone.
func TestAnotherJobThatNamesALabelOfMainGetsAnOrdinaryPod(t *testing.T) {
	branch := func(run forgetest.Run) forgetest.Run {
		run.EventPayload = `{"ref":"refs/heads/main2"}`
		return run
	}
	for name, tc := range map[string]struct {
		full, job, label string
		run              forgetest.Run
	}{
		"a build dispatched on another branch":  {ciCode, "project-image", "main-project-image", branch(imageRun)},
		"a push that names the build's label":   {ciCode, "project-image", "main-project-image", mainRun},
		"another job of the build's workflow":   {ciCode, "build", "main-project-image", imageRun},
		"the build in the infra repository":     {ciInfra, "project-image", "main-project-image", imageRun},
		"main's images in the infra repository": {ciInfra, "images", "main-images", mainRun},
		"a check of another infra branch":       {ciInfra, "config-check", "main-config-check", branch(configRun)},
		"the infra check in the code":           {ciCode, "config-check", "main-config-check", configRun},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			r.waits(tc.full, 1, tc.run, tc.job, tc.label)
			r.run(func() {
				if got := r.namespace(1)["metadata"].(map[string]any)["labels"].(map[string]any)["factory.ai/ci-main"]; got != nil {
					t.Errorf("the namespace is labelled ci-main=%v", got)
				}
				if got := secretsOf(r.pod(1)); !slices.Equal(got, []string{ciRegSecret}) || (len(initsOf(r.pod(1))) != 0) != (tc.full == ciInfra) || r.creates() != 0 {
					t.Errorf("secrets %v, init containers %v, servers %d", got, initsOf(r.pod(1)), r.creates())
				}
			})
		})
	}
}

// A job whose label nothing serves waits for ever, a typing error as well as
// ubuntu-latest, the label of the examples: after ten minutes the alert names the
// job, its repository and the label to use. It clears once the run is cancelled.
func TestAJobThatNamesALabelNothingServesIsRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	j := r.job(7, "build", "ubuntu-latest")
	typed := r.job(8, "image", "pr-untrusted-biuld")
	r.job(9, "check", "pr-untrusted")
	r.run(func() {
		r.wait(9 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Errorf("after 9 minutes: %+v, want no cause", h)
		}
		r.poll()
		h := x.last().holds
		if len(h) != 1 || h[0].Key != "unserved" || h[0].Words != "nothing serves their label" || len(h[0].Lines) != 2 ||
			!strings.HasPrefix(h[0].Lines[0], "job 8 (image) of sf/code waits for ever: its workflow says runs-on: pr-untrusted-biuld, ") ||
			h[0].Lines[1] != "job 7 (build) of sf/code waits for ever: its workflow says runs-on: ubuntu-latest, and the factory serves pr-untrusted" {
			t.Errorf("after 10 minutes: %+v, want the two jobs by their labels", h)
		} else if !strings.HasPrefix(h[0].Action, "cancel the run of each job") {
			t.Errorf("the action %q, want the one of a label that nothing serves", h[0].Action)
		}
		if got := r.namespaces(); !slices.Equal(got, []string{ns(9)}) {
			t.Errorf("namespaces %v, want the served job's alone", got)
		}
		r.setJob(j, "cancelled", 0)
		r.setJob(typed, "cancelled", 0)
		r.poll()
		if h := x.last().holds; len(h) != 0 {
			t.Errorf("after the cancel: %+v, want no cause", h)
		}
	})
}
