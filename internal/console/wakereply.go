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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// A wake turn that ends in text opens a case. The project agent reads it in
// a turn of its own, on big; an outcome that goes to the human (ask or tell)
// is read once more on premium, which may handle it instead.

// replyOpens reports whether a turn's last reply, a plain row, opens a case:
// a turn the Waker started that is no case's own turn, no reader's and no
// timer wake's: a timer that found nothing to do ends without a read.
func (t *turn) replyOpens(row messenger.ChatMessage) bool {
	return t.a.wake && !t.a.caseWake() && t.a.birth != factoryd.WakeTimer && t.c.cfg.OpenWakeReply != nil && row.Kind == "" && len(row.ToolCalls) == 0 && strings.TrimSpace(row.Content) != ""
}

// openReply opens the case of reply row id and, once the turn is done,
// starts its first read.
func (t *turn) openReply(id int64, text string) {
	ctx := context.WithoutCancel(t.r.Context())
	caseID, err := t.c.cfg.OpenWakeReply(ctx, t.a.chatTask, strconv.FormatInt(id, 10), text)
	if err != nil {
		log.Printf("console: the case of a wake's reply on %s: %v", t.p.Name, err)
		return
	}
	t.nextRead = caseID
}

// startRead starts the read of case id as a wake turn on the thread.
func (t *turn) startRead() {
	id := t.nextRead
	t.nextRead = 0
	if id == 0 {
		return
	}
	go func() {
		ctx := context.WithoutCancel(t.r.Context())
		text, err := t.c.replyStatement(ctx, id, t.a.level)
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
		v, _ := c.inForce(ctx)
		level := policy.AutonomyManual
		if pc, ok := v.Projects[p.Name]; ok {
			level = pc.AutonomyState()
		}
		log.Printf("case %d: its read runs again after a restart", k.ID)
		go func() {
			ctx := context.WithoutCancel(ctx)
			text, err := c.replyStatement(ctx, k.ID, level)
			if err == nil {
				err = c.StartWake(ctx, p.Name, login, conv, kernel.EventCaseClimbed, text, nil, k.ID)
			}
			if err != nil {
				log.Printf("console: the read of case %d on %s: %v", k.ID, p.Name, err)
			}
		}()
	}
}

// replyStatement is what the reader of case id receives.
func (c *Console) replyStatement(ctx context.Context, id int64, level string) (string, error) {
	k, err := c.cfg.CaseByID(ctx, id)
	if err != nil {
		return "", err
	}
	read, err := c.cfg.WakeReplyRead(ctx, id)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Case %d: a wake turn of this project's chat ended with the text below. No human has read it. The project is at autonomy level %s.\n\n%s\n\n", id, level, k.Problem)
	b.WriteString("Read it and act with your tools, as that level lets you. Then end the case with `read_reply`, its `case_id` and one outcome:\n")
	b.WriteString("- handled: you acted, or the text needs nothing more.\n- nothing: the text says nothing a human or a tool needs.\n- tell: a human must read it. Put the message in `text`.\n- ask: a human must decide. Put the question in `text` and two to four answers in `choices`.\n")
	if read == 2 {
		first, err := c.cfg.WakeReplyFirstRead(ctx, id)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\nThis is the second read, on premium. The first read chose %s: %s\nHandle it yourself if you can, or end with the outcome you judge right.\n", first.Decision, first.Found)
	} else {
		b.WriteString("\nThis is the first read. An ask or a tell is read once more by a stronger reader before it reaches the human.\n")
	}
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

// readerRefusal is the refusal of a tool a first read may not run: its
// outcome goes through `read_reply`, so the second read sees it before a human.
func (t *turn) readerRefusal(name string) string {
	if _, read := t.reader(); read != 1 {
		return ""
	}
	switch name {
	case "ask", "escalate", "attach_analysis":
		return "Refused: this is a first read, and a question to the human goes through `read_reply` with outcome ask, which a stronger reader reads before the human does."
	}
	return ""
}

// checkReadReply is read_reply's check: the case the turn reads, an outcome
// of the list, and the text and choices a human reads.
func (t *turn) checkReadReply(in *toolInput) error {
	id, _ := t.reader()
	if id == 0 {
		return refuse(http.StatusConflict, "No wake reply case is open in this turn: `read_reply` ends the read of a wake's reply, in the turn that reads it.")
	}
	if in.CaseID != id {
		return refuse(http.StatusBadRequest, fmt.Sprintf("`case_id`: the case this turn reads is %d.", id))
	}
	if !slices.Contains(factoryd.ReplyOutcomes(), in.Outcome) {
		return refuse(http.StatusBadRequest, fmt.Sprintf("`outcome`: one of %s.", strings.Join(factoryd.ReplyOutcomes(), ", ")))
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

func (t *turn) readReply(in toolInput) (string, *inverse, error) {
	id, read := t.reader()
	ctx := context.WithoutCancel(t.r.Context())
	if read == 2 && in.Outcome == factoryd.ReplyAsk {
		if _, err := t.askMember(toolInput{Ask: in.Text, Choices: in.Choices}); err != nil {
			return "", nil, err
		}
	}
	second, err := t.c.cfg.ReadWakeReply(ctx, id, in.Outcome, in.Text, map[string]any{"text": in.Text, "choices": in.Choices})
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
	return chatTool{name: "read_reply", title: "End the read of a wake's reply", write: true, check: (*turn).checkReadReply,
		params: map[string]any{"case_id": map[string]any{"type": "integer", "minimum": 1, "description": "the case you read"},
			"outcome": map[string]any{"type": "string", "enum": factoryd.ReplyOutcomes()},
			"text":    str("the message or the question the human reads, for tell and ask"),
			"choices": map[string]any{"type": "array", "minItems": 2, "maxItems": factoryd.MaxChoices, "items": map[string]any{"type": "string"},
				"description": "answers the human may press, for ask"}},
		required: []string{"case_id", "outcome"},
		about:    "End the read of a wake's reply with its outcome.",
		run:      (*turn).readReply}
}

// isReader reports whether the turn reads a wake's reply, the one turn that
// holds read_reply.
func (t *turn) isReader() bool {
	id, _ := t.reader()
	return id != 0
}
