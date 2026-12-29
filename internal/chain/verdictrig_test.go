package chain_test

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	mainfix "github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

const (
	verdictDemo    = "sf/demo"
	ciUser         = "factory-ci"
	verdictCIToken = "ci-tok"
	projUser       = "factory-projects"
	projToken      = "projects-tok"
	public         = "https://git.example"
)

// rig is a chain poller over a fake Forgejo and Postgres, serving the
// projects its configuration names, on a clock the test moves.
type verdictRig struct {
	t        *testing.T
	forge    *forgetest.Forgejo
	client   *forge.Forgejo
	store    *factoryd.PGStore
	poller   *chain.ChainPoller
	main     *mainfix.MainFix
	flows    *workflows
	version  policy.Version
	logs     *syncBuffer
	front    *proxy
	projects map[string]policy.ProjectConfig
	clockMu  sync.Mutex
	skew     time.Duration
}

// bound is every test project's stall bound. The poller's clock is the
// real one, as the head row's stamps are Postgres's: a test moves the
// clock past the bound (past).
const bound = time.Hour

// project is a seed project of repository whose agents code, its stall
// bound bound, requiring contexts requires.
func project(repository string, requires ...string) policy.ProjectConfig {
	return policy.ProjectConfig{Repository: repository, Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, Process: "maintenance",
		Tokens: &policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge},
		Chain:  policy.ChainConfig{Requires: requires, Stall: bound}}
}

// noAgents is project's configuration on agents none, with no process.
func noAgents(c policy.ProjectConfig) policy.ProjectConfig {
	c.Agents, c.Process = policy.AgentsNone, ""
	return c
}

// newRig serves the projects by name. Every repository has a workflow and
// one initial commit on main.
func newVerdictRig(t *testing.T, projects map[string]policy.ProjectConfig) *verdictRig {
	t.Helper()
	s := factorydtest.Store(t, "chain")
	f := forgetest.New(t)
	f.AddUser(ciUser, "ci-pw")
	f.AddToken(verdictCIToken, ciUser)
	f.AddUser(projUser, "projects-pw")
	f.AddToken(projToken, projUser)
	f.AddOrg("sf", f.BotUser)
	r := &verdictRig{t: t, forge: f, store: s, flows: &workflows{}, logs: &syncBuffer{}, projects: projects}
	for _, c := range projects {
		f.AddRepo(c.Repository, map[string]string{".forgejo/workflows/ci.yml": "on: push\n", "main.go": "package main\n"})
		f.Grant(c.Repository, ciUser, "write")
		f.Grant(c.Repository, projUser, "read")
	}
	target, err := url.Parse(f.URL)
	if err != nil {
		t.Fatal(err)
	}
	front := r.serveFront(httputil.NewSingleHostReverseProxy(target))
	r.client = &forge.Forgejo{BaseURL: front.URL, PublicURL: public, BotUser: f.BotUser, BotPassword: f.BotPassword, ProjectsToken: projToken,
		Seeded: map[string]string{policy.SecretCIRegistrar: verdictCIToken, policy.SecretMerge: verdictCIToken}}
	r.configure()
	r.poller = &chain.ChainPoller{Forgejo: r.client, Store: s, Projects: s, Workflows: r.flows,
		Policy: func() policy.Version { return r.version },
		End:    func(context.Context, string, int64) error { return nil }, Now: r.now}
	r.main = &mainfix.MainFix{Forgejo: r.client, Store: s, Workflows: r.flows, Policy: r.poller.Policy, Scrub: redact.New()}
	r.poller.RedMain, r.poller.EndRedMain = r.main.Judge, r.main.End
	prev := log.Writer()
	log.SetOutput(r.logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	return r
}

// configure records the rig's projects as the configuration in force.
func (r *verdictRig) configure() {
	r.t.Helper()
	tree := policy.Tree{Projects: r.projects,
		Processes: map[string]policy.Process{"maintenance": {Tracks: policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}}}}
	tree.Document.Budget = policy.Budget{TaskDefaultEUR: 3, TaskMaxEUR: 5}
	v, _, err := r.store.RecordPolicy(r.t.Context(), r.t.Name()+time.Now().String(), tree)
	if err != nil {
		r.t.Fatalf("RecordPolicy: %v", err)
	}
	r.version = v
}

// push commits a change on repository's main and answers the commit.
func (r *verdictRig) push(repository string) string {
	r.t.Helper()
	return r.forge.Commit(repository, "main", "change", map[string]string{"main.go": "package main // " + time.Now().String() + "\n"})
}

// run adds a push run on main of sha with status, its jobs jobs.
func (r *verdictRig) run(repository, sha, status string, jobs ...forgetest.Job) *forgetest.Run {
	r.t.Helper()
	return r.forge.AddRun(repository, forgetest.Run{CommitSHA: sha, PrettyRef: "main", Event: "push", Status: status}, jobs...)
}

