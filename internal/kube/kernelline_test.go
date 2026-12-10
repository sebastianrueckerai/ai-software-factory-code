package kube_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The Talos memory guard's kill names the pod of its cgroup, by a UUID or
// a static pod's 32 hex digits.
func TestAGuardKillNamesThePodOfItsCgroup(t *testing.T) {
	at := time.Date(2026, 11, 23, 14, 2, 0, 0, time.UTC)
	for _, c := range []struct{ cgroup, uid string }{
		{"/sys/fs/cgroup/kubepods/burstable/pod91adbc7d-6406-4a24-ac91-c1979b028d36", "91adbc7d-6406-4a24-ac91-c1979b028d36"},
		{"/sys/fs/cgroup/kubepods/burstable/pod95b8e1d73a17b344fb5a65306746a377", "95b8e1d73a17b344fb5a65306746a377"},
		{"/sys/fs/cgroup/system.slice/kubelet.service", ""},
	} {
		body := `[talos] Sending SIGKILL to cgroup {"component": "controller-runtime", "controller": "runtime.OOMController", "cgroup": "` + c.cgroup + `"}`
		k, ok := factoryd.ParseKernelLine(body, "sf-2", 7, at)
		want := factoryd.KernelKill{Source: "guard", Node: "sf-2", PodUID: c.uid, At: at, Seq: 7}
		if !ok || k != want {
			t.Errorf("%s: %+v, %v; want %+v", c.cgroup, k, ok, want)
		}
	}
	if k, ok := factoryd.ParseKernelLine(`[talos] Sending SIGKILL to cgroup {}`, "sf-2", 8, at); !ok || k.Source != "guard" || k.PodUID != "" {
		t.Errorf("a guard kill without its cgroup: %+v, %v", k, ok)
	}
}

// The kernel's OOM kill names its constraint and the pod of its task's
// memory cgroup; a line that is no kill is not read as one.
func TestAKernelKillNamesItsConstraintAndPod(t *testing.T) {
	const uid = "0f1e2d3c-4b5a-6978-8091-a2b3c4d5e6f7"
	for _, c := range []struct {
		body string
		want factoryd.KernelKill
	}{
		{"oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=/kubepods/burstable/pod" + uid + ",task_memcg=/kubepods/burstable/pod" + uid + "/c1,task=runsc-sandbox,pid=4242,uid=0",
			factoryd.KernelKill{Source: "kernel", Node: "sf-2", PodUID: uid, Constraint: "CONSTRAINT_MEMCG", Seq: 1}},
		{"oom-kill:constraint=CONSTRAINT_NONE,nodemask=(null),cpuset=/,mems_allowed=0,global_oom,task_memcg=/kubepods/burstable/pod" + uid + "/c1,task=runsc-sandbox,pid=4242,uid=0",
			factoryd.KernelKill{Source: "kernel", Node: "sf-2", PodUID: uid, Constraint: "CONSTRAINT_NONE", Seq: 1}},
		{"oom-kill:constraint=CONSTRAINT_NONE,global_oom,task_memcg=/system.slice/containerd.service,task=containerd",
			factoryd.KernelKill{Source: "kernel", Node: "sf-2", Constraint: "CONSTRAINT_NONE", Seq: 1}},
		{"oom-kill:", factoryd.KernelKill{Source: "kernel", Node: "sf-2", Seq: 1}},
	} {
		if k, ok := factoryd.ParseKernelLine(c.body, "sf-2", 1, time.Time{}); !ok || k != c.want {
			t.Errorf("%s: %+v, %v; want %+v", c.body, k, ok, c.want)
		}
	}
	if k, ok := factoryd.ParseKernelLine("eth0: renamed from tmpff297", "sf-2", 3, time.Time{}); ok || k != (factoryd.KernelKill{}) {
		t.Errorf("an unrelated line: %+v, %v", k, ok)
	}
}
