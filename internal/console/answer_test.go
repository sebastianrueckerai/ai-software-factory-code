package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A choice of an escalation row answers its card as the board's buttons do, with no model
// turn. A second press hears the card is answered already, and a human-lane escalation
// closes with the choice.
func TestChatAnswerRow(t *testing.T) {
	r, chat, _ := newChatRig(t)
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-h", Kind: "human", Status: "waiting-human", Repository: "sf/code",
		IssueNumber: 14, Objective: "needs you: which store?"},
		Question: &cases.HumanQuestion{Ask: "Which store?", Choices: []cases.QuestionChoice{{Value: "say:Postgres", Label: "Postgres"}, {Value: "say:SQLite", Label: "SQLite"}}}})
	ck, s := r.loggedIn(t)
	ctx := t.Context()
	inbox, _ := chat.EnsureInbox(ctx, "sf/code", "sebastian")
	escalation := func(task, text string, choices ...string) string {
		t.Helper()
		id, err := chat.AddChatMessage(ctx, "sf/code", "sebastian", messenger.ChatMessage{Role: "assistant", Kind: messenger.MessageEscalation,
			Content: text, Choices: choices, TaskID: task, Conversation: inbox})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(id, 10)
	}
	answer := func(id, choice string) (int, string) {
		t.Helper()
		code, body, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {strconv.FormatInt(inbox, 10)}, "message": {id}, "choice": {choice}})
		return code, body[0]
	}
	said := func() []string {
		t.Helper()
		rows, _ := chat.ChatMessages(ctx, "sf/code", "sebastian", inbox, 50)
		var out []string
		for _, m := range rows {
			out = append(out, m.Role+" "+m.Kind+": "+m.Content)
		}
		return out
	}

	ask13, err := r.pg.NewestAskCase(ctx, "t-e")
	if err != nil {
		t.Fatal(err)
	}
	e13 := escalation("t-e", "#13 needs you: Use a replica?", "Yes", "No")
	code, body := answer(e13, "Maybe")
	equal(t, "a choice it does not offer", []any{code, body}, []any{http.StatusBadRequest, "the choice is none of the escalation's: press one of its buttons."})
	code, body = answer("999", "Yes")
	equal(t, "no such row", []any{code, body}, []any{http.StatusNotFound, "Row 999 asks nothing open in this thread: its press, typed words or a later ask answered it, or it is no row of this thread. Read the thread again."})
	if code, body := answer(e13, "Yes"); code != http.StatusNoContent {
		t.Fatalf("the answer = %d %q", code, body)
	}
	equal(t, "the comment as the member", r.fg.commentBodies("/api/v1/repos/sf/code/issues/13/comments"), []string{"Yes"})
	answer(e13, "No")
	equal(t, "the second press posts nothing", r.fg.commentBodies("/api/v1/repos/sf/code/issues/13/comments"), []string{"Yes"})

	e14 := escalation("t-h", "#14 needs you: which store?", "Postgres", "SQLite")
	answer(e14, "Postgres")
	equal(t, "the human card's note", r.fg.commentBodies("/api/v1/repos/sf/code/issues/14/comments"), []string{"Postgres"})

	e11 := escalation("t-r", "#11 needs you: rebase?", "Yes", "No")
	answer(e11, "Yes")
	equal(t, "the inbox", said(), []string{
		"assistant escalation: #13 needs you: Use a replica?",
		"user : Yes",
		fmt.Sprintf("assistant poke: Case %d took continue.", ask13.ID),
		"user : No",
		"assistant poke: #13 is answered already: question answered by sebastian.",
		"assistant escalation: #14 needs you: which store?",
		"user : Postgres",
		"assistant poke: Closed #14; factoryd ends the card.",
		"assistant escalation: #11 needs you: rebase?",
		"user : Yes",
		"assistant poke: #11 waits no more: it was answered or moved on elsewhere.",
	})
}

// An answer that approves a merge needs an approver, as the board's button and the chat's
// tool do. A writer who presses Approve hears the refusal and the request stays pending.
func TestChatAnswerNeedsAnApprover(t *testing.T) {
	r, _ := newReadsRig(t)
	r.ledger.approvers = []string{"alice"}
	r.request(t, kernel.ApprovalRequest{ID: 6, Kind: kernel.ApprovalMerge, TaskID: "t-e", Project: "sf/code", PRNumber: 9, Status: "pending",
		Spec: json.RawMessage(`{"risk_class":"low","head_sha":"abc"}`)})
	ck, s := r.loggedIn(t)
	ctx := t.Context()
	inbox, _ := r.pg.EnsureInbox(ctx, "sf/code", "sebastian")
	const question = "Merge PR #9, low risk."
	if _, err := r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-e", IssueNumber: 13, Kind: kernel.EventQuestionAsked,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"question": question, "case_kind": string(casekinds.CaseMergeApproval)}}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct{ task, text, choice string }{
		{"t-e", "#13 needs you. The factory's rules let only a human merge this change.", "Merge it"},
	} {
		id, err := r.pg.AddChatMessage(ctx, "sf/code", "sebastian", messenger.ChatMessage{Role: "assistant", Kind: messenger.MessageEscalation,
			Content: e.text, Choices: []string{e.choice}, TaskID: e.task, Conversation: inbox, BirthKind: kernel.EventQuestionAsked})
		if err != nil {
			t.Fatal(err)
		}
		if code, body, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {strconv.FormatInt(inbox, 10)},
			"message": {strconv.FormatInt(id, 10)}, "choice": {e.choice}}); code != http.StatusNoContent {
			t.Fatalf("the answer = %d %q", code, body)
		}
	}
	rows, _ := r.pg.ChatMessages(ctx, "sf/code", "sebastian", inbox, 50)
	var notes []string
	for _, m := range rows {
		if m.Kind == messenger.MessagePoke {
			notes = append(notes, m.Content)
		}
	}
	equal(t, "the notes", notes, []string{
		"The answer did not land: Only the approvers of project ai-software-factory-code may authorize spend.",
	})
	equal(t, "the request", r.approval(t, 6).Status, "pending")
}
