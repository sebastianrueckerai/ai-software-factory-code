package factoryd

import (
	"context"
	"time"
)

type fakeHealth struct {
	byNS    map[string]error
	deps    map[string][]string
	listErr error
	calls   []string
}

func (f *fakeHealth) DeploymentHealth(_ context.Context, ns, name string, _ time.Time) (DeploymentHealth, error) {
	f.calls = append(f.calls, ns+"/"+name)
	if err := f.byNS[ns]; err != nil {
		return DeploymentHealth{}, err
	}
	return DeploymentHealth{Namespace: ns, Name: name, Desired: 1, Ready: 1, Updated: 1, Available: 1}, nil
}

func (f *fakeHealth) Deployments(_ context.Context, ns string) ([]DeploymentState, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var ds []DeploymentState
	for _, n := range f.deps[ns] {
		ds = append(ds, DeploymentState{Name: n})
	}
	return ds, nil
}
