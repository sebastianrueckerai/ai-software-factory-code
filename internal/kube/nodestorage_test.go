package kube_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	logs := captureLog(t)
	nodes, unplaced, err := client(t, s).NodeStorage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []factoryd.NodeStorage{
		{Name: "a", Allocatable: 100 * gi, Requested: gi + 2e9, AllocatableCPU: 4000, RequestedCPU: 2100 + 1000,
			AllocatableMemory: 8 * gi, RequestedMemory: gi + 512*mi + 64*mi + 1e9, Pods: []string{"ns/p1", "ns/p2"},
			Taints: []factoryd.NodeTaint{{Key: "k", Value: "v", Effect: "NoSchedule"}}},
		{Name: "b", Allocatable: 10 * gi, Requested: 10 * gi, AllocatableCPU: 2000, RequestedCPU: 2000,
			AllocatableMemory: 4 * gi, RequestedMemory: 4 * gi, Pods: []string{"ns/bad"}},
	}
	if !reflect.DeepEqual(nodes, want) {
		t.Errorf("nodes = %+v\nwant %+v", nodes, want)
	}
	wantUnplaced := []factoryd.UnplacedPod{{Pod: "ns/p3", Need: factoryd.PodNeed{CPU: 1, Memory: 129e6}}, {Pod: "ns/p4", Need: factoryd.PodNeed{CPU: 1}}}
	if !reflect.DeepEqual(unplaced, wantUnplaced) {
		t.Errorf("unplaced = %+v, want %+v", unplaced, wantUnplaced)
	}
	if q := s.Requests()[1].Query; q.Get("fieldSelector") != "status.phase!=Succeeded,status.phase!=Failed" || q.Get("limit") != "200" {
		t.Errorf("pod list query = %v", q)
	}
	for _, p := range []string{"pod ns/bad: ", "pod ns/bad-unplaced: "} {
		if !strings.Contains(logs.String(), "kube: "+p) || !strings.Contains(logs.String(), "counted as filling its node") {
			t.Errorf("log %q names no %s", logs.String(), p)
		}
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

// Quantities read as Kubernetes writes them, rounded up to whole bytes and
// millicores; a negative, unknown or too large quantity fails the read
// and names the node and the resource.
func TestNodeStorageReadsQuantitiesAsKubernetesWritesThem(t *testing.T) {
	for _, c := range []struct {
		storage, cpu, memory string
		want                 [3]int64
		err                  string
	}{
		{"1.5Gi", "0.5", "1Ki", [3]int64{1536 * mi, 500, 1024}, ""},
		{"1e9", "250m", "129e6", [3]int64{1e9, 250, 129e6}, ""},
		{"500m", "1.5m", "1k", [3]int64{1, 2, 1000}, ""},
		{"2M", "1", "1Ti", [3]int64{2e6, 1000, 1 << 40}, ""},
		{"1E", "0", "1Pi", [3]int64{1e18, 0, 1 << 50}, ""},
		{"1n", "1", "1u", [3]int64{1, 1000, 1}, ""},
		{"1G", "1", "1T", [3]int64{1e9, 1000, 1e12}, ""},
		{"1P", "1", "1Mi", [3]int64{1e15, 1000, mi}, ""},
		{"1Ei", "1", "1Gi", [3]int64{1 << 60, 1000, gi}, ""},
		{"-1Gi", "1", "1Gi", [3]int64{}, `node a ephemeral-storage: quantity "-1Gi" is not one`},
		{"lots", "1", "1Gi", [3]int64{}, `node a ephemeral-storage: quantity "lots" is not one`},
		{"9Ei", "1", "1Gi", [3]int64{}, `node a ephemeral-storage: quantity "9Ei" is too large`},
		{"1Gi", "-1", "1Gi", [3]int64{}, `node a cpu: quantity "-1" is not one`},
		{"1Gi", "99999999999999999", "1Gi", [3]int64{}, `node a cpu: quantity "99999999999999999" is out of range`},
		{"1Gi", "1", "x", [3]int64{}, `node a memory: quantity "x" is not one`},
	} {
		s := kubetest.New(t)
		s.Put("/api/v1/nodes/a", node(c.storage, c.cpu, c.memory, true, ""))
		nodes, _, err := client(t, s).NodeStorage(context.Background())
		if c.err != "" {
			if err == nil || err.Error() != c.err {
				t.Errorf("%s %s %s: %v, want %s", c.storage, c.cpu, c.memory, err, c.err)
			}
			continue
		}
		if err != nil || len(nodes) != 1 || [3]int64{nodes[0].Allocatable, nodes[0].AllocatableCPU, nodes[0].AllocatableMemory} != c.want {
			t.Errorf("%s %s %s: %+v, %v; want %v", c.storage, c.cpu, c.memory, nodes, err, c.want)
		}
	}
}

func TestNodeStorageFailsWhenAListFails(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/a", node("1Gi", "1", "1Gi", true, ""))
	k := client(t, s)
	for _, faults := range [][]kubetest.Fault{{kubetest.Status(500, "down")}, {nil, kubetest.Status(500, "down")}} {
		s.Fail(faults...)
		if nodes, unplaced, err := k.NodeStorage(context.Background()); err == nil || nodes != nil || unplaced != nil {
			t.Errorf("after %d reads: %v %v %v, want the error alone", len(faults), nodes, unplaced, err)
		}
	}
}
