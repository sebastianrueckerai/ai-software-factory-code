package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// kubeAt is the production client against srv, its token a stub.
func kubeAt(t *testing.T, srv *httptest.Server) *kube.InClusterKube {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldDir := kube.SaDirForTest(dir)
	t.Cleanup(func() { kube.SaDirForTest(oldDir) })
	return &kube.InClusterKube{Host: srv.URL, HTTP: srv.Client()}
}

// inspectAPI is the production client against a kubetest server, pointed
// there by the service address and the service-account mount.
func inspectAPI(t *testing.T) (*kubetest.Server, *kube.InClusterKube) {
	t.Helper()
	s := kubetest.New(t)
	old := kube.SaDirForTest(s.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return s, k
}

// The projects an inspection pod runs beside: acme, a customer's with its
// own gate, and the code repository's, a seed project's beside the
// factory's gate.
var (
	inspectAcme = kernel.Project{Name: "acme", Objects: policy.ObjectsFactory, Namespaces: []string{"acme-staging", "acme-prod"}}
	inspectCode = kernel.Project{Name: "ai-software-factory-code", Objects: policy.ObjectsSeed, Namespaces: []string{"factory", "platform"}}
)

const (
	inspectImage   = "reg/gate@sha256:abc"
	inspectSecret  = "reg-pull"
	inspectAcmeNS  = "factory-agents-gate-acme"
	inspectCodeNS  = "factory-agents-gate-factory"
	inspectStopped = "exit none, 0 bytes, stopped at the limit of 60 seconds\n"
)

// inspectLogs captures factoryd's log lines for the test.
func inspectLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &logs
}

// inspectBound sets how long an inspection waits for its pod's end, for a
// test whose pod never ends on its own.
func inspectBound(t *testing.T, wait time.Duration) {
	t.Helper()
	oldWait, oldPoll := inspectWait, inspectPoll
	inspectWait, inspectPoll = wait, 20*time.Millisecond
	t.Cleanup(func() { inspectWait, inspectPoll = oldWait, oldPoll })
}

type inspectResult struct {
	answer string
	err    error
}

// inspectCall runs one command for the project in the background.
func inspectCall(ctx context.Context, k InspectKube, p kernel.Project, command string) <-chan inspectResult {
	ch := make(chan inspectResult, 1)
	go func() {
		a, err := Inspect(ctx, k, p, inspectImage, inspectSecret, InspectCallerConsole, command, redact.New("s3cr3t-value").String)
		ch <- inspectResult{a, err}
	}()
	return ch
}

// One command runs in one pod beside its project's gate, and the pod is
// deleted at its end: the gate's image under bash -lc, with no token, no
// volume and nothing but the gate's address, which it reaches by name. A
// seed project's pod also gets the database through the factory's gate.
// The answer is the exit line over the log, and each call logs one line.
func TestInspectRunsOnePodAndDeletesIt(t *testing.T) {
	logs := inspectLogs(t)
	for name, tc := range map[string]struct {
		project   kernel.Project
		namespace string
		pg        bool
	}{
		"a customer project":       {inspectAcme, inspectAcmeNS, false},
		"a project of the factory": {inspectCode, inspectCodeNS, true},
	} {
		s, k := inspectAPI(t)
		ch := inspectCall(t.Context(), k, tc.project, "echo hello")
		paths := s.AwaitPods(tc.namespace, "inspect-", 1)
		if len(paths) != 1 {
			t.Fatalf("%s: no pod named inspect-* was created in %s", name, tc.namespace)
		}
		path := paths[0]
		obj, _ := s.Object(path)
		inspectPodIs(t, name, obj, tc.project.Name, tc.pg)
		s.SetLog(path, "hello\n")
		s.EndPod(path, "Succeeded", "", 0)
		got := <-ch
		if got.err != nil || got.answer != "exit 0, 6 bytes\nhello\n" {
			t.Errorf("%s: Inspect = %q, %v", name, got.answer, got.err)
		}
		if _, exists := s.Object(path); exists || !slices.ContainsFunc(s.Requests(), func(r kubetest.Request) bool {
			return r.Method == "DELETE" && r.Path == path
		}) {
			t.Errorf("%s: the pod %s was not deleted", name, path)
		}
		if want := regexp.MustCompile(`inspect: project=` + tc.project.Name + ` caller=project-agent exit=0 bytes=6 ms=\d+ sha=584a331fd6b0\n`); !want.MatchString(logs.String()) {
			t.Errorf("%s: the log lacks a line matching %q:\n%s", name, want, logs.String())
		}
	}
}

