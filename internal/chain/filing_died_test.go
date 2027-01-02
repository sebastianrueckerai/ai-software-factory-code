package chain_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// recorded gives the rig's pollers a timeline, which records the cards filed.
func (r *verdictRig) recorded() {
	o := objectstest.New(r.t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, Store: r.store, Events: r.store}
	r.poller.Timeline, r.main.Timeline = tl, tl
}

// A repair card of a red deploy whose filing died between its issue and its
// row is filed on that issue by the next tick.
func TestADeploysRepairThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	r := newVerdictRig(t, demoProject("flux/platform"))
	r.recorded()
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "flux/platform", "failure", "")
	revive := factorydtest.DieBeforeRow(t, r.store, r.forge)
	r.tick()
	r.tick()
	factorydtest.WantStranded(t, r.store, r.forge, verdictDemo, kernel.SourceChainRepair)
	revive()
	r.tick()
	r.tick()
	factorydtest.WantOneFiling(t, r.store, r.forge, verdictDemo, kernel.SourceChainRepair, 1)
}

// The same for the repair card of a red main, which the pause then names.
func TestAMainsRepairThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	r.recorded()
	run := r.run(verdictDemo, r.push(verdictDemo), "failure", forgetest.Job{Name: "check", Status: "failure", Attempt: 1})
	r.tick()
	r.setJobs(run, "failure", map[string]string{"check": "failure"})
	revive := factorydtest.DieBeforeRow(t, r.store, r.forge)
	r.tick()
	r.tick()
	factorydtest.WantStranded(t, r.store, r.forge, verdictDemo, kernel.SourceMainFix)
	revive()
	r.tick()
	r.tick()
	events := 1
	if plans.IsUnbound(kernel.Task{Source: kernel.SourceMainFix}) {
		events = 0
	}
	card := factorydtest.WantOneFiling(t, r.store, r.forge, verdictDemo, kernel.SourceMainFix, events)
	if p, _ := r.pause(verdictDemo); p.FixTask != card.ID {
		t.Errorf("the pause names %q, want %s", p.FixTask, card.ID)
	}
}
