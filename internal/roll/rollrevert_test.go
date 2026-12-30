package roll_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// rtMergedPull lands files on main as a merged pull request of the bot and
// answers its number.
func (w *rtWorld) rtMergedPull(title string, files map[string]string) int64 {
	w.t.Helper()
	branch := "b-" + strings.ReplaceAll(strings.ToLower(title), " ", "-")
	w.f.Commit(rtCode, branch, title, files)
	is := w.f.AddPull(rtCode, "", branch, "main", w.f.BotUser, title)
	if err := w.fj.MergePullRequestAsBot(context.Background(), "sf", "ai-software-factory-code", is.Number, w.f.Branch(rtCode, branch), forge.Attribution{}, title); err != nil {
		w.t.Fatal(err)
	}
	return is.Number
}

func rtRevert(t *testing.T, w *rtWorld, pr int64, why string) (cases.RollReverted, error) {
	t.Helper()
	var got cases.RollReverted
	err := rtActivity(t, w.rtRunnerOf("", nil, nil), stepnames.ActivityRevertRoll, &got, "t-roll", pr, why)
	return got, err
}

// rtProtectMain gives the code repository's main the protection it has
// live: factory-merge alone merges, after one approval, which factory-gate
// may give.
func (w *rtWorld) rtProtectMain() {
	w.t.Helper()
	for user, token := range map[string]string{gateresults.MergeUser: "merge-tok", factoryd.GateUser: "gate-tok"} {
		w.f.AddUser(user, "pw")
		w.f.AddToken(token, user)
		w.f.Grant(rtCode, user, "write")
	}
	w.fj.Seeded[policy.SecretMerge], w.fj.Seeded[policy.SecretGate] = "merge-tok", "gate-tok"
	repo := w.f.Repo(rtCode)
	w.f.Edit(func() {
		repo.Protections["main"] = map[string]any{"enable_merge_whitelist": true, "merge_whitelist_usernames": []any{gateresults.MergeUser},
			"enable_approvals_whitelist": true, "approvals_whitelist_username": []any{factoryd.GateUser}, "required_approvals": float64(1), "dismiss_stale_approvals": true}
	})
}

// A roll's merged pull request is taken back by a pull request of the bot
// that factory-gate approves and factory-merge merges, as main's protection
// lets no other account merge: main loses the roll's files again.
func TestRevertRollMergesTheRevert(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"rolled.txt": "x\n"})
	if _, ok := w.f.File(rtCode, "main", "rolled.txt"); !ok {
		t.Fatal("the roll did not land")
	}
	w.rtProtectMain()
	got, err := rtRevert(t, w, pr, "the gateway did not answer")
	if err != nil {
		t.Fatal(err)
	}
	if got.PR == 0 || got.PR == pr || got.Why != "" {
		t.Fatalf("revert = %+v, want a merged pull request of its own", got)
	}
	if _, ok := w.f.File(rtCode, "main", "rolled.txt"); ok {
		t.Fatal("main still holds the roll's file")
	}
	state, err := w.fj.PullRequestState(context.Background(), "sf", "ai-software-factory-code", got.PR)
	if err != nil || !state.Merged || state.Title != "Revert the roll of pull request #"+strconv.FormatInt(pr, 10) {
		t.Fatalf("revert pull request = %+v, %v", state, err)
	}
	if by := w.f.Issue(rtCode, got.PR).Pull.MergedBy; by != gateresults.MergeUser {
		t.Fatalf("the revert merged as %s, want %s", by, gateresults.MergeUser)
	}
	again, err := rtRevert(t, w, pr, "the gateway did not answer")
	if err != nil || again.PR != got.PR {
		t.Fatalf("a second revert = %+v, %v; want the same pull request %d", again, err, got.PR)
	}
}

// A human's keep closes the revert's open pull request with a note and cancels
// its checks; a
// revert merged meanwhile is not kept, and the answer says why.
func TestKeepRollClosesTheRevert(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	w.f.Commit(rtCode, "revert", "revert", map[string]string{"reverted.txt": "y\n"})
	open := w.f.AddPull(rtCode, "", "revert", "main", w.f.BotUser, "Revert the roll of pull request #1")
	checks := w.checksOf(open.Number, w.f.Branch(rtCode, "revert"))
	var why string
	if err := rtActivity(t, w.rtRunnerOf("", nil, nil), stepnames.ActivityKeepRoll, &why, "t-roll", open.Number); err != nil || why != "" {
		t.Fatalf("KeepRoll = %q, %v; want the roll kept", why, err)
	}
	if st := w.f.Issue(rtCode, open.Number).State; st != "closed" {
		t.Fatalf("the revert's pull request is %s, want closed", st)
	}
	if checks.Status != "cancelled" {
		t.Errorf("the closed revert's run is %s, want cancelled", checks.Status)
	}
	merged := w.rtMergedPull("revert two", map[string]string{"two.txt": "z\n"})
	want := "pull request #" + strconv.FormatInt(merged, 10) + " merged meanwhile, so main pins the previous images again: Merge the revert waits for them to run"
	if err := rtActivity(t, w.rtRunnerOf("", nil, nil), stepnames.ActivityKeepRoll, &why, "t-roll", merged); err != nil || why != want {
		t.Fatalf("KeepRoll of a merged revert = %q, %v; want %q", why, err, want)
	}
}

// A revert whose first landing could not be approved is approved, at its
// second, on the head that landing pushed: main dismisses an approval of
// an older head, so the revert merges.
func TestASecondLandingOfARevertApprovesTheHeadItPushed(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"rolled.txt": "x\n"})
	w.rtProtectMain()
	gate := w.fj.Seeded[policy.SecretGate]
	delete(w.fj.Seeded, policy.SecretGate)
	first, err := rtRevert(t, w, pr, "the gateway did not answer")
	if err != nil || first.PR == 0 || first.Why == "" {
		t.Fatalf("the first landing = %+v, %v; want its pull request open with no gate token", first, err)
	}
	w.fj.Seeded[policy.SecretGate] = gate
	// git stamps a commit to the second: the second landing's revert is a
	// new commit
	time.Sleep(1100 * time.Millisecond)
	again, err := rtRevert(t, w, pr, "the gateway did not answer")
	if err != nil || again.PR != first.PR || again.Why != "" {
		t.Fatalf("the second landing = %+v, %v; want pull request %d merged", again, err, first.PR)
	}
}

// A Forgejo that goes away at the gate's approval of the revert fails the
// attempt, which asks no human, and the next attempt merges the same revert.
func TestARevertWhoseApprovalFindsForgejoAwayLandsAtTheNextAttempt(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"rolled.txt": "x\n"})
	w.rtProtectMain()
	w.f.FailTimes("POST /api/v1/repos/"+rtCode+"/pulls/{n}/reviews", 1, http.StatusBadGateway, `{"message":"down"}`)
	if got, err := rtRevert(t, w, pr, "the gateway did not answer"); err == nil {
		t.Fatalf("the attempt without Forgejo = %+v, want an error to try again on", got)
	}
	// git stamps a commit to the second, and the next attempt pushes a new one
	time.Sleep(1100 * time.Millisecond)
	if got, err := rtRevert(t, w, pr, "the gateway did not answer"); err != nil || got.Why != "" || got.PR == 0 {
		t.Fatalf("the next attempt = %+v, %v; want the revert merged", got, err)
	}
}
