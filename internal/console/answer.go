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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// chatAnswer answers POST /projects/{name}/chat/answer: a choice of an
// escalation row of the member's thread, which decides its card as the
// board's buttons do, with no model turn (roadmap 239, C14's answer row):
// the member's row with the choice and the factory's row with what came
// of it land in the thread behind a turn in flight there (roadmap 263),
// then 204; a choice of an ask row or of a poke's choices goes to
// chatAskPress, streamed: a bound ask's bound choice runs its tool call in
// code as the member's session, any other press feeds the agent a turn. A
// card that waits no more says so: the first answer wins.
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
	rows, err := c.cfg.Chat.ChatMessages(ctx, t.p.Repository, t.owner, t.conv, chatHistory)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		http.Error(w, "cannot read the conversation", http.StatusInternalServerError)
		return
	}
	i := slices.IndexFunc(rows, func(m factoryd.ChatMessage) bool {
		return m.ID == id && ((m.Kind == factoryd.MessageEscalation && m.TaskID != "") || m.Kind == factoryd.MessageAsk ||
			(m.Kind == factoryd.MessagePoke && len(m.Choices) > 0))
	})
	if i < 0 {
		c.fail(w, r, refuse(http.StatusNotFound, "404 page not found"))
		return
	}
	if !slices.Contains(rows[i].Choices, choice) {
		c.fail(w, r, refuse(http.StatusBadRequest, "the choice is none of the "+rows[i].Kind+"'s: press one of its buttons."))
		return
	}
	if rows[i].Kind != factoryd.MessageEscalation {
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
	for _, m := range []factoryd.ChatMessage{{Role: "user", Content: choice}, {Role: "assistant", Kind: factoryd.MessagePoke, Content: note, TaskID: rows[i].TaskID}} {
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
// ask row, the ask tool's question, or a poke with choices. Every press
// lands the human's row with its choice; a bound ask's bound choice's
// press then runs the bound tool call in code as the human's session,
// streamed, the do- row landing as a Do it's does, any other press feeds
// the agent a turn, which reads the row as their answer. A bound set_pool
// choice confirms the offer's captured change as a Do it's press does —
// the one press the confirmation: no second proposal, no model turn, no
// fresh read. The member is re-admitted and the change writes once
// through the guarded writer before the stream opens, so only its
// successful result streams: a file that moved since the offer, or in
// the gap between the pre-stream guard and the writer's locked
// recheck, answers the press's real 409 — never an SSE refusal — the
// attempt valid and its token spent, and nothing rebases the change
// onto the moved file. Taking the binding settles the ask: a second
// press hears it is gone, another human's that it is not theirs; a
// binding expired leaves the question an ordinary ask, every press of
// it settling, as every press of an unbound ask or a poke does.
func (c *Console) chatAskPress(w http.ResponseWriter, r *http.Request, t *turn, m factoryd.ChatMessage, choice string) {
	var p factoryd.ChatProposal
	err := factoryd.ErrNoProposal
	if m.Proposal != "" {
		p, err = t.c.cfg.Chat.TakeProposal(t.r.Context(), "ask", m.Proposal, t.p.Repository, t.a.s.user, time.Now())
	}
	gone := errors.Is(err, factoryd.ErrNoProposal)
	var landed *poolPress
	switch {
	case err == nil:
		if err := t.inThread(p.Conversation); err != nil {
			c.fail(w, r, err)
			return
		}
		if choice == p.Choice && p.Pool != nil {
			// the bound pool choice runs the captured change as a Do
			// it's press does: re-admitted, guarded and written once
			// before the stream, so a file that moved — before the
			// press or in the gap between this guard and the writer's
			// locked recheck — answers its real status with no write,
			// and nothing rebases the change onto it
			if err := t.readmit(p.Tool); err != nil {
				c.fail(w, r, err)
				return
			}
			if err := t.stalePool(p.Pool.Source); err != nil {
				c.fail(w, r, err)
				return
			}
			pr := t.poolPress(p, nil)
			if pr.err != nil {
				c.fail(w, r, pr.err)
				return
			}
			landed = &pr
		}
	case errors.Is(err, factoryd.ErrOthersProposal):
		http.Error(w, "It is another human's.", http.StatusForbidden)
		return
	case errors.Is(err, factoryd.ErrUsedProposal):
		// the press's own words, not fail's plain 404: the plan pins the
		// used binding's answer on the ask row's button
		http.Error(w, "There is no such proposal or undo. It may have expired.", http.StatusNotFound)
		return
	case !gone:
		c.fail(w, r, err)
		return
	}
	pos, wait := c.turns.enter(t.key())
	defer c.turns.leave(t.key())
	t.detach()
	t.open(w)
	if err == nil && choice == p.Choice && landed == nil {
		leave := t.pressTurn(pos, wait)
		defer leave()
	} else {
		t.takeTurn(pos, wait)
	}
	id, ok := t.save(factoryd.ChatMessage{Role: "user", Content: choice})
	if !ok {
		return
	}
	t.line = id
	if err == nil && choice == p.Choice {
		if landed != nil {
			t.poolLanded(p, nil, *landed)
			return
		}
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

// resolveChoice decides card id with choice as its state asks: a pending
// merge approves on its merge's label, or runs a factory pull request's
// red checks again on the rerun's, each under the role its board button and
// chat tool need; a human card's question takes the choice as its
// answer, and an agent card's ask takes it as the human's words
// (doAnswerValue). A card settled since its escalation row m asked, by an
// answer, the question's withdrawal or the wait guard, says so: the first
// answer wins.
func (c *Console) resolveChoice(ctx context.Context, a actor, id, choice string, m factoryd.ChatMessage) (string, error) {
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
	s := factoryd.SettleOf(m, events, t.Status, factoryd.ApprovalWaits(pending, id))
	switch {
	case s.Event.ID != 0 && s.Event.Kind == factoryd.EventQuestionWithdrawn:
		return fmt.Sprintf("#%d needs no answer: its question is withdrawn because %v.", t.IssueNumber, s.Event.Detail["reason"]), nil
	case s.Event.ID != 0 && s.Event.Kind != factoryd.EventApprovalRequested:
		return fmt.Sprintf("#%d is answered already: %s by %s.", t.IssueNumber, strings.ReplaceAll(s.Event.Kind, "_", " "), s.Event.Actor), nil
	case !s.Open:
		return fmt.Sprintf("#%d waits no more: it was answered or moved on elsewhere.", t.IssueNumber), nil
	}
	for _, q := range pending {
		switch {
		case q.TaskID != id:
		case q.Kind == factoryd.ApprovalMerge && choice == factoryd.LabelOf(factoryd.ActApproveMerge):
			if err := c.admit(ctx, accessTable["approve_merge"], a, t.Repository, "card "+cardRef(a, t)); err != nil {
				return "", err
			}
			return c.doApprove(ctx, a, q.ID)
		case q.Kind == factoryd.ApprovalMerge && choice == factoryd.LabelOf(factoryd.ActRerunChecks):
			if err := c.admit(ctx, accessTable["rerun_checks"], a, t.Repository, "card "+cardRef(a, t)); err != nil {
				return "", err
			}
			return c.doRerun(ctx, a, q.ID)
		}
	}
	if t.Status != "waiting-human" && !factoryd.PlanWaitAsk(m, events, t) {
		return fmt.Sprintf("#%d waits no more: it was answered or moved on elsewhere.", t.IssueNumber), nil
	}
	return c.doAnswerValue(ctx, a, id, choice, "", "")
}

// inboxAskRefusal answers an ask without choices in the inbox, where no
// human types an answer.
const inboxAskRefusal = "The inbox takes buttons only: give choices, or record what you found with `attach_analysis`."

// askMember is the ask tool: the question kept in this thread as an ask
// row, its choices offered as presses. The row rides the answer's own
// row (run merges it in), and the turn ends on it: the member's press, or
// outside the inbox their next message, is the answer the next turn
// reads. A question may bind one choice to a tool call (tool, args,
// choice): that choice's press runs the call in code as the member's own
// session, under the checks the propose path runs in call, until the
// binding expires.
func (t *turn) askMember(in toolInput) (string, error) {
	if len(in.Choices) == 0 {
		th, _, err := t.c.cfg.Chat.Conversation(t.r.Context(), t.p.Repository, t.owner, t.conv)
		if err != nil {
			log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
			return "", refuse(http.StatusInternalServerError, "cannot read the conversation")
		}
		if th.Inbox {
			return "", refuseAgent(http.StatusBadRequest, inboxAskRefusal)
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
	t.ask = &factoryd.ChatMessage{Kind: factoryd.MessageAsk, Content: question, Choices: choices, Proposal: token}
	if token == "" {
		return "Asked the human; this turn ends. A press answers it, and in a thread of their own so does their next message.", nil
	}
	return fmt.Sprintf("Asked the human; this turn ends. Pressing “%s” runs %s; another press answers it.", in.Choice, strings.TrimSuffix(desc, ".")), nil
}

// askBinding validates and stores the ask's bound action, the tool a
// press of choice runs with args, under the checks the propose path runs
// in call: the tool exists and writes, the arguments normalise and
// decode, admitTool passes for the member's roles, describe writes the
// human-facing line, and a refusal of these names the choice it binds. A
// set_pool choice binds the offer's own capture —
// describe read the project file, its blob and its pool — in the row,
// so the press runs the change the member read, never one the press
// re-reads. It answers the binding's token and its description; both ""
// when the ask binds nothing.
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
	err := t.byTaskID(&in)
	if err == nil {
		err = t.admitTool(name, in)
	}
	var desc string
	if err == nil {
		desc, err = t.describe(tool, &in)
	}
	if err != nil {
		return "", "", refuseAgent(refusalCode(err), fmt.Sprintf("The choice “%s” binds %s, which refuses it: %s", choice, name, t.sentence(err)))
	}
	if !reflect.DeepEqual(in, asked) {
		if b, err := json.Marshal(in); err == nil {
			raw = string(b)
		}
	}
	token := t.store(factoryd.ChatProposal{Token: randomToken(), Kind: "ask", Choice: choice, Repository: t.p.Repository, Login: t.owner,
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

// escalate is the escalate tool: the question and its five parts (the
// question format), and the act when the call names one, filed as a
// human-lane card in Needs you, which the inbox's poke carries to the
// project's humans, about the card or plan its task_id names. The ask is
// the card's title and why its why line, which the filing door checks on
// the turn's try. Each choice sits in the "say:" value namespace, so no
// label the agent writes equals a factory control value. A wake on a case
// refuses it: the case reaches the human by its hand-up. A turn about a
// card (turnCards) names the card the ask is about, and a card Needs you
// shows asking already takes no second ask (asksAlready).
func (t *turn) escalate(in toolInput) (string, error) {
	ask, why, info, recommendation, choice, choices := in.Ask, in.Why, in.Info, in.Recommendation, in.Choice, in.Choices
	if cases := t.c.books.cases(t.key()); t.a.caseWake() && len(cases) > 0 {
		ids := make([]string, len(cases))
		for i, id := range cases {
			ids[i] = strconv.FormatInt(id, 10)
		}
		return "", refuse(http.StatusConflict, fmt.Sprintf("You hold case %s: hand it up with `attach_analysis`, its `case_id` and your recommendation, and it reaches the human with your analysis; a second card would ask twice.",
			textutil.AndList(ids)))
	}
	ask, why, info, act := strings.TrimSpace(ask), strings.TrimSpace(why), strings.TrimSpace(info), strings.TrimSpace(in.Act)
	recommendation, choice = strings.TrimSpace(recommendation), strings.TrimSpace(choice)
	for i := range choices {
		choices[i] = strings.TrimSpace(choices[i])
	}
	switch {
	case t.c.cfg.Escalate == nil:
		return "", refuse(http.StatusConflict, "this factory files no escalation from the chat")
	case ask == "" || utf8.RuneCountInString(ask) > 255:
		return "", refuse(http.StatusBadRequest, "ask: 1 to 255 characters, as the card's title")
	case info == "" || len(info) > 2000:
		return "", refuse(http.StatusBadRequest, "info: what a human should know to answer well, 1 to 2000 characters")
	case recommendation == "" || len(recommendation) > 2000:
		return "", refuse(http.StatusBadRequest, "recommendation: the answer you would pick and where you read it, 1 to 2000 characters")
	case len(choices) < 2 || len(choices) > factoryd.MaxChoices:
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("choices: 2 to %d answers of 1 to %d characters", factoryd.MaxChoices, writingguide.MaxChoice))
	case repeats(choices):
		return "", refuse(http.StatusBadRequest, "choices: each answer once")
	case choice != "" && !slices.Contains(choices, choice):
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("`choice`: the one of `choices` you would pick, as written there. %q is none of them.", choice))
	case len(act) > 2000:
		return "", refuse(http.StatusBadRequest, "act: the exact command or press a human does outside the factory, at most 2000 characters")
	}
	for _, c := range choices {
		if faults := writingguide.ChoiceFaults(c); len(faults) > 0 {
			return "", refuse(http.StatusBadRequest, fmt.Sprintf("choices: %q: %s", c, strings.Join(faults, " ")))
		}
	}
	if err := groundsRefusal(recommendation); err != nil {
		return "", err
	}
	var about string
	switch cards, err := t.turnCards(); {
	case err != nil:
		return "", err
	case in.TaskID != "":
		card, err := t.card(in)
		if err != nil {
			return "", err
		}
		if err := t.asksAlready(card); err != nil {
			return "", err
		}
		about = card.ID
	case len(cards) > 0:
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("`task_id`: this turn is about %s. Name the card or plan the ask is about, so a later stop of that card or its plan waits on this ask and asks no second time.",
			textutil.AndList(cards)))
	}
	q := factoryd.HumanQuestion{Ask: ask, Why: why, Info: info, Recommendation: recommendation, Source: "the project agent", Act: act}
	for _, c := range choices {
		q.Choices = append(q.Choices, factoryd.QuestionChoice{Value: "say:" + c, Label: c})
	}
	if choice != "" {
		q.Recommended = "say:" + choice
	}
	n, err := t.c.cfg.Escalate(factoryd.WithBriefTry(t.r.Context(), t.briefTry("escalate")), t.p.Repository, q, t.a.s.user, about)
	var no *factoryd.BriefRefusal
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
func (t *turn) asksAlready(k factoryd.Task) error {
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
	asking := []factoryd.BoardTask{bt}
	for _, c := range cs.desk.Cases {
		if about, _ := c.Facts[factoryd.FactAbout].(string); about != k.ID || c.Kind != factoryd.CaseHumanCard || c.Status != factoryd.CaseAtHuman {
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

// turnCards are the cards the turn is about: those its wake names, and
// the card whose thread it answers in.
func (t *turn) turnCards() ([]string, error) {
	cards := slices.Clone(t.wakeCards)
	th, ok, err := t.c.cfg.Chat.Conversation(t.r.Context(), t.p.Repository, t.owner, t.conv)
	if err != nil {
		log.Printf("console: thread %d of %s on %s: %v", t.conv, t.owner, t.p.Repository, err)
		return nil, refuse(http.StatusInternalServerError, "cannot read the thread")
	}
	if ok && th.TaskID != "" && !slices.Contains(cards, th.TaskID) {
		cards = append(cards, th.TaskID)
	}
	return cards, nil
}

// repeats reports whether two of choices read as one answer to the matcher.
func repeats(choices []string) bool {
	seen := map[string]bool{}
	for _, c := range choices {
		k := factoryd.ChoiceKey(c)
		if seen[k] {
			return true
		}
		seen[k] = true
	}
	return false
}
