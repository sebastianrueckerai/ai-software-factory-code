package chain_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

func demoProject(requires ...string) map[string]policy.ProjectConfig {
	return map[string]policy.ProjectConfig{"demo": project(verdictDemo, requires...)}
}

func rerunPath(run *forgetest.Run) string {
	return fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/rerun", verdictDemo, run.ID)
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

// A cancelled run that holds the head past its bound is re-run once with
// no card. With the head still pending a bound later, one human card is
// filed; a later tick adds nothing, and no repair card files.
func TestAStallRerunsOnceThenAsks(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "cancelled")
	r.tick()
	r.past()
	r.tick()
	if got := r.reruns(); !slices.Equal(got, []string{rerunPath(run)}) || len(r.stallCards()) != 0 {
		t.Fatalf("reruns %q, stall cards %d; want the run re-run and no card", got, len(r.stallCards()))
	}
	if l, err := r.store.ChainLadder(t.Context(), verdictDemo, sha); err != nil || l.RerunAt.IsZero() {
		t.Fatalf("ladder %+v, %v; want the re-run stamped", l, err)
	}
	// the re-run ends cancelled again
	r.forge.Edit(func() { run.Status, run.Stopped = "cancelled", r.now() })
	r.tick()
	if len(r.reruns()) != 1 || len(r.stallCards()) != 0 {
		t.Fatalf("within the bound: reruns %q, stall cards %d; want nothing new", r.reruns(), len(r.stallCards()))
	}
	r.past()
	r.tick()
	cards := r.stallCards()
	if len(cards) != 1 || cards[0].SHA != sha || !strings.Contains(cards[0].Objective, "CI run 1 cancelled ("+public+"/sf/demo/actions/runs/1)") {
		t.Fatalf("stall cards %+v, want one naming the cancelled run", cards)
	}
	r.past()
	r.tick()
	if len(r.reruns()) != 1 || len(r.stallCards()) != 1 || len(r.cards(verdictDemo, kernel.SourceChainRepair)) != 0 {
		t.Fatalf("a later tick: reruns %q, stall cards %d; want nothing new and no repair", r.reruns(), len(r.stallCards()))
	}
}

// "Dismiss" holds the ladder until the head changes: no card, no alert,
// across a restart too; the next head climbs afresh.
func TestADismissedStallAsksNothingUntilTheHeadChanges(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "cancelled")
	r.fail("POST", rerunPath(run), 404, `{"message":"Not Found"}`)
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
	restarted := &factoryd.ChainPoller{Forgejo: r.client, Store: r.store, Projects: r.store, Workflows: r.flows, Policy: r.poller.Policy, End: r.poller.End, Now: r.now}
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	open, _ := r.alerts(alerts.AlertChainStalled, verdictDemo)
	if len(r.stallCards()) != 1 || len(open) != 0 || len(r.reruns()) != 1 {
		t.Fatalf("after the dismissal: stall cards %d, open alerts %+v, reruns %q; want nothing new", len(r.stallCards()), open, r.reruns())
	}
	next := r.push(verdictDemo)
	run2 := r.run(verdictDemo, next, "cancelled")
	r.fail("POST", rerunPath(run2), 404, `{"message":"Not Found"}`)
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.past()
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	cards := r.stallCards()
	if got := r.reruns(); len(got) != 2 || got[1] != rerunPath(run2) || len(cards) != 2 || cards[1].SHA != next {
		t.Fatalf("the new head: reruns %q, stall cards %+v; want run 2 re-run asked and its card", got, cards)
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

// "Re-run again" re-runs the ended runs that hold the head and stamps the
// head row. It refuses a head that moved on or concluded, a pending part
// that is a required status or a run not ended, a run that runs again, and
// a Forgejo that offers no re-run; another refusal is the caller's.
func TestRerunStallRerunsTheHeadsPendingRun(t *testing.T) {
	ctx := t.Context()
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "cancelled")
	r.tick()
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); err != nil {
		t.Fatal(err)
	}
	if l, _ := r.store.ChainLadder(ctx, verdictDemo, sha); !slices.Equal(r.reruns(), []string{rerunPath(run)}) || l.RerunAt.IsZero() {
		t.Fatalf("reruns %q, ladder %+v; want the run re-run and stamped", r.reruns(), l)
	}
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); !errors.Is(err, factoryd.ErrNothingToRerun) {
		t.Fatalf("RerunStall on the re-run that waits = %v, want ErrNothingToRerun", err)
	}
	r.setRun(run, "cancelled")
	r.fail("POST", rerunPath(run), 404, `{"message":"Not Found"}`)
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); !errors.Is(err, forge.ErrNoRerun) {
		t.Fatalf("RerunStall on a 404 = %v, want ErrNoRerun", err)
	}
	r.fail("POST", rerunPath(run), 500, `{"message":"boom"}`)
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); err == nil || errors.Is(err, factoryd.ErrNothingToRerun) {
		t.Fatalf("RerunStall on a failing Forgejo = %v, want its error", err)
	}
	r.heal("POST", rerunPath(run))
	r.forge.Edit(func() { run.Jobs = append(run.Jobs, &forgetest.Job{ID: 900, Status: "running"}) })
	r.fail("POST", rerunPath(run), 400, `{"message":"workflow is still running"}`)
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); !errors.Is(err, factoryd.ErrNothingToRerun) {
		t.Fatalf("RerunStall on a run that runs again = %v, want ErrNothingToRerun", err)
	}
	next := r.push(verdictDemo)
	r.run(verdictDemo, next, "running")
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); err == nil || err.Error() != "the head moved on to "+textutil.ShortSHA(next)+"; this stall no longer stands" {
		t.Fatalf("RerunStall of a superseded commit = %v, want the head moved on", err)
	}
	if err := r.poller.RerunStall(ctx, verdictDemo, next); !errors.Is(err, factoryd.ErrNothingToRerun) {
		t.Fatalf("RerunStall on a running run = %v, want ErrNothingToRerun", err)
	}
	green := r.push(verdictDemo)
	r.run(verdictDemo, green, "success")
	if err := r.poller.RerunStall(ctx, verdictDemo, green); err == nil || err.Error() != "the head concluded green; this stall no longer stands" {
		t.Fatalf("RerunStall of a concluded head = %v, want the head concluded green", err)
	}
	if n := len(r.reruns()); n != 4 {
		t.Fatalf("reruns %q, want the first and the three refused", r.reruns())
	}
}
