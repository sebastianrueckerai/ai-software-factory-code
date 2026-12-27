package upkeep_test

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

func provenData(parts []policy.Part) {
	parts[0].Data, parts[0].Restore = policy.DataMinor, policy.RestoreProven
}

func (r *followRig) back(id string, landed taskflow.PartLanded, why string) taskflow.PartReturned {
	r.t.Helper()
	return must[taskflow.PartReturned](r.t)(step[taskflow.PartReturned](r.t, r, taskflow.ActivityPartReturn, id, landed, taskflow.PartFault{Why: why}))
}

// A failed move is reverted on main by a pull request of the bot, and the
// cause goes into the drop. A second attempt makes no second revert.
func TestAFailedMoveIsRevertedOnMain(t *testing.T) {
	r, id, landed := partLanded(t, followFluxRed)
	const said = "The factory put 1.102.4 back"
	got := r.back(id, landed, "the chain is red")
	if got.Said != said || got.Why != "" {
		t.Fatalf("returned = %+v, want %q", got, said)
	}
	revert := r.pull(got.PR)
	if revert.Head != "factory/part-return-"+textutil.ShortSHA(landed.Commit) || !revert.Merged {
		t.Fatalf("the revert = %+v", revert)
	}
	if file, _ := r.fj.File(followRepo, "main", followLitellm); file != followLitellmAt("1.102.4", "0") {
		t.Fatalf("main holds %q after the return", file)
	}
	if again := r.back(id, landed, "the chain is red"); again.PR != got.PR {
		t.Fatalf("a second attempt = %+v, want the same revert", again)
	}
	if err := r.runner.BumpDrop(context.Background(), id, true); err != nil {
		t.Fatal(err)
	}
	drops, err := r.pg.BumpDrops(context.Background(), followProject, "follow")
	if err != nil || len(drops) != 1 || drops[0].To != "1.108.17" || drops[0].Why != "the chain is red. "+said+"." {
		t.Fatalf("drops = %+v, %v", drops, err)
	}
}

// The pin goes back, the nodes that moved do not: the cause for the reports and
// the end of the card say so, and name the nodes.
func TestAFailedMoveOfTheNodesNamesWhatRunsNow(t *testing.T) {
	r, id, landed := partLanded(t, followFluxGreen, func(parts []policy.Part) { parts[0].NodeJob = true })
	if got := r.back(id, landed, "a node failed"); got.Said != "The factory put the pin of 1.102.4 back" || got.Why != "" {
		t.Fatalf("returned = %+v", got)
	}
	marks, err := r.pg.TaskEventsOfKind(t.Context(), id, kernel.EventBumpClosed, 5)
	if err != nil || len(marks) != 1 {
		t.Fatalf("marks %v, %v", marks, err)
	}
	end, _ := marks[0].Detail["close"].(map[string]any)
	if want := "a node failed. The factory put the pin of 1.102.4 back. A node that already ran 1.108.17 keeps it."; !slices.Contains(slices.Collect(maps.Values(end)), any(want)) {
		t.Fatalf("the mark = %v, want %q", end, want)
	}
	old, moved := "Talos (1.102.4)", "Talos (1.108.17)"
	for want, nodes := range map[string][]kube.NodeState{
		"These nodes run 1.108.17 and stay on it until a newer version arrives: sf-1, sf-3": {{Name: "sf-1", OS: moved}, {Name: "sf-2", OS: old}, {Name: "sf-3", OS: old, Kubelet: "1.108.17"}},
		"No node runs 1.108.17": {{Name: "sf-1", OS: old, Kubelet: "1.108.1"}},
	} {
		r.maps.nodes = nodes
		if got := must[taskflow.PartEnded](t)(step[taskflow.PartEnded](t, r, taskflow.ActivityPartEnd, id)); got.Runs != want {
			t.Errorf("runs = %q, want %q", got.Runs, want)
		}
	}
}

// Nothing merged leaves nothing to return and no drop's cause.
func TestAMoveThatNeverMergedReturnsNothing(t *testing.T) {
	r := newFollowRig(t, followBehind(), provenData)
	c, _ := r.open("litellm")
	if got := r.back(c.ID, taskflow.PartLanded{}, "the backup failed"); got.Said != "Nothing merged, so the cluster keeps 1.102.4" || got.PR != 0 {
		t.Fatalf("returned = %+v", got)
	}
	if got := r.back(c.ID, taskflow.PartLanded{}, "the backup failed"); got.Took || len(r.maps.writes) != 0 {
		t.Fatalf("returned = %+v and phases %v, want no version taken and the guard asked for nothing", got, r.maps.writes)
	}
}

