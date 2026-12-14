package chain_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func demoProject(requires ...string) map[string]policy.ProjectConfig {
	return map[string]policy.ProjectConfig{"demo": project(verdictDemo, requires...)}
}

func rerunPath(run *forgetest.Run) string {
	return fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/rerun", verdictDemo, run.ID)
}

// stallCards are demo's stall cards, oldest first.
func (r *verdictRig) stallCards() []kernel.Task {
	return r.cards(verdictDemo, factoryd.SourceChainStall)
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

// A head whose pending part is a required status records the stall on its
// row past the bound, alerts once, and asks a human at once with no re-run
// and no repair card. The card names what is pending and the merged cards
// the stall holds; a later tick adds nothing.
func TestAStalledRequiredStatusRecordsTheStallAndAsksAtOnce(t *testing.T) {
	r := newVerdictRig(t, demoProject("factory/roll"))
	held := kernel.Task{ID: "t-held", Kind: "agent", Track: "direct", Status: "merged", Repository: verdictDemo, PRNumber: 4, IssueNumber: 7, BudgetEUR: 1}
	if err := r.store.CreateTask(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.tick()
	if _, status := r.head(verdictDemo); status != "pending" || len(r.stallCards()) != 0 {
		t.Fatalf("head %s, stall cards %d; want pending and none within the bound", status, len(r.stallCards()))
	}
	past()
	r.tick()
	r.tick()
	if _, status := r.head(verdictDemo); status != "stalled" {
		t.Fatalf("head %s, want stalled", status)
	}
	open, _ := r.alerts(factoryd.AlertChainStalled, verdictDemo)
	if len(open) != 1 || open[0].Detail["sha"] != sha || open[0].Detail["bound"] != bound.String() {
		t.Fatalf("stall alerts %+v, want one naming the commit and the bound", open)
	}
	cards := r.stallCards()
	if len(cards) != 1 || cards[0].SHA != sha || cards[0].Kind != "human" {
		t.Fatalf("stall cards %+v, want one human card on %s", cards, sha)
	}
	for _, want := range []string{"It waits on required context factory/roll: not reported.", "The stall holds #7: merged, they wait for a green chain"} {
		if !strings.Contains(cards[0].Objective, want) {
			t.Fatalf("the card misses %q:\n%s", want, cards[0].Objective)
		}
	}
	if len(r.reruns()) != 0 || len(r.cards(verdictDemo, factoryd.SourceChainRepair)) != 0 {
		t.Fatalf("reruns %q, repair cards %+v; want none for a stall", r.reruns(), r.cards(verdictDemo, factoryd.SourceChainRepair))
	}
	if !strings.Contains(r.logs.String(), "stall card") {
		t.Fatalf("logs %q, want the stall card named", r.logs.String())
	}
}

// The stall clock is the head row's own stamp: a factoryd started after the
// head was first recorded pending stalls it on its first poll.
func TestARestartedPollerStallsAnOldPendingHeadAtOnce(t *testing.T) {
	r := newVerdictRig(t, demoProject("factory/roll"))
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.tick()
	past()
	restarted := &factoryd.ChainPoller{Forgejo: r.client, Store: r.store, Projects: r.store, Workflows: r.flows, Policy: r.poller.Policy, End: r.poller.End}
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, status := r.head(verdictDemo); status != "stalled" || len(r.stallCards()) != 1 {
		t.Fatalf("head %s, stall cards %d; want stalled and asked on the first poll", status, len(r.stallCards()))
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
	past()
	r.tick()
	if got := r.reruns(); !slices.Equal(got, []string{rerunPath(run)}) || len(r.stallCards()) != 0 {
		t.Fatalf("reruns %q, stall cards %d; want the run re-run and no card", got, len(r.stallCards()))
	}
	if l, err := r.store.ChainLadder(t.Context(), verdictDemo, sha); err != nil || l.RerunAt.IsZero() {
		t.Fatalf("ladder %+v, %v; want the re-run stamped", l, err)
	}
	// the re-run ends cancelled again
	r.forge.Edit(func() { run.Status, run.Stopped = "cancelled", time.Now() })
	r.tick()
	if len(r.reruns()) != 1 || len(r.stallCards()) != 0 {
		t.Fatalf("within the bound: reruns %q, stall cards %d; want nothing new", r.reruns(), len(r.stallCards()))
	}
	past()
	r.tick()
	cards := r.stallCards()
	if len(cards) != 1 || cards[0].SHA != sha || !strings.Contains(cards[0].Objective, "CI run 1 cancelled ("+public+"/sf/demo/actions/runs/1)") {
		t.Fatalf("stall cards %+v, want one naming the cancelled run", cards)
	}
	past()
	r.tick()
	if len(r.reruns()) != 1 || len(r.stallCards()) != 1 || len(r.cards(verdictDemo, factoryd.SourceChainRepair)) != 0 {
		t.Fatalf("a later tick: reruns %q, stall cards %d; want nothing new and no repair", r.reruns(), len(r.stallCards()))
	}
}

// A Forgejo that offers no re-run moves the ladder to the card at once, and
// the re-run is asked once only: a missing route (404) and a token without
// the right (403) both offer none.
func TestAStallWithNoRerunAsksAtOnce(t *testing.T) {
	for _, c := range []struct {
		name   string
		break_ func(r *verdictRig, run *forgetest.Run)
	}{
		{"404", func(r *verdictRig, run *forgetest.Run) {
			r.fail("POST", rerunPath(run), 404, `{"message":"Not Found"}`)
		}},
		{"403", func(r *verdictRig, _ *forgetest.Run) { r.forge.Grant(verdictDemo, ciUser, "read") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newVerdictRig(t, demoProject())
			sha := r.push(verdictDemo)
			run := r.run(verdictDemo, sha, "cancelled")
			c.break_(r, run)
			r.tick()
			past()
			r.tick()
			if len(r.reruns()) != 1 || len(r.stallCards()) != 1 {
				t.Fatalf("reruns %q, stall cards %d; want the re-run asked and the card at once", r.reruns(), len(r.stallCards()))
			}
			if want := "forgejo offers no re-run of an action run"; !strings.Contains(r.logs.String(), want) || !strings.Contains(r.logs.String(), "the stall card at once") {
				t.Fatalf("logs %q, want the refusal and the card at once", r.logs.String())
			}
			past()
			r.tick()
			if len(r.reruns()) != 1 || len(r.stallCards()) != 1 {
				t.Fatalf("a later tick: reruns %q, stall cards %d; want nothing new", r.reruns(), len(r.stallCards()))
			}
		})
	}
}

// A re-run Forgejo refuses otherwise is logged and stamped, and the next
// bound moves the ladder to the card: a failed re-run never holds it.
func TestAFailedRerunAsksABoundLater(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "cancelled", forgetest.Job{Name: "build", Status: "cancelled"})
	r.fail("POST", rerunPath(run), 400, `{"message":"workflow is disabled"}`)
	r.tick()
	past()
	r.tick()
	if len(r.reruns()) != 1 || len(r.stallCards()) != 0 || !strings.Contains(r.logs.String(), "the stall card follows a bound later") {
		t.Fatalf("reruns %q, stall cards %d, logs %q; want one refused re-run and no card yet", r.reruns(), len(r.stallCards()), r.logs.String())
	}
	past()
	r.tick()
	if len(r.reruns()) != 1 || len(r.stallCards()) != 1 {
		t.Fatalf("a bound later: reruns %q, stall cards %d; want the card", r.reruns(), len(r.stallCards()))
	}
}

// Forgejo refuses a re-run of a run that runs again since the poll read it
// as ended. The refusal counts as no re-run: nothing is stamped, no card
// follows, and the next tick past the bound asks for the re-run again.
func TestARerunRefusedForARunThatRunsAgainCountsNot(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "cancelled", forgetest.Job{Name: "build", Status: "running", Attempt: 2})
	r.fail("POST", rerunPath(run), 400, `{"message":"workflow is still running"}`)
	r.tick()
	past()
	r.tick()
	if l, _ := r.store.ChainLadder(t.Context(), verdictDemo, sha); !l.RerunAt.IsZero() || len(r.reruns()) != 1 || !strings.Contains(r.logs.String(), "no re-run counted") {
		t.Fatalf("re-run at %v after %q; want one re-run asked and none stamped", l.RerunAt, r.reruns())
	}
	r.tick()
	if len(r.stallCards()) != 0 || len(r.reruns()) != 2 {
		t.Fatalf("stall cards %d, reruns %q; want none and the re-run asked again", len(r.stallCards()), r.reruns())
	}
}

// A skipped run concluded: no re-run moves it. A head it holds pending past
// the bound asks on the card at once, naming the run, and the card's
// re-run again finds nothing to re-run.
func TestAStalledSkippedRunIsNotRerun(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "skipped")
	r.tick()
	past()
	r.tick()
	cards := r.stallCards()
	if len(r.reruns()) != 0 || len(cards) != 1 || !strings.Contains(cards[0].Objective, "CI run 1 skipped") {
		t.Fatalf("reruns %q, stall cards %+v; want no re-run and the card naming the run", r.reruns(), cards)
	}
	if err := r.poller.RerunStall(t.Context(), verdictDemo, sha); !errors.Is(err, factoryd.ErrNothingToRerun) || len(r.reruns()) != 0 {
		t.Fatalf("RerunStall on a skipped run = %v, reruns %q; want ErrNothingToRerun and none", err, r.reruns())
	}
}

