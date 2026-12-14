package gates_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g8diff is the pull request's diff as its bytes, read the way a reader of
// the repository would.
func g8diff(t *testing.T, r *rig) string {
	t.Helper()
	req, _ := http.NewRequestWithContext(r.t.Context(), http.MethodGet, r.fj.URL+"/api/v1/repos/"+repoFull+"/pulls/"+fmt.Sprint(r.pr)+".diff", nil)
	req.SetBasicAuth(r.fj.BotUser, r.fj.BotPassword)
	b, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Body.Close() }()
	body, err := io.ReadAll(b.Body)
	if err != nil {
		t.Fatal(err)
	}
	if b.StatusCode != http.StatusOK {
		t.Fatalf("the pull request's diff = %d", b.StatusCode)
	}
	return string(body)
}

// g8seedReceipt seeds card t1's merged records directly: the task row, the
// timeline's steps, the gate_head fact, the approvals, the cases the human
// answered and the criteria verdict rows. Every receipt fact is derived
// from these records again in the tests.
func g8seedReceipt(t *testing.T, r *rig) {
	t.Helper()
	ctx := r.t.Context()
	r.card(func(tk *kernel.Task) { tk.RiskClass, tk.SpentEUR = "large", 3.5 })

	// the timeline's steps as the writer wrote them
	steps := []map[string]any{
		{"step": "gate_policy", "pr": r.pr, "commit": r.base, "class": "small", "outcome": "auto", "policy_version": 7, "merge_rule": "auto"},
		{"step": "gate_reproduction", "pr": r.pr, "commit": r.base, "skipped": "no reproduction command"},
		{"step": "gate_policy", "pr": r.pr, "commit": r.head, "class": "small", "outcome": "auto", "policy_version": 7, "merge_rule": "auto"},
		{"step": "gate_reproduction", "pr": r.pr, "commit": r.head, "command": "bash check", "exit": 0, "output": "ok\n", "base": r.base, "base_exit": 1},
		{"step": "model_review", "pr": r.pr, "commit": r.head, "model": "factory/big", "verdict": "approved", "summary": "a strict improvement"},
		{"step": "audit", "pr": r.pr, "commit": r.head, "model": "factory/big", "deployment": true, "verdict": "clear"},
	}
	var lines []string
	for _, e := range steps {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	if err := r.objects.Put(ctx, "sessions/"+r.task+"/timeline.jsonl", []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		t.Fatal(err)
	}

	// the rows the human's extend on case 3 drew: 2 starts and 30 minutes,
	// 1.50 EUR, and the spend limit raised to 7.50
	for _, e := range []kernel.Event{
		{Kind: kernel.EventCardExtended, Detail: map[string]any{"case_id": int64(3), "sessions": 2, "agent_time_s": 1800}},
		{Kind: kernel.EventCardFunded, Detail: map[string]any{"case_id": int64(3), "ceiling_eur": 7.5, "amount_eur": 0.0}},
		{Kind: kernel.EventCardFunded, Detail: map[string]any{"case_id": int64(3), "amount_eur": 1.5}},
		{Kind: kernel.EventCardExtended, Detail: map[string]any{"case_id": int64(1), "sessions": 1}},
	} {
		e.Repository, e.TaskID, e.Actor = repoFull, r.task, "sebastian"
		if _, err := r.pg.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	// the gates' reading of the head, with the policy version it read
	if _, err := r.pg.Record(ctx, metrics.GateHeadFact{Task: r.task, Head: r.head, Gate: factoryd.GateMerge, Decision: "approval",
		Bound: 600, PolicyVersion: 7, Files: 3, Insertions: 120, Deletions: 20}.Event(repoFull, 4)); err != nil {
		t.Fatal(err)
	}

	// the decisions: a person's approved merge request, the factory's own
	// superseded one, one request still pending
	id, err := r.pg.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalMerge, TaskID: r.task, Project: repoFull, PRNumber: r.pr})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pg.DecideApproval(ctx, id, factoryd.ApprovalMerge, "approved", "sebastian", "the strict improvement holds"); err != nil {
		t.Fatal(err)
	}
	id2, err := r.pg.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalMerge, TaskID: r.task, Project: repoFull, PRNumber: r.pr})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pg.DecideApproval(ctx, id2, factoryd.ApprovalMerge, "denied", kernel.FactoryDecider, "superseded by a newer request"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalMerge, TaskID: r.task, Project: repoFull, PRNumber: r.pr}); err != nil {
		t.Fatal(err)
	}

	// the cases: the chat's rung-2 answer, the approval's own case, the
	// human's rung-3 extend and one still at the human
	for _, c := range []struct {
		kind     factoryd.CaseKind
		res      *factoryd.CaseResolution
		draw     *factoryd.CaseDraw
		skipNote string
	}{
		{factoryd.CaseGateStop, &factoryd.CaseResolution{By: "sebastian", Rung: 2, Action: factoryd.ActContinue, Reason: "hold the run until the deploy lands"}, nil, ""},
		{factoryd.CaseMergeApproval, &factoryd.CaseResolution{By: "sebastian", Rung: 3, Action: "approve", Reason: "the strict improvement holds"}, nil, ""},
		{factoryd.CaseSessionCap, &factoryd.CaseResolution{By: "sebastian", Rung: 3, Action: factoryd.ActExtend, Reason: "the flaky checkout needs two more sessions",
			Args: map[string]any{"sessions": 2, "agent_time_s": 1800}},
			&factoryd.CaseDraw{Rung: 3, Extend: policy.Draw{Sessions: 2, AgentTime: 30 * time.Minute}, FundEUR: 1.5, PolicyCeiling: 7.5,
				Event: kernel.Event{Repository: repoFull, TaskID: r.task, Actor: "sebastian"}}, ""},
		{factoryd.CaseCheckinShare, nil, nil, "still open"},
	} {
		opened, _, err := r.pg.OpenCase(ctx, factoryd.Case{TaskID: r.task, Repository: repoFull, Kind: c.kind})
		if err != nil {
			t.Fatal(err)
		}
		if c.skipNote != "" {
			continue
		}
		if err := r.pg.ResolveCase(ctx, opened.ID, *c.res, c.draw, nil, nil); err != nil {
			t.Fatal(err)
		}
	}

	// the criteria verdict rows: the gate's, the judgement's and the
	// approver's
	for _, v := range []struct {
		source, by string
		rows       []factoryd.CriterionVerdict
	}{
		{factoryd.CriteriaSourceGate, kernel.FactoryDecider, []factoryd.CriterionVerdict{{Criterion: "all_green", Verdict: "met", Evidence: "blind: criterion all_green: suite ./... passed", Kind: factoryd.CriterionInvariant}}},
		{factoryd.CriteriaSourceJudgement, kernel.FactoryDecider, []factoryd.CriterionVerdict{{Criterion: "reads_calm", Verdict: "met", Evidence: "the page keeps its calm with 200 rows on it", Kind: factoryd.CriterionJudgement}}},
		{factoryd.CriteriaSourceApprover, "sebastian", []factoryd.CriterionVerdict{{Criterion: "pages_ok", Verdict: "met", Evidence: "opened both pages", Kind: factoryd.CriterionHuman}}},
	} {
		if err := r.pg.PutCriteriaVerdicts(ctx, r.task, v.source, v.by, v.rows); err != nil {
			t.Fatal(err)
		}
	}
}

