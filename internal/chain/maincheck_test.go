package chain_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// mainRun is the run of ci.yml that a push to main starts.
var mainRun = forgetest.Run{WorkflowID: "ci.yml", Event: "push", TriggerEvent: "push", EventPayload: `{"ref":"refs/heads/main"}`}

// mainCheck adds run to repository full with one waiting job, name, that
// asks for main's label.
func (r *ciRig) mainCheck(full string, id int64, run forgetest.Run, name string) *forgetest.Job {
	run.Status = "waiting"
	return r.fj.AddRun(full, run,
		forgetest.Job{ID: id, Name: name, Status: "waiting", RunsOn: []string{"main-check"}, Handle: fmt.Sprintf("h-%d", id)}).Jobs[0]
}

// untar is the content of a base64 gzipped tar by path.
func untar(t *testing.T, in string) map[string]string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(in)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for tr := tar.NewReader(zr); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = string(b)
	}
}

// secretsOf are the volumes of pod that hold a secret, by the secret's name.
func secretsOf(pod map[string]any) []string {
	var out []string
	for _, v := range spec(pod)["volumes"].([]any) {
		if s, ok := v.(map[string]any)["secret"].(map[string]any); ok {
			out = append(out, s["secretName"].(string))
		}
	}
	return out
}

// The check of a push to the code repository's main gets a namespace whose
// label lets it write the Go build cache, the size of the race run, and the
// infra repository's files that it reads, at that repository's head. It
// holds no login: the runner's registration and those files are its only
// secrets, and no value of its environment is one.
func TestMainsCheckGetsTheInfraFilesAndNoLogin(t *testing.T) {
	r := newCIRig(t)
	want := map[string]string{"factory/policy.yaml": "p\n", "factory/prompts/a.md": "a\n", "k8s/platform/node-update/update.sh": "u\n",
		"k8s/platform/part-guard/guard.sh": "g\n", "scripts/guarded-check": "c\n"}
	files := map[string]string{"README.md": "x\n", "k8s/platform/forgejo/helmrelease.yaml": "f\n", "scripts/seed-secrets.sh": "s\n"}
	for name, body := range want {
		files[name] = body
	}
	head := r.fj.Commit(ciInfra, "main", "files", files)
	r.mainCheck(ciCode, 1, mainRun, "check")
	r.cfg.PriorityClass, r.cfg.MainPriority = "factory-ci", "factory-ci-main"
	r.run(func() {
		if got := spec(r.pod(1))["priorityClassName"]; got != "factory-ci-main" {
			t.Errorf("the pod of main's check has the priority class %v", got)
		}
		sameJSON(t, "namespace labels", r.namespace(1)["metadata"].(map[string]any)["labels"],
			`{"factory.ai/task":"ci-1","factory.ai/ci":"true","factory.ai/ci-main":"true","pod-security.kubernetes.io/enforce":"restricted","factory.ai/ci-handle":"h-1"}`)
		data := r.secretData(ns(1), "infra-files")
		if data["commit"] != head {
			t.Errorf("the files are of commit %q, want main's head %q", data["commit"], head)
		}
		if got := untar(t, data["files"]); !reflect.DeepEqual(got, want) {
			t.Errorf("the pod gets the files %v, want %v", got, want)
		}
		pod := r.pod(1)
		if got := secretsOf(pod); !slices.Equal(got, []string{ciRegSecret, "infra-files"}) {
			t.Errorf("the pod mounts the secrets %v", got)
		}
		if spec(pod)["runtimeClassName"] != "gvisor" || spec(pod)["automountServiceAccountToken"] != false {
			t.Errorf("runtime class %v, service account token %v", spec(pod)["runtimeClassName"], spec(pod)["automountServiceAccountToken"])
		}
		for _, e := range container(pod)["env"].([]any) {
			if e := e.(map[string]any); e["valueFrom"] != nil && e["name"] != "RUNNER_UUID" {
				t.Errorf("the variable %v comes from a secret", e["name"])
			}
		}
		if !slices.ContainsFunc(container(pod)["volumeMounts"].([]any), func(m any) bool {
			return reflect.DeepEqual(m, map[string]any{"name": "infra-files", "mountPath": "/var/run/infra-files", "readOnly": true})
		}) {
			t.Errorf("the files are not mounted read-only: %v", container(pod)["volumeMounts"])
		}
		sameJSON(t, "resources", container(pod)["resources"], `{"requests":{"cpu":"2","memory":"5Gi","ephemeral-storage":"10Gi"},"limits":{"cpu":"4","memory":"7Gi"}}`)
		sameJSON(t, "quota", r.object("/api/v1/namespaces/" + ns(1) + "/resourcequotas/ci")["spec"],
			`{"hard":{"pods":"1","requests.cpu":"4","requests.memory":"7Gi","limits.cpu":"4","limits.memory":"7Gi"}}`)
		sameJSON(t, "limit range", r.object("/api/v1/namespaces/" + ns(1) + "/limitranges/ci")["spec"],
			`{"limits":[{"type":"Container","default":{"cpu":"4","memory":"7Gi"},"defaultRequest":{"cpu":"1","memory":"1Gi"},"max":{"cpu":"4","memory":"7Gi"}}]}`)
		sameJSON(t, "egress", r.egressOf(1), codeEgress(true))
	})
}

