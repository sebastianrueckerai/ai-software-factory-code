package chain_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const (
	pollCode          = "sf/code"
	pollDemo          = "sf/demo"
	pollProjectsToken = "projects-tok"
	actionsToken      = "actions-tok"
	configToken       = "config-tok"
)

// projectList is the project list the poller serves; err fails its read.
type pollProjects struct {
	mu    sync.Mutex
	list  []kernel.Project
	err   error
	reads int
}

func (l *pollProjects) Projects(context.Context) ([]kernel.Project, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	return slices.Clone(l.list), l.err
}

// signals records the workflow signals the poller sends; fail refuses
// that many first.
type signals struct {
	factoryd.Workflows
	mu   sync.Mutex
	got  []string
	fail int
}

func (s *signals) Signal(_ context.Context, id, name string, _ factoryd.TaskSignal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail > 0 {
		s.fail--
		return errors.New("temporal unavailable")
	}
	s.got = append(s.got, id+" "+name)
	return nil
}

func (s *signals) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

// rig is a chain poller on a fake Forgejo and a PGStore. Its project
// code is the factory's own repository, so a red head files no repair
// card; tree is the policy the poller reads.
type pollRig struct {
	t        *testing.T
	forge    *forgetest.Forgejo
	store    *factoryd.PGStore
	poller   *factoryd.ChainPoller
	projects *pollProjects
	tree     policy.Tree
	treeMu   sync.Mutex
	ends     []string
	endErr   map[string]error
	endMu    sync.Mutex
	wf       *signals
	clock    time.Time
	clockMu  sync.Mutex
}

func newPollRig(t *testing.T, repositories ...string) *pollRig {
	t.Helper()
	if len(repositories) == 0 {
		repositories = []string{pollCode}
	}
	f := forgetest.New(t)
	f.AddUser("factory-projects", "pw")
	f.AddToken(pollProjectsToken, "factory-projects")
	f.AddToken(actionsToken, f.BotUser)
	f.AddToken(configToken, f.BotUser)
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "chainrecord"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.DB().ExecContext(context.Background(), `TRUNCATE tasks, chain_runs, alerts, plan_revisions CASCADE`); err != nil {
		t.Fatal(err)
	}
	r := &pollRig{t: t, forge: f, store: s, projects: &pollProjects{}, endErr: map[string]error{}, wf: &signals{},
		clock: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	r.tree.Projects = map[string]policy.ProjectConfig{}
	for _, full := range repositories {
		r.addRepository(full, map[string]string{".forgejo/workflows/ci.yml": "on: push\n"})
	}
	r.poller = r.newPoller()
	return r
}

// newPoller is a fresh chain poller on the rig's forge and store, as a
// restarted factoryd builds it.
func (r *pollRig) newPoller() *factoryd.ChainPoller {
	own, _ := kernel.SplitRepo(pollCode)
	return &factoryd.ChainPoller{
		Forgejo: &forge.Forgejo{BaseURL: r.forge.URL, PublicURL: "https://git.example", BotUser: r.forge.BotUser, BotPassword: r.forge.BotPassword,
			ProjectsToken: pollProjectsToken, Seeded: map[string]string{policy.SecretCIRegistrar: actionsToken, policy.SecretConfig: configToken}},
		Store: r.store, Projects: r.projects, Workflows: r.wf, Own: own, Poll: time.Hour,
		Policy: func() policy.Version {
			r.treeMu.Lock()
			defer r.treeMu.Unlock()
			return policy.Version{Tree: r.tree}
		},
		End: func(_ context.Context, id string, _ int64) error {
			r.endMu.Lock()
			defer r.endMu.Unlock()
			if err := r.endErr[id]; err != nil {
				return err
			}
			r.ends = append(r.ends, id)
			return nil
		},
		Now: func() time.Time {
			r.clockMu.Lock()
			defer r.clockMu.Unlock()
			return r.clock
		},
	}
}

func (r *pollRig) advance(d time.Duration) {
	r.clockMu.Lock()
	defer r.clockMu.Unlock()
	r.clock = r.clock.Add(d)
}

func (r *pollRig) failEnd(id string, err error) {
	r.endMu.Lock()
	defer r.endMu.Unlock()
	if err == nil {
		delete(r.endErr, id)
		return
	}
	r.endErr[id] = err
}

// addRepository makes full on the forge with main holding files, read by
// the projects user and written by the bot, and a project serving it.
func (r *pollRig) addRepository(full string, files map[string]string) {
	r.forge.AddRepo(full, files)
	r.forge.Grant(full, r.forge.BotUser, "write")
	r.forge.Grant(full, "factory-projects", "read")
	r.addProject(full)
}

// addProject adds an active project of full, its chain block empty.
func (r *pollRig) addProject(full string) {
	r.projects.mu.Lock()
	defer r.projects.mu.Unlock()
	name := strings.ReplaceAll(full, "/", "-")
	r.projects.list = append(r.projects.list, kernel.Project{Name: name, Repository: full, MergeRule: "human", Objects: policy.ObjectsSeed,
		Agents: policy.AgentsCoder, File: true, Tokens: policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar}})
	r.setChain(full, policy.ChainConfig{})
}

