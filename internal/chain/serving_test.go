package chain_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// Only a project that the poller does not serve ends the pause of its red main:
// its chain is off, it has no workflow, or it is not active. A repository that the
// token does not see says nothing of its main, so the pause stands.
func TestAPauseEndsWithTheServiceAndNotWithTheTokensSight(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(r *pollRig)
		why    string
	}{
		"served":      {func(*pollRig) {}, ""},
		"not visible": {func(r *pollRig) { r.forge.Grant(pollDemo, "factory-projects", "") }, ""},
		"no mode run": {func(r *pollRig) { r.setChain(pollDemo, policy.ChainConfig{Mode: "none"}) }, "the project file sets the chain mode to none"},
		"not active":  {func(r *pollRig) { r.projects.list[len(r.projects.list)-1].File = false }, "the project has no file in the configuration, or its registration has not run"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPollRig(t, pollDemo)
			tc.change(r)
			var ends []string
			r.poller.EndRedMain = func(_ context.Context, p kernel.Project, why string) error {
				ends = append(ends, p.Repository+" "+why)
				return nil
			}
			r.tick()
			want := []string(nil)
			if tc.why != "" {
				want = []string{pollDemo + " " + tc.why}
			}
			if !slices.Equal(ends, want) {
				t.Fatalf("ends = %q, want %q", ends, want)
			}
		})
	}
}
