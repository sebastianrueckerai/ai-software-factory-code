package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// g2MoveHead pushes another commit to the card's branch, as an agent does after its checks.
func g2MoveHead(r *rig) string {
	return r.fj.Commit(repoFull, "card", "the agent pushes again", map[string]string{"y.go": "package y\n"})
}

func TestGatePolicyRefusesAHeadThatMovedAfterItsChecks(t *testing.T) {
	r := newRig(t, nil)
	moved := g2MoveHead(r)
	_, err := run[factoryd.PolicyGate](t, r, factoryd.ActivityGatePolicy, r.task, r.pr, r.head, int64(0))
	if err == nil || !strings.Contains(err.Error(), "head moved to "+moved) || !strings.Contains(err.Error(), "after its checks passed") {
		t.Fatalf("GatePolicy on a moved head = %v, want a head-moved refusal naming %s", err, moved)
	}
	if _, err := run[factoryd.PolicyGate](t, r, factoryd.ActivityGatePolicy, r.task, r.pr, "", int64(0)); err != nil {
		t.Fatalf("GatePolicy without a commit = %v; a call with no commit checks no head", err)
	}
}

func TestAMergeOnlyGoesIntoMain(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	r.fj.Commit(repoFull, "release", "the release branch", map[string]string{"README.md": "release\n"})
	pr := r.fj.AddPull(repoFull, repoFull, "card", "release", r.fj.BotUser, "the card").Number
	res, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, pr, r.head, "sebastian", "", []string(nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || !strings.Contains(res.Refusal, `"release", not main`) || g2Merged(r) {
		t.Fatalf("result = %+v", res)
	}
}
