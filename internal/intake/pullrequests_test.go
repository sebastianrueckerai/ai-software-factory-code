package intake_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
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

// eventsClosedSilently closes issue or pull request n with no close on its
// timeline.
func eventsClosedSilently(r *rig, n int64) {
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() { is.State = "closed" })
}

// eventsState is issue or pull request n's state and comments' bodies.
func eventsState(r *rig, n int64) (state string, comments []string) {
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() {
		state = is.State
		for _, c := range is.Comments {
			comments = append(comments, c.Body)
		}
	})
	return state, comments
}

// eventsPRCard is human card id of a factory pull request: waiting on a
// human, linked to a pull request from a factory/schema-* head on the
// bot's fork (no task id) and to its own issue. It answers both numbers.
func eventsPRCard(t *testing.T, r *rig, id string) (pr, issue int64) {
	t.Helper()
	pr = eventsPull(t, r, "factory/schema-"+id)
	issue = r.fj.AddIssue(codeRepo, r.fj.BotUser, "Copy the schema", "the human merges it").Number
	eventsCard(t, r, kernel.Task{ID: id, Kind: "human", Status: "waiting-human", Source: factoryd.SourceSchemaCopy, PRNumber: pr, IssueNumber: issue})
	return pr, issue
}

// eventsEnded checks card id ended final once for reason, settled by one
// row of kind by actor via via, its issue closed with one comment, and no
// workflow signalled.
func eventsEnded(t *testing.T, r *rig, id string, issue int64, final, reason, kind, actor, via string) {
	t.Helper()
	if got := eventsTask(t, r, id).Status; got != final {
		t.Fatalf("%s: status %q, want %q", id, got, final)
	}
	ended := eventsRows(t, r, id, factoryd.EventTaskEnded)
	if len(ended) != 1 || ended[0].Detail["state"] != final || ended[0].Detail["reason"] != reason {
		t.Fatalf("%s: task_ended %+v, want one %s naming %q", id, ended, final, reason)
	}
	var settled []kernel.Event
	for _, e := range eventsRows(t, r, id, "") {
		if e.Kind == factoryd.EventQuestionAnswered || e.Kind == factoryd.EventQuestionWithdrawn {
			settled = append(settled, e)
		}
	}
	if len(settled) != 1 || settled[0].Kind != kind || settled[0].Actor != actor || settled[0].Via != via {
		t.Fatalf("%s: settling rows %+v, want one %s by %s via %s", id, settled, kind, actor, via)
	}
	if state, comments := eventsState(r, issue); state != "closed" || len(comments) != 1 || len(eventsSignals(r)) != 0 {
		t.Fatalf("%s: issue #%d %s with comments %q, signals %q; want it closed with one comment and nothing signalled", id, issue, state, comments, eventsSignals(r))
	}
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
	if a := approval("t1", factoryd.ApprovalMerge); a.Status != "denied" || a.DecidedBy != factoryd.FactoryDecider ||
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
	if rows := eventsRows(t, r, "t1", factoryd.EventPullRequestMerged); len(rows) != 1 || rows[0].Detail["head"] != "h-5" || rows[0].Detail["by"] != writer {
		t.Fatalf("rows %+v, want sebastian's pull_request_merged at head h-5", rows)
	}
}

// A human card linked to a pull request ends with it: a merge done, a
// close without a merge closed, each naming the person, with one
// task_ended, one answer and factoryd's close of the issue. A redelivery
// changes nothing, nor does another pull request of the card's head.
func TestAPullRequestEndsItsHumanCard(t *testing.T) {
	r := newRig(t, "events")
	for _, tc := range []struct {
		id     string
		merged bool
		final  string
		reason string
	}{
		{"t-merged", true, "done", "pull request #%d merged by sebastian"},
		{"t-closed", false, "closed", "pull request #%d closed without a merge by sebastian"},
	} {
		pr, issue := eventsPRCard(t, r, tc.id)
		reason := fmt.Sprintf(tc.reason, pr)
		body := eventsClosedPull(pr, eventsFork, "factory/schema-"+tc.id, writer, tc.merged)
		eventsDeliver(t, r, "pull_request", body)
		eventsDeliver(t, r, "pull_request", body)
		eventsEnded(t, r, tc.id, issue, tc.final, reason, factoryd.EventQuestionAnswered, writer, factoryd.ViaWebhook)
		if a := eventsRows(t, r, tc.id, factoryd.EventQuestionAnswered); a[0].Detail["answer"] != reason {
			t.Fatalf("%s: answer %+v, want %q", tc.id, a[0].Detail, reason)
		}
	}
	pr, issue := eventsPRCard(t, r, "t-pr")
	eventsDeliver(t, r, "pull_request", eventsClosedPull(pr+100, eventsFork, "factory/t-pr", writer, true))
	if state, _ := eventsState(r, issue); eventsTask(t, r, "t-pr").Status != "waiting-human" || len(eventsRows(t, r, "t-pr", "")) != 0 || state != "open" {
		t.Fatalf("pull request #%d is not the card's #%d: status %q, rows %+v, issue %s; want nothing", pr+100, pr,
			eventsTask(t, r, "t-pr").Status, eventsRows(t, r, "t-pr", ""), state)
	}
}

