package session_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The card's record names a session's death from the cluster's cause: a
// person reading the card learns the node's guard, the node's memory, the
// eviction, the restart or the pod's own limit — and what has no cause
// stays unknown, the factory's own stop included.
func TestASessionDeathNamesItsCauseOnTheCard(t *testing.T) {
	end := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	inWindow := end.Add(-time.Minute)
	kill := func(source, constraint string) factoryd.KernelKill {
		return factoryd.KernelKill{Source: source, Node: "sf-2", PodUID: "uid-1", Constraint: constraint, At: inWindow}
	}
	for _, c := range []struct {
		name   string
		change func(*factoryd.DeathFacts)
		class  factoryd.DeathClass
		rule   factoryd.DeathRule
	}{
		{"the guard killed the pod", func(f *factoryd.DeathFacts) { f.Kills = []factoryd.KernelKill{kill("guard", "")} },
			factoryd.DeathPlatform, factoryd.RuleGuardKill},
		{"the node ran out of memory", func(f *factoryd.DeathFacts) { f.Kills = []factoryd.KernelKill{kill("kernel", "CONSTRAINT_NONE")} },
			factoryd.DeathPlatform, factoryd.RuleNodeOOM},
		{"the node evicted the pod under pressure", func(f *factoryd.DeathFacts) {
			f.Pod.Reason = "Evicted"
			f.Pod.Message = "The node was low on resource: ephemeral-storage. Threshold quantity: 10Gi, available: 9Gi."
		}, factoryd.DeathPlatform, factoryd.RuleNodePressure},
		{"the node restarted", func(f *factoryd.DeathFacts) {
			f.BootAtStart = "boot-1"
			f.Node = &factoryd.NodeState{Name: "sf-2", BootID: "boot-2", Ready: true}
		}, factoryd.DeathPlatform, factoryd.RuleNodeRebooted},
		{"the node stopped answering", func(f *factoryd.DeathFacts) { f.NodeGone = true },
			factoryd.DeathPlatform, factoryd.RuleNodeNotReady},
		{"the pod was deleted", func(f *factoryd.DeathFacts) { f.PodGone = true },
			factoryd.DeathPlatform, factoryd.RuleDeleted},
		{"the pod hit its own memory limit", func(f *factoryd.DeathFacts) {
			f.Pod.Containers = []factoryd.ContainerState{{Name: "agent", State: "terminated", Reason: "OOMKilled", ExitCode: 137, MemoryLimit: "4Gi"}}
		}, factoryd.DeathOwnLimit, factoryd.RuleMemoryLimit},
		{"the pod outgrew its storage", func(f *factoryd.DeathFacts) {
			f.Pod.Reason = "Evicted"
			f.Pod.Message = `Usage of EmptyDir volume "tmp" exceeds the limit "4Gi". `
		}, factoryd.DeathOwnLimit, factoryd.RuleStorageLimit},
		{"nothing points at a cause", func(f *factoryd.DeathFacts) {}, factoryd.DeathUnknown, factoryd.RuleNone},
		{"the factory stopped it itself", func(f *factoryd.DeathFacts) { f.StoppedByFactory = true },
			factoryd.DeathUnknown, factoryd.RuleNone},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := factoryd.DeathFacts{Ended: end, Started: end.Add(-time.Hour)}
			f.Pod.Node = "sf-2"
			f.Pod.UID = "uid-1"
			c.change(&f)
			r := factoryd.Classify(f)
			if r.Class != c.class || r.Rule != c.rule {
				t.Fatalf("class = %s/%s, want %s/%s", r.Class, r.Rule, c.class, c.rule)
			}
			lines := factoryd.GateLines(r, "", true)
			if r.Class == factoryd.DeathPlatform && len(lines) == 0 {
				t.Fatalf("the card's lines do not name the cause: %q", lines)
			}
			if r.Class == factoryd.DeathUnknown && len(lines) != 0 {
				t.Fatalf("a causeless death names a cause: %q", lines)
			}
		})
	}
}
