package kube_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

func FuzzParseKernelLine(f *testing.F) {
	const uid = "0f1e2d3c-4b5a-6978-8091-a2b3c4d5e6f7"
	f.Add(`[talos] Sending SIGKILL to cgroup {"component": "controller-runtime", "cgroup": "/sys/fs/cgroup/kubepods/burstable/pod91adbc7d-6406-4a24-ac91-c1979b028d36"}`)
	f.Add("oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),oom_memcg=/kubepods/pod" + uid + ",task_memcg=/kubepods/burstable/pod" + uid + "/c1,task=runsc-sandbox")
	f.Add("eth0: renamed from tmpff297")
	f.Fuzz(func(t *testing.T, body string) {
		at := time.Unix(1, 0)
		k, ok := kube.ParseKernelLine(body, "n", 7, at)
		if !ok {
			if k != (kube.KernelKill{}) {
				t.Fatalf("a line that is no kill gave %+v", k)
			}
			return
		}
		if (k.Source != "guard" && k.Source != "kernel") || k.Node != "n" || k.Seq != 7 || !k.At.Equal(at) || (k.PodUID != "" && !kube.KubeUID.MatchString(k.PodUID)) {
			t.Fatalf("kill %+v breaks the contract", k)
		}
	})
}
