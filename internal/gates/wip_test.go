package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
)

// An interim commit is never judged, approved, merged or waited on as finished work: every
// gate asked about one refuses it, naming it, and merges, opens and spends nothing.
func TestEveryGateRefusesAnInterimHead(t *testing.T) {
	r := newRig(t, g1Classes(0))
	r.fj.AddUser("factory-wip", "wip-pw")
	r.fj.Grant(repoFull, "factory-wip", "write")
	wip := &forge.Forgejo{BaseURL: r.fj.URL, BotUser: "factory-wip", BotPassword: "wip-pw"}
	head, err := wip.CommitFiles(t.Context(), "sf", "repo", "card", "", forge.Attribution{}, "wip",
		[]forge.FileChange{{Path: "wip.go", Content: []byte("package x\n")}})
	if err != nil {
		t.Fatal(err)
	}
	pr := r.pull()
	const refusal = "interim push's work in progress"
	for name, call := range map[string]func() error{
		"approval": func() error {
			_, err := r.activity(t.Context(), factoryd.ActivityRequestApproval, r.task, factoryd.ApprovalInput{PR: pr, Commit: head})
			return err
		},
		"review": func() error {
			_, err := r.activity(t.Context(), factoryd.ActivityModelReview, r.task, pr, head, factoryd.GateResults{}, []factoryd.Review(nil), 1)
			return err
		},
		"audit": func() error {
			_, err := r.activity(t.Context(), factoryd.ActivityGateAudit, r.task, pr, head, factoryd.GateResults{}, 1)
			return err
		},
		"checks wait": func() error { _, err := r.activity(t.Context(), factoryd.ActivityWaitChecks, r.task, head); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), refusal) || !strings.Contains(err.Error(), head) {
			t.Errorf("%s: err = %v, want the refusal naming %s", name, err, head)
		}
	}
	if pending, _ := r.pg.ApprovalRequests(t.Context(), "pending"); len(pending) != 0 {
		t.Errorf("approvals = %+v, want none opened for an interim head", pending)
	}
	res, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, head, "sebastian", "", []string(nil))
	if err != nil || res.Merged || !strings.Contains(res.Refusal, refusal) {
		t.Fatalf("merge = %+v, %v, want the refusal", res, err)
	}
	if main := r.fj.Branch(repoFull, "main"); main != r.base {
		t.Fatalf("main moved to %s, want %s", main, r.base)
	}
}

// A failed read of the head's commit is no refusal and no merge: the activity errors so the
// workflow retries, the standing approval is untouched, and the second read merges.
func TestAFailedCommitReadRetriesTheMerge(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Green(r)
	g1Press(r, factoryd.MergeSpec{RiskClass: "normal", HeadSHA: r.head})
	g1InGate(r, factoryd.GateMerge)
	r.fj.FailTimes("GET /api/v1/repos/sf/repo/git/commits/"+r.head, 1, 500, `{"message":"blip"}`)
	if _, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil)); err == nil {
		t.Fatal("the first read failed and the merge neither merged nor errored")
	}
	if main := r.fj.Branch(repoFull, "main"); main != r.base {
		t.Fatalf("main moved to %s after a failed read", main)
	}
	res, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
	if err != nil || !res.Merged {
		t.Fatalf("second try = %+v, %v; want it merged", res, err)
	}
}
