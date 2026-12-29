package session_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// A session that stops mid-run pushes its work in progress, and the next
// attempt continues from it: the commit's interim push lands the work in
// progress on the task branch before factoryd's stop detaches the session,
// and the retried attempt continues the same session from the pod, whose
// own push ends pushed over the landed work. The landed commit names what the
// work reverts.
func TestAStoppedSessionPushesItsWorkInProgressAndTheNextAttemptContinuesFromIt(t *testing.T) {
	w := newWorldStore(t, worldOpts{fakeGit: true})
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	wip, bundle := wipBundle(t, w.fj, seed)
	w.worker.OnWip(func() (string, []byte) { return wip, bundle })
	var stop chan struct{}
	res1, err := w.runWith(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		CheckIn: 24 * time.Hour, AgentTime: 24 * time.Hour},
		[]string{checkpointOf(wip)},
		func(env *testsuite.TestActivityEnvironment) {
			stop = make(chan struct{}) // inside the bubble: a channel made outside never lets its wait pass
			env.SetWorkerStopChannel(stop)
		},
		func(done <-chan struct{}) {
			if !pollFor(done, func() bool {
				for _, p := range w.worker.Posts() {
					if strings.HasPrefix(p, "POST /wip") {
						return true
					}
				}
				return false
			}) {
				return
			}
			// The landing's bounds are bubble time, and the bubble's clock
			// runs far ahead of the real one while the session waits: a
			// call of this poll's own keeps the clock still until the push
			// has landed, which then runs at real speed.
			for {
				select {
				case <-done:
					return
				default:
				}
				if w.fj.Branch(fork, "factory/t1") != "" {
					break
				}
			}
			close(stop)
		})
	if err == nil || !strings.Contains(err.Error(), "factoryd stopping") {
		t.Fatalf("RunSession = %v (%+v), want the stopped session's factoryd stopping", err, res1)
	}
	landed := w.fj.Branch(fork, "factory/t1")
	if landed == "" || landed == seed {
		t.Fatalf("task branch head = %q, want the pushed work in progress over %s", landed, seed)
	}
	if says := w.fj.Message(fork, landed); !strings.Contains(says, "\n\nThis reverts commit "+seed+".\n\nFactory-Role: agent\n") || strings.Contains(says, "closes #4") {
		t.Fatalf("the interim commit says %q, want the revert that the shipped one names and no other word of it", says)
	}
	if timeline := timelineOf(t, w, "t1"); !strings.Contains(timeline, `"step":"wip_pushed"`) {
		t.Fatalf("the timeline does not record the work in progress pushed:\n%s", timeline)
	}
	// the restart's reconciliation: the detached session's pod is gone, so
	// the next attempt starts fresh, from the branch's landed head
	w.kube.Delete("/api/v1/namespaces/factory-agents-t1/pods/" + strings.TrimPrefix(w.lastPod("t1"), "/api/v1/namespaces/factory-agents-t1/pods/"))
	w.kube.Delete("/api/v1/namespaces/factory-agents-t1")
	res2, err := w.runWith(activityio.SessionInput{TaskID: "t1", Attempt: 2, Model: "factory/small"},
		[]string{pushedLine("t1", "cafe123") + "\n" + resultLine(true, "pushed")}, nil, nil)
	if err != nil {
		t.Fatalf("the next attempt: %v", err)
	}
	if res2.Outcome != activityio.OutcomePushed || res2.Commit != "cafe123" {
		t.Fatalf("next attempt = %+v, want it pushed over the work in progress", res2)
	}
	if got := w.podEnvs[1]["REPO_SHA"]; got != landed {
		t.Fatalf("the next attempt's pod was made from %s, want the landed work in progress %s", got, landed)
	}
}

