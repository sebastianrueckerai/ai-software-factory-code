package upkeep_test

import (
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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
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
		if got := must[taskflow.PartIdled](t)(step[taskflow.PartIdled](t, r, taskflow.ActivityPartIdle, id, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))); got.Runs != want {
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

// A run that starts again finds nothing merged while the guard still holds the
// move. Only a restore that ends well and the word reverted after it end that. The
// guard refuses a reverted that came before.
func TestAMoveThatNeverMergedIsReturnedWhileTheGuardHoldsIt(t *testing.T) {
	for _, phase := range []string{"backup", "ended", "reverted"} {
		r := newFollowRig(t, followBehind(), provenData)
		r.statuses(followFluxGreen, followFluxGreen)
		c, _ := r.open("litellm")
		r.report(r.fj.Branch(followRepo, "main"), followFluxGreen...)
		r.maps.put("factory/part-move", map[string]string{"id": c.ID, "phase": phase, "deadline": "1999-12-31T01:00:00Z"})
		g := r.guardScript(map[string]string{"held": c.ID, "touched": c.ID, "id": c.ID, "deadline": "1999-12-31T01:00:00Z", "answered": phase, "phase": "failed"})
		got := r.back(c.ID, taskflow.PartLanded{}, "the move cannot end")
		if got.Why != "" || got.PR != 0 || got.Said != "The factory put 1.102.4 back" || !slices.Equal(r.maps.writes, []string{"restore", "reverted"}) || g.state["held"] != "" {
			t.Errorf("from %s: returned = %+v with phases %v over the guard's %v, want the restore and Flux running", phase, got, r.maps.writes, g.state)
		}
	}
}

// The revert merges as factory-merge after factory-gate's approval. Without the
// gate's token it waits, and the return says so.
func TestTheRevertCarriesTheGatesApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		gate      bool
		reviewers []string
		why       string
	}{
		"a gate token": {gate: true, reviewers: []string{factoryd.GateUser}},
		"no gate token": {why: "The revert did not merge: the gate's approval of pull request #4 failed: the factory holds no gate token for " + followRepo +
			": its project file names none, or its registration has not run. Approve and merge it by hand"},
	} {
		t.Run(name, func(t *testing.T) {
			r, id, landed := partLanded(t, followFluxRed)
			if !tc.gate {
				delete(r.f.Seeded, policy.SecretGate)
			}
			got := r.back(id, landed, "the chain is red")
			if got.Why != tc.why || got.PR != 4 || r.pull(4).Merged != (tc.why == "") {
				t.Fatalf("returned = %+v, want why %q", got, tc.why)
			}
			pull := r.fj.Issue(followRepo, 4).Pull
			var reviewers []string
			for _, rv := range pull.Reviews {
				reviewers = append(reviewers, rv.User)
			}
			if !slices.Equal(reviewers, tc.reviewers) || tc.why == "" && pull.MergedBy != gateresults.MergeUser {
				t.Fatalf("reviewers of the return = %v, merged by %q; want %v and %s", reviewers, pull.MergedBy, tc.reviewers, gateresults.MergeUser)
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

// A move of the base layer that changes no stored data waits for the guard's
// backup and tells it nothing more: no deadline restores anything, since the
// revert is its way back.
func TestAMoveOfTheBaseLayerWaitsForItsBackup(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].Name = "cilium" })
	r.maps.answer = guard(map[string]string{"backup": "backed-up"})
	c, opened := r.open("cilium")
	if !opened.Base || opened.Data || opened.Nodes {
		t.Fatalf("opened = %+v, want the base layer alone", opened)
	}
	followWant(t, c.Objective, "The rest of the cluster stands on this part. Before the merge the factory starts no new session and no new check, and waits for the running ones. "+
		"Then it makes a backup of the database, of Forgejo's repositories and of etcd, the store of the cluster's own objects. Without that backup it does not merge.")
	if why := must[string](t)(step[string](t, r, taskflow.ActivityPartBackup, c.ID)); why != "" {
		t.Fatalf("the backup: %s", why)
	}
	if ask := r.maps.data["factory/part-move"]; ask["id"] != c.ID || ask["part"] != "cilium" {
		t.Fatalf("part-move = %v, want the part cilium of %s", ask, c.ID)
	}
	// a failed Job of part-guard in that time belongs to this card
	if _, err := r.pg.StartPause(t.Context(), c.ID, "cilium", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if m, err := r.pg.MovingPart(t.Context(), time.Now()); err != nil || m.Issue != c.IssueNumber || !m.Data || m.Nodes {
		t.Fatalf("moving = %+v, %v, want card %d with the jobs of part-guard", m, err, c.IssueNumber)
	}
	if why := r.judge(c.ID, r.land(c)); why != "" {
		t.Fatalf("the judgment: %s", why)
	}
	if want := []string{"backup"}; !slices.Equal(r.maps.writes, want) {
		t.Fatalf("phases %v, want %v", r.maps.writes, want)
	}
	// a part outside the base layer waits for none
	if _, opened := newFollowRig(t, followBehind()).open("litellm"); opened.Base {
		t.Error("litellm is of the base layer")
	}
}

// Without a backup nothing merges: a guard that fails, and one that never
// answers.
func TestADataMoveNeedsItsBackup(t *testing.T) {
	for answer, want := range map[string]string{
		"failed": "the factory did not merge the move, since the backup before it failed: no space left",
		"":       "the factory did not merge the move, since the backup before it failed: the job part-guard, which backs up and restores a part's data, did not answer within 75 minutes. Read its log in the namespace part-guard",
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
	if got := r.back(id, landed, "the chain is red"); got.Why != "The restore of the part's data failed: no space left" || got.PR != 0 || !got.ByHand {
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

// The guard's own words say on the card what became of the data. A part that
// stores nothing gets none back, and the guard holds nothing for it, so a revert that
// does not merge leaves the choice to keep the new version. Over restored data that is
// no choice.
func TestTheCardSaysOfTheDataWhatTheGuardSaid(t *testing.T) {
	for name, tc := range map[string]struct {
		why    string
		state  map[string]string // "id" stands for the card
		noKeep bool
	}{
		"nothing was restored": {why: "litellm stores nothing, so nothing was restored and Flux runs on: the revert of the merge brings the old version back"},
		"the data is restored": {why: "litellm runs its old version on the data of the backup, and Flux is held until main holds the old version",
			state: map[string]string{"held": "id", "touched": "id", "restored": "id"}, noKeep: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, id, landed := partLanded(t, followFluxRed, provenData)
			r.maps.answer = func(all map[string]map[string]string) {
				ask := all["factory/part-move"]
				state := map[string]string{"id": id, "deadline": ask["deadline"], "phase": "restored", "why": tc.why}
				for k := range tc.state {
					if ask["phase"] == "restore" || k == "restored" { // reverted lets Flux go on
						state[k] = id
					}
				}
				all["part-guard/state"] = state
			}
			gate := r.f.Seeded[policy.SecretGate]
			delete(r.f.Seeded, policy.SecretGate)
			if got := r.back(id, landed, "the chain is red"); !strings.HasPrefix(got.Why, "The revert did not merge: ") || got.NoKeep != tc.noKeep {
				t.Fatalf("returned = %+v, want the revert to wait and no keep %v", got, tc.noKeep)
			}
			r.f.Seeded[policy.SecretGate] = gate
			got := r.back(id, landed, "the chain is red")
			steps := r.steps(id)
			if got.Said != "The factory put 1.102.4 back" || !r.pull(got.PR).Merged || !slices.Contains(steps, tc.why+".") {
				t.Fatalf("returned = %+v with the steps %q, want the revert merged and the guard's words", got, steps)
			}
			for _, s := range steps {
				if strings.Contains(s, "restored") && s != tc.why+"." {
					t.Errorf("the step %q speaks of a restore, and the guard said %q", s, tc.why)
				}
			}
		})
	}
}

// The guard ignores an ask that is a day old, so a return writes a new one once
// the deadline of the old one passed with no answer. One that still runs is waited
// for as it is.
func TestAReturnAsksAgainWhenItsOldAskGotNoAnswer(t *testing.T) {
	// the bubble's clock starts at 2000-01-01
	for deadline, want := range map[string][]string{"1999-12-30T00:00:00Z": {"restore", "reverted"}, "2000-01-01T00:30:00Z": {"reverted"}} {
		r, id, landed := partLanded(t, followFluxRed, provenData)
		r.maps.writes = nil
		r.maps.put("factory/part-move", map[string]string{"id": id, "part": "litellm", "phase": "restore", "deadline": deadline})
		var first time.Time
		r.maps.read = func(all map[string]map[string]string) {
			if first.IsZero() {
				first = time.Now()
			}
			ask := all["factory/part-move"]
			if by, err := time.Parse(time.RFC3339, ask["deadline"]); err == nil && ask["phase"] == "restore" && time.Now().Before(by.Add(24*time.Hour)) && time.Since(first) >= 5*time.Minute {
				all["part-guard/state"] = map[string]string{"id": id, "deadline": ask["deadline"], "phase": "restored"}
			}
		}
		if got := r.back(id, landed, "the chain is red"); got.Why != "" || !slices.Equal(r.maps.writes, want) {
			t.Errorf("an ask until %s: returned = %+v with phases %v, want %v", deadline, got, r.maps.writes, want)
		}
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

// scriptGuard is guard.sh as far as a move that is over reads it. It runs every
// 2 minutes, one step per run: a restore suspends Flux (held) and stops the part
// (touched) before the old data is back (restored). reverted, or ended without a
// restore, takes touched back first (let_go). Flux reads main in the run after,
// and held goes only once Flux applied that main. ended over restored data is
// refused.
type scriptGuard struct {
	state map[string]string
	next  time.Time
	stuck bool // Flux never applies main
	never bool // no run starts
	runs  int
}

func (g *scriptGuard) read(all map[string]map[string]string) {
	if g.never {
		return
	}
	if g.next.IsZero() {
		g.next = time.Now()
	}
	for !time.Now().Before(g.next) {
		g.next = g.next.Add(2 * time.Minute)
		g.runs++
		g.run(all["factory/part-move"])
	}
	all["part-guard/state"] = maps.Clone(g.state)
}

func (g *scriptGuard) run(ask map[string]string) {
	s := g.state
	reply := func(phase, why string) {
		s["id"], s["deadline"], s["answered"], s["phase"], s["why"] = ask["id"], ask["deadline"], ask["phase"], phase, why
	}
	answered := s["id"] == ask["id"] && s["deadline"] == ask["deadline"] && s["answered"] == ask["phase"]
	switch {
	case s["let_go"] == "yes" && s["held"] != "":
		if s["fetch"] == "" {
			s["fetch"] = "asked"
		} else if !g.stuck {
			s["held"], s["let_go"], s["fetch"] = "", "", ""
		}
	case answered:
	case ask["phase"] == "backup":
		reply("backed-up", "")
	case ask["phase"] == "restore" && s["restored"] != ask["id"]:
		s["held"], s["touched"], s["restored"], s["let_go"] = ask["id"], ask["id"], ask["id"], ""
		reply("restored", "")
	case (ask["phase"] == "ended" || ask["phase"] == "reverted") && s["held"] != "":
		if s["restored"] != s["held"] && (ask["phase"] == "reverted" || s["swapping"] == s["held"]) {
			reply("failed", "ask for the restore again")
			return
		}
		if s["restored"] == s["held"] && ask["phase"] == "ended" {
			reply("failed", "say reverted once main holds the old version of litellm")
			return
		}
		s["let_go"], s["touched"] = "yes", ""
	}
}

func (r *followRig) guardScript(state map[string]string) *scriptGuard {
	if state == nil {
		state = map[string]string{}
	}
	g := &scriptGuard{state: state}
	r.maps.put("part-guard/state", maps.Clone(state))
	r.maps.read = g.read
	return g
}

// A restored Forgejo is green from before the move, so nothing but the guard
// says when Flux runs again: its mark touched goes first, and held only once Flux
// applied main. The return waits for both. When Flux applies nothing, or the
// guard does not run, a human is asked, and Keep is no answer.
func TestTheReturnOfARestoredForgejoWaitsUntilFluxRuns(t *testing.T) {
	const why = "Main holds 1.102.4 again, but Flux is stopped: the job part-guard does not let Flux go on. Read its log in the namespace part-guard"
	for name, tc := range map[string]struct {
		stuck, dies bool
		why         string
	}{
		"Flux applies main":            {},
		"Flux never applies main":      {stuck: true, why: why},
		"the guard runs no more after": {dies: true, why: why},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind(), provenData)
			r.statuses(followFluxRed, nil)
			c, _ := r.open("litellm")
			before := r.fj.Branch(followRepo, "main")
			r.report(before, followFluxGreen...)
			landed := r.land(c)
			r.fj.SetBranch(followRepo, "main", before)
			g := r.guardScript(nil)
			g.stuck = tc.stuck
			r.maps.answer = func(all map[string]map[string]string) {
				g.never = tc.dies && all["factory/part-move"]["phase"] == "reverted"
			}
			if got := r.back(c.ID, landed, "Forgejo does not answer"); got.Why != tc.why || !got.Took || got.NoKeep != (tc.why != "") {
				t.Fatalf("returned = %+v, want why %q", got, tc.why)
			}
			if tc.why == "" && g.state["held"] != "" {
				t.Fatalf("the return ended while Flux is suspended: %v", g.state)
			}
		})
	}
}

// Every end of a data move asks the guard whether it let the move go, and the
// card does not end before. The data of before the move is back: no end but the
// return fits it, and the ask stays as it is.
func TestNoCardOfADataMoveEndsOverASuspendedFlux(t *testing.T) {
	const holds = "the job part-guard does not let Flux go on. Read its log in the namespace part-guard. Flux is stopped, so no change of the platform reaches the cluster"
	const unread = "the factory cannot read the state of the job part-guard (not found), so it does not know whether Flux runs. Check that job in the namespace part-guard"
	for name, tc := range map[string]struct {
		ask    string
		state  map[string]string // "id" stands for the card
		stuck  bool
		gone   bool // the guard has no state
		end    taskflow.PartEnded
		phase  string // of the ask after it
		within time.Duration
	}{
		"nothing was restored":         {ask: "merge", phase: "ended"},
		"the revert is not merged yet": {ask: "restore", state: map[string]string{"held": "id", "touched": "id", "restored": "id"}, end: taskflow.PartEnded{Why: holds, NoKeep: true, ByHand: true}, phase: "restore"},
		"the old data took its place":  {ask: "restore", state: map[string]string{"held": "id", "touched": "id", "swapped": "id"}, end: taskflow.PartEnded{Why: holds, NoKeep: true, ByHand: true}, phase: "restore"},
		"the old data is half in place": {ask: "restore", state: map[string]string{"held": "id", "touched": "id", "swapping": "id", "id": "id", "deadline": "2000-01-01T01:00:00Z", "answered": "restore", "phase": "failed"}, end: taskflow.PartEnded{NoKeep: true, ByHand: true,
			Why: "part-guard cannot let Flux go on: ask for the restore again. Flux is stopped, so no change of the platform reaches the cluster"}, phase: "ended", within: 4 * time.Minute},
		"main holds the old version":    {ask: "reverted", state: map[string]string{"held": "id", "touched": "id", "restored": "id"}, phase: "reverted", within: 8 * time.Minute},
		"Flux applies nothing":          {ask: "reverted", state: map[string]string{"held": "id", "touched": "id", "restored": "id"}, stuck: true, end: taskflow.PartEnded{Why: holds, NoKeep: true, ByHand: true}, phase: "reverted", within: 41 * time.Minute},
		"the restore touched no data":   {ask: "restore", state: map[string]string{"held": "id", "touched": "id", "id": "id", "deadline": "2000-01-01T01:00:00Z", "answered": "restore", "phase": "failed"}, phase: "ended", within: 8 * time.Minute},
		"a human said ended by hand":    {ask: "ended", state: map[string]string{"held": "id", "touched": "id", "restored": "id"}, end: taskflow.PartEnded{Why: holds, NoKeep: true, ByHand: true}, phase: "ended"},
		"the guard holds another move":  {ask: "merge", state: map[string]string{"held": "t-other", "touched": "t-other", "restored": "t-other"}, phase: "ended"},
		"nobody can read the guard":     {ask: "merge", gone: true, end: taskflow.PartEnded{Why: unread}, phase: "ended", within: 41 * time.Minute},
		"the ask is another card's now": {ask: "", phase: ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind(), provenData)
			c, _ := r.open("litellm")
			state := map[string]string{}
			for k, v := range tc.state {
				state[k] = strings.ReplaceAll(v, "id", c.ID)
			}
			r.guardScript(state).stuck = tc.stuck
			start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) // a bubble's clock starts here
			ask := map[string]string{"id": c.ID, "phase": tc.ask, "deadline": start.Add(time.Hour).Format(time.RFC3339)}
			if tc.ask == "" {
				ask = map[string]string{"id": "t-other", "phase": "restore"}
			}
			r.maps.put("factory/part-move", ask)
			var last time.Duration
			read := r.maps.read
			r.maps.read = func(all map[string]map[string]string) {
				read(all)
				if last = time.Since(start); tc.gone {
					delete(all, "part-guard/state")
				}
			}
			if got := must[taskflow.PartEnded](t)(step[taskflow.PartEnded](t, r, taskflow.ActivityPartEnd, c.ID)); got != tc.end {
				t.Errorf("end = %+v, want %+v", got, tc.end)
			}
			if got := r.maps.data["factory/part-move"]["phase"]; tc.phase != "" && got != tc.phase || tc.phase == "" && got != "restore" {
				t.Errorf("the ask is %q, want %q", got, tc.phase)
			}
			if last > tc.within {
				t.Errorf("the end took %s, want %s at most", last, tc.within)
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
	r.maps.put("factory/part-move", map[string]string{"id": id, "phase": "merge"})
	r.maps.put("part-guard/state", map[string]string{"touched": id, "held": id})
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
// cluster it would test is the restored one, so the move stays failed, and for the
// cause that the first judgment gave, with its word on the next try.
func TestAJudgmentAfterARestoreFails(t *testing.T) {
	const want = "the factory took this move back already, and its run started again"
	for _, phase := range []string{"restore", "reverted"} {
		r, id, landed := partLanded(t, followFluxGreen, provenData)
		r.maps.put("factory/part-move", map[string]string{"id": id, "phase": phase})
		if why := r.judge(id, landed); why != want {
			t.Errorf("phase %s: why = %q, want %q", phase, why, want)
		}
	}
	for _, nodes := range []bool{false, true} {
		r, id, landed := partLanded(t, followFluxGreen, func(parts []policy.Part) { parts[0].NodeJob = nodes })
		first := taskflow.PartFault{Why: "the alert “Job failed” of namespace platform fired after the merge", Again: nodes}
		must[taskflow.PartReturned](t)(step[taskflow.PartReturned](t, r, taskflow.ActivityPartReturn, id, landed, first))
		if got := must[taskflow.PartFault](t)(step[taskflow.PartFault](t, r, taskflow.ActivityPartJudge, id, landed)); got != first {
			t.Errorf("nodes %v, a recorded return: %+v, want the first cause %+v", nodes, got, first)
		}
	}
	// another card's phase says nothing about this one
	r, id, landed := partLanded(t, followFluxGreen, provenData)
	r.maps.put("factory/part-move", map[string]string{"id": "t-other", "phase": "restore"})
	if why := r.judge(id, landed); why != "" {
		t.Errorf("another card's restore: why = %q, want none", why)
	}
}

// The job node-update writes failed_talos before it drains and restarts the node
// on its way back, so the wait after a failed move ends only once the job rests
// for 5 minutes. A job that is idle while main names the new version may start the
// next node any time later, unless it is through with that version. The wait ends
// 6 hours after the merge, whenever it began. Idle counts only once the job has read
// the version that main names, since it tells of an older one before that. Main
// itself is asked for that version, since a return that broke off knows it not.
func TestTheWaitForTheNodesEndsOnceTheirJobRests(t *testing.T) {
	type span struct {
		until time.Duration
		state map[string]string
	}
	const failed, seen, old, v = "failed_litellm", "seen_litellm", "1.102.4", "1.108.17"
	at := func(phase string, more ...string) map[string]string {
		s := map[string]string{"phase": phase, "node": "sf-2", seen: old}
		for i := 0; i < len(more); i += 2 {
			s[more[i]] = more[i+1]
		}
		return s
	}
	const goes = ". The pause ends now, so a restart can end sessions and checks. Read the job's log in the namespace node-update and remove the cause"
	for name, tc := range map[string]struct {
		spans []span // the last one stays
		new   bool   // main names the new version still
		ago   time.Duration
		end   time.Duration
		why   string
	}{
		"the pin is back and the job idle": {spans: []span{{0, at("idle")}}, end: 5 * time.Minute},
		"the pin is back, not read yet":    {spans: []span{{2 * time.Minute, at("idle", seen, v, failed, v)}, {0, at("idle", failed, v)}}, end: 7 * time.Minute},
		"the job never reads the pin":      {spans: []span{{0, at("idle", seen, v)}}, end: 6 * time.Hour, why: "6 hours after the merge, the job node-update has not read the version that main names" + goes},
		"a node still goes back":           {spans: []span{{40 * time.Minute, at("waiting", failed, v)}, {0, at("idle", failed, v)}}, end: 45 * time.Minute},
		"through with it at once":          {spans: []span{{0, at("idle", seen, v, failed, v)}}, new: true, end: 5 * time.Minute},
		"idle between two nodes":           {spans: []span{{3 * time.Hour, at("idle", seen, v)}, {4 * time.Hour, at("booting", seen, v)}, {0, at("idle", seen, v, failed, v)}}, new: true, end: 4*time.Hour + 5*time.Minute},
		"the job stopped by itself":        {spans: []span{{0, at("idle", seen, v, "stopped", "cordoned:sf-2")}}, new: true, end: 5 * time.Minute},
		"a node that never settles":        {spans: []span{{0, at("settling")}}, ago: 2 * time.Hour, end: 4 * time.Hour, why: "6 hours after the merge, the job node-update still works on sf-2 (settling)" + goes},
		"the job is idle and goes on":      {spans: []span{{0, at("idle", seen, v)}}, new: true, end: 6 * time.Hour, why: "Main still names the new version 6 hours after the merge, so the job node-update may move the next node. The pause ends now. Merge the revert to stop the job"},
		"the 6 hours are over":             {spans: []span{{0, at("settling")}}, ago: 7 * time.Hour, why: "6 hours after the merge, the job node-update still works on sf-2 (settling)" + goes},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].NodeJob = true })
			c, _ := r.open("litellm")
			if tc.new {
				r.fj.Commit(followRepo, "main", "the move", map[string]string{followLitellm: followLitellmAt(v, "1")})
			}
			start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) // the bubble's
			var last time.Duration
			r.maps.read = func(all map[string]map[string]string) {
				last = time.Since(start)
				i := slices.IndexFunc(tc.spans, func(s span) bool { return s.until == 0 || last < s.until })
				all["node-update/state"] = tc.spans[i].state
			}
			idled := must[taskflow.PartIdled](t)(step[taskflow.PartIdled](t, r, taskflow.ActivityPartIdle, c.ID, start.Add(-tc.ago)))
			if idled.Why != tc.why {
				t.Errorf("why = %q, want %q", idled.Why, tc.why)
			}
			if last < tc.end || last > tc.end+2*factoryd.RollPoll {
				t.Errorf("the wait ended after %s, want %s", last, tc.end)
			}
		})
	}
}

