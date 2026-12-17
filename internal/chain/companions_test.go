package chain_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const infra = "sf/infra"

// companionRig serves code with infra as its companion, and holds the
// plan card t-card and its successor t-succ at their approval, both
// pinned to infra's commit pin, which main does not hold yet.
func companionRig(t *testing.T) (r *pollRig, pin string) {
	t.Helper()
	r = newPollRig(t)
	r.forge.AddRepo(infra, map[string]string{"main.tf": "a"})
	r.forge.Grant(infra, r.forge.BotUser, "read")
	pin = r.forge.Commit(infra, "next", "pin", map[string]string{"main.tf": "b"})
	r.projects.mu.Lock()
	r.projects.list[0].Companions = []policy.Companion{{Repository: infra}}
	r.projects.mu.Unlock()
	ctx := context.Background()
	if err := r.store.CreateTask(ctx, kernel.Task{ID: "t-plan", Kind: "agent", Track: "direct", Status: "running", Repository: pollCode, BudgetEUR: 1}); err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(plans.Plan{Summary: "s", Cards: []plans.PlanCard{{Key: "foundation",
		Companions: []plans.CardCompanion{{Repository: infra, At: pin}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AddPlanRevision(ctx, "t-plan", plan, "sha-1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []kernel.Task{
		{ID: "t-card", Source: kernel.SourcePlan},
		{ID: "t-succ", Source: kernel.SourceSuccessor},
	} {
		c.Kind, c.Track, c.Status, c.Repository, c.BudgetEUR = "agent", "direct", "waiting-human", pollCode, 1
		c.Parent, c.PlanKey, c.PlanRevision, c.Gate = "t-plan", "foundation", 1, gateresults.GateApproval
		if err := r.store.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.store.DB().ExecContext(ctx, `UPDATE tasks SET status = 'waiting-human', gate = $1 WHERE parent_task = 't-plan'`, gateresults.GateApproval); err != nil {
		t.Fatal(err)
	}
	return r, pin
}

// A companion head that reaches a held plan card's pin wakes the card,
// and a held successor that carries its key, with one companion_landed
// signal each, and only once; a head still behind wakes nothing.
func TestACompanionLandingWakesItsHeldPlanCardsOnce(t *testing.T) {
	r, pin := companionRig(t)

	r.tick()
	if got := r.wf.sent(); len(got) != 0 {
		t.Fatalf("signals %v while infra's main is behind the pin, want none", got)
	}

	r.forge.SetBranch(infra, "main", pin)
	r.tick()
	r.tick()
	want := []string{"t-card companion_landed", "t-succ companion_landed"}
	if got := r.wf.sent(); !slices.Equal(got, want) {
		t.Fatalf("signals %v, want %v", got, want)
	}
}