func (r *pollRig) setChain(full string, c policy.ChainConfig) {
	r.treeMu.Lock()
	defer r.treeMu.Unlock()
	r.tree.Projects[strings.ReplaceAll(full, "/", "-")] = policy.ProjectConfig{Repository: full, Chain: c}
}

// merge commits a change to full's main and answers its sha.
func (r *pollRig) merge(full, path string) string {
	return r.forge.Commit(full, "main", "change "+path, map[string]string{path: path})
}

// push adds a push run on main of sha with status.
func (r *pollRig) push(full, sha, status string) *forgetest.Run {
	return r.forge.AddRun(full, forgetest.Run{CommitSHA: sha, Event: "push", PrettyRef: "main", Status: status})
}

func (r *pollRig) setStatus(run *forgetest.Run, status string) {
	r.forge.Edit(func() { run.Status = status })
}

// status reports context state on full's commit sha.
func (r *pollRig) status(full, sha, context, state string) {
	r.forge.AddStatus(full, sha, context, state)
}

// card stores merged card id of full's pull request pr, merged at commit
// an hour before the rig's clock.
func (r *pollRig) card(id, full string, pr int64, commit string) {
	r.t.Helper()
	r.cardAt(id, full, pr, commit, r.poller.Now().Add(-time.Hour))
}

