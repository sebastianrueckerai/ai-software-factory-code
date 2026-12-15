package main

import (
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// factoryd's default-deny egress resolves GitHub's API, which registration
// asks whether an import's source is empty and the exports call, and
// GitHub's git host, and admits each on 443 alone.
func TestEgressAdmitsTheGitHubAPI(t *testing.T) {
	gh := newRegistrar(nil, nil, nil, nil, "").GitHub
	for _, base := range []string{gh.API, gh.Git} {
		egressAdmits(t, base)
	}
}

func egressAdmits(t *testing.T, base string) {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Port() != "" {
		t.Fatalf("%v, %v: want https on its default port", u, err)
	}
	if resolves, admits := egressFor(t, u.Hostname()); !resolves || !admits {
		t.Fatalf("factoryd-egress: resolves %s %v, admits it on 443/TCP alone %v", u.Hostname(), resolves, admits)
	}
}

// egressFor is whether factoryd-egress's DNS rule resolves host and an
// FQDN rule admits it on 443/TCP alone, by matchName or matchPattern
// (Cilium's `*` is the characters of one DNS label).
func egressFor(t *testing.T, host string) (resolves, admits bool) {
	t.Helper()
	b, err := os.ReadFile("../../k8s/factoryd.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type name struct {
		MatchName    string `yaml:"matchName"`
		MatchPattern string `yaml:"matchPattern"`
	}
	type names []name
	type ports []struct {
		Ports []struct{ Port, Protocol string } `yaml:"ports"`
		Rules struct {
			DNS names `yaml:"dns"`
		} `yaml:"rules"`
	}
	has := func(ns names) bool {
		return slices.ContainsFunc(ns, func(n name) bool {
			if n.MatchPattern == "" {
				return n.MatchName == host
			}
			return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(n.MatchPattern), `\*`, "[-a-zA-Z0-9_]*") + "$").MatchString(host)
		})
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	for {
		var doc struct {
			Kind     string                `yaml:"kind"`
			Metadata struct{ Name string } `yaml:"metadata"`
			Spec     struct {
				Egress []struct {
					ToFQDNs names `yaml:"toFQDNs"`
					ToPorts ports `yaml:"toPorts"`
				} `yaml:"egress"`
			} `yaml:"spec"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if doc.Kind != "CiliumNetworkPolicy" || doc.Metadata.Name != "factoryd-egress" {
			continue
		}
		for _, rule := range doc.Spec.Egress {
			for _, p := range rule.ToPorts {
				resolves = resolves || has(p.Rules.DNS)
			}
			if has(rule.ToFQDNs) {
				admits = len(rule.ToPorts) == 1 && len(rule.ToPorts[0].Ports) == 1 &&
					rule.ToPorts[0].Ports[0].Port == "443" && rule.ToPorts[0].Ports[0].Protocol == "TCP"
			}
		}
	}
	return resolves, admits
}

// factoryd's ClusterRole lists the cluster's CronJobs and CNPG's
// ScheduledBackups for the Resources page and does nothing else with them.
func TestFactorydOnlyListsTheClustersJobs(t *testing.T) {
	b, err := os.ReadFile("../../k8s/factoryd.yaml")
	if err != nil {
		t.Fatal(err)
	}
	verbs := map[string][]string{}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	for {
		var doc struct {
			Kind     string                `yaml:"kind"`
			Metadata struct{ Name string } `yaml:"metadata"`
			Rules    []struct {
				APIGroups []string `yaml:"apiGroups"`
				Resources []string `yaml:"resources"`
				Verbs     []string `yaml:"verbs"`
			} `yaml:"rules"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		if doc.Kind != "ClusterRole" || doc.Metadata.Name != "factoryd" {
			continue
		}
		for _, r := range doc.Rules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					verbs[g+"/"+res] = append(verbs[g+"/"+res], r.Verbs...)
				}
			}
		}
	}
	for _, res := range []string{"batch/cronjobs", "postgresql.cnpg.io/scheduledbackups"} {
		if !slices.Equal(verbs[res], []string{"list"}) {
			t.Errorf("factoryd's ClusterRole grants %v on %s, want [list]", verbs[res], res)
		}
	}
}

