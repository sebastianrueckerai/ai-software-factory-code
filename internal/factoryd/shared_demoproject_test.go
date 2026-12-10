package factoryd

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func demoProject() Project {
	return Project{Name: "demo-app", Repository: "demo-app/demo-app", MergeRule: "auto", Objects: "factory", Agents: "coder", File: true,
		Namespaces: []string{"demo-staging", "demo-prod"},
		Environments: []Environment{
			{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.aisoftwarefactory.world"},
			{Namespace: "demo-prod", Path: "deploy/prod", Hostname: "demo.aisoftwarefactory.world"}},
		Quota:   policy.Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"},
		Secrets: []string{"demo-write-token/token"},
		Process: "maintenance", Tracks: maintenanceTracks}
}

// demoFile is demoProject's projects/demo-app.yaml.
const demoFile = `autonomy: autonomous
repository: demo-app/demo-app
merge_rule: auto
objects: factory
agents: coder
process: maintenance
namespaces: [demo-staging, demo-prod]
environments:
  - {namespace: demo-staging, path: deploy/staging, hostname: demo-staging.aisoftwarefactory.world}
  - {namespace: demo-prod, path: deploy/prod, hostname: demo.aisoftwarefactory.world}
quota: {cpu: "2", memory: 4Gi, storage: 10Gi}
secrets: [demo-write-token/token]
envelope: {monthly_eur: 5, server_types: [cx23], max_count: 1, max_lease_hours: 2, volume_max_gb: 0}
egress: [api.example.com]
`

// codeFile is the factory's own code as a seed project agents work on.
const codeFile = `repository: sf/ai-software-factory-code
merge_rule: human
objects: seed
agents: coder
process: maintenance
namespaces: [factory]
tokens: {read: forgejo-ci-registrar, actions: forgejo-ci-registrar, merge: forgejo-merge}
`

// projectTree is testTree with the code and demo-app files beside infra's.
func projectTree(t *testing.T) policy.Tree {
	t.Helper()
	files := testFiles(testPolicyYAML)
	for name, body := range map[string]string{"ai-software-factory-code": codeFile, "demo-app": demoFile} {
		files["projects/"+name+".yaml"] = []byte(policy.Header("projects/"+name+".yaml") + "\n" + body)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
