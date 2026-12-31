package roll_test

import (
	"context"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// rtAlerts serves the alert rows the watch reads.
type rtAlerts struct{ rows []alerts.Alert }

func (a *rtAlerts) NewestAlertRows(context.Context, string, string) ([]alerts.Alert, error) {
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
	cfg := factorydtest.Config(func() policy.Version { return v })
	cfg.FactoryNamespace = "factory"
	cfg.Workflows = w.wf
	sup := &factoryd.SupervisorModel{GatewayURL: gatewayURL}
	r, err := factoryd.NewRunner(cfg, w.store.PGStore, w.kubeC, w.fj, nil, &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, sup)
	if err != nil {
		w.t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	w.t.Cleanup(r.WaitRungs)
	r.Rollout = &factoryd.RolloutChecks{Alerts: alerts, Probe: probe}
	return r
}

// activity runs the runner's activity name and decodes its answer into out.
func rtActivity(t *testing.T, r *factoryd.Runner, name string, out any, args ...any) error {
	t.Helper()
	var ts testsuite.WorkflowTestSuite
	return rtActivityIn(ts.NewTestActivityEnvironment(), r, name, out, args...)
}

// rtActivityIn is rtActivity in env.
func rtActivityIn(env *testsuite.TestActivityEnvironment, r *factoryd.Runner, name string, out any, args ...any) error {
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
