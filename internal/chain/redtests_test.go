package chain_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

const factorydPkg = "github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// redRun is a red head whose check points at run 7 with jobs.
func redRun(t *testing.T, jobs ...forgetest.Job) *gateRig {
	t.Helper()
	r := newGateRig(t, false)
	r.status("failure", "pr / check (pull_request)", "/sf/repo/actions/runs/7/jobs/0")
	r.run(7, jobs...)
	return r
}

// red is a red job of attempt 1 with its log.
func red(id int64, name, status, log string) forgetest.Job {
	j := forgetest.Job{ID: id, Name: name, Status: status, Attempt: 1, Logs: map[string]string{}}
	if log != "" {
		j.Logs["1"] = log
	}
	return j
}

func entries(t *testing.T, spec factoryd.MergeSpec, more int, want ...gateresults.FailedTest) {
	t.Helper()
	if !reflect.DeepEqual(spec.FailedTests, want) || spec.FailedTestsMore != more {
		t.Fatalf("entries %+v (more %d), want %+v (more %d)", spec.FailedTests, spec.FailedTestsMore, want, more)
	}
}

// Every red job of the head is named: a test job by the test its log shows
// failing in its package, its subtest left under it and the timing off the
// package; a job with no go test output as such; a job whose log cannot be
// read as such. Job names go through the scrubber, and a green job is not
// named.
func TestTheMergeRequestNamesEveryRedJob(t *testing.T) {
	r := redRun(t,
		red(12, "check", "failure", fixture(t, "joblog-run3840-test.log")),
		red(21, "job-env-audit", "failure", logLines("credential-shaped variables: X_TOKEN")),
		red(22, "changes", "failure", ""),
		red(23, "deploy Authorization: Bearer abcdef0123456789abcdef0123456789", "failure", logLines("--- FAIL: TestDeploy (0.00s)", "FAIL\texample.com/deploy\t1s")),
		red(24, "lint", "success", logLines("--- FAIL: TestNotRed (0.00s)")))
	entries(t, r.requestApproval(true), 0,
		gateresults.FailedTest{Job: "check", Test: "TestInterimPushRefusesTooLargeWorkBeforeReadingIt", Package: factorydPkg, Kind: "failed"},
		gateresults.FailedTest{Job: "job-env-audit", Kind: "no test failure in its log"},
		gateresults.FailedTest{Job: "changes", Kind: "log not readable"},
		gateresults.FailedTest{Job: "deploy Authorization: Bearer [redacted]", Test: "TestDeploy", Package: "example.com/deploy", Kind: "failed"})
}

// A cancelled job is red like a failed one, with or without a log; a log
// longer than 8 MiB says so, the tests before the cut kept and none named
// from past it; a package that is a token is masked.
func TestCancelledCutAndTokenJobsAreNamed(t *testing.T) {
	big := logLines("--- FAIL: TestBeforeTheCut (0.00s)", "FAIL\texample.com/big\t1s") +
		strings.Repeat("2026-11-10T10:48:40.1723690Z "+strings.Repeat("x", 500)+"\n", (8<<20)/530+1) +
		logLines("--- FAIL: TestPastTheCut (0.00s)", "FAIL\texample.com/big\t1s")
	r := redRun(t,
		red(31, "build", "cancelled", logLines("Job cancelled")),
		red(32, "huge", "failure", big),
		red(33, "tok", "failure", logLines("--- FAIL: TestTok (0.00s)", "FAIL\tsk-abcdef0123456789abcdef0123456789")),
		red(34, "lost", "cancelled", ""))
	entries(t, r.requestApproval(true), 0,
		gateresults.FailedTest{Job: "build", Kind: "cancelled"},
		gateresults.FailedTest{Job: "huge", Test: "TestBeforeTheCut", Package: "example.com/big", Kind: "failed"},
		gateresults.FailedTest{Job: "huge", Kind: "its log is longer than 8 MiB; failures past that are not read"},
		gateresults.FailedTest{Job: "tok", Test: "TestTok", Package: "[redacted]", Kind: "failed"},
		gateresults.FailedTest{Job: "lost", Kind: "cancelled"})
}
