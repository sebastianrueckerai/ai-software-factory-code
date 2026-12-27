package console

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// chatAnswer answers POST /projects/{name}/chat/answer: a choice of an
// escalation row of the human's thread, which decides its card as the
// board's buttons do, with no model turn (roadmap 239, C14's answer row):
// the human's row with the choice and the factory's row with what came
// of it land in the thread behind a turn in flight there (roadmap 263),
// then 204; a choice of an ask row or of a poke's choices goes to
// chatAskPress, streamed: a bound ask's bound choice runs its tool call in
// code as the human's session, any other press feeds the agent a turn,
// and the press of a closed ask runs nothing (closedPress). A card that
// waits no more says so: the first answer wins.
func (c *Console) chatAnswer(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	if _, err := t.thread(r, true); err != nil {
		c.fail(w, r, err)
		return
	}
	ctx := r.Context()
	id, _ := strconv.ParseInt(r.PostFormValue("message"), 10, 64)
	choice := r.PostFormValue("choice")
	rows, _, err := c.windowRows(ctx, t.p.Repository, t.owner, t.conv, chatHistory)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		http.Error(w, "cannot read the conversation", http.StatusInternalServerError)
		return
	}
	i := slices.IndexFunc(rows, func(m messenger.ChatMessage) bool {
		return m.ID == id && ((m.Kind == messenger.MessageEscalation && m.TaskID != "") || m.Kind == messenger.MessageAsk ||
			(m.Kind == messenger.MessagePoke && len(m.Choices) > 0))
	})
	if i < 0 {
		http.Error(w, fmt.Sprintf("Row %d asks nothing open in this thread: its press, typed words or a later ask answered it, or it is no row of this thread. Read the thread again.", id), http.StatusNotFound)
		return
	}
	if !slices.Contains(rows[i].Choices, choice) {
		c.fail(w, r, refuse(http.StatusBadRequest, "the choice is none of the "+rows[i].Kind+"'s: press one of its buttons."))
		return
	}
	if n, closed := messenger.AskCloser(rows, i); closed && rows[i].Kind == messenger.MessageAsk {
		c.closedPress(w, t, n)
		return
	}
	if rows[i].Kind != messenger.MessageEscalation {
		c.chatAskPress(w, r, t, rows[i], choice)
		return
	}
	a := button(r)
	a.repository = t.p.Repository
	note, err := c.resolveChoice(ctx, a, rows[i].TaskID, choice, rows[i])
	if err != nil {
		note = "The answer did not land: " + t.sentence(err)
	}
	queued, land := c.Behind(t.p.Repository, t.owner, t.conv)
	var ids []int64
	defer func() { land(ids...) }()
	for _, m := range []messenger.ChatMessage{{Role: "user", Content: choice, Presses: rows[i].ID}, {Role: "assistant", Kind: messenger.MessagePoke, Content: note, TaskID: rows[i].TaskID}} {
		m.Conversation, m.Queued = t.conv, queued
		id, err := c.cfg.Chat.AddChatMessage(ctx, t.p.Repository, t.owner, m)
		if err != nil {
			log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
			http.Error(w, "cannot store the answer", http.StatusInternalServerError)
			return
		}
		ids = append(ids, id)
	}
	w.WriteHeader(http.StatusNoContent)
}

