package intake_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

const (
	// codeRepo is the repository of the project the rig records.
	codeRepo = "sf/ai-software-factory-code"
	// codeProject is that project's name.
	codeProject = "code"
	// webhookSecret signs the rig's deliveries.
	webhookSecret = "intake-secret"
	// registrarUser holds the registrar token, the read token of a seed
	// project, and reads its writers.
	registrarUser = "factory-registrar"
	// writer writes the code repository; reader only reads it.
	writer = "sebastian"
	reader = "reader"
)

// seeded are the seeded tokens the rig's Forgejo client holds.
var seeded = map[string]string{policy.SecretCIRegistrar: "registrar-tok", policy.SecretMerge: "merge-tok",
	policy.SecretGate: "gate-tok", policy.SecretChat: "chat-tok"}

// directTracks is a process with the direct track alone.
var directTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}

// budget is a policy budget whose default differs from the deployed one.
var budget = policy.Budget{TaskDefaultEUR: 1.5, PlanEUR: 1.5, TaskMaxEUR: 4, DayEUR: 20, MonthEUR: 50}

// pgStore is a PGStore on this package's database db, every table of it
// emptied but the migrations' bookkeeping.
func pgStore(t *testing.T, db string) *factoryd.PGStore {
	t.Helper()
	ctx := context.Background()
	s, err := factoryd.OpenStore(ctx, schematest.DSN(t, "intake_"+db))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	rows, err := s.DB().QueryContext(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public'
		AND tablename NOT IN ('schema_migrations', 'freeze_cursor', 'routine_merge_cursor')`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, `"`+n+`"`)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `TRUNCATE `+strings.Join(tables, ", ")+` RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("reset: %v", err)
	}
	return s
}

// newForge is a fake Forgejo holding the code repository, the bot a writer
// of it, writer a writer, reader a reader, and the seeded tokens' users;
// and the bot's client of it.
func newForge(t *testing.T) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	fj := forgetest.New(t)
	fj.AddUser(registrarUser, "registrar-pw")
	fj.AddUser(writer, "writer-pw")
	fj.AddUser(reader, "reader-pw")
	for _, u := range []string{factoryd.GateUser, kernel.ChatUser} {
		fj.AddUser(u, u+"-pw")
	}
	fj.AddToken(seeded[policy.SecretCIRegistrar], registrarUser)
	fj.AddToken(seeded[policy.SecretMerge], fj.BotUser)
	fj.AddToken(seeded[policy.SecretGate], factoryd.GateUser)
	fj.AddToken(seeded[policy.SecretChat], kernel.ChatUser)
	fj.AddOrg("sf", registrarUser)
	fj.AddRepo(codeRepo, map[string]string{"README.md": "code\n"})
	fj.Grant(codeRepo, fj.BotUser, "write")
	fj.Grant(codeRepo, registrarUser, "admin")
	fj.Grant(codeRepo, writer, "write")
	fj.Grant(codeRepo, reader, "read")
	fj.Grant(codeRepo, factoryd.GateUser, "write")
	fj.Grant(codeRepo, kernel.ChatUser, "write")
	f := &forge.Forgejo{BaseURL: fj.URL, PublicURL: "https://git.example", BotUser: fj.BotUser, BotPassword: fj.BotPassword, Seeded: seeded}
	owner, name, _ := strings.Cut(codeRepo, "/")
	if _, err := f.EnsureLabels(context.Background(), owner, name, factoryd.ProjectIssueLabels(directTracks)); err != nil {
		t.Fatalf("labels: %v", err)
	}
	return fj, f
}

// seedProject is the configuration of repository as a seed project agents
// work on, the seeded tokens its own.
func seedProject(repository string) policy.ProjectConfig {
	return policy.ProjectConfig{Repository: repository, MergeRule: "human", Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder,
		Process: "maintenance", Tokens: &policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar,
			Merge: policy.SecretMerge, Gate: policy.SecretGate, Chat: policy.SecretChat}}
}

// treeOf is a policy tree of budget, alice the one approver, the projects
// by name and the process maintenance of tracks.
func treeOf(tracks policy.Tracks, projects map[string]policy.ProjectConfig) policy.Tree {
	return policy.Tree{Document: policy.Document{Budget: budget, Approvers: []string{"alice"}}, Projects: projects,
		Processes: map[string]policy.Process{"maintenance": {Tracks: tracks}}}
}

var commits sync.Map

