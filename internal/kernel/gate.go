package kernel

import (
	"maps"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// FactoryGate is the gate name of every objects: seed project: the
// factory's own projects share one gate.
const FactoryGate = "factory"

// The ports of a gate's Service: kubectl proxy, git daemon, pgbouncer and
// the SigNoz proxy.
const (
	GateKubePort   = 8001
	GateGitPort    = 9418
	GatePGPort     = 6432
	GateSigNozPort = 8080
)

// GateNamespace is the namespace of project's gate, which no project lists.
func GateNamespace(project string) string { return "factory-agents-gate-" + project }

// GateService is the cluster address of project's gate.
func GateService(project string) string {
	return "gate." + GateNamespace(project) + ".svc.cluster.local"
}

// GateName is the name of the project's gate: the factory's for a seed
// project, else the project's own name.
func (p Project) GateName() string {
	if p.Objects == policy.ObjectsSeed {
		return FactoryGate
	}
	return p.Name
}

// GateNamespaces are the namespaces the gate named gate reads: those of
// every project of tree whose file gives it, projects by name, each in its
// file's order, none twice. The seed projects share the factory's gate.
func GateNamespaces(tree policy.Tree, gate string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(tree.Projects)) {
		c := tree.Projects[name]
		if (Project{Name: name, Objects: c.Objects}).GateName() != gate {
			continue
		}
		for _, ns := range c.Namespaces {
			if !slices.Contains(out, ns) {
				out = append(out, ns)
			}
		}
	}
	return out
}
