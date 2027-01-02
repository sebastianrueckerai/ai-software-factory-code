package intake_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