// chatAskPress answers chatAnswer's press of a choice row: the thread's
// open ask row, the ask tool's question, or a poke with choices. Every
// press lands the human's row with its choice, which closes the ask. A
// bound ask's binding lives as long as its ask is open, and another
// human's press hears that it is not theirs. The press of the
// bound choice runs the call as a Do it does (apply): the tool's check
// again, then the call in code as the human's session, streamed, the do-
// row landing as a Do it's does. A refusal lands as that row too, which
// the agent's next turn reads and the human sees. Any other press feeds the
// agent a turn, which reads the row as their answer.
func (c *Console) chatAskPress(w http.ResponseWriter, r *http.Request, t *turn, m messenger.ChatMessage, choice string) {
	var p messenger.ChatProposal
	err := messenger.ErrNoProposal
	if m.Proposal != "" {
		p, err = t.c.cfg.Chat.TakeProposal(t.r.Context(), "ask", m.Proposal, t.p.Repository, t.a.s.user, t.c.clock())
	}
	switch {
	case err == nil:
		if err := t.inThread(p.Conversation); err != nil {
			c.fail(w, r, err)
			return
		}
	case errors.Is(err, messenger.ErrOthersProposal):
		http.Error(w, "It is another human's.", http.StatusForbidden)
		return
	case errors.Is(err, messenger.ErrUsedProposal):
		http.Error(w, askAnswered, http.StatusNotFound)
		return
	case !errors.Is(err, messenger.ErrNoProposal):
		c.fail(w, r, err)
		return
	}
	bound := err == nil && choice == p.Choice
	pos, wait := c.turns.enter(t.key())
	defer c.turns.leave(t.key())
	t.detach()
	t.open(w)
	if bound {
		leave := t.pressTurn(pos, wait)
		defer leave()
	} else {
		t.takeTurn(pos, wait)
	}
	id, ok := t.save(messenger.ChatMessage{Role: "user", Content: choice, Presses: m.ID})
	if !ok {
		return
	}
	t.line = id
	if bound {
		t.apply(p, nil)
		return
	}
	release := t.c.turns.slot(context.Background(), t.p.Repository, t.parallelTurns())
	defer release()
	task, err := t.c.cfg.Chat.EnsureChatTask(t.r.Context(), t.p.Name, t.p.Repository, t.cfg.MonthlyEUR, time.Now())
	if err != nil {
		log.Printf("console: the chat task of %s: %v", t.p.Name, err)
		t.fail("The chat's task could not be read.")
		return
	}
	t.run(task.ID, "")
}

// askAnswered answers the press of an ask whose binding a press took in
// the moment since its thread was read.
const askAnswered = "A press answered this ask already."

// askOpenRule is the rule that closes an ask, as a refusal names it.
const askOpenRule = "The ask is open until the human presses a choice, a human writes in this thread, or a later ask replaces it."

// closedPress answers the press of an ask that row n closed (AskCloser):
// the press runs nothing, its binding is dead, and it lands as a factory
// row that says why, streamed, which the thread then reads.
func (c *Console) closedPress(w http.ResponseWriter, t *turn, n messenger.ChatMessage) {
	why := "This ask is closed: a later ask in this thread replaced it. Press a choice of the later ask."
	if n.Kind != messenger.MessageAsk {
		why = fmt.Sprintf("This ask is closed: the answer “%s” came after it. If you want another answer, write it in this thread.", textutil.Truncate(n.Content, 120))
	}
	pos, wait := c.turns.enter(t.key())
	defer c.turns.leave(t.key())
	t.detach()
	t.open(w)
	if !t.takeTurn(pos, wait) {
		return
	}
	if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Kind: messenger.MessagePoke, Content: why}); !ok {
		return
	}
	t.send("note", map[string]string{"text": why})
	t.send("done", struct{}{})
}

