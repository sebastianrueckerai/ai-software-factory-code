package gates_test

import (
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g8reports is a script of a pod that runs and reports exit and output as a reproduction run.
func g8reports(exit int, output string) podScript {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "repro", Repro: &harness.Repro{Exit: exit, Output: output}})
	// the worker ends every line it prints
	return podScript{status: `{"phase":"Running","podIP":"127.0.0.1"}`, log: string(b) + "\n"}
}

// g8podRig is the rig with its runner on the cluster, a task that has a reproduction command.
func g8podRig(t *testing.T, change func(*kernel.Task)) (*rig, *podCluster) {
	t.Helper()
	r := newRig(t, nil)
	c := newPodCluster(t)
	r.cfg.Cluster = r.pg
	runner, err := factoryd.NewRunner(r.cfg, r.pg, c.kube, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: r.gateway.litellm()}, r.objects, r.gateway.supervisor())
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(runner.WaitRungs)
	r.runner = runner
	r.card(func(tk *kernel.Task) {
		tk.ReproCommand = "go test ./internal/x -run TestY"
		if change != nil {
			change(tk)
		}
	})
	return r, c
}
