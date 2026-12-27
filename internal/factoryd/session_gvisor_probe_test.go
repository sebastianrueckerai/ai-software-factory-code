package factoryd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The captures of three ends provoked on the live cluster under gVisor, in
// namespace cf-probe on node sf-2: busybox with a 512Mi memory limit and a
// 256Mi /tmp emptyDir.
func gvisorProbe(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "gvisor", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// gvisorKernel is sf-2's kernel lines as SigNoz holds them, read through
// ParseKernelLine; a call naming a pod gets the lines that name it.
type gvisorKernel struct{ t *testing.T }

func (k gvisorKernel) KernelLines(_ context.Context, from, to time.Time, podUID string) ([]kube.KernelKill, error) {
	var out []kube.KernelKill
	sc := bufio.NewScanner(bytes.NewReader(gvisorProbe(k.t, "kernel-lines.jsonl")))
	for seq := int64(1); sc.Scan(); seq++ {
		var row struct{ T, Body string }
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return nil, err
		}
		at, err := time.Parse("2006-01-02 15:04:05.999999999", row.T)
		if err != nil {
			return nil, err
		}
		if kill, ok := kube.ParseKernelLine(row.Body, "sf-2", seq, at); ok && strings.Contains(row.Body, podUID) && !at.Before(from) && !at.After(to) {
			out = append(out, kill)
		}
	}
	return out, sc.Err()
}

// gvisorAPI serves the captured pods, the namespace's captured events by
// the pod they name, and node sf-2 Ready; a pod in gone answers 404.
func gvisorAPI(t *testing.T, gone string) *kube.InClusterKube {
	var events struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(gvisorProbe(t, "events.json"), &events); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/cf-probe/pods/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/cf-probe/pods/")
			if name == gone {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write(gvisorProbe(t, name+".json"))
		case r.URL.Path == "/api/v1/namespaces/cf-probe/events":
			pod := strings.TrimPrefix(r.URL.Query().Get("fieldSelector"), "involvedObject.kind=Pod,involvedObject.name=")
			var named []map[string]any
			for _, e := range events.Items {
				if e["involvedObject"].(map[string]any)["name"] == pod {
					named = append(named, e)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"items": named})
		case r.URL.Path == "/api/v1/nodes":
			w.Write([]byte(`{"items":[{"metadata":{"name":"sf-2"},"status":{"nodeInfo":{"bootID":"b-sf-2"},` +
				`"conditions":[{"type":"Ready","status":"True","lastTransitionTime":"2026-11-20T09:00:00Z"}]}}]}`))
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return kubeAt(t, srv)
}

// The three live ends read as the death reader reads them. A gVisor container its memory limit stopped
// is the session's own limit, an eviction of the emptyDir is the session's own storage, and a pod deleted from outside is the platform's.
func TestTheLiveGVisorEndsClassify(t *testing.T) {
	started, ended := time.Date(2026, 11, 24, 1, 35, 11, 0, time.UTC), time.Date(2026, 11, 24, 1, 35, 30, 0, time.UTC)
	for name, tc := range map[string]struct {
		pod, uid, gone string
		want           kube.DeathRecord
		events         []string
	}{
		"memory": {pod: "probe-memory", want: kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit, KillSource: "kernel", Limit: "512Mi",
			Container: "worker", Reason: "OOMKilled", ExitCode: 128, PodUID: "9bc456d0-ef25-4148-98c5-c1285aa258f2"}},
		"tmp": {pod: "probe-tmp", want: kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleStorageLimit, Resource: "tmp", Limit: "256Mi",
			Container: "worker", Reason: "ContainerStatusUnknown", ExitCode: 137, PodUID: "05b5903d-92fc-477b-a3ef-b4681fd8341a"}},
		"deleted": {pod: "probe-deleted", uid: "d0a5f95d-830e-4fb8-a8ab-bb24c309fd72", gone: "probe-deleted",
			want:   kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleDeleted, PodUID: "d0a5f95d-830e-4fb8-a8ab-bb24c309fd72"},
			events: []string{"Scheduled", "Pulling", "Pulled", "Created", "Started", "Killing"}},
	} {
		t.Run(name, func(t *testing.T) {
			in := sessionfacts.DeathInput{Ns: "cf-probe", Pod: tc.pod, Uid: tc.uid, Node: "sf-2", Started: started, Ended: ended}
			r := DeathReader{Kube: gvisorAPI(t, tc.gone), Kernel: gvisorKernel{t}}.Read(context.Background(), in)
			got := kube.DeathRecord{Class: r.Class, Rule: r.Rule, KillSource: r.KillSource, Resource: r.Resource, Limit: r.Limit,
				Container: r.Container, Reason: r.Reason, ExitCode: r.ExitCode, PodUID: r.PodUID}
			if !reflect.DeepEqual(got, tc.want) || r.Node != "sf-2" {
				t.Fatalf("record = %+v on %q, want %+v on sf-2", got, r.Node, tc.want)
			}
			if tc.events != nil {
				var reasons []string
				for _, e := range r.Events {
					if e.Message != "" {
						t.Fatalf("event %+v keeps its message", e)
					}
					reasons = append(reasons, e.Reason)
				}
				if strings.Join(reasons, ",") != strings.Join(tc.events, ",") {
					t.Fatalf("events = %v, want %v", reasons, tc.events)
				}
			}
		})
	}
}

