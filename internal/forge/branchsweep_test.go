package forge_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

type noWorkflows struct{ factoryd.Workflows }

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

func (o *memObjects) Delete(context.Context, string) error { return nil }

// sweepRig is a runner on a Postgres store and a fake Forgejo that holds the
// project demo-app and the bot's fork of it.
type sweepRig struct {
	*exportRig
	runner *factoryd.Runner
}

func newSweepRig(t *testing.T, projects map[string]string) *sweepRig {
	t.Helper()
	r := newExportRig(t)
	if err := r.f.EnsureFork(context.Background(), kernel.Repo{Owner: "demo-app", Name: "demo-app"}); err != nil {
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
		Policy:               func() policy.Version { return v },
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) {
			return v, true, nil
		},
		Workflows:   noWorkflows{},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
	runner, err := factoryd.NewRunner(cfg, r.pg, nil, r.f, nil, &memObjects{}, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	return &sweepRig{exportRig: r, runner: runner}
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
	if err := s.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Status: "in-review", Repository: exportRepo, Objective: id, Track: "direct"}); err != nil {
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
	s := newSweepRig(t, map[string]string{"demo-app": exportRepo})
	s.card("t-run", "in-review", time.Time{})
	s.fj.SetBranch(s.fork, "factory/t-run", s.sha)
	if err := s.runner.SweepBranches(context.Background(), time.Now().Add(365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.branches(), "factory/t-run") {
		t.Errorf("branches = %v, want factory/t-run kept", s.branches())
	}
}
