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
