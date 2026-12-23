package gates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

func g2Pods(t *testing.T, r *rig) *podCluster {
	t.Helper()
	c := newPodCluster(t)
	runner, err := factoryd.NewRunner(r.cfg, r.pg, c.kube, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, r.gateway.supervisor())
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(runner.WaitRungs)
	r.runner = runner
	return c
}

// g2ReproLine is a worker's report of its command's run, as a log line.
func g2ReproLine(exit int, output string) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "repro", Repro: &harness.Repro{Exit: exit, Output: output}})
	return string(b) + "\n"
}

func g2Reproduction(t *testing.T, r *rig) (gateresults.ReproResult, error) {
	t.Helper()
	return run[gateresults.ReproResult](t, r, stepnames.ActivityGateReproduction, r.task, r.pr, r.head)
}

func g2ReproCard(r *rig, command string) {
	r.card(func(task *kernel.Task) { task.ReproCommand = command })
}

func TestTheReproductionRunsItsCommandAtTheBaseThenTheHeadInASandbox(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	const command = "go test ./internal/x -run TestY"
	g2ReproCard(r, command)
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns("agent-worker: fetching\n"+g2ReproLine(1, "--- FAIL: TestY\nFAIL")))
	res, err := g2Reproduction(t, r)
	if err != nil {
		t.Fatal(err)
	}
	want := gateresults.ReproResult{Ran: true, Command: command, Exit: 1, Output: "--- FAIL: TestY\nFAIL", BaseExit: 2}
	if res != want {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
	pods := c.created()
	if len(pods) != 2 {
		t.Fatalf("pods = %v, want the base's and the head's", pods)
	}
	baseSpec, _ := json.Marshal(c.podSpec(pods[0]))
	if !strings.Contains(string(baseSpec), `{"name":"CHECKOUT_SHA","value":"`+r.base+`"}`) {
		t.Fatalf("base pod spec lacks CHECKOUT_SHA %s: %s", r.base, baseSpec)
	}
	if !strings.HasPrefix(pods[1], "repro-") {
		t.Fatalf("pod name = %s", pods[1])
	}
	raw, _ := json.Marshal(c.podSpec(pods[1]))
	spec := string(raw)
	for _, want := range []string{`"runtimeClassName":"gvisor"`,
		`{"name":"MODE","value":"repro"}`, `{"name":"PR_REF","value":"refs/pull/` + fmt.Sprint(r.pr) + `/head"}`, `{"name":"REPO_SHA","value":"` + r.head + `"}`,
		`{"name":"REPRO_COMMAND","value":"` + command + `"}`, `{"name":"REPRO_TIMEOUT","value":"600"}`,
		`"REPO_URL","value":"http://forgejo-http.forgejo.svc.cluster.local:3000/sf/repo.git"`} {
		if !strings.Contains(spec, want) {
			t.Fatalf("pod spec lacks %s: %s", want, spec)
		}
	}
	if got := c.labels["/api/v1/namespaces/factory-agents-t1/pods/"+pods[1]]; !strings.Contains(got, `"app.kubernetes.io/name":"opencode-worker"`) {
		t.Fatalf("pod labels = %s", got)
	}
	// neither pod holds a push credential or a project cache another card's command could read
	for _, pod := range []string{string(baseSpec), spec} {
		for _, not := range []string{"gateway-token", "PUSH_TOKEN", "TOKEN_FILE", "persistentVolumeClaim", kube.CacheClass, "cache-agent-"} {
			if strings.Contains(pod, not) {
				t.Fatalf("pod spec carries %s: %s", not, pod)
			}
		}
	}
	// the read token is the fetch init container's alone: the container that runs the agent-written command has none
	var parsed struct {
		InitContainers, Containers []struct {
			Name string
			Env  []struct{ Name string }
		}
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	envOf := func(cs []struct {
		Name string
		Env  []struct{ Name string }
	}) string {
		var out []string
		for _, c := range cs {
			var names []string
			for _, e := range c.Env {
				names = append(names, e.Name)
			}
			out = append(out, c.Name+": "+strings.Join(names, " "))
		}
		return strings.Join(out, "; ")
	}
	if got := envOf(parsed.InitContainers); got != "harness: ; fetch: MODE REPO_URL REPO_TOKEN PR_REF REPO_SHA" {
		t.Fatalf("init containers = %s", got)
	}
	if got := envOf(parsed.Containers); got != "worker: MODE REPRO_COMMAND TASK_ID REPRO_TIMEOUT GOPATH GOMODCACHE GOCACHE npm_config_cache PATH GATEWAY_URL EGRESS_CANARY EGRESS_DIRECT_IP GOFLAGS GOMEMLIMIT" {
		t.Fatalf("containers = %s", got)
	}
	var mints []string
	for _, rq := range r.fj.Requests() {
		if strings.Contains(rq.Path, "/tokens") {
			mints = append(mints, rq.Method+" "+rq.Path+" "+string(rq.Body))
		}
	}
	joined := strings.Join(mints, "\n")
	if !strings.Contains(joined, "task-t1-base") || !strings.Contains(joined, "read:repository") || strings.Contains(joined, "write:repository") {
		t.Fatalf("token requests = %s", joined)
	}
	if left := r.fj.Tokens(r.fj.BotUser); len(left) != 0 {
		t.Fatalf("tokens left %v", left)
	}
	if _, ok := c.api.Object("/api/v1/namespaces/factory-agents-t1"); ok {
		t.Fatal("the task's namespace is still there")
	}
	comments := r.comments()
	if len(comments) != 1 || !strings.Contains(comments[0], "**failed** at the head") || !strings.Contains(comments[0], "(exit 1)") || !strings.Contains(comments[0], "--- FAIL: TestY at the base") {
		t.Fatalf("comments = %q", comments)
	}
	step := r.timelineStep("gate_reproduction")
	if step["exit"] != float64(1) || step["base_exit"] != float64(2) || step["base"] != r.base {
		t.Fatalf("step = %v", step)
	}
}

// testNodes is a cluster of one node, n1, with 8 GiB of its 16 free.
type testNodes struct{}

func (testNodes) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.PodRequest, error) {
	return []kube.NodeStorage{{Name: "n1", Allocatable: 100 << 30, AllocatableCPU: 8000, AllocatableMemory: 16 << 30, RequestedMemory: 8 << 30}}, nil, nil
}

// The reproduction's pods take room as every pod the factory starts: with
// the nodes bound, each is pinned to the node the placer holds its room
// on, n1, the one node.
func TestTheReproductionsPodsTakeRoomOnTheNodes(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	r.runner.Placer = &factoryd.Placer{Kube: testNodes{}, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns(g2ReproLine(0, "ok")))
	if _, err := g2Reproduction(t, r); err != nil {
		t.Fatal(err)
	}
	pods := c.created()
	if len(pods) != 2 {
		t.Fatalf("pods = %v, want the base's and the head's", pods)
	}
	for _, pod := range pods {
		if aff, want := c.podSpec(pod)["affinity"], kube.PinnedTo("n1"); !reflect.DeepEqual(aff, want) {
			t.Fatalf("pod %s's affinity = %v, want it pinned to n1", pod, aff)
		}
	}
}