// Whether the revert needs the gate's approval is main's protection's
// question. Without the gate's token it waits, and the return says so.
func TestTheRevertCarriesTheGatesApprovalExactlyWhenMainAsksForOne(t *testing.T) {
	for name, tc := range map[string]struct {
		approvals float64
		gate      bool
		reviewers []string
		why       string
	}{
		"main asks none, no gate token": {},
		"main asks one, a gate token":   {approvals: 1, gate: true, reviewers: []string{factoryd.GateUser}},
		"main asks one, no gate token": {approvals: 1, why: "The revert did not merge: the factory holds no gate token for " + followRepo +
			", so pull request #4 cannot be approved: its project file names none, or its registration has not run. Approve and merge it by hand"},
	} {
		t.Run(name, func(t *testing.T) {
			r, id, landed := partLanded(t, followFluxRed)
			repo := r.fj.Repo(followRepo)
			r.fj.Edit(func() {
				repo.Protections["main"] = map[string]any{"enable_merge_whitelist": true, "merge_whitelist_usernames": []any{r.fj.BotUser},
					"required_approvals": tc.approvals, "dismiss_stale_approvals": true}
			})
			if !tc.gate {
				delete(r.f.Seeded, policy.SecretGate)
			}
			got := r.back(id, landed, "the chain is red")
			if got.Why != tc.why || got.PR != 4 || r.pull(4).Merged != (tc.why == "") {
				t.Fatalf("returned = %+v, want why %q", got, tc.why)
			}
			var reviewers []string
			for _, rv := range r.fj.Issue(followRepo, 4).Pull.Reviews {
				reviewers = append(reviewers, rv.User)
			}
			if !slices.Equal(reviewers, tc.reviewers) {
				t.Fatalf("reviewers of the return = %v, want %v", reviewers, tc.reviewers)
			}
		})
	}
}

// A move that can change data tells the guard each phase: the backup before
// the merge, the deadline of the verdict 3 hours after it, and the end.
func TestADataMoveTellsTheGuardItsPhases(t *testing.T) {
	r := newFollowRig(t, followBehind(), provenData)
	r.maps.answer = guard(map[string]string{"backup": "backed-up"})
	c, _ := r.open("litellm")
	if why := must[string](t)(step[string](t, r, taskflow.ActivityPartBackup, c.ID)); why != "" {
		t.Fatalf("the backup: %s", why)
	}
	landed := r.land(c)
	ask := r.maps.data["factory/part-move"]
	if ask["id"] != c.ID || ask["part"] != "litellm" || ask["phase"] != "merge" || ask["deadline"] != landed.At.Add(3*time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("part-move = %v after a merge at %s", ask, landed.At)
	}
	if why := r.judge(c.ID, landed); why != "" {
		t.Fatalf("the judgment: %s", why)
	}
	// the merge is written before it happens, and again with its own time
	if want := []string{"backup", "merge", "merge", "ended"}; !slices.Equal(r.maps.writes, want) {
		t.Fatalf("phases %v, want %v", r.maps.writes, want)
	}
}

// Without a backup nothing merges: a guard that fails, and one that never
// answers.
func TestADataMoveNeedsItsBackup(t *testing.T) {
	for answer, want := range map[string]string{
		"failed": "the backup of the part's data failed: no space left",
		"":       "the backup of the part's data failed: the job part-guard, which backs up and restores a part's data, did not answer within 60 minutes. Read its log in the namespace part-guard",
	} {
		r := newFollowRig(t, followBehind(), provenData)
		r.maps.answer = guard(map[string]string{"backup": answer})
		c, _ := r.open("litellm")
		if why := must[string](t)(step[string](t, r, taskflow.ActivityPartBackup, c.ID)); why != want {
			t.Errorf("why = %q, want %q", why, want)
		}
	}
}