func (r *pollRig) cardAt(id, full string, pr int64, commit string, finished time.Time) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.store.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "merged", Repository: full,
		PRNumber: pr, BudgetEUR: 1, FinishedAt: &finished}); err != nil {
		r.t.Fatal(err)
	}
	// CreateTask stamps finished_at with the database's now
	if _, err := r.store.DB().ExecContext(ctx, `UPDATE tasks SET finished_at = $2 WHERE id = $1`, id, finished); err != nil {
		r.t.Fatal(err)
	}
	if commit != "" {
		if err := r.store.SetTaskMergeCommit(ctx, id, commit); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *pollRig) tick() {
	r.t.Helper()
	if err := r.poller.Tick(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// row is one chain_runs row: pr 0 the head, -1 the green row.
type row struct {
	PR     int64
	SHA    string
	Run    int64
	Index  int64
	Status string
}

func (r *pollRig) rows(full string) []row {
	r.t.Helper()
	q, err := r.store.DB().QueryContext(context.Background(),
		`SELECT pr_number, sha, run_id, run_index, status FROM chain_runs WHERE repository = $1 ORDER BY pr_number`, full)
	if err != nil {
		r.t.Fatal(err)
	}
	defer q.Close()
	var out []row
	for q.Next() {
		var x row
		if err := q.Scan(&x.PR, &x.SHA, &x.Run, &x.Index, &x.Status); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, x)
	}
	return out
}

func (r *pollRig) wantRows(full string, want ...row) {
	r.t.Helper()
	if got := r.rows(full); !slices.Equal(got, want) {
		r.t.Fatalf("chain rows of %s:\n got %+v\nwant %+v", full, got, want)
	}
}

func (r *pollRig) ended() []string {
	r.endMu.Lock()
	defer r.endMu.Unlock()
	return slices.Clone(r.ends)
}

// openAlerts are the open alerts of kind as "source fingerprint".
func (r *pollRig) openAlerts(kind string) []string {
	r.t.Helper()
	all, err := r.store.Alerts(context.Background(), 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, a := range all {
		if a.Kind == kind && a.Verdict == "" {
			out = append(out, a.Source+" "+a.Fingerprint)
		}
	}
	slices.Sort(out)
	return out
}

// calls counts the forge's requests whose "METHOD path" is line.
func (r *pollRig) calls(line string) int {
	n := 0
	for _, q := range r.forge.Requests() {
		if q.Method+" "+q.Path == line {
			n++
		}
	}
	return n
}

// compares counts the compares the poller asked of full: the first page
// of each commits list read.
func (r *pollRig) compares(full string) int {
	n := 0
	for _, q := range r.forge.Requests() {
		if q.Method == http.MethodGet && q.Path == "/api/v1/repos/"+full+"/commits" && q.Query.Get("page") == "1" {
			n++
		}
	}
	return n
}

// faults is the rig's PGStore with chosen calls failing, by method name.
type faults struct {
	*factoryd.PGStore
	mu   sync.Mutex
	fail map[string]bool
}

var errInjected = errors.New("injected store fault")

// faults puts a faults store under the poller and answers it.
func (r *pollRig) faults(names ...string) *faults {
	f := &faults{PGStore: r.store, fail: map[string]bool{}}
	f.set(true, names...)
	r.poller.Store = f
	return f
}

func (f *faults) set(on bool, names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range names {
		f.fail[n] = on
	}
}

func (f *faults) err(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail[name] {
		return errInjected
	}
	return nil
}

func (f *faults) ChainHead(ctx context.Context, repository string) (int64, error) {
	if err := f.err("ChainHead"); err != nil {
		return 0, err
	}
	return f.PGStore.ChainHead(ctx, repository)
}

func (f *faults) ChainCovered(ctx context.Context, repository string) (map[string]int64, error) {
	if err := f.err("ChainCovered"); err != nil {
		return nil, err
	}
	return f.PGStore.ChainCovered(ctx, repository)
}

func (f *faults) MergedCardCommits(ctx context.Context, repository string, shas []string) (map[string]int64, error) {
	if err := f.err("MergedCardCommits"); err != nil {
		return nil, err
	}
	return f.PGStore.MergedCardCommits(ctx, repository, shas)
}

func (f *faults) UncarriedMerged(ctx context.Context, repository string) ([]kernel.Task, error) {
	if err := f.err("UncarriedMerged"); err != nil {
		return nil, err
	}
	return f.PGStore.UncarriedMerged(ctx, repository)
}

func (f *faults) RecordChainRun(ctx context.Context, repository string, pr int64, sha string, run, index int64, status string) error {
	if err := f.err("RecordChainRun"); err != nil {
		return err
	}
	return f.PGStore.RecordChainRun(ctx, repository, pr, sha, run, index, status)
}

func (f *faults) RecordChainHead(ctx context.Context, repository, sha string, run, index int64, status string) error {
	if err := f.err("RecordChainHead"); err != nil {
		return err
	}
	return f.PGStore.RecordChainHead(ctx, repository, sha, run, index, status)
}

func (f *faults) ChainGreen(ctx context.Context, repository string) (int64, error) {
	if err := f.err("ChainGreen"); err != nil {
		return 0, err
	}
	return f.PGStore.ChainGreen(ctx, repository)
}

func (f *faults) RecordChainGreen(ctx context.Context, repository, sha string, run, index int64) error {
	if err := f.err("RecordChainGreen"); err != nil {
		return err
	}
	return f.PGStore.RecordChainGreen(ctx, repository, sha, run, index)
}

func (f *faults) UnmappedChainRuns(ctx context.Context) (map[string][]int64, error) {
	if err := f.err("UnmappedChainRuns"); err != nil {
		return nil, err
	}
	return f.PGStore.UnmappedChainRuns(ctx)
}

func (f *faults) SetChainRunIndex(ctx context.Context, repository string, runID, index int64) error {
	if err := f.err("SetChainRunIndex"); err != nil {
		return err
	}
	return f.PGStore.SetChainRunIndex(ctx, repository, runID, index)
}

func (f *faults) UnsettledChainCommits(ctx context.Context, repository string, shas []string) (map[string]bool, error) {
	if err := f.err("UnsettledChainCommits"); err != nil {
		return nil, err
	}
	return f.PGStore.UnsettledChainCommits(ctx, repository, shas)
}

func (f *faults) RefreshChainStatus(ctx context.Context, repository, sha, status string) error {
	if err := f.err("RefreshChainStatus"); err != nil {
		return err
	}
	return f.PGStore.RefreshChainStatus(ctx, repository, sha, status)
}

func (f *faults) HeldPlanCards(ctx context.Context, repository string) ([]kernel.Task, error) {
	if err := f.err("HeldPlanCards"); err != nil {
		return nil, err
	}
	return f.PGStore.HeldPlanCards(ctx, repository)
}

func (f *faults) InsertAlert(ctx context.Context, a factoryd.Alert) (int64, error) {
	if err := f.err("InsertAlert"); err != nil {
		return 0, err
	}
	return f.PGStore.InsertAlert(ctx, a)
}

func (f *faults) ResolveChainUncarried(ctx context.Context, repository string, standing []string) error {
	if err := f.err("ResolveChainUncarried"); err != nil {
		return err
	}
	return f.PGStore.ResolveChainUncarried(ctx, repository, standing)
}
