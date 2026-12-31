package chain_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

func demoProject(requires ...string) map[string]policy.ProjectConfig {
	return map[string]policy.ProjectConfig{"demo": project(verdictDemo, requires...)}
}

// stallCards are demo's stall cards, oldest first.
func (r *verdictRig) stallCards() []kernel.Task {
	return r.cards(verdictDemo, kernel.SourceChainStall)
}

// finish ends card id done, as an answer or the heal pass does.
func (r *verdictRig) finish(id string) {
	r.t.Helper()
	card := r.task(id)
	if kernel.Final(card.Status) {
		return
	}
	if err := r.store.TransitionTask(r.t.Context(), id, []string{card.Status}, "done"); err != nil {
		r.t.Fatalf("finish %s: %v", id, err)
	}
}

// A run that holds the head past its bound files one human card at once,
// naming the run, and runs nothing again: Forgejo runs a run again only
// once it ended. A later tick adds nothing, and no repair card files.
func TestAStallAsksOnce(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "running")
	r.tick()
	if len(r.stallCards()) != 0 {
		t.Fatalf("within the bound: stall cards %d, want none", len(r.stallCards()))
	}
	r.past()
	r.tick()
	cards := r.stallCards()
	if len(cards) != 1 || cards[0].SHA != sha || !strings.Contains(cards[0].Objective, "CI run 1 running ("+public+"/sf/demo/actions/runs/1)") {
		t.Fatalf("stall cards %+v, want one naming the running run", cards)
	}
	r.tick()
	if len(r.reruns()) != 0 || len(r.stallCards()) != 1 || len(r.cards(verdictDemo, kernel.SourceChainRepair)) != 0 {
		t.Fatalf("a later tick: reruns %q, stall cards %d; want nothing new and no repair", r.reruns(), len(r.stallCards()))
	}
}

// The clock of a pending head starts anew at each start and end of a job, which
// the statuses of its commit tell: a run of long jobs is no stall, and a job
// that goes past the bound is one.
func TestARunWhoseJobsGoOnIsNoStall(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.past()
	run := r.run(verdictDemo, sha, "running",
		forgetest.Job{Name: "smoke", Status: "success", Attempt: 1, Started: r.now().Add(-bound), Stopped: r.now().Add(-bound / 2)},
		forgetest.Job{Name: "promote", Status: "running", Attempt: 1})
	r.tick()
	r.past()
	r.forge.Edit(func() { run.Jobs[1].Started = r.now().Add(-bound / 2) })
	r.tick()
	if len(r.stallCards()) != 0 {
		t.Fatalf("stall cards %+v half a bound after the start of promote, want none", r.stallCards())
	}
	r.past()
	r.tick()
	if len(r.stallCards()) != 1 {
		t.Fatalf("stall cards %+v more than a bound after the start of promote, want one", r.stallCards())
	}
}

// Job times that cannot be read are no evidence of a stall.
func TestAHeadWhoseJobTimesCannotBeReadIsNoStall(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "running", forgetest.Job{Name: "promote", Status: "running", Attempt: 1})
	r.tick()
	r.past()
	statuses := "/api/v1/repos/" + verdictDemo + "/commits/" + sha + "/statuses"
	r.fail("GET", statuses, 500, `{"message":"boom"}`)
	r.tick()
	if len(r.stallCards()) != 0 {
		t.Fatalf("stall cards %+v while the times cannot be read, want none", r.stallCards())
	}
	r.heal("GET", statuses)
	r.tick()
	if len(r.stallCards()) != 1 {
		t.Fatalf("stall cards %+v once the times are read, want one", r.stallCards())
	}
}

// "Dismiss" holds the ladder until the head changes: no card, no alert,
// across a restart too; the next head climbs afresh.
func TestADismissedStallAsksNothingUntilTheHeadChanges(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "running")
	r.tick()
	r.past()
	r.tick()
	first := r.stallCards()[0]
	if err := r.store.DismissChainStall(t.Context(), verdictDemo, sha, "sebastian"); err != nil {
		t.Fatal(err)
	}
	r.finish(first.ID)
	r.past()
	r.tick()
	restarted := &chain.ChainPoller{Forgejo: r.client, Store: r.store, Projects: r.store, Workflows: r.flows, Policy: r.poller.Policy, End: r.poller.End, Now: r.now, RedMain: r.poller.RedMain, EndRedMain: r.poller.EndRedMain}
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	open, _ := r.alerts(alerts.AlertChainStalled, verdictDemo)
	if len(r.stallCards()) != 1 || len(open) != 0 {
		t.Fatalf("after the dismissal: stall cards %d, open alerts %+v; want nothing new", len(r.stallCards()), open)
	}
	next := r.push(verdictDemo)
	r.run(verdictDemo, next, "running")
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.past()
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	cards := r.stallCards()
	if len(cards) != 2 || cards[1].SHA != next {
		t.Fatalf("the new head: stall cards %+v; want its card", cards)
	}
	if open, _ := r.alerts(alerts.AlertChainStalled, verdictDemo); len(open) != 1 {
		t.Fatalf("open stall alerts %+v, want the new head's", open)
	}
}

// A green head resolves the stall alert and closes the open stall card,
// which waits for its face with no issue: its close is factoryd's record
// alone, once, with no forge call.
func TestAGreenHeadClosesTheStallCard(t *testing.T) {
	r := newVerdictRig(t, demoProject("factory/roll"))
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.tick()
	r.past()
	r.tick()
	card := r.stallCards()[0]
	r.status(verdictDemo, sha, "factory/roll", "success", "")
	before := len(r.requests("POST")) + len(r.requests("PATCH"))
	r.tick()
	r.tick()
	closes := r.factoryCloses(card.ID)
	if len(closes) != 1 || !strings.Contains(closes[0], "The chain of sf/demo concluded green at "+sha+", so this stall no longer stands.") {
		t.Fatalf("close records %q, want one naming the green", closes)
	}
	if after := len(r.requests("POST")) + len(r.requests("PATCH")); after != before {
		t.Fatalf("forge writes %q %q, want none by the close", r.requests("POST"), r.requests("PATCH"))
	}
	if open, resolved := r.alerts(alerts.AlertChainStalled, verdictDemo); len(open) != 0 || len(resolved) != 1 {
		t.Fatalf("stall alerts open %+v resolved %+v, want the one resolved", open, resolved)
	}
}