// wipBundle is the work in progress the pod ships for seed: a clone of the
// base at seed, one commit of it on a branch named wip, packed as a git
// bundle whose only prerequisite is seed. The commit says that it reverts seed.
func wipBundle(t *testing.T, fj *forgetest.Forgejo, seed string) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- the test's own fixed git subcommands
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote := "http://" + fj.BotUser + ":" + fj.BotPassword + "@" + strings.TrimPrefix(fj.GitURL(repo), "http://")
	run("clone", "-q", remote, ".")
	if err := os.MkdirAll(filepath.Join(dir, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes", "work.md"), []byte("work in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("checkout", "-q", "-b", "wip")
	run("-c", "user.name=test", "-c", "user.email=test@test", "add", "-A")
	run("-c", "user.name=test", "-c", "user.email=test@test", "commit", "-q", "-m", "work in progress\n\nThis reverts commit "+seed+".\n\ncloses #4")
	wip := run("rev-parse", "HEAD")
	run("bundle", "create", "wip.bundle", seed+"..refs/heads/wip")
	bundle, err := os.ReadFile(filepath.Join(dir, "wip.bundle"))
	if err != nil {
		t.Fatal(err)
	}
	return wip, bundle
}

// checkpointOf is the worker's checkpoint that names head as its commit.
func checkpointOf(head string) string {
	return envLine(harness.Event{Kind: harness.EventCheckpoint, Time: time.Now(), Detail: map[string]any{
		"diff": map[string]any{"files": 1, "insertions": 1, "deletions": 0}, "head": head}}) + "\n"
}

// A factoryd told to stop starts no session, and a session it stopped
// before the brief reached the pod goes back whole: its pod is deleted
// with no check-in call made, the attempt ends with that stop, and the
// next attempt starts it afresh and runs the start check-in from its
// start.
func TestAStoppedFactorydStartsNoSessionAndHandsBackOneBeforeItsBrief(t *testing.T) {
	in := activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small", ParentSessionID: "s-dead-1",
		CheckInAsk: &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, Stop: "wall clock with the work uncommitted"}}
	t.Run("told before the start", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		_, err := w.runWith(in, []string{doneLine()}, func(env *testsuite.TestActivityEnvironment) {
			stop := make(chan struct{})
			close(stop)
			env.SetWorkerStopChannel(stop)
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "factoryd stopping") {
			t.Fatalf("RunSession = %v, want factoryd stopping", err)
		}
		if pods := w.podsOf("factory-agents-t1"); len(pods) != 0 {
			t.Fatalf("pods %q, want none", pods)
		}
		if body, ok := w.store.Object("sessions/t1/timeline.jsonl"); ok && strings.Contains(string(body), `"step":"session_start"`) {
			t.Fatalf("the timeline records a session start:\n%s", body)
		}
	})
	t.Run("told while the pod starts", func(t *testing.T) {
		w := newWorld(t)
		checkinTask(t, w)
		seedRecord(t, w, "s-dead-1", `{"kind":"model_call"}`)
		script := &checkScript{answers: []checkinAnswer{answerText(`{"decision":"handover","handover":"start from the failing test"}`)}}
		script.start(w)
		w.pending = true
		var stop chan struct{}
		_, err := w.runWith(in, []string{doneLine()}, func(env *testsuite.TestActivityEnvironment) {
			stop = make(chan struct{}) // inside the bubble: a channel made outside never lets its wait pass
			env.SetWorkerStopChannel(stop)
		}, func(done <-chan struct{}) {
			if pollFor(done, func() bool { return len(w.podsOf("factory-agents-t1")) == 1 }) {
				close(stop)
			}
		})
		if err == nil || !strings.Contains(err.Error(), "factoryd stopping before the session's brief") {
			t.Fatalf("RunSession = %v, want the stop before the brief", err)
		}
		if _, ok := w.kube.Object(w.lastPod("t1")); ok {
			t.Fatalf("pod %s stands, want it deleted", w.lastPod("t1"))
		}
		if n := script.taken(); n != 0 || len(w.worker.Briefs()) != 0 {
			t.Fatalf("%d check-in calls, briefs %q; want none", n, w.worker.Briefs())
		}
		if timeline := timelineOf(t, w, "t1"); !strings.Contains(timeline, `"outcome":"aborted"`) {
			t.Fatalf("the timeline records no end of the session:\n%s", timeline)
		}
		w.pending = false
		in := in
		in.Attempt = 2
		res, err := w.run(in, changeLine()+doneLine())
		if err != nil {
			t.Fatalf("the next attempt: %v", err)
		}
		if res.Outcome != activityio.OutcomeNoPush || script.taken() != 1 || res.CheckIn == nil || res.CheckIn.Handover != "start from the failing test" {
			t.Fatalf("next attempt = %+v after %d check-in calls, want the check-in run once and the session run on", res, script.taken())
		}
		if briefs := w.worker.Briefs(); len(briefs) != 1 || !strings.Contains(briefs[0], "start from the failing test") {
			t.Fatalf("briefs %q, want the check-in's note as the one brief", briefs)
		}
	})
}
