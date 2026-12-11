package factoryd

import (
	"context"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// scriptedKernel answers each call, counted from 1: kills names its
// lines, fail its error, and block makes the call wait for its context's
// end. It keeps the pod UID each call named.
type scriptedKernel struct {
	mu      sync.Mutex
	calls   int
	expired int // calls whose context had ended when they came
	uids    []string
	kills   func(call int) []KernelKill
	fail    func(call int) error
	block   func(call int) bool
}

func (k *scriptedKernel) KernelLines(ctx context.Context, _, _ time.Time, podUID string) ([]KernelKill, error) {
	k.mu.Lock()
	k.calls++
	call := k.calls
	k.uids = append(k.uids, podUID)
	if ctx.Err() != nil {
		k.expired++
	}
	k.mu.Unlock()
	if k.block != nil && k.block(call) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if k.fail != nil {
		if err := k.fail(call); err != nil {
			return nil, err
		}
	}
	if k.kills == nil {
		return nil, nil
	}
	return k.kills(call), nil
}

func (k *scriptedKernel) called() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls
}

var modelCall = envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()}) + "\n"

// placeSpy keeps the live row as each write of the pod's place left it,
// the owners of the stops written to it and the row's stop after each.
type placeSpy struct {
	Store
	mu       sync.Mutex
	puts     []LiveSession
	rows     []LiveSession
	stops    []string
	stopping []*time.Time
}

func (s *placeSpy) SetLiveSessionStopping(ctx context.Context, taskID, owner string, at time.Time) error {
	err := s.Store.SetLiveSessionStopping(ctx, taskID, owner, at)
	l, _, _ := s.Store.LiveSession(ctx, taskID)
	s.mu.Lock()
	s.stops = append(s.stops, owner)
	s.stopping = append(s.stopping, l.StoppingAt)
	s.mu.Unlock()
	return err
}

func (s *placeSpy) PutLiveSession(ctx context.Context, l LiveSession) error {
	s.mu.Lock()
	s.puts = append(s.puts, l)
	s.mu.Unlock()
	return s.Store.PutLiveSession(ctx, l)
}

func (s *placeSpy) SetLiveSessionPod(ctx context.Context, taskID, owner, uid, node, boot string, running, deadline time.Time) error {
	err := s.Store.SetLiveSessionPod(ctx, taskID, owner, uid, node, boot, running, deadline)
	l, _, _ := s.Store.LiveSession(ctx, taskID)
	s.mu.Lock()
	s.rows = append(s.rows, l)
	s.mu.Unlock()
	return err
}

// deadPod is a pod that ended Error 137 on sf-1, which is Ready.
func deadPod() (*fakeKube, deathInput) {
	kube := newFakeKube()
	kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
	kube.pods["ns/worker-s1"] = &fakePod{ns: "ns", name: "worker-s1", phase: "Failed", uid: deathUID, node: "sf-1",
		containers: []ContainerState{{Name: "worker", State: "terminated", Reason: "Error", ExitCode: 137}}}
	now := time.Now()
	return kube, deathInput{ns: "ns", pod: "worker-s1", boot: "b-1", started: now.Add(-10 * time.Minute), ended: now}
}