// deployment_health reads pods, events, ReplicaSets and Deployments. A seed namespace binds
// factoryd-health and a registered project factoryd-project, and both hold those reads alone,
// with no log, exec or attach and no writes.
func TestDeploymentHealthReadsThroughARoleOfReadsOnly(t *testing.T) {
	b, err := os.ReadFile("../../k8s/factoryd.yaml")
	if err != nil {
		t.Fatal(err)
	}
	verbs := map[string]map[string][]string{}
	var bound string
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	for {
		var doc struct {
			Kind     string                           `yaml:"kind"`
			Metadata struct{ Name, Namespace string } `yaml:"metadata"`
			RoleRef  struct{ Kind, Name string }      `yaml:"roleRef"`
			Subjects []struct{ Kind, Name, Namespace string }
			Rules    []struct {
				APIGroups []string `yaml:"apiGroups"`
				Resources []string `yaml:"resources"`
				Verbs     []string `yaml:"verbs"`
			} `yaml:"rules"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		switch {
		case doc.Kind == "RoleBinding" && doc.Metadata.Namespace == "factory" && doc.RoleRef.Name == "factoryd-project":
			t.Errorf("RoleBinding %s binds factoryd-project in the seed namespace factory", doc.Metadata.Name)
		case doc.Kind == "RoleBinding" && doc.Metadata.Name == "factoryd-health" && doc.Metadata.Namespace == "factory" &&
			len(doc.Subjects) == 1 && doc.Subjects[0].Kind == "ServiceAccount" && doc.Subjects[0].Name == "factoryd" && doc.Subjects[0].Namespace == "factory":
			bound = doc.RoleRef.Kind + "/" + doc.RoleRef.Name
		case doc.Kind == "ClusterRole" && (doc.Metadata.Name == "factoryd-health" || doc.Metadata.Name == "factoryd-project"):
			v := map[string][]string{}
			for _, r := range doc.Rules {
				for _, g := range r.APIGroups {
					for _, res := range r.Resources {
						v[g+"/"+res] = append(v[g+"/"+res], r.Verbs...)
					}
				}
			}
			verbs[doc.Metadata.Name] = v
		}
	}
	if bound != "ClusterRole/factoryd-health" {
		t.Errorf("RoleBinding factoryd-health in factory for ServiceAccount factoryd binds %q, want ClusterRole/factoryd-health", bound)
	}
	reads := map[string][]string{"/pods": {"get", "list"}, "/events": {"get", "list"}, "apps/replicasets": {"get", "list"}, "apps/deployments": {"get", "list"}}
	if got := verbs["factoryd-health"]; !maps.EqualFunc(got, reads, func(a, b []string) bool { return slices.Equal(slices.Sorted(slices.Values(a)), b) }) {
		t.Errorf("ClusterRole factoryd-health grants %v, want exactly %v", got, reads)
	}
	project := verbs["factoryd-project"]
	for res := range reads {
		for _, v := range []string{"get", "list"} {
			if !slices.Contains(project[res], v) {
				t.Errorf("factoryd-project lacks %s on %s: %v", v, res, project[res])
			}
		}
		for _, v := range []string{"create", "update", "patch", "delete", "deletecollection"} {
			if slices.Contains(project[res], v) {
				t.Errorf("factoryd-project may %s %s", v, res)
			}
		}
	}
	for _, res := range []string{"/pods/log", "/pods/exec", "/pods/attach"} {
		if len(project[res]) != 0 {
			t.Errorf("factoryd-project grants %v on %s", project[res], res)
		}
	}
}

// factoryd suspends and resumes the factory's own Kustomization while a plan is open on main.
// A Role in flux-system grants get and patch on that one Kustomization, bound to factoryd
// alone, and the admission policy admits the change by its own case.
func TestFactorydMaySuspendItsKustomization(t *testing.T) {
	b, err := os.ReadFile("../../k8s/factoryd.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type rule struct {
		APIGroups     []string `yaml:"apiGroups"`
		Resources     []string `yaml:"resources"`
		Verbs         []string `yaml:"verbs"`
		ResourceNames []string `yaml:"resourceNames"`
	}
	type ref struct{ APIGroup, Kind, Name string }
	type subject struct{ Kind, Name, Namespace string }
	var role []rule
	var roleRef *ref
	var subjects []subject
	var suspendRule string
	var validations []string
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	for {
		var doc struct {
			Kind     string                           `yaml:"kind"`
			Metadata struct{ Name, Namespace string } `yaml:"metadata"`
			Rules    []rule                           `yaml:"rules"`
			RoleRef  struct {
				APIGroup string `yaml:"apiGroup"`
				Kind     string `yaml:"kind"`
				Name     string `yaml:"name"`
			} `yaml:"roleRef"`
			Subjects []subject `yaml:"subjects"`
			Spec     struct {
				Variables   []struct{ Name, Expression string } `yaml:"variables"`
				Validations []struct{ Expression string }       `yaml:"validations"`
			} `yaml:"spec"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		switch {
		case doc.Kind == "Role" && doc.Metadata.Name == "factoryd-flux" && doc.Metadata.Namespace == "flux-system":
			role = doc.Rules
		case doc.Kind == "RoleBinding" && doc.Metadata.Name == "factoryd-flux" && doc.Metadata.Namespace == "flux-system":
			roleRef = &ref{doc.RoleRef.APIGroup, doc.RoleRef.Kind, doc.RoleRef.Name}
			subjects = doc.Subjects
		case doc.Kind == "ValidatingAdmissionPolicy" && doc.Metadata.Name == "factoryd-task-namespaces":
			for _, v := range doc.Spec.Variables {
				if v.Name == "factorySuspend" {
					suspendRule = v.Expression
				}
			}
			for _, v := range doc.Spec.Validations {
				validations = append(validations, v.Expression)
			}
		}
	}
	want := []rule{{APIGroups: []string{"kustomize.toolkit.fluxcd.io"}, Resources: []string{"kustomizations"}, Verbs: []string{"get", "patch"}, ResourceNames: []string{"factory"}}}
	if !slices.EqualFunc(role, want, func(a, b rule) bool {
		return slices.Equal(a.APIGroups, b.APIGroups) && slices.Equal(a.Resources, b.Resources) && slices.Equal(a.Verbs, b.Verbs) && slices.Equal(a.ResourceNames, b.ResourceNames)
	}) {
		t.Errorf("Role flux-system/factoryd-flux rules %+v, want exactly %+v", role, want)
	}
	if roleRef == nil || *roleRef != (ref{"rbac.authorization.k8s.io", "Role", "factoryd-flux"}) {
		t.Errorf("RoleBinding flux-system/factoryd-flux roleRef %+v, want Role factoryd-flux", roleRef)
	}
	if !slices.Equal(subjects, []subject{{"ServiceAccount", "factoryd", "factory"}}) {
		t.Errorf("RoleBinding flux-system/factoryd-flux subjects %+v, want ServiceAccount factory/factoryd alone", subjects)
	}
	// the API-server case (register_k3s_test.go) proves the rule; CI, with
	// no API server, checks it still names the Flux API group and keeps
	// the owner references and finalizers
	for _, clause := range []string{
		"request.kind.group == 'kustomize.toolkit.fluxcd.io'",
		"object.metadata.ownerReferences == oldObject.metadata.ownerReferences",
		"object.metadata.finalizers == oldObject.metadata.finalizers",
	} {
		if !strings.Contains(suspendRule, clause) {
			t.Errorf("policy factoryd-task-namespaces' variable factorySuspend lacks %s: %q", clause, suspendRule)
		}
	}
	var first, kustomization bool
	for i, v := range validations {
		named := strings.Contains(v, "variables.factorySuspend")
		first = first || i == 0 && named
		kustomization = kustomization || strings.HasPrefix(v, "variables.kind != 'Kustomization'") && named
	}
	if !first || !kustomization {
		t.Errorf("variables.factorySuspend in the first validation %v, in the Kustomization rule %v; want both", first, kustomization)
	}
}
