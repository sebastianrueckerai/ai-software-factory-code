package messenger_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// deliverObjects is the runner's object store; a refused message writes nothing to it.
type deliverObjects struct{ objects.ObjectStore }

// deliverLeases holds no server for any task.
type deliverLeases struct{}

func (deliverLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (deliverLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// deliverNoWorkflows starts none: the runner is only asked what it holds live.
type deliverNoWorkflows struct{ factoryd.Workflows }

func TestAMessageToATaskWithoutARunningSessionIsRefused(t *testing.T) {
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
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
		Gates:                &factoryd.GateWatch{},
		Workflows:            deliverNoWorkflows{},
		LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
		Leases:               deliverLeases{},
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Policy:               func() policy.Version { return v },
		PolicyVersion:        func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
	}
	s := pgStore(t, "deliver", `TRUNCATE tasks CASCADE`)
	runner, err := factoryd.NewRunner(cfg, s, nil, nil, nil, deliverObjects{}, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"anna", kernel.ChatUser} {
		err := runner.MessageSession(t.Context(), "t3", user, "hello")
		if !errors.Is(err, factoryd.ErrNoLiveSession) || errors.Is(err, factoryd.ErrSessionStarting) {
			t.Fatalf("MessageSession from %s to a task without a session = %v, want ErrNoLiveSession", user, err)
		}
	}
}