// A failed data move restores first, then reverts main, then lets Flux go
// on, and only then waits for the chain.
func TestAFailedDataMoveRestoresItsBackup(t *testing.T) {
	r, id, landed := partLanded(t, followFluxRed, provenData)
	r.maps.writes = nil
	r.maps.answer = guard(map[string]string{"restore": "failed"})
	if got := r.back(id, landed, "the chain is red"); got.Why != "The restore of the part's data failed: no space left" || got.PR != 0 {
		t.Fatalf("returned = %+v, want the failed restore and no revert", got)
	}
	// a human's Merge the revert asks the guard again
	r.maps.answer = guard(map[string]string{"restore": "restored"})
	if got := r.back(id, landed, "the chain is red"); got.Said != "The factory put 1.102.4 back" || !r.pull(got.PR).Merged {
		t.Fatalf("returned = %+v, want the move reverted", got)
	}
	// a third return comes past the restore, which would lose new data
	r.back(id, landed, "the chain is red")
	if want := []string{"restore", "restore", "reverted", "reverted"}; !slices.Equal(r.maps.writes, want) {
		t.Fatalf("phases %v, want %v", r.maps.writes, want)
	}
}

// Forgejo's own restore brings back the main from before the merge: there is
// nothing to revert.
func TestARestoredForgejoNeedsNoRevert(t *testing.T) {
	r := newFollowRig(t, followBehind(), provenData)
	r.statuses(followFluxRed, nil)
	c, _ := r.open("litellm")
	before := r.fj.Branch(followRepo, "main")
	r.report(before, followFluxGreen...)
	landed := r.land(c)
	r.fj.SetBranch(followRepo, "main", before)
	r.maps.answer = guard(map[string]string{"restore": "restored"})
	got := r.back(c.ID, landed, "Forgejo does not answer")
	if got.PR != 0 || got.Said != "The factory put 1.102.4 back" {
		t.Fatalf("returned = %+v, want no revert", got)
	}
}

// slowGuard restores at once and reads the ask reverted only after waits. It
// refuses ended after a restore, as the guard's script does. started says that
// Flux goes on.
type slowGuard struct {
	waits   time.Duration
	started bool
}

func (g *slowGuard) read(all map[string]map[string]string) {
	ask, state := all["factory/part-move"], all["part-guard/state"]
	reply := func(phase, why string) {
		state["id"], state["deadline"], state["phase"], state["why"] = ask["id"], ask["deadline"], phase, why
	}
	asked, _ := time.Parse(time.RFC3339, ask["deadline"])
	switch {
	case ask["phase"] == "restore" && state["phase"] != "restored":
		state["touched"] = ask["id"]
		reply("restored", "")
	case ask["phase"] == "reverted" && time.Since(asked) >= g.waits:
		state["touched"], g.started = "", true
	case ask["phase"] == "ended" && !g.started && state["touched"] != "":
		reply("failed", "say reverted")
	}
}

// A restored Forgejo is green from before the move, so nothing but the guard
// says when Flux goes on. The return waits for it, and the end of the card leaves
// the ask as it is. When the guard does not come, a human is asked and reads what
// stands still.
func TestTheReturnOfARestoredForgejoLeavesFluxRunning(t *testing.T) {
	for name, tc := range map[string]struct {
		waits time.Duration
		why   string
	}{
		"the guard's next run is 4 minutes away": {waits: 4 * time.Minute},
		"the guard does not run": {waits: 24 * time.Hour, why: "Main holds 1.102.4 again, but Flux is stopped, so no change of the platform reaches the cluster. " +
			"The job part-guard, which stopped Flux for the restore, did not start it again within 30 minutes. Read its log in the namespace part-guard"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind(), provenData)
			r.statuses(followFluxRed, nil)
			c, _ := r.open("litellm")
			before := r.fj.Branch(followRepo, "main")
			r.report(before, followFluxGreen...)
			landed := r.land(c)
			r.fj.SetBranch(followRepo, "main", before)
			g := &slowGuard{waits: tc.waits}
			r.maps.put("part-guard/state", map[string]string{})
			r.maps.read = g.read
			if got := r.back(c.ID, landed, "Forgejo does not answer"); got.Why != tc.why || !got.Took {
				t.Fatalf("returned = %+v, want why %q", got, tc.why)
			}
			if tc.why != "" {
				return
			}
			must[struct{}](t)(step[struct{}](t, r, taskflow.ActivityPartEnd, c.ID))
			if ask, state := r.maps.data["factory/part-move"], r.maps.data["part-guard/state"]; !g.started || ask["phase"] != "reverted" || state["phase"] != "restored" {
				t.Fatalf("Flux goes on: %v, the ask %v, the answer %v; want Flux started and nothing refused", g.started, ask, state)
			}
		})
	}
}

