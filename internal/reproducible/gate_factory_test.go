package reproducible_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

// The SigNoz objects job holds one right in the gate's namespace, the
// manifest's to grant: a binding to ClusterRole signoz-objects-gate, which
// lets it keep the signoz key of Secret gate-keys, and to nothing else anywhere.
func TestTheObjectsJobIsBoundToTheGateKeysAlone(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", "k8s", "gate-factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range documents(t, content) {
		if slices.Contains(d.Subjects, subject{Kind: "ServiceAccount", Name: "signoz-objects", Namespace: "platform"}) &&
			(d.Kind == "RoleBinding" || d.Kind == "ClusterRoleBinding") {
			got = append(got, d.Kind+" "+d.Metadata.Namespace+"/"+d.Metadata.Name+" to "+d.RoleRef.Kind+" "+d.RoleRef.Name)
		}
	}
	want := []string{"RoleBinding " + gateNamespace + "/signoz-objects to ClusterRole signoz-objects-gate"}
	if !slices.Equal(got, want) {
		t.Errorf("the objects job's bindings %q, want %q", got, want)
	}
}

// The factory's inspection pods reach the factory's gate alone, on its
// four ports, and kube-dns for its name alone: no API server, no other
// pod, no address outside the cluster. The whole policy is compared, so a
// rule that admits anything else fails.
func TestInspectionPodsReachTheFactoryGateAlone(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", "k8s", "gate-factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"endpointSelector": map[string]any{"matchExpressions": []any{
			map[string]any{"key": "factory/inspect", "operator": "In", "values": []any{"ai-software-factory-code", "ai-software-factory-infra"}}}},
		"egress": []any{
			map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]any{
				"k8s:io.kubernetes.pod.namespace": gateNamespace, "k8s:app.kubernetes.io/name": "gate"}}},
				"toPorts": []any{map[string]any{"ports": []any{
					map[string]any{"port": strconv.Itoa(kernel.GateKubePort), "protocol": "TCP"}, map[string]any{"port": strconv.Itoa(kernel.GateGitPort), "protocol": "TCP"},
					map[string]any{"port": strconv.Itoa(kernel.GatePGPort), "protocol": "TCP"}, map[string]any{"port": strconv.Itoa(kernel.GateSigNozPort), "protocol": "TCP"}}}}},
			map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]any{
				"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns"}}},
				"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "53", "protocol": "ANY"}},
					"rules": map[string]any{"dns": []any{map[string]any{"matchName": "gate." + gateNamespace + ".svc.cluster.local"}}}}}},
		},
	}
	var got map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(content))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if meta, _ := doc["metadata"].(map[string]any); doc["kind"] == "CiliumNetworkPolicy" && meta["name"] == "inspect" {
			got, _ = doc["spec"].(map[string]any)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the inspection pods' policy =\n%v\nwant\n%v", got, want)
	}
}

// gateScriptKnownHosts is the file gate.sh gives ssh when GATE_KNOWN_HOSTS is unset.
func gateScriptKnownHosts(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile(filepath.Join("..", "..", "gate", "gate.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`known_hosts=\$\{GATE_KNOWN_HOSTS:-([^}]*)\}`).FindSubmatch(script)
	if m == nil {
		t.Fatal("gate/gate.sh sets no default for known_hosts")
	}
	return string(m[1])
}

// A Secret volume mounted at a path holds each item as a file below it, so
// the file ssh reads is the mount path and the item's path together. The
// factory's gate mounts known-hosts at /known_hosts with the item
// known_hosts, and gate.sh's default must name that file, not the directory.
func TestTheFactoryGateMountsTheFileGateShReads(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", "k8s", "gate-factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type deployment struct {
		Kind string
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						VolumeMounts []struct {
							Name      string
							MountPath string `yaml:"mountPath"`
						} `yaml:"volumeMounts"`
					}
					Volumes []struct {
						Name   string
						Secret struct{ Items []struct{ Key, Path string } }
					}
				}
			}
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(content))
	var got []string
	for {
		var d deployment
		if err := dec.Decode(&d); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if d.Kind != "Deployment" {
			continue
		}
		pod := d.Spec.Template.Spec
		for _, v := range pod.Volumes {
			for _, m := range pod.Containers[0].VolumeMounts {
				if v.Name == "known-hosts" && m.Name == "known-hosts" {
					got = append(got, m.MountPath+"/"+v.Secret.Items[0].Path)
				}
			}
		}
	}
	if want := gateScriptKnownHosts(t); !slices.Equal(got, []string{want}) {
		t.Errorf("the manifest mounts the host key file at %q, gate.sh reads %q", got, want)
	}
}