// resolveChoice decides card id with choice as its state asks: a pending
// merge approves on its merge's label, or runs a factory pull request's
// red checks again on the rerun's, each under the role its board button and
// chat tool need; a human card's question takes the choice as its
// answer, and an agent card's ask takes it as the human's words
// (doAnswerValue). A card settled since its escalation row m asked, by an
// answer, the question's withdrawal or the wait guard, says so: the first
// answer wins.
func (c *Console) resolveChoice(ctx context.Context, a actor, id, choice string, m messenger.ChatMessage) (string, error) {
	t, ok, err := c.cfg.Tasks.Task(ctx, id)
	switch {
	case err != nil:
		return "", refuse(http.StatusInternalServerError, "cannot read the card")
	case !ok:
		return "", refuse(http.StatusNotFound, "This card is gone from the project.")
	}
	events, err := c.cfg.Events.TaskEvents(ctx, id, startEvents)
	if err != nil {
		return "", refuse(http.StatusInternalServerError, "cannot read the card's events")
	}
	pending, err := c.cfg.Approvals.ApprovalRequests(ctx, "pending")
	if err != nil {
		return "", refuse(http.StatusInternalServerError, "cannot read the approval requests")
	}
	s := messenger.SettleOf(m, events, t.Status, messenger.ApprovalWaits(pending, id))
	switch {
	case s.Event.ID != 0 && s.Event.Kind == kernel.EventQuestionWithdrawn:
		return fmt.Sprintf("#%d needs no answer: its question is withdrawn because %v.", t.IssueNumber, s.Event.Detail["reason"]), nil
	case s.Event.ID != 0 && s.Event.Kind != kernel.EventApprovalRequested:
		return fmt.Sprintf("#%d is answered already: %s by %s.", t.IssueNumber, strings.ReplaceAll(s.Event.Kind, "_", " "), s.Event.Actor), nil
	case !s.Open:
		return fmt.Sprintf("#%d waits no more: it was answered or moved on elsewhere.", t.IssueNumber), nil
	}
	for _, q := range pending {
		switch {
		case q.TaskID != id:
		case q.Kind == kernel.ApprovalMerge && choice == cases.LabelOf(cases.ActApproveMerge):
			if err := c.admit(ctx, accessTable["approve_merge"], a, t.Repository, "card "+cardRef(a, t)); err != nil {
				return "", err
			}
			return c.doApprove(ctx, a, q.ID)
		case q.Kind == kernel.ApprovalMerge && choice == cases.LabelOf(cases.ActRerunChecks):
			if err := c.admit(ctx, accessTable["rerun_checks"], a, t.Repository, "card "+cardRef(a, t)); err != nil {
				return "", err
			}
			return c.doRerun(ctx, a, q.ID)
		}
	}
	if t.Status != "waiting-human" && !messenger.PlanWaitAsk(m, events, t) {
		return fmt.Sprintf("#%d waits no more: it was answered or moved on elsewhere.", t.IssueNumber), nil
	}
	return c.doAnswerValue(ctx, a, id, choice, "", "")
}

// inboxAskRefusal answers an ask without choices in the inbox, where no
// human types an answer.
const inboxAskRefusal = "An ask in the inbox needs buttons: give choices, or "

// askMember is the ask tool: the question kept in this thread as an ask
// row, its choices offered as presses. The row rides the answer's own
// row (run merges it in), and the turn ends on it: the human's press, or
// outside the inbox their next message, is the answer the next turn
// reads. A question may bind one choice to a tool call (tool, args,
// choice): that choice's press runs the call in code as the human's own
// session, after the offer's check passes again, while the ask is open.
func (t *turn) askMember(in toolInput) (string, error) {
	if len(in.Choices) == 0 {
		th, _, err := t.c.cfg.Chat.Conversation(t.r.Context(), t.p.Repository, t.owner, t.conv)
		if err != nil {
			log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
			return "", refuse(http.StatusInternalServerError, "cannot read the conversation")
		}
		if th.Inbox {
			return "", refuseAgent(http.StatusBadRequest, inboxAskRefusal+t.a.foundStep())
		}
	}
	question := strings.TrimSpace(in.Ask)
	choices := slices.Clone(in.Choices)
	for i := range choices {
		choices[i] = strings.TrimSpace(choices[i])
	}
	switch {
	case question == "" || len(question) > 2000:
		return "", refuse(http.StatusBadRequest, "question: the question of 1 to 2000 characters")
	case len(choices) < 2 || len(choices) > factoryd.MaxChoices ||
		slices.ContainsFunc(choices, func(c string) bool { return c == "" || utf8.RuneCountInString(c) > writingguide.MaxChoice }):
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("choices: 2 to %d answers of 1 to %d characters", factoryd.MaxChoices, writingguide.MaxChoice))
	}
	for _, c := range choices {
		if faults := writingguide.ChoiceFaults(c); len(faults) > 0 {
			return "", refuse(http.StatusBadRequest, fmt.Sprintf("choices: %q: %s", c, strings.Join(faults, " ")))
		}
	}
	token, desc, err := t.askBinding(in.Tool, in.Args, in.Choice, choices)
	if err != nil {
		return "", err
	}
	t.ask = &messenger.ChatMessage{Kind: messenger.MessageAsk, Content: question, Choices: choices, Proposal: token}
	if token == "" {
		return "Asked the human. This turn ends. " + askOpenRule, nil
	}
	// the human reads what the press runs in the code's words, not the agent's alone
	runs := fmt.Sprintf("Pressing “%s” runs %s.", in.Choice, strings.TrimSuffix(desc, "."))
	t.ask.Content += "\n\n" + runs
	return "Asked the human. This turn ends. " + runs + " If another press or a message in this thread answers the ask first, nothing runs.", nil
}

