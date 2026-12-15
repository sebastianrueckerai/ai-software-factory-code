package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// tellRig is the chat's rig with a fourth card of the code project: #15
// t-g in review at its approval gate, holding pending merge request 6 of
// pull request #12. It answers the rig, its gateway and the number of
// event rows it starts with.
func tellRig(t *testing.T) (*rig, *chatGateway, int) {
	t.Helper()
	r, _, g := newChatRig(t)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{ID: "t-g", Kind: "agent", Status: "in-review",
		Gate: factoryd.GateApproval, Track: policy.TrackDirect, Process: "maintenance", Repository: "sf/code", IssueNumber: 15,
		PRNumber: 12, Objective: "Cache the board."}})
	r.tasks.mu.Unlock()
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{ID: "t-x", Kind: "agent", Status: "done",
		Repository: "sf/code", IssueNumber: 9, Objective: "Done work."}})
	r.tasks.mu.Unlock()
	r.approvals.mu.Lock()
	r.approvals.rows = append(r.approvals.rows, factoryd.ApprovalRequest{ID: 6, Kind: factoryd.ApprovalMerge, TaskID: "t-g",
		Project: "sf/code", PRNumber: 12, Status: "pending", Spec: json.RawMessage(`{"head_sha":"c0ffee1","risk_class":"low"}`)})
	r.approvals.mu.Unlock()
	return r, g, r.events.count()
}

// toldRun runs tool tell_card on in as the rig's member, outside a chat
// turn, and answers what the agent would read: the result, or the refusal
// in the words the chat gives it.
func toldRun(t *testing.T, r *rig, in toolInput) string {
	t.Helper()
	out, status, msg := toldRefused(t, r, in)
	if status != 0 {
		return "Refused: " + msg
	}
	return out
}

// toldRefused runs tool tell_card on in as the rig's member and answers
// its result with status 0, or its refusal's status and sentence.
func toldRefused(t *testing.T, r *rig, in toolInput) (string, int, string) {
	t.Helper()
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	tool, ok := r.c.chatTool("tell_card")
	if !ok {
		t.Fatal("the chat offers no tool tell_card")
	}
	out, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat},
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}}, in)
	var no *refusal
	if errors.As(err, &no) {
		return "", no.status, no.msg
	}
	if err != nil {
		t.Fatalf("tell_card %+v: %v", in, err)
	}
	return out, 0, ""
}

// A tell at a running card goes to its session as a steer does: the
// member's message on factoryd's path, one card_steered row via chat.
func TestTellCardRunning(t *testing.T) {
	r, _, before := tellRig(t)
	var steered []string
	r.c.cfg.Steer = func(_ context.Context, taskID, user, text string) error {
		steered = append(steered, taskID+" "+user+": "+text)
		return nil
	}
	got := toldRun(t, r, toolInput{TaskID: "t-r", Text: "Rebase on main first."})
	equal(t, "the answer", got, `Told #11 (its session reads the message): The session of #11 has your message.`)
	equal(t, "steered", steered, []string{"t-r sebastian: Rebase on main first."})
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-r", IssueNumber: 11, Kind: kernel.EventCardSteered,
			Detail: map[string]any{"text": "Rebase on main first."}})
}

// A tell at a card in review with a pending merge request denies that
// request with request_changes: the member's REQUEST_CHANGES review on
// its pull request, the request denied, one merge_denied row via chat.
func TestTellCardApprovalGate(t *testing.T) {
	r, _, before := tellRig(t)
	got := toldRun(t, r, toolInput{TaskID: "t-g", Text: "Drop the committed binary."})
	equal(t, "the answer", got, `Told #15 (the text denies its merge request, changes requested): Denied pull request #12 (request changes).`)
	if len(r.fg.reviews) != 1 || r.fg.reviews[0]["event"] != "REQUEST_CHANGES" || r.fg.reviews[0]["body"] != "Drop the committed binary." ||
		r.fg.reviews[0]["commit_id"] != "c0ffee1" {
		t.Fatalf("reviews = %+v, want one REQUEST_CHANGES at c0ffee1 with the text", r.fg.reviews)
	}
	if q := r.approvals.get(6); q.Status != "denied" || !strings.HasPrefix(q.DecisionNote, "changes requested: ") {
		t.Fatalf("approval request 6 = %+v, want it denied with the change request", q)
	}
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-g", IssueNumber: 15, Kind: kernel.EventMergeDenied,
			Detail: map[string]any{"pr": int64(12), "action": "request_changes"}})
}

// A tell at a factory pull request card's approval gate refuses: no agent
// reads it, and a change request there closes the card (roadmap 264), so
// the refusal names the actions that fit and nothing is decided.
func TestTellCardFactoryApprovalGate(t *testing.T) {
	r, _, _ := tellRig(t)
	r.approvals.rows[len(r.approvals.rows)-1].Spec = json.RawMessage(`{"head_sha":"c0ffee1","risk_class":"low","factory":true,"red_checks":true}`)
	got := toldRun(t, r, toolInput{TaskID: "t-g", Text: "Drop the committed binary."})
	equal(t, "the answer", got, "Refused: Card #15 waits at its approval gate on a pull request the factory opened, where no agent reads a message: "+
		"`approve_merge` merges it on green checks, `rerun_checks` runs red ones again, `deny_merge` closes it with your words.")
	if q := r.approvals.get(6); q.Status != "pending" || len(r.fg.reviews) != 0 {
		t.Fatalf("approval request 6 = %+v, reviews %+v: want it pending and no review", q, r.fg.reviews)
	}
}

// deny_merge's action defaults to request_changes: a call without one
// proposes and asks for changes as the tell at the approval gate does.
func TestDenyMergeDefaultsToRequestChanges(t *testing.T) {
	r, g, before := tellRig(t)
	stored := `{"task_id":"t-g","request":6,"note":"Drop the committed binary.","action":"request_changes"}`
	proposed, done, _ := proposeAndDo(t, r, g, "deny_merge", `{"task_id":"t-g","note":"Drop the committed binary."}`)
	equal(t, "proposal", proposed, []string{`proposal {"arguments":` + stored +
		`,"description":"Deny a merge, #15 t-g \"Cache the board.\", action request_changes, note Drop the committed binary.","expires":"EXPIRES","id":"TOKEN","tool":"deny_merge"}`,
		`done {}`})
	equal(t, "Do it", done, ran("deny_merge", stored, "Denied pull request #12 (request changes)."))
	if len(r.fg.reviews) != 1 || r.fg.reviews[0]["event"] != "REQUEST_CHANGES" {
		t.Fatalf("reviews = %+v, want one REQUEST_CHANGES", r.fg.reviews)
	}
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-g", IssueNumber: 15, Kind: kernel.EventMergeDenied,
			Detail: map[string]any{"pr": int64(12), "action": "request_changes"}})
}

// A tell at a card waiting on a human with no pending request is the
// answer: Act's continue on its case, the human's comment on its issue,
// one question_answered row via chat.
func TestTellCardWaitingHuman(t *testing.T) {
	r, _, before := tellRig(t)
	got := toldRun(t, r, toolInput{TaskID: "t-e", Text: "a shard"})
	equal(t, "the answer", got, `Told #13 (the text answers the question it waits on): Case 1 took continue.`)
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/13/comments"]; got != "a shard" {
		t.Fatalf("the comment = %q, want the text", got)
	}
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-e", IssueNumber: 13, Kind: kernel.EventQuestionAnswered,
			Detail: map[string]any{"action": factoryd.ActContinue, "answer": "a shard", "case_id": int64(1), "comment": int64(1)}})
}
