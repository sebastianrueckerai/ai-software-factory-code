package kube_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const gi = int64(1) << 30
const mi = int64(1) << 20

// node is a node's JSON with its allocatable quantities, Ready unless
// ready is false.
func node(storage, cpu, memory string, ready bool, extra string) string {
	r := "True"
	if !ready {
		r = "False"
	}
	return `{"spec":{` + extra + `},"status":{"allocatable":{"ephemeral-storage":"` + storage + `","cpu":"` + cpu + `","memory":"` + memory + `"},` +
		`"conditions":[{"type":"Ready","status":"` + r + `"}]}}`
}

// pod is a pod's JSON with its spec.
func pod(spec string) string { return `{"spec":{` + spec + `},"status":{"phase":"Running"}}` }

func requests(storage, cpu, memory string) string {
	return `{"resources":{"requests":{"ephemeral-storage":"` + storage + `","cpu":"` + cpu + `","memory":"` + memory + `"}}}`
}

// NodeStorage reads the schedulable nodes, those Ready and not cordoned,
// and sums onto each the pods not ended that run on it or are pinned to
// it: a pod's request is the larger of its containers' sum and its largest
// init container, plus its overhead. A pod no node holds comes back
// unplaced; a pod whose quantity does not parse fills its node.
func TestNodeStorageSumsThePodsOnEachSchedulableNode(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/a", node("100Gi", "4", "8Gi", true, `"taints":[{"key":"k","value":"v","effect":"NoSchedule"}]`))
	s.Put("/api/v1/nodes/b", node("10Gi", "2", "4Gi", true, ""))
	s.Put("/api/v1/nodes/cordoned", node("10Gi", "2", "4Gi", true, `"unschedulable":true`))
	s.Put("/api/v1/nodes/down", node("10Gi", "2", "4Gi", false, ""))
	s.Put("/api/v1/namespaces/ns/pods/p1", pod(`"nodeName":"a","containers":[`+requests("1Gi", "500m", "1Gi")+`,`+requests("", "0.25", "512Mi")+`],`+
		`"initContainers":[`+requests("", "2", "256Mi")+`],"overhead":{"cpu":"100m","memory":"64Mi"}`))
	s.Put("/api/v1/namespaces/ns/pods/p2", pod(`"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[`+
		`{"matchFields":[{"key":"metadata.name","operator":"In","values":["a"]}]}]}}},"containers":[`+requests("2e9", "1", "1G")+`]`))
	s.Put("/api/v1/namespaces/ns/pods/p3", pod(`"containers":[`+requests("", "0.0001", "129e6")+`]`))
	s.Put("/api/v1/namespaces/ns/pods/p4", pod(`"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[`+
		`{"matchFields":[{"key":"metadata.name","operator":"NotIn","values":["a"]}]}]}}},"containers":[`+requests("", "1m", "")+`]`))
	s.Put("/api/v1/namespaces/ns/pods/bad", pod(`"nodeName":"b","containers":[`+requests("", "", "lots")+`]`))
	s.Put("/api/v1/namespaces/ns/pods/bad-unplaced", pod(`"containers":[`+requests("", "x", "")+`]`))
	s.Put("/api/v1/namespaces/ns/pods/elsewhere", pod(`"nodeName":"down","containers":[`+requests("1Gi", "", "")+`]`))
	s.Put("/api/v1/namespaces/ns/pods/done", `{"spec":{"nodeName":"a","containers":[`+requests("50Gi", "", "")+`]},"status":{"phase":"Succeeded"}}`)
	nodes, unplaced, err := client(t, s).NodeStorage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []kube.NodeStorage{
		{Name: "a", Allocatable: 100 * gi, Requested: gi + 2e9, AllocatableCPU: 4000, RequestedCPU: 2100 + 1000,
			AllocatableMemory: 8 * gi, RequestedMemory: gi + 512*mi + 64*mi + 1e9, Pods: []kube.PodRequest{
				{Pod: "ns/p1", Need: kube.PodNeed{Storage: gi, CPU: 2100, Memory: gi + 512*mi + 64*mi}},
				{Pod: "ns/p2", Need: kube.PodNeed{Storage: 2e9, CPU: 1000, Memory: 1e9}}},
			Taints: []kube.NodeTaint{{Key: "k", Value: "v", Effect: "NoSchedule"}}},
		{Name: "b", Allocatable: 10 * gi, Requested: 10 * gi, AllocatableCPU: 2000, RequestedCPU: 2000,
			AllocatableMemory: 4 * gi, RequestedMemory: 4 * gi, Pods: []kube.PodRequest{{Pod: "ns/bad"}}},
	}
	if !reflect.DeepEqual(nodes, want) {
		t.Errorf("nodes = %+v\nwant %+v", nodes, want)
	}
	wantUnplaced := []kube.PodRequest{{Pod: "ns/p3", Need: kube.PodNeed{CPU: 1, Memory: 129e6}}, {Pod: "ns/p4", Need: kube.PodNeed{CPU: 1}}}
	if !reflect.DeepEqual(unplaced, wantUnplaced) {
		t.Errorf("unplaced = %+v, want %+v", unplaced, wantUnplaced)
	}
}

