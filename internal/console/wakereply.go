package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A wake turn decides its own end with read_reply: nothing and handled end
// it there; an ask or a tell opens a case with the wake's decision as its
// first read, and the project agent reads it once more on premium, which
// passes, rewrites or drops it and acts on nothing (readStep). Text alone
// reaches no human: the turn is refused once, and text it still ends with
// is a tell.

// decides reports whether the turn is a wake that decides its own end: one
// the Waker started that is no case's own turn and no timer's, as a timer
// that found nothing to do ends without a word, and that no human's
// message joined, as the turn's text answers that human.
func (t *turn) decides() bool {
	return t.a.wake && !t.a.caseWake() && t.a.birth != factoryd.WakeTimer && !t.joined && t.c.cfg.OpenWakeReply != nil
}

// replyOpens reports whether a deciding wake's last reply, a plain row,
// opens a case as a tell.
func (t *turn) replyOpens(row messenger.ChatMessage) bool {
	return t.decides() && row.Kind == "" && len(row.ToolCalls) == 0 && strings.TrimSpace(row.Content) != ""
}

// wakeTextRefusal is the refusal of a deciding wake's reply in text.
const wakeTextRefusal = "A wake's text reaches no human. End this turn with `read_reply`: outcome nothing or handled when no human needs to hear of it, tell or ask with `text` when one does."

// wakeText is wakeTextRefusal for a deciding wake's reply that ends in text,
// once a turn; "" for any other reply.
func (t *turn) wakeText(answer factoryd.OperatorMessage) string {
	if !t.decides() || t.wakeTextRefused || len(answer.ToolCalls) > 0 || strings.TrimSpace(answer.Content) == "" {
		return ""
	}
	t.wakeTextRefused = true
	return wakeTextRefusal
}

// handOn opens the case of a wake's outcome for the human, key its row,
// with the wake's decision as its first read, and starts the read on
// premium once the turn is done. A spent judgment budget opens none.
func (t *turn) handOn(key, outcome, text string, args map[string]any) error {
	ctx := metrics.Detached(t.r.Context())
	id, err := t.c.cfg.OpenWakeReply(ctx, t.a.chatTask, key, text)
	if err != nil || id == 0 {
		return err
	}
	if second, err := t.c.cfg.ReadWakeReply(ctx, id, outcome, text, args); err != nil || !second {
		return err
	}
	t.nextRead = id
	return nil
}

// startRead starts the read of case id as a wake turn on the thread.
func (t *turn) startRead() {
	id := t.nextRead
	t.nextRead = 0
	if id == 0 {
		return
	}
	go func() {
		ctx := metrics.Detached(t.r.Context())
		text, err := t.c.replyStatement(ctx, id)
		if err == nil {
			err = t.c.StartWake(ctx, t.p.Name, t.owner, t.conv, kernel.EventCaseClimbed, text, nil, id)
		}
		if err != nil {
			log.Printf("console: the read of case %d on %s: %v", id, t.p.Name, err)
		}
	}()
}

// ResumeReads starts again each read of a wake's reply that a factoryd which
// stopped left in progress, on the thread that held the reply, as startRead
// starts it: the read's turn died with that factoryd, and no event wakes it.
func (c *Console) ResumeReads(ctx context.Context) {
	if c.cfg.OpenWakeReads == nil {
		return
	}
	open, err := c.cfg.OpenWakeReads(ctx)
	if err != nil {
		log.Printf("console: the reads a restart left: %v", err)
		return
	}
	for _, k := range open {
		row, _ := strconv.ParseInt(k.StateKey, 10, 64)
		p, ok, err := c.projectAt(ctx, k.Repository)
		if err != nil || !ok {
			log.Printf("console: read of case %d runs again: its project %s: %v", k.ID, k.Repository, err)
			continue
		}
		login, conv, ok, err := c.cfg.Chat.ChatRowThread(ctx, k.Repository, row)
		if err != nil || !ok {
			log.Printf("console: read of case %d runs again: its reply row %d: %v", k.ID, row, err)
			continue
		}
		log.Printf("case %d: its read runs again after a restart", k.ID)
		go func() {
			ctx := metrics.Detached(ctx)
			text, err := c.replyStatement(ctx, k.ID)
			if err == nil {
				err = c.StartWake(ctx, p.Name, login, conv, kernel.EventCaseClimbed, text, nil, k.ID)
			}
			if err != nil {
				log.Printf("console: the read of case %d on %s: %v", k.ID, p.Name, err)
			}
		}()
	}
}

