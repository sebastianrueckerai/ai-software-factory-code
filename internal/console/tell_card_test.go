package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
