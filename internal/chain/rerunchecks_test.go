package chain_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	envAudit    = "pr / job-env-audit (pull_request)"
	envAuditJob = "/sf/repo/actions/runs/13/jobs/1"
	// envAuditLog is the measured log of whiteboard3's run 13, job 1: the
	// refusal the probe wants, then a lookup of Forgejo's name that failed
	envAuditLog = "push refused: the job token cannot push\nfatal: unable to access 'http://forgejo-http.forgejo.svc.cluster.local/': Could not resolve host: forgejo-http.forgejo.svc.cluster.local\n" +
		"2026-12-23T21:03:40.0000000Z \U0001F3C1  Job failed\n"
)

// envAuditRed is the card's head on its branch of the bot's fork, as a
// session pushes it, its pull request open, with run 13 red in
// job-env-audit alone, and answers that job.
func envAuditRed(t *testing.T) (*gateRig, forgetest.Job) {
	t.Helper()
	r := newGateRig(t, false)
	fork := r.fj.BotUser + "/repo"
	r.fj.AddRepo(fork, map[string]string{"README.md": "repo\n"})
	r.head = r.fj.Commit(fork, "factory/"+r.task, "the card's tests", map[string]string{"x_test.go": "package x\n"})
	r.fj.AddPull(repoFull, fork, "factory/"+r.task, "main", r.fj.BotUser, "the card")
	r.status("failure", envAudit, envAuditJob)
	audit := red(21, "job-env-audit", "failure", envAuditLog)
	r.run(13, forgetest.Job{ID: 20, Name: "check", Status: "success", Attempt: 1}, audit)
	return r, audit
}

// rerunChecks runs RerunChecks on the card's head and answers the head it
// made.
func (r *gateRig) rerunChecks() string {
	r.t.Helper()
	val, err := r.activity(context.Background(), stepnames.ActivityRerunChecks, r.task, r.head)
	var head string
	if err != nil || val.Get(&head) != nil {
		r.t.Fatalf("RerunChecks: %v", err)
	}
	return head
}

// The checks of a red head run again on the head itself: its red job's
// re-run alone, no empty commit, the re-run on the timeline. The checks
// wait holds while the re-run runs; red again, its finding names the
// second try, and green it passes.
func TestRerunChecksRunsTheRedJobAgainOnTheSameHead(t *testing.T) {
	for name, again := range map[string]string{"red again": "failure", "green": "success"} {
		t.Run(name, func(t *testing.T) {
			r, audit := envAuditRed(t)
			r.after(1, http.MethodPost, r.rerunPath(audit.ID), func() {
				// the status first: a job that ended beside its old status reads red
				if again == "success" {
					r.statusAt(r.head, "success", envAudit, envAuditJob)
				}
				r.edit(audit.ID, func(j *forgetest.Job) {
					j.Status = again
					j.Logs["2"] = envAuditLog
				})
			})
			if head := r.rerunChecks(); head != r.head {
				t.Fatalf("RerunChecks answered %s, want the head %s itself", head, r.head)
			}
			if n, others := r.reruns(audit.ID), r.reruns(20); n != 1 || others != 0 {
				t.Fatalf("re-runs of job-env-audit %d, of check %d; want 1 and 0", n, others)
			}
			if branch := r.fj.Branch(r.fj.BotUser+"/repo", "factory/"+r.task); branch != r.head {
				t.Fatalf("the branch is at %s, want no empty commit on %s", branch, r.head)
			}
			if step := r.timelineStep("checks_rerun"); step["commit"] != r.head || step["head"] != r.head {
				t.Fatalf("the rerun's step = %v, want commit and head %s", step, r.head)
			}
			res := r.waitChecks()
			if again == "success" {
				if res.State != activityio.ChecksSuccess {
					t.Fatalf("the wait = %+v, want success", res)
				}
				return
			}
			want := `job "job-env-audit" of CI run 13 failed again at attempt 2, its re-run: a step of it reported the failure`
			if res.State != activityio.ChecksFailure || res.Findings[len(res.Findings)-1] != want || r.reruns(audit.ID) != 1 {
				t.Fatalf("the wait = %+v, re-runs %d; want red ending in %q and no second re-run", res, r.reruns(audit.ID), want)
			}
		})
	}
}

// A head no red job of which can run again gets the empty commit, which
// runs its checks anew: here its one red job is a re-run already.
func TestRerunChecksMakesAnEmptyCommitWithNoRedJobToRunAgain(t *testing.T) {
	r, audit := envAuditRed(t)
	r.edit(audit.ID, func(j *forgetest.Job) { j.Attempt = 2 })
	head := r.rerunChecks()
	if head == r.head || r.fj.Branch(r.fj.BotUser+"/repo", "factory/"+r.task) != head || r.reruns(audit.ID) != 0 {
		t.Fatalf("RerunChecks answered %s, re-runs %d; want a new head on the branch and no re-run", head, r.reruns(audit.ID))
	}
}

// A re-run that ends green between the read of the statuses and the read of its
// run is no red: the wait reads the head again.
func TestAReRunThatEndedAfterTheStatusWasReadIsNoRed(t *testing.T) {
	r := newGateRig(t, true)
	r.status("failure", check, jobPath)
	run := r.run(7, forgetest.Job{ID: 11, Name: "check", Status: "success", Attempt: 2, Logs: map[string]string{}})
	r.after(1, http.MethodGet, fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/jobs", r.repo, run.ID), func() { r.status("success", check, jobPath) })
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 0 {
		t.Fatalf("result = %+v after %d more re-runs, want success and none", res, r.reruns(11))
	}
}