// inspectPodIs fails unless pod is the inspection pod of project.
func inspectPodIs(t *testing.T, name string, pod map[string]any, project string, pg bool) {
	t.Helper()
	b, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Metadata struct {
			Name, Namespace string
			Labels          map[string]string
		}
		Spec struct {
			RestartPolicy                 string
			RuntimeClassName              string
			AutomountServiceAccountToken  bool
			ActiveDeadlineSeconds         int
			TerminationGracePeriodSeconds int
			ServiceAccountName            string
			Volumes                       []any
			ImagePullSecrets              []struct{ Name string }
			SecurityContext               struct {
				RunAsNonRoot bool
				RunAsUser    int
			}
			Containers []struct {
				Name, Image     string
				Command         []string
				Env             []struct{ Name, Value string }
				SecurityContext struct {
					AllowPrivilegeEscalation bool
					Capabilities             struct{ Drop []string }
				}
				Resources struct{ Limits struct{ CPU, Memory string } }
			}
		}
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range p.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	want := map[string]string{"KUBECONFIG": "/etc/gate/kubeconfig", "GATE_GIT": "git://gate:9418", "GATE_NAMESPACES": "acme-staging acme-prod"}
	if project == inspectCode.Name {
		want["GATE_NAMESPACES"] = "factory platform"
	}
	if pg {
		maps.Copy(want, map[string]string{"PGHOST": "gate", "PGPORT": "6432", "PGUSER": "factory_reader", "PGDATABASE": "gateway"})
	}
	var bad []string
	has := func(ok bool, what string) {
		if !ok {
			bad = append(bad, what)
		}
	}
	s, c := p.Spec, p.Spec.Containers[0]
	has(strings.HasPrefix(p.Metadata.Name, "inspect-"), "a name with the prefix inspect-")
	has(p.Metadata.Namespace != "", "a namespace")
	has(len(p.Metadata.Labels) == 1 && p.Metadata.Labels[kube.InspectLabel] == project, "the label "+kube.InspectLabel+": "+project+" alone")
	has(s.RestartPolicy == "Never", "restartPolicy Never")
	has(s.RuntimeClassName == "gvisor", "runtimeClassName gvisor")
	has(s.AutomountServiceAccountToken == false, "no automounted token")
	has(s.ActiveDeadlineSeconds == 60 && s.TerminationGracePeriodSeconds == 5, "activeDeadlineSeconds 60 and a grace of 5 seconds")
	has(s.ServiceAccountName == "" && len(s.Volumes) == 0, "no service account and no volume")
	has(len(s.ImagePullSecrets) == 1 && s.ImagePullSecrets[0].Name == inspectSecret, "the pull secret "+inspectSecret)
	has(s.SecurityContext.RunAsNonRoot && s.SecurityContext.RunAsUser == 1000, "runAsNonRoot as 1000")
	has(len(s.Containers) == 1 && c.Name == "inspect", "one container named inspect")
	has(c.Image == inspectImage, "the gate's image")
	has(slices.Equal(c.Command, []string{"bash", "-lc", "echo hello"}), "command bash -lc echo hello")
	has(maps.Equal(env, want), "env "+strings.Join(slices.Sorted(maps.Keys(want)), ","))
	has(!c.SecurityContext.AllowPrivilegeEscalation && slices.Equal(c.SecurityContext.Capabilities.Drop, []string{"ALL"}), "no privilege escalation, every capability dropped")
	has(c.Resources.Limits.CPU == "500m" && c.Resources.Limits.Memory == "256Mi", "limits 500m CPU and 256Mi")
	if len(bad) > 0 {
		t.Errorf("%s: the pod lacks %s:\n%s", name, strings.Join(bad, ", "), b)
	}
}