// status reports context on sha of repository through the client, as a
// deployer does.
func (r *verdictRig) status(repository, sha, context, state, description string) {
	r.t.Helper()
	owner, name, _ := strings.Cut(repository, "/")
	if err := r.client.CreateCommitStatus(r.t.Context(), owner, name, sha, forge.CommitStatus{State: state, Context: context, Description: description}); err != nil {
		r.t.Fatalf("status %s on %s: %v", context, sha, err)
	}
}

// past moves the poller's clock two bounds on.
func (r *verdictRig) past() {
	r.clockMu.Lock()
	r.skew += 2 * bound
	r.clockMu.Unlock()
}

// now is the real time plus every past.
func (r *verdictRig) now() time.Time {
	r.clockMu.Lock()
	defer r.clockMu.Unlock()
	return time.Now().Add(r.skew)
}

// tick polls once.
func (r *verdictRig) tick() {
	r.t.Helper()
	if err := r.poller.Tick(r.t.Context()); err != nil {
		r.t.Fatalf("Tick: %v", err)
	}
}

// head is repository's head row: its commit and status.
func (r *verdictRig) head(repository string) (string, string) {
	r.t.Helper()
	sha, status, _, err := r.store.ChainHeadRow(r.t.Context(), repository)
	if err != nil {
		r.t.Fatalf("ChainHeadRow: %v", err)
	}
	return sha, status
}

// cards are repository's cards of source, oldest first.
func (r *verdictRig) cards(repository, source string) []kernel.Task {
	r.t.Helper()
	rows, err := r.store.DB().QueryContext(r.t.Context(), `SELECT id FROM tasks WHERE repository = $1 AND source = $2 ORDER BY created_at, id`, repository, source)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	var out []kernel.Task
	for _, id := range ids {
		out = append(out, r.task(id))
	}
	return out
}

func (r *verdictRig) task(id string) kernel.Task {
	r.t.Helper()
	t, ok, err := r.store.Task(r.t.Context(), id)
	if err != nil || !ok {
		r.t.Fatalf("task %s: %v, %v", id, ok, err)
	}
	return t
}

// alerts are the open alerts of kind on repository.
func (r *verdictRig) alerts(kind, repository string) (open, resolved []alerts.Alert) {
	r.t.Helper()
	all, err := r.store.Alerts(r.t.Context(), 1000)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, a := range all {
		if a.Kind != kind || a.Fingerprint != repository {
			continue
		}
		if a.Verdict == "" {
			open = append(open, a)
		} else {
			resolved = append(resolved, a)
		}
	}
	return open, resolved
}

// requests are the requests the poller sent with method, by path.
func (r *verdictRig) requests(method string) []string {
	r.front.mu.Lock()
	defer r.front.mu.Unlock()
	var out []string
	for _, q := range r.front.seen {
		if path, ok := strings.CutPrefix(q, method+" "); ok {
			out = append(out, path)
		}
	}
	return out
}

// reruns are the paths of the run re-runs the poller asked for.
func (r *verdictRig) reruns() []string {
	return slices.DeleteFunc(r.requests("POST"), func(p string) bool { return !strings.HasSuffix(p, "/rerun") })
}

// factoryCloses are the closes factoryd recorded of card id.
func (r *verdictRig) factoryCloses(id string) []string {
	r.t.Helper()
	events, err := r.store.IntakeEvents(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Kind == cases.IntakeFactoryClosed {
			out = append(out, e.Body)
		}
	}
	return out
}

// proxy stands before the fake Forgejo: a request whose method and path
// faults names gets that answer, any other reaches the fake. forgetest's
// Handle takes a pattern once and for good, and a test here changes a
// route's answer between ticks.
type proxy struct {
	mu     sync.Mutex
	faults map[string]answer
	seen   []string // every request, as "METHOD path"
}

type answer struct {
	status int
	body   string
}

// fail answers method path with status and body until heal.
func (r *verdictRig) fail(method, path string, status int, body string) {
	r.front.mu.Lock()
	defer r.front.mu.Unlock()
	r.front.faults[method+" "+path] = answer{status, body}
}

func (r *verdictRig) heal(method, path string) {
	r.front.mu.Lock()
	defer r.front.mu.Unlock()
	delete(r.front.faults, method+" "+path)
}

func (r *verdictRig) serveFront(next http.Handler) *httptest.Server {
	r.front = &proxy{faults: map[string]answer{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.front.mu.Lock()
		a, ok := r.front.faults[q.Method+" "+q.URL.Path]
		r.front.seen = append(r.front.seen, q.Method+" "+q.URL.Path)
		r.front.mu.Unlock()
		if !ok {
			next.ServeHTTP(w, q)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}))
	r.t.Cleanup(srv.Close)
	return srv
}

// workflows records the cards the poller starts and signals.
type workflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
}

func (w *workflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *workflows) Signal(context.Context, string, string, activityio.TaskSignal) error { return nil }

func (w *workflows) starts() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}
