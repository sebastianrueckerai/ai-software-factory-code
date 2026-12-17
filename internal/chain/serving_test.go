package chain_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// A repository the projects token cannot see answers its workflow list
// with a 404 like one without workflows. It is a configuration fault:
// logged every poll, alerted once, never cached; access restored, the
// chain records.
func TestAnInvisibleRepositoryAlertsEveryPollUntilItIsSeen(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t)
	r.forge.AddRepo(pollDemo, map[string]string{".forgejo/workflows/ci.yml": "on: push\n"})
	r.forge.Grant(pollDemo, r.forge.BotUser, "write")
	r.addProject(pollDemo)
	run := r.push(pollDemo, r.forge.Branch(pollDemo, "main"), "success")

	r.tick()
	r.tick()

	r.wantRows(pollDemo)
	if n := out.count(pollDemo + " is invisible to the projects token"); n != 2 {
		t.Fatalf("logged the invisible repository %d times over two polls, want 2", n)
	}
	if got := r.openAlerts(alerts.AlertChainStalled); !slices.Equal(got, []string{pollDemo + " " + pollDemo}) {
		t.Fatalf("open chain_stalled %v, want one for %s", got, pollDemo)
	}

	r.forge.Grant(pollDemo, "factory-projects", "read")
	r.tick()
	r.wantRows(pollDemo, row{0, run.CommitSHA, run.ID, run.Index, "success"})
}
