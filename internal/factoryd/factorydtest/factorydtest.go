// Package factorydtest is the test kit of the rigs that build the engine:
// the store on the package's emptied database and the RunnerConfig they
// share.
package factorydtest

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

var (
	mu     sync.Mutex
	stores = map[*sql.DB]*factoryd.PGStore{}
)

// Store is the store on schematest.Empty's database of name, with a seal
// key set. The binary opens it once per database, since an open runs the
// migration check; no test closes it.
func Store(t testing.TB, name string) *factoryd.PGStore {
	t.Helper()
	dsn, db := schematest.Empty(t, name)
	mu.Lock()
	defer mu.Unlock()
	s := stores[db]
	if s == nil {
		var err error
		if s, err = factoryd.OpenStore(context.Background(), dsn); err != nil {
			t.Fatal(err)
		}
		stores[db] = s
	}
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	return s
}

// Config is a RunnerConfig that factoryd.NewRunner takes, with inForce as
// the policy in force and the one version known, no leases, no gate
// waits, no last failure, and workflows a rig sets when its runner starts
// or signals one. A rig edits what it needs before NewRunner.
func Config(inForce func() policy.Version) factoryd.RunnerConfig {
	return factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		GateImage:            "reg/gate@sha256:abc",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		WorkerPort:           harness.MessagePort,
		Models:               activityio.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases:               noLeases{},
		Gates:                &factoryd.GateWatch{},
		Policy:               inForce,
		PolicyVersion: func(_ context.Context, id int64) (policy.Version, bool, error) {
			v := inForce()
			return v, id == v.ID, nil
		},
		Workflows:   noWorkflows{},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
}

type noLeases struct{}

func (noLeases) LiveAddresses(context.Context) (map[string][]string, error)         { return nil, nil }
func (noLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) { return nil, nil }

// noWorkflows fails a test that reaches it with a nil-interface panic.
type noWorkflows struct{ factoryd.Workflows }

// StaleStore reads task ID as Status, as an attempt read it before
// another attempt moved it.
type StaleStore struct {
	*factoryd.PGStore
	ID, Status string
}

func (s StaleStore) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	t, ok, err := s.PGStore.Task(ctx, id)
	if id == s.ID {
		t.Status = s.Status
	}
	return t, ok, err
}
