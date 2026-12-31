package chain_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const demo = "demo/demo"

var demoRepo = factoryd.CIRepo{Repo: kernel.Repo{Owner: "demo", Name: "demo"}, Project: "demo",
	AgentCache: "cache-agent-demo", CacheGiB: 10, Staging: "demo-staging"}

// projectEgress is the egress of a runner of project demo; with staging,
// it also resolves and reaches demo-staging's Services.
func projectEgress(staging bool) string {
	dns, rules := "", ""
	if staging {
		dns = `,{"matchPattern":"*.demo-staging.svc.cluster.local"}`
		rules = `,{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"demo-staging"}}],"toPorts":[{"ports":[{"port":"80","protocol":"TCP"},{"port":"443","protocol":"TCP"},{"port":"8080","protocol":"TCP"}]}]}`
	}
	return `{"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"ci-runner"}},"egressDeny":[{"toCIDR":["169.254.169.254/32"]}],"egress":[
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"athens"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
	{"toFQDNs":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[
	 {"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"},{"matchName":"forgejo-http.forgejo.svc.cluster.local"},{"matchName":"athens.platform.svc.cluster.local"},
	 {"matchName":"factoryd.factory.svc.cluster.local"},{"matchName":"forgejo-ssh.forgejo.svc.cluster.local"}` + dns + `]}}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"2222","protocol":"TCP"}]}]},
	{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"factory","k8s:app":"factoryd"}}],"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"}]}]}` + rules + `]}`
}

// demoRig serves project demo alone, whose staging is demo-staging, with
// its runs: 7 a push to main, 8 a pull request, 9 a push to another
// branch. Its jobs come first, so their own runs take the lower indexes.
func demoRig(t *testing.T, jobs ...forgetest.Job) *ciRig {
	r := newCIRig(t)
	r.fj.AddRepo(demo, map[string]string{"README.md": "x\n"})
	r.fj.AddUser("ci-demo", "pw")
	r.fj.AddUser("factory-projects", "pw")
	r.fj.Grant(demo, "factory-projects", "admin")
	r.setRepos(demoRepo)
	for _, j := range jobs {
		r.jobIn(demo, j)
	}
	// forgetest filters ?ref= by prettyref, so the push to main carries
	// the full ref there
	r.fj.AddRun(demo, forgetest.Run{ID: 70, Index: 7, Event: "push", PrettyRef: "refs/heads/main", EventPayload: `{"ref":"refs/heads/main"}`})
	r.fj.AddRun(demo, forgetest.Run{ID: 80, Index: 8, Event: "pull_request", PrettyRef: "#3", EventPayload: `{"number":3}`})
	r.fj.AddRun(demo, forgetest.Run{ID: 90, Index: 9, Event: "push", PrettyRef: "feature", EventPayload: `{"ref":"refs/heads/feature"}`})
	return r
}

// tokenNames are the names of user's tokens in Forgejo that a run's store
// login made.
func (r *ciRig) tokenNames(user string) []string {
	var out []string
	for _, t := range r.fj.Tokens(user) {
		if strings.HasPrefix(t.Name, "main-images-") {
			out = append(out, t.Name)
		}
	}
	return out
}

