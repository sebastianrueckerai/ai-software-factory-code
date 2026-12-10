package roll_test

import (
	"context"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type rtNoLeases struct{}

func (rtNoLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (rtNoLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// rtAlerts serves the alert rows the watch reads.
type rtAlerts struct{ rows []factoryd.Alert }

func (a *rtAlerts) NewestAlertRows(context.Context, string, string) ([]factoryd.Alert, error) {
	return a.rows, nil
}

// rtRunnerOf is the runner of the activities a roll task's workflow calls,
// over the world's Forgejo and cluster: gatewayURL answers the smoke check
// ("" skips it), probe the dependency probes (nil skips them), alerts the
// platform alerts (nil reads none).
func (w *rtWorld) rtRunnerOf(gatewayURL string, probe func(context.Context) []string, alerts factoryd.AlertRowReader) *factoryd.Runner {
	w.t.Helper()
	o := objectstest.New(w.t)
	v, ok, err := w.store.PolicyVersion(context.Background(), 1)
	if err != nil || !ok {
		w.t.Fatalf("PolicyVersion = %v, %v", ok, err)
	}
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-", WorkerImage: "reg/worker@sha256:abc", SandboxBaseImage: "reg/sandbox-base@sha256:bcd",
		RegistryHost: "store.test", GatewayURL: "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL: "http://forgejo-http.forgejo.svc.cluster.local:3000", FactoryNamespace: "factory",
		Models: factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"}, AnswerTokens: 8192, HeadroomTokens: 16384,
		EgressCanary: "example.com:443", EgressDirectIP: "192.0.2.7:443", Supervisor: factoryd.SupervisorConfig{RepetitionEvents: 24},
		Leases: rtNoLeases{}, Gates: &factoryd.GateWatch{},
		Policy:        func() policy.Version { return v },
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
		Workflows:     w.wf, LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
	}
	sup := &factoryd.SupervisorModel{GatewayURL: gatewayURL}
	r, err := factoryd.NewRunner(cfg, w.store.PGStore, w.kubeC, w.fj, nil, &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, sup)
	if err != nil {
		w.t.Fatal(err)
	}
	r.Follow = &factoryd.FollowDeps{Alerts: alerts, Probe: probe}
	return r
}

// activity runs the runner's activity name and decodes its answer into out.
func rtActivity(t *testing.T, r *factoryd.Runner, name string, out any, args ...any) error {
	t.Helper()
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestActivityEnvironment()
	env.SetTestTimeout(30 * time.Second)
	r.RegisterActivities(env)
	val, err := env.ExecuteActivity(name, args...)
	if err != nil {
		return err
	}
	if out != nil {
		return val.(converter.EncodedValue).Get(out)
	}
	return nil
}
