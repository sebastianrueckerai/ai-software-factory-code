package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The runner refuses a configuration it cannot serve: the egress canary
// and direct IP must be a name:port and an IP:port, the canary must not
// sit on the sandbox's DNS allowlist (its probe would fail every start),
// and the sandbox base, the registry, the gateway, the forge and the
// leases are required.
func TestNewRunnerRefusesAConfigurationItCannotServe(t *testing.T) {
	required := "runner: AgentNamespacePrefix, WorkerImage, SandboxBaseImage, RegistryHost, GatewayURL, GitBaseURL and Leases are required"
	good := func() factoryd.RunnerConfig {
		return factoryd.RunnerConfig{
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
			Gates:                &factoryd.GateWatch{},
			LastFailure:          func(context.Context, string, string) (string, error) { return "", nil },
			Leases:               noLeases{},
			Workflows:            factoryd.BoundedWorkflows{},
			Policy: func() policy.Version {
				return policy.Version{ID: 1, Tree: policy.Tree{Document: policy.Document{Limits: policy.Limits{AgentTime: time.Minute}}}}
			},
			PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) {
				return policy.Version{ID: 1, Tree: policy.Tree{Document: policy.Document{Limits: policy.Limits{AgentTime: time.Minute}}}}, true, nil
			},
		}
	}
	for _, tc := range []struct{ canary, directIP, want string }{
		{"example.com", "192.0.2.7:443", `runner: the egress canary must be a name and a port, is "example.com"`},
		{"example.com:0", "192.0.2.7:443", `runner: the egress canary must be a name and a port, is "example.com:0"`},
		{"", "192.0.2.7:443", `runner: the egress canary must be a name and a port, is ""`},
		{"example.com:443", "one.one.one.one:443", `runner: the egress direct IP must be an IP and a port, is "one.one.one.one:443"`},
		{"athens.platform.svc.cluster.local:3000", "192.0.2.7:443", "runner: the egress canary athens.platform.svc.cluster.local is on the sandbox's DNS allowlist, so its probe would fail every session's start"},
	} {
		cfg := good()
		cfg.EgressCanary, cfg.EgressDirectIP = tc.canary, tc.directIP
		if _, err := factoryd.NewRunner(cfg, newStore(t), nil, &forge.Forgejo{}, &factoryd.Completion{}, nil, &factoryd.SupervisorModel{}); err == nil || err.Error() != tc.want {
			t.Errorf("canary %q, direct IP %q: err = %v, want %s", tc.canary, tc.directIP, err, tc.want)
		}
	}
	for _, unset := range []func(*factoryd.RunnerConfig){
		func(c *factoryd.RunnerConfig) { c.SandboxBaseImage = "" },
		func(c *factoryd.RunnerConfig) { c.RegistryHost = "" },
		func(c *factoryd.RunnerConfig) { c.Leases = nil },
	} {
		cfg := good()
		unset(&cfg)
		if _, err := factoryd.NewRunner(cfg, newStore(t), nil, &forge.Forgejo{}, &factoryd.Completion{}, nil, &factoryd.SupervisorModel{}); err == nil || err.Error() != required {
			t.Fatalf("err = %v, want %s", err, required)
		}
	}
	if _, err := factoryd.NewRunner(good(), newStore(t), nil, &forge.Forgejo{}, &factoryd.Completion{}, nil, &factoryd.SupervisorModel{}); err != nil {
		t.Fatalf("example.com:443 and 192.0.2.7:443: %v", err)
	}
}