// A sidecar, an init container that restarts always, runs beside the
// containers and beside every init container after it, so the scheduler
// adds its request to theirs. The Forgejo runner's pod on the production
// node sf-1: make-config-writeable (64Mi, 100m), then the sidecars dind
// (7Gi, 500m, 50Gi of storage) and docker-prune (384Mi, 100m), and the
// runner (64Mi, 100m), requests 64+7168+384 = 7616Mi, 100+500+100 = 700m
// and 50Gi, not dind's 7Gi alone. A pod whose sidecar of 512Mi starts
// before an init container of 1Gi requests 1024+512 = 1536Mi, more than its
// container of 256Mi beside the sidecar.
func TestNodeStorageCountsSidecarsAsTheSchedulerDoes(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/sf-1", node("100Gi", "8", "16Gi", true, ""))
	sidecar := func(r string) string { return `{"restartPolicy":"Always",` + r[1:] }
	s.Put("/api/v1/namespaces/forgejo/pods/forgejo-runner", pod(`"nodeName":"sf-1","initContainers":[`+requests("", "100m", "64Mi")+`,`+
		sidecar(requests("50Gi", "500m", "7Gi"))+`,`+sidecar(requests("", "100m", "384Mi"))+`],"containers":[`+requests("", "100m", "64Mi")+`]`))
	s.Put("/api/v1/namespaces/ns/pods/late-init", pod(`"nodeName":"sf-1","initContainers":[`+sidecar(requests("", "", "512Mi"))+`,`+
		requests("", "", "1Gi")+`],"containers":[`+requests("", "", "256Mi")+`]`))
	nodes, _, err := client(t, s).NodeStorage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []kube.PodRequest{
		{Pod: "forgejo/forgejo-runner", Need: kube.PodNeed{Storage: 50 * gi, CPU: 700, Memory: 7616 * mi}},
		{Pod: "ns/late-init", Need: kube.PodNeed{Memory: 1536 * mi}}}
	if len(nodes) != 1 || !reflect.DeepEqual(nodes[0].Pods, want) || nodes[0].RequestedMemory != (7616+1536)*mi {
		t.Fatalf("nodes = %+v\nwant the pods %+v", nodes, want)
	}
}

// The pods come in pages of 200, each asked with the last one's continue
// token, so no answer outgrows the client's read bound.
func TestNodeStorageReadsThePodsInPages(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/a", node("100Gi", "100", "100Gi", true, ""))
	for i := range 201 {
		s.Put(fmt.Sprintf("/api/v1/namespaces/ns/pods/p%03d", i), pod(`"nodeName":"a","containers":[`+requests("", "1m", "")+`]`))
	}
	nodes, _, err := client(t, s).NodeStorage(context.Background())
	if err != nil || len(nodes) != 1 || len(nodes[0].Pods) != 201 || nodes[0].RequestedCPU != 201 {
		t.Fatalf("NodeStorage = %d pods, %v", len(nodes[0].Pods), err)
	}
	reqs := s.Requests()
	if len(reqs) != 3 || reqs[2].Query.Get("continue") == "" || reqs[1].Query.Has("continue") {
		t.Fatalf("%d requests, want the nodes and two pages, the second with the token", len(reqs))
	}
}

// A pod's own requests (spec.resources) stand for its containers' in CPU
// and memory, as the scheduler counts them, and its overhead adds to them;
// ephemeral storage, which a pod cannot request, stays its containers'.
// The pod asks 1 CPU and 2Gi, its container 100m, 256Mi and 1Gi of
// storage, its overhead 64Mi: it requests 1000m, 2048+64 = 2112Mi and 1Gi.
func TestNodeStorageCountsAPodsOwnRequests(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/n", node("100Gi", "8", "16Gi", true, ""))
	s.Put("/api/v1/namespaces/ns/pods/p", pod(`"nodeName":"n","resources":{"requests":{"cpu":"1","memory":"2Gi"}},"overhead":{"memory":"64Mi"},`+
		`"containers":[`+requests("1Gi", "100m", "256Mi")+`]`))
	nodes, _, err := client(t, s).NodeStorage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []kube.PodRequest{{Pod: "ns/p", Need: kube.PodNeed{Storage: gi, CPU: 1000, Memory: 2112 * mi}}}
	if len(nodes) != 1 || !reflect.DeepEqual(nodes[0].Pods, want) {
		t.Fatalf("nodes = %+v\nwant the pods %+v", nodes, want)
	}
}

// The versions are the kubelet's own and the system's, as Talos writes it.
func TestNodesHoldTheirVersions(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/sf-1", `{"metadata":{"name":"sf-1"},"status":{"nodeInfo":{"bootID":"b1","osImage":"Talos (v1.13.2)","kubeletVersion":"v1.34.1"}}}`)
	want := []kube.NodeState{{Name: "sf-1", BootID: "b1", OS: "Talos (v1.13.2)", Kubelet: "v1.34.1"}}
	if got, err := client(t, s).Nodes(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("nodes %+v, %v; want %+v", got, err, want)
	}
}
