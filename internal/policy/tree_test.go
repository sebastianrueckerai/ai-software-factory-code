package policy_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"
)

// Parse decodes a policy.yaml body as ParseTree does, without the schema.
func Parse(b []byte) (policy.Document, error) {
	var d policy.Document
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("policy: %w", err)
	}
	if err := d.Validate(); err != nil {
		return d, fmt.Errorf("policy: %w", err)
	}
	return d, nil
}

func fixtureTree(t *testing.T) map[string][]byte {
	t.Helper()
	files, err := policy.ReadDir("testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestParseTreeAccepts(t *testing.T) {
	files := fixtureTree(t)
	if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, []string{"policy.yaml", "processes/maintenance.yaml", "processes/spec.yaml", "projects/ai-software-factory-code.yaml", "projects/ai-software-factory-infra.yaml", "projects/demo-app.yaml", "projects/linkshort.yaml", "routines/audit.md",
		"templates/ts-go/.forgejo/issue_template/bug.yaml", "templates/ts-go/.forgejo/issue_template/improvement.yaml", "templates/ts-go/.forgejo/roll.sh",
		"templates/ts-go/.forgejo/workflows/ci.yml", "templates/ts-go/.forgejo/workflows/pr.yml", "templates/ts-go/.gitignore", "templates/ts-go/AGENTS.md",
		"templates/ts-go/deploy/base/kustomization.yaml", "templates/ts-go/deploy/staging/kustomization.yaml", "templates/ts-go/factory/images.yaml"}) {
		t.Fatalf("ReadDir keys = %v", got)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	want := policy.Limits{Sessions: 3, AgentTime: 20 * time.Minute, SupervisorTimeout: 6 * time.Minute, StrongerAfter: 1, Steps: 200, NudgeAfter: 3, Nudges: 1}
	if tree.Document.Limits != want {
		t.Fatalf("limits = %+v, want %+v", tree.Document.Limits, want)
	}
	if tree.Document.Bound("GateReproduction") != 30*time.Minute {
		t.Fatalf("GateReproduction bound = %s", tree.Document.Bound("GateReproduction"))
	}
	if got := slices.Sorted(maps.Keys(tree.Projects)); !slices.Equal(got, []string{"ai-software-factory-code", "ai-software-factory-infra", "demo-app", "linkshort"}) {
		t.Fatalf("projects = %v", got)
	}
	demo := tree.Projects["demo-app"]
	if demo.Repository != "demo-app/demo-app" || demo.MergeRule != policy.MergeHuman || demo.Objects != policy.ObjectsFactory || demo.Agents != policy.AgentsCoder ||
		len(demo.Environments) != 2 || demo.Environments[0].Hostname != "demo-staging.example.org" || demo.Quota == nil || demo.Quota.Memory != "4Gi" {
		t.Fatalf("demo-app = %+v", demo)
	}
	if infra := tree.Projects["ai-software-factory-infra"]; infra.Objects != policy.ObjectsSeed || infra.Agents != policy.AgentsNone || infra.Quota != nil ||
		*infra.Tokens != (policy.SeedTokens{Read: policy.SecretConfig, Actions: policy.SecretChat, Merge: policy.SecretMerge, Gate: policy.SecretGate, Chat: policy.SecretChat}) {
		t.Fatalf("infra = %+v", infra)
	}
	if code := tree.Projects["ai-software-factory-code"]; *code.Tokens != (policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge, Gate: policy.SecretGate, Chat: policy.SecretChat}) || !code.Audit {
		t.Fatalf("code = %+v", code)
	}
	if demo.Audit || tree.Document.FactoryModel([]string{policy.ClassCoder}, policy.PurposeAudit) != "big" || tree.Document.Bound("GateAudit") != 20*time.Minute {
		t.Fatalf("demo-app audit %v, audit model %q, bound %s", demo.Audit, tree.Document.FactoryModel([]string{policy.ClassCoder}, policy.PurposeAudit), tree.Document.Bound("GateAudit"))
	}
	if demo.WorkInProgress != 2 || tree.WorkInProgressOf("demo-app/demo-app") != 2 || tree.WorkInProgressOf("no-such/repo") != policy.DefaultWorkInProgress {
		t.Fatalf("work_in_progress: demo-app %d, of demo-app %d, of none %d (default %d)",
			demo.WorkInProgress, tree.WorkInProgressOf("demo-app/demo-app"), tree.WorkInProgressOf("no-such/repo"), policy.DefaultWorkInProgress)
	}
	var names []string
	for _, s := range tree.Processes["maintenance"].Stages {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"screening", "checks", "policy", "migration", "reproduction", "review", "audit", "approval", "merge"}) {
		t.Fatalf("stages = %v", names)
	}
	if s := tree.Processes["maintenance"].Stages[0]; !s.Enabled || s.When != policy.WhenOutsider || s.OnFindings != policy.FindingsHuman {
		t.Fatalf("screening = %+v", s)
	}
	// the stored form: the tree round-trips through JSON unchanged
	b, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	var back policy.Tree
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, tree) {
		t.Fatalf("JSON round trip = %+v, %v", back, err)
	}
	if err := back.Validate(); err != nil {
		t.Fatalf("stored tree does not validate: %v", err)
	}
}