// askBinding validates and stores the ask's bound action, the tool a
// press of choice runs with args: the tool exists and writes, the
// arguments normalise and decode, offerCheck passes, and a refusal of
// these names the choice it binds. A set_pool choice binds the offer's own
// capture, the project file's blob and its pool that describe read, in
// the row, so the press runs the change the human read, never one the
// press re-reads. The binding has no expiry: it lives until a press takes
// it. It answers the binding's token and its description, both "" when
// the ask binds nothing.
func (t *turn) askBinding(name string, args json.RawMessage, choice string, choices []string) (string, string, error) {
	if name == "" && choice == "" && len(args) == 0 {
		return "", "", nil
	}
	if name == "" || choice == "" {
		return "", "", refuse(http.StatusBadRequest, "tool: the write tool the bound choice runs, with its choice")
	}
	if !slices.Contains(choices, choice) {
		return "", "", refuse(http.StatusBadRequest, "choice: one of the ask's choices")
	}
	tool, ok := t.c.chatTool(name)
	if !ok {
		return "", "", refuse(http.StatusBadRequest, "tool: there is no tool "+name)
	}
	if !tool.write {
		return "", "", refuse(http.StatusBadRequest, "`tool`: "+name+" reads, and a bound tool writes")
	}
	var in toolInput
	raw := cmp.Or(string(args), "{}")
	raw = tool.normalized(raw)
	if json.Unmarshal([]byte(raw), &in) != nil {
		return "", "", refuse(http.StatusBadRequest, "args: no JSON object of "+name+"'s parameters")
	}
	asked := in
	desc, err := t.offerCheck(tool, &in)
	if err != nil {
		return "", "", refuseAgent(refusalCode(err), fmt.Sprintf("The choice “%s” binds %s, which refuses it: %s", choice, name, t.sentence(err)))
	}
	if !reflect.DeepEqual(in, asked) {
		if b, err := json.Marshal(in); err == nil {
			raw = string(b)
		}
	}
	token := t.store(messenger.ChatProposal{Token: randomToken(), Kind: "ask", Choice: choice, Repository: t.p.Repository, Login: t.owner,
		Tool: name, Args: json.RawMessage(raw), Description: desc, Conversation: t.conv, Pool: t.pool})
	t.pool = nil
	if token == "" {
		return "", "", refuse(http.StatusInternalServerError, "The binding could not be stored, so nothing runs.")
	}
	// the park covers the tool at once: a later call of this same answer
	// meets the refusal, not only the next turn's
	if t.parked != nil {
		t.parked[name] = true
	}
	return token, desc, nil
}

// offerCheck is the check a bound call meets when the ask offers it: the
// card it names resolves (byTaskID), admitTool passes for the human's
// roles, and describe runs the tool's check as the human who presses and
// writes the line the human reads, which it answers.
func (t *turn) offerCheck(tool chatTool, in *toolInput) (string, error) {
	if err := t.byTaskID(in); err != nil {
		return "", err
	}
	if err := t.admitTool(tool.name, *in); err != nil {
		return "", err
	}
	return t.describe(tool, in)
}