// A run stalls only once it started and then made no progress for the
// bound. A run that waits for a runner waits for room, and a run that
// progressed within the bound stalls not. A stalled run that has not ended
// gets its card at once, a cancelled run is re-run once, and a run whose
// jobs cannot be read stalls on its own start.
func TestOnlyARunThatStartedAndMadeNoProgressStalls(t *testing.T) {
	for _, c := range []struct {
		name    string
		status  string
		jobs    func(old, now time.Time) []forgetest.Job
		started bool // the run started past the bound
		jobsErr bool
		stalled bool
		reruns  int
		cards   int
	}{
		{"waiting for a runner", "waiting", func(_, _ time.Time) []forgetest.Job { return []forgetest.Job{{Status: "waiting"}} }, false, false, false, 0, 0},
		{"started within the bound", "running", nil, false, false, false, 0, 0},
		{"a second job started within the bound", "running", func(old, now time.Time) []forgetest.Job {
			return []forgetest.Job{{Status: "success", Started: old, Stopped: old}, {Status: "running", Started: now}}
		}, true, false, false, 0, 0},
		{"no progress past the bound", "running", func(old, _ time.Time) []forgetest.Job {
			return []forgetest.Job{{Status: "running", Started: old}}
		}, true, false, true, 0, 1},
		{"jobs unreadable", "running", nil, true, true, true, 0, 1},
		{"cancelled", "cancelled", nil, true, false, true, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newVerdictRig(t, demoProject())
			sha := r.push(verdictDemo)
			run := r.run(verdictDemo, sha, c.status)
			r.tick()
			past()
			now := time.Now()
			old := now.Add(-time.Hour)
			r.forge.Edit(func() {
				run.Started = now
				if c.started {
					run.Started = old
				}
				if c.jobs != nil {
					for _, j := range c.jobs(old, now) {
						j.ID = run.ID*100 + int64(len(run.Jobs))
						run.Jobs = append(run.Jobs, &j)
					}
				}
			})
			if c.jobsErr {
				r.fail("GET", fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/jobs", verdictDemo, run.ID), 500, `{"message":"boom"}`)
			}
			r.tick()
			_, status := r.head(verdictDemo)
			open, _ := r.alerts(factoryd.AlertChainStalled, verdictDemo)
			if (status == "stalled") != c.stalled || (len(open) == 1) != c.stalled {
				t.Fatalf("head %s, alerts %+v; want stalled %v", status, open, c.stalled)
			}
			if len(r.reruns()) != c.reruns || len(r.stallCards()) != c.cards {
				t.Fatalf("reruns %q, stall cards %d; want %d and %d", r.reruns(), len(r.stallCards()), c.reruns, c.cards)
			}
			if c.jobsErr && !strings.Contains(r.logs.String(), "read the jobs of run 1") {
				t.Fatalf("logs %q, want the failed job read", r.logs.String())
			}
		})
	}
}

