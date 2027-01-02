package kube_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// Classify names who ended a session by the first rule that holds: a
// worker's own report first, then the platform's causes, then the pod's
// own limits. A kill counts only for this pod inside its life plus a
// minute, a kernel kill names no container so the limit is the ended
// one's, and a stop factoryd sent for a decision keeps that decision
// whatever killed the pod. A platform cause gives the card a line; no
// cause gives none.
func TestClassifyNamesTheFirstCauseThatHolds(t *testing.T) {
	end := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	kill := func(source, constraint string, at time.Time) kube.KernelKill {
		return kube.KernelKill{Source: source, Node: "sf-2", PodUID: "uid-1", Constraint: constraint, At: at}
	}
	guard := kill("guard", "", end.Add(-time.Minute))
	ended137 := []kube.ContainerState{{Name: "agent", State: "terminated", Reason: "Error", ExitCode: 137, MemoryLimit: "4Gi"}}
	for _, c := range []struct {
		name   string
		change func(*kube.DeathFacts)
		want   kube.DeathRecord
	}{
		{"nothing points at a cause", func(f *kube.DeathFacts) {},
			kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone}},
		{"the worker reported its own end", func(f *kube.DeathFacts) { f.Reported, f.Kills = true, []kube.KernelKill{guard} },
			kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone}},
		{"the guard killed the pod", func(f *kube.DeathFacts) { f.Kills = []kube.KernelKill{guard} },
			kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleGuardKill, KillSource: "guard"}},
		{"a kill of another pod or after the window is none of this one's", func(f *kube.DeathFacts) {
			other := guard
			other.PodUID = "uid-2"
			f.Kills = []kube.KernelKill{other, kill("guard", "", end.Add(61*time.Second)), kill("guard", "", end.Add(-2*time.Hour))}
		}, kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone}},
		{"the guard killed a pod factoryd stopped for a decision", func(f *kube.DeathFacts) {
			f.Kills, f.Decided, f.StoppedByFactory = []kube.KernelKill{guard}, true, true
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleGuardKill, KillSource: "guard", Decided: true}},
		{"the node ran out of memory", func(f *kube.DeathFacts) {
			f.Kills = []kube.KernelKill{kill("kernel", "CONSTRAINT_NONE", end.Add(time.Minute))}
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleNodeOOM, KillSource: "kernel"}},
		{"the node evicted the pod under pressure", func(f *kube.DeathFacts) {
			f.Pod.Reason, f.Pod.Message = "Evicted", "The node was low on resource: memory. Threshold quantity: 100Mi, available: 90Mi."
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleNodePressure, Resource: "memory"}},
		{"the node restarted", func(f *kube.DeathFacts) {
			f.BootAtStart, f.Node = "boot-1", &kube.NodeState{Name: "sf-2", BootID: "boot-2", Ready: true}
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleNodeRebooted}},
		{"the node went not ready during the session", func(f *kube.DeathFacts) {
			f.Node, f.NodeNotReadyDuring = &kube.NodeState{Name: "sf-2", Ready: true}, true
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleNodeNotReady}},
		{"Kubernetes stopped the pod", func(f *kube.DeathFacts) {
			f.Pod.Conditions = []kube.PodCondition{{Type: "DisruptionTarget", Status: "True", Reason: "PreemptionByScheduler"}}
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleDisruption, Condition: "PreemptionByScheduler"}},
		{"the scheduler preempted a pod gone before it was read", func(f *kube.DeathFacts) {
			f.PodGone, f.Events = true, []kube.PodEvent{{Reason: "Started"}, {Reason: "Killing"}, {Reason: "Preempted"}}
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleDisruption, Condition: "PreemptionByScheduler"}},
		{"the taint manager evicted a pod gone before it was read", func(f *kube.DeathFacts) {
			f.PodGone, f.Events = true, []kube.PodEvent{{Reason: "TaintManagerEviction"}, {Reason: "Killing"}}
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleDisruption, Condition: "DeletionByTaintManager"}},
		{"a pod gone whose events name no cause", func(f *kube.DeathFacts) {
			f.PodGone, f.Events = true, []kube.PodEvent{{Reason: "Started"}, {Reason: "Killing"}}
		}, kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleDeleted}},
		{"the pod was gone after a factory restart", func(f *kube.DeathFacts) { f.AfterRestart = true },
			kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleGoneAfterRestart}},
		{"something outside deleted the pod", func(f *kube.DeathFacts) { f.Pod.Deleting = true },
			kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleDeleted}},
		{"factoryd deleted the pod itself", func(f *kube.DeathFacts) { f.PodGone, f.StoppedByFactory = true, true },
			kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone}},
		{"the container hit its memory limit", func(f *kube.DeathFacts) {
			f.Pod.Containers = []kube.ContainerState{{Name: "agent", State: "terminated", Reason: "OOMKilled", ExitCode: 137, MemoryLimit: "2Gi"}}
		}, kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit, Container: "agent", Reason: "OOMKilled", ExitCode: 137, Limit: "2Gi"}},
		{"the kernel killed the pod at its memory cgroup's limit", func(f *kube.DeathFacts) {
			f.Pod.Containers = ended137
			f.Kills = []kube.KernelKill{kill("kernel", "CONSTRAINT_MEMCG", end)}
		}, kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit, Container: "agent", Reason: "Error", ExitCode: 137, Limit: "4Gi", KillSource: "kernel"}},
		{"an emptyDir past its limit", func(f *kube.DeathFacts) {
			f.Pod.Reason, f.Pod.Message = "Evicted", `Usage of EmptyDir volume "tmp" exceeds the limit "4Gi". `
		}, kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleStorageLimit, Resource: "tmp", Limit: "4Gi"}},
		{"the pod's local storage past its total", func(f *kube.DeathFacts) {
			f.Pod.Reason, f.Pod.Message = "Evicted", "Pod ephemeral local storage usage exceeds the total limit of containers 8Gi. "
		}, kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleStorageLimit, Resource: "ephemeral-storage", Limit: "8Gi"}},
		{"a container's local storage past its limit", func(f *kube.DeathFacts) {
			f.Pod.Reason, f.Pod.Message = "Evicted", `Container agent exceeded its local ephemeral storage limit "2Gi". `
		}, kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleStorageLimit, Resource: "ephemeral-storage", Limit: "2Gi"}},
		{"the kubelet ended the pod at its deadline", func(f *kube.DeathFacts) { f.Pod.Reason = "DeadlineExceeded" },
			kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleDeadline}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := kube.DeathFacts{Started: end.Add(-time.Hour), Ended: end}
			f.Pod.Node, f.Pod.UID = "sf-2", "uid-1"
			c.change(&f)
			r := kube.Classify(f)
			want := c.want
			want.At, want.Node, want.PodUID = end, "sf-2", "uid-1"
			if r.Class != want.Class || r.Rule != want.Rule || r.Node != want.Node || r.PodUID != want.PodUID || !r.At.Equal(want.At) ||
				r.Container != want.Container || r.Reason != want.Reason || r.ExitCode != want.ExitCode || r.Condition != want.Condition ||
				r.Resource != want.Resource || r.Limit != want.Limit || r.KillSource != want.KillSource || r.Decided != want.Decided {
				t.Fatalf("Classify = %+v\nwant %+v", r, want)
			}
			lines := kube.GateLines(r, "", true)
			if (r.Class == kube.DeathPlatform && len(lines) == 0) || (r.Class == kube.DeathUnknown && len(lines) != 0) {
				t.Fatalf("the card's lines for %s/%s: %q", r.Class, r.Rule, lines)
			}
		})
	}
}