func TestParseTreeRejects(t *testing.T) {
	edit := func(file, old, new string) func(map[string][]byte) {
		return func(f map[string][]byte) {
			if !strings.Contains(string(f[file]), old) {
				panic(file + " lacks " + old)
			}
			f[file] = []byte(strings.Replace(string(f[file]), old, new, 1))
		}
	}
	for name, tc := range map[string]struct {
		change func(map[string][]byte)
		want   string
	}{
		"no month cap": {edit("policy.yaml", "  month_eur: 50\n", ""), "month_eur"},
		"second document": {func(f map[string][]byte) {
			f["projects/ai-software-factory-infra.yaml"] = append(f["projects/ai-software-factory-infra.yaml"], "---\nagents: coder\n"...)
		}, "projects/ai-software-factory-infra.yaml: more than one YAML document"},
		"invalid objects":       {edit("projects/ai-software-factory-infra.yaml", "objects: seed", "objects: flux"), `projects/ai-software-factory-infra.yaml: project ai-software-factory-infra: objects "flux": want one of [factory seed]`},
		"invalid agents":        {edit("projects/ai-software-factory-infra.yaml", "agents: none", "agents: all"), `project ai-software-factory-infra: agents "all"`},
		"stage enabled missing": {edit("processes/spec.yaml", "{name: review, on_findings: agent, enabled: true}", "{name: review, on_findings: agent}"), "processes/spec.yaml: schema:"},
		"no limits":             {edit("policy.yaml", "limits:\n  sessions: 3\n  agent_time: 20m\n  supervisor_timeout: 6m\n  stronger_after: 1\n  steps: 200\n  nudge_after: 3\n  nudges: 1\n", ""), "limits.sessions must be positive"},
		"limit missing":         {edit("policy.yaml", "  stronger_after: 1\n", ""), "policy.yaml: schema:"},
		"an alias without an output limit": {edit("policy.yaml", "big: 24576, ", ""),
			"policy.yaml: prices.max_output_tokens: big has no output limit; every alias a class or the chat calls needs one"},
		"the small class without an output limit": {edit("policy.yaml", "small: 24576, ", ""),
			"policy.yaml: prices.max_output_tokens: small has no output limit; every alias a class or the chat calls needs one"},
		"a premium chat without its output limit": {edit("policy.yaml", "budget:\n", "chat: {model: premium}\nbudget:\n"),
			"policy.yaml: prices.max_output_tokens: premium has no output limit; every alias a class or the chat calls needs one"},
		"a premium wake without its output limit": {edit("policy.yaml", "budget:\n", "chat: {wake_model: premium}\nbudget:\n"),
			"policy.yaml: prices.max_output_tokens: premium has no output limit; every alias a class or the chat calls needs one"},
		"a negative premium cap": {edit("policy.yaml", "  month_eur: 50\n", "  month_eur: 50\n  premium_month_eur: -1\n"),
			"policy: budget.premium_month_eur must not be negative (0: premium has no cap of its own)"},
		"a routing block": {edit("policy.yaml", "budget:\n", "routing: {slow_seconds_per_1000_tokens: 30}\nbudget:\n"),
			"field routing not found in type policy.Document"},
		"a chat window": {edit("policy.yaml", "budget:\n", "chat: {window: 40000}\nbudget:\n"),
			"field window not found in type policy.ChatConfig; chat.window is gone: chat.compact_at is the context in tokens past which a thread compacts before its turn"},
		"a part's lane": {edit("projects/ai-software-factory-infra.yaml", "objects: seed\n", "objects: seed\nparts: [{name: cache, lane: alone, paths: [k8s/cache]}]\n"),
			"field lane not found in type policy.Part; lane is gone: the factory merges and judges every part's move. by_hand: true names a part that a human moves"},
		"a part's after": {edit("projects/ai-software-factory-infra.yaml", "objects: seed\n", "objects: seed\nparts: [{name: cache, after: look, paths: [k8s/cache]}]\n"),
			"field after not found in type policy.Part; after is gone: the factory does the part's move and its judgment, so no human reads it. Leave it out"},
		"a session model on a code class": {edit("policy.yaml", "    session: code\n", "    session: code\n    session_model: big\n"),
			`policy.yaml: classes.coder: session_model "big": a code session runs on factoryd's ladder, only a plan or report class names its model`},
		"a session model the class may not call": {edit("policy.yaml", "    session: plan\n", "    session: plan\n    session_model: premium\n"),
			`policy.yaml: classes.planner: session_model "premium" is not one of its models [small big]`},
		"objects of a repository that no project has": {func(f map[string][]byte) {
			s := string(f["policy.yaml"])
			block := strings.ReplaceAll(infraRisk, "sf/ai-software-factory-infra", "sf/ai-software-factory-infar")
			f["policy.yaml"] = []byte(s[:strings.Index(s, "risk:")] + block + s[strings.Index(s, "envelope_default:"):])
		}, "policy.yaml: risk.objects.repository sf/ai-software-factory-infar is the repository of no file in projects/"},
		"limit not a duration":        {edit("policy.yaml", "agent_time: 20m", "agent_time: twenty"), "policy.yaml: yaml:"},
		"supervisor timeout too long": {edit("policy.yaml", "supervisor_timeout: 6m", "supervisor_timeout: 20m"), "limits.supervisor_timeout must lie between 30s and 15m0s"},
		"no header":                   {edit("policy.yaml", "# yaml-language-server: $schema=schema/policy.schema.json\n", ""), "policy.yaml: the first line must be # yaml-language-server: $schema=schema/policy.schema.json"},
		"project header path":         {edit("projects/ai-software-factory-infra.yaml", "../schema/", "schema/"), "projects/ai-software-factory-infra.yaml: the first line must be # yaml-language-server: $schema=../schema/project.schema.json"},
		"unknown file":                {func(f map[string][]byte) { f["notes.txt"] = []byte("hi") }, `unknown file "notes.txt"`},
		"nested project":              {func(f map[string][]byte) { f["projects/x/y.yaml"] = f["projects/ai-software-factory-infra.yaml"] }, `unknown file "projects/x/y.yaml"`},
		"bad project name":            {func(f map[string][]byte) { f["projects/Infra_2.yaml"] = f["projects/ai-software-factory-infra.yaml"] }, "project Infra_2: the file name"},
		"no policy":                   {func(f map[string][]byte) { delete(f, "policy.yaml") }, "policy.yaml is missing"},
		"seed without tokens":         {edit("projects/ai-software-factory-infra.yaml", "tokens: {read: forgejo-config, actions: forgejo-chat, merge: forgejo-merge, gate: forgejo-gate, chat: forgejo-chat}\n", ""), "project ai-software-factory-infra: objects seed: tokens.read names the secret"},
		"seed coder without merge":    {edit("projects/ai-software-factory-code.yaml", ", merge: forgejo-merge", ""), "project ai-software-factory-code: objects seed with agents coder: tokens.actions and tokens.merge"},
		"seed names the projects token": {edit("projects/ai-software-factory-infra.yaml", "read: forgejo-config", "read: forgejo-projects"),
			`project ai-software-factory-infra: tokens.read "forgejo-projects": want one of [forgejo-ci-registrar forgejo-merge forgejo-config]`},
		"seed with environments": {edit("projects/ai-software-factory-infra.yaml", "agents: none\n", "agents: none\nnamespaces: [x]\nenvironments: [{namespace: x, path: deploy}]\n"),
			"project ai-software-factory-infra: objects seed: environments, quota and secrets are registration's"},
		"factory with tokens":          {edit("projects/demo-app.yaml", "agents: coder\n", "agents: coder\ntokens: {read: forgejo-config}\n"), "project demo-app: objects factory: tokens are registration's"},
		"negative work_in_progress":    {edit("projects/demo-app.yaml", "work_in_progress: 2", "work_in_progress: -1"), "project demo-app: work_in_progress -1: a count of cards"},
		"factory not its organisation": {edit("projects/demo-app.yaml", "repository: demo-app/demo-app", "repository: demo/app"), `project demo-app: objects factory: repository "demo/app": a project is its own organisation`},
		"factory in a reserved namespace": {edit("projects/demo-app.yaml", "namespaces: [demo-staging, demo-prod]", "namespaces: [demo-staging, demo-prod, platform]"),
			`project demo-app: objects factory: namespace "platform" is the cluster's or the factory's`},
		"factory project named sf": {func(f map[string][]byte) {
			f["projects/sf.yaml"] = []byte(strings.ReplaceAll(string(f["projects/demo-app.yaml"]), "demo-app", "sf"))
			delete(f, "projects/demo-app.yaml")
		}, "project sf: objects factory: the name is its Forgejo organisation's"},
		"bad deploy path":           {edit("projects/demo-app.yaml", "path: deploy/prod", "path: ../prod"), `environment demo-prod: path "../prod"`},
		"environment elsewhere":     {edit("projects/demo-app.yaml", "{namespace: demo-prod, path", "{namespace: demo-qa, path"), `environment "demo-qa": not one of the project's namespaces`},
		"bad hostname":              {edit("projects/demo-app.yaml", "hostname: demo-staging.example.org", "hostname: Demo_Staging"), `hostname "Demo_Staging"`},
		"bad secret":                {edit("projects/demo-app.yaml", "secrets: [demo-write-token/token]", "secrets: [token]"), `secret "token": want secret-name/key`},
		"bad notify":                {edit("projects/demo-app.yaml", "agents: coder\n", "agents: coder\nnotify: [a b]\n"), `notify "a b": not a Forgejo user name`},
		"bad envelope":              {edit("projects/demo-app.yaml", "envelope: {monthly_eur: 5", "envelope: {monthly_eur: 0"), "project demo-app: envelope.monthly_eur must be positive"},
		"bad standing":              {edit("projects/demo-app.yaml", "standing: {monthly_eur: 3", "standing: {monthly_eur: -3"), "project demo-app: standing.monthly_eur must not be negative"},
		"one repository, two files": {func(f map[string][]byte) { f["projects/infra2.yaml"] = f["projects/ai-software-factory-infra.yaml"] }, "project infra2: repository sf/ai-software-factory-infra is project ai-software-factory-infra's"},
		"one namespace, two files":  {edit("projects/ai-software-factory-infra.yaml", "agents: none\n", "agents: none\nnamespaces: [demo-prod]\n"), "project demo-app: namespace demo-prod is project ai-software-factory-infra's"},
		"empty project": {func(f map[string][]byte) {
			f["projects/ai-software-factory-infra.yaml"] = []byte("# yaml-language-server: $schema=../schema/project.schema.json\n")
		}, "projects/ai-software-factory-infra.yaml: empty document"},
	} {
		t.Run(name, func(t *testing.T) {
			files := fixtureTree(t)
			tc.change(files)
			_, err := policy.ParseTree(files)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A project file may only tighten what policy.yaml bounds: each quota, envelope and
// standing value at most the policy's, each server type one the policy lists. An equal
// value in other units passes.
func TestParseTreeStricterWins(t *testing.T) {
	for name, tc := range map[string]struct{ old, new, want string }{
		"quota cpu":            {`cpu: "2"`, `cpu: "8"`, `project demo-app: quota.cpu "8" is looser than policy.yaml's project_default.quota.cpu "4"`},
		"quota cpu in milli":   {`cpu: "2"`, `cpu: 4001m`, `project demo-app: quota.cpu "4001m" is looser than policy.yaml's project_default.quota.cpu "4"`},
		"quota memory":         {`memory: 4Gi`, `memory: 9Gi`, `project demo-app: quota.memory "9Gi" is looser than policy.yaml's project_default.quota.memory "8Gi"`},
		"quota storage":        {`storage: 10Gi`, `storage: 21Gi`, `project demo-app: quota.storage "21Gi" is looser than policy.yaml's project_default.quota.storage "20Gi"`},
		"envelope monthly":     {`envelope: {monthly_eur: 5`, `envelope: {monthly_eur: 11`, "project demo-app: envelope.monthly_eur 11 is looser than policy.yaml's envelope_default.monthly_eur 10"},
		"envelope server type": {`server_types: [cx23], max_count: 1`, `server_types: [cx23, cx53], max_count: 1`, "project demo-app: envelope.server_types lists cx53, which policy.yaml's envelope_default.server_types does not"},
		"envelope count":       {`max_count: 1, max_lease_hours`, `max_count: 3, max_lease_hours`, "project demo-app: envelope.max_count 3 is looser than policy.yaml's envelope_default.max_count 2"},
		"envelope lease":       {`max_lease_hours: 2`, `max_lease_hours: 5`, "project demo-app: envelope.max_lease_hours 5 is looser than policy.yaml's envelope_default.max_lease_hours 4"},
		"envelope volume":      {`volume_max_gb: 0`, `volume_max_gb: 30`, "project demo-app: envelope.volume_max_gb 30 is looser than policy.yaml's envelope_default.volume_max_gb 20"},
		"standing monthly":     {`standing: {monthly_eur: 3`, `standing: {monthly_eur: 6`, "project demo-app: standing.monthly_eur 6 is looser than policy.yaml's project_default.standing.monthly_eur 5"},
		"standing server type": {`server_types: [cx33]`, `server_types: [cx33, cpx51]`, "project demo-app: standing.server_types lists cpx51, which policy.yaml's project_default.standing.server_types does not"},
		"standing count":       {`server_types: [cx33], max_count: 1`, `server_types: [cx33], max_count: 3`, "project demo-app: standing.max_count 3 is looser than policy.yaml's project_default.standing.max_count 2"},
	} {
		t.Run(name, func(t *testing.T) {
			files := fixtureTree(t)
			f := string(files["projects/demo-app.yaml"])
			if !strings.Contains(f, tc.old) {
				t.Fatalf("demo-app.yaml lacks %s", tc.old)
			}
			files["projects/demo-app.yaml"] = []byte(strings.Replace(f, tc.old, tc.new, 1))
			if _, err := policy.ParseTree(files); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct{ old, new string }{
		"equal values":         {`quota: {cpu: "2", memory: 4Gi, storage: 10Gi}`, `quota: {cpu: "4", memory: 8Gi, storage: 20Gi}`},
		"equal in other units": {`quota: {cpu: "2", memory: 4Gi, storage: 10Gi}`, `quota: {cpu: 4000m, memory: 8192Mi, storage: 20480Mi}`},
		"the whole envelope":   {`envelope: {monthly_eur: 5, server_types: [cx23], max_count: 1, max_lease_hours: 2, volume_max_gb: 0}`, `envelope: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}`},
		"the whole standing":   {`standing: {monthly_eur: 3, server_types: [cx33], max_count: 1}`, `standing: {monthly_eur: 5, server_types: [cx23, cx33], max_count: 2}`},
	} {
		t.Run(name, func(t *testing.T) {
			files := fixtureTree(t)
			f := string(files["projects/demo-app.yaml"])
			if !strings.Contains(f, tc.old) {
				t.Fatalf("demo-app.yaml lacks %s", tc.old)
			}
			files["projects/demo-app.yaml"] = []byte(strings.Replace(f, tc.old, tc.new, 1))
			tree, err := policy.ParseTree(files)
			if err != nil {
				t.Fatal(err)
			}
			if err := tree.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
	// a tree read back from Postgres is held to the same bound
	files := fixtureTree(t)
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	p := tree.Projects["demo-app"]
	p.Quota = &policy.Quota{CPU: "5", Memory: "1Gi", Storage: "1Gi"}
	tree.Projects["demo-app"] = p
	if err := tree.Validate(); err == nil || !strings.Contains(err.Error(), `quota.cpu "5" is looser`) {
		t.Fatalf("Validate = %v, want the looser quota refused", err)
	}
}

// The tree holds regular files only: a symbolic link is refused, as the
// loader refuses one in Forgejo, not skipped.
func TestReadDirRefusesSymbolicLinks(t *testing.T) {
	dir := t.TempDir()
	for name, b := range fixtureTree(t) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := policy.ReadDir(dir); err != nil {
		t.Fatalf("regular tree: %v", err)
	}
	if err := os.Symlink("demo-app.yaml", filepath.Join(dir, "projects", "demo.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.ReadDir(dir); err == nil || !strings.Contains(err.Error(), "projects/demo.yaml: the tree holds regular files only") {
		t.Fatalf("ReadDir with a symbolic link = %v", err)
	}
}

func resolvedSchema(t *testing.T, name string) *jsonschema.Resolved {
	t.Helper()
	schemas, err := policy.Schemas()
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(schemas[name], &s); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return r
}

func yamlInstance(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	j, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(j, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every fixture file validates against the schema of its kind, as an
// editor would check it, and a broken one does not.
func TestSchemaRoundTrip(t *testing.T) {
	files := fixtureTree(t)
	kindOf := func(file string) string {
		switch path.Dir(file) {
		case "projects":
			return "project.schema.json"
		case "processes":
			return "process.schema.json"
		}
		return strings.TrimSuffix(file, ".yaml") + ".schema.json"
	}
	for file, b := range files {
		if strings.HasPrefix(file, policy.DirTemplates+"/") || path.Dir(file) == policy.DirRoutines {
			continue
		}
		if err := resolvedSchema(t, kindOf(file)).Validate(yamlInstance(t, b)); err != nil {
			t.Errorf("%s against %s: %v", file, kindOf(file), err)
		}
	}
	for name, tc := range map[string]struct{ file, old, new string }{
		"invalid enum":         {"processes/spec.yaml", "on_findings: fail", "on_findings: maybe"},
		"invalid stage name":   {"processes/spec.yaml", "name: review", "name: lint"},
		"invalid predicate":    {"processes/spec.yaml", "when: outsider", "when: insider"},
		"unknown key":          {"projects/ai-software-factory-infra.yaml", "agents: none", "agents: none\nowner: me"},
		"required key missing": {"projects/ai-software-factory-infra.yaml", "objects: seed\n", ""},
		"wrong type":           {"policy.yaml", "sessions: 3", "sessions: three"},
		"not a duration":       {"policy.yaml", "agent_time: 20m", "agent_time: 20"},
		"unknown tool":         {"policy.yaml", "escalate: {}", "firecrawl: {}"},
		"unknown bound":        {"policy.yaml", "GateReproduction: 1800", "Lunch: 1800"},
		"invalid outcome":      {"policy.yaml", "outcome: auto", "outcome: maybe"},
		"invalid merge rule":   {"projects/demo-app.yaml", "merge_rule: human", "merge_rule: sometimes"},
		"wrong version":        {"policy.yaml", "version: 1", "version: 2"},
	} {
		t.Run(name, func(t *testing.T) {
			b := strings.Replace(string(files[tc.file]), tc.old, tc.new, 1)
			if b == string(files[tc.file]) {
				t.Fatalf("%s lacks %q", tc.file, tc.old)
			}
			if err := resolvedSchema(t, kindOf(tc.file)).Validate(yamlInstance(t, []byte(b))); err == nil {
				t.Fatalf("%s: the broken file validates", tc.file)
			}
		})
	}
}

// The scan's call analysis is off unless a project's file turns it on, and
// its schema entry carries the description.
func TestScanCallAnalysisSettingDefaultsOffAndHasASchemaDescription(t *testing.T) {
	files := fixtureTree(t)
	tree, err := policy.ParseTree(files)
	if err != nil || tree.Projects["demo-app"].ScanCallAnalysis {
		t.Fatalf("demo-app scan_call_analysis = %v, %v, want false", tree.Projects["demo-app"].ScanCallAnalysis, err)
	}
	files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], "scan_call_analysis: true\n"...)
	if tree, err = policy.ParseTree(files); err != nil || !tree.Projects["demo-app"].ScanCallAnalysis {
		t.Fatalf("demo-app scan_call_analysis = %v, %v, want true", tree.Projects["demo-app"].ScanCallAnalysis, err)
	}
	schemas, err := policy.Schemas()
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties map[string]struct{ Type, Description string }
	}
	if err := json.Unmarshal(schemas["project.schema.json"], &s); err != nil {
		t.Fatal(err)
	}
	const want = "The vulnerability scan follows the calls from this project's Go code into its dependencies and says for each finding whether the code reaches the vulnerable function. It needs the factory's Go module proxy."
	if got := s.Properties["scan_call_analysis"]; got.Type != "boolean" || got.Description != want {
		t.Fatalf("schema entry = %+v", got)
	}
}

// A project's accepted vulnerabilities each have an ID, a reason, the day a
// human accepted it and the day that ends, at most a year later. An entry
// whose day passed stays valid, since a stored configuration is judged again
// at each start. A refusal says what to write.
func TestAcceptedVulnerabilitiesParseAndRefuseEachFault(t *testing.T) {
	parse := func(entries string) (policy.ProjectConfig, error) {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], "accepted_vulnerabilities:\n"+entries...)
		tree, err := policy.ParseTree(files)
		return tree.Projects["demo-app"], err
	}
	entry := func(id, reason, accepted, until string) string {
		return "  - {id: " + id + ", reason: " + reason + ", accepted: " + accepted + ", until: " + until + "}\n"
	}
	p, err := parse(entry("GHSA-1", "The retry is off", "2024-02-29", "2025-03-01") + entry("GO-2", "Never called", "2026-01-05", "2026-01-06"))
	if err != nil {
		t.Fatal(err)
	}
	one := policy.AcceptedVulnerability{ID: "GHSA-1", Reason: "The retry is off", Accepted: "2024-02-29", Until: "2025-03-01"}
	two := policy.AcceptedVulnerability{ID: "GO-2", Reason: "Never called", Accepted: "2026-01-05", Until: "2026-01-06"}
	for at, want := range map[string][]policy.AcceptedVulnerability{
		"2025-02-28T23:59:59Z": {one, two},
		"2025-03-01T00:00:00Z": {two},
		"2026-01-06T00:30:00Z": nil,
		// 23:30 of the day before in UTC
		"2026-01-06T00:30:00+01:00": {two},
	} {
		now, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.AcceptedAt(now); !slices.Equal(got, want) {
			t.Errorf("accepted at %s: %+v, want %+v", at, got, want)
		}
	}
	good := entry("GHSA-1", "The retry is off", "2026-01-05", "2027-01-05")
	if _, err := parse(good); err != nil {
		t.Errorf("a whole year: %v", err)
	}
	for _, tc := range [][2]string{
		{"  - {reason: x, accepted: 2026-01-05, until: 2026-02-05}\n", `id "": write the advisory's ID as the scan names it`},
		{"  - {id: GHSA-1, accepted: 2026-01-05, until: 2026-02-05}\n", `GHSA-1: reason "": say on one line why`},
		{"  - {id: GHSA-1, reason: x, until: 2026-02-05}\n", `GHSA-1: accepted "": write the day of the decision`},
		{"  - {id: GHSA-1, reason: x, accepted: 2026-01-05}\n", `GHSA-1: until "": write the day the acceptance ends`},
		{entry("GHSA 1", "x", "2026-01-05", "2026-02-05"), `id "GHSA 1": write`},
		{entry("GHSA-1", `"a\nb"`, "2026-01-05", "2026-02-05"), `GHSA-1: reason "a\nb": say on one line why`},
		{entry("GHSA-1", "x", "2026-01-05", "soon"), `GHSA-1: until "soon": write the day the acceptance ends`},
		{entry("GHSA-1", "x", "2026-01-05", "2026-01-05"), "GHSA-1: until 2026-01-05 is not after accepted 2026-01-05: write a later day, or remove the entry"},
		{entry("GHSA-1", "x", "2026-01-05", "2027-01-06"), "GHSA-1: until 2027-01-06 is more than one year after accepted 2026-01-05: write 2027-01-05 or an earlier day"},
		{entry("GHSA-1", "x", "9998-01-05", "9998-02-05"), "GHSA-1: accepted 9998-01-05 is in the future: write the day of the decision"},
		{good + good, "GHSA-1: given twice: keep one entry"},
		{"  - {id: GHSA-1, reason: x, accepted: 2026-01-05, until: 2026-02-05, by: me}\n", "field by not found"},
	} {
		if _, err := parse(tc[0]); err == nil || !strings.Contains(err.Error(), tc[1]) {
			t.Errorf("%q: error %v, want one naming %q", tc[0], err, tc[1])
		}
	}
}

// The architect setting is absent by default; its attempts default to 1 and may be 0; a refusal names the fault.
func TestArchitectSettingParsesAndRefusesEachFault(t *testing.T) {
	parse := func(extra string) (policy.ProjectConfig, error) {
		files := fixtureTree(t)
		files["projects/demo-app.yaml"] = append(files["projects/demo-app.yaml"], extra...)
		tree, err := policy.ParseTree(files)
		return tree.Projects["demo-app"], err
	}
	if p, err := parse(""); err != nil || p.Architect != nil {
		t.Fatalf("absent: %+v, %v", p.Architect, err)
	}
	for extra, want := range map[string]int{
		"architect:\n  rules: [structure/*]\n":                         1,
		"architect:\n  rules: [structure/*, cycle-*]\n  attempts: 3\n": 3,
		"architect:\n  rules: [structure/*]\n  attempts: 0\n":          0,
		"architect:\n  rules: [structure/*]\n  attempts: 5\n":          5,
	} {
		p, err := parse(extra + "  file: architecture/layers.json\n")
		if err != nil || p.Architect == nil || p.Architect.AttemptCount() != want || p.Architect.Rules[0] != "structure/*" {
			t.Fatalf("%q: %+v, %v, want %d attempts", extra, p.Architect, err, want)
		}
	}
	if p, _ := parse("architect:\n  rules: [structure/*]\n  file: architecture/layers.json\n"); p.Architect.File != "architecture/layers.json" {
		t.Errorf("file = %q", p.Architect.File)
	}
	for extra, want := range map[string]string{
		"architect: {}\n":                                                      "rules",
		"architect:\n  attempts: 2\n":                                          "rules",
		"architect:\n  rules: []\n":                                            "at least one pattern",
		"architect:\n  rules: [\"\"]\n":                                        `"" is no pattern`,
		"architect:\n  rules: [\"[x\"]\n":                                      `"[x" is no pattern`,
		"architect:\n  rules: [structure/*]\n  attempts: 6\n":                  "attempts",
		"architect:\n  rules: [structure/*]\n  attempts: -1\n":                 "attempts",
		"architect:\n  rules: [structure/*]\n  retries: 2\n":                   "retries",
		"architect:\n  rules: [structure/*]\n":                                 "architect: file names the rule file, for example architecture/layers.json",
		"architect:\n  rules: [structure/*]\n  file: layers.json\n":            `file "layers.json": name the rule file by its path below architecture/`,
		"architect:\n  rules: [structure/*]\n  file: architecture/\n":          `file "architecture/"`,
		"architect:\n  rules: [structure/*]\n  file: architecture/../x.json\n": `file "architecture/../x.json"`,
	} {
		if _, err := parse(extra); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want one naming %q", extra, err, want)
		}
	}
	schemas, err := policy.Schemas()
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties map[string]struct {
			Description string
			Properties  map[string]struct {
				Type, Description string
				Minimum, Maximum  *float64
			}
		}
	}
	if err := json.Unmarshal(schemas["project.schema.json"], &s); err != nil {
		t.Fatal(err)
	}
	a := s.Properties["architect"]
	rules, attempts := a.Properties["rules"], a.Properties["attempts"]
	if file := a.Properties["file"]; file.Type != "string" || file.Description != "The rule file below architecture/, whose key off switches structure rules off for a plan." {
		t.Errorf("schema entry of file = %+v", file)
	}
	if a.Description != "An architect agent decides each case of a broken structure rule in this project." ||
		rules.Description != "The names of the rules whose refusals open a case, as glob patterns." ||
		attempts.Description != "How often the working agent may try to correct a refusal of one rule before the case opens." ||
		attempts.Type != "integer" || attempts.Minimum == nil || *attempts.Minimum != 0 || attempts.Maximum == nil || *attempts.Maximum != 5 {
		t.Fatalf("schema entries = %+v", a)
	}
}

// The pause and the ConfigMap of a part's move name no project, so one
// project has parts, and it needs the project whose cards test each move.
func TestPartsNeedTheCanaryProjectAndOneProjectAlone(t *testing.T) {
	const infra, demo = "projects/ai-software-factory-infra.yaml", "projects/demo-app.yaml"
	const parts = "parts: [{name: cache, paths: [k8s/cache]}]\n"
	canary := func(repository, agents string) []byte {
		return []byte(policy.Header("projects/canary.yaml") + "\nrepository: " + repository + "\nmerge_rule: human\nobjects: factory\nagents: " + agents + "\nprocess: maintenance\n")
	}
	missing := func(file string) string {
		return file + ": parts: a card of the project canary tests the cluster after each move, and there is no such project: add projects/canary.yaml with the repository canary/canary and agents that work"
	}
	for name, tc := range map[string]struct {
		canary []byte
		second bool
		want   string
	}{
		"with the canary":          {canary: canary("canary/canary", "coder")},
		"without it":               {want: missing(infra)},
		"a canary without agents":  {canary: canary("canary/canary", "none"), want: missing(infra)},
		"a second project's parts": {canary: canary("canary/canary", "coder"), second: true, want: demo + ": parts: project ai-software-factory-infra has parts already, and the factory moves the parts of one project: leave parts out here"},
	} {
		t.Run(name, func(t *testing.T) {
			files, err := policy.ReadDir("testdata/tree")
			if err != nil {
				t.Fatal(err)
			}
			files[infra] = append(files[infra], parts...)
			if tc.canary != nil {
				files["projects/canary.yaml"] = tc.canary
			}
			if tc.second {
				files[demo] = append(files[demo], parts...)
			}
			_, err = policy.ParseTree(files)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
