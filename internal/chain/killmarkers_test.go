package chain_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
