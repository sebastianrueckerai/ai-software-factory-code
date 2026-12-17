package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The screening verdicts.
const (
	ScreenSuspect = "suspect"
)

// stepAuditConfirmed records a person's confirmation of one audit finding
// (audit-confirm): the finding's text a person judged a fixture, with who,
// why and when, which the audit's verdict settles past.
const stepAuditConfirmed = "audit_finding_confirmed"

// CheckinSpendAsk opens the question a check-in stopped at its spent
// budget asks (checkinBlock in session_run.go).
const CheckinSpendAsk = "check-in: " + sessionfacts.CheckSpend + ": "
