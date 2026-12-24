package ladder_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// The platform card counts the ends a human must look at. A CI job's pod
// the scheduler preempted for a pod of higher priority is the priority
// classes working: beside two node kills it files no card, and with a
// third the card counts three and lists no preemption.
func TestThePlatformCardLeavesOutTheCIPodsTheSchedulerPreempted(t *testing.T) {
	w := newWorld(t)
	w.fj.Grant("sf/"+codeProject, w.fj.BotUser, "write")
	ctx := t.Context()
	now := time.Now()
	card := &factoryd.PlatformCard{Store: w.pg, Forgejo: w.f, Repo: kernel.Repo{Owner: "sf", Name: codeProject}, Kube: w.kube, Now: func() time.Time { return now }}
	put := func(runner string, ago time.Duration, rec kube.DeathRecord) {
		rec.Class, rec.At = kube.DeathPlatform, now.Add(-ago)
		if err := w.pg.PutPodDeath(ctx, kube.PodDeath{Kind: "ci", Runner: runner, Record: rec}); err != nil {
			t.Fatal(err)
		}
	}
	put("r-preempted", time.Minute, kube.DeathRecord{Rule: kube.RuleDisruption, Condition: kube.PreemptionByScheduler, Node: "sf-2"})
	put("r-oom-1", 2*time.Minute, kube.DeathRecord{Rule: kube.RuleNodeOOM, Node: "sf-1"})
	put("r-deleted", 3*time.Minute, kube.DeathRecord{Rule: kube.RuleDeleted})
	if err := card.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if cards, err := w.pg.PlatformCards(ctx); err != nil || len(cards) != 0 {
		t.Fatalf("platform cards %+v, %v; want none for two counted deaths beside a preemption", cards, err)
	}
	put("r-lost", 4*time.Minute, kube.DeathRecord{Rule: kube.RuleNodeNotReady, Node: "sf-0"})
	if err := card.Check(ctx); err != nil {
		t.Fatal(err)
	}
	cards, err := w.pg.PlatformCards(ctx)
	if err != nil || len(cards) != 1 {
		t.Fatalf("platform cards %+v, %v; want one for three counted deaths", cards, err)
	}
	face := cards[0].Objective
	if !strings.Contains(face, "3 times") || strings.Contains(face, "higher priority") ||
		!strings.Contains(face, "the node ran out of memory on sf-1") || !strings.Contains(face, "the pod was deleted outside the factory") || !strings.Contains(face, "the node stopped answering on sf-0") {
		t.Fatalf("the card's face:\n%s\nwant three deaths, the preemption not among them", face)
	}
}
