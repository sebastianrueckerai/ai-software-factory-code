package kernel_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The factory's own projects share one gate, and a customer project has
// its own, named after it.
func TestSeedProjectsShareTheFactoryGate(t *testing.T) {
	if kernel.FactoryGate != "factory" {
		t.Fatalf("FactoryGate = %q, want factory", kernel.FactoryGate)
	}
	for _, p := range []kernel.Project{
		{Name: "ai-software-factory-code", Repository: "sf/ai-software-factory-code", Objects: policy.ObjectsSeed},
		{Name: "ai-software-factory-infra", Repository: "sf/ai-software-factory-infra", Objects: policy.ObjectsSeed},
	} {
		if got := p.GateName(); got != "factory" {
			t.Errorf("%s: gate %q, want the factory's", p.Name, got)
		}
	}
	acme := kernel.Project{Name: "acme", Repository: "acme/acme", Objects: policy.ObjectsFactory}
	if got := acme.GateName(); got != "acme" {
		t.Errorf("acme: gate %q, want its own name", got)
	}
}

// A gate's namespace and service are DNS labels of at most 63 characters,
// and the longest project name the loader accepts leaves room.
func TestGateNamespaceFitsALabel(t *testing.T) {
	if got, want := kernel.GateNamespace("acme"), "factory-agents-gate-acme"; got != want {
		t.Errorf("GateNamespace(acme) = %q, want %q", got, want)
	}
	if got, want := kernel.GateService("acme"), "gate.factory-agents-gate-acme.svc.cluster.local"; got != want {
		t.Errorf("GateService(acme) = %q, want %q", got, want)
	}
	name := strings.Repeat("a", 40)
	if ns := kernel.GateNamespace(name); ns != "factory-agents-gate-"+name || len(ns) > 63 {
		t.Errorf("a 40-character project names the namespace %q of %d characters, want at most 63", ns, len(ns))
	}
	err := (policy.ProjectConfig{}).Validate(strings.Repeat("a", 38))
	if err == nil || !strings.Contains(err.Error(), "at most 37") {
		t.Fatalf("a 38-character project name: err = %v, want one naming the bound 37", err)
	}
}

// A gate reads the namespaces of every project that names it: the seed
// projects' together, by project name, and a customer's alone.
func TestAGateReadsTheNamespacesOfItsProjects(t *testing.T) {
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{
		"ai-software-factory-infra": {Objects: policy.ObjectsSeed, Namespaces: []string{"platform", "forgejo", "factory"}},
		"ai-software-factory-code":  {Objects: policy.ObjectsSeed, Namespaces: []string{"factory"}},
		"acme":                      {Objects: policy.ObjectsFactory, Namespaces: []string{"acme-staging", "acme-prod"}},
	}}
	for gate, want := range map[string][]string{
		"factory": {"factory", "platform", "forgejo"},
		"acme":    {"acme-staging", "acme-prod"},
		"nobody":  nil,
	} {
		if got := kernel.GateNamespaces(tree, gate); !slices.Equal(got, want) {
			t.Errorf("gate %s reads %q, want %q", gate, got, want)
		}
	}
}
