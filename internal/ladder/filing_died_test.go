package ladder_test

import (
	"kernel"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The audit card of a plan, whose filing died between its issue and its row,
// is filed on that issue when the plan's end runs again.
func TestAnAuditThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	w := auditWorld(t, true)
	revive := factorydtest.DieBeforeRow(t, w.pg, w.fj)
	_ = w.r.Finish(t.Context(), planRoot, "failed", "the plan failed")
	factorydtest.WantStranded(t, w.pg, w.fj, demoRepo, kernel.SourceArchitect)
	revive()
	w.finish(planRoot, "failed")
	w.finish(planRoot, "failed")
	factorydtest.WantOneFiling(t, w.pg, w.fj, demoRepo, kernel.SourceArchitect, 1)
}

// The architect's plan, whose filing died between its issue and its row, is
// filed on that issue when a human takes the change that the case then offers.
func TestAnArchitectsPlanThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	w := architectWorld(t)
	w.decisions()
	task := w.architectCard("t-change")
	w.gw.replies = []gwReply{decide(`{"answer":"change","spec":"` + spec20 + `",` + record + `}`)}
	revive := factorydtest.DieBeforeRow(t, w.pg, w.fj)
	c := w.tripArchitect(task)
	await(t, "the architect's step to end", func() bool { return len(factorydtest.StrandedIssues(w.fj, demoRepo)) == 1 })
	w.r.WaitRungs()
	revive()
	w.exec(`UPDATE cases SET status = $2, resolution = NULL, resolved_at = NULL, owner_rung = 0 WHERE id = $1`, c.CaseID, cases.CaseOpen)
	w.exec(`DELETE FROM case_steps WHERE case_id = $1`, c.CaseID)
	w.exec(`UPDATE tasks SET status = 'running' WHERE id = $1`, task.ID)
	w.gw.replies = []gwReply{decide(`{"answer":"change","spec":"` + spec20 + `",` + record + `}`)}
	w.awaitCase(w.tripArchitect(w.taskNow(task.ID)).CaseID, cases.CaseResolved)
	factorydtest.WantOneFiling(t, w.pg, w.fj, demoRepo, kernel.SourceArchitect, 1)
}
