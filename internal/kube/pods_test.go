package kube_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const podPath = "/api/v1/namespaces/factory-agents-t1/pods/"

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
	for _, name := range []string{"succeeded", "failed"} {
		if ip, err := k.PodIP(ctx, "factory-agents-t1", name); !errors.Is(err, kube.ErrPodEnded) || ip != "" {
			t.Errorf("%s: %q, %v; want ErrPodEnded", name, ip, err)
		}
	}
	if _, err := k.PodIP(ctx, "factory-agents-t1", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing pod: %v", err)
	}
}
