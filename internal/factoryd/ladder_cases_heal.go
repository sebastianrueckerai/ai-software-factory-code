package factoryd

import (
	"time"
)

// CaseSignalTries is how many failed sends of one pending case signal end
// it, at a failure no retry cures: a frontend that is down or slow never
// ends a row. CaseSignalLogEvery is how many failed sends pass between one
// row's log lines, one an hour at the heal's minute. CaseSignalWait is how
// long a row waits for its own sender before the heal pass sends it, and
// caseSignalBatch how many one pass sends.
const (
	CaseSignalTries    = 60
	CaseSignalLogEvery = 60
	CaseSignalWait     = time.Minute
	caseSignalBatch    = 100
)