// When factoryd fails to close the card's issue, the card keeps waiting;
// the bot's recorded close of the issue ends nothing, since the pull
// request ends the card; the heal pass ends it later with one answer row
// and one comment.
func TestAFailedIssueCloseOfAPullRequestsCardHeals(t *testing.T) {
	r := newRig(t, "events")
	pr, issue := eventsPRCard(t, r, "t-pr")
	eventsMerged(r, pr, writer)
	r.fj.FailTimes(fmt.Sprintf("PATCH /api/v1/repos/%s/issues/%d", codeRepo, issue), 1, http.StatusBadGateway, "")
	if rr := r.post("pull_request", eventsClosedPull(pr, eventsFork, "factory/schema-t-pr", writer, true)); rr.Code != http.StatusInternalServerError {
		t.Fatalf("the failed close: status %d, want 500", rr.Code)
	}
	if got, rows := eventsTask(t, r, "t-pr").Status, eventsRows(t, r, "t-pr", ""); got != "waiting-human" || len(rows) != 0 {
		t.Fatalf("after the failed close: status %q, rows %+v; want the card waiting, nothing recorded", got, rows)
	}
	eventsDeliver(t, r, "issues", eventsIssueClosed(issue, r.fj.BotUser))
	if got := eventsTask(t, r, "t-pr").Status; got != "waiting-human" {
		t.Fatalf("after the bot's close of #%d: status %q, want waiting-human", issue, got)
	}
	if err := r.in.Resync(context.Background(), eventsTask(t, r, "t-pr")); err != nil {
		t.Fatal(err)
	}
	eventsEnded(t, r, "t-pr", issue, "done", fmt.Sprintf("pull request #%d merged by sebastian", pr), factoryd.EventQuestionAnswered, writer, factoryd.ViaFactoryd)
}

// The card's explanatory comment is posted when it is missing, not only by
// the call that recorded factoryd's close: a post Forgejo fails is posted
// on the redelivery, once, and the card ends.
func TestAFailedCommentOfAPullRequestsCardIsPostedAgain(t *testing.T) {
	r := newRig(t, "events")
	pr, issue := eventsPRCard(t, r, "t-pr")
	r.fj.FailTimes(fmt.Sprintf("POST /api/v1/repos/%s/issues/%d/comments", codeRepo, issue), 1, http.StatusBadGateway, "")
	body := eventsClosedPull(pr, eventsFork, "factory/schema-t-pr", writer, true)
	if rr := r.post("pull_request", body); rr.Code != http.StatusInternalServerError {
		t.Fatalf("the failed comment: status %d, want 500", rr.Code)
	}
	if got := eventsTask(t, r, "t-pr").Status; got != "waiting-human" {
		t.Fatalf("after the failed comment: status %q, want the card waiting", got)
	}
	if state, comments := eventsState(r, issue); state != "open" || len(comments) != 0 {
		t.Fatalf("after the failed comment: issue #%d %s with %q, want it open with none", issue, state, comments)
	}
	eventsDeliver(t, r, "pull_request", body)
	reason := fmt.Sprintf("pull request #%d merged by sebastian", pr)
	eventsEnded(t, r, "t-pr", issue, "done", reason, factoryd.EventQuestionAnswered, writer, factoryd.ViaWebhook)
	if _, comments := eventsState(r, issue); !slices.Equal(comments, []string{fmt.Sprintf("Pull request #%d merged by sebastian. This card ends with it.", pr)}) {
		t.Fatalf("comments %q, want the one", comments)
	}
}

