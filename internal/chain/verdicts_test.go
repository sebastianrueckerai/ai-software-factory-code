package chain_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The head row is the AND of every push run on its commit: a green run
// beside a red one fails the head, and both green conclude it.
func TestTheHeadIsTheAndOfEveryRunOnItsCommit(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo)})
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	red := r.run(verdictDemo, sha, "failure")
	r.tick()
	if got, status := r.head(verdictDemo); got != sha || status != "failure" {
		t.Fatalf("head %s %s, want %s failure beside a red run", got, status, sha)
	}
	r.setRun(red, "success")
	r.tick()
	if _, status := r.head(verdictDemo); status != "success" {
		t.Fatalf("head %s, want success with both runs green", status)
	}
}

// A run on another commit takes no part in the head's verdict.
func TestARunOnAnotherCommitTakesNoPart(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo)})
	old := r.push(verdictDemo)
	r.run(verdictDemo, old, "failure")
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	verdict, findings, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha)
	if err != nil || verdict != "success" || findings != nil {
		t.Fatalf("CommitVerdict = %s %q %v, want success with no findings", verdict, findings, err)
	}
}

// A skipped run never ran the change, and a cancelled one is superseded by
// the next push's run: each holds the head pending, with no repair.
func TestASkippedOrCancelledRunHoldsTheHeadPending(t *testing.T) {
	for _, status := range []string{"skipped", "cancelled", "running", "waiting"} {
		t.Run(status, func(t *testing.T) {
			r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo)})
			sha := r.push(verdictDemo)
			r.run(verdictDemo, sha, status)
			r.tick()
			if _, got := r.head(verdictDemo); got != "pending" {
				t.Fatalf("head %s, want pending", got)
			}
			if cards := r.cards(verdictDemo, factoryd.SourceChainRepair); len(cards) != 0 {
				t.Fatalf("repair cards %+v, want none", cards)
			}
			_, findings, _ := r.poller.CommitVerdict(t.Context(), verdictDemo, sha)
			if want := fmt.Sprintf("CI run 1 %s (%s/%s/actions/runs/1)", status, public, verdictDemo); !slices.Equal(findings, []string{want}) {
				t.Fatalf("findings %q, want %q", findings, want)
			}
		})
	}
}

// A required context missing on the commit holds the head pending, and so
// does one still pending; success and skipped pass, failure and error fail
// the head, each named by its line.
func TestARequiredContextDecidesBesideTheRuns(t *testing.T) {
	for _, c := range []struct{ state, verdict, finding string }{
		{"", "pending", "required context factory/roll: not reported"},
		{"pending", "pending", "required context factory/roll: pending"},
		{"success", "success", ""},
		{"failure", "failure", "required context factory/roll: failure"},
		{"error", "failure", "required context factory/roll: error"},
	} {
		t.Run(c.verdict+"-"+c.state, func(t *testing.T) {
			r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo, "factory/roll")})
			r.poller.Own = kernel.Repo{Owner: "sf", Name: "demo"} // no repair card: the verdict alone
			sha := r.push(verdictDemo)
			r.run(verdictDemo, sha, "success")
			if c.state != "" {
				r.status(verdictDemo, sha, "factory/roll", c.state, "")
			}
			r.tick()
			if _, got := r.head(verdictDemo); got != c.verdict {
				t.Fatalf("head %s, want %s", got, c.verdict)
			}
			_, findings, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha)
			if err != nil || strings.Join(findings, "") != c.finding {
				t.Fatalf("findings %q, %v; want %q", findings, err, c.finding)
			}
		})
	}
}

// A required context a skipped job reports passes as success does; beside
// it the other required context decides the head.
func TestASkippedRequiredContextPasses(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo, "factory/roll", "flux/platform")})
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.forge.AddStatus(verdictDemo, sha, "factory/roll", "skipped")
	r.tick()
	if _, got := r.head(verdictDemo); got != "pending" {
		t.Fatalf("head %s, want pending on flux/platform alone", got)
	}
	r.status(verdictDemo, sha, "flux/platform", "success", "")
	r.tick()
	if _, got := r.head(verdictDemo); got != "success" {
		t.Fatalf("head %s, want success: skipped passes", got)
	}
}