// record makes tree the policy in force on s.
func record(t *testing.T, s *factoryd.PGStore, tree policy.Tree) {
	t.Helper()
	n, _ := commits.LoadOrStore(t.Name(), new(int))
	*n.(*int)++
	if _, _, err := s.RecordPolicy(context.Background(), fmt.Sprintf("%s-%d", t.Name(), *n.(*int)), tree); err != nil {
		t.Fatalf("RecordPolicy: %v", err)
	}
}

// newTimeline is a timeline on a fake object store and s.
func newTimeline(t *testing.T, s *factoryd.PGStore) *factoryd.Timeline {
	t.Helper()
	o := objectstest.New(t)
	return &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey},
		Store: s, Events: s}
}

// signal is one signal a workflow received.
type signal struct {
	Task, Name string
	Sig        factoryd.TaskSignal
}

// workflows records the starts and signals the intake sends; the
// interface it embeds answers the rest, so a call to it fails the test.
type workflows struct {
	factoryd.Workflows
	mu        sync.Mutex
	started   []string
	signals   []signal
	startErr  error // Start answers it when set
	signalErr error // Signal answers it when set
}

func (w *workflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.startErr != nil {
		return w.startErr
	}
	w.started = append(w.started, id)
	return nil
}

func (w *workflows) Signal(_ context.Context, id, name string, sig factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.signalErr != nil {
		return w.signalErr
	}
	w.signals = append(w.signals, signal{id, name, sig})
	return nil
}

// Started are the cards whose workflow started.
func (w *workflows) Started() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.started...)
}

// Signals are the signals sent.
func (w *workflows) Signals() []signal {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]signal(nil), w.signals...)
}

// rig is an intake on a Postgres store, a fake Forgejo and a fake object
// store, with the code repository's seed project in force.
type rig struct {
	t    *testing.T
	fj   *forgetest.Forgejo
	f    *forge.Forgejo
	pg   *factoryd.PGStore
	wf   *workflows
	in   *factoryd.Intake
	tree policy.Tree
}

// newRig is a rig on this package's database db.
func newRig(t *testing.T, db string) *rig {
	t.Helper()
	pg := pgStore(t, db)
	fj, f := newForge(t)
	r := &rig{t: t, fj: fj, f: f, pg: pg, wf: &workflows{}}
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: seedProject(codeRepo)}))
	r.in = &factoryd.Intake{Store: pg, Forgejo: f, Workflows: r.wf, BotUser: fj.BotUser, Secret: webhookSecret,
		Policy: func() policy.Tree { return r.tree }, Projects: pg, Filings: pg, Timeline: newTimeline(t, pg)}
	return r
}

// setPolicy makes tree the policy in force, in the store and for the
// intake.
func (r *rig) setPolicy(tree policy.Tree) {
	r.t.Helper()
	r.tree = tree
	record(r.t, r.pg, tree)
}

// sign is the X-Forgejo-Signature of body under secret.
func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// post delivers payload as a signed webhook of eventType, and answers the
// response.
func (r *rig) post(eventType string, payload any) *httptest.ResponseRecorder {
	r.t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		r.t.Fatal(err)
	}
	return postSigned(r.in, eventType, body, sign(webhookSecret, body), "")
}

