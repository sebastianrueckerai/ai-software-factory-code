package gates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// owedPlanRows are twelve kept extra promises, idx 1 to 12, the first
// stored of them stored with their tests, the rest okayed with none.
func owedPlanRows(stored int) []gateresults.PlanProof {
	var rows []gateresults.PlanProof
	for idx := 1; idx <= 12; idx++ {
		id := fmt.Sprintf("p%02d", idx)
		pp := gateresults.PlanProof{Idx: idx, Round: 1, Origin: gateresults.ProofOriginHoldout, ID: id, Claim: "claim of " + id, Inputs: "inputs", Expected: "expected",
			State: gateresults.ProofOkayed}
		if idx <= stored {
			pp.State, pp.Suite, pp.Name, pp.Path, pp.Code = gateresults.ProofStored, "proofs/"+id, "TestP"+id[1:], "proofs/"+id+"/"+id+"_test.go", "package "+id
		}
		rows = append(rows, pp)
	}
	return rows
}

// owedRig is a gate rig whose plan carries one test a card writes, crud,
// and keeps twelve extra promises, stored of them stored, with its prover
// t-prover at status, for the plan's revision 1.
func owedRig(t *testing.T, stored int, status string) (*gateRig, *signals) {
	t.Helper()
	sent := &signals{}
	r := gateRigBase(t, true, func(cfg *factoryd.RunnerConfig) { cfg.Workflows = sent })
	r.plan(gateRigCriteria(carriedCriterion("crud", "internal/server", "TestCRUD")), owedPlanRows(stored)...)
	r.card("integ", "in-review")
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-prover", Kind: "agent", Track: policy.TrackDirect, Status: status, Repository: repoFull,
		Process: "maintenance", Parent: gateRigPlan, Source: kernel.SourceProver, RequiredCapabilities: []string{policy.ClassProver}, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetTaskPlanRevision(ctx, "t-prover", 1); err != nil {
		t.Fatal(err)
	}
	return r, sent
}

// signals are the workflows the rig's runner signals, by the names of the
// signals sent.
type signals struct {
	factoryd.Workflows
	mu   sync.Mutex
	sent []string
}

func (w *signals) Signal(_ context.Context, _, name string, _ activityio.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, name)
	return nil
}

// Alive says each card's run lives, as the waiting card's does.
func (w *signals) Alive(context.Context, string) (bool, error) { return true, nil }

// got are the signals sent so far.
func (w *signals) got() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.sent)
}

// posted are the entry ids of the gate's one posted list.
func (g *gateRig) posted() []string {
	g.t.Helper()
	if len(g.worker.lists) != 1 {
		g.t.Fatalf("posted lists = %q, want one", g.worker.lists)
	}
	var list []harness.Proof
	if err := json.Unmarshal([]byte(g.worker.lists[0]), &list); err != nil {
		g.t.Fatal(err)
	}
	var ids []string
	for _, e := range list {
		ids = append(ids, e.ID)
	}
	return ids
}

// The gate reads the plan's owed proofs, the list the prover files
// against. With 4 of its 12 proofs owed and its prover running, the gate
// runs no test and waits, naming the count; once that prover has ended
// for good (a human closed it), it runs the 8 stored and the carried test
// and holds each owed promise as a line for the human, which says why no
// test of it came. With nothing owed it runs every stored proof though the
// prover still runs.
func TestTheGateWaitsWhileItsPlanOwesProofsItsProverMayStore(t *testing.T) {
	r, _ := owedRig(t, 8, "running")
	res, err := r.gate()
	if want := "The plan's prover t-prover owes 4 of the 12 tests the prover writes.\nIt is queued, running or waiting for an answer on its own card. Answer once it has stored them or ended."; err != nil || res.Escalate != want {
		t.Fatalf("the gate while the prover runs = %+v, %v; want the ask %q", res, err, want)
	}
	if len(r.worker.lists) != 0 {
		t.Fatalf("posted lists = %q, want none while the prover runs", r.worker.lists)
	}

	if err := r.pg.EndClosed(context.Background(), "t-prover", []string{"running"}, "closed by sebastian; the prover ended with 4 of the plan's 12 proofs not stored"); err != nil {
		t.Fatal(err)
	}
	runs := []harness.ProofRun{passCriterion(t, "crud", "TestCRUD")}
	for idx := 1; idx <= 8; idx++ {
		runs = append(runs, passCriterion(t, fmt.Sprintf("holdout-%d", idx), fmt.Sprintf("TestP%02d", idx)))
	}
	r.cluster.script(podRuns(proofLog(runs...)))
	res, err = r.gate()
	var card []string
	for idx := 9; idx <= 12; idx++ {
		card = append(card, fmt.Sprintf("Extra promise holdout %d has no stored test: the plan's prover t-prover ended closed without it; sending the plan back to the planner runs a prover again.", idx))
	}
	if err != nil || res.Escalate != "" || len(res.Findings) != 0 || !slices.Equal(res.Card, card) {
		t.Fatalf("the gate once the prover ended = %+v, %v; want no ask, no finding and the card lines %q", res, err, card)
	}
	want := []string{"crud", "holdout-1", "holdout-2", "holdout-3", "holdout-4", "holdout-5", "holdout-6", "holdout-7", "holdout-8"}
	if got := r.posted(); !slices.Equal(got, want) {
		t.Errorf("posted %v, want %v", got, want)
	}

	all, _ := owedRig(t, 12, "running")
	for idx := 9; idx <= 12; idx++ {
		runs = append(runs, passCriterion(t, fmt.Sprintf("holdout-%d", idx), fmt.Sprintf("TestP%02d", idx)))
	}
	all.cluster.script(podRuns(proofLog(runs...)))
	res, err = all.gate()
	if err != nil || res.Escalate != "" || len(res.Findings) != 0 || len(res.Card) != 0 {
		t.Fatalf("the gate with nothing owed = %+v, %v; want no ask, no finding and no card line", res, err)
	}
	if got := all.posted(); len(got) != 13 || got[0] != "crud" || got[12] != "holdout-12" {
		t.Errorf("posted %v, want crud and the twelve stored promises", got)
	}
}