// The three image jobs are the run: with the roll still pending the head
// stays pending and ends no card it carries, and a day's bound calls
// no stall before it passes.
func TestAGreenRunWithAPendingRequiredStatusStaysPendingWithinItsBound(t *testing.T) {
	c := project(verdictDemo, "factory/roll")
	c.Chain.Stall = 24 * time.Hour
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": c})
	var ended []string
	r.poller.End = func(_ context.Context, id string, _ int64) error { ended = append(ended, id); return nil }
	sha := r.push(verdictDemo)
	r.merged(12, sha)
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "factory/roll", "pending", "")
	r.tick()
	past()
	r.tick()
	if _, got := r.head(verdictDemo); got != "pending" || len(ended) != 0 {
		t.Fatalf("head %s, ended %q; want pending within the bound, and the merged card not ended", got, ended)
	}
	if open, _ := r.alerts(factoryd.AlertChainStalled, verdictDemo); len(open) != 0 || len(r.cards(verdictDemo, factoryd.SourceChainStall)) != 0 {
		t.Fatalf("stall alerts %+v, want no stall within the bound", open)
	}
}

// CommitVerdict names each red run with its link, each red required
// context with its status's text, and each other failing check of the
// commit; a pending verdict names what is pending.
func TestCommitVerdictNamesWhatHoldsTheCommit(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo, "factory/roll", "flux/platform")})
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure")
	r.status(verdictDemo, sha, "factory/roll", "failure", "image pull failed")
	r.status(verdictDemo, sha, "flux/platform", "error", "")
	r.status(verdictDemo, sha, "ci/lint", "failure", "vet failed")
	r.status(verdictDemo, sha, "ci/docs", "error", "")
	r.status(verdictDemo, sha, "ci/build", "success", "built")
	verdict, findings, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha)
	want := []string{
		"CI run 1 failure (" + public + "/sf/demo/actions/runs/1)",
		"required context factory/roll: failure (image pull failed)",
		"required context flux/platform: error",
		"check “ci/lint” failure (vet failed)",
		"check “ci/docs” error (no text)",
	}
	if err != nil || verdict != "failure" || !slices.Equal(findings, want) {
		t.Fatalf("CommitVerdict = %s, %v\n%q\nwant failure\n%q", verdict, err, findings, want)
	}

	pending := r.push(verdictDemo)
	r.run(verdictDemo, pending, "running")
	r.status(verdictDemo, pending, "factory/roll", "pending", "rolling")
	r.status(verdictDemo, pending, "ci/lint", "failure", "vet failed")
	verdict, findings, err = r.poller.CommitVerdict(t.Context(), verdictDemo, pending)
	want = []string{"CI run 2 running (" + public + "/sf/demo/actions/runs/2)", "required context factory/roll: pending", "required context flux/platform: not reported"}
	if err != nil || verdict != "pending" || !slices.Equal(findings, want) {
		t.Fatalf("CommitVerdict = %s, %v\n%q\nwant pending\n%q", verdict, err, findings, want)
	}
}

// CommitVerdict of a repository no active project serves, or whose runs
// cannot be read, answers an error.
func TestCommitVerdictNeedsAProjectAndItsRuns(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo)})
	if _, _, err := r.poller.CommitVerdict(t.Context(), "sf/other", "abc1234"); err == nil || !strings.Contains(err.Error(), "no active project serves sf/other") {
		t.Fatalf("CommitVerdict of an unserved repository = %v", err)
	}
	r.fail("GET", "/api/v1/repos/sf/demo/actions/runs", 500, `{"message":"boom"}`)
	if _, _, err := r.poller.CommitVerdict(t.Context(), verdictDemo, "abc1234"); err == nil {
		t.Fatal("CommitVerdict with the runs unreadable: no error")
	}
}

// A status read that fails fails CommitVerdict of a commit that is not
// green; a commit Forgejo does not know reads as one without statuses.
func TestCommitVerdictReadsTheStatusesOfACommitNotGreen(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo)})
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure")
	r.fail("GET", "/api/v1/repos/sf/demo/commits/"+sha+"/status", 404, `{"message":"not found"}`)
	if verdict, findings, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha); err != nil || verdict != "failure" || len(findings) != 1 {
		t.Fatalf("CommitVerdict with no statuses = %s %q %v, want failure on the run alone", verdict, findings, err)
	}
	r.fail("GET", "/api/v1/repos/sf/demo/commits/"+sha+"/status", 500, `{"message":"boom"}`)
	if _, _, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha); err == nil {
		t.Fatal("CommitVerdict with the statuses unreadable: no error")
	}
}

// RequiredContextLine names a required context's state, and one that has
// not reported as such.
func TestARequiredContextLineNamesItsState(t *testing.T) {
	if got := factoryd.RequiredContextLine("factory/roll", "failure"); got != "required context factory/roll: failure" {
		t.Fatalf("line %q", got)
	}
	if got := factoryd.RequiredContextLine("factory/roll", ""); got != "required context factory/roll: not reported" {
		t.Fatalf("line %q", got)
	}
}
