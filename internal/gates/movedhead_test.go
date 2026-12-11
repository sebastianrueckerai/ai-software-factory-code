package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g2MoveHead pushes another commit to the card's branch, as an agent does after its checks.
func g2MoveHead(r *rig) string {
	return r.fj.Commit(repoFull, "card", "the agent pushes again", map[string]string{"y.go": "package y\n"})
}

func g2Audited(tree *policy.Tree) {
	p := tree.Projects["repo"]
	p.Audit = true
	tree.Projects["repo"] = p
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

func TestTheReviewAndTheAuditNameAMovedHeadWithoutAModelCall(t *testing.T) {
	r := newRig(t, g2Audited)
	moved := g2MoveHead(r)
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{}, []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rv.Note, "head moved to "+moved) || rv.MovedTo != moved || len(r.gateway.asked()) != 0 {
		t.Fatalf("review = %+v after %d model calls", rv, len(r.gateway.asked()))
	}
	a, err := run[factoryd.AuditResult](t, r, factoryd.ActivityGateAudit, r.task, r.pull(), r.head, factoryd.GateResults{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if a.MovedTo != moved || len(a.Findings) != 1 || a.Findings[0].Item != "the audit gave no verdict" ||
		!strings.Contains(a.Findings[0].Why, "head moved to "+moved) || len(r.gateway.asked()) != 0 {
		t.Fatalf("audit = %+v after %d model calls", a, len(r.gateway.asked()))
	}
}

func TestAHeadThatMovesWhileAGateReadsTheDiffIsAMovedHead(t *testing.T) {
	r := newRig(t, nil)
	moved := ""
	r.fj.Before("GET /api/v1/repos/sf/repo/pulls/", func(n int) {
		if n == 1 && moved == "" {
			moved = g2MoveHead(r)
		}
	})
	_, err := run[factoryd.PolicyGate](t, r, factoryd.ActivityGatePolicy, r.task, r.pr, r.head, int64(0))
	if err == nil || !strings.Contains(err.Error(), "head moved to "+moved) {
		t.Fatalf("GatePolicy with a push during its diff read = %v, want a head-moved refusal naming %s", err, moved)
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
