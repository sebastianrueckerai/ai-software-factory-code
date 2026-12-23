package ladder_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// redCard is card id running at full auto on an open pull request whose
// head's check job-env-audit is red, as whiteboard3's card #5 stood on
// 2026-12-23, and answers the head.
func redCard(t *testing.T, w *world, id string) string {
	t.Helper()
	atLevel(w, policy.AutonomyFullAuto)
	w.task(id, "running", func(c *kernel.Task) { c.Source = "" })
	fork := w.fj.BotUser + "/demo-app"
	if w.fj.Repo(fork) == nil {
		w.fj.AddRepo(fork, map[string]string{"README.md": "demo\n"})
	}
	head := w.fj.Commit(fork, id, "the card's tests", map[string]string{id + ".go": "package x\n"})
	pull := w.fj.AddPull(demoRepo, fork, id, "main", w.fj.BotUser, "the card")
	w.exec(`UPDATE tasks SET pr_number = $1 WHERE id = $2`, pull.Number, id)
	w.fj.AddStatus(demoRepo, head, "pr / job-env-audit (pull_request)", "failure")
	return head
}

// checkinStop is the stop of a check-in that hands the card up on head
// with reason kind kind.
func checkinStop(id, head, kind string) cases.TripInput {
	return cases.TripInput{TaskID: id, Head: head, Kind: casekinds.CaseCheckinHuman, Extra: map[string]any{"reason_kind": kind},
		Reason: "check-in: " + kind + ": the probe push got its refusal, then failed on cluster DNS (Could not resolve host: forgejo-http.forgejo.svc.cluster.local)"}
}

// A check-in that finds a red check's cause outside the repository has
// rung 0 run the head's red checks again, no model's turn and no ask. The
// same stop on the same head after that goes to the human: rung 2 is
// offered no action, and its rerun_checks is refused in the words of the
// statement.
func TestARedCheckOutsideTheRepositoryRunsAgainOnceThenGoesUp(t *testing.T) {
	w := newWorld(t)
	head := redCard(t, w, "t-env")
	out := w.trip(checkinStop("t-env", head, sessionfacts.CheckOutside))
	if out.Resolution == nil || out.Resolution.Action != cases.ActRerunChecks || out.Rung != 0 {
		t.Fatalf("the first trip = %+v, want rung 0's rerun_checks; steps %+v", out, w.steps(out.CaseID))
	}
	if got := w.caseByID(out.CaseID); got.Status != cases.CaseResolved || got.Resolution.By != kernel.FactoryDecider {
		t.Fatalf("the case is %+v, want it resolved by the factory", got)
	}

	out = w.trip(checkinStop("t-env", head, sessionfacts.CheckOutside))
	if out.Resolution != nil || out.Rung != 2 {
		t.Fatalf("the second trip = %+v, want the case at rung 2 with no resolution", out)
	}
	why := "This ask is the human's by its kind (the head's red checks ran again once and failed again, so the cause outside the repository is a human's to fix)"
	noOffer(t, w, out.CaseID, "t-env", why)
}

// The measured hand-up of card #5: a check-in that named missing access
// gives rung 2 a case it may only hand up. The climb offers no action, the
// statement says so, and rung 2's rerun_checks is refused in the same
// words.
func TestAHumanOnlyCaseOffersRung2NoAction(t *testing.T) {
	w := newWorld(t)
	head := redCard(t, w, "t-access")
	out := w.trip(checkinStop("t-access", head, sessionfacts.CheckAccess))
	if out.Rung != 2 {
		t.Fatalf("the trip = %+v, want the case at rung 2", out)
	}
	noOffer(t, w, out.CaseID, "t-access", "This ask is the human's by its kind (the card needs access the factory lacks)")
}

// noOffer asserts that case id of card taskID climbed to rung 2 offering
// nothing, that its rung 2 statement says why, and that rung 2's
// rerun_checks is refused with why.
func noOffer(t *testing.T, w *world, id int64, taskID, why string) {
	t.Helper()
	if climbs := climbsOf(w, id); len(climbs) != 1 || len(climbs[0]) != 0 {
		t.Fatalf("the climbs = %v, want one offering nothing", climbs)
	}
	c := w.caseByID(id)
	card, _, err := w.pg.Task(t.Context(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	f, err := w.r.FactsAtCase(t.Context(), card, c)
	if err != nil {
		t.Fatal(err)
	}
	statement := w.r.RungStatement(c, f, "", nil, 2)
	if !strings.Contains(statement, "No action is offered: "+why) || slices.ContainsFunc(cases.Actions, func(a cases.Action) bool { return factoryd.StatementOffers(statement, a.Name) }) {
		t.Fatalf("the statement offers actions or misses %q:\n%s", why, statement)
	}
	_, err = w.r.Act(t.Context(), factoryd.ActInput{TaskID: taskID, CaseID: id, By: kernel.ChatUser, Via: kernel.ViaFactoryd, Rung: 2, Res: cases.Resolution{Action: cases.ActRerunChecks}})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), why) {
		t.Fatalf("rung 2's rerun_checks = %v, want the refusal %q", err, why)
	}
}
