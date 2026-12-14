package gates_test

import (
	"cmp"

	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g2Pods gives the rig's runner a Kubernetes API whose pods run as scripted.
func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func g2Pods(t *testing.T, r *rig) *g2Cluster {
	t.Helper()
	c := g2NewCluster(t)
	runner, err := factoryd.NewRunner(r.cfg, r.pg, c.kube, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, r.gateway.supervisor())
	if err != nil {
		t.Fatal(err)
	}
	r.runner = runner
	return c
}

// g2ReproLine is a worker's report of its command's run, as a log line.
func g2ReproLine(exit int, output string) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "repro", Repro: &harness.Repro{Exit: exit, Output: output}})
	return string(b) + "\n"
}

func g2Reproduction(t *testing.T, r *rig) (factoryd.ReproResult, error) {
	t.Helper()
	return run[factoryd.ReproResult](t, r, factoryd.ActivityGateReproduction, r.task, r.pr, r.head)
}

func TestACardWithoutAReproductionCommandRunsNothing(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	res, err := g2Reproduction(t, r)
	if err != nil || res != (factoryd.ReproResult{}) || len(c.created()) != 0 {
		t.Fatalf("result = %+v, %v, pods %v", res, err, c.created())
	}
	step := r.timelineStep("gate_reproduction")
	if step["skipped"] != "no reproduction command" || step["pr"] != float64(r.pr) || step["commit"] != r.head {
		t.Fatalf("step = %v", step)
	}
}

func g2ReproCard(r *rig, command string) {
	r.card(func(task *kernel.Task) { task.ReproCommand = command })
}

func TestTheReproductionRunsItsCommandAtTheBaseThenTheHeadInASandbox(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	const command = "go test ./internal/x -run TestY"
	g2ReproCard(r, command)
	c.script(g2Runs(g2ReproLine(2, "--- FAIL: TestY at the base")), g2Runs("agent-worker: fetching\n"+g2ReproLine(1, "--- FAIL: TestY\nFAIL")))
	res, err := g2Reproduction(t, r)
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.ReproResult{Ran: true, Command: command, Exit: 1, Output: "--- FAIL: TestY\nFAIL", BaseExit: 2}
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
	for _, not := range []string{"gateway-token", "PUSH_TOKEN", "TOKEN_FILE"} {
		if strings.Contains(spec, not) {
			t.Fatalf("pod spec carries %s: %s", not, spec)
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

func TestTheReproductionTakesTheAgentsFiledCommandOfAnAlert(t *testing.T) {
	const filed = "printf 'package links\\n' > r_test.go\ngo test ./internal/links -run TestRepro"
	for _, command := range []string{"", "make repro"} {
		t.Run("issue command "+fmt.Sprint(command == ""), func(t *testing.T) {
			r := newRig(t, nil)
			c := g2Pods(t, r)
			r.card(func(task *kernel.Task) { task.Source, task.ReproCommand = factoryd.SourceAlert, command })
			if err := r.pg.SetAgentRepro(t.Context(), r.task, answers.ReproAnswer{Command: filed}); err != nil {
				t.Fatal(err)
			}
			c.script(g2Runs(g2ReproLine(2, "panic: index out of range")), g2Runs(g2ReproLine(0, "ok")))
			res, err := g2Reproduction(t, r)
			if err != nil {
				t.Fatal(err)
			}
			want := factoryd.ReproResult{Ran: true, Command: cmp.Or(command, filed), Exit: 0, Output: "ok", BaseExit: 2, ByAgent: command == ""}
			if res != want || !res.Reproduced() {
				t.Fatalf("result = %+v, want %+v", res, want)
			}
			var parsed struct {
				Containers []struct {
					Env []struct {
						Name, Value string
					}
				}
			}
			if err := json.Unmarshal(mustJSON(c.podSpec(c.created()[0])), &parsed); err != nil {
				t.Fatal(err)
			}
			if got := parsed.Containers[0].Env[1]; got.Name != "REPRO_COMMAND" || got.Value != cmp.Or(command, filed) {
				t.Fatalf("base pod REPRO_COMMAND = %+v, want %q", got, cmp.Or(command, filed))
			}
		})
	}
}

func TestTheReproductionNamesTheSandboxRuleOnItsNotARepositorySignature(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	g2ReproCard(r, "cd /tmp/x && make repro")
	sig := "fatal: not a git repository (or any of the parent directories): .git"
	c.script(g2Runs(g2ReproLine(128, sig)), g2Runs(g2ReproLine(128, sig)))
	res, err := g2Reproduction(t, r)
	if err != nil {
		t.Fatal(err)
	}
	if res.Exit != 128 || !strings.Contains(res.Output, "not a git repository") {
		t.Fatalf("result = %+v", res)
	}
	got := r.comments()
	if len(got) != 1 || !strings.Contains(got[0], "```\n"+res.Command+"\n```") ||
		!strings.Contains(got[0], `exit 128 with "not a git repository" is the sandbox's not-a-repository signature`) {
		t.Fatalf("comment does not name the sandbox rule beside the command: %s", got)
	}
	if r.timelineStep("gate_reproduction")["not_a_repository"] != true {
		t.Fatal("the timeline holds no not_a_repository")
	}
}

func TestAReproductionOnAnUnpinnedImageEscalatesWithoutAPod(t *testing.T) {
	r := newRig(t, func(tree *policy.Tree) {
		p := tree.Projects["repo"]
		p.Images = nil
		tree.Projects["repo"] = p
	})
	c := g2Pods(t, r)
	r.card(func(task *kernel.Task) { task.ReproCommand, task.Image = "go test ./x", "video" })
	want := "the sandbox cannot start at image pin, and no session can fix it: see that factory/images.yaml on main declares the image and that its build lands, so the factory pins it, " +
		"then answer to run the reproduction again, or close the card.\nimage video of project repo has no pin in force: no sandbox runs on it until the factory pins it"
	res, err := g2Reproduction(t, r)
	if err != nil || res != (factoryd.ReproResult{Escalate: want}) || len(c.created()) != 0 {
		t.Fatalf("result = %+v, %v, pods %d; want the start escalation and no pod", res, err, len(c.created()))
	}
}
