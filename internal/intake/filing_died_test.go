package intake_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// An alert whose filing died between its issue and its row files its card on
// that issue at the next delivery.
func TestAnAlertThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	r := newAlertRig(t)
	firing := sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds)
	revive := factorydtest.DieBeforeRow(t, r.pg, r.fj)
	r.postAlerts(firing)
	factorydtest.WantStranded(t, r.pg, r.fj, demoRepo, kernel.SourceAlert)
	revive()
	alertsDeliver(r, firing)
	card := factorydtest.WantOneFiling(t, r.pg, r.fj, demoRepo, kernel.SourceAlert, 1)
	if rows := alertsRows(r); len(rows) != 1 || rows[0].TaskID != card.ID {
		t.Errorf("alert rows %+v, want one that names %s", rows, card.ID)
	}
}

// The same for the analysis card of a rule that keeps firing, filed again at
// the next pass.
func TestAnAnalysisThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	r := newAlertRig(t)
	for day := 20; day < 23; day++ {
		if err := r.pg.StartFiring(context.Background(), alerts.Firing{Repository: demoRepo, Rule: "Job failed", Cause: `{"k8s.object.name":"job","namespace":"demo-staging"}`,
			Fingerprint: fmt.Sprintf("fp-%d", day), Event: true, StartedAt: alertsAt(fmt.Sprintf("2026-12-%dT03:00:00Z", day))}); err != nil {
			t.Fatal(err)
		}
	}
	now := alertsAt("2026-12-22T04:00:00Z")
	revive := factorydtest.DieBeforeRow(t, r.pg, r.fj)
	if err := r.alerts.RepetitionPass(context.Background(), now); err == nil {
		t.Fatal("the pass ended well, want it dead in its filing")
	}
	factorydtest.WantStranded(t, r.pg, r.fj, demoRepo, kernel.SourceAlert)
	revive()
	repeatsPass(r, now)
	repeatsPass(r, now)
	factorydtest.WantOneFiling(t, r.pg, r.fj, demoRepo, kernel.SourceAlert, 1)
}