// A workflow of any branch can name main's label. A job that is not the
// check of ci.yml, or whose run no push to the code repository's main
// started, gets what a pull request's job gets.
func TestAnotherJobThatNamesMainsLabelGetsAPullRequestsPod(t *testing.T) {
	for name, tc := range map[string]struct {
		full, job string
		change    func(run *forgetest.Run)
	}{
		"a pull request":             {ciCode, "check", func(run *forgetest.Run) { run.Event, run.TriggerEvent = "pull_request", "pull_request" }},
		"a push to another branch":   {ciCode, "check", func(run *forgetest.Run) { run.EventPayload = `{"ref":"refs/heads/main2"}` }},
		"a push of a tag main":       {ciCode, "check", func(run *forgetest.Run) { run.EventPayload = `{"ref":"refs/tags/main"}` }},
		"a run by hand on main":      {ciCode, "check", func(run *forgetest.Run) { run.Event, run.TriggerEvent = "", "workflow_dispatch" }},
		"a scheduled run on main":    {ciCode, "check", func(run *forgetest.Run) { run.TriggerEvent = "schedule" }},
		"a run with no payload":      {ciCode, "check", func(run *forgetest.Run) { run.EventPayload = "" }},
		"another workflow of main":   {ciCode, "check", func(run *forgetest.Run) { run.WorkflowID = "other.yml" }},
		"another job of ci.yml":      {ciCode, "image", func(*forgetest.Run) {}},
		"a push to a project's main": {demo, "check", func(*forgetest.Run) {}},
	} {
		t.Run(name, func(t *testing.T) {
			r := demoRig(t)
			r.setRepos(codeCIRepo(0, nil), demoRepo)
			run := mainRun
			tc.change(&run)
			r.mainCheck(tc.full, 1, run, tc.job)
			r.jobIn(tc.full, forgetest.Job{ID: 2, Name: tc.job, Status: "waiting", RunsOn: []string{"pr-untrusted"}, Handle: "h-2"})
			r.cfg.PriorityClass, r.cfg.MainPriority = "factory-ci", "factory-ci-main"
			r.run(func() {
				if got := spec(r.pod(1))["priorityClassName"]; got != "factory-ci" {
					t.Errorf("the pod has the priority class %v", got)
				}
				same := func(what string, got, want any) {
					t.Helper()
					b, err := json.Marshal(want)
					if err != nil {
						t.Fatal(err)
					}
					sameJSON(t, what, got, strings.NewReplacer("ci-2", "ci-1", "h-2", "h-1", "pr-untrusted:host", "main-check:host").Replace(string(b)))
				}
				same("namespace labels", r.namespace(1)["metadata"].(map[string]any)["labels"], r.namespace(2)["metadata"].(map[string]any)["labels"])
				same("pod", spec(r.pod(1)), spec(r.pod(2)))
				same("quota", r.object("/api/v1/namespaces/" + ns(1) + "/resourcequotas/ci")["spec"], r.object("/api/v1/namespaces/" + ns(2) + "/resourcequotas/ci")["spec"])
				same("egress", r.egressOf(1), r.egressOf(2))
				if data := r.secretData(ns(1), "infra-files"); data != nil {
					t.Errorf("the namespace holds the infra repository's files at %s", data["commit"])
				}
			})
		})
	}
}

