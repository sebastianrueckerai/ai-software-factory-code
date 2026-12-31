package roll_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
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
	first := w.rtUnapprovedRevert(pr)
	// git stamps a commit to the second: the second landing's revert is a
	// new commit
	time.Sleep(1100 * time.Millisecond)
	again, err := rtRevert(t, w, pr, "the gateway did not answer")
	if err != nil || again.PR != first || again.Why != "" {
		t.Fatalf("the second landing = %+v, %v; want pull request %d merged", again, err, first)
	}
}

// Forgejo copies a push to the fork into the repository a moment later and
// answers a review of the new head with 500 until then. A new push would start
// that again, so the same head is approved until Forgejo takes it, in one
// attempt, which beats meanwhile. The waits between five tries are 1, 2, 4 and
// 8 seconds, and a beat comes every 10.
func TestARevertIsApprovedAtTheHeadItPushedOnceForgejoHasIt(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"rolled.txt": "x\n"})
	w.rtProtectMain()
	first := w.rtUnapprovedRevert(pr)
	// git stamps a commit to the second: the second landing's revert is a
	// new commit
	time.Sleep(1100 * time.Millisecond)
	w.f.FailTimes("POST /api/v1/repos/"+rtCode+"/pulls/{n}/reviews", 4, http.StatusInternalServerError, `{"message":"bad object"}`)
	w.f.Reset()
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestActivityEnvironment()
	var beats atomic.Int32
	env.SetOnActivityHeartbeatListener(func(*activity.Info, converter.EncodedValues) { beats.Add(1) })
	var got cases.RollReverted
	err := rtActivityIn(env, w.rtRunnerOf("", nil, nil), stepnames.ActivityRevertRoll, &got, "t-roll", pr, "the gateway did not answer")
	if err != nil || got.PR != first || got.Why != "" {
		t.Fatalf("the landing = %+v, %v; want pull request %d merged", got, err, first)
	}
	var heads []string
	for _, r := range w.f.Requests() {
		if r.Method == http.MethodPost && strings.HasSuffix(r.Path, "/reviews") {
			var review struct {
				CommitID string `json:"commit_id"`
			}
			if err := json.Unmarshal(r.Body, &review); err != nil {
				t.Fatal(err)
			}
			heads = append(heads, review.CommitID)
		}
	}
	if len(heads) != 5 || len(slices.Compact(heads)) != 1 {
		t.Fatalf("reviews at the heads %v, want one head five times", heads)
	}
	if beats.Load() == 0 {
		t.Fatal("the revert did not beat")
	}
}

// rtUnapprovedRevert is the open pull request of a revert of pr that no gate
// token could approve.
func (w *rtWorld) rtUnapprovedRevert(pr int64) int64 {
	w.t.Helper()
	gate := w.fj.Seeded[policy.SecretGate]
	delete(w.fj.Seeded, policy.SecretGate)
	got, err := rtRevert(w.t, w, pr, "the gateway did not answer")
	w.fj.Seeded[policy.SecretGate] = gate
	if err != nil || got.PR == 0 || got.Why == "" {
		w.t.Fatalf("the first landing = %+v, %v; want its pull request open with no gate token", got, err)
	}
	return got.PR
}

