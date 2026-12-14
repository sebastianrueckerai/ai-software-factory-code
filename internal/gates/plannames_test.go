package gates_test

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g7Issues numbers the plans' issues.
var g7Issues atomic.Int64

// g7Plan files plan card id of sf/repo, in review of nothing: a done plan with an issue.
func g7Plan(t *testing.T, r *rig, id, objective string, caps ...string) kernel.Task {
	t.Helper()
	if len(caps) == 0 {
		caps = []string{policy.ClassCoder}
	}
	task := kernel.Task{ID: id, Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: repoFull, Objective: objective,
		Source: "webhook", IssueNumber: 1000 + g7Issues.Add(1), BudgetEUR: 1, RequiredCapabilities: caps}
	if err := r.pg.CreateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

// g7PlanName is the name plan id holds.
func g7PlanName(t *testing.T, r *rig, id string) string {
	t.Helper()
	task, ok, err := r.pg.Task(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("plan %s: %v, %v", id, ok, err)
	}
	return task.PlanName
}

// g7Namer is a namer over the rig's store and gateway.
func g7Namer(r *rig) *factoryd.Namer {
	return &factoryd.Namer{Store: r.pg, Model: g7Model(r), Current: func() policy.Version { return r.v }}
}

// g7Name names plan p1 of a fresh card with the facts every naming test uses.
func g7Name(t *testing.T, r *rig, n *factoryd.Namer, task kernel.Task) string {
	t.Helper()
	return n.Name(t.Context(), task, "Fix the check!", "the check passes", "it fails on rerun")
}

// g7Repairs are the repair cards filed, by objective.
func g7Repairs(t *testing.T, r *rig) []string {
	t.Helper()
	rows, err := r.pg.DB().QueryContext(t.Context(), `SELECT objective FROM tasks WHERE source = $1 ORDER BY id`, factoryd.SourceAnswerRepair)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	return out
}

func TestAPlanTakesTheFirstValidNameAndStoresIt(t *testing.T) {
	r := newRig(t, nil)
	p := g7Plan(t, r, "p1", "Fix the check!")
	r.gateway.answer(`{"name":"fix prod latency"}`)
	if got := g7Name(t, r, g7Namer(r), p); got != "fix prod latency" || g7PlanName(t, r, "p1") != "fix prod latency" || len(r.gateway.asked()) != 1 {
		t.Fatalf("name %q stored %q after %d calls, want fix prod latency from one call", got, g7PlanName(t, r, "p1"), len(r.gateway.asked()))
	}
}

func TestANameAnotherOpenPlanHoldsIsRefusedAndTheRetryListsIt(t *testing.T) {
	r := newRig(t, nil)
	other := g7Plan(t, r, "p0", "Another plan")
	if err := r.pg.SetPlanName(t.Context(), other.ID, "quota guard"); err != nil {
		t.Fatal(err)
	}
	p := g7Plan(t, r, "p1", "Quota the pager")
	r.gateway.answer(`{"name":"Quota  Guard"}`, `{"name":"quota lift"}`)
	if got := g7Name(t, r, g7Namer(r), p); got != "quota lift" {
		t.Fatalf("name %q, want quota lift", got)
	}
	if want := "Already taken by other open plans: quota guard"; !strings.Contains(r.gateway.asked()[1].user, want) {
		t.Fatalf("the retry lists the taken name: %q", r.gateway.asked()[1].user)
	}
	if want := "\nname: Quota Guard is the name of another open plan"; !strings.HasSuffix(g7Refusal(r, 1), want) {
		t.Fatalf("rung 1's refusal = %q, want it to end in %q", g7Refusal(r, 1), want)
	}
	if g7PlanName(t, r, "p1") != "quota lift" {
		t.Fatalf("stored %q", g7PlanName(t, r, "p1"))
	}
}

func TestANameCutToATakenNameLeavesNoNameAndFilesARepairCard(t *testing.T) {
	r := newRig(t, nil)
	other := g7Plan(t, r, "p0", "Another plan")
	if err := r.pg.SetPlanName(t.Context(), other.ID, "Quota guard is the plan"); err != nil {
		t.Fatal(err)
	}
	p := g7Plan(t, r, "p1", "Fix the check!")
	r.gateway.reply(reply{args: `{"name":"quota guard is the plan name forever"}`}, reply{args: `{"name":"quota guard is the plan name forever"}`},
		reply{args: `{"name":"quota guard is the plan name forever"}`}, reply{args: `{"name":"quota guard is the plan name forever"}`})
	if got := g7Name(t, r, g7Namer(r), p); got != "" {
		t.Fatalf("name %q, want none", got)
	}
	cards := g7Repairs(t, r)
	if len(r.gateway.asked()) != 4 || len(cards) != 1 || !strings.Contains(cards[0], "name: 36 characters, at most 24") {
		t.Fatalf("%d calls and cards %q, want the ladder's 4 and one repair card", len(r.gateway.asked()), cards)
	}
}

func TestAPlanStaysUnnamedWhenNoRungMakesAName(t *testing.T) {
	r := newRig(t, nil)
	p := g7Plan(t, r, "p1", "Fix the check!")
	prose := reply{content: "fix prod latency"}
	r.gateway.reply(prose, prose, prose, prose)
	if got := g7Name(t, r, g7Namer(r), p); got != "" || len(r.gateway.asked()) != 4 || g7PlanName(t, r, "p1") != "" {
		t.Fatalf("name %q after %d calls, stored %q, want none after the ladder's 4", got, len(r.gateway.asked()), g7PlanName(t, r, "p1"))
	}
}

// The start's sweep names each plan that is open and filed: a done plan, as the
// gateway serves a done card's review. A plan whose card failed or was closed is
// no open plan, even with no plan_closed event, and costs no call.
func TestTheSweepNamesTheFiledOpenPlansAndAsksNothingForAnEndedCard(t *testing.T) {
	r := newRig(t, nil)
	ctx := t.Context()
	b, _ := json.Marshal(factoryd.Plan{Summary: "the plan"})
	for _, id := range []string{"p-done", "p-closed", "p-failed"} {
		g7Plan(t, r, id, "Fix the check!")
		if _, err := r.pg.AddPlanRevision(ctx, id, b, "sha"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.pg.TransitionTask(ctx, "p-failed", []string{"done"}, "failed"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.EndClosed(ctx, "p-closed", []string{"done"}, "closed in Forgejo by alice"); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(`{"name":"fix the check"}`)
	if named := g7Namer(r).NameOpenPlans(ctx); named != 1 || len(r.gateway.asked()) != 1 {
		t.Fatalf("named %d plans with %d calls, want the done plan named with one", named, len(r.gateway.asked()))
	}
	if got := g7PlanName(t, r, "p-done"); got != "fix the check" {
		t.Fatalf("the done plan holds %q, want fix the check", got)
	}
}