// The end of a pause is an act of its own. It holds nothing back after that, and
// what it held back until then stays known.
func TestAPauseThatEndedIsStillKnown(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].NodeJob = true })
	c, _ := r.open("litellm")
	began := time.Now().Add(-time.Hour)
	if _, err := r.pg.StartPause(t.Context(), c.ID, "the nodes", began); err != nil {
		t.Fatal(err)
	}
	for range 2 { // a second attempt keeps the first one's time
		must[struct{}](t)(step[struct{}](t, r, taskflow.ActivityPartUnpause, c.ID))
	}
	if p, err := r.pg.Pause(t.Context()); err != nil || p.CardID != "" {
		t.Fatalf("pause %+v, %v; want none", p, err)
	}
	// the pause of a later move leaves the earlier one known
	if err := r.pg.InsertTask(t.Context(), kernel.Task{ID: "t-later", Kind: "agent", Track: "direct", Status: "in-review", Source: kernel.SourcePart, Repository: "sf/later", IssueNumber: 77}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.StartPause(t.Context(), "t-later", "Forgejo", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for want, at := range map[bool]time.Time{true: began.Add(time.Minute), false: time.Now().Add(time.Minute)} {
		if held, err := r.pg.PauseHeld(t.Context(), "sf/other", at, at); err != nil || held != want {
			t.Errorf("held at %s: %v, %v; want %v", at, held, err, want)
		}
	}
	if held, err := r.pg.PauseHeld(t.Context(), followRepo, began, time.Now()); err != nil || held {
		t.Errorf("the move's own repository was held: %v, %v", held, err)
	}
	if held, err := r.pg.PauseHeld(t.Context(), "sf/later", began, time.Now().Add(2*time.Hour)); err != nil || !held {
		t.Errorf("the later move's repository under the earlier pause: %v, %v; want it held", held, err)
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
// pause with the card's end. So does one whose Flux is slow or whose state nobody
// can read: the card's end waits for it. An attempt taken up after the ask ended reads the
// same answer.
func TestAMoveJudgedGoodGoesBackOnceTheGuardBeganToRestore(t *testing.T) {
	for name, state := range map[string]map[string]string{"this move": {"touched": "id"}, "nothing": {}, "another move": {"touched": "t-other"}, "nothing, and Flux is slow": {"held": "id"}, "nobody knows what": nil} {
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
			r.maps.read = func(all map[string]map[string]string) {
				delete(all, "part-guard/state")
				if state != nil {
					all["part-guard/state"] = map[string]string{"touched": strings.Replace(state["touched"], "id", id, 1), "held": strings.Replace(state["held"], "id", id, 1)}
				}
			}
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
			r.maps.read, r.maps.answer = nil, guard(map[string]string{"restore": "restored"})
			if got := r.back(id, landed, first.Why); got.Said != "The factory put 1.102.4 back" || !r.pull(got.PR).Merged || !slices.Equal(r.maps.writes, []string{"ended", "restore", "reverted"}) {
				t.Fatalf("returned = %+v with phases %v, want the restore and the revert", got, r.maps.writes)
			}
		})
	}
}

// A dropped version of a part gets its second try once another part's move is
// done, on a card of its own: two parts that dropped the same day share none.
// The nodes' job starts nothing for a version it marked as failed, so such a part
// waits for that mark to go.
func TestAPartGetsOneMoreTryAfterAnotherPartMoved(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].NodeJob = true })
	r.mustRun("cron")
	first, cache := r.card("litellm"), r.card("cache")
	drop := func(id string) {
		t.Helper()
		if err := r.runner.BumpDrop(t.Context(), id, true); err != nil {
			t.Fatal(err)
		}
		r.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, id)
	}
	drop(first.ID)
	drop(cache.ID)
	if res := r.mustRun("cron"); res.Outcome != "no change" || len(r.cards()) != 2 {
		t.Fatalf("two drops of a day: %+v with %d cards, want no joint card", res, len(r.cards()))
	}

	r.exec(`DELETE FROM bump_drops WHERE grp = 'cache'`)
	if err := r.runner.Timeline.WriteRow(t.Context(), cache.ID, kernel.EventPartStep, kernel.FactoryDecider, kernel.ViaFactoryd,
		map[string]any{"step": kernel.PartMerged + "abc.", "merged_at": time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	r.exec(`UPDATE tasks SET status = 'merged' WHERE id = $1`, cache.ID)
	seconds := func() (n int) {
		t.Helper()
		r.mustRun("cron")
		for _, c := range r.cards() {
			if strings.Contains(c.Objective, "This is the second try of this version. The first try failed: its card closed before it opened a pull request. "+
				"After that, another part moved: cache 3@000000000000 → 3@888888888888. So the same version can pass now.") {
				n++
			}
		}
		return n
	}
	if n := seconds(); n != 0 {
		t.Fatalf("%d second tries while the other part's move is under test, want none", n)
	}
	r.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, cache.ID)
	r.maps.put("node-update/state", map[string]string{"failed_litellm": "1.108.17"})
	if n := seconds(); n != 0 {
		t.Fatalf("%d second tries while the job refuses the version, want none", n)
	}
	r.maps.put("node-update/state", map[string]string{})
	if n := seconds(); n != 1 || r.card("litellm").ID == first.ID || r.card("litellm").Source != kernel.SourcePart {
		t.Fatalf("%d second tries after the other part moved, want one", n)
	}
	drop(r.card("litellm").ID)
	if n := seconds(); n != 1 {
		t.Errorf("%d second tries after the second failure, want the one", n)
	}
}