// gVisor reports 128 for a container whose sandbox it lost, where runc reports a kill 137. A pod that
// ended 128 with no cause yet waits for a kill line as 137 does. A container that could not start (StartError) reads the kernel once and waits for no line.
func TestASandboxKilledUnderGVisorWaitsForItsKillLine(t *testing.T) {
	for name, tc := range map[string]struct {
		reason string
		class  kube.DeathClass
		rule   kube.DeathRule
		reads  int
	}{
		"a lost sandbox":    {reason: "Error", class: kube.DeathPlatform, rule: kube.RuleGuardKill, reads: 2},
		"a container start": {reason: "StartError", class: kube.DeathUnknown, rule: kube.RuleNone, reads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			in := sessionfacts.DeathInput{Ns: "ns", Pod: "worker-s1", Boot: "b-1", Started: now.Add(-10 * time.Minute), Ended: now}
			k := deadPodKube{pod: kube.PodDiagnosis{Phase: "Failed", UID: deathUID, Node: "sf-1",
				Containers: []kube.ContainerState{{Name: "worker", State: "terminated", Reason: tc.reason, ExitCode: 128}}}}
			kernel := &scriptedKernel{kills: func(call int) []kube.KernelKill {
				if call < 2 {
					return nil
				}
				return []kube.KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: in.Ended.Add(-time.Second), Seq: 9}}
			}}
			r := DeathReader{Kube: k, Kernel: kernel, Wait: time.Hour, Poll: 100 * time.Millisecond, Margin: deathMargin}.Read(context.Background(), in)
			if r.Class != tc.class || r.Rule != tc.rule || r.ExitCode != 128 || kernel.called() != tc.reads {
				t.Fatalf("%s %s, exit %d after %d kernel reads; want %s %s after %d", r.Class, r.Rule, r.ExitCode, kernel.called(), tc.class, tc.rule, tc.reads)
			}
		})
	}
}

// deadPodKube answers one ended pod on sf-1, which is Ready, with no
// events. A read past these is one the death reader does not make.
type deadPodKube struct {
	kube.Kube
	pod kube.PodDiagnosis
}

func (k deadPodKube) PodDiagnosis(context.Context, string, string) (kube.PodDiagnosis, error) {
	return k.pod, nil
}

func (deadPodKube) NodeState(context.Context, string) (kube.NodeState, error) {
	return kube.NodeState{Name: "sf-1", BootID: "b-1", Ready: true}, nil
}

func (deadPodKube) PodEvents(context.Context, string, string) ([]kube.PodEvent, error) {
	return nil, nil
}

// gateSession is a session on a configuration of the two kinds of project:
// acme, a customer's, and the code repository, a seed project's.
func gateSession(t *testing.T) *session {
	t.Helper()
	return &session{runnerBase: &runnerBase{
		cfg: RunnerConfig{Policy: func() policy.Version {
			return policy.Version{Tree: policy.Tree{Projects: map[string]policy.ProjectConfig{
				"acme":                      {Repository: "acme/acme", Objects: policy.ObjectsFactory, Namespaces: []string{"acme-staging", "acme-prod"}},
				"ai-software-factory-code":  {Repository: "sf/ai-software-factory-code", Objects: policy.ObjectsSeed, Namespaces: []string{"factory"}},
				"ai-software-factory-infra": {Repository: "sf/ai-software-factory-infra", Objects: policy.ObjectsSeed, Namespaces: []string{"platform", "forgejo"}},
			}}}
		}},
		forgejo: &forge.Forgejo{BotUser: "factory-agent"},
	}}
}

