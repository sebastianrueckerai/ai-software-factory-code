package digest_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// u6Workflows records the workflows started; the interface it embeds answers the rest, so a call to it fails the test.
// u6ParentIssue is the issue of the delegating card.
const u6ParentIssue = 1

type u6Workflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
}

func (w *u6Workflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *u6Workflows) Started() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.started...)
}

// u6Repo puts repository sf/app with its issue 1 (u6ParentIssue) on the world's Forgejo, writable by the bot, and answers
// the issue dependencies the fake does not hold: each one is recorded as "issue on dependency" in the returned list.
func u6Repo(g *digestWorld) func() []string {
	g.t.Helper()
	g.fj.AddOrg("sf", g.fj.BotUser)
	g.fj.AddRepo("sf/app", map[string]string{"README.md": "app\n"})
	g.fj.Grant("sf/app", g.fj.BotUser, "write")
	u6Labels(g, "app")
	g.fj.AddIssue("sf/app", g.fj.BotUser, "The parent card", "It delegates.")
	return u6Dependencies(g)
}

// u6Dependencies answers the issue dependency calls of every repository, keeping each as "issue on dependency".
func u6Dependencies(g *digestWorld) func() []string {
	var mu sync.Mutex
	var deps []string
	g.fj.Handle("POST /api/v1/repos/{owner}/{repo}/issues/{n}/dependencies", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Index int }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		deps = append(deps, fmt.Sprintf("%s on %d", strings.Split(r.URL.Path, "/")[7], in.Index))
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, "{}")
	})
	g.fj.Handle("GET /api/v1/repos/{owner}/{repo}/issues/{n}/dependencies", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		if r.URL.Query().Get("page") == "1" {
			mu.Lock()
			for _, d := range deps {
				if n, on, _ := strings.Cut(d, " on "); n == strings.Split(r.URL.Path, "/")[7] {
					var num int
					fmt.Sscan(on, &num)
					out = append(out, map[string]any{"number": num, "state": "open"})
				}
			}
			mu.Unlock()
		}
		json.NewEncoder(w).Encode(out)
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), deps...)
	}
}

// u6Delegation is the delegate hand-over of the world's runner store and Forgejo, the parent card filed as
// running on issue 1, and the workflows it starts.
type u6Delegation struct {
	*digestWorld
	handler http.HandlerFunc
	wf      *u6Workflows
	deps    func() []string
}

func u6NewDelegation(t *testing.T, change func(*factoryd.Task)) *u6Delegation {
	t.Helper()
	return u6NewDelegationOn(t, change, nil)
}

// u6NewDelegationOn is u6NewDelegation with the tree edited by tree before the hand-over reads it, and the tree in force
// read by the hand-over (its ready check and its document links).
func u6NewDelegationOn(t *testing.T, change func(*factoryd.Task), tree func(*policy.Tree)) *u6Delegation {
	t.Helper()
	g := bareDigest(t, 0)
	u6Maintenance(g)
	if tree != nil {
		g.setTree(tree)
	}
	d := &u6Delegation{digestWorld: g, wf: &u6Workflows{}, deps: u6Repo(g)}
	g.card(func(c *factoryd.Task) {
		c.ID, c.IssueNumber, c.Author, c.Priority = "t-parent", u6ParentIssue, "sebastian", 2
		if change != nil {
			change(c)
		}
	})
	deps := factoryd.DelegationDeps{Store: g.pg, Forgejo: g.f, Workflows: d.wf, Tries: &factoryd.BriefTally{},
		Budget: func() policy.Budget {
			return policy.Budget{TaskDefaultEUR: 5, PlanEUR: 5, TaskMaxEUR: 15, DayEUR: 20, MonthEUR: 50}
		}}
	if tree != nil {
		deps.Policy = func() policy.Tree { return g.tree }
	}
	d.handler = factoryd.DelegationHandler(deps)
	return d
}

// post sends body to the hand-over and answers its status and text.
func (d *u6Delegation) post(body string) (int, string) {
	d.t.Helper()
	rr := u6Serve(d.handler, http.MethodPost, "/internal/delegations", body)
	return rr.Code, strings.TrimSpace(rr.Body.String())
}

// u6Serve sends one request with body to h.
func u6Serve(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rr
}

// u6Maintenance has project app follow the maintenance process, whose cards are all direct-track cards.
func u6Maintenance(g *digestWorld) {
	g.t.Helper()
	g.setTree(func(tr *policy.Tree) {
		app := tr.Projects["app"]
		app.Process = "maintenance"
		tr.Projects["app"] = app
	})
}

// u6Labels gives repository sf/name the labels of the factory's cards.
func u6Labels(g *digestWorld, name string) {
	g.t.Helper()
	if _, err := g.f.EnsureProjectLabels(g.t.Context(), "sf", name, policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}, Plan: &policy.Track{Class: "planner"}}); err != nil {
		g.t.Fatal(err)
	}
}

