package forge_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type memObjects struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (o *memObjects) Put(_ context.Context, k string, b []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string][]byte{}
	}
	o.m[k] = b
	return nil
}

func (o *memObjects) Get(_ context.Context, k string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.m[k], nil
}

func (o *memObjects) Delete(context.Context, string) error { return nil }

// sweepRig is a runner on a Postgres store and a fake Forgejo that holds the
// project demo-app and the bot's fork of it.
type sweepRig struct {
	t      *testing.T
	fj     *forgetest.Forgejo
	pg     *factoryd.PGStore
	fork   string
	sha    string // main of demo-app
	runner *factoryd.Runner
}

const sweepRepo = "demo-app/demo-app"

func newSweepRig(t *testing.T, projects map[string]string) *sweepRig {
	t.Helper()
	fj, f := newForge(t)
	newRepo(t, fj, sweepRepo, map[string]string{"README.md": "demo\n"})
	if err := f.EnsureFork(context.Background(), kernel.Repo{Owner: "demo-app", Name: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{}
	for name, repository := range projects {
		tree.Projects[name] = policy.ProjectConfig{Repository: repository}
	}
	v := policy.Version{ID: 7, Commit: "c7", Tree: tree}
	cfg := factorydtest.Config(func() policy.Version { return v })
	pg := factorydtest.Store(t, "forge")
	runner, err := factoryd.NewRunner(cfg, pg, nil, f, nil, &memObjects{}, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(runner.WaitRungs)
	return &sweepRig{t: t, fj: fj, pg: pg, fork: fj.BotUser + "/demo-app", sha: fj.Branch(sweepRepo, "main"), runner: runner}
}

func (s *sweepRig) branches() []string {
	bs := s.fj.Branches(s.fork)
	slices.Sort(bs)
	return bs
}

// card files id in status, ended at the time given (the zero time: never).
func (s *sweepRig) card(id, status string, ended time.Time) {
	s.t.Helper()
	ctx := context.Background()
	if err := s.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Status: "in-review", Repository: sweepRepo, Objective: id, Track: "direct"}); err != nil {
		s.t.Fatal(err)
	}
	if status != "in-review" {
		if err := s.pg.TransitionTask(ctx, id, []string{"in-review"}, status); err != nil {
			s.t.Fatal(err)
		}
	}
	if !ended.IsZero() {
		if _, err := s.pg.DB().Exec(`UPDATE tasks SET finished_at = $2 WHERE id = $1`, id, ended); err != nil {
			s.t.Fatal(err)
		}
	}
}

func TestSweepKeepsTheBranchOfACardThatHasNotEnded(t *testing.T) {
	s := newSweepRig(t, map[string]string{"demo-app": sweepRepo})
	s.card("t-run", "in-review", time.Time{})
	s.fj.SetBranch(s.fork, "factory/t-run", s.sha)
	if err := s.runner.SweepBranches(context.Background(), time.Now().Add(365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.branches(), "factory/t-run") {
		t.Errorf("branches = %v, want factory/t-run kept", s.branches())
	}
}

// A plan's salvage branches go a retention after the plan closed, also when it closed with no plan_closed
// row: a close in Forgejo before any of its work reached main. Those of an open plan stay, and so do those
// of a plan whose last card ended since: its stage's work was saved then.
func TestSweepDropsTheSalvageOfAClosedPlan(t *testing.T) {
	s := newSweepRig(t, map[string]string{"demo-app": sweepRepo})
	now := time.Now()
	for _, id := range []string{"t-shut", "t-open", "t-late"} {
		s.card(id, "in-review", time.Time{})
		if id != "t-open" {
			if err := s.pg.EndClosed(t.Context(), id, []string{"in-review"}, "closed in Forgejo by ana"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.pg.CreateTask(t.Context(), kernel.Task{ID: "t-card", Kind: "agent", Status: "in-review", Repository: sweepRepo, Objective: "a card", Track: "direct",
		Source: kernel.SourcePlan, Parent: "t-late", PlanKey: "one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pg.DB().Exec(`UPDATE tasks SET status = 'closed', finished_at = $1 WHERE id = 't-card'`, now.Add(35*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	all := []string{"salvage/t-late", "salvage/t-open", "salvage/t-shut", "salvage/t-shut.0a1b2c3d"}
	for _, b := range all {
		s.fj.SetBranch(s.fork, b, s.sha)
	}
	for _, step := range []struct {
		days int
		want []string
	}{{1, all}, {40, all[:2]}, {70, all[1:2]}} {
		if err := s.runner.SweepBranches(t.Context(), now.Add(time.Duration(step.days)*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		got := slices.DeleteFunc(s.branches(), func(b string) bool { return !strings.HasPrefix(b, "salvage/") })
		if !slices.Equal(got, step.want) {
			t.Errorf("after %d days the salvage branches are %v, want %v", step.days, got, step.want)
		}
	}
}