// Each job of a project's push to main that needs a login gets that one alone,
// as files that its pod reads: the image job a store token of the project's CI
// user, the jobs that roll a token towards factoryd that names the run, the
// smoke job staging's secrets and, alone of all, staging's Services. The job
// checks gets none. The store's token ends with the pod.
func TestAProjectsMainJobsGetTheLoginsOfTheirRun(t *testing.T) {
	r := demoRig(t)
	run := mainRun
	run.CommitSHA = "c0ffee0123456789"
	image := r.waits(demo, 1, run, "image", "pr-untrusted-build")
	for i, name := range []string{"staging", "smoke", "promote", "revert", "checks"} {
		r.waits(demo, int64(i+2), run, name, "pr-untrusted")
	}
	r.waits(demo, 7, run, "smoke", "demo-smoke")
	r.run(func() {
		// 946684800 is 2000-01-01T00:00:00Z, the first poll
		if got := r.tokenNames("ci-demo"); !slices.Equal(got, []string{"main-images-1-946684800"}) {
			t.Errorf("the CI user's store tokens %v, want the image job's", got)
		}
		if got := r.storeTokens(); len(got) != 0 {
			t.Errorf("the factory's package user has the tokens %v, want none", got)
		}
		var token string
		for _, x := range r.fj.Tokens("ci-demo") {
			if x.Name == "main-images-1-946684800" {
				token = x.Secret
				if !slices.Equal(x.Scopes, []string{"write:package"}) {
					t.Errorf("scopes %v", x.Scopes)
				}
			}
		}
		auth := base64.StdEncoding.EncodeToString([]byte("ci-demo:" + token))
		if got := r.secretData(ns(1), "run-logins"); len(got) != 1 || got["config.json"] != `{"auths":{"git.aisoftwarefactory.world":{"auth":"`+auth+`"}}}` {
			t.Errorf("the image job's logins have the files %v", slices.Sorted(maps.Keys(got)))
		}
		for id, job := range map[int64]string{2: "staging", 4: "promote", 5: "revert"} {
			got := r.secretData(ns(id), "run-logins")
			if len(got) != 4 || !strings.HasPrefix(got["factory-token"], fmt.Sprintf("%d.", id)) || got["project"] != "demo" || got["job"] != job || got["commit"] != "c0ffee0123456789" {
				t.Errorf("job %s's logins %v", job, got)
			}
			sameJSON(t, "egress of "+job, r.egressOf(id), projectEgress(false))
		}
		for _, id := range []int64{3, 7} {
			if got := r.secretData(ns(id), "run-logins"); len(got) != 2 || got["staging-secrets"] != "KEY='of demo'\n" || got["staging-masks"] != "::add-mask::of demo\n" {
				t.Errorf("smoke job %d's logins %v", id, got)
			}
			pod := r.pod(id)
			sameJSON(t, "smoke pod labels", pod["metadata"].(map[string]any)["labels"], `{"app.kubernetes.io/name":"ci-runner","factory.ai/ci-role":"smoke","factory.ai/job":"smoke"}`)
			sameJSON(t, "smoke egress", r.egressOf(id), projectEgress(true))
			var vols []string
			for _, v := range spec(pod)["volumes"].([]any) {
				vols = append(vols, v.(map[string]any)["name"].(string))
			}
			if !slices.Equal(vols, []string{"workspace", "home", "tmp", "registration", "run-logins"}) {
				t.Errorf("smoke volumes %v, want the logins and no cache", vols)
			}
		}
		for id := int64(1); id <= 7; id++ {
			want := id != 6
			c := container(r.pod(id))
			if got := slices.Contains(mountsOf(c), "run-logins /var/run/secrets/run-logins ro") && envOf(c)["RUN_LOGINS"] == "/var/run/secrets/run-logins"; got != want {
				t.Errorf("job %d mounts its logins: %v, want %v", id, got, want)
			}
			if got := r.namespace(id)["metadata"].(map[string]any)["labels"].(map[string]any)["factory.ai/ci-main"]; got != nil {
				t.Errorf("job %d's namespace is labelled as one of the factory's own", id)
			}
		}
		if made, _ := r.bao.signing(); made != 0 {
			t.Errorf("%d signing tokens, want none", made)
		}

		r.setPod(1, `{"phase":"Succeeded"}`)
		r.setJob(image, "success", 701)
		r.poll()
		if got := r.tokenNames("ci-demo"); len(got) != 0 {
			t.Errorf("after the image job: store tokens %v", got)
		}
	})
}

