package factoryd

import (
	"context"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// scriptedKernel answers each call, counted from 1: kills names its
// lines, fail its error, and block makes the call wait for its context's
// end. It keeps the pod UID each call named.
type scriptedKernel struct {
	mu      sync.Mutex
	calls   int
	expired int // calls whose context had ended when they came
	uids    []string
	kills   func(call int) []kube.KernelKill
	fail    func(call int) error
	block   func(call int) bool
}

func (k *scriptedKernel) KernelLines(ctx context.Context, _, _ time.Time, podUID string) ([]kube.KernelKill, error) {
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

const deathUID = "91adbc7d-6406-4a24-ac91-c1979b028d36"