// A judgment that outlasts the guard's deadline fails when the guard restored
// the backup by then, and stands when it did not.
func TestALateVerdictOfADataMoveFails(t *testing.T) {
	r, id, landed := partLanded(t, followFluxGreen, provenData)
	landed.At = landed.At.Add(-3 * time.Hour)
	if why := r.judge(id, landed); why != "" {
		t.Fatalf("why = %q, want none: the guard touched nothing", why)
	}
	r.maps.put("part-guard/state", map[string]string{"touched": id})
	if why := r.judge(id, landed); !strings.HasPrefix(why, "part-guard began to restore the backup") {
		t.Fatalf("why = %q", why)
	}
}

// Forgejo may be the part that broke: the restore is asked for before any
// read of it, so a Forgejo that answers nothing does not hold it back.
func TestARestoreIsAskedForWhileForgejoIsDown(t *testing.T) {
	r, id, landed := partLanded(t, followFluxRed, provenData)
	r.maps.writes = nil
	r.maps.answer = guard(map[string]string{"restore": "restored"})
	r.f.BaseURL = "http://127.0.0.1:1"
	if _, err := step[taskflow.PartReturned](t, r, taskflow.ActivityPartReturn, id, landed, taskflow.PartFault{Why: "Forgejo does not answer"}); err == nil {
		t.Fatal("a return over a dead Forgejo ended, want its next try to go on")
	}
	if !slices.Equal(r.maps.writes, []string{"restore"}) {
		t.Fatalf("phases %v, want the restore", r.maps.writes)
	}
	drop, err := r.pg.TaskEventsOfKind(context.Background(), id, kernel.EventBumpClosed, 5)
	if err != nil || len(drop) != 1 {
		t.Fatalf("causes %v, %v; want one on record", drop, err)
	}
	r.f.BaseURL = r.fj.URL
	if got := r.back(id, landed, "Forgejo does not answer"); !got.Took || got.Why != "" || !r.pull(got.PR).Merged {
		t.Fatalf("returned = %+v, want the next try to end the return", got)
	}
}

// A merge step that broke off after its merge leaves no commit: the guard's
// phase says that the new version may run, so the data is restored first and
// the merge is found and reverted after it.
func TestAReturnFindsTheMergeOfAStepThatBrokeOff(t *testing.T) {
	r, id, _ := partLanded(t, followFluxRed, provenData)
	r.maps.writes = nil
	r.maps.answer = guard(map[string]string{"restore": "restored"})
	got := r.back(id, taskflow.PartLanded{}, "the merge did not run")
	if !got.Took || got.Said != "The factory put 1.102.4 back" || !r.pull(got.PR).Merged || !slices.Equal(r.maps.writes, []string{"restore", "reverted"}) {
		t.Fatalf("returned = %+v with phases %v, want the restore, then the revert", got, r.maps.writes)
	}
}

// A restored Temporal starts the card's run again before its merge. The
// cluster it would test is the restored one, so the move stays failed.
func TestAJudgmentAfterARestoreFails(t *testing.T) {
	const want = "the factory took this move back already, and a restore started its run again"
	for _, phase := range []string{"restore", "reverted"} {
		r, id, landed := partLanded(t, followFluxGreen, provenData)
		r.maps.put("factory/part-move", map[string]string{"id": id, "phase": phase})
		if why := r.judge(id, landed); why != want {
			t.Errorf("phase %s: why = %q, want %q", phase, why, want)
		}
	}
	r, id, landed := partLanded(t, followFluxGreen)
	r.back(id, landed, "the canary did not merge")
	if why := r.judge(id, landed); why != want {
		t.Errorf("a recorded return: why = %q, want %q", why, want)
	}
	// another card's phase says nothing about this one
	r, id, landed = partLanded(t, followFluxGreen, provenData)
	r.maps.put("factory/part-move", map[string]string{"id": "t-other", "phase": "restore"})
	if why := r.judge(id, landed); why != "" {
		t.Errorf("another card's restore: why = %q, want none", why)
	}
}

// The end of a card takes back whatever it last asked of the guard, so a late
// guard restores over nothing. The ask reverted stays, since it alone lets Flux
// go on after a restore. Another card's ask stays.
func TestTheEndOfADataMoveTellsTheGuard(t *testing.T) {
	r := newFollowRig(t, followBehind(), provenData)
	c, _ := r.open("litellm")
	end := func(id, phase string) string {
		t.Helper()
		r.maps.put("factory/part-move", map[string]string{"id": id, "phase": phase})
		if _, err := r.runner.PartEnd(context.Background(), c.ID); err != nil {
			t.Fatal(err)
		}
		return r.maps.data["factory/part-move"]["phase"]
	}
	for phase, want := range map[string]string{"backup": "ended", "merge": "ended", "restore": "ended", "ended": "ended", "reverted": "reverted"} {
		if got := end(c.ID, phase); got != want {
			t.Errorf("after %s: %q, want %s", phase, got, want)
		}
	}
	if got := end("t-other", "restore"); got != "restore" {
		t.Errorf("another card's ask became %q", got)
	}
}