// A store token of an ended run goes at the next start also from the CI user of
// a project that no longer has staging, agents or a file.
func TestTheStoreTokenOfAProjectThatLeftIsRevoked(t *testing.T) {
	r := newCIRig(t)
	r.fj.AddUser("ci-gone", "pw")
	admin := forge.AdminAuth{User: r.fj.AdminUser, Password: r.fj.AdminPassword}
	for _, name := range []string{"pull", "main-images-7-946684000"} {
		if _, err := r.forgejo.AdminMintToken(context.Background(), admin, "ci-gone", name, []string{"write:package"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.run(func() {
		if got := r.fj.Tokens("ci-gone"); len(got) != 1 || got[0].Name != "pull" {
			t.Errorf("tokens %+v, want pull alone", got)
		}
	})
}

// A workflow of any branch can hold a job by one of these names. Unless a push
// to main started its run of ci.yml, the job gets an ordinary pod: no login
// and no way to staging.
func TestAnotherJobOfAProjectGetsNoLogin(t *testing.T) {
	for name, change := range map[string]func(run *forgetest.Run){
		"a pull request":           func(run *forgetest.Run) { run.Event, run.TriggerEvent = "pull_request", "pull_request" },
		"a push to another branch": func(run *forgetest.Run) { run.EventPayload = `{"ref":"refs/heads/main2"}` },
		"a push of the tag main":   func(run *forgetest.Run) { run.EventPayload = `{"ref":"refs/tags/main"}` },
		"a run by hand on main":    func(run *forgetest.Run) { run.Event, run.TriggerEvent = "", "workflow_dispatch" },
		"a schedule on main":       func(run *forgetest.Run) { run.TriggerEvent = "schedule" },
		"another workflow of main": func(run *forgetest.Run) { run.WorkflowID = "other.yml" },
	} {
		t.Run(name, func(t *testing.T) {
			r := demoRig(t)
			run := mainRun
			change(&run)
			for i, job := range []string{"image", "staging", "smoke", "promote", "revert"} {
				r.waits(demo, int64(i+1), run, job, map[bool]string{true: "demo-smoke", false: "pr-untrusted"}[job == "smoke"])
			}
			r.run(func() {
				for id := int64(1); id <= 5; id++ {
					if got := secretsOf(r.pod(id)); !slices.Equal(got, []string{ciRegSecret}) {
						t.Errorf("job %d mounts %v, want its registration alone", id, got)
					}
					if got := r.pod(id)["metadata"].(map[string]any)["labels"].(map[string]any)["factory.ai/ci-role"]; got != nil {
						t.Errorf("job %d's pod has the role %v, which staging admits", id, got)
					}
					sameJSON(t, "egress", r.egressOf(id), projectEgress(false))
				}
				if got := r.tokenNames("ci-demo"); len(got) != 0 {
					t.Errorf("store tokens %v, want none", got)
				}
			})
		})
	}
}

// A job that would get a login waits while its run or its login cannot be read,
// and gets its pod once they can: never a pod without them. A job checks of the
// same repository does not wait.
func TestAProjectsJobWaitsForItsLogins(t *testing.T) {
	r := demoRig(t)
	secrets := errors.New("demo-staging has no secret db/password yet")
	r.cfg.StagingSecrets = func(context.Context, string) (string, string, error) { return "K='v'\n", "", secrets }
	run := mainRun
	run.ID = 71
	r.waits(demo, 1, run, "smoke", "pr-untrusted")
	run.ID = 72
	r.waits(demo, 2, run, "staging", "pr-untrusted")
	run.ID = 73
	r.waits(demo, 3, run, "checks", "pr-untrusted")
	r.fjOut.add("GET", "/api/v1/repos/demo/demo/actions/runs/7[23]", 500, `{"message":"down"}`, 2)
	r.run(func() {
		if r.pod(1) != nil || r.pod(2) != nil || r.pod(3) == nil {
			t.Fatalf("pods of smoke %v, staging %v, checks %v; want checks alone", r.pod(1) != nil, r.pod(2) != nil, r.pod(3) != nil)
		}
		if !strings.Contains(r.logs.String(), "the logins of the job smoke: staging's secrets: demo-staging has no secret db/password yet") {
			t.Errorf("the log names no missing secret:\n%s", r.logs)
		}
		secrets = nil
		r.poll()
		r.poll()
		if r.pod(1) == nil || r.pod(2) == nil {
			t.Fatalf("pods of smoke %v, staging %v; want both\n%s", r.pod(1) != nil, r.pod(2) != nil, r.logs)
		}
	})
}

// A store token whose Secret cannot be written is of no use to anyone. The next
// poll revokes it, not the sweep ten minutes later.
func TestAStoreTokenThatReachesNoPodEndsAtTheNextPoll(t *testing.T) {
	r := demoRig(t)
	r.run(func() {
		r.kubeOut.add("POST", "/api/v1/namespaces/"+ns(1)+"/secrets", 500, `{"message":"down"}`, 1)
		r.waits(demo, 1, mainRun, "image", "pr-untrusted-build")
		r.poll()
		lost := r.tokenNames("ci-demo")
		if len(lost) != 1 || r.secretData(ns(1), "run-logins") != nil {
			t.Fatalf("tokens %v, want the one whose Secret was refused", lost)
		}
		r.poll()
		if slices.Contains(r.tokenNames("ci-demo"), lost[0]) {
			t.Errorf("tokens %v: %s outlived its poll", r.tokenNames("ci-demo"), lost[0])
		}
	})
}

// A job of a staging project's own label gets a runner bound to its attempt,
// registered in the project's repository. A re-run gets a new one, a job that
// was cancelled loses its own, and a job without an attempt gets none, logged
// once.
func TestASmokeRunnerIsBoundToItsAttempt(t *testing.T) {
	smoke := func(id int64, handle string) forgetest.Job {
		return forgetest.Job{ID: id, Name: "smoke", Status: "waiting", RunsOn: []string{"demo-smoke"}, Handle: handle}
	}
	r := demoRig(t)
	add := func(j forgetest.Job) *forgetest.Job {
		run := mainRun
		run.Status = "waiting"
		return r.fj.AddRun(demo, run, j).Jobs[0]
	}
	j13, _, j15 := add(smoke(13, "h-13")), add(smoke(14, "")), add(smoke(15, "h-15"))
	r.run(func() {
		if r.namespace(14) != nil {
			t.Fatal("job 14 names no attempt but got a runner")
		}
		if got := r.runners(demo); len(got) != 2 {
			t.Fatalf("runners in demo/demo %v", got)
		}
		sameJSON(t, "smoke runner args", container(r.pod(13))["args"], `["one-job","--url","`+ciGitBase+`","--uuid","$(RUNNER_UUID)","--token-url","file:/var/run/secrets/ci/token","--label","demo-smoke:host","--handle","h-13","--wait"]`)
		r.setJob(j13, "cancelled", 0)
		r.fj.Edit(func() { j15.Handle = "h-15b" })
		r.poll()
		r.poll()
		if r.namespace(13) != nil {
			t.Errorf("namespaces %v, want the cancelled job's gone", r.namespaces())
		}
		if args := fmt.Sprint(container(r.pod(15))["args"]); !strings.Contains(args, "--handle h-15b --wait") {
			t.Errorf("job 15's runner %s, want it bound to h-15b", args)
		}
		for _, line := range []string{
			"ci spawner: job 14 (demo-smoke) names no handle to bind a runner to: not served",
			"ci spawner: " + ns(13) + ": its job is neither waiting nor running: torn down",
			"ci spawner: " + ns(15) + ": bound to attempt h-15, its job now waits as h-15b: torn down",
		} {
			if n := r.logs.count(line); n != 1 {
				t.Errorf("%q logged %d times; log:\n%s", line, n, r.logs)
			}
		}
	})
}
