package projects_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

const policyInfraRepo = "sf/ai-software-factory-infra"

const policyDocYAML = `version: 1
budget:
  task_default_eur: 2
  plan_eur: 2
  task_max_eur: 5
  day_eur: 20
  month_eur: 50
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
limits: {sessions: 3, agent_time: 10m, supervisor_timeout: 6m, stronger_after: 1}
classes:
  coder:
    session: code
    models: [small, big]
    tools: {}
    review_model: big
    supervisor_model: supervisor
prices:
  max_output_tokens: {small: 32768, big: 32768, supervisor: 32768, operator: 32768, pulse: 32768}
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: requires_approval}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: migration, paths: ["internal/*/migrations/**", "internal/policy/schema.sql"]}
    - {class: high, paths: ["k8s/**", "**/Dockerfile*", "go.mod", "go.sum"]}
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`

const policyProcessYAML = `tracks:
  direct: {class: coder}
merge: {queue: none}
stages:
  - {name: checks, on_findings: agent, enabled: true}
  - {name: policy, on_findings: fail, enabled: true}
  - {name: review, on_findings: agent, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`

// policyTreeFiles is a small configuration tree with doc as its policy.yaml.
func policyTreeFiles(doc string) map[string][]byte {
	return map[string][]byte{
		"policy.yaml":                []byte(policy.Header("policy.yaml") + "\n" + doc),
		"processes/maintenance.yaml": []byte(policy.Header("processes/maintenance.yaml") + "\n" + policyProcessYAML),
		"projects/ai-software-factory-infra.yaml": []byte(policy.Header("projects/ai-software-factory-infra.yaml") +
			"\nrepository: sf/ai-software-factory-infra\nmerge_rule: human\nobjects: seed\nagents: none\ntokens: {read: forgejo-config}\n"),
	}
}

// policyTree is policyTreeFiles(doc) parsed.
func policyTree(t *testing.T, doc string) policy.Tree {
	t.Helper()
	tree, err := policy.ParseTree(policyTreeFiles(doc))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// policyFixture is the policy package's fixture tree.
func policyFixture(t *testing.T) map[string][]byte {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// policyLadder is the model ladder the checks hold every class against.
func policyLadder() []string {
	return factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"}.Aliases()
}

// policyRig is the infrastructure repository on a fake Forgejo, its
// factory/ directory read with the config token through an outage
// switch, and the Postgres store that holds the versions.
type policyRig struct {
	forge *forgetest.Forgejo
	fj    *forge.Forgejo
	src   *factoryd.ForgejoConfig
	store *factoryd.PGStore
	down  *atomic.Bool
}

func newPolicyRig(t *testing.T) *policyRig {
	t.Helper()
	store := pgStore(t, "policy", "TRUNCATE policy_activations, policy_versions, tasks, alerts, events, intake_events RESTART IDENTITY CASCADE")
	forge, fj := newForge(t)
	forge.AddUser("sf", "sf-pw")
	forge.AddUser("config-reader", "reader-pw")
	forge.AddToken("cfg-tok", "config-reader")
	forge.AddRepo(policyInfraRepo, map[string]string{"README.md": "infra\n", "k8s/app.yaml": "kind: Deployment\n"})
	forge.Grant(policyInfraRepo, "config-reader", "read")
	forge.Grant(policyInfraRepo, forge.BotUser, "write")
	target, err := url.Parse(forge.URL)
	if err != nil {
		t.Fatal(err)
	}
	down := &atomic.Bool{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "forgejo is down", http.StatusServiceUnavailable)
			return
		}
		httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	front := *fj
	front.BaseURL = proxy.URL
	return &policyRig{forge: forge, fj: &front, store: store, down: down,
		src: &factoryd.ForgejoConfig{Forgejo: &front, Token: "cfg-tok", Repo: kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}, Branch: "main", Dir: "factory"}}
}

// push commits files under factory/ on main and answers the commit.
func (r *policyRig) push(files map[string][]byte) string {
	in := map[string]string{}
	for p, b := range files {
		in["factory/"+p] = string(b)
	}
	return r.forge.Commit(policyInfraRepo, "main", "factory", in)
}

// treeReads counts the requests that read a tree or a file of the repository.
func (r *policyRig) treeReads() int {
	n := 0
	for _, q := range r.forge.Requests() {
		if strings.Contains(q.Path, "/git/trees/") || strings.Contains(q.Path, "/raw/") {
			n++
		}
	}
	return n
}

// versions counts the stored versions.
func (r *policyRig) versions(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.store.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM policy_versions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// policyRejection is one call of PolicyLoader.Rejected.
type policyRejection struct {
	commit  string
	current int64
	loaded  bool
}

// policyRejections records the loader's Rejected calls; fail is what they
// answer.
type policyRejections struct {
	calls []policyRejection
	fail  error
}

func (r *policyRejections) raise(_ context.Context, commit string, _ error, current policy.Version, loaded bool) error {
	r.calls = append(r.calls, policyRejection{commit, current.ID, loaded})
	return r.fail
}

// policyMetrics are the telemetry instruments over a reader that collects them.
func policyMetrics(t *testing.T) (*telemetry.Metrics, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	m, err := telemetry.New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	return m, reader
}

// policySums maps each attribute set of the counter name ("k=v,k=v",
// sorted) to its value.
func policySums(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				out[dp.Attributes.Encoded(attribute.DefaultEncoder())] = float64(dp.Value)
			}
		}
	}
	return out
}
