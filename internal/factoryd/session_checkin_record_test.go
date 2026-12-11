package factoryd

import "testing"

// The check-in's timeline record keeps its guidance text: a continue that
// steers carries the exact instruction the agent takes next.
func TestCheckInRecordKeepsItsGuidance(t *testing.T) {
	rec := &CheckInRecord{}
	out := checkinOutcome(rec, &CheckInAsk{Moment: CheckInSession}, checkinAnswer{sessionAnswer: sessionAnswer{
		Decision: ActContinue, Guidance: "Run bash check changed before you end the session."}}, 800, 3)
	if out.Record.Guidance != "Run bash check changed before you end the session." {
		t.Errorf("the record's guidance = %q, want the answer's", out.Record.Guidance)
	}
}
