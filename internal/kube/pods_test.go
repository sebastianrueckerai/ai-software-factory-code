package kube_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const podPath = "/api/v1/namespaces/factory-agents-t1/pods/"

// CreatePod stamps the name, namespace, apiVersion and kind into the spec
// it is given, with or without metadata of its own; a deleted pod is gone,
// and a second delete is ErrNotFound.
func TestAPodIsCreatedUnderItsNameAndDeleted(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	ctx := context.Background()
	if err := k.CreatePod(ctx, "factory-agents-t1", "worker-s1", map[string]any{"metadata": map[string]any{"name": "other", "labels": map[string]any{"a": "b"}}, "spec": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if err := k.CreatePod(ctx, "factory-agents-t1", "worker-s2", map[string]any{"spec": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"worker-s1", "worker-s2"} {
		p, ok := s.Object(podPath + name)
		if meta, _ := p["metadata"].(map[string]any); !ok || p["apiVersion"] != "v1" || p["kind"] != "Pod" || meta["namespace"] != "factory-agents-t1" {
			t.Errorf("%s = %v", name, p)
		}
	}
	if p, _ := s.Object(podPath + "worker-s1"); p["metadata"].(map[string]any)["labels"] == nil {
		t.Error("the pod's own metadata was dropped")
	}
	if err := k.DeletePod(ctx, "factory-agents-t1", "worker-s1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Object(podPath + "worker-s1"); ok {
		t.Fatal("the pod is still there")
	}
	if err := k.DeletePod(ctx, "factory-agents-t1", "worker-s1"); err != kernel.ErrNotFound {
		t.Fatalf("a second delete: %v, want ErrNotFound", err)
	}
}

// PodStatus reads the phase, the first container's exit code (-1 before
// it has a status) and the first container that waits, init containers
// first, with the kubelet's message.
func TestPodStatusReadsThePhaseTheExitAndTheWait(t *testing.T) {
	s := kubetest.New(t)
	s.Put(podPath+"done", `{"status":{"phase":"Succeeded","containerStatuses":[{"state":{"terminated":{"exitCode":3}}}]}}`)
	s.Put(podPath+"init", `{"status":{"phase":"Pending",
		"initContainerStatuses":[{"state":{"waiting":{"reason":"ErrImagePull","message":"unauthorized: authentication required"}}}],
		"containerStatuses":[{"state":{"waiting":{"reason":"PodInitializing"}}}]}}`)
	s.Put(podPath+"main", `{"status":{"phase":"Pending",
		"initContainerStatuses":[{"state":{"terminated":{"exitCode":0}}}],
		"containerStatuses":[{"state":{"waiting":{"reason":"ImagePullBackOff","message":"Back-off pulling image"}}}]}}`)
	s.Put(podPath+"new", `{"status":{"phase":"Pending"}}`)
	k := client(t, s)
	for name, want := range map[string]struct {
		phase string
		exit  int32
		wait  kube.PodWait
	}{
		"done": {"Succeeded", 3, kube.PodWait{}},
		"init": {"Pending", 0, kube.PodWait{Reason: "ErrImagePull", Message: "unauthorized: authentication required"}},
		"main": {"Pending", 0, kube.PodWait{Reason: "ImagePullBackOff", Message: "Back-off pulling image"}},
		"new":  {"Pending", -1, kube.PodWait{}},
	} {
		phase, exit, wait, err := k.PodStatus(context.Background(), "factory-agents-t1", name)
		if err != nil || phase != want.phase || exit != want.exit || wait != want.wait {
			t.Errorf("%s: PodStatus = %q %d %+v %v, want %+v", name, phase, exit, wait, err, want)
		}
	}
	if phase, exit, _, err := k.PodStatus(context.Background(), "factory-agents-t1", "gone"); !errors.Is(err, kernel.ErrNotFound) || phase != "" || exit != -1 {
		t.Errorf("a missing pod: %q %d %v", phase, exit, err)
	}
}

// A pod's address is its running one alone: none before it has one, and
// none once it ended, since the cluster may give that address to another
// pod.
func TestAPodsAddressIsItsRunningOneAlone(t *testing.T) {
	s := kubetest.New(t)
	for name, status := range map[string]string{
		"running": `{"phase":"Running","podIP":"10.0.0.7"}`, "pending": `{"phase":"Pending"}`,
		"succeeded": `{"phase":"Succeeded","podIP":"10.0.0.8"}`, "failed": `{"phase":"Failed","podIP":"10.0.0.9"}`,
	} {
		s.Put(podPath+name, `{"status":`+status+`}`)
	}
	k := client(t, s)
	ctx := context.Background()
	if ip, err := k.PodIP(ctx, "factory-agents-t1", "running"); err != nil || ip != "10.0.0.7" {
		t.Errorf("running: %q, %v", ip, err)
	}
	if _, err := k.PodIP(ctx, "factory-agents-t1", "pending"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("pending: %v, want ErrNotFound", err)
	}
	for name, phase := range map[string]string{"succeeded": "Succeeded", "failed": "Failed"} {
		want := fmt.Sprintf("pod factory-agents-t1/%s is %s: it has ended, and its address may be another pod's", name, phase)
		if ip, err := k.PodIP(ctx, "factory-agents-t1", name); err == nil || err.Error() != want || ip != "" || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %q, %v; want %q", phase, ip, err, want)
		}
	}
	if _, err := k.PodIP(ctx, "factory-agents-t1", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing pod: %v", err)
	}
}

// PodDiagnosis reads the phase, the pod's own reason and message, its
// place, its conditions with their times, and each container's state with
// its memory limit, init containers first.
func TestAPodsDiagnosisReadsItsStateAndPlace(t *testing.T) {
	s := kubetest.New(t)
	s.Put(podPath+"worker-s1", `{"metadata":{"uid":"u-1","deletionTimestamp":"2026-11-20T10:07:00Z"},
		"spec":{"nodeName":"sf-2","containers":[{"name":"worker","resources":{"limits":{"memory":"4Gi"}}},{"name":"side"},{"name":"done"}],
			"initContainers":[{"name":"clone","resources":{"limits":{"memory":"1Gi"}}}]},
		"status":{"phase":"Running","startTime":"2026-11-20T10:00:00Z","conditions":[
			{"type":"PodScheduled","status":"True"},
			{"type":"DisruptionTarget","status":"True","reason":"DeletionByTaintManager","message":"taint","lastTransitionTime":"2026-11-20T10:06:00Z"}],
		"initContainerStatuses":[{"name":"clone","state":{"terminated":{"reason":"Error","message":"no space","exitCode":1}}}],
		"containerStatuses":[{"name":"worker","restartCount":2,"state":{"waiting":{"reason":"ImagePullBackOff","message":"Back-off pulling image"}}},
			{"name":"side","state":{"running":{}}},{"name":"done","state":{"terminated":{"reason":"Completed"}}}]}}`)
	s.Put(podPath+"evicted", `{"status":{"phase":"Failed","reason":"Evicted","message":"The node was low on resource: ephemeral-storage."}}`)
	k := client(t, s)
	d, err := k.PodDiagnosis(context.Background(), "factory-agents-t1", "worker-s1")
	want := kube.PodDiagnosis{Phase: "Running", UID: "u-1", Node: "sf-2", StartedAt: at("2026-11-20T10:00:00Z"), Deleting: true,
		Conditions: []kube.PodCondition{{Type: "PodScheduled", Status: "True"},
			{Type: "DisruptionTarget", Status: "True", Reason: "DeletionByTaintManager", Message: "taint", Since: at("2026-11-20T10:06:00Z")}},
		Containers: []kube.ContainerState{
			{Name: "clone", State: "terminated", Reason: "Error", Message: "no space", ExitCode: 1, MemoryLimit: "1Gi"},
			{Name: "worker", State: "waiting", Reason: "ImagePullBackOff", Message: "Back-off pulling image", Restarts: 2, MemoryLimit: "4Gi"},
			{Name: "side", State: "running"},
			{Name: "done", State: "terminated", Reason: "Completed"}}}
	if err != nil || !reflect.DeepEqual(d, want) {
		t.Fatalf("PodDiagnosis = %+v, %v\nwant %+v", d, err, want)
	}
	evicted, err := k.PodDiagnosis(context.Background(), "factory-agents-t1", "evicted")
	if err != nil || !reflect.DeepEqual(evicted, kube.PodDiagnosis{Phase: "Failed", UID: "uid-evicted", Reason: "Evicted", Message: "The node was low on resource: ephemeral-storage."}) {
		t.Fatalf("evicted = %+v, %v", evicted, err)
	}
	if _, err := k.PodDiagnosis(context.Background(), "factory-agents-t1", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a missing pod: %v", err)
	}
}

// A container ended in failure when it terminated with a non-zero exit or
// any reason but Completed; a death record names the first such container,
// init containers first, as PodDiagnosis lists them.
func TestADeathRecordNamesTheContainerThatEndedInFailure(t *testing.T) {
	for name, c := range map[string]struct {
		containers []kube.ContainerState
		want       string
	}{
		"exit 1":             {[]kube.ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"}, {Name: "agent", State: "terminated", Reason: "Error", ExitCode: 1}}, "agent Error 1"},
		"killed with exit 0": {[]kube.ContainerState{{Name: "agent", State: "terminated", Reason: "OOMKilled"}}, "agent OOMKilled 0"},
		"exit 2, Completed":  {[]kube.ContainerState{{Name: "agent", State: "terminated", Reason: "Completed", ExitCode: 2}}, "agent Completed 2"},
		"none failed":        {[]kube.ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"}, {Name: "agent", State: "running"}, {Name: "side", State: "waiting", Reason: "CrashLoopBackOff", ExitCode: 1}}, "  0"},
	} {
		r := kube.Classify(kube.DeathFacts{Pod: kube.PodDiagnosis{Containers: c.containers}})
		if got := fmt.Sprintf("%s %s %d", r.Container, r.Reason, r.ExitCode); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
