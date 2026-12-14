package session_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A moment whose judgment money cannot be read ends refused with its
// cause scrubbed, not at the card's own stop: the session pushes its work
// and the record tells the human why no judgment ran.
func TestAMomentWhoseMoneyCannotBeReadEndsRefused(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	w.fj.Fail("POST /api/v1/repos/sf/ai-software-factory-code/issues", 500, `{"message":"chat task down"}`)
	t.Cleanup(func() { w.fj.Reset() })
	script := &checkScript{}
	script.start(w)
	res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckInAsk: &factoryd.CheckInAsk{Moment: factoryd.CheckInGate, Findings: []factoryd.CheckFinding{
			{Text: "the handler leaks", Source: "review"}}}}, pushedLine("t1", "c1")+"\n"+resultLine(true, "pushed"))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != factoryd.OutcomePushed || res.CheckIn == nil || res.CheckIn.Record == nil ||
		!strings.HasPrefix(res.CheckIn.Record.Reason, factoryd.CheckinRefusedReason) {
		t.Fatalf("the moment = outcome %s, %+v, %v; want the session pushed with its moment refused", res.Outcome, res.CheckIn, err)
	}
	if strings.Contains(res.CheckIn.Record.Reason, "chat task down") {
		t.Fatalf("the refusal carried its raw cause: %s", res.CheckIn.Record.Reason)
	}

}