// While Forgejo does not answer the run or the infra repository's files,
// main's check waits: a pod without the files would turn main red. The wait
// raises its cause after ten minutes, as every pod that cannot be made does,
// and the job gets its pod once the reads work.
func TestMainsCheckThatCannotGetItsPodIsRaised(t *testing.T) {
	for name, tc := range map[string]struct{ path, why string }{
		"the run":         {"/api/v1/repos/sf/code/actions/runs/*", "job 1 (main-check) gets no runner pod: its run "},
		"the infra files": {"/api/v1/repos/sf/infra/branches/main", "job 1 (main-check) gets no runner pod: the infra repository's files: "},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			var x raises
			x.hook(r)
			r.fj.Commit(ciInfra, "main", "files", map[string]string{"factory/policy.yaml": "p\n"})
			r.mainCheck(ciCode, 1, mainRun, "check")
			// eleven polls, from minute 0 to minute 10, with one read each
			r.fjOut.add("GET", tc.path, 500, `{"message":"down"}`, 11)
			r.run(func() {
				r.wait(9 * time.Minute)
				if h := x.last().holds; len(h) != 0 || len(r.namespaces()) != 0 || len(r.registered()) != 0 {
					t.Fatalf("after 9 minutes: holds %+v, namespaces %v, runners %v; want none", h, r.namespaces(), r.registered())
				}
				r.poll()
				h := x.last().holds
				if len(h) != 1 || h[0].Key != "unmade" || h[0].Words != "factoryd cannot make them" ||
					!h[0].At.Equal(time.Date(2000, 1, 1, 0, 10, 0, 0, time.UTC)) || len(h[0].Lines) != 1 || !strings.HasPrefix(h[0].Lines[0], tc.why) {
					t.Fatalf("after 10 minutes: %+v, want the cause unmade with a line that begins %q", h, tc.why)
				}
				r.poll()
				if len(x.last().holds) != 0 || r.secretData(ns(1), "infra-files") == nil {
					t.Fatalf("once the reads work: holds %+v, namespaces %v", x.last().holds, r.namespaces())
				}
			})
		})
	}
}

// A job waits while the nodes cannot be read, and that raises its cause after
// ten minutes too.
func TestAJobWaitingOnAnUnreadableNodeListIsRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.kubeOut.add("GET", "/api/v1/nodes", 500, kubeStatus(500, "InternalError", "down"), -1)
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		r.wait(9 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("after 9 minutes: %+v", h)
		}
		r.poll()
		h := x.last().holds
		if len(h) != 1 || h[0].Key != "unmade" || len(h[0].Lines) != 1 ||
			!strings.HasPrefix(h[0].Lines[0], "job 1 (pr-untrusted) gets no runner pod: the nodes cannot be read: ") {
			t.Fatalf("after 10 minutes: %+v, want the cause unmade that names the nodes", h)
		}
	})
}

// Main's check behind the factory's own work is in a queue that moves by
// itself, so a human hears of it after an hour, with the action that fits a
// queue: behind a session (n1 has 8Gi, the session holds 4Gi and the check
// needs 5Gi), behind a running runner (job 1 holds 4500Mi) and behind the cap
// of live runners. A pull request's job beside it stays quiet, and the pod it
// gets ends the cause. Its first poll is minute 1, so it has waited 59 minutes
// at minute 60 and an hour at minute 61.
func TestMainsCheckBehindRunningWorkIsRaisedAfterAnHour(t *testing.T) {
	const session = "/api/v1/namespaces/factory-agents-t1/pods/worker-s1"
	var first *forgetest.Job
	runner := func(r *ciRig) { first = r.job(1, "test", "pr-untrusted") }
	ends := func(r *ciRig) { r.setJob(first, "success", 1); r.setPod(1, `{"phase":"Succeeded"}`) }
	for name, tc := range map[string]struct {
		before, free func(r *ciRig)
		why          string
	}{
		"a session": {
			func(r *ciRig) { r.putPod(session, "n1", `"containers":[`+memory("4Gi")+`]`) },
			func(r *ciRig) { r.api.Delete(session) },
			"no node has 5Gi of memory free",
		},
		"a runner": {runner, ends, "no node has 5Gi of memory free"},
		"the cap":  {func(r *ciRig) { r.cfg.MaxConcurrent = 1; runner(r) }, ends, "1 runners live, the cap"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			var x raises
			x.hook(r)
			r.node("n1", "80Gi", "8", "8Gi", "[]")
			r.setRepos(codeCIRepo(0, codeSizes))
			r.fj.Commit(ciInfra, "main", "files", map[string]string{"factory/policy.yaml": "p\n"})
			tc.before(r)
			r.run(func() {
				if name != "a session" {
					r.setPod(1, `{"phase":"Running"}`)
				}
				r.mainCheck(ciCode, 2, mainRun, "check")
				r.job(3, "test", "pr-untrusted")
				r.poll()
				r.wait(59 * time.Minute)
				if h := x.last().holds; len(h) != 0 {
					t.Fatalf("after 59 minutes: %+v", h)
				}
				r.poll()
				h := x.last().holds
				if len(h) != 1 || h[0].Key != "main-queue" || h[0].Words != "main's check or images have waited an hour behind running work" ||
					!strings.HasPrefix(h[0].Action, "give the nodes more room, or let fewer sessions run at once") ||
					!h[0].At.Equal(time.Date(2000, 1, 1, 1, 1, 0, 0, time.UTC)) || len(h[0].Lines) != 1 ||
					!strings.HasPrefix(h[0].Lines[0], "job 2 (main-check) gets no runner pod: "+tc.why+"; it has waited 1h") {
					t.Fatalf("after an hour: %+v, want main's check alone, which waits as %s", h, tc.why)
				}
				tc.free(r)
				r.wait(2 * time.Minute)
				if r.pod(2) == nil || len(x.last().holds) != 0 {
					t.Fatalf("with room: pod %t, holds %+v", r.pod(2) != nil, x.last().holds)
				}
			})
		})
	}
}