// replyStatement is what the reader of case id receives: the wake's
// decision and its words.
func (c *Console) replyStatement(ctx context.Context, id int64) (string, error) {
	first, err := c.cfg.WakeReplyFirstRead(ctx, id)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Case %d: a wake turn of this project's chat chose %s, with the text below. No human has read it.\n\n%s\n\n", id, first.Decision, first.Found)
	b.WriteString("Check what it states with your reads, then end the case with `read_reply`, its `case_id` and one outcome: pass the text as it is, rewrite it, or drop it.\n")
	b.WriteString("- tell: a human must read it. Put the message in `text`.\n- ask: a human must decide. Put the question in `text` and its answers in `choices`.\n- nothing: drop it: it says nothing a human needs, or nothing that holds.\n")
	return b.String(), nil
}

// reader is the case of this turn's wake when it is a wake reply case with
// a read in progress, and the read's number.
func (t *turn) reader() (caseID int64, read int) {
	if t.readCase != 0 {
		return t.readCase, t.readNo
	}
	if !t.a.caseWake() || t.c.cfg.WakeReplyRead == nil {
		return 0, 0
	}
	for _, id := range t.wakeCases {
		k, err := t.c.cfg.CaseByID(t.r.Context(), id)
		if err != nil || k.Kind != casekinds.CaseWakeReply {
			continue
		}
		if n, err := t.c.cfg.WakeReplyRead(t.r.Context(), id); err == nil && n > 0 {
			t.readCase, t.readNo = id, n
			return id, n
		}
	}
	return 0, 0
}

// checkReadReply is read_reply's check: a turn that reads a case, with its
// id, or a deciding wake, an outcome of the list, handled only in the wake
// that acts, and the text and choices a human reads.
func (t *turn) checkReadReply(in *toolInput) error {
	id, _ := t.reader()
	switch {
	case id == 0 && t.endsInText():
		return nil
	case id == 0 && !t.decides():
		return refuse(http.StatusConflict, t.notDeciding())
	case id != 0 && in.CaseID != id:
		return refuse(http.StatusBadRequest, fmt.Sprintf("`case_id`: the case this turn reads is %d.", id))
	case id == 0 && in.CaseID != 0:
		return refuse(http.StatusBadRequest, "`case_id`: this wake reads no case; leave it out.")
	}
	if !slices.Contains(factoryd.ReplyOutcomes(), in.Outcome) {
		return refuse(http.StatusBadRequest, fmt.Sprintf("`outcome`: one of %s.", strings.Join(factoryd.ReplyOutcomes(), ", ")))
	}
	if id != 0 && in.Outcome == factoryd.ReplyHandled {
		return refuse(http.StatusBadRequest, "`outcome`: this read acts on nothing: tell or ask passes the text, as written or rewritten, and nothing drops it.")
	}
	toHuman := in.Outcome == factoryd.ReplyAsk || in.Outcome == factoryd.ReplyTell
	if toHuman && strings.TrimSpace(in.Text) == "" {
		return refuse(http.StatusBadRequest, "`text`: the message or the question the human reads.")
	}
	if in.Outcome == factoryd.ReplyAsk && (len(in.Choices) < 2 || len(in.Choices) > factoryd.MaxChoices) {
		return refuse(http.StatusBadRequest, fmt.Sprintf("`choices`: 2 to %d answers for an ask.", factoryd.MaxChoices))
	}
	return nil
}

// notDeciding is read_reply's refusal in a turn that neither decides a
// wake nor reads a case: how this turn ends instead.
func (t *turn) notDeciding() string {
	const only = " `read_reply` ends only a wake that holds no case, or the read of a wake's reply."
	if t.a.caseWake() {
		return t.wakeEnd() + only
	}
	return "This turn answers a human, who reads your text: answer in text." + only
}

// endsInText says the turn is a wake whose end is plain text, which opens
// no case: a timer's, or a case's whose cases are all out of its hands.
// read_reply ends it, its text the turn's reply.
func (t *turn) endsInText() bool {
	return t.a.wake && t.a.birth == factoryd.WakeTimer || t.a.caseWake() && len(t.heldCases()) == 0
}