// u6Runner is a runner of the world's stores, tree and Forgejo whose workflows are wf: the world's own runner starts none.
func u6Runner(g *digestWorld, wf factoryd.Workflows, sup *factoryd.SupervisorModel) *factoryd.Runner {
	g.t.Helper()
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               func() policy.Version { return g.v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return g.v, true, nil },
		Workflows:            wf,
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
	}
	r, err := factoryd.NewRunner(cfg, g.pg, nil, g.f, nil, g.objects, sup)
	if err != nil {
		g.t.Fatal(err)
	}
	r.Routines = g.pg
	return r
}

// u6LabelGateway has the world's runner ask a gateway whose label door answers choice for every question, with
// the policy naming the label model for the several-asks step.
func u6LabelGateway(g *digestWorld, choice string) {
	g.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tools/label" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"choice": choice, "p": 0.99})
	}))
	g.t.Cleanup(srv.Close)
	g.setTree(func(tr *policy.Tree) {
		if tr.Document.Labels == nil {
			tr.Document.Labels = map[string]policy.LabelStep{}
		}
		tr.Document.Labels[policy.PurposeSeveralAsks] = policy.LabelStep{}
	})
	g.r = u6Runner(g, noWorkflows{}, &factoryd.SupervisorModel{GatewayURL: srv.URL, Token: "gw-token", Budget: factoryd.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}})
}

const u6Secret = "u6-webhook-secret"

// u6Intake is the webhook intake on the world's store, Forgejo and timeline, for project app on sf/app on the maintenance
// process; its workflows are wf.
type u6Intake struct {
	*digestWorld
	in *factoryd.Intake
	wf *u6Workflows
}

func u6NewIntake(t *testing.T) *u6Intake {
	t.Helper()
	g := bareDigest(t, 0)
	g.setTree(func(tr *policy.Tree) {
		tr.Projects["app"] = policy.ProjectConfig{Repository: "sf/app", MergeRule: "human", Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, Process: "maintenance",
			Tokens: &policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge, Gate: policy.SecretGate, Chat: policy.SecretChat}}
	})
	u6Repo(g)
	seeded := map[string]string{policy.SecretCIRegistrar: "registrar-tok", policy.SecretMerge: "merge-tok", policy.SecretGate: "gate-tok", policy.SecretChat: "chat-tok"}
	g.fj.AddUser("registrar", "registrar-pw")
	g.fj.AddToken(seeded[policy.SecretCIRegistrar], "registrar")
	g.fj.AddToken(seeded[policy.SecretMerge], g.fj.BotUser)
	for secret, user := range map[string]string{policy.SecretGate: factoryd.GateUser, policy.SecretChat: factoryd.ChatUser} {
		g.fj.AddUser(user, user+"-pw")
		g.fj.AddToken(seeded[secret], user)
		g.fj.Grant("sf/app", user, "write")
	}
	g.fj.Grant("sf/app", "registrar", "admin")
	g.fj.AddUser("sebastian", "sebastian-pw")
	g.fj.Grant("sf/app", "sebastian", "write")
	forgejo := *g.f
	forgejo.Seeded = seeded
	i := &u6Intake{digestWorld: g, wf: &u6Workflows{}}
	i.in = &factoryd.Intake{Store: g.pg, Forgejo: &forgejo, Workflows: i.wf, BotUser: g.fj.BotUser, Secret: u6Secret,
		Policy: func() policy.Tree { return g.tree }, Projects: g.pg, Filings: g.pg, Timeline: g.tl}
	return i
}

// open has user open an issue with title and body on sf/app, as Forgejo's issues webhook delivers it, and answers the
// status of the intake's answer and the issue's number.
func (i *u6Intake) open(user, title, body string) (int, int64) {
	i.t.Helper()
	n := i.fj.AddIssue("sf/app", user, title, body, "agent").Number
	return i.deliver(n, user, title, body), n
}

// deliver posts the opened webhook of issue n.
func (i *u6Intake) deliver(n int64, user, title, body string) int {
	i.t.Helper()
	payload, err := json.Marshal(map[string]any{
		"action": "opened",
		"issue": map[string]any{"number": n, "title": title, "body": body, "created_at": "2026-09-28T09:00:00+02:00",
			"user": map[string]string{"login": user}, "labels": []map[string]string{{"name": "agent"}}},
		"repository": map[string]any{"full_name": "sf/app", "default_branch": "main"},
		"sender":     map[string]string{"login": user},
	})
	if err != nil {
		i.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(u6Secret))
	mac.Write(payload)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/forgejo", bytes.NewReader(payload))
	req.Header.Set("X-Forgejo-Event-Type", "issues")
	req.Header.Set("X-Forgejo-Signature", hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	i.in.ServeHTTP(rec, req)
	return rec.Code
}

// u6OnlyTask is the one card the world holds; it fails when there are others.
func (g *digestWorld) u6OnlyTask() factoryd.Task {
	g.t.Helper()
	rows, err := g.pg.DB().QueryContext(g.t.Context(), `SELECT id FROM tasks`)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			g.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if len(ids) != 1 {
		g.t.Fatalf("the world holds cards %v, want one", ids)
	}
	task, _, err := g.pg.Task(g.t.Context(), ids[0])
	if err != nil {
		g.t.Fatal(err)
	}
	return task
}