// A disruption names its cause when Kubernetes names it, and a deletion
// whose cause Kubernetes does not name keeps its plain words. An end that no
// rule names reads as what was measured of it: the exit code, the
// pod's life, and the kernel logs only when they were read.
func TestShortNamesWhatEndedThePod(t *testing.T) {
	start := time.Date(2027, 1, 2, 12, 35, 51, 0, time.UTC)
	for _, c := range []struct {
		r    kube.DeathRecord
		want string
	}{
		{kube.DeathRecord{Rule: kube.RuleDisruption, Condition: "PreemptionByScheduler"}, "Kubernetes stopped the pod: a pod of higher priority took its place"},
		{kube.DeathRecord{Rule: kube.RuleDisruption, Condition: "DeletionByTaintManager"}, "Kubernetes stopped the pod: its node was marked for eviction"},
		{kube.DeathRecord{Rule: kube.RuleDisruption, Condition: "SomethingNew"}, "Kubernetes stopped the pod"},
		{kube.DeathRecord{Rule: kube.RuleDeleted}, "the pod was deleted outside the factory"},
		{kube.DeathRecord{Rule: kube.RuleNone}, "no cluster cause found"},
		{kube.DeathRecord{Rule: kube.RuleNone, ExitCode: 128, Reason: "Error", Started: start, Finished: start.Add(23*time.Minute + 29*time.Second), At: start.Add(2 * time.Hour), KernelRead: true},
			"the pod's container ended after 23m with exit code 128, the code that a lost gVisor sandbox leaves, and no line of the nodes' kernel logs named a kill of it"},
		{kube.DeathRecord{Rule: kube.RuleNone, ExitCode: 128, Reason: "StartError"}, "the pod's container ended with exit code 128"},
		{kube.DeathRecord{Rule: kube.RuleNone, ExitCode: 1, Reason: "Error", Started: start, At: start.Add(3 * time.Minute)}, "the pod's container ended with exit code 1"},
	} {
		if got := c.r.Short(); got != c.want {
			t.Errorf("Short of %s/%s = %q, want %q", c.r.Rule, c.r.Condition, got, c.want)
		}
	}
}