// A command that runs past its minute is stopped by the pod's deadline and
// the answer names it: the kubelet's end with the log, and, when nothing
// reports an end, the wait's own stop with the last lines written so far,
// the pod deleted either way. A container that ended without its pod is
// read as an ended pod.
func TestInspectStopsALongCommand(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(s *kubetest.Server, path string)
		want string
	}{
		"the kubelet ends it": {func(s *kubetest.Server, path string) {
			s.SetLog(path, "still going\n")
			s.EndPod(path, "Failed", "DeadlineExceeded", 137)
		}, "exit 137, 12 bytes, stopped at the limit of 60 seconds\nstill going\n"},
		"nothing ends it": {func(s *kubetest.Server, path string) {
			s.SetPodStatus(path, "Running", "10.0.0.7")
		}, inspectStopped},
		"nothing ends it, with output so far": {func(s *kubetest.Server, path string) {
			s.SetLog(path, "line 1\nline 2\n")
			s.SetPodStatus(path, "Running", "10.0.0.7")
		}, "exit none, 14 bytes, stopped at the limit of 60 seconds\nline 1\nline 2\n"},
		"the kubelet is late to say the container ended": {func(s *kubetest.Server, path string) {
			s.SetLog(path, "late\n")
			s.Put(path, `{"status":{"phase":"Running","containerStatuses":[{"name":"inspect","state":{"terminated":{"exitCode":137,"reason":"Error"}}}]}}`)
		}, "exit 137, 5 bytes\nlate\n"},
	} {
		inspectBound(t, 300*time.Millisecond)
		s, k := inspectAPI(t)
		ch := inspectCall(t.Context(), k, inspectAcme, "sleep 1000")
		paths := s.AwaitPods(inspectAcmeNS, "inspect-", 1)
		if len(paths) != 1 {
			t.Fatalf("%s: no pod was created", name)
		}
		tc.end(s, paths[0])
		got := <-ch
		if got.err != nil || got.answer != tc.want {
			t.Errorf("%s: Inspect = %q, %v, want %q", name, got.answer, got.err, tc.want)
		}
		if _, exists := s.Object(paths[0]); exists {
			t.Errorf("%s: the pod %s was not deleted", name, paths[0])
		}
	}
}

// A pod that never ran is not a slow command. The wait's answer names what
// held it, as the cluster said it, with the action that fits, and reads no
// log: no node took the pod, its image did not pull, or anything else.
func TestInspectNamesAPodThatNeverStarted(t *testing.T) {
	s, k := inspectAPI(t)
	inspectBound(t, time.Second)
	for name, tc := range map[string]struct{ status, want string }{
		"no node takes the pod": {
			`{"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes are available: 2 Insufficient cpu, 1 node(s) had untolerated taint {key: node-role.kubernetes.io/control-plane}."}]}}`,
			"exit none, 0 bytes, the pod was not scheduled in 1 second, so the command never ran: 0/3 nodes are available: 2 Insufficient cpu, " +
				"1 node(s) had untolerated taint {key: node-role.kubernetes.io/control-plane}. Try again later, or ask a human if no node takes the pod.\n",
		},
		"the image does not pull": {
			`{"status":{"phase":"Pending","containerStatuses":[{"name":"inspect","state":{"waiting":{"reason":"ImagePullBackOff","message":"Back-off pulling image \"reg/gate@sha256:abc\""}}}]}}`,
			"exit none, 0 bytes, the pod's image did not pull in 1 second, so the command never ran: Back-off pulling image \"reg/gate@sha256:abc\". " +
				"A human must repair the image or its pull secret: the same command fails until then.\n",
		},
		"the container is still being made": {
			`{"status":{"phase":"Pending","containerStatuses":[{"name":"inspect","state":{"waiting":{"reason":"ContainerCreating","message":"running the sandbox"}}}]}}`,
			"exit none, 0 bytes, the pod did not start in 1 second, so the command never ran: ContainerCreating: running the sandbox. Ask a human if it stays so.\n",
		},
		"the cluster says nothing": {"", "exit none, 0 bytes, the pod did not start in 1 second, so the command never ran: the cluster gave no reason. Ask a human if it stays so.\n"},
	} {
		before := len(s.AwaitPods(inspectAcmeNS, "inspect-", 0))
		ch := inspectCall(t.Context(), k, inspectAcme, "kubectl get pods")
		paths := s.AwaitPods(inspectAcmeNS, "inspect-", before+1)
		if len(paths) != before+1 {
			t.Fatalf("%s: no pod was created", name)
		}
		path := paths[before]
		if tc.status != "" {
			s.Put(path, tc.status)
		}
		got := <-ch
		if got.err != nil || got.answer != tc.want {
			t.Errorf("%s: Inspect = %q, %v, want %q", name, got.answer, got.err, tc.want)
		}
		if _, exists := s.Object(path); exists {
			t.Errorf("%s: the pod %s was not deleted", name, path)
		}
	}
}

// An answer is cut at the check-in's cap with a last line that says so,
// over the exit line's count of the whole log.
func TestInspectCutsLongOutput(t *testing.T) {
	s, k := inspectAPI(t)
	ch := inspectCall(t.Context(), k, inspectAcme, "cat big")
	paths := s.AwaitPods(inspectAcmeNS, "inspect-", 1)
	if len(paths) != 1 {
		t.Fatal("no pod was created")
	}
	s.SetLog(paths[0], strings.Repeat("x", 40000))
	s.EndPod(paths[0], "Succeeded", "", 0)
	got := <-ch
	want := "exit 0, 40000 bytes\n" + strings.Repeat("x", 32768) + "\n[output cut at 32768 of 40000 bytes: make the command print less]"
	if got.err != nil || got.answer != want {
		t.Errorf("Inspect = %d bytes, %v, want %d bytes ending %q", len(got.answer), got.err, len(want), want[len(want)-60:])
	}
}

