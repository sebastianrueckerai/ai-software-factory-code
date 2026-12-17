package gateresults

// What a red job's log says is red, one entry each. Kind is one of the
// failKind constants, or "timed out after <duration>" for a test go test's
// own timeout killed.
type FailedTest struct {
	Job     string `json:"job,omitempty"`
	Test    string `json:"test,omitempty"`
	Package string `json:"package,omitempty"`
	Kind    string `json:"kind"`
}

// String is the entry as a human reads it.
func (f FailedTest) String() string {
	subject := "job " + f.Job
	switch {
	case f.Test != "" && f.Package != "":
		subject = f.Test + " (" + f.Package + ")"
	case f.Test != "":
		subject = f.Test
	case f.Package != "":
		subject = "package " + f.Package
	}
	s := subject + ": " + f.Kind
	if f.Job != "" && (f.Test != "" || f.Package != "") {
		s += " (job " + f.Job + ")"
	}
	return s
}

// The outcomes a proof's run reads as.
const (
	ProofPassed   = "passed"
	ProofFailed   = "failed"
	ProofMissing  = "missing"
	ProofSkipped  = "skipped"
	ProofNoReport = "no report"
	ProofTimedOut = "timed out" // a filed proof whose run at main ran out of time: its own timeout, or the run's budget before or during it
	ProofNotRun   = "not run"   // a filed proof whose runner pod did not start
)