// A session's pod knows its project's gate: its env names the gate's kubectl
// proxy and git daemon, and it carries the label the gate's policy admits it
// by. A customer project has its own gate, and the factory's own projects
// share the factory's.
func TestTheWorkerPodKnowsItsGate(t *testing.T) {
	for name, tc := range map[string]struct{ repository, gate, project, namespaces string }{
		"a customer project": {"acme/acme", "gate.factory-agents-gate-acme.svc.cluster.local", "acme", "acme-staging acme-prod"},
		"a seed project":     {"sf/ai-software-factory-code", "gate.factory-agents-gate-factory.svc.cluster.local", "ai-software-factory-code", "factory platform forgejo"},
	} {
		pod := gateSession(t).workerPodSpec(kernel.Task{ID: "t1", Repository: tc.repository},
			sessionSpec{id: "s1", step: "coding", repo: kernel.Repo{Owner: "acme", Name: "acme"}, startRef: "b3da"})
		env := map[string]string{}
		for _, e := range pod["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["env"].([]map[string]any) {
			if v, ok := e["value"].(string); ok {
				env[e["name"].(string)] = v
			}
		}
		want := map[string]string{"GATE_KUBE": "http://" + tc.gate + ":8001", "GATE_GIT": "git://" + tc.gate + ":9418", "GATE_NAMESPACES": tc.namespaces,
			"CHECK_REPORT": "/tmp/check/report.xml", "CHECK_ARTIFACTS": "/tmp/check/artifacts"}
		for k, v := range want {
			if env[k] != v {
				t.Errorf("%s: env %s = %q, want %q", name, k, env[k], v)
			}
		}
		if got := pod["metadata"].(map[string]any)["labels"].(map[string]string)[kube.ProjectLabel]; got != tc.project {
			t.Errorf("%s: label %s = %q, want the project's name %q", name, kube.ProjectLabel, got, tc.project)
		}
	}
}

// A session's sandbox reaches its own project's gate and no other: the
// egress policy of a task of acme admits the gate of factory-agents-gate-acme
// on the proxy and the daemon ports, resolves its name, and names no other
// gate.
func TestTheWorkerEgressAdmitsOnlyItsOwnGate(t *testing.T) {
	spec := gateSession(t).workerEgressSpec(nil, nil, "acme")
	var rules []string
	for _, rule := range spec["egress"].([]any) {
		b, err := json.Marshal(rule)
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, string(b))
	}
	all := strings.Join(rules, "\n")
	if gates, acme := strings.Count(all, "factory-agents-gate-"), strings.Count(all, "factory-agents-gate-acme"); gates != 2 || acme != 2 {
		t.Fatalf("%d gate namespaces named and %d of acme's, want two and two:\n%s", gates, acme, all)
	}
	var toGate, dns bool
	for _, rule := range rules {
		if !strings.Contains(rule, "factory-agents-gate-") {
			continue
		}
		if strings.Contains(rule, `"k8s:app.kubernetes.io/name":"gate"`) {
			toGate = true
			for _, want := range []string{`"k8s:io.kubernetes.pod.namespace":"factory-agents-gate-acme"`, `{"port":"8001","protocol":"TCP"}`, `{"port":"9418","protocol":"TCP"}`} {
				if !strings.Contains(rule, want) {
					t.Errorf("the rule to the gate lacks %s:\n%s", want, rule)
				}
			}
		}
		if strings.Contains(rule, `"k8s:k8s-app":"kube-dns"`) {
			dns = strings.Contains(rule, `{"matchName":"gate.factory-agents-gate-acme.svc.cluster.local"}`)
		}
	}
	if !toGate || !dns {
		t.Errorf("to the gate %t, its name on the DNS allowlist %t, want both:\n%s", toGate, dns, all)
	}
}
