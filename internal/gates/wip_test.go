package gates_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const notFound = `{"message":"object does not exist"}`

// An interim commit is never judged, approved, merged or waited on as finished work: every
// gate asked about one refuses it, naming it, and merges, opens and spends nothing, also when
// the base repository answers 404 for it at first, as it does a moment after a push to a fork.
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
	read := "GET /api/v1/repos/" + repoFull + "/git/commits/" + head
	for name, call := range map[string]func() error{
		"approval": func() error {
			_, err := r.activity(t.Context(), stepnames.ActivityRequestApproval, r.task, gateresults.ApprovalInput{PR: pr, Commit: head})
			return err
		},
		"review": func() error {
			_, err := r.activity(t.Context(), stepnames.ActivityModelReview, r.task, pr, head, gateresults.GateResults{}, []gateresults.Review(nil), 1)
			return err
		},
		"audit": func() error {
			_, err := r.activity(t.Context(), stepnames.ActivityGateAudit, r.task, pr, head, gateresults.GateResults{}, 1)
			return err
		},
		"checks wait": func() error {
			_, err := r.activity(t.Context(), stepnames.ActivityWaitChecks, r.task, head)
			return err
		},
	} {
		r.fj.FailTimes(read, 1, http.StatusNotFound, notFound)
		if err := call(); err == nil || !strings.Contains(err.Error(), refusal) || !strings.Contains(err.Error(), head) {
			t.Errorf("%s: err = %v, want the refusal naming %s", name, err, head)
		}
		r.fj.Unhandle(read)
	}
	if pending, _ := r.pg.ApprovalRequests(t.Context(), "pending"); len(pending) != 0 {
		t.Errorf("approvals = %+v, want none opened for an interim head", pending)
	}
	r.fj.FailTimes(read, 1, http.StatusNotFound, notFound)
	res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, head, "sebastian", "", []string(nil))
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
	g1InGate(r, gateresults.GateMerge)
	r.fj.FailTimes("GET /api/v1/repos/sf/repo/git/commits/"+r.head, 1, 500, `{"message":"blip"}`)
	if _, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil)); err == nil {
		t.Fatal("the first read failed and the merge neither merged nor errored")
	}
	if main := r.fj.Branch(repoFull, "main"); main != r.base {
		t.Fatalf("main moved to %s after a failed read", main)
	}
	res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
	if err != nil || !res.Merged {
		t.Fatalf("second try = %+v, %v; want it merged", res, err)
	}
}

// A re-run's empty commit on the fork reaches the base repository a moment after the push
// (refs/pull/N/head): the checks wait reads it again until the base holds it and settles on its
// checks; a commit the base never holds ends the wait, bounded, with the read's 404.
func TestTheChecksWaitReadsARerunsHeadOnceTheBaseHoldsIt(t *testing.T) {
	r := newRig(t, g1Classes(0))
	fork, branch := r.fj.BotUser+"/repo", "factory/template-update"
	r.fj.AddRepo(fork, map[string]string{"README.md": "repo\n"})
	head := r.fj.Commit(fork, branch, "the update", map[string]string{"x.go": "package x\n"})
	pr := r.fj.AddPull(repoFull, fork, branch, "main", r.fj.BotUser, "the update").Number
	r.card(func(c *kernel.Task) { c.Source, c.PRNumber = kernel.SourceTemplateUpdate, pr })
	rerun, err := run[string](t, r, stepnames.ActivityRerunChecks, r.task, head)
	if err != nil || rerun == head || r.fj.Branch(fork, branch) != rerun {
		t.Fatalf("rerun = %q, %v; want a new head on %s's %s", rerun, err, fork, branch)
	}
	read := "GET /api/v1/repos/" + repoFull + "/git/commits/" + rerun
	r.fj.FailTimes(read, 2, http.StatusNotFound, notFound)
	r.fj.AddStatus(repoFull, rerun, "ci / check", "success")
	res, err := run[activityio.ChecksResult](t, r, stepnames.ActivityWaitChecks, r.task, rerun, true)
	if err != nil || res.State != activityio.ChecksSuccess {
		t.Fatalf("checks wait = %+v, %v; want green once %s holds %s", res, err, repoFull, rerun)
	}
	reads := 0
	for _, q := range r.fj.Requests() {
		if q.Method+" "+q.Path == read {
			reads++
		}
	}
	if reads != 3 {
		t.Fatalf("%d reads of %s, want 3: two 404s, then the base holds it", reads, rerun)
	}
	r.fj.Unhandle(read)
	r.fj.Fail(read, http.StatusNotFound, notFound)
	if _, err := run[activityio.ChecksResult](t, r, stepnames.ActivityWaitChecks, r.task, rerun, true); err == nil ||
		!strings.Contains(err.Error(), rerun) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v, want the 404 of %s", err, rerun)
	}
}