// wakeEnd is how a case's wake ends from here: the cases of its wakes it
// still holds, by `answer` or `hand_up`, else a short text.
func (t *turn) wakeEnd() string {
	var held, gone []string
	for _, id := range t.wakeCases {
		if k, err := t.c.cfg.CaseByID(t.r.Context(), id); err == nil && k.Status != cases.CaseOpen {
			gone = append(gone, strconv.FormatInt(id, 10))
		} else {
			held = append(held, strconv.FormatInt(id, 10))
		}
	}
	line := "This turn holds case " + textutil.AndList(held) + ": end it with `answer` or `hand_up` and its `case_id`, as the wake says."
	switch {
	case len(held) == 0:
		return "No case waits for this turn: " + textutil.AndList(gone) + " is out of your hands. End this turn with a short text."
	case len(gone) > 0:
		return line + " Case " + textutil.AndList(gone) + " is out of your hands."
	}
	return line
}

func (t *turn) readReply(in toolInput) (string, *inverse, error) {
	id, read := t.reader()
	args := map[string]any{"text": in.Text, "choices": in.Choices}
	if id == 0 && t.endsInText() {
		if strings.TrimSpace(in.Text) != "" {
			if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: in.Text}); !ok {
				return "", nil, refuse(http.StatusInternalServerError, "cannot store the message")
			}
		}
		t.readEnded = true
		return "This turn ends.", nil, nil
	}
	if id == 0 {
		t.readEnded = true
		if in.Outcome != factoryd.ReplyAsk && in.Outcome != factoryd.ReplyTell {
			return "This wake ended with " + in.Outcome + ": no human is told. This turn ends.", nil, nil
		}
		if err := t.handOn(strconv.FormatInt(t.wakeRow, 10), in.Outcome, in.Text, args); err != nil {
			t.readEnded = false
			return "", nil, refuse(http.StatusInternalServerError, "cannot open the case of this wake's "+in.Outcome)
		}
		return "This wake ended with " + in.Outcome + ". A read on premium follows before the human sees it. This turn ends.", nil, nil
	}
	ctx := metrics.Detached(t.r.Context())
	if read == 2 && in.Outcome == factoryd.ReplyAsk {
		if _, err := t.askMember(toolInput{Ask: in.Text, Choices: in.Choices}); err != nil {
			return "", nil, err
		}
	}
	second, err := t.c.cfg.ReadWakeReply(ctx, id, in.Outcome, in.Text, args)
	if err != nil {
		t.ask = nil
		return "", nil, err
	}
	t.readEnded = true
	switch {
	case second:
		t.nextRead = id
		return "Read " + strconv.Itoa(read) + " ended with " + in.Outcome + ". A second read on premium follows before the human sees it. This turn ends.", nil, nil
	case read == 2 && in.Outcome == factoryd.ReplyTell:
		if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: in.Text}); !ok {
			return "", nil, refuse(http.StatusInternalServerError, "cannot store the message")
		}
		return "Told the human. This turn ends.", nil, nil
	case read == 2 && in.Outcome == factoryd.ReplyAsk:
		return "Asked the human. This turn ends. " + askOpenRule, nil, nil
	}
	return "Case " + strconv.Itoa(int(id)) + " ended: " + in.Outcome + ". This turn ends.", nil, nil
}

func readReplyTool() chatTool {
	return chatTool{name: "read_reply", title: "End a wake's turn", write: true, check: (*turn).checkReadReply,
		params: map[string]any{"case_id": map[string]any{"type": "integer", "minimum": 1, "description": "the case you read; none in a wake that reads no case"},
			"outcome": map[string]any{"type": "string", "enum": factoryd.ReplyOutcomes()},
			"text":    str("the message or the question the human reads, for tell and ask"),
			"choices": map[string]any{"type": "array", "minItems": 2, "maxItems": factoryd.MaxChoices, "items": map[string]any{"type": "string"},
				"description": "answers the human may press, for ask"}},
		required: []string{"outcome"},
		about:    "End a wake's turn, or the read of a wake's reply, with its outcome.",
		run:      (*turn).readReply}
}