// A restore that began runs to its end, so the end of the card, which lifts the
// pause, waits for the guard: until it takes its mark back, until it answers
// that it stopped, or for 6 hours. A restarted factoryd waits on. The mark of
// another move is not waited for.
func TestTheEndOfADataMoveWaitsForTheRestoreThatBegan(t *testing.T) {
	for name, tc := range map[string]struct {
		touched string // "" is the card's own mark
		phase   string // the ask as the end finds it
		guard   func(state, ask map[string]string)
		wait    time.Duration
		step    string
	}{
		"the guard ends the restore": {phase: "restore", wait: 40 * time.Minute, step: "the pause stands until part-guard ends the restore that it began.",
			guard: func(state, _ map[string]string) { state["touched"] = "" }},
		"factoryd restarted after it wrote ended": {phase: "ended", wait: 40 * time.Minute, step: "the pause stands until part-guard ends the restore that it began.",
			guard: func(state, _ map[string]string) { state["touched"] = "" }},
		"the guard cannot go on": {phase: "restore", wait: 40 * time.Minute, step: "the restore did not end: say reverted. The pause ends now. Follow k8s/platform/part-guard/README.md in the infra repository.",
			guard: func(state, ask map[string]string) {
				state["deadline"], state["phase"], state["why"] = ask["deadline"], "failed", "say reverted"
			}},
		"the guard is silent":                    {phase: "restore", wait: 6 * time.Hour, step: "the restore still runs after 6 hours. The pause ends now, so new work can be lost. Read the log of the job part-guard."},
		"the guard restores another move's part": {touched: "t-other", phase: "restore"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind(), provenData)
			c, _ := r.open("litellm")
			// a bubble's clock starts here
			start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
			r.maps.put("factory/part-move", map[string]string{"id": c.ID, "phase": tc.phase, "deadline": start.Format(time.RFC3339)})
			// an answer to the ask before it: the guard did not restore then
			r.maps.put("part-guard/state", map[string]string{"id": c.ID, "touched": cmp.Or(tc.touched, c.ID), "deadline": "1999-12-31T22:00:00Z", "phase": "failed", "why": "an old answer"})
			var ended time.Duration // at the last read
			r.maps.read = func(all map[string]map[string]string) {
				if ended = time.Since(start); tc.guard != nil && ended >= tc.wait {
					tc.guard(all["part-guard/state"], all["factory/part-move"])
				}
			}
			must[struct{}](t)(step[struct{}](t, r, taskflow.ActivityPartEnd, c.ID))
			if ended < tc.wait || ended > tc.wait+2*factoryd.RollPoll {
				t.Errorf("the end came after %s, want %s", ended, tc.wait)
			}
			if phase := r.maps.data["factory/part-move"]["phase"]; phase != "ended" {
				t.Errorf("the ask is %q, want ended", phase)
			}
			steps, err := r.pg.TaskEventsOfKind(t.Context(), c.ID, kernel.EventPartStep, 1)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if len(steps) > 0 {
				got, _ = steps[0].Detail["step"].(string)
			}
			if got != tc.step {
				t.Errorf("the last step says %q, want %q", got, tc.step)
			}
		})
	}
}

