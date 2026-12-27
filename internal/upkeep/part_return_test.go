package upkeep_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func provenData(parts []policy.Part) {
	parts[0].Data, parts[0].Restore = policy.DataMinor, policy.RestoreProven
}

func (r *followRig) back(id, why string) taskflow.PartReturned {
	r.t.Helper()
	return must[taskflow.PartReturned](r.t)(step[taskflow.PartReturned](r.t, r, taskflow.ActivityPartReturn, id, why))
}

// A failed move is reverted on main by a pull request of the bot, and the
// cause goes into the drop. A second attempt makes no second revert.
func TestAFailedMoveIsRevertedOnMain(t *testing.T) {
	r, id, landed := partLanded(t, followFluxRed)
	const said = "The factory put 1.102.4 back"
	got := r.back(id, "the chain is red")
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
	if again := r.back(id, "the chain is red"); again.PR != got.PR {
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

// Nothing merged leaves nothing to return and no drop's cause.
func TestAMoveThatNeverMergedReturnsNothing(t *testing.T) {
	r := newFollowRig(t, followBehind(), provenData)
	c, _ := r.open("litellm")
	if got := r.back(c.ID, "the backup failed"); got.Said != "Nothing merged, so the cluster keeps 1.102.4" || got.PR != 0 {
		t.Fatalf("returned = %+v", got)
	}
	if !slices.Equal(r.maps.writes, []string{"ended"}) {
		t.Fatalf("phases %v, want the backup ended", r.maps.writes)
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
			r, id, _ := partLanded(t, followFluxRed)
			repo := r.fj.Repo(followRepo)
			r.fj.Edit(func() {
				repo.Protections["main"] = map[string]any{"enable_merge_whitelist": true, "merge_whitelist_usernames": []any{r.fj.BotUser},
					"required_approvals": tc.approvals, "dismiss_stale_approvals": true}
			})
			if !tc.gate {
				delete(r.f.Seeded, policy.SecretGate)
			}
			got := r.back(id, "the chain is red")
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
		"":       "the backup of the part's data failed: part-guard gave no answer within 1h0m0s",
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
	r, id, _ := partLanded(t, followFluxRed, provenData)
	r.maps.writes = nil
	r.maps.answer = guard(map[string]string{"restore": "failed"})
	if got := r.back(id, "the chain is red"); got.Why != "The restore of the part's data failed: no space left" || got.PR != 0 {
		t.Fatalf("returned = %+v, want the failed restore and no revert", got)
	}
	// a human's Merge the revert asks the guard again
	r.maps.answer = guard(map[string]string{"restore": "restored"})
	if got := r.back(id, "the chain is red"); got.Said != "The factory put 1.102.4 back" || !r.pull(got.PR).Merged {
		t.Fatalf("returned = %+v, want the move reverted", got)
	}
	// a third return comes past the restore, which would lose new data
	r.back(id, "the chain is red")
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
	r.land(c)
	r.fj.SetBranch(followRepo, "main", before)
	r.maps.answer = guard(map[string]string{"restore": "restored"})
	got := r.back(c.ID, "Forgejo does not answer")
	if got.PR != 0 || got.Said != "The factory put 1.102.4 back" {
		t.Fatalf("returned = %+v, want no revert", got)
	}
}

// A judgment that outlasts the guard's deadline fails: the guard restored
// the backup by then.
func TestALateVerdictOfADataMoveFails(t *testing.T) {
	r, id, landed := partLanded(t, followFluxGreen, provenData)
	landed.At = landed.At.Add(-3 * time.Hour)
	if why := r.judge(id, landed); !strings.HasPrefix(why, "the test took longer than 3 hours, so part-guard restores the backup") {
		t.Fatalf("why = %q", why)
	}
}