// The same records build the same bytes twice, the document carries its
// version and reads back to what it was built from.

// A diff past the most factoryd reads leaves the receipt's diff hash
// empty; every other fact stands.

// The merge gate records the card's receipt on its merge, and posts it as
// exactly one pull request comment. A gate that runs its merge again, as a
// retry or on a human's merge found merged, writes nothing over the first
// receipt and posts nothing either.
func TestTheMergeGateRecordsTheReceiptOnceAndPostsOneComment(t *testing.T) {
	r := newRig(t, nil)
	g8seedReceipt(t, r)
	ctx := r.t.Context()

	// the merge waits for a green head
	r.fj.AddStatus(repoFull, r.head, "ci/go", "success")
	res, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
	if err != nil || !res.Merged {
		t.Fatalf("merge = %+v, %v", res, err)
	}
	rec, ok, err := r.pg.MergeReceipt(ctx, r.task)
	if err != nil || !ok {
		t.Fatalf("stored receipt = (%v, %v), want one", ok, err)
	}
	sum := sha256.Sum256([]byte(g8diff(t, r)))
	if rec.Version != factoryd.MergeReceiptVersion || rec.Facts.TaskID != r.task || rec.Facts.PR != r.pr ||
		rec.Facts.MergeCommit == "" || rec.Facts.DiffSHA256 != hex.EncodeToString(sum[:]) || rec.Facts.CostEUR != 3.5 {
		t.Fatalf("receipt = %+v, want the merge's facts, version %d", rec, factoryd.MergeReceiptVersion)
	}
	if n := len(r.comments()); n != 1 {
		t.Fatalf("comments = %d, want exactly the receipt's one", n)
	}
	marker := "<!-- factoryd receipt " + r.task + " -->"
	if body := r.comments()[0]; !strings.Contains(body, marker) || !strings.Contains(body, "Merge commit: "+rec.Facts.MergeCommit) {
		t.Fatalf("comment lacks the marker or the facts:\n%s", body)
	}

	// the gate runs again and finds its own merge: the first write stands
	if res, err = run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil)); err != nil || !res.Merged {
		t.Fatalf("rerun = %+v, %v", res, err)
	}
	again, _, err := r.pg.MergeReceipt(ctx, r.task)
	if err != nil {
		t.Fatal(err)
	}
	x1, _ := json.Marshal(rec)
	x2, _ := json.Marshal(again)
	if string(x1) != string(x2) {
		t.Fatalf("receipt after the rerun =\n%s\nwant\n%s", x2, x1)
	}
	if n := len(r.comments()); n != 1 {
		t.Fatalf("comments after the rerun = %d, want the one receipt comment untouched", n)
	}
}

// The run that finds the receipt already written posts nothing, whatever
// how often the record is asked again.