// A stored test the judgment sent back to the running prover is owed as
// one no session filed yet: the gate runs no test and waits, naming 1 of
// the 12 proofs.
func TestTheGateWaitsForATestSentBackToItsProver(t *testing.T) {
	r, _ := owedRig(t, 12, "running")
	if err := r.pg.SendBackPlanProofs(context.Background(), gateRigPlan, []int{3}, ""); err != nil {
		t.Fatal(err)
	}
	res, err := r.gate()
	if want := "The plan's prover t-prover owes 1 of the 12 tests the prover writes.\nIt is queued, running or waiting for an answer on its own card. Answer once it has stored them or ended."; err != nil || res.Escalate != want || len(res.Findings) != 0 {
		t.Fatalf("the gate while holdout 3 is back with the prover = %+v, %v; want the ask %q and no finding", res, err, want)
	}
	if len(r.worker.lists) != 0 {
		t.Fatalf("posted lists = %q, want none while the prover repairs a test", r.worker.lists)
	}
}

// trip is the stop the card's workflow opens on the gate's ask, as its
// criteria loop does (taskflow's gateEscalated) and as the case wake opens
// it again each minute: kind other, the ask its reason.
func (g *gateRig) trip(ask string) cases.TripOutcome {
	g.t.Helper()
	out, err := run[cases.TripOutcome](g.t, g.rig, stepnames.ActivityOpenTrip, cases.TripInput{TaskID: g.task, Reason: ask, Kind: casekinds.CaseOther, Head: g.head})
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

// waitCase is the open or resolved case the gate's wait opened on the
// card, with its steps' rungs.
func (g *gateRig) waitCase(id int64) (cases.Case, []int) {
	g.t.Helper()
	c, err := g.pg.CaseByID(context.Background(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	steps, err := g.pg.CaseSteps(context.Background(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	var rungs []int
	for _, s := range steps {
		rungs = append(rungs, s.Rung)
	}
	return c, rungs
}

// gateWaiting is the owed rig at the gate criteria whose gate asked once:
// the ask and the case the card's trip opened on it.
func gateWaiting(t *testing.T, stored int) (*gateRig, *signals, string, cases.TripOutcome) {
	t.Helper()
	r, sent := owedRig(t, stored, "running")
	if err := r.pg.SetGate(context.Background(), r.task, gateresults.GateCriteria, time.Now()); err != nil {
		t.Fatal(err)
	}
	res, err := r.gate()
	if err != nil || res.Escalate == "" {
		t.Fatalf("the gate = %+v, %v; want its ask", res, err)
	}
	return r, sent, res.Escalate, r.trip(res.Escalate)
}

// The gate's wait for its plan's proofs is rung 0's: the case stays open
// at rung 0 with a wake and no step of rung 1 or 2, and says what it
// waits for, while the prover may still store a proof. The wake's trip
// after the prover stored the last of them answers it at rung 0 with
// reverify, which runs the gate again.
func TestTheGatesWaitForProofsIsHeldAtRungZeroAndEndsOnTheLastStore(t *testing.T) {
	r, sent, ask, out := gateWaiting(t, 8)
	c, rungs := r.waitCase(out.CaseID)
	if out.Resolution != nil || c.Status != cases.CaseOpen || c.OwnerRung != 0 || c.NextWakeAt == nil || slices.ContainsFunc(rungs, func(n int) bool { return n > 0 }) {
		t.Fatalf("the case = %s at rung %d, wake %v, steps of rungs %v, resolution %+v; want it open at rung 0 with a wake and no rung above", c.Status, c.OwnerRung, c.NextWakeAt, rungs, out.Resolution)
	}
	if got := c.Facts[cases.FactWaitsFor]; got != "waits for 4 of the 12 tests the prover writes" {
		t.Errorf("the case %q, want it to wait for 4 of the 12 tests the prover writes", got)
	}
	face := factoryd.FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Case: c})
	if want := "This card waits for 4 of the 12 tests the prover writes."; face.Ask != want {
		t.Errorf("the case's face asks %q, want %q", face.Ask, want)
	}
	if want := "The card's gate runs these tests, and it runs again by itself once they are ready."; face.Why != want {
		t.Errorf("the case's face says why %q, want %q", face.Why, want)
	}
	c.Status = cases.CaseResolved
	if face = factoryd.FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Case: c}); face.Ask != "This card waited for 4 of the 12 tests the prover writes." {
		t.Errorf("the closed case's face says %q, want that the card waited", face.Ask)
	}
	c.Status, c.OwnerRung = cases.CaseOpen, 2
	if face = factoryd.FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Case: c}); face.Ask != "The card stopped on a problem it cannot fix by itself. How should it go on?" {
		t.Errorf("the face of the case rung 0 handed up asks %q, want the stop's question", face.Ask)
	}
	if again := r.trip(ask); again.Resolution != nil {
		t.Fatalf("the wake while 4 are owed = %+v, want the case held", again)
	}

	ctx := context.Background()
	rows := owedPlanRows(12)[8:]
	if err := r.pg.FilePlanProofs(ctx, gateRigPlan, rows); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.StorePlanProofs(ctx, gateRigPlan, []int{9, 10, 11, 12}); err != nil {
		t.Fatal(err)
	}
	r.trip(ask)
	if c, rungs := r.waitCase(out.CaseID); c.Status != cases.CaseResolved || c.Resolution == nil || c.Resolution.Action != cases.ActReverify || c.Resolution.Rung != 0 ||
		slices.ContainsFunc(rungs, func(n int) bool { return n > 0 }) {
		t.Fatalf("the case = %s, resolution %+v, steps of rungs %v; want it resolved by rung 0's reverify alone", c.Status, c.Resolution, rungs)
	} else if want := "the tests the prover writes are stored, so the gate runs again"; c.Resolution.Reason != want {
		t.Errorf("the closing note %q, want %q", c.Resolution.Reason, want)
	}
	if got := sent.got(); !slices.Contains(got, stepnames.SignalCaseResolved) {
		t.Fatalf("signals = %v, want the run told the case is resolved", got)
	}
}

