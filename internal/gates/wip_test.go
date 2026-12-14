package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// An interim commit is never judged, approved, merged or waited on as finished work: every
// gate asked about one refuses it, naming it, and merges, opens and spends nothing.
func TestEveryGateRefusesAnInterimHead(t *testing.T) {
	r := newRig(t, g1Classes(0))
	r.fj.AddUser("factory-wip", "wip-pw")
	r.fj.Grant(repoFull, "factory-wip", "write")
	wip := &factoryd.Forgejo{BaseURL: r.fj.URL, BotUser: "factory-wip", BotPassword: "wip-pw"}
	head, err := wip.CommitFiles(t.Context(), "sf", "repo", "card", "", factoryd.Attribution{}, "wip",
		[]factoryd.FileChange{{Path: "wip.go", Content: []byte("package x\n")}})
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