// postSigned delivers body to h with the signature and delivery id given
// ("" sends no such header).
func postSigned(h http.Handler, eventType string, body []byte, signature, delivery string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhooks/forgejo", bytes.NewReader(body))
	req.Header.Set("X-Forgejo-Event-Type", eventType)
	if signature != "" {
		req.Header.Set("X-Forgejo-Signature", signature)
	}
	if delivery != "" {
		req.Header.Set("X-Forgejo-Delivery", delivery)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// issuePayload is Forgejo's "issues" payload of action on issue n of
// codeRepo, posted by poster with labels.
func issuePayload(action string, n int64, poster, title, body string, labels ...string) map[string]any {
	lbls := []map[string]string{}
	for _, l := range labels {
		lbls = append(lbls, map[string]string{"name": l})
	}
	return map[string]any{
		"action": action,
		"issue": map[string]any{"number": n, "title": title, "body": body, "created_at": "2026-09-28T09:00:00+02:00",
			"user": map[string]string{"login": poster}, "labels": lbls},
		"repository": map[string]any{"full_name": codeRepo, "default_branch": "main"},
		"sender":     map[string]string{"login": poster},
	}
}

// eventually polls cond until it holds, for at most a bound no loaded
// runner reaches.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const (
	// demoRepo is the repository of the project demo-app, whose namespaces
	// are demo-staging and demo-prod.
	demoRepo = "demo-app/demo-app"
	// factoryNamespace is factoryd's own namespace, the code project's.
	factoryNamespace = "factory"
	// hookUser and hookPassword are the SigNoz webhook's basic auth.
	hookUser, hookPassword = "signoz", "hook-pw"
)

// newKube is a fake Kubernetes API and the in-cluster client of it.
func newKube(t *testing.T) (*kubetest.Server, *kube.InClusterKube) {
	t.Helper()
	s := kubetest.New(t)
	old := kube.SaDirForTest(s.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return s, k
}

// namespace stores namespace name on api, labelled with its project.
func namespace(api *kubetest.Server, name, project string) {
	api.Put("/api/v1/namespaces/"+name, fmt.Sprintf(`{"metadata":{"labels":{%q:%q}}}`, kube.ProjectLabel, project))
}

// alertRig is the SigNoz alert intake on a Postgres store, a fake Forgejo,
// a fake Kubernetes API and a fake SigNoz: the projects code (namespace
// factory) and demo-app (namespaces demo-staging and demo-prod) in force.
type alertRig struct {
	*rig
	api    *kubetest.Server
	kube   *kube.InClusterKube
	signoz *signoztest.Server
	sn     *factoryd.SigNoz
	alerts *factoryd.AlertIntake
}

// newAlertRig is an alert rig on this package's database db.
func newAlertRig(t *testing.T, db string) *alertRig {
	t.Helper()
	r := newRig(t, db)
	r.fj.AddOrg("demo-app", registrarUser)
	r.fj.AddRepo(demoRepo, map[string]string{"README.md": "demo\n"})
	r.fj.Grant(demoRepo, r.fj.BotUser, "write")
	r.fj.Grant(demoRepo, registrarUser, "admin")
	r.fj.Grant(demoRepo, writer, "write")
	owner, name, _ := strings.Cut(demoRepo, "/")
	if _, err := r.f.EnsureLabels(context.Background(), owner, name, factoryd.ProjectIssueLabels(directTracks)); err != nil {
		t.Fatalf("labels: %v", err)
	}
	code := seedProject(codeRepo)
	code.Namespaces = []string{factoryNamespace}
	demo := seedProject(demoRepo)
	demo.Namespaces = []string{"demo-staging", "demo-prod"}
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: code, "demo-app": demo}))
	api, kube := newKube(t)
	namespace(api, factoryNamespace, codeProject)
	namespace(api, "demo-staging", "demo-app")
	namespace(api, "demo-prod", "demo-app")
	sz := signoztest.New(t)
	sn := &factoryd.SigNoz{BaseURL: sz.URL, Email: sz.Email, Password: sz.Password}
	in := &factoryd.AlertIntake{User: hookUser, Password: hookPassword, Namespaces: kube, Projects: r.pg, Store: r.pg,
		Forgejo: r.f, Workflows: r.wf, Timeline: r.in.Timeline, Budget: func() policy.Budget { return budget },
		Kube: kube, Namespace: factoryNamespace, Health: kube, Rolls: r.pg, Flux: kube, Jobs: kube, Claims: kube,
		SigNoz: sn, Spans: sn}
	return &alertRig{rig: r, api: api, kube: kube, signoz: sz, sn: sn, alerts: in}
}

// sigAlert is one alert of SigNoz's webhook payload: the 5xx rule of the
// project demo-app, on namespace.
func sigAlert(status, fingerprint, namespace, startsAt, endsAt string) map[string]any {
	return map[string]any{
		"status": status,
		"labels": map[string]string{"alertname": "5xx rate above 5 %", "namespace": namespace, "project": "demo-app",
			"severity": "critical", "ruleId": "r-1", "threshold.name": "critical"},
		"annotations":  map[string]string{"value": "14.29", "summary": "5xx share of the requests over 5 minutes"},
		"startsAt":     startsAt,
		"endsAt":       endsAt,
		"generatorURL": "https://signoz.example/alerts/overview?ruleId=r-1",
		"fingerprint":  fingerprint,
	}
}

// postAlerts delivers SigNoz's webhook of alerts with the basic auth.
func (r *alertRig) postAlerts(alerts ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"alerts": alerts})
	if err != nil {
		r.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhooks/signoz", bytes.NewReader(body))
	req.SetBasicAuth(hookUser, hookPassword)
	rec := httptest.NewRecorder()
	r.alerts.ServeHTTP(rec, req)
	return rec
}
