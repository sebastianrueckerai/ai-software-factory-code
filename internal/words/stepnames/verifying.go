package stepnames

// VerifyingGates are the gates whose stop a pull request's head takes
// through the gates again (Stop.verifies): not the screening's
// (Stop.screenStop), nor a session's or the criteria's.
var VerifyingGates = []string{ActivityWaitChecks, ActivityGateReproduction, ActivityModelReview, ActivityGateAudit, ActivityMerge}
