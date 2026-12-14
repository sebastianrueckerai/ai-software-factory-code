package session_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

// The gateway admits the node's probes, factoryd and the sessions' sandboxes
// on its one port and nothing else: a pod of another namespace never reaches
// the model gateway, so no agent spends a card's money through a door the
// sandbox's own policy does not name.
func TestTheGatewayAdmitsTheNodeFactorydAndTheSandboxesAlone(t *testing.T) {
	data, err := os.ReadFile("../../k8s/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var spec any
	for {
		var doc struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
			Spec     any
		}
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if doc.Kind == "CiliumNetworkPolicy" && doc.Metadata.Name == "factory-gateway-ingress" && doc.Metadata.Namespace == "factory" {
			spec = doc.Spec
		}
	}
	got, _ := json.Marshal(spec)
	const want = `{"endpointSelector":{"matchLabels":{"app":"factory-gateway"}},"ingress":[{"fromEntities":["host"],"toPorts":[{"ports":[{"port":"8081","protocol":"TCP"}]}]},{"fromEndpoints":[{"matchLabels":{"app":"factoryd"}}],"toPorts":[{"ports":[{"port":"8081","protocol":"TCP"}]}]},{"fromEndpoints":[{"matchExpressions":[{"key":"k8s:io.cilium.k8s.namespace.labels.factory.ai/task","operator":"Exists"}],"matchLabels":{"app.kubernetes.io/name":"opencode-worker"}}],"toPorts":[{"ports":[{"port":"8081","protocol":"TCP"}]}]}]}`
	if string(got) != want {
		t.Fatalf("factory-gateway-ingress spec = %s, want %s", got, want)
	}
}