// checkEscalate is the escalate tool's check: the question and its five
// parts (the question format), each trimmed in in. A wake on a case
// refuses it: the case reaches the human by its hand-up. A turn about a
// card (turnCards) names the card the ask is about, and a card Needs you
// shows asking already takes no second ask (asksAlready). The filing door
// judges the ask and the why line at the filing, on the turn's try.
func (t *turn) checkEscalate(in *toolInput) error {
	if cases := t.c.books.cases(t.key()); t.a.caseWake() && len(cases) > 0 {
		ids := make([]string, len(cases))
		for i, id := range cases {
			ids[i] = strconv.FormatInt(id, 10)
		}
		return refuse(http.StatusConflict, fmt.Sprintf("You hold case %s: hand it up with `hand_up`, its `case_id` and your recommendation, and it reaches the human with your analysis; a second card would ask twice.",
			textutil.AndList(ids)))
	}
	in.Ask, in.Why, in.Info, in.Act = strings.TrimSpace(in.Ask), strings.TrimSpace(in.Why), strings.TrimSpace(in.Info), strings.TrimSpace(in.Act)
	in.Recommendation, in.Choice = strings.TrimSpace(in.Recommendation), strings.TrimSpace(in.Choice)
	for i := range in.Choices {
		in.Choices[i] = strings.TrimSpace(in.Choices[i])
	}
	if n, err := strconv.Atoi(in.Choice); err == nil && n >= 1 && n <= len(in.Choices) && !slices.Contains(in.Choices, in.Choice) {
		in.Choice = in.Choices[n-1]
	}
	switch {
	case t.c.cfg.Escalate == nil:
		return refuse(http.StatusConflict, "this factory files no escalation from the chat")
	case in.Ask == "" || utf8.RuneCountInString(in.Ask) > 255:
		return refuse(http.StatusBadRequest, "ask: 1 to 255 characters, as the card's title")
	case in.Info == "" || len(in.Info) > 2000:
		return refuse(http.StatusBadRequest, "info: what a human should know to answer well, 1 to 2000 characters")
	case in.Recommendation == "" || len(in.Recommendation) > 2000:
		return refuse(http.StatusBadRequest, "recommendation: the answer you would pick and where you read it, 1 to 2000 characters")
	case len(in.Choices) < 2 || len(in.Choices) > factoryd.MaxChoices:
		return refuse(http.StatusBadRequest, fmt.Sprintf("choices: 2 to %d answers of 1 to %d characters", factoryd.MaxChoices, writingguide.MaxChoice))
	case repeats(in.Choices):
		return refuse(http.StatusBadRequest, "choices: each answer once")
	case in.Choice != "" && !slices.Contains(in.Choices, in.Choice):
		return refuse(http.StatusBadRequest, fmt.Sprintf("`choice`: the one of `choices` you would pick, as written there. %q is none of them.", in.Choice))
	case len(in.Act) > 2000:
		return refuse(http.StatusBadRequest, "act: the exact command or press a human does outside the factory, at most 2000 characters")
	}
	for _, c := range in.Choices {
		if faults := writingguide.ChoiceFaults(c); len(faults) > 0 {
			return refuse(http.StatusBadRequest, fmt.Sprintf("choices: %q: %s", c, strings.Join(faults, " ")))
		}
	}
	if err := groundsRefusal(in.Recommendation); err != nil {
		return err
	}
	if in.Choice == "" {
		// the thread's second call without a choice goes on with no choice marked
		switch refused, err := t.choiceMissedBefore(); {
		case err != nil:
			return err
		case !refused:
			return refuse(http.StatusBadRequest, policy.EscalateChoiceMissing)
		}
	}
	switch cards, err := t.turnCards(); {
	case err != nil:
		return err
	case in.TaskID != "":
		card, err := t.card(*in)
		if err != nil {
			return err
		}
		if err := t.roomWait([]kernel.Task{card}); err != nil {
			return err
		}
		return t.asksAlready(card)
	case len(cards) > 0:
		return refuse(http.StatusBadRequest, fmt.Sprintf("`task_id`: this turn is about %s. Name the card or plan the ask is about, so a later stop of that card or its plan waits on this ask and asks no second time.",
			textutil.AndList(cards)))
	}
	named, err := t.namedCards(strings.Join(append([]string{in.Ask, in.Why, in.Info, in.Recommendation, in.Act}, in.Choices...), "\n"))
	if err != nil {
		return err
	}
	return t.roomWait(named)
}

