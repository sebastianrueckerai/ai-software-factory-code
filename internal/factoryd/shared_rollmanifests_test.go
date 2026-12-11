package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var (
	digestOld       = "sha256:" + strings.Repeat("0", 64)
	digestNew       = "sha256:" + strings.Repeat("1", 64)
	digestWorkerOld = "sha256:" + strings.Repeat("3", 64)
)

const registryHost = "git.aisoftwarefactory.world/sf/"

// commitPinned is the commit factoryd's Deployment names before a roll.
const commitPinned = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0"

// k8sManifests renders the code repository's three manifests pinning the
// given digests, the sandbox base at baseIdx and the fake provider at
// fakeIdx, shaped like k8s/factoryd.yaml, k8s/deployment.yaml and
// k8s/fake-provider.yaml.
func k8sManifests(factoryd, gateway, worker, runner string) map[string]string {
	return map[string]string{
		"k8s/factoryd.yaml": `apiVersion: v1
kind: ServiceAccount
metadata:
  name: factoryd
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: factoryd
spec:
  template:
    spec:
      containers:
      - name: factoryd
        image: ` + registryHost + `factory-gateway@` + factoryd + `
        command: [factoryd]
        env:
        - name: FACTORY_COMMIT
          value: "` + commitPinned + `"
        - name: CI_RUNNER_IMAGE
          value: ` + registryHost + `ci-runner@` + runner + `
        - name: WORKER_IMAGE
          value: ` + registryHost + `opencode-worker@` + worker + `
        - name: SANDBOX_BASE_IMAGE
          value: ` + registryHost + `sandbox-base@` + sha256Of(baseIdx) + `
`,
		"k8s/deployment.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: factory-gateway
spec:
  template:
    spec:
      containers:
      - name: gateway
        image: ` + registryHost + `factory-gateway@` + gateway + `
`,
		"k8s/fake-provider.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: fake-provider, namespace: factory}
spec:
  template:
    spec:
      containers:
        - name: fake-provider
          image: ` + registryHost + `fake-provider@` + sha256Of(fakeIdx) + `
`,
	}
}

// deploymentJSON is a Deployment Flux applied at applied, carrying image
// and env values; ready is when its new ReplicaSet became available, ""
// while it still rolls.
func deploymentJSON(applied, ready, image string, env ...string) string {
	var envs []map[string]string
	for _, v := range env {
		envs = append(envs, map[string]string{"name": "X", "value": v})
	}
	progressing := map[string]string{"type": "Progressing", "status": "True", "reason": "ReplicaSetUpdated", "lastUpdateTime": applied}
	if ready != "" {
		progressing["reason"], progressing["lastUpdateTime"] = "NewReplicaSetAvailable", ready
	}
	b, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"managedFields": []map[string]string{
			{"manager": "kustomize-controller", "operation": "Apply", "time": applied},
			{"manager": "kube-controller-manager", "operation": "Update", "time": applied, "subresource": "status"}}},
		"spec":   map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{{"name": "c", "image": image, "env": envs}}}}},
		"status": map[string]any{"conditions": []map[string]string{progressing}},
	})
	return string(b)
}

type fakeDeployments struct {
	mu    sync.Mutex
	json  map[string]string // name -> Deployment
	reads map[string]int
}

func (f *fakeDeployments) Deployment(ctx context.Context, namespace, name string) (Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if namespace != "factory" {
		return Deployment{}, fmt.Errorf("namespace %q", namespace)
	}
	f.reads[name]++
	body, ok := f.json[name]
	if !ok {
		return Deployment{}, fmt.Errorf("deployment %s/%s: %w", namespace, name, kernel.ErrNotFound)
	}
	var d Deployment
	return d, json.Unmarshal([]byte(body), &d)
}

func (f *fakeDeployments) set(name, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.json[name] = body
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

const (
	rollSHA    = "9f1e0c3a5b7d2e4f6a8c0b1d3e5f7a9c1b3d5e7f"
	rollParent = "8e2d4c6a0b1f3e5d7c9a1b3d5f7e9c1a3b5d7f9e"
	rollNext   = "7d3c5b7a9e1f3d5c7b9a1e3d5c7b9f1e3d5c7b9a"
)
