package chain_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const demo = "demo/demo"

var demoRepo = factoryd.CIRepo{Repo: kernel.Repo{Owner: "demo", Name: "demo"}, Token: "demo-tok", Project: "demo",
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
	r.fj.AddToken("demo-tok", "ci-demo")
	r.fj.Grant(demo, "ci-demo", "admin")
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

func smokeJob(id int64, handle string) forgetest.Job {
	return forgetest.Job{ID: id, Name: "smoke", Status: "waiting", RunsOn: []string{"demo-smoke"}, Handle: handle}
}

// setTasks sets demo's newest tasks, task id to run number.
func (r *ciRig) setTasks(tasks ...[2]int64) {
	repo := r.fj.Repo(demo)
	r.fj.Edit(func() {
		repo.Actions.Tasks = nil
		for _, x := range tasks {
			repo.Actions.Tasks = append(repo.Actions.Tasks, forgetest.Task{ID: x[0], RunNumber: x[1]})
		}
	})
}

func (r *ciRig) demoJob(id int64) *forgetest.Job {
	var out *forgetest.Job
	repo := r.fj.Repo(demo)
	r.fj.Edit(func() {
		for _, run := range repo.Actions.Runs {
			for _, j := range run.Jobs {
				if j.ID == id {
					out = j
				}
			}
		}
	})
	return out
}

// applies counts the applies of namespace id's egress policy.
func (r *ciRig) applies(id int64) int {
	n := 0
	for _, req := range r.api.Requests() {
		if req.Method == "PATCH" && req.Path == "/apis/cilium.io/v2/namespaces/"+ns(id)+"/ciliumnetworkpolicies/ci-egress" {
			n++
		}
	}
	return n
}

// A staging project's smoke job gets a runner bound to its attempt,
// registered in the project's repository with its token, without staging
// and without the CI cache. Staging's egress follows once, only when the
// job's run is a push to main; a runner whose run is anything else is torn
// down, and so is one whose job was re-run or is gone. A job without an
// attempt gets no runner, logged once.
func TestASmokeJobReachesStagingOnlyForAPushToMain(t *testing.T) {
	r := demoRig(t, smokeJob(11, "h-11"), smokeJob(12, "h-12"), smokeJob(13, "h-13"), smokeJob(14, ""), smokeJob(15, "h-15"))
	r.setTasks([2]int64{501, 7}, [2]int64{502, 8})
	r.run(func() {
		for _, id := range []int64{11, 12, 13, 15} {
			l := r.namespace(id)["metadata"].(map[string]any)["labels"].(map[string]any)
			if l["factory.ai/ci-role"] != "smoke" || l["factory.ai/ci-project"] != "demo" || l["factory.ai/ci-handle"] != fmt.Sprintf("h-%d", id) {
				t.Fatalf("job %d's namespace labels %v", id, l)
			}
			sameJSON(t, "egress before the run is read", r.egressOf(id), projectEgress(false))
		}
		if r.namespace(14) != nil {
			t.Fatal("job 14 names no attempt but got a runner")
		}
		pod := r.pod(11)
		sameJSON(t, "smoke pod labels", pod["metadata"].(map[string]any)["labels"], `{"app.kubernetes.io/name":"ci-runner","factory.ai/ci-role":"smoke","factory.ai/job":"smoke"}`)
		sameJSON(t, "smoke runner args", container(pod)["args"], `["one-job","--url","`+ciGitBase+`","--uuid","$(RUNNER_UUID)","--token-url","file:/var/run/secrets/ci/token","--label","demo-smoke:host","--handle","h-11","--wait"]`)
		var vols []string
		for _, v := range spec(pod)["volumes"].([]any) {
			vols = append(vols, v.(map[string]any)["name"].(string))
		}
		env := envOf(container(pod))
		if !slices.Equal(vols, []string{"workspace", "home", "tmp", "registration"}) || env["PATH"] != "" || len(env) != 2 {
			t.Fatalf("smoke volumes %v, env %v: want no cache", vols, env)
		}
		if runners := r.runners(demo); len(runners) != 4 {
			t.Fatalf("runners in demo/demo %v", runners)
		}

		r.setJob(r.demoJob(11), "running", 501)
		r.setJob(r.demoJob(12), "running", 502)
		r.setJob(r.demoJob(13), "cancelled", 0)
		j15 := r.demoJob(15)
		r.fj.Edit(func() { j15.Handle = "h-15b" })
		r.poll()
		r.poll()
		sameJSON(t, "job 11's egress", r.egressOf(11), projectEgress(true))
		if r.applies(11) != 1 || r.namespace(12) != nil || r.namespace(13) != nil {
			t.Fatalf("applies %d, namespaces %v", r.applies(11), r.namespaces())
		}
		if args := fmt.Sprint(container(r.pod(15))["args"]); !strings.Contains(args, "--handle h-15b --wait") {
			t.Fatalf("job 15's runner %s, want it bound to h-15b", args)
		}
		for _, line := range []string{
			"ci spawner: job 12 (demo-smoke) is in run 8, no push to main: no staging, its runner torn down",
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

// Staging stays closed while the spawner cannot tie the running attempt
// to the runner, find its task, read its run, or apply the policy; the
// runner keeps its namespace, and staging opens once all of it reads as
// a push to main. A smoke job list that fails is logged.
func TestStagingStaysClosedUntilThePushIsRead(t *testing.T) {
	r := demoRig(t, smokeJob(21, "h-21"))
	r.setTasks([2]int64{600, 8})
	r.run(func() {
		closed := func(step string) {
			t.Helper()
			if r.namespace(21) == nil || r.applies(21) != 0 {
				t.Fatalf("%s: namespace %v, applies %d", step, r.namespace(21) != nil, r.applies(21))
			}
		}
		j := r.demoJob(21)
		r.fj.Edit(func() { j.Status, j.TaskID, j.Handle = "running", 601, "h-21x" })
		r.setTasks([2]int64{601, 7})
		r.poll()
		closed("another attempt runs")

		r.fj.Edit(func() { j.Handle = "h-21" })
		r.setTasks([2]int64{600, 8})
		r.poll()
		r.poll()
		closed("its task is not listed")
		if line := "ci spawner: job 21: its task 601 is not among demo/demo's newest tasks"; r.logs.count(line) != 1 {
			t.Fatalf("%q logged %d times; log:\n%s", line, r.logs.count(line), r.logs)
		}

		r.setTasks([2]int64{601, 7})
		r.fjOut.add("GET", "/api/v1/repos/demo/demo/actions/runs", 500, `{"message":"down"}`, 1)
		r.poll()
		closed("its run is unreadable")
		r.fjOut.add("GET", "/api/v1/repos/demo/demo/actions/tasks", 500, `{"message":"down"}`, 1)
		r.poll()
		closed("its tasks are unreadable")
		r.fjOut.add("GET", "/api/v1/repos/demo/demo/actions/runners/jobs?labels=demo-smoke", 500, `{"message":"down"}`, 1)
		r.poll()
		closed("its job list is unreadable")
		r.kubeOut.add("PATCH", "/apis/cilium.io/v2/namespaces/"+ns(21)+"/ciliumnetworkpolicies/ci-egress", 500, kubeStatus(500, "InternalError", "refused"), 1)
		r.poll()
		if r.namespace(21) == nil || !strings.Contains(r.logs.String(), "ci spawner: job 21: open "+ns(21)+" to demo-staging:") {
			t.Fatalf("a refused apply: log:\n%s", r.logs)
		}
		r.poll()
		r.poll()
		sameJSON(t, "egress", r.egressOf(21), projectEgress(true))
		for _, line := range []string{"ci spawner: job 21: run 7 of demo/demo:", "ci spawner: job 21: tasks of demo/demo:", "ci spawner: jobs of demo/demo (demo-smoke):"} {
			if !strings.Contains(r.logs.String(), line) {
				t.Errorf("no %q in the log:\n%s", line, r.logs)
			}
		}
	})
}

// A smoke runner requests 7 GiB as every runner does: a node that keeps
// the project's cache takes the first waiting smoke job, and the second
// stays queued.
func TestSmokeRunnersFitTheNodesToo(t *testing.T) {
	r := demoRig(t, smokeJob(11, "h-11"), smokeJob(12, "h-12"))
	r.node("n1", "17Gi", "8", "16Gi", "[]")
	r.run(func() {
		if r.namespace(11) == nil || r.namespace(12) != nil {
			t.Fatalf("namespaces %v, want job 11's alone", r.namespaces())
		}
	})
}

type projectList struct {
	ps  []kernel.Project
	err error
}

func (l projectList) Projects(context.Context) ([]kernel.Project, error) { return l.ps, l.err }

// The spawner serves every project agents work on, each with its own
// Actions token: a factory project's is the projects token, a seed
// project's the seeded secret its file names. A factory project names its
// project and its staging; a project without agents, one not yet
// registered and a row without a file are not served.
func TestEveryProjectAgentsWorkOnIsServed(t *testing.T) {
	sizes := &policy.CIConfig{Jobs: map[string]policy.CIJob{"test": {Memory: "2Gi", CPU: "1"}}}
	f := &forge.Forgejo{ProjectsToken: "projects-tok", Seeded: map[string]string{"code-actions": "code-tok"}}
	l := projectList{ps: []kernel.Project{
		{Name: "demo", Repository: "demo/demo", Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder, File: true, GitToken: "g", CacheGiB: 10, CI: sizes,
			Environments: []kernel.Environment{{Namespace: "demo-prod", Path: "deploy/prod"}, {Namespace: "demo-staging", Path: "deploy/staging"}}},
		{Name: "code", Repository: "sf/code", Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, File: true, CacheGiB: 20, Tokens: policy.SeedTokens{Actions: "code-actions"}},
		{Name: "docs", Repository: "sf/docs", Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, File: true},
		{Name: "fresh", Repository: "o/fresh", Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder, File: true},
		{Name: "gone", Repository: "o/gone", Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder, GitToken: "g"},
	}}
	got, err := factoryd.CIReposOf(f, l)(context.Background())
	want := []factoryd.CIRepo{
		{Repo: kernel.Repo{Owner: "demo", Name: "demo"}, Token: "projects-tok", Project: "demo", AgentCache: "cache-agent-demo", CacheGiB: 10, Staging: "demo-staging", CI: sizes},
		{Repo: kernel.Repo{Owner: "sf", Name: "code"}, Token: "code-tok", AgentCache: "cache-agent-code", CacheGiB: 20},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("repos %+v, %v; want %+v", got, err, want)
	}
	if _, err := factoryd.CIReposOf(f, projectList{err: errors.New("store down")})(context.Background()); err == nil || err.Error() != "store down" {
		t.Fatalf("a failed read: %v", err)
	}
}