// namedCards are the project's cards that text names by #N, each once.
func (t *turn) namedCards(text string) ([]kernel.Task, error) {
	var cards []kernel.Task
	seen := map[string]bool{}
	for _, m := range cardMention.FindAllStringSubmatch(text, -1) {
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		k, ok, err := t.c.cfg.Tasks.TaskByIssue(t.r.Context(), t.p.Repository, n)
		if err != nil {
			log.Printf("console: card #%d of %s: %v", n, t.p.Name, err)
			return nil, refuse(http.StatusInternalServerError, "cannot read the task")
		}
		if ok {
			cards = append(cards, k)
		}
	}
	return cards, nil
}

// roomWait refuses an escalation about cards that only wait for room on the
// nodes, by their queue reasons: every one that has not ended waits so
// (sessionfacts.RoomWaitEnds) or waits for a card it depends on, and one at
// least waits for room. A plan with cards stands for them, unless it waits
// on a human itself.
func (t *turn) roomWait(cards []kernel.Task) error {
	var waiting []string
	cause := ""
	for _, k := range cards {
		live := []kernel.Task{k}
		if k.Track == policy.TrackPlan && !kernel.IsPlanCard(k) && k.Status != "waiting-human" {
			own, err := factoryd.PlanWaits(t.r.Context(), t.c.cfg.Tasks, k.ID)
			if err != nil {
				log.Printf("console: the cards of plan %s: %v", k.ID, err)
				return refuse(http.StatusInternalServerError, "cannot read the plan's cards")
			}
			if len(own) > 0 {
				live = own
			}
		}
		for _, c := range live {
			switch {
			case kernel.Final(c.Status):
			case c.Held():
				return nil
			case (c.Status == "queued" || c.Status == "in-review") && sessionfacts.RoomWaitEnds(c.QueueReason):
				if ref := issueRef(c.ID, c.IssueNumber); !slices.Contains(waiting, ref) {
					waiting = append(waiting, ref)
				}
				cause = strings.TrimPrefix(c.QueueReason, sessionfacts.NodeWaitReason)
			case c.Status == "waiting-deps", c.Status == "queued" && strings.HasPrefix(c.QueueReason, factoryd.QueueWaitsOn):
			default:
				return nil
			}
		}
	}
	if len(waiting) == 0 {
		return nil
	}
	verb := "wait"
	if len(waiting) == 1 {
		verb = "waits"
	}
	return refuse(http.StatusConflict, fmt.Sprintf("Nothing was filed: %s only %s for room on the nodes. The cause, as measured: %s "+
		"The wait ends by itself when a session or a check ends, so a human has nothing to decide. Do nothing: the factory goes on with the work then. "+
		"`board_digest` shows each node's memory and what waits. If the human of this thread asked, tell them this cause in your reply.",
		textutil.AndList(waiting), verb, strings.TrimSuffix(cause, ".")+"."))
}

// choiceMissedBefore says the thread holds an escalate call refused for its
// missing choice.
func (t *turn) choiceMissedBefore() (bool, error) {
	rows, err := t.c.cfg.Chat.ChatMessages(t.r.Context(), t.p.Repository, t.owner, t.conv, chatContextMax)
	if err != nil {
		return false, err
	}
	for _, row := range append(rows, messenger.ChatMessage{ToolCalls: t.calls}) {
		if slices.ContainsFunc(row.ToolCalls, func(c messenger.ChatToolCall) bool {
			return c.Name == policy.ToolEscalate && strings.Contains(c.Result, policy.EscalateChoiceMissing)
		}) {
			return true, nil
		}
	}
	return false, nil
}