// The job node-update writes failed_talos before it drains and restarts the node
// on its way back, so the pause of a move of the nodes stands until the job is
// idle, and for 5 minutes more: between two nodes it is idle too. After 4 hours
// the pause ends and the card names the node.
func TestThePauseOfTheNodesStandsWhileTheirJobWorks(t *testing.T) {
	type span struct {
		until time.Duration
		phase string
	}
	for name, tc := range map[string]struct {
		spans []span // the last phase stays
		end   time.Duration
		why   string
	}{
		"the job is idle":        {spans: []span{{0, "idle"}}, end: 5 * time.Minute},
		"the job never ran":      {spans: []span{{0, ""}}, end: 5 * time.Minute},
		"a node still goes back": {spans: []span{{20 * time.Minute, "waiting"}, {40 * time.Minute, "booting"}, {0, "idle"}}, end: 45 * time.Minute},
		"idle between two nodes": {spans: []span{{10 * time.Minute, "canary"}, {12 * time.Minute, "idle"}, {30 * time.Minute, "waiting"}, {0, "idle"}}, end: 35 * time.Minute},
		"a node that never settles": {spans: []span{{0, "settling"}}, end: 4 * time.Hour,
			why: "After 4 hours the job node-update works on the node sf-2 (settling). The pause ends now, so a restart of a node can end sessions and checks. The log of the job, in the namespace node-update, names what it waits for"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].NodeJob = true })
			c, _ := r.open("litellm")
			if _, err := r.pg.StartPause(t.Context(), c.ID, "the nodes", time.Now()); err != nil {
				t.Fatal(err)
			}
			paused := func() bool {
				p, err := r.pg.Pause(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return p.CardID == c.ID
			}
			start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) // the bubble's
			var last time.Duration
			stood := true
			r.maps.put("node-update/state", map[string]string{"node": "sf-2", "failed_litellm": "1.108.17"})
			r.maps.read = func(all map[string]map[string]string) {
				last, stood = time.Since(start), stood && paused()
				i := slices.IndexFunc(tc.spans, func(s span) bool { return s.until == 0 || last < s.until })
				all["node-update/state"]["phase"] = tc.spans[i].phase
			}
			ended := must[taskflow.PartEnded](t)(step[taskflow.PartEnded](t, r, taskflow.ActivityPartEnd, c.ID))
			if ended.Why != tc.why {
				t.Errorf("why = %q, want %q", ended.Why, tc.why)
			}
			if last < tc.end || last > tc.end+2*factoryd.RollPoll {
				t.Errorf("the pause ended after %s, want %s", last, tc.end)
			}
			if !stood || paused() {
				t.Errorf("the pause stood until the end: %v, and stands after it: %v", stood, paused())
			}
		})
	}
}

// The empty commit that runs the checks again holds the factory's files, so
// it merges.
func TestTheCommitThatRanTheChecksAgainMerges(t *testing.T) {
	r := newFollowRig(t, followBehind())
	c, _ := r.open("litellm")
	r.fj.Commit(followFork, sessionfacts.TaskBranch(c), "Run the checks again", nil)
	r.land(c)
}

// The guard's deadline ran out as the factory judged the move as good. A guard
// that touched this move's part is past any ask: the move fails, the pause
// stands, and the return asks for the restore and waits for it. One that
// touched nothing, or another move's part, leaves the move and lifts the
// pause with the card's end. An attempt taken up after the ask ended reads the
// same answer.
func TestAMoveJudgedGoodGoesBackOnceTheGuardBeganToRestore(t *testing.T) {
	for name, touched := range map[string]string{"this move": "", "nothing": "none", "another move": "t-other"} {
		t.Run(name, func(t *testing.T) {
			r, id, landed := partLanded(t, followFluxGreen, provenData)
			if _, err := r.pg.StartPause(context.Background(), id, "litellm", time.Now()); err != nil {
				t.Fatal(err)
			}
			paused := func() bool {
				p, err := r.pg.Pause(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return p.CardID == id
			}
			state := map[string]string{"touched": touched}
			switch name {
			case "this move":
				state["touched"] = id
			case "nothing":
				state["touched"] = ""
			}
			r.maps.put("part-guard/state", state)
			r.maps.writes = nil
			first, again := r.fault(id, landed), r.fault(id, landed)
			if !slices.Equal(r.maps.writes, []string{"ended"}) || first != again {
				t.Fatalf("phases %v, faults %+v and %+v; want one end and one answer", r.maps.writes, first, again)
			}
			if name != "this move" {
				if first.Why != "" {
					t.Fatalf("the move fails: %s", first.Why)
				}
				r.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, id)
				if paused() {
					t.Fatal("the pause stands after the end")
				}
				return
			}
			if !strings.Contains(first.Why, "began to restore the backup") || first.Again || !paused() {
				t.Fatalf("fault %+v, paused %v; want the move's own failure under the pause", first, paused())
			}
			r.maps.answer = guard(map[string]string{"restore": "restored"})
			if got := r.back(id, landed, first.Why); got.Said != "The factory put 1.102.4 back" || !r.pull(got.PR).Merged || !slices.Equal(r.maps.writes, []string{"ended", "restore", "reverted"}) {
				t.Fatalf("returned = %+v with phases %v, want the restore and the revert", got, r.maps.writes)
			}
		})
	}
}