// Main's check that waits behind nothing is raised after ten minutes. A node of
// 4Gi could not hold its 5Gi even empty, so the session and the runner that run
// there are no queue for it.
func TestMainsCheckThatNoNodeCanHoldIsRaisedAfterTenMinutes(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "80Gi", "8", "4Gi", "[]")
	r.putPod("/api/v1/namespaces/factory-agents-t1/pods/worker-s1", "n1", `"containers":[`+memory("1Gi")+`]`)
	r.job(1, "test", "pr-untrusted")
	r.run(func() {
		r.setPod(1, `{"phase":"Running"}`)
		r.mainCheck(ciCode, 2, mainRun, "check")
		r.poll()
		r.wait(9 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("after 9 minutes: %+v", h)
		}
		r.poll()
		if h := x.last().holds; len(h) != 1 || h[0].Key != "main-room" || h[0].Words != "main's check or images wait for room" || h[0].Action != "" {
			t.Fatalf("after 10 minutes: %+v, want the cause main-room with the alert's own action", h)
		}
	})
}

// Main's check waits for each job of its run, so the job current that no node can
// hold raises main's cause too, behind the cap of live runners as well. The infra
// repository's check of main and a project's image hold up no merge: theirs is the
// cause of any job.
func TestEachJobOfMainsRunRaisesMainsCause(t *testing.T) {
	small := func(r *ciRig) { r.node("n1", "80Gi", "8", "512Mi", "[]") }
	for name, tc := range map[string]struct {
		nodes      func(r *ciRig)
		full       string
		run        forgetest.Run
		job, label string
		wait       time.Duration
		want       []string
	}{
		"current":             {small, ciCode, mainRun, "current", "pr-untrusted", 10 * time.Minute, []string{"main-room"}},
		"infra's check":       {small, ciInfra, configRun, "config-check", "main-config-check", 10 * time.Minute, []string{"no-room"}},
		"current at the cap":  {nil, ciCode, mainRun, "current", "pr-untrusted", time.Hour, []string{"main-queue"}},
		"infra's at the cap":  {nil, ciInfra, configRun, "config-check", "main-config-check", time.Hour, nil},
		"a project's image's": {nil, ciCode, imageRun, "project-image", "main-project-image", time.Hour, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			var x raises
			x.hook(r)
			if tc.nodes != nil {
				tc.nodes(r)
			} else {
				r.cfg.MaxConcurrent = 1
				r.job(1, "test", "pr-untrusted")
			}
			r.run(func() {
				if tc.nodes == nil {
					r.setPod(1, `{"phase":"Running"}`)
				}
				r.waits(tc.full, 2, tc.run, tc.job, tc.label)
				r.poll()
				r.wait(tc.wait)
				var got []string
				for _, h := range x.last().holds {
					got = append(got, h.Key)
				}
				if !slices.Equal(got, tc.want) {
					t.Fatalf("causes %v, want %v", got, tc.want)
				}
			})
		})
	}
}

