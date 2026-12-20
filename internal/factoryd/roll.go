package factoryd

import (
	"context"
	"fmt"
	"regexp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// RollTarget is one image reference the code repository pins under k8s/:
// the manifest that holds it, the registry repository main CI pushes it to
// (its last path element), and the Deployment a change of it restarts.
type RollTarget struct {
	Name       string
	File       string
	Image      string
	Deployment string
}

// RollTargets are the images main CI's image jobs push: factory-gateway
// (both control-plane binaries), opencode-worker with sandbox-base, its
// stage without the harness, ci-runner, fake-provider, the load test's
// model, and gate, the read gate's programs; the worker, base, runner and
// gate references are factoryd's env.
var RollTargets = []RollTarget{
	{Name: "factoryd", File: "k8s/factoryd.yaml", Image: "factory-gateway", Deployment: "factoryd"},
	{Name: "gateway", File: "k8s/deployment.yaml", Image: "factory-gateway", Deployment: "factory-gateway"},
	{Name: "worker", File: "k8s/factoryd.yaml", Image: "opencode-worker", Deployment: "factoryd"},
	{Name: "sandbox-base", File: "k8s/factoryd.yaml", Image: "sandbox-base", Deployment: "factoryd"},
	{Name: "ci-runner", File: "k8s/factoryd.yaml", Image: "ci-runner", Deployment: "factoryd"},
	{Name: "fake-provider", File: "k8s/fake-provider.yaml", Image: "fake-provider", Deployment: "fake-provider"},
	{Name: "gate", File: "k8s/factoryd.yaml", Image: "gate", Deployment: "factoryd"},
}

// PinnedRef finds the one digest-pinned reference to image in a manifest:
// host/path/image@sha256:<64 hex>.
func PinnedRef(content []byte, image string) (ref, digest string, err error) {
	re := regexp.MustCompile(`[A-Za-z0-9.:-]+(?:/[a-z0-9._-]+)*/` + regexp.QuoteMeta(image) + `@(sha256:[0-9a-f]{64})`)
	found := re.FindAllSubmatch(content, -1)
	if len(found) != 1 {
		return "", "", fmt.Errorf("%d digest-pinned references to %s, want exactly 1", len(found), image)
	}
	return string(found[0][0]), string(found[0][1]), nil
}

type DeploymentReader interface {
	Deployment(ctx context.Context, namespace, name string) (kube.Deployment, error)
}

type RollChange struct {
	Target RollTarget
	Ref    string
}