// Two commands of a project run at once and a third is refused by name
// while they do; another project's are not counted, and once they end the
// next is admitted again.
func TestInspectRefusesAThirdCommand(t *testing.T) {
	logs := inspectLogs(t)
	inspectBound(t, 10*time.Second)
	s, k := inspectAPI(t)
	// a blank command is refused before it takes a place or makes a pod
	if _, err := Inspect(t.Context(), k, inspectAcme, inspectImage, inspectSecret, InspectCallerArchitect, "  ", nil); err == nil || err.Error() != "the command must hold 1 to 8192 bytes" {
		t.Errorf("a blank command: %v, want the refusal word for word", err)
	} else if len(s.AwaitPods(inspectAcmeNS, "inspect-", 0)) != 0 {
		t.Errorf("a blank command created %v", s.AwaitPods(inspectAcmeNS, "inspect-", 0))
	}
	first := inspectCall(t.Context(), k, inspectAcme, "sleep 1000")
	second := inspectCall(t.Context(), k, inspectAcme, "sleep 1001")
	paths := s.AwaitPods(inspectAcmeNS, "inspect-", 2)
	if len(paths) != 2 || paths[0] == paths[1] {
		t.Fatalf("two pods in %s, got %v", inspectAcmeNS, paths)
	}
	if _, err := Inspect(t.Context(), k, inspectAcme, inspectImage, inspectSecret, InspectCallerArchitect, "sleep 1002", redact.New().String); err == nil || err.Error() != "two inspect commands of this project run: wait for one to end" {
		t.Errorf("a third command: %v, want the refusal word for word", err)
	}
	if _, running := s.Object(paths[0]); !running {
		t.Errorf("the refusal ended a running pod")
	}
	if want := regexp.MustCompile(`inspect: project=acme caller=architect exit=refused bytes=0 ms=\d+ sha=67c6a6ff8127\n`); !want.MatchString(logs.String()) {
		t.Errorf("the log lacks %q:\n%s", want, logs.String())
	}
	other := inspectCall(t.Context(), k, inspectCode, "true")
	if p := s.AwaitPods(inspectCodeNS, "inspect-", 1); len(p) != 1 {
		t.Fatalf("another project's command created no pod in %s", inspectCodeNS)
	} else {
		s.EndPod(p[0], "Succeeded", "", 0)
	}
	if got := <-other; got.err != nil || got.answer != "exit 0, 0 bytes\n" {
		t.Errorf("another project's command: %q, %v", got.answer, got.err)
	}
	for _, path := range paths {
		s.EndPod(path, "Succeeded", "", 0)
	}
	for i, ch := range []<-chan inspectResult{first, second} {
		if got := <-ch; got.err != nil || got.answer != "exit 0, 0 bytes\n" {
			t.Errorf("command %d: %q, %v", i+1, got.answer, got.err)
		}
	}
	third := inspectCall(t.Context(), k, inspectAcme, "sleep 1002")
	if p := s.AwaitPods(inspectAcmeNS, "inspect-", 3); len(p) != 3 {
		t.Fatalf("after both ended a third command created no pod: %v", p)
	} else {
		s.EndPod(p[2], "Succeeded", "", 0)
	}
	if got := <-third; got.err != nil || got.answer != "exit 0, 0 bytes\n" {
		t.Errorf("after both ended: %q, %v", got.answer, got.err)
	}
}

// The log is scrubbed before the agent reads it: a configured secret and
// a bearer credential are masked, and the exit line counts what is shown.
func TestInspectScrubsKnownSecrets(t *testing.T) {
	s, k := inspectAPI(t)
	ch := inspectCall(t.Context(), k, inspectAcme, "env")
	paths := s.AwaitPods(inspectAcmeNS, "inspect-", 1)
	if len(paths) != 1 {
		t.Fatal("no pod was created")
	}
	s.SetLog(paths[0], "token s3cr3t-value\nAuthorization: Bearer abcdefghijklmnop\n")
	s.EndPod(paths[0], "Succeeded", "", 0)
	got := <-ch
	if want := "exit 0, 50 bytes\ntoken [redacted]\nAuthorization: Bearer [redacted]\n"; got.err != nil || got.answer != want {
		t.Errorf("Inspect = %q, %v, want %q", got.answer, got.err, want)
	}
}
