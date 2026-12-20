package reproducible_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// gateNamespace is the namespace of the factory's gate (k8s/gate-factory.yaml).
const gateNamespace = "factory-agents-gate-factory"

// factoryNamespaces are the namespaces the factory's gate reads.
var factoryNamespaces = []string{"factory", "platform", "forgejo", "flux-system", "cnpg-system"}

// subject is one subject of a binding.
type subject struct{ Kind, Name, Namespace string }

// document is one object of a manifest as far as its bindings go.
type document struct {
	Kind     string                           `yaml:"kind"`
	Metadata struct{ Name, Namespace string } `yaml:"metadata"`
	RoleRef  struct{ Kind, Name string }      `yaml:"roleRef"`
	Subjects []subject                        `yaml:"subjects"`
}

// documents are content's objects.
func documents(t *testing.T, content []byte) []document {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(content))
	var docs []document
	for {
		var d document
		err := dec.Decode(&d)
		if err == io.EOF {
			return docs
		}
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, d)
	}
}

// binding is the gate's binding to view in namespace.
func binding(namespace string) string {
	return `apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: factory-gate, namespace: ` + namespace + `}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: view}
subjects: [{kind: ServiceAccount, name: gate, namespace: factory-agents-gate-factory}]
`
}

// gateBindingFaults lists what content binds the gate's account to beyond
// view in the factory's namespaces and the nodes through the ClusterRole
// factory-gate-nodes: a binding to any other role, a RoleBinding outside
// the factory's namespaces, a ClusterRoleBinding to another role, and a
// factory namespace without the binding. The customer gates' bindings are
// made by internal/projects/gate.go and confined by factoryd's admission
// policy; the factory's own gate is this manifest's, so this is its policy.
func gateBindingFaults(t *testing.T, content []byte) []string {
	t.Helper()
	binds := func(d document) bool {
		return slices.Contains(d.Subjects, subject{Kind: "ServiceAccount", Name: "gate", Namespace: gateNamespace})
	}
	var faults []string
	bound := map[string]bool{}
	for _, d := range documents(t, content) {
		if !binds(d) || d.Kind != "RoleBinding" && d.Kind != "ClusterRoleBinding" {
			continue
		}
		role := d.RoleRef.Kind + " " + d.RoleRef.Name
		switch {
		case role != "ClusterRole view" && role != "ClusterRole factory-gate-nodes":
			faults = append(faults, d.Metadata.Name+" binds the gate to "+role+", want view or factory-gate-nodes")
		case d.Kind == "RoleBinding" && role != "ClusterRole view":
			faults = append(faults, d.Metadata.Name+" is a RoleBinding of the gate to "+role+", want view")
		case d.Kind == "ClusterRoleBinding" && role != "ClusterRole factory-gate-nodes":
			faults = append(faults, d.Metadata.Name+" binds the gate to "+role+", want factory-gate-nodes")
		}
		if d.Kind == "RoleBinding" {
			if !slices.Contains(factoryNamespaces, d.Metadata.Namespace) {
				faults = append(faults, d.Metadata.Namespace+"/"+d.Metadata.Name+" lies outside the factory's namespaces")
			}
			bound[d.Metadata.Namespace] = true
		}
	}
	for _, ns := range factoryNamespaces {
		if !bound[ns] {
			faults = append(faults, ns+" has no binding of the gate to view")
		}
	}
	return faults
}

// The factory's gate reads the five namespaces of the factory and the
// nodes, and nothing else: its account is bound to view in each of them,
// to factory-gate-nodes by one ClusterRoleBinding, and to nothing in any
// other namespace, loadtest's included.
func TestTheFactoryGateBindsOnlyTheFactoryNamespaces(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", "k8s", "gate-factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	inLoadtest := strings.Join([]string{binding("factory"), binding("platform"), binding("loadtest"), binding("flux-system"), binding("cnpg-system")}, "---\n")
	for _, tc := range []struct {
		name, manifest string
		want           []string
	}{
		{"the manifest", string(content), nil},
		{"a binding in loadtest", inLoadtest, []string{
			"loadtest/factory-gate lies outside the factory's namespaces",
			"forgejo has no binding of the gate to view",
		}},
	} {
		if got := gateBindingFaults(t, []byte(tc.manifest)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: faults %q, want %q", tc.name, got, tc.want)
		}
	}
}
