package session_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// The card's record names a session's death from the cluster's cause: a
// person reading the card learns the node's guard, the node's memory, the
// eviction, the restart or the pod's own limit — and what has no cause
// stays unknown, the factory's own stop included.
func TestASessionDeathNamesItsCauseOnTheCard(t *testing.T) {
	end := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	inWindow := end.Add(-time.Minute)
	kill := func(source, constraint string) kube.KernelKill {
		return kube.KernelKill{Source: source, Node: "sf-2", PodUID: "uid-1", Constraint: constraint, At: inWindow}
	}
	for _, c := range []struct {
		name   string
		change func(*kube.DeathFacts)
		class  kube.DeathClass
		rule   kube.DeathRule
	}{
		{"the guard killed the pod", func(f *kube.DeathFacts) { f.Kills = []kube.KernelKill{kill("guard", "")} },
			kube.DeathPlatform, kube.RuleGuardKill},
		{"the node ran out of memory", func(f *kube.DeathFacts) { f.Kills = []kube.KernelKill{kill("kernel", "CONSTRAINT_NONE")} },
			kube.DeathPlatform, kube.RuleNodeOOM},
		{"the node evicted the pod under pressure", func(f *kube.DeathFacts) {
			f.Pod.Reason = "Evicted"
			f.Pod.Message = "The node was low on resource: ephemeral-storage. Threshold quantity: 10Gi, available: 9Gi."
		}, kube.DeathPlatform, kube.RuleNodePressure},
		{"the node restarted", func(f *kube.DeathFacts) {
			f.BootAtStart = "boot-1"
			f.Node = &kube.NodeState{Name: "sf-2", BootID: "boot-2", Ready: true}
		}, kube.DeathPlatform, kube.RuleNodeRebooted},
		{"the node stopped answering", func(f *kube.DeathFacts) { f.NodeGone = true },
			kube.DeathPlatform, kube.RuleNodeNotReady},
		{"the pod was deleted", func(f *kube.DeathFacts) { f.PodGone = true },
			kube.DeathPlatform, kube.RuleDeleted},
		{"the pod hit its own memory limit", func(f *kube.DeathFacts) {
			f.Pod.Containers = []kube.ContainerState{{Name: "agent", State: "terminated", Reason: "OOMKilled", ExitCode: 137, MemoryLimit: "4Gi"}}
		}, kube.DeathOwnLimit, kube.RuleMemoryLimit},
		{"the pod outgrew its storage", func(f *kube.DeathFacts) {
			f.Pod.Reason = "Evicted"
			f.Pod.Message = `Usage of EmptyDir volume "tmp" exceeds the limit "4Gi". `
		}, kube.DeathOwnLimit, kube.RuleStorageLimit},
		{"nothing points at a cause", func(f *kube.DeathFacts) {}, kube.DeathUnknown, kube.RuleNone},
		{"the factory stopped it itself", func(f *kube.DeathFacts) { f.StoppedByFactory = true },
			kube.DeathUnknown, kube.RuleNone},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := kube.DeathFacts{Ended: end, Started: end.Add(-time.Hour)}
			f.Pod.Node = "sf-2"
			f.Pod.UID = "uid-1"
			c.change(&f)
			r := kube.Classify(f)
			if r.Class != c.class || r.Rule != c.rule {
				t.Fatalf("class = %s/%s, want %s/%s", r.Class, r.Rule, c.class, c.rule)
			}
			lines := kube.GateLines(r, "", true)
			if r.Class == kube.DeathPlatform && len(lines) == 0 {
				t.Fatalf("the card's lines do not name the cause: %q", lines)
			}
			if r.Class == kube.DeathUnknown && len(lines) != 0 {
				t.Fatalf("a causeless death names a cause: %q", lines)
			}
		})
	}
}