// A card closed by "check again" lets the watch run on: the head still
// pending, the next card comes a stall bound after the close.
func TestACheckedStallAsksAgainABoundLater(t *testing.T) {
	r := newVerdictRig(t, demoProject("factory/roll"))
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.tick()
	past()
	r.tick()
	r.finish(r.stallCards()[0].ID)
	r.tick()
	if n := len(r.stallCards()); n != 1 {
		t.Fatalf("%d stall cards within the bound after the check, want the one", n)
	}
	past()
	r.tick()
	if cards := r.stallCards(); len(cards) != 2 || cards[1].SHA != sha {
		t.Fatalf("stall cards %+v a bound after the check, want a second on %s", cards, sha)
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
	past()
	r.tick()
	first := r.stallCards()[0]
	if err := r.store.DismissChainStall(t.Context(), verdictDemo, sha, "sebastian"); err != nil {
		t.Fatal(err)
	}
	r.finish(first.ID)
	past()
	r.tick()
	restarted := &factoryd.ChainPoller{Forgejo: r.client, Store: r.store, Projects: r.store, Workflows: r.flows, Policy: r.poller.Policy, End: r.poller.End}
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	open, _ := r.alerts(factoryd.AlertChainStalled, verdictDemo)
	if len(r.stallCards()) != 1 || len(open) != 0 || len(r.reruns()) != 1 {
		t.Fatalf("after the dismissal: stall cards %d, open alerts %+v, reruns %q; want nothing new", len(r.stallCards()), open, r.reruns())
	}
	next := r.push(verdictDemo)
	run2 := r.run(verdictDemo, next, "cancelled")
	r.fail("POST", rerunPath(run2), 404, `{"message":"Not Found"}`)
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	past()
	if err := restarted.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	cards := r.stallCards()
	if got := r.reruns(); len(got) != 2 || got[1] != rerunPath(run2) || len(cards) != 2 || cards[1].SHA != next {
		t.Fatalf("the new head: reruns %q, stall cards %+v; want run 2 re-run asked and its card", got, cards)
	}
	if open, _ := r.alerts(factoryd.AlertChainStalled, verdictDemo); len(open) != 1 {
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
	past()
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
	if open, resolved := r.alerts(factoryd.AlertChainStalled, verdictDemo); len(open) != 0 || len(resolved) != 1 {
		t.Fatalf("stall alerts open %+v resolved %+v, want the one resolved", open, resolved)
	}
}

// A head that concludes red ends the stall too: the stall card's close is
// recorded, and the red files its repair card as built.
func TestARedHeadClosesTheStallCardAndRepairs(t *testing.T) {
	r := newVerdictRig(t, demoProject("factory/roll"))
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.tick()
	past()
	r.tick()
	card := r.stallCards()[0]
	r.status(verdictDemo, sha, "factory/roll", "failure", "")
	r.tick()
	if closes := r.factoryCloses(card.ID); len(closes) != 1 || !strings.Contains(closes[0], "concluded red") {
		t.Fatalf("close records %q, want one naming the red", closes)
	}
	if repairs := r.cards(verdictDemo, factoryd.SourceChainRepair); len(repairs) != 1 || !strings.Contains(repairs[0].Objective, "required context factory/roll: failure") {
		t.Fatalf("repair cards %+v, want one naming the red status", repairs)
	}
}

// The factory's own repository gets its stall card too; a red there stays
// mainfix's, so no repair card files, and the red alerts all the same.
func TestTheOwnRepositoryGetsAStallCard(t *testing.T) {
	r := newVerdictRig(t, demoProject("factory/roll"))
	r.poller.Own = kernel.Repo{Owner: "sf", Name: "demo"}
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.tick()
	past()
	r.tick()
	if len(r.stallCards()) != 1 {
		t.Fatalf("stall cards %d, want one", len(r.stallCards()))
	}
	r.status(verdictDemo, sha, "factory/roll", "failure", "")
	r.tick()
	if open, _ := r.alerts(factoryd.AlertChainRed, verdictDemo); len(r.cards(verdictDemo, factoryd.SourceChainRepair)) != 0 || len(open) != 1 {
		t.Fatalf("repair cards %+v, red alerts %+v; want no card and one alert", r.cards(verdictDemo, factoryd.SourceChainRepair), open)
	}
}

// A stall card outlives no head: a newer commit taking the head closes it,
// a dismissal of it refuses with the head it moved on to, and the new
// head's own stall still alerts and asks.
func TestASupersededHeadClosesTheStallCard(t *testing.T) {
	r := newVerdictRig(t, demoProject("factory/roll"))
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.tick()
	past()
	r.tick()
	first := r.stallCards()[0]
	next := r.push(verdictDemo)
	r.run(verdictDemo, next, "success")
	r.tick()
	if closes := r.factoryCloses(first.ID); len(closes) != 1 || !strings.Contains(closes[0], "The head of sf/demo moved on to "+textutil.ShortSHA(next)) {
		t.Fatalf("close records %q, want the close naming the new head", closes)
	}
	var gone factoryd.ErrStallGone
	if err := r.store.DismissChainStall(t.Context(), verdictDemo, sha, "sebastian"); !errors.As(err, &gone) || gone.Head != next {
		t.Fatalf("a dismissal on the old card = %v, want the head moved on to %s", err, next)
	}
	r.finish(first.ID)
	past()
	r.tick()
	cards := r.stallCards()
	if len(cards) != 2 || cards[1].SHA != next {
		t.Fatalf("stall cards %+v, want the new head's own", cards)
	}
	open, _ := r.alerts(factoryd.AlertChainStalled, verdictDemo)
	if _, status := r.head(verdictDemo); len(open) != 1 || status != "stalled" {
		t.Fatalf("alerts %+v, head %s; want the new head's stall alerted and recorded", open, status)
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

// "Re-run again" on a required status has nothing to re-run, nor on a
// repository without runs; a repository no project serves, or whose runs
// cannot be read, answers an error.
func TestRerunStallNeedsARunThatEnded(t *testing.T) {
	ctx := t.Context()
	r := newVerdictRig(t, demoProject("factory/roll"))
	sha := r.push(verdictDemo)
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); !errors.Is(err, factoryd.ErrNothingToRerun) {
		t.Fatalf("RerunStall without runs = %v, want ErrNothingToRerun", err)
	}
	r.run(verdictDemo, sha, "success")
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); !errors.Is(err, factoryd.ErrNothingToRerun) {
		t.Fatalf("RerunStall on a pending required status = %v, want ErrNothingToRerun", err)
	}
	if err := r.poller.RerunStall(ctx, "sf/other", sha); err == nil || !strings.Contains(err.Error(), "no active project serves sf/other") {
		t.Fatalf("RerunStall of an unserved repository = %v", err)
	}
	r.fail("GET", "/api/v1/repos/sf/demo/commits/"+sha+"/status", 500, `{"message":"boom"}`)
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); err == nil || errors.Is(err, factoryd.ErrNothingToRerun) {
		t.Fatalf("RerunStall with the statuses unreadable = %v, want the error", err)
	}
	r.fail("GET", "/api/v1/repos/sf/demo/actions/runs", 500, `{"message":"boom"}`)
	if err := r.poller.RerunStall(ctx, verdictDemo, sha); err == nil {
		t.Fatal("RerunStall with the runs unreadable: no error")
	}
	if len(r.reruns()) != 0 {
		t.Fatalf("reruns %q, want none", r.reruns())
	}
}
