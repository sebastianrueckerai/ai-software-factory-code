package chain_test

import (
	"os"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// jobFailed is the closing line of a job that ran to its end.
const jobFailed = "2026-11-11T09:00:02.0000000Z \U0001F3C1  Job failed\n"

// A kill marker is a line a killed tool ends on: the marker alone, after
// unindented prefixes such as the package and the tool, after a timestamp,
// or as the runner's own step exit. A test's indented output, a marker
// inside other words and another exit status are none. A killed job is
// re-run; any other red job that ran to its end is not.
func TestOnlyALineAKilledToolEndsOnIsAKill(t *testing.T) {
	for log, kill := range map[string]bool{
		"signal: killed\n": true, "exit status 137\n": true, "exit code 137\n": true, "OOMKilled\n": true, "vet: signal: killed\n": true,
		"2026-11-10T10:53:42.7852038Z ⚙️ [runner]: RUN exit status 137\n": true,
		"⚙️ [runner]: RUN signal: killed\n":                               true,
		"2026-11-10T10:48:46.1723690Z github.com/x/internal/console: /usr/local/go/pkg/tool/linux_amd64/vet: signal: killed\n" +
			"2026-11-10T10:53:42.7852038Z ⚙️ [runner]: RUN exit status 1\n": true,
		"2026-09-30T22:50:22.9434409Z signal: killed\r\n": true,
		"ok\nsignal: killed\nFAIL\n":                      true,
		"⚙️ [runner]: RUN exit status 1\n":                false, "⚙️ [runner]: Cancelled\n": false,
		"    x_test.go:9: signal: killed\n": false, "container OOMKilled\n": false, "signal: killed by the test\n": false,
		"exit status 1370\n": false, "exit status 1\n": false,
	} {
		r := killedRun(t, false, log+jobFailed)
		want := 0
		if kill {
			want = 1
			r.passes()
		}
		res := r.waitChecks()
		if n := r.reruns(11); n != want || kill != (res.State == factoryd.ChecksSuccess) {
			t.Errorf("%q: %d re-runs, result %s; want %d", log, n, res.State, want)
		}
	}
}

// The runner of a killed job is the one its log's first line opens it with,
// as forgejo-runner 13 writes it, with or without the runner's prefix: its
// record of a kill by the pod's own limit holds the re-run back. A log whose
// first line opens no job of runner 13, or names a runner by no UUID, names
// no runner, and the kill keeps its one re-run.
func TestTheRunnerIsTheOneTheLogsFirstLineNames(t *testing.T) {
	recorded, err := os.ReadFile("testdata/joblog-run3840-test.log")
	if err != nil {
		t.Fatal(err)
	}
	v12, err := os.ReadFile("testdata/joblog-runner-killed.log")
	if err != nil {
		t.Fatal(err)
	}
	const recordedRunner = "710a900f-246d-4c30-b7c5-12ab7d3c732a"
	for name, tc := range map[string]struct {
		log   func(r *gateRig) string
		named string // the runner whose record holds the re-run back, "" for none
	}{
		"a recorded log": {func(*gateRig) string { return string(recorded) + killed }, recordedRunner},
		"the runner's prefix": {func(r *gateRig) string {
			return "⚙️ [runner]: Runner " + r.uuid(1) + " (version:v13.2.1) received task 7 of job check, triggered by event: push\n" + killed
		}, "1"},
		"runner 12's line": {func(*gateRig) string { return string(v12) }, ""},
		"an opening line below the first": {func(r *gateRig) string {
			return "2026-11-23T10:00:00.0000000Z workflow prepared\n" + openedBy(r.uuid(1), killed)
		}, ""},
		"an indented opening line": {func(r *gateRig) string { return "    " + openedBy(r.uuid(1), killed) }, ""},
		"a runner named by no UUID": {func(*gateRig) string {
			return "Runner ci-job-42 (version:v13.2.1) received task 7 of job check, triggered by event: push\n" + killed
		}, ""},
	} {
		r := newGateRig(t, true)
		r.status("failure", check, jobPath)
		r.run(7, red(11, "check", "failure", tc.log(r)))
		own := kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit}
		switch tc.named {
		case recordedRunner:
			r.death(recordedRunner, own)
		default:
			r.death(r.uuid(1), own)
		}
		want := 1
		if tc.named != "" {
			want = 0
		} else {
			r.passes()
		}
		r.waitChecks()
		if n := r.reruns(11); n != want {
			t.Errorf("%s: %d re-runs, want %d", name, n, want)
		}
	}
}
