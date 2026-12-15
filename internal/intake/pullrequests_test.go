package intake_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// eventsClosedPull is Forgejo's payload of pull request n, whose head is
// ref on headRepo, closed by sender, merged or not; a merge carries the
// merge commit m-<n>, the head h-<n>.
func eventsClosedPull(n int64, headRepo, ref, sender string, merged bool) map[string]any {
	pr := map[string]any{"number": n, "merged": merged, "head": map[string]any{"ref": ref, "sha": fmt.Sprintf("h-%d", n),
		"repo": map[string]string{"full_name": headRepo}}}
	if merged {
		pr["merge_commit_sha"] = fmt.Sprintf("m-%d", n)
	}
	return map[string]any{"action": "closed", "pull_request": pr, "repository": map[string]any{"full_name": codeRepo},
		"sender": map[string]string{"login": sender}}
}

// eventsIssueClosed is Forgejo's payload of issue n closed by sender.
func eventsIssueClosed(n int64, sender string) map[string]any {
	return map[string]any{"action": "closed", "issue": map[string]any{"number": n, "user": map[string]string{"login": writer}},
		"repository": map[string]any{"full_name": codeRepo}, "sender": map[string]string{"login": sender}}
}

// eventsMerged marks pull request n of the code repository merged by by.
func eventsMerged(r *rig, n int64, by string) {
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() {
		is.State, is.Pull.Merged, is.Pull.MergedBy = "closed", true, by
	})
}

// A synchronize of the card's pull request withdraws its open merge
// approval at once, denied by factoryd as superseded by the new head, and
// signals nothing. Another approval kind, another card's approval, a
// second push and a head that names no card change nothing.
func TestASynchronizeWithdrawsTheMergeApproval(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review"})
	eventsCard(t, r, kernel.Task{ID: "t2", Status: "in-review"})
	for _, a := range []factoryd.ApprovalRequest{{TaskID: "t1", Kind: factoryd.ApprovalMerge}, {TaskID: "t1", Kind: factoryd.ApprovalResource}, {TaskID: "t2", Kind: factoryd.ApprovalMerge}} {
		a.Status, a.Project, a.PRNumber, a.Reason = "pending", codeRepo, 5, "merge"
		if _, err := r.pg.OpenApproval(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	approval := func(id, kind string) factoryd.ApprovalRequest {
		a, ok, err := r.pg.NewestApproval(ctx, id, kind)
		if err != nil || !ok {
			t.Fatalf("approval %s %s: %v, %v", id, kind, ok, err)
		}
		return a
	}
	head := "c2deadbeefc2deadbeefc2deadbeefc2deadbe"
	sync := func(ref string) map[string]any {
		return map[string]any{"action": "synchronized",
			"pull_request": map[string]any{"number": 5, "head": map[string]any{"ref": ref, "sha": head, "repo": map[string]string{"full_name": eventsFork}}},
			"repository":   map[string]any{"full_name": codeRepo}, "sender": map[string]string{"login": writer}}
	}
	eventsDeliver(t, r, "pull_request_sync", sync("factory/t1"))
	if a := approval("t1", factoryd.ApprovalMerge); a.Status != "denied" || a.DecidedBy != kernel.FactoryDecider ||
		a.DecisionNote != "withdrawn: superseded by head c2deadbe; the checks run on c2deadbe, and a green head gets a new request" {
		t.Fatalf("merge approval of t1 %+v, want denied by factoryd as superseded by the new head", a)
	}
	if a, b := approval("t1", factoryd.ApprovalResource), approval("t2", factoryd.ApprovalMerge); a.Status != "pending" || b.Status != "pending" {
		t.Fatalf("only t1's merge approval was withdrawn: %+v %+v", a, b)
	}
	eventsDeliver(t, r, "pull_request_sync", sync("factory/t1"))
	eventsDeliver(t, r, "pull_request_sync", sync("feature/x"))
	if a := approval("t2", factoryd.ApprovalMerge); a.Status != "pending" || a.DecisionNote != "" {
		t.Fatalf("merge approval of t2 %+v, want pending and untouched", a)
	}
	if got := eventsSignals(r); len(got) != 0 {
		t.Fatalf("signals %q, want none: the withdrawal alone", got)
	}
}

// Only a head on the bot's fork is the card's pull request: the same
// branch on the repository itself or on a stranger's fork is not, and the
// bot's own close is no signal. A human's merge records the merge commit
// and the head it merged at.
func TestAMergedPullRequestSignalsItsCard(t *testing.T) {
	r := newRig(t, "events")
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review"})
	for _, p := range []map[string]any{
		eventsClosedPull(5, eventsFork, "factory/t1", writer, true),
		eventsClosedPull(5, eventsFork, "factory/t1", writer, false),
		eventsClosedPull(5, eventsFork, "feature/x", writer, true),
		eventsClosedPull(5, codeRepo, "factory/t1", writer, true),
		eventsClosedPull(5, "stranger/ai-software-factory-code", "factory/t1", writer, true),
		eventsClosedPull(5, eventsFork, "factory/t1", r.fj.BotUser, false),
	} {
		eventsDeliver(t, r, "pull_request", p)
	}
	if got := eventsSignals(r); !slices.Equal(got, []string{"t1 pr_merged sebastian #5: ", "t1 pr_closed sebastian #5: "}) {
		t.Fatalf("signals %q, want pr_merged and pr_closed for the factory pull request only", got)
	}
	if got := eventsTask(t, r, "t1").MergeCommit; got != "m-5" {
		t.Fatalf("merge commit %q, want m-5 from the merged webhook", got)
	}
	if rows := eventsRows(t, r, "t1", kernel.EventPullRequestMerged); len(rows) != 1 || rows[0].Detail["head"] != "h-5" || rows[0].Detail["by"] != writer {
		t.Fatalf("rows %+v, want sebastian's pull_request_merged at head h-5", rows)
	}
}