// The two bounds are two causes, and one stands at a time. The check waits from
// minute 1 behind a session, which at minute 61 is an hour. Then a platform pod
// takes the session's place: nothing of the factory's runs, and ten minutes
// after minute 61, the last poll that saw the queue, the other cause stands in
// its stead.
func TestMainsCheckWhoseQueueEndsWithoutRoomChangesItsCause(t *testing.T) {
	const session = "/api/v1/namespaces/factory-agents-t1/pods/worker-s1"
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "80Gi", "8", "8Gi", "[]")
	r.putPod(session, "n1", `"containers":[`+memory("4Gi")+`]`)
	keys := func() (out []string) {
		for _, h := range x.last().holds {
			out = append(out, h.Key)
		}
		return out
	}
	r.run(func() {
		r.mainCheck(ciCode, 2, mainRun, "check")
		r.poll()
		r.wait(60 * time.Minute)
		if got := keys(); !slices.Equal(got, []string{"main-queue"}) {
			t.Fatalf("after an hour behind the session: %v", got)
		}
		r.api.Delete(session)
		r.putPod("/api/v1/namespaces/other/pods/db", "n1", `"containers":[`+memory("4Gi")+`]`)
		r.wait(9 * time.Minute)
		if got := keys(); !slices.Equal(got, []string{"main-queue"}) {
			t.Fatalf("9 minutes after the queue ended: %v", got)
		}
		r.poll()
		if got := keys(); !slices.Equal(got, []string{"main-room"}) {
			t.Fatalf("10 minutes after the queue ended: %v", got)
		}
	})
}

// Every merge waits for main's check, so it takes room before a card that
// began to wait before it. Node n1 has 12Gi with a session pod of 5Gi on it.
// A card that waits since an hour before needs 8Gi, which n1 holds once the
// session ends. Main's check needs 5Gi of the 7Gi free, which would leave the
// card 7Gi, and it gets its pod at once. The session's pod stays.
func TestMainsCheckTakesRoomBeforeAWaitingCard(t *testing.T) {
	r := newCIRig(t)
	r.node("n1", "80Gi", "8", "12Gi", "[]")
	r.fj.Commit(ciInfra, "main", "files", map[string]string{"factory/policy.yaml": "p\n"})
	session := "/api/v1/namespaces/factory-agents-t1/pods/worker-s1"
	r.api.Put(session, `{"metadata":{"namespace":"factory-agents-t1","name":"worker-s1"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"memory":"5Gi"}}}]},"status":{"phase":"Running"}}`)
	since := time.Date(1999, 12, 31, 23, 0, 0, 0, time.UTC)
	r.placer = func(p *factoryd.Placer) {
		p.Need = func(string) kube.PodNeed { return kube.PodNeed{Memory: 8 << 30} }
		p.Namespace = func(id string) string { return "factory-agents-" + id }
		p.Cards = func(context.Context) ([]kernel.Task, error) {
			return []kernel.Task{{ID: "w", Track: "direct", QueueSince: &since}}, nil
		}
	}
	r.mainCheck(ciCode, 1, mainRun, "check")
	r.run(func() {
		if got := r.pinned(1); got != "n1" {
			t.Fatalf("main's check is pinned to %q, want n1", got)
		}
		if r.object(session) == nil {
			t.Fatal("the running session's pod is gone")
		}
	})
}

// Main's run begins with the job current, whose pod is an ordinary one. It takes
// room before a card that waits, as main's check does. The same job of a pull
// request waits behind the card.
func TestTheFirstJobOfMainsRunTakesRoomBeforeAWaitingCard(t *testing.T) {
	for name, tc := range map[string]struct {
		run  forgetest.Run
		node string
	}{
		"a push to main": {mainRun, "n1"},
		"a pull request": {forgetest.Run{WorkflowID: "pr.yml", Event: "pull_request", TriggerEvent: "pull_request"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			r.setRepos(codeCIRepo(0, &policy.CIConfig{Jobs: map[string]policy.CIJob{"current": {Memory: "5Gi", CPU: "1"}}}))
			r.node("n1", "80Gi", "8", "12Gi", "[]")
			r.api.Put("/api/v1/namespaces/factory-agents-t1/pods/worker-s1", `{"metadata":{"namespace":"factory-agents-t1","name":"worker-s1"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"memory":"5Gi"}}}]},"status":{"phase":"Running"}}`)
			since := time.Date(1999, 12, 31, 23, 0, 0, 0, time.UTC)
			r.placer = func(p *factoryd.Placer) {
				p.Need = func(string) kube.PodNeed { return kube.PodNeed{Memory: 8 << 30} }
				p.Namespace = func(id string) string { return "factory-agents-" + id }
				p.Cards = func(context.Context) ([]kernel.Task, error) {
					return []kernel.Task{{ID: "w", Track: "direct", QueueSince: &since}}, nil
				}
			}
			r.waits(ciCode, 1, tc.run, "current", "pr-untrusted")
			r.run(func() {
				got := ""
				if r.pod(1) != nil {
					got = r.pinned(1)
				}
				if got != tc.node {
					t.Errorf("the pod's node is %q, want %q", got, tc.node)
				}
			})
		})
	}
}