// escalate is the escalate tool, once its check passed (checkEscalate):
// the question filed as a human-lane card in Needs you, which the inbox's
// poke carries to the project's humans, about the card or plan its task_id
// names. The ask is the card's title and why its why line. Each choice
// sits in the "say:" value namespace, so no label the agent writes equals
// a factory control value.
func (t *turn) escalate(in toolInput) (string, error) {
	var about string
	if in.TaskID != "" {
		card, err := t.card(in)
		if err != nil {
			return "", err
		}
		about = card.ID
	}
	q := cases.HumanQuestion{Ask: in.Ask, Why: in.Why, Info: in.Info, Recommendation: in.Recommendation, Source: "the project agent", Act: in.Act}
	for _, c := range in.Choices {
		q.Choices = append(q.Choices, cases.QuestionChoice{Value: "say:" + c, Label: c})
	}
	if in.Choice != "" {
		q.Recommended = "say:" + in.Choice
	}
	n, err := t.c.cfg.Escalate(brief.WithTry(t.r.Context(), t.briefTry("escalate")), t.p.Repository, q, t.a.s.user, about)
	var no *brief.Refusal
	if errors.As(err, &no) {
		err = refuseBrief(no.Lines)
	}
	if t.briefDone("escalate", err); errors.As(err, new(*briefRefusal)) {
		return "", err
	}
	if err != nil {
		log.Printf("console: the escalation of %s on %s: %v", t.a.s.user, t.p.Repository, err)
		return "", refuse(http.StatusBadGateway, "The escalation could not be filed: "+errText(err)+". Try again, or post the question on the card's issue.")
	}
	return fmt.Sprintf("Filed the escalation as #%d in Needs you; the inbox carries it to the project's humans with its choices.", n), nil
}

// asksAlready refuses an escalation about card k while Needs you shows an
// ask about it: one of k's own, its helpers' among them, or one of a human
// card the chat filed about k. It names the card that asks and its
// question as the page shows them.
func (t *turn) asksAlready(k kernel.Task) error {
	ctx := t.r.Context()
	unread := func(err error) error {
		log.Printf("console: the asks about %s: %v", k.ID, err)
		return refuse(http.StatusServiceUnavailable, "The card's asks could not be read, so nothing was filed. Try again.")
	}
	bt, _, err := t.c.cfg.Tasks.BoardTask(ctx, k.ID)
	if err != nil {
		return unread(err)
	}
	cs, err := t.c.caseSetOf(ctx, k.Repository, bt)
	if err != nil {
		return unread(err)
	}
	asking := []cardfaces.BoardTask{bt}
	for _, c := range cs.desk.Cases {
		if about, _ := c.Facts[factoryd.FactAbout].(string); about != k.ID || c.Kind != casekinds.CaseHumanCard || c.Status != cases.CaseAtHuman {
			continue
		}
		h, ok, err := t.c.cfg.Tasks.BoardTask(ctx, c.TaskID)
		if err != nil {
			return unread(err)
		}
		if ok {
			asking = append(asking, h)
		}
	}
	cs.adopt(asking...)
	for _, b := range asking {
		pages := factoryd.CardPages(b, cs.byCard[b.ID], cs.desk.Asks, nil, nil)
		if len(pages) == 0 {
			continue
		}
		at := fmt.Sprintf("#%d already asks the human “%s” in Needs you", b.IssueNumber, scrubText(pages[0].Face.Ask))
		if b.ID != k.ID {
			at += fmt.Sprintf(", about #%d", k.IssueNumber)
		}
		return refuse(http.StatusConflict, fmt.Sprintf("%s: a second card would ask twice. Tell the human to answer it there, or, if your question is another one, watch #%d with `watch_card` and ask once it is answered.",
			at, b.IssueNumber))
	}
	return nil
}

// turnCards are the refs of the cards the turn is about: those its wakes
// are about, and the card whose thread it answers in, each once.
func (t *turn) turnCards() ([]string, error) {
	ids := slices.Clone(t.wakeCards)
	th, ok, err := t.c.cfg.Chat.Conversation(t.r.Context(), t.p.Repository, t.owner, t.conv)
	if err != nil {
		log.Printf("console: thread %d of %s on %s: %v", t.conv, t.owner, t.p.Repository, err)
		return nil, refuse(http.StatusInternalServerError, "cannot read the thread")
	}
	if ok && th.TaskID != "" {
		ids = append(ids, th.TaskID)
	}
	var refs []string
	for _, id := range ids {
		ref := id
		if k, _, err := t.c.cfg.Tasks.Task(t.r.Context(), id); err == nil && k.IssueNumber != 0 {
			ref = fmt.Sprintf("#%d", k.IssueNumber)
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs, nil
}

// repeats reports whether two of choices read as one answer to the matcher.
func repeats(choices []string) bool {
	seen := map[string]bool{}
	for _, c := range choices {
		k := cases.ChoiceKey(c)
		if seen[k] {
			return true
		}
		seen[k] = true
	}
	return false
}
