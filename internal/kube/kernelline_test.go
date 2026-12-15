package kube_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// A kill line names the pod of its cgroup: the Talos memory guard's by a
// UUID or a static pod's 32 hex digits, the kernel's OOM kill with its
// constraint by its task's memory cgroup. A line that is no kill is none.
func TestAKillLineNamesItsPod(t *testing.T) {
	at := time.Date(2026, 11, 23, 14, 2, 0, 0, time.UTC)
	guard := func(cgroup string) string {
		return `[talos] Sending SIGKILL to cgroup {"component": "controller-runtime", "controller": "runtime.OOMController", "cgroup": "` + cgroup + `"}`
	}
	const uid = "0f1e2d3c-4b5a-6978-8091-a2b3c4d5e6f7"
	for _, c := range []struct {
		body string
		want kube.KernelKill
	}{
		{guard("/sys/fs/cgroup/kubepods/burstable/pod91adbc7d-6406-4a24-ac91-c1979b028d36"),
			kube.KernelKill{Source: "guard", Node: "sf-2", PodUID: "91adbc7d-6406-4a24-ac91-c1979b028d36", At: at, Seq: 7}},
		{guard("/sys/fs/cgroup/kubepods/burstable/pod95b8e1d73a17b344fb5a65306746a377"),
			kube.KernelKill{Source: "guard", Node: "sf-2", PodUID: "95b8e1d73a17b344fb5a65306746a377", At: at, Seq: 7}},
		{guard("/sys/fs/cgroup/system.slice/kubelet.service"), kube.KernelKill{Source: "guard", Node: "sf-2", At: at, Seq: 7}},
		{"oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=/kubepods/burstable/pod" + uid + ",task_memcg=/kubepods/burstable/pod" + uid + "/c1,task=runsc-sandbox,pid=4242,uid=0",
			kube.KernelKill{Source: "kernel", Node: "sf-2", PodUID: uid, Constraint: "CONSTRAINT_MEMCG", At: at, Seq: 7}},
		{"oom-kill:constraint=CONSTRAINT_NONE,nodemask=(null),cpuset=/,mems_allowed=0,global_oom,task_memcg=/kubepods/burstable/pod" + uid + "/c1,task=runsc-sandbox,pid=4242,uid=0",
			kube.KernelKill{Source: "kernel", Node: "sf-2", PodUID: uid, Constraint: "CONSTRAINT_NONE", At: at, Seq: 7}},
		{"oom-kill:constraint=CONSTRAINT_NONE,global_oom,task_memcg=/system.slice/containerd.service,task=containerd",
			kube.KernelKill{Source: "kernel", Node: "sf-2", Constraint: "CONSTRAINT_NONE", At: at, Seq: 7}},
	} {
		if k, ok := kube.ParseKernelLine(c.body, "sf-2", 7, at); !ok || k != c.want {
			t.Errorf("%s: %+v, %v; want %+v", c.body, k, ok, c.want)
		}
	}
	if k, ok := kube.ParseKernelLine("eth0: renamed from tmpff297", "sf-2", 3, at); ok || k != (kube.KernelKill{}) {
		t.Errorf("an unrelated line: %+v, %v", k, ok)
	}
}