// A revert that broke off names no pull request, so Keep the change finds the
// one it opened: the pull request closes and its branch goes. A second keep
// finds nothing left to do.
func TestKeepRollClosesTheRevertOfALandingThatBrokeOff(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"rolled.txt": "x\n"})
	if _, err := w.store.DB().ExecContext(t.Context(), `UPDATE tasks SET pr_number = $1 WHERE id = 't-roll'`, pr); err != nil {
		t.Fatal(err)
	}
	w.rtProtectMain()
	revert := w.rtUnapprovedRevert(pr)
	pull := w.f.Issue(rtCode, revert).Pull
	if w.f.Branch(pull.HeadRepo, pull.Head) == "" {
		t.Fatalf("the revert has no branch %s on %s", pull.Head, pull.HeadRepo)
	}
	for range 2 {
		var why string
		if err := rtActivity(t, w.rtRunnerOf("", nil, nil), stepnames.ActivityKeepRoll, &why, "t-roll", int64(0)); err != nil || why != "" {
			t.Fatalf("KeepRoll = %q, %v; want the roll kept", why, err)
		}
		if st := w.f.Issue(rtCode, revert).State; st != "closed" {
			t.Fatalf("the revert's pull request is %s, want closed", st)
		}
		if sha := w.f.Branch(pull.HeadRepo, pull.Head); sha != "" {
			t.Fatalf("the revert's branch still stands at %s", sha)
		}
	}
	if _, ok := w.f.File(rtCode, "main", "rolled.txt"); !ok {
		t.Fatal("main lost the roll's file, which a human kept")
	}
}

// The return of a part's move that broke off after it opened its revert names no
// pull request either, and Keep the change closes that one the same way.
func TestKeepClosesTheRevertOfAPartsMoveThatBrokeOff(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-part", kernel.SourcePart, "running")
	pr := w.rtMergedPull("part one", map[string]string{"part.txt": "x\n"})
	if _, err := w.store.DB().ExecContext(t.Context(), `UPDATE tasks SET pr_number = $1 WHERE id = 't-part'`, pr); err != nil {
		t.Fatal(err)
	}
	w.rtProtectMain()
	delete(w.fj.Seeded, policy.SecretGate) // so the revert stays open
	merge := w.f.Issue(rtCode, pr).Pull.MergeCommit
	opened, why, err := factoryd.LandRevert(t.Context(), w.fj, w.fj, w.store, kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"}, merge,
		"factory/part-return-"+textutil.ShortSHA(merge), "Return the part", "b", "routine", func(int64) {})
	if err != nil || opened.Number == 0 || why == "" {
		t.Fatalf("LandRevert = %+v, %q, %v; want its pull request open", opened, why, err)
	}
	pull := w.f.Issue(rtCode, opened.Number).Pull
	if err := rtActivity(t, w.rtRunnerOf("", nil, nil), stepnames.ActivityKeepRoll, &why, "t-part", int64(0)); err != nil || why != "" {
		t.Fatalf("KeepRoll = %q, %v; want the move kept", why, err)
	}
	if st, sha := w.f.Issue(rtCode, opened.Number).State, w.f.Branch(pull.HeadRepo, pull.Head); st != "closed" || sha != "" {
		t.Fatalf("the revert's pull request is %s and its branch at %q, want it closed and the branch gone", st, sha)
	}
}

// A Forgejo restored from before the merge knows no pull request of the
// change, so it holds no revert to close.
func TestKeepAfterAForgejoRestoredFromBeforeTheMergeIsThrough(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-part", kernel.SourcePart, "running")
	if _, err := w.store.DB().ExecContext(t.Context(), `UPDATE tasks SET pr_number = 999 WHERE id = 't-part'`); err != nil {
		t.Fatal(err)
	}
	var why string
	if err := rtActivity(t, w.rtRunnerOf("", nil, nil), stepnames.ActivityKeepRoll, &why, "t-part", int64(0)); err != nil || why != "" {
		t.Fatalf("KeepRoll = %q, %v; want the move kept", why, err)
	}
}

// Keep the change of a roll whose revert opened no pull request is through.
func TestKeepRollWithoutARevertIsThrough(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"rolled.txt": "x\n"})
	if _, err := w.store.DB().ExecContext(t.Context(), `UPDATE tasks SET pr_number = $1 WHERE id = 't-roll'`, pr); err != nil {
		t.Fatal(err)
	}
	var why string
	if err := rtActivity(t, w.rtRunnerOf("", nil, nil), stepnames.ActivityKeepRoll, &why, "t-roll", int64(0)); err != nil || why != "" {
		t.Fatalf("KeepRoll = %q, %v; want the roll kept", why, err)
	}
}
