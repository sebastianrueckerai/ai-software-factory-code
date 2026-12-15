package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func demoProject() kernel.Project {
	return kernel.Project{Name: "demo-app", Repository: "demo-app/demo-app", MergeRule: "auto", Objects: "factory", Agents: "coder", File: true,
		Namespaces: []string{"demo-staging", "demo-prod"},
		Environments: []kernel.Environment{
			{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.aisoftwarefactory.world"},
			{Namespace: "demo-prod", Path: "deploy/prod", Hostname: "demo.aisoftwarefactory.world"}},
		Quota:   policy.Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"},
		Secrets: []string{"demo-write-token/token"},
		Process: "maintenance", Tracks: maintenanceTracks}
}

// The tracks of the maintenance process: it builds every card directly.
var maintenanceTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}
