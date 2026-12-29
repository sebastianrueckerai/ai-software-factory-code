package roll_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const grRefileObjective = "Parse dates\n\nHandle two digit years.\n\nAcceptance: both formats parse."

// refileRig is a rig with a webhook card t-orig (issue 41) whose pull request a
// later merge reverted, and the line its successor opens with.
func refileRig(t *testing.T, mod func(*kernel.Task)) (*grPassRig, string) {
	t.Helper()
	r := newGrPassRig(t, grRepo)
	agent, revert := r.merge(grRepo, grAgentDiff), r.merge(grRepo, grRevertSlug+grRevertTest)
	card := kernel.Task{ID: "t-orig", Objective: grRefileObjective, Why: "Dates fail.", Summary: "Parse dates", Repository: grRepo, Source: kernel.SourceWebhook, IssueNumber: 41}
	if mod != nil {
		mod(&card)
	}
	r.cardOf(card, agent, grDay(30, 0))
	line := "Pull request #" + strconv.FormatInt(revert, 10) + ", \"change 2\", undid the merged work of #41 (pull request #" + strconv.FormatInt(agent, 10) + "). This card does that work again on main as it stands now."
	return r, line
}

func (r *grPassRig) task(id string) (kernel.Task, bool) {
	r.t.Helper()
	got, found, err := r.s.Task(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return got, found
}

func TestTheRevertPassFilesAWebhookCardsWorkAgainOnce(t *testing.T) {
	r, line := refileRig(t, nil)
	r.run()
	r.run()

	got, found := r.task(plans.RefileID("t-orig"))
	if !found {
		t.Fatal("no successor filed")
	}
	if want := "Parse dates\n\n" + line + "\n\nHandle two digit years.\n\nAcceptance: both formats parse."; got.Objective != want {
		t.Errorf("objective = %q, want %q", got.Objective, want)
	}
	if got.Why != "Dates fail." || got.Summary != "Parse dates" || got.Source != kernel.SourceWebhook || got.Status != "queued" {
		t.Errorf("successor = why %q summary %q source %q status %q", got.Why, got.Summary, got.Source, got.Status)
	}
	if len(r.wf.started) != 1 || r.wf.started[0] != got.ID {
		t.Errorf("workflows started = %v, want [%s]", r.wf.started, got.ID)
	}
	if r.revertedAt("t-orig") == nil {
		t.Error("t-orig is not marked")
	}
	var n int
	if err := r.s.DB().QueryRow(`SELECT count(*) FROM tasks WHERE repository = $1`, grRepo).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("%d tasks, want 2 (the card and one successor)", n)
	}
}

func TestTheRevertPassFilesNothingForAPlanCardOrAnAlertFix(t *testing.T) {
	for name, mod := range map[string]func(*kernel.Task){
		"plan card": func(k *kernel.Task) { k.PlanKey = "a" },
		"alert fix": func(k *kernel.Task) { k.Source = "signoz" },
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := refileRig(t, mod)
			r.run()
			if _, found := r.task(plans.RefileID("t-orig")); found {
				t.Error("a successor was filed")
			}
			if r.revertedAt("t-orig") == nil {
				t.Error("t-orig is not marked")
			}
			if len(r.wf.started) != 0 {
				t.Errorf("workflows started = %v", r.wf.started)
			}
		})
	}
}

func TestTheRevertPassOnlyMarksACardWhoseSuccessorStands(t *testing.T) {
	r, _ := refileRig(t, nil)
	r.cardOf(kernel.Task{ID: plans.RefileID("t-orig"), Objective: "o", Repository: "sf/other", Source: kernel.SourceWebhook}, 99, grDay(30, 0))
	r.run()
	if r.revertedAt("t-orig") == nil {
		t.Error("t-orig is not marked")
	}
	if len(r.wf.started) != 0 {
		t.Errorf("workflows started = %v, want none", r.wf.started)
	}
}
