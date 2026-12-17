package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The screening verdicts.
const (
	ScreenSuspect = "suspect"
)

// screenedLine is all the issue of a suspect screening shows: its reasons
// would teach the author what to change (review M3).
const screenedLine = "The factory screened this report. A human looks at it first."

// stepAuditConfirmed records a person's confirmation of one audit finding
// (audit-confirm): the finding's text a person judged a fixture, with who,
// why and when, which the audit's verdict settles past.
const stepAuditConfirmed = "audit_finding_confirmed"

// CheckinSpendAsk opens the question a check-in stopped at its spent
// budget asks (checkinBlock in the runner).
const CheckinSpendAsk = "check-in: " + sessionfacts.CheckSpend + ": "

// checkinCallCapStop is the reason a check-in gave no answer within its
// calls.
const checkinCallCapStop = "check-in call cap reached"
