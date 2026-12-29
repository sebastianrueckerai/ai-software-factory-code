package roll_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The work of a card that merged into its stage's branch alone is not on main, so a repair card cannot take
// it off main. The answer says so, and names no commit of main.
func TestARepairTakesNoCardOffThatOnlyAStagesBranchHolds(t *testing.T) {
	g := newTbRig(t)
	c := g.file(kernel.Task{ID: "one", Source: kernel.SourcePlan, Parent: "p", PlanKey: "one", Status: "queued", Base: "stage-p-r1"})
	g.exec(`UPDATE tasks SET status = 'merged', finished_at = now(), pr_number = 77, merge_commit = 'on-the-branch' WHERE id = 'one'`)
	want := "card #" + itoa(c.IssueNumber) + " merged into the branch of its plan's stage alone, so its work is not on main and cannot have broken it."
	if _, err := g.r.AdmitCardRevert(t.Context(), "fix", c.IssueNumber); err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("the revert of a card of a stage: %v, want %q", err, want)
	}
}

// Card a comes off main. A stage's branch holds work that built on it, and git would take a's lines out of
// that work with the stage's merge into main. So the card that lands the stage waits for the card that does
// a's work again. A stage with no such work goes on.
func TestAStageBuiltOnRevertedWorkWaitsForItAgain(t *testing.T) {
	for _, last := range []string{"queued", "in-review"} {
		t.Run(last, func(t *testing.T) {
			g := newTbRig(t)
			for _, plan := range []string{"q", "z"} {
				g.file(kernel.Task{ID: plan, Source: kernel.SourceWebhook, Status: "done"})
				of := func(key, status string, integration bool) kernel.Task {
					return kernel.Task{ID: plan + "-" + key, Source: kernel.SourcePlan, Parent: plan, PlanKey: key, Status: status, Base: "stage-" + plan + "-r1", Integration: integration}
				}
				on := map[string][]string{"q": {"a"}}[plan]
				g.file(of("built", "queued", false), on...)
				g.exec(`UPDATE tasks SET status = 'merged', finished_at = now(), pr_number = 78, merge_commit = 'on-the-branch' WHERE id = $1`, plan+"-built")
				g.file(of("last", last, true), plan+"-built")
			}
			g.revertByTool(g.task("a").IssueNumber)
			again := plans.RefileID("a")
			if got := g.dependencies("q-last"); !slices.Contains(got, again) || g.task("q-last").Held() != (last == "in-review") {
				t.Errorf("the stage's last card waits on %v, held %t; want it to wait for %s", got, g.task("q-last").Held(), again)
			}
			if got := g.dependencies("z-last"); !slices.Equal(got, []string{"z-built"}) || g.task("z-last").Held() {
				t.Errorf("the last card of the other stage waits on %v, held %t; want it untouched", got, g.task("z-last").Held())
			}
		})
	}
}
