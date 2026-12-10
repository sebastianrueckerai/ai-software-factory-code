package kube_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// factoryd may list nodes, not get one: NodeState lists by the node's
// name and reads its boot and its Ready condition; a node the list does
// not hold is ErrNotFound.
func TestANodesStateIsListedByItsName(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/sf-1", `{"status":{"nodeInfo":{"bootID":"b1"},"conditions":[
		{"type":"MemoryPressure","status":"False","lastTransitionTime":"2026-11-20T09:00:00Z"},
		{"type":"Ready","status":"False","lastTransitionTime":"2026-11-20T10:00:00Z"}]}}`)
	s.Put("/api/v1/nodes/sf-2", `{"status":{"nodeInfo":{"bootID":"b2"}}}`)
	k := client(t, s)
	ctx := context.Background()
	n, err := k.NodeState(ctx, "sf-1")
	if err != nil || n != (factoryd.NodeState{Name: "sf-1", BootID: "b1", Since: at("2026-11-20T10:00:00Z")}) {
		t.Fatalf("NodeState = %+v, %v", n, err)
	}
	if r := s.Requests()[0]; r.Path != "/api/v1/nodes" || r.Query.Get("fieldSelector") != "metadata.name=sf-1" {
		t.Fatalf("read %s ?%v, want the list by name", r.Path, r.Query)
	}
	if _, err := k.NodeState(ctx, "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a missing node: %v, want ErrNotFound", err)
	}
	s.Fail(kubetest.Status(403, "no"))
	if _, err := k.NodeState(ctx, "sf-1"); !errors.Is(err, factoryd.ErrForbidden) {
		t.Fatalf("a refused list: %v", err)
	}
}

func TestNodesReadsEveryNode(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/nodes/a", `{"status":{"nodeInfo":{"bootID":"ba"},"conditions":[{"type":"Ready","status":"True","lastTransitionTime":"2026-11-20T10:00:00Z"}]}}`)
	s.Put("/api/v1/nodes/b", `{"status":{"nodeInfo":{"bootID":"bb"}}}`)
	k := client(t, s)
	ns, err := k.Nodes(context.Background())
	want := []factoryd.NodeState{{Name: "a", BootID: "ba", Ready: true, Since: at("2026-11-20T10:00:00Z")}, {Name: "b", BootID: "bb"}}
	if err != nil || !reflect.DeepEqual(ns, want) {
		t.Fatalf("Nodes = %+v, %v", ns, err)
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.Nodes(context.Background()); err == nil {
		t.Fatal("a failed list answered nodes")
	}
}

// ServicePods reads the pods a selector matches with their controller's
// kind and each container's restarts, current start and last termination.
func TestServicePodsReadTheLastTermination(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/proj/pods/web-1", `{"metadata":{"labels":{"app":"web"},"uid":"u9","ownerReferences":[{"kind":"Foo","controller":false},{"kind":"Job","controller":true}]},
		"spec":{"nodeName":"sf-3"},"status":{"phase":"Running","containerStatuses":[
		{"name":"web","restartCount":2,"state":{"running":{"startedAt":"2026-11-20T10:10:00Z"}},
		 "lastState":{"terminated":{"reason":"OOMKilled","exitCode":137,"startedAt":"2026-11-20T10:00:00Z","finishedAt":"2026-11-20T10:09:00Z"}}},
		{"name":"side","state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}`)
	s.Put("/api/v1/namespaces/proj/pods/db-1", `{"metadata":{"labels":{"app":"db"}}}`)
	k := client(t, s)
	ps, err := k.ServicePods(context.Background(), "proj", "app=web")
	want := []factoryd.ServicePod{{Namespace: "proj", Name: "web-1", UID: "u9", Node: "sf-3", Phase: "Running", Owner: "Job",
		Containers: []factoryd.ServiceContainer{
			{Name: "web", Restarts: 2, LastReason: "OOMKilled", LastExitCode: 137, LastStarted: at("2026-11-20T10:00:00Z"),
				LastFinished: at("2026-11-20T10:09:00Z"), RunningSince: at("2026-11-20T10:10:00Z")},
			{Name: "side"}}}}
	if err != nil || !reflect.DeepEqual(ps, want) {
		t.Fatalf("ServicePods = %+v, %v\nwant %+v", ps, err, want)
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.ServicePods(context.Background(), "proj", "app=web"); err == nil {
		t.Fatal("a failed list answered pods")
	}
}
