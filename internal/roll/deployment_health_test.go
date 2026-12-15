package roll_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

var mfNow = time.Date(2026, 10, 22, 22, 0, 0, 0, time.UTC)

// mfHealthReader answers each namespace's read with its scripted error, and
// notes the reads.
type mfHealthReader struct {
	byNS    map[string]error
	deps    map[string][]string
	listErr error
	calls   []string
}

func (f *mfHealthReader) DeploymentHealth(_ context.Context, ns, name string, _ time.Time) (kube.DeploymentHealth, error) {
	f.calls = append(f.calls, ns+"/"+name)
	if err := f.byNS[ns]; err != nil {
		return kube.DeploymentHealth{}, err
	}
	return kube.DeploymentHealth{Namespace: ns, Name: name, Desired: 1, Ready: 1, Updated: 1, Available: 1}, nil
}

func (f *mfHealthReader) Deployments(_ context.Context, ns string) ([]kube.DeploymentState, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var ds []kube.DeploymentState
	for _, n := range f.deps[ns] {
		ds = append(ds, kube.DeploymentState{Name: n})
	}
	return ds, nil
}

func TestDeploymentHealthTextScopesToTheProjectsNamespaces(t *testing.T) {
	p := kernel.Project{Name: "infra", Namespaces: []string{"platform", "forgejo"}}
	deps := map[string][]string{"platform": {"web", "api"}, "forgejo": {"web", "runner"}, "factory": {"factoryd"}}
	var many []string
	for i := 22; i >= 0; i-- {
		many = append(many, fmt.Sprintf("d%02d", i))
	}
	notFound := map[string]error{"platform": kernel.ErrNotFound, "forgejo": kernel.ErrNotFound}
	forbidden := fmt.Errorf("%w: GET", kube.ErrForbidden)
	const reads = "Deployment forgejo in namespace %s: 1 of 1 ready (1 updated, 1 available)\nReplicaSets: none\nPods: none\nEvents of the last hour: none"
	const noRead = "factoryd may not read pods and events in namespace platform: bind ClusterRole factoryd-health to ServiceAccount factory/factoryd there"
	const badName = "deployment must be a Deployment's name (lower-case letters, digits, '-' and '.', at most 253 characters), as the cluster lists it"
	for _, c := range []struct {
		name, deployment, namespace string
		byNS                        map[string]error
		deps                        map[string][]string
		listErr                     error
		text, err                   string
		status                      int
		calls                       []string
	}{
		{name: "another project's namespace", deployment: "forgejo", namespace: "factory", status: 403,
			err: "namespace factory is none of project infra's namespaces (platform, forgejo): name one or leave namespace out"},
		{name: "the second namespace", deployment: "forgejo", byNS: map[string]error{"platform": kernel.ErrNotFound},
			text: fmt.Sprintf(reads, "forgejo"), calls: []string{"platform/forgejo", "forgejo/forgejo"}},
		{name: "a given namespace", deployment: "forgejo", namespace: "forgejo", text: fmt.Sprintf(reads, "forgejo"), calls: []string{"forgejo/forgejo"}},
		{name: "found nowhere", deployment: "forgejo", byNS: notFound, deps: deps, status: 404,
			err:   "no Deployment forgejo in namespace platform or forgejo of project infra; its Deployments: api, runner, web; factoryd reads only the project's namespaces",
			calls: []string{"platform/forgejo", "forgejo/forgejo"}},
		{name: "not in a given namespace", deployment: "forgejo", namespace: "forgejo", byNS: notFound, deps: deps, status: 404,
			err:   "no Deployment forgejo in namespace forgejo of project infra; its Deployments: runner, web; factoryd reads only the project's namespaces",
			calls: []string{"forgejo/forgejo"}},
		{name: "found nowhere, no Deployment there", deployment: "forgejo", byNS: notFound, status: 404,
			err:   "no Deployment forgejo in namespace platform or forgejo of project infra; it has no Deployment; factoryd reads only the project's namespaces",
			calls: []string{"platform/forgejo", "forgejo/forgejo"}},
		{name: "found nowhere, many Deployments there", deployment: "forgejo", namespace: "platform", byNS: notFound, deps: map[string][]string{"platform": many}, status: 404,
			err: "no Deployment forgejo in namespace platform of project infra; its Deployments: d00, d01, d02, d03, d04, d05, d06, d07, d08, d09, " +
				"d10, d11, d12, d13, d14, d15, d16, d17, d18, d19 and 3 more; factoryd reads only the project's namespaces",
			calls: []string{"platform/forgejo"}},
		{name: "found nowhere, the list fails", deployment: "forgejo", byNS: notFound, deps: deps, listErr: errors.New("boom"), status: 404,
			err:   "no Deployment forgejo in namespace platform or forgejo of project infra; check the name; factoryd reads only the project's namespaces",
			calls: []string{"platform/forgejo", "forgejo/forgejo"}},
		{name: "forbidden", deployment: "forgejo", namespace: "platform", byNS: map[string]error{"platform": forbidden}, status: 403,
			err: noRead, calls: []string{"platform/forgejo"}},
		{name: "forbidden in the first, found in the second", deployment: "forgejo", byNS: map[string]error{"platform": forbidden},
			text: fmt.Sprintf(reads, "forgejo"), calls: []string{"platform/forgejo", "forgejo/forgejo"}},
		{name: "forbidden in the first, found nowhere", deployment: "forgejo", byNS: map[string]error{"platform": forbidden, "forgejo": kernel.ErrNotFound}, status: 403,
			err: noRead, calls: []string{"platform/forgejo", "forgejo/forgejo"}},
		{name: "a bad deployment", deployment: "Forgejo/../x", status: 400, err: badName},
		{name: "a bad namespace", deployment: "forgejo", namespace: "a/b", status: 400,
			err: "namespace must be a namespace's name (lower-case letters, digits and '-', at most 63 characters), or be left out"},
		{name: "no deployment", status: 400, err: badName},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &mfHealthReader{byNS: c.byNS, deps: c.deps, listErr: c.listErr}
			text, err := factoryd.DeploymentHealthText(context.Background(), f, p, c.deployment, c.namespace, mfNow)
			if c.err == "" {
				if err != nil || text != c.text {
					t.Fatalf("text %q, err %v; want %q", text, err, c.text)
				}
			} else {
				var no *factoryd.HealthRefusal
				if !errors.As(err, &no) || no.Status != c.status || no.Msg != c.err || err.Error() != c.err {
					t.Fatalf("err = %v, want %d %q", err, c.status, c.err)
				}
			}
			if strings.Join(f.calls, " ") != strings.Join(c.calls, " ") {
				t.Fatalf("reads %v, want %v", f.calls, c.calls)
			}
		})
	}
}
