package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// tellRig is the chat's rig with a fourth card of the code project: #15
// t-g in review at its approval gate, holding pending merge request 6 of
// pull request #12. It answers the rig, its gateway and the number of
// event rows it starts with.
func tellRig(t *testing.T) (*rig, *chatGateway, int) {
	t.Helper()
	r, _, g := newChatRig(t)
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-g", Kind: "agent", Status: "in-review",
		Gate: gateresults.GateApproval, Track: policy.TrackDirect, Process: "maintenance", Repository: "sf/code", IssueNumber: 15,
		PRNumber: 12, Objective: "Cache the board."}})
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-x", Kind: "agent", Status: "done",
		Repository: "sf/code", IssueNumber: 9, Objective: "Done work."}})
	r.request(t, kernel.ApprovalRequest{ID: 6, Kind: kernel.ApprovalMerge, TaskID: "t-g",
		Project: "sf/code", PRNumber: 12, Status: "pending", Spec: json.RawMessage(`{"head_sha":"c0ffee1","risk_class":"low"}`)})
	return r, g, r.events.count()
}

// toldRun runs tool tell_card on in as the rig's human, outside a chat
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

// toldRefused runs tool tell_card on in as the rig's human and answers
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
// human's message on factoryd's path, one card_steered row via chat.
func TestTellCardRunning(t *testing.T) {
	r, _, before := tellRig(t)
	var steered []string
	r.c.cfg.Steer = func(_ context.Context, taskID, user, text string) error {
		steered = append(steered, taskID+" "+user+": "+text)
		return nil
	}
	got := toldRun(t, r, toolInput{TaskID: "t-r", Text: "Rebase on main first."})
	equal(t, "the answer", got, `Told #11 (its running or next session reads the message): The session of #11 has your message.`)
	equal(t, "steered", steered, []string{"t-r sebastian: Rebase on main first."})
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-r", IssueNumber: 11, Kind: kernel.EventCardSteered,
			Detail: map[string]any{"text": "Rebase on main first."}})
}

// A tell at a running card none of whose sessions runs is kept for its next one: a work card's
// as a message its next session's brief carries, a plan's on its issue, which its next planner
// session reads. A card that ran no session refuses it, naming why. The bound is one message's,
// past what an agent split into four parts.
func TestTellCardBetweenSessions(t *testing.T) {
	r, _, before := tellRig(t)
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-pr", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec",
		Repository: "sf/code", IssueNumber: 40, Objective: "Plan the board."}})
	r.c.cfg.Steer = func(context.Context, string, string, string) error { return sessionfacts.ErrNoLiveSession }
	var kept []string
	keep := error(nil)
	r.c.cfg.KeepMessage = func(_ context.Context, taskID, user, text string) error {
		if keep == nil {
			kept = append(kept, taskID+" "+user+": "+text)
		}
		return keep
	}
	long := strings.Repeat("Restore the filed brief. ", 700)
	got := toldRun(t, r, toolInput{TaskID: "t-r", Text: long})
	equal(t, "the work card's answer", got, `Told #11 (its running or next session reads the message): No session of #11 runs now: its next one reads your message first.`)
	equal(t, "kept", kept, []string{"t-r sebastian: " + strings.TrimSpace(long)})

	got = toldRun(t, r, toolInput{TaskID: "t-pr", Text: "Revision 3's brief of #15 reads as follows."})
	equal(t, "the plan's answer", got, `Told #40 (its running or next session reads the message): No planner session of plan #40 runs now: its next one reads your message, posted on its issue.`)
	equal(t, "the plan's comment", r.fg.comments["/api/v1/repos/sf/code/issues/40/comments"], "Revision 3's brief of #15 reads as follows.")
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-r", IssueNumber: 11, Kind: kernel.EventCardSteered,
			Detail: map[string]any{"text": strings.TrimSpace(long), "next_session": true}},
		kernel.Event{Repository: "sf/code", TaskID: "t-pr", IssueNumber: 40, Kind: kernel.EventCardCommented,
			Detail: map[string]any{"comment": float64(1)}})

	// the agent's message to a plan between sessions is a change request: below full auto it is
	// the human's, at full auto the agent's, posted and recorded as factory-chat
	agentTold := func(level string) string {
		_, s := r.loggedIn(t)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
		tool, _ := r.c.chatTool("tell_card")
		out, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat, decider: "agent", level: level},
			p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}}, toolInput{TaskID: "t-pr", Text: "Split the API card."})
		if err != nil {
			return "Refused: " + err.Error()
		}
		return out
	}
	equal(t, "the agent's tell at autonomous", agentTold(policy.AutonomyAutonomous),
		"Refused: No planner session of plan #40 runs now, and a message between sessions reaches the next one as a change request, which below full auto is the human's: ask them with `ask`, its press bound to `tell_card`.")
	equal(t, "the agent's tell at full auto", agentTold(policy.AutonomyFullAuto),
		`Told #40 (its running or next session reads the message): No planner session of plan #40 runs now: its next one reads your message, posted on its issue.`)
	if rows := r.events.all(); rows[len(rows)-1].Actor != kernel.ChatUser || rows[len(rows)-1].Detail[kernel.TurnOf] != "sebastian" {
		t.Fatalf("the full auto tell's row = %+v, want the agent's on sebastian's turn", rows[len(rows)-1])
	}
	// the human's own message between sessions joins the plan's intent, the chat's words none
	_, s := r.loggedIn(t)
	if _, err := r.c.doSteer(t.Context(), actor{s: s, via: kernel.ViaButton}, "t-pr", "Keep revision 3 as filed."); err != nil {
		t.Fatal(err)
	}
	intent, err := r.pg.PlanIntent(t.Context(), "t-pr")
	if err != nil || len(intent) != 1 || intent[0].Kind != plans.IntentMessage || intent[0].Author != "sebastian" || intent[0].Text != "Keep revision 3 as filed." {
		t.Fatalf("the plan's intent = %+v, %v; want the human's message alone", intent, err)
	}

	keep = sessionfacts.ErrNoSessionYet
	got = toldRun(t, r, toolInput{TaskID: "t-r", Text: "Rebase first."})
	equal(t, "a card with no session yet", got, "Refused: Card #11 has run no session yet, so no session reads a message: its first one starts from its brief, so change the brief instead.")
	got = toldRun(t, r, toolInput{TaskID: "t-r", Text: strings.Repeat("x", 32<<10+1)})
	equal(t, "past the bound", got, "Refused: The message is 33 KiB, and a message holds 1 byte to 32 KiB.")
}
