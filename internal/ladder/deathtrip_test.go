package ladder_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// The death of the session before a stop reaches the stop's case as typed facts with the
// last command the session ran, so the rung that reads the case names the right command;
// a stop with no death carries none.
func TestTheDeathBeforeAStopReachesItsCaseAsFacts(t *testing.T) {
	w := newWorld(t)
	w.task("t-death", "running")
	w.task("t-plain", "running")
	death := &kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit, Reason: "OOMKilled", ExitCode: 137,
		Container: "worker", Limit: "4Gi", LastCommand: "go test -race ./...", Lines: []string{"the line"}}
	out := w.trip(factoryd.TripInput{TaskID: "t-death", Reason: factoryd.CapReached, Kind: factoryd.CaseSessionCap, Death: death})
	d, _ := w.caseByID(out.CaseID).Facts["death"].(map[string]any)
	if d["class"] != "own_limit" || d["rule"] != "memory_limit" || d["reason"] != "OOMKilled" || d["exit_code"] != float64(137) ||
		d["container"] != "worker" || d["limit"] != "4Gi" || d["last_command"] != "go test -race ./..." {
		t.Fatalf("the case's death facts = %v, want the memory limit on go test -race ./...", d)
	}
	if lines, _ := d["lines"].([]any); len(lines) != 1 || lines[0] != "the line" {
		t.Fatalf("the death's lines = %v, want the one line", d["lines"])
	}
	plain := w.trip(factoryd.TripInput{TaskID: "t-plain", Reason: factoryd.CapReached, Kind: factoryd.CaseSessionCap})
	if _, ok := w.caseByID(plain.CaseID).Facts["death"]; ok {
		t.Fatal("a stop with no death carries a death fact")
	}
}
