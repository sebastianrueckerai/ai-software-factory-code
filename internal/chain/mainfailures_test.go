package chain_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

const onMain = " (also failing on main: ci / check (push))"

// steps are a job's steps as Forgejo lists them: set-up, test, lint and
// complete, the middle two failed.
var steps = []forgetest.Step{{Number: 0, Name: "Set up job", Status: "success"}, {Number: 1, Name: "test", Status: "failure"},
	{Number: 2, Name: "lint", Status: "failure"}, {Number: 3, Name: "Complete job", Status: "success"}}

// stepJob is a red job of attempt 1 whose step logs are keyed "1/<step>".
func stepJob(id int64, logs map[string]string) forgetest.Job {
	j := forgetest.Job{ID: id, Name: "check", Status: "failure", Attempt: 1, Steps: steps, Logs: map[string]string{"1": "whole log\n"}}
	for k, v := range logs {
		j.Logs[k] = v
	}
	return j
}

// mainRig is a card whose head and main both fail the check: the head in
// job 11 of run 7, main in job 21 of run 8, each with its step logs.
func mainRig(t *testing.T, head, main map[string]string) *gateRig {
	t.Helper()
	r := newGateRig(t, false)
	r.status("failure", check, jobPath)
	r.run(7, stepJob(11, head))
	mainSHA := r.fj.Branch(r.repo, "main")
	r.statusAt(mainSHA, "failure", "ci / check (push)", "/sf/repo/actions/runs/8/jobs/0")
	r.fj.AddRun(r.repo, forgetest.Run{Index: 8, Status: "failure", CommitSHA: mainSHA}, stepJob(21, main))
	return r
}

func failing(tests ...string) string {
	var lines []string
	for _, n := range tests {
		lines = append(lines, "--- FAIL: "+n+" (0.00s)")
	}
	return logLines(append(lines, "FAIL\texample.com/p\t1s")...)
}

// A red head whose every failure main's run of the check fails too says so:
// each test, each package without a named test and each failed step whose
// log names none, whichever step ran it.
func TestAHeadFailingAsMainDoesIsMarked(t *testing.T) {
	for name, tc := range map[string]struct{ head, main map[string]string }{
		"the same tests and step": {map[string]string{"1/1": failing("TestA"), "1/2": "x.go:3: unused\n"},
			map[string]string{"1/1": failing("TestA", "TestB"), "1/2": "x.go:3: unused\n"}},
		"a package that did not build": {map[string]string{"1/1": logLines("FAIL\texample.com/q [build failed]"), "1/2": ""},
			map[string]string{"1/1": "", "1/2": logLines("FAIL\texample.com/q [build failed]")}},
	} {
		r := mainRig(t, tc.head, tc.main)
		if res := r.headChecks(); res.State != factoryd.ChecksFailure || len(res.Findings) != 1 || !strings.HasSuffix(res.Findings[0], onMain) {
			t.Fatalf("%s: result %+v, want the finding marked as failing on main", name, res)
		}
	}
}

// Any failure of the head that main's job does not share, or a head whose
// failures are not known, leaves the finding unmarked.
func TestAHeadFailingOtherwiseOrUnknownIsNotMarked(t *testing.T) {
	var many []string
	for i := range 51 {
		many = append(many, fmt.Sprintf("TestN%d", i))
	}
	same := map[string]string{"1/1": failing("TestA"), "1/2": "x.go:3: unused\n"}
	for name, tc := range map[string]struct {
		head  map[string]string
		setup func(r *gateRig)
	}{
		"a test main passes":           {map[string]string{"1/1": failing("TestA", "TestC"), "1/2": "x.go:3: unused\n"}, nil},
		"a step log missing":           {map[string]string{"1/1": failing("TestA")}, nil},
		"no failed step wrote a line":  {map[string]string{"1/1": "", "1/2": ""}, nil},
		"a step past the entries' cap": {map[string]string{"1/1": failing(many...), "1/2": "x.go:3: unused\n"}, nil},
		"steps of another attempt": {same, func(r *gateRig) {
			r.fj.Handle("GET /api/v1/repos/sf/repo/actions/jobs/11", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id": 11, "attempt": 2, "steps": [{"number": 1, "name": "test", "status": "failure"}, {"number": 2, "name": "x", "status": "success"}]}`)
			})
		}},
		"steps not readable": {same, func(r *gateRig) {
			r.fj.Fail("GET /api/v1/repos/sf/repo/actions/jobs/11", http.StatusInternalServerError, `{"message": "boom"}`)
		}},
	} {
		r := mainRig(t, tc.head, same)
		if tc.setup != nil {
			tc.setup(r)
		}
		if res := r.headChecks(); res.State != factoryd.ChecksFailure || len(res.Findings) != 1 || strings.HasSuffix(res.Findings[0], onMain) {
			t.Fatalf("%s: result %+v, want the finding unmarked", name, res)
		}
	}
}