// A gate that waits for the review model's judgment of a stored test says
// so on its case, and names no test as owed.
func TestTheGatesWaitForAJudgmentSaysSo(t *testing.T) {
	r := passedRig(t, nil)
	if err := r.pg.SetGate(context.Background(), r.task, gateresults.GateCriteria, time.Now()); err != nil {
		t.Fatal(err)
	}
	res, err := r.gate()
	if err != nil || res.Escalate == "" {
		t.Fatalf("the gate = %+v, %v; want its ask", res, err)
	}
	c, _ := r.waitCase(r.trip(res.Escalate).CaseID)
	if got, want := c.Facts[cases.FactWaitsFor], "waits for the review model's judgment of the tests the prover wrote"; got != want {
		t.Errorf("the case %q, want %q", got, want)
	}
}

// Once no proof will come the wait ends by itself: the prover a human
// closed with 4 proofs owed, and the plan's close. A closed card's case
// is the heal pass's to end, as every case of an ended card is.
func TestTheGatesWaitForProofsEndsWhenNoProofWillCome(t *testing.T) {
	ctx := context.Background()
	r, _, ask, out := gateWaiting(t, 8)
	if err := r.pg.EndClosed(ctx, "t-prover", []string{"running"}, "closed by sebastian; the prover ended with 4 of the plan's 12 proofs not stored"); err != nil {
		t.Fatal(err)
	}
	r.trip(ask)
	if c, _ := r.waitCase(out.CaseID); c.Status != cases.CaseResolved || c.Resolution == nil || c.Resolution.Action != cases.ActReverify {
		t.Fatalf("the case once the prover ended closed = %s, %+v, want rung 0's reverify", c.Status, c.Resolution)
	} else if want := "4 of the 12 tests the prover writes will not be stored, so the gate runs again without them: " +
		"the plan's prover t-prover ended closed without it; sending the plan back to the planner runs a prover again"; c.Resolution.Reason != want {
		t.Errorf("the closing note %q, want %q", c.Resolution.Reason, want)
	}

	r, _, ask, out = gateWaiting(t, 8)
	if err := r.pg.EndClosed(ctx, gateRigPlan, []string{"running"}, "closed by sebastian"); err != nil {
		t.Fatal(err)
	}
	r.trip(ask)
	if c, _ := r.waitCase(out.CaseID); c.Status != cases.CaseResolved || c.Resolution == nil || c.Resolution.Action != cases.ActReverify {
		t.Fatalf("the case once the plan closed = %s, %+v, want rung 0's reverify", c.Status, c.Resolution)
	}

	r, _, _, out = gateWaiting(t, 8)
	if err := r.pg.EndClosed(ctx, r.task, []string{"in-review"}, "closed by sebastian"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.ReconcileCases(ctx, repoFull); err != nil {
		t.Fatal(err)
	}
	if c, _ := r.waitCase(out.CaseID); c.Status == cases.CaseOpen || c.Status == cases.CaseAtHuman {
		t.Fatalf("the case of the closed card = %s, want it ended", c.Status)
	}
}
