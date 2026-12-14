package roll_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

func rtRevert(t *testing.T, w *rtWorld, pr int64, why string) (factoryd.RollReverted, error) {
	t.Helper()
	var got factoryd.RollReverted
	err := rtActivity(t, w.rtRunnerOf("", nil, nil), factoryd.ActivityRevertRoll, &got, "t-roll", pr, why)
	return got, err
}

// A roll's merged pull request is taken back by a pull request of the bot
// that is approved and merged: main loses the roll's files again.
func TestRevertRollMergesTheRevert(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"rolled.txt": "x\n"})
	if _, ok := w.f.File(rtCode, "main", "rolled.txt"); !ok {
		t.Fatal("the roll did not land")
	}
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
	again, err := rtRevert(t, w, pr, "the gateway did not answer")
	if err != nil || again.PR != got.PR {
		t.Fatalf("a second revert = %+v, %v; want the same pull request %d", again, err, got.PR)
	}
}

// A roll that main moved on from cannot be taken back cleanly: the answer
// names the conflict and opens nothing.
func TestRevertRollNamesAConflict(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	pr := w.rtMergedPull("roll one", map[string]string{"shared.txt": "rolled\n"})
	w.rtMergedPull("later", map[string]string{"shared.txt": "changed after\n"})
	got, err := rtRevert(t, w, pr, "why")
	if err != nil {
		t.Fatal(err)
	}
	if got.PR != 0 || !strings.Contains(got.Why, "conflicts with main, which moved on since the merge") {
		t.Fatalf("revert = %+v", got)
	}
}

// A pull request that never merged has no merge to revert.
func TestRevertRollOfAnUnmergedPullRequest(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-roll", kernel.SourceRoll, "running")
	w.f.Commit(rtCode, "b-open", "open", map[string]string{"o.txt": "x\n"})
	is := w.f.AddPull(rtCode, "", "b-open", "main", w.f.BotUser, "open")
	got, err := rtRevert(t, w, is.Number, "why")
	if err != nil {
		t.Fatal(err)
	}
	if got.PR != 0 || !strings.Contains(got.Why, "is not merged, so there is no merge to revert") {
		t.Fatalf("revert = %+v", got)
	}
}