// The heal pass ends a pull request's human card whose closing webhook was
// lost: a merge credited to its merger and a close to its closer, read
// from the timeline; the bot's close withdraws the ask, naming the case it
// ends. An open pull request keeps waiting. An unreadable one falls to the
// card's issue.
func TestTheHealPassEndsAPullRequestsHumanCard(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	resync := func(id string) {
		t.Helper()
		if err := r.in.Resync(ctx, eventsTask(t, r, id)); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}

	pr, issue := eventsPRCard(t, r, "t-merged")
	eventsMerged(r, pr, writer)
	resync("t-merged")
	eventsEnded(t, r, "t-merged", issue, "done", fmt.Sprintf("pull request #%d merged by sebastian", pr), factoryd.EventQuestionAnswered, writer, factoryd.ViaFactoryd)

	pr, issue = eventsPRCard(t, r, "t-closed")
	r.fj.Close(codeRepo, pr, writer)
	resync("t-closed")
	eventsEnded(t, r, "t-closed", issue, "closed", fmt.Sprintf("pull request #%d closed without a merge by sebastian", pr), factoryd.EventQuestionAnswered, writer, factoryd.ViaFactoryd)

	pr, issue = eventsPRCard(t, r, "t-bot")
	ask, _, err := r.pg.OpenCase(ctx, factoryd.Case{TaskID: "t-bot", Repository: codeRepo, Kind: factoryd.CaseHumanCard, StateKey: "merge the copy", Problem: "Merge the schema copy"})
	if err != nil {
		t.Fatal(err)
	}
	r.fj.Close(codeRepo, pr, r.fj.BotUser)
	resync("t-bot")
	reason := fmt.Sprintf("the factory closed pull request #%d: the heal pass found it closed by the factory", pr)
	eventsEnded(t, r, "t-bot", issue, "closed", reason, factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider, factoryd.ViaFactoryd)
	if w := eventsRows(t, r, "t-bot", factoryd.EventQuestionWithdrawn); w[0].Detail["case_id"] != float64(ask.ID) ||
		w[0].Detail["case_kind"] != "human_card" || w[0].Detail["reason"] != reason {
		t.Fatalf("question_withdrawn %+v, want one naming case %d human_card for %q", w[0].Detail, ask.ID, reason)
	}

	_, issue = eventsPRCard(t, r, "t-open")
	resync("t-open")
	if state, _ := eventsState(r, issue); eventsTask(t, r, "t-open").Status != "waiting-human" || len(eventsRows(t, r, "t-open", "")) != 0 || state != "open" {
		t.Fatalf("an open pull request: status %q, rows %+v, issue %s; want nothing", eventsTask(t, r, "t-open").Status, eventsRows(t, r, "t-open", ""), state)
	}

	pr, issue = eventsPRCard(t, r, "t-unread")
	r.fj.Fail(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d", codeRepo, pr), http.StatusBadGateway, "")
	r.fj.Close(codeRepo, issue, writer)
	resync("t-unread")
	if got := eventsTask(t, r, "t-unread").Status; got != "done" {
		t.Fatalf("pull request unread, issue closed by sebastian: status %q, want done", got)
	}
}

// The heal pass reads a closed pull request as a human's close only when a
// human closed it: the factory's own close is no decision, so a bump card
// stays in its loop. A human's close ends the card, and so does a close
// whose timeline names no closer; a second pass adds nothing.
func TestTheHealPassSkipsTheFactorysOwnCloseOfAPullRequest(t *testing.T) {
	r := newRig(t, "events")
	for _, tc := range []struct {
		id, closer string
		want       []string
	}{
		{"t-bot", r.fj.BotUser, nil},
		{"t-human", writer, []string{"pull_request_closed"}},
		{"t-none", "", []string{"pull_request_closed"}},
	} {
		pr := eventsPull(t, r, "factory/"+tc.id)
		issue := r.fj.AddIssue(codeRepo, writer, "Bump", "bump it").Number
		eventsCard(t, r, kernel.Task{ID: tc.id, Status: "in-review", IssueNumber: issue, PRNumber: pr})
		if tc.closer == "" {
			eventsClosedSilently(r, pr)
		} else {
			r.fj.Close(codeRepo, pr, tc.closer)
		}
		for range 2 {
			if err := r.in.Resync(context.Background(), eventsTask(t, r, tc.id)); err != nil {
				t.Fatalf("%s: %v", tc.id, err)
			}
		}
		var kinds []string
		for _, e := range eventsRecorded(t, r, tc.id) {
			kinds = append(kinds, e.Kind)
		}
		signals := slices.DeleteFunc(eventsSignals(r), func(s string) bool { return !strings.HasPrefix(s, tc.id+" ") })
		if !slices.Equal(kinds, tc.want) || len(signals) != len(tc.want) {
			t.Errorf("%s closed by %q: intake events %q, signals %q; want %q", tc.id, tc.closer, kinds, signals, tc.want)
		}
	}
}
