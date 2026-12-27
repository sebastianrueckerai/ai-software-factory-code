package console

// The console's agents for the context map: the project agent, driven
// through the real chat POST handler with its context, status and
// offered tools assembled by the real code, and the operator model's
// compaction and vision calls. Every store the drive reaches runs on an
// in-memory fixture; a method the drive reaches that no fixture covers
// panics on the nil embedded interface, so a capture that stopped
// exercising the real path fails loudly instead of shipping a different
// context silently.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc/capture"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	agentDocName = "fixture"
	agentDocRepo = "owner/name"
	agentDocUser = "fixture-user"
	agentDocTask = "t-chat-fixture-2026-11"
	agentDocAsk  = "What blocks the staging deploy?"
	// agentDocDay is the day the captures pin: the console's clock reads
	// it, so a page regenerated on another day keeps its bytes.
	agentDocDay = "2026-11-04"
)

// agentDocClock is the console's clock as the captures wire it: the pinned
// day, so the project now's time and every stamp the replay writes stay
// the same bytes.
func agentDocClock() time.Time {
	at, _ := time.Parse("2006-01-02", agentDocDay)
	return at
}

// agentDocThreadClock is the console's clock for a real card's thread: a
// minute past its newest row, so the project now's time names the
// thread's own and stays the same bytes.
func agentDocThreadClock(rows []messenger.ChatMessage) func() time.Time {
	var last time.Time
	for _, r := range rows {
		if r.At.After(last) {
			last = r.At
		}
	}
	at := last.Add(time.Minute)
	return func() time.Time { return at }
}

// AgentDocConsoleIDs are the console agents the map captures.
func AgentDocConsoleIDs() []string {
	return []string{"project-agent", "compact", "vision", "research", "title", "attachment-digest", "read-digest", "tell-read", "plan-question", AgentDocLastCall}
}

// AgentDocLastCall is the page of a case wake's last call, whose capture's
// turn makes its first call before it: the one console capture two calls
// cross the wire for.
const AgentDocLastCall = "case-last-call"

// AgentDocConsoleAnswer is the answer the fake gateway scripts for every
// console agent: plain text, which ends a tool loop and is any look's,
// digest's or title's answer.
func AgentDocConsoleAnswer(string) string { return "The capture runs no tools." }

// AgentDocConsole captures agent id's first model request through the
// real console code against the fake gateway at gwURL, under policy
// version v, and answers the spans the request is made of.
func AgentDocConsole(ctx context.Context, id, gwURL string, v policy.Version, hc *http.Client) ([]agentdoc.Span, error) {
	op := &factoryd.OperatorModel{GatewayURL: gwURL, Token: "agentdoc", HTTP: hc}
	// the fixture names a document repository, so the map holds the document tools
	chat := policy.ChatConfig{}
	if v.Document.Chat != nil {
		chat = *v.Document.Chat
	}
	chat.DocRepo = agentDocRepo
	v.Document.Chat = &chat
	switch id {
	case "project-agent":
		return agentDocChatAgent(ctx, op, v)
	case "compact":
		return agentDocCompact(ctx, op, v)
	case "vision":
		return agentDocVision(ctx, op, v)
	case "research":
		return agentDocResearch(ctx, op, v)
	case "title":
		return agentDocTitle(ctx, op, v)
	case "attachment-digest":
		return agentDocAttachmentDigest(ctx, op, v)
	case "read-digest":
		return agentDocReadDigest(ctx, op, v)
	case "tell-read":
		return agentDocTellRead(ctx, op, v)
	case "plan-question":
		return agentDocPlanQuestion(ctx, op, v)
	case AgentDocLastCall:
		return agentDocLastCall(ctx, op, v)
	}
	return nil, fmt.Errorf("no console agent %s", id)
}

// agentDocChatAgent drives POST /projects/fixture/chat: the real handler
// stores the human's message, assembles the turn's context and offered
// tools, and streams the project agent's first model call. The spans
// come from the same builders reading the same fixture state before the
// drive; the thread is a card's, so no naming call races the capture.
func agentDocChatAgent(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	p := agentDocProject()
	chat := &agentDocChat{thread: messenger.ChatConversation{Number: 1, Login: agentDocUser,
		State: messenger.ThreadActive, TaskID: "t-fixture-card"}}
	c := agentDocConsole(op, chat, v)

	pr := agentDocRequest(ctx, "GET", "/projects/"+agentDocName+"/chat", nil, "")
	pt, ok := c.chatTurn(httptest.NewRecorder(), pr)
	if !ok {
		return nil, fmt.Errorf("the fixture project's turn did not open")
	}
	if _, err := pt.thread(pr, true); err != nil {
		return nil, err
	}
	status, err := pt.snapshot()
	if err != nil {
		return nil, err
	}
	now := status
	images := imagesFact(p)
	if images != "" {
		now += "\n" + images
	}
	f := pt.agentFacts()
	system, err := prompts.Build("project-agent", f)
	if err != nil {
		return nil, err
	}
	defs := pt.offered()

	r, err := agentDocPost(ctx)
	if err != nil {
		return nil, err
	}
	c.chatPost(httptest.NewRecorder(), r)

	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "project, human and autonomy", Symbol: "agentIdentity", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, PerCard: true,
			Text: agentIdentity(f)},
		{Name: "the human's message", Symbol: "(*Console).chatPost", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocAsk},
		{Name: "the project now", Symbol: "agentNow", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: nowMark + agentNow(c.clock(), now, "")},
		{Name: "board status", Symbol: "(*turn).snapshot", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: status},
		{Name: "sandbox images", Symbol: "imagesFact", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: images},
	}
	if images == "" {
		spans = spans[:len(spans)-1]
	}
	spans = append(spans, pt.toolSpans(defs)...)
	return spans, nil
}

// agentDocCompact drives the real compaction on a fixture thread: five
// rows, whose first two turns fold into one summary call.
func agentDocCompact(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	chat := &agentDocChat{thread: messenger.ChatConversation{Number: 1, Login: agentDocUser, State: messenger.ThreadActive}}
	for _, m := range []messenger.ChatMessage{
		{Role: "user", Content: "Set the staging budget to 40 euros."},
		{Role: "assistant", Content: "I set the staging budget to 40 euros; the card waits for your OK."},
		{Role: "user", Content: "The OK is given. File the release note next."},
		{Role: "assistant", Content: "The release note is filed as card #14."},
		{Role: "user", Content: "Good. Keep an eye on the chain."},
	} {
		chat.next++
		m.ID, m.At = chat.next, agentDocClock()
		chat.rows = append(chat.rows, m)
		chat.thread.Messages++
	}
	c := agentDocConsole(op, chat, v)
	r := httptest.NewRequest("POST", "/", nil)
	t := &turn{c: c, r: r.WithContext(ctx), p: agentDocProject(), owner: agentDocUser, conv: 1}
	t.stream(func(string) error { return nil }, nil)
	if _, err := t.compact(agentDocTask, keepTurns); err != nil {
		return nil, err
	}
	rows := liveRows(chat.thread, chat.rows)
	start := tailStart(rows, keepTurns)
	if start == 0 {
		return nil, fmt.Errorf("the fixture thread holds nothing before its tail")
	}
	chunk := chunks(transcript(rows[:start]), compactChunk)
	if len(chunk) != 1 {
		return nil, fmt.Errorf("the fixture thread folds into %d calls, want one", len(chunk))
	}
	system, err := prompts.Build("compact", nil)
	if err != nil {
		return nil, err
	}
	return []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the compaction frame", Symbol: "(*turn).compact", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: "The summary so far:\n(none yet)\n\nThe turns after it:\n"},
		{Name: "the folded turns", Symbol: "transcript", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: chunk[0]},
	}, nil
}

// agentDocVision drives the chat's analyze_image tool on the image the
// human attached to the thread.
func agentDocVision(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	img, err := agentdoc.PNG()
	if err != nil {
		return nil, err
	}
	t := agentDocAttached(ctx, op, v, messenger.ChatAttachment{ID: 7, Conversation: 1, Name: "sizes", FileName: "sizes.png",
		ContentType: "image/png", Bytes: int64(len(img))}, img)
	if _, err := t.lookImage(toolInput{Name: "sizes", Ask: agentDocAsk}); err != nil {
		return nil, err
	}
	return []agentdoc.Span{
		{Name: "the agent's ask", Symbol: "(*turn).lookImage", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocAsk},
		{Name: "the image", Symbol: "(*turn).lookImage", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true,
			Text: "data:image/png;base64," + base64.StdEncoding.EncodeToString(img)},
	}, nil
}

// agentDocTitle drives the naming of a thread the human just opened with
// its first message.
func agentDocTitle(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	const first = "Set the staging budget to 40 euros."
	agentDocConsole(op, &agentDocChat{}, v).nameThread(ctx, agentDocRepo, agentDocUser, 1, agentDocTask, first)
	system, err := prompts.Build("title", factoryd.TitlePrompt)
	if err != nil {
		return nil, err
	}
	return []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the naming rules", Symbol: "factoryd.TitlePrompt", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: factoryd.TitlePrompt},
		{Name: "the thread's first message", Symbol: "(*Console).nameThread", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: first},
	}, nil
}

// agentDocDocument is the document the human attached, which the
// attachment's digest reads.
const agentDocDocument = "Staging budget: 40 EUR a month, raised from 30 on 2026-11-02.\nThe deploy waits on the budget's OK.\n"

// agentDocAttachmentDigest drives the chat's summarize_attachment tool on
// the document the human attached, the ask left to the tool's default.
func agentDocAttachmentDigest(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	t := agentDocAttached(ctx, op, v, messenger.ChatAttachment{ID: 8, Conversation: 1, Name: "budget", FileName: "budget.txt",
		ContentType: "text/plain", Bytes: int64(len(agentDocDocument))}, []byte(agentDocDocument))
	if _, err := t.summarizeAttachment(toolInput{Name: "budget"}); err != nil {
		return nil, err
	}
	return []agentdoc.Span{
		{Name: "the digest's message", Symbol: "factoryd.DigestMessage", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: factoryd.DigestMessage(documentDigestAsk, agentDocDocument)},
		{Name: "the default ask", Symbol: "documentDigestAsk", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: documentDigestAsk},
		{Name: "the document", Symbol: "(*turn).summarizeAttachment", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocDocument},
	}, nil
}

// agentDocPage is the web page the read's digest reads.
const agentDocPage = "Release notes 4.2\n\nThe staging deploy now waits for its budget's OK before it starts.\n"

// agentDocWeb serves the web read the fixture page.
type agentDocWeb struct{ Web }

func (agentDocWeb) Scrape(context.Context, string, string) (string, error) { return agentDocPage, nil }

// agentDocReadDigest drives the chat's web_scrape read, whose page goes
// into one digest call, the ask left to the read's default.
func agentDocReadDigest(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	t := agentDocAttached(ctx, op, v, messenger.ChatAttachment{}, nil)
	t.c.cfg.Web = agentDocWeb{}
	if _, err := t.webScrape(toolInput{URL: "https://example.org/release-notes"}); err != nil {
		return nil, err
	}
	return []agentdoc.Span{
		{Name: "the digest's message", Symbol: "factoryd.DigestMessage", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: factoryd.DigestMessage(pageDigestAsk, agentDocPage)},
		{Name: "the default ask", Symbol: "pageDigestAsk", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: pageDigestAsk},
		{Name: "the page", Symbol: "(*turn).webScrape", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocPage},
	}, nil
}

// agentDocAttached is a turn of the fixture human on a thread that holds
// att, whose bytes body the attachment store keeps, under the project's
// chat config as the turn reads it.
func agentDocAttached(ctx context.Context, op *factoryd.OperatorModel, v policy.Version, att messenger.ChatAttachment, body []byte) *turn {
	chat := &agentDocChat{thread: messenger.ChatConversation{Number: 1, Login: agentDocUser, State: messenger.ThreadActive}}
	if att.Name != "" {
		chat.atts = []messenger.ChatAttachment{att}
	}
	c := agentDocConsole(op, chat, v)
	c.cfg.Timelines = agentDocObjects{fmt.Sprintf("attachments/%d/%d", att.Conversation, att.ID): body}
	p := agentDocProject()
	t := &turn{c: c, r: httptest.NewRequest("POST", "/", nil).WithContext(ctx), p: p, owner: agentDocUser, conv: 1, task: agentDocTask,
		cfg: v.Document.ChatOf(v.Projects[p.Name])}
	t.stream(func(string) error { return nil }, nil)
	return t
}

// agentDocObjects is the attachment store: each object's body by its key.
type agentDocObjects map[string][]byte

func (o agentDocObjects) Get(_ context.Context, key string) ([]byte, error) { return o[key], nil }
func (agentDocObjects) Put(context.Context, string, []byte) error {
	return errors.New("the capture stores nothing")
}
func (agentDocObjects) Delete(context.Context, string) error {
	return errors.New("the capture deletes nothing")
}

// agentDocQuestion is the project agent's question to the researcher.
const agentDocQuestion = "Which file sets the staging deploy's budget, and what does it hold?"

// agentDocResearch drives the chat's research loop on one question of the
// project agent's: the researcher's brief and the reads it may drive are
// the loop's own assembly, and the fixture answer, a report with no tool
// call, ends the loop after its first call.
func agentDocResearch(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	t := agentDocAttached(ctx, op, v, messenger.ChatAttachment{}, nil)
	c := t.c
	if _, _, err := t.research(agentDocQuestion); err != nil {
		return nil, err
	}
	system, err := prompts.Build("research", "")
	if err != nil {
		return nil, err
	}
	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "the agent's question", Symbol: "(*turn).researchTool", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocQuestion},
	}
	for _, name := range researchTools() {
		tool, ok := c.chatTool(name)
		if !ok {
			return nil, fmt.Errorf("the research tool %s is none of the chat's tools", name)
		}
		spans = append(spans, agentdoc.Span{Name: "tool " + name, Symbol: "researchTools", Kind: agentdoc.KindBuilder,
			Place: agentdoc.PlaceTools, Text: agentDocJSON(tool.def(false)), Tier: agentdoc.TierCore})
	}
	return spans, nil
}

// agentDocCaseID is the case the wake captures hold, of the fixture card.
const agentDocCaseID = 7

// agentDocTell is the text a wake chose to tell the human, which the read
// on premium judges.
const agentDocTell = "Card #14 waits for the staging budget's OK since 2026-11-02; its deploy has not started."

// agentDocTellRead drives the read on premium of a wake's tell: the
// Waker's turn on the wake reply case, its text the read's own statement
// (replyStatement) over the wake's decision.
func agentDocTellRead(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	k := cases.Case{ID: agentDocCaseID, TaskID: "t-fixture-card", Repository: agentDocRepo, Kind: casekinds.CaseWakeReply, StateKey: "1",
		Status: cases.CaseOpen, OwnerRung: 2, Problem: agentDocTell}
	w, err := agentDocWaking(ctx, op, v, k, 1)
	if err != nil {
		return nil, err
	}
	w.c.cfg.WakeReplyRead = func(context.Context, int64) (int, error) { return 2, nil }
	w.c.cfg.WakeReplyFirstRead = func(context.Context, int64) (cases.CaseStep, error) {
		return cases.CaseStep{Decision: factoryd.ReplyTell, Found: agentDocTell}, nil
	}
	w.c.cfg.ReadWakeReply = func(context.Context, int64, string, string, map[string]any) (bool, error) { return false, nil }
	text, err := w.c.replyStatement(ctx, k.ID)
	if err != nil {
		return nil, err
	}
	spans, err := w.firstCall(ctx, text, agentdoc.Span{Name: "the read's statement", Symbol: "(*Console).replyStatement", Kind: agentdoc.KindBuilder,
		Place: agentdoc.PlaceUser, Text: text})
	if err != nil {
		return nil, err
	}
	return append(spans, agentdoc.Span{Name: "the wake's tell", Symbol: "Config.WakeReplyFirstRead", Kind: agentdoc.KindFixture,
		Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocTell}), nil
}

// agentDocPlanQuestion drives a case's wake on a plan's question: the
// Waker's turn on the plan question case, whose choices hand_up's
// recommended answer offers.
func agentDocPlanQuestion(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	k := cases.Case{ID: agentDocCaseID, TaskID: "t-fixture-plan", Repository: agentDocRepo, Kind: casekinds.CasePlanQuestion, StateKey: "1",
		Status: cases.CaseOpen, OwnerRung: 2, Problem: "Plan revision 1 asks: How often does the checker probe a site?",
		Facts: map[string]any{"choices": []any{"30 seconds", "60 seconds", "5 minutes"}}}
	w, err := agentDocWaking(ctx, op, v, k, 1)
	if err != nil {
		return nil, err
	}
	text, turnLine := agentDocWakeText(w, k)
	return w.firstCall(ctx, text, agentDocWakeSpans(text, turnLine)...)
}

// agentDocLastCall drives a case wake's last call: the Waker's turn on a
// case whose first call ends in text with the case still open, so the turn
// makes its last call on the wake's text and the turn's trace, offering
// the case's two ends alone.
func agentDocLastCall(ctx context.Context, op *factoryd.OperatorModel, v policy.Version) ([]agentdoc.Span, error) {
	k := cases.Case{ID: agentDocCaseID, TaskID: "t-fixture-card", Repository: agentDocRepo, Kind: casekinds.CaseGateStop, StateKey: "1",
		Status: cases.CaseOpen, OwnerRung: 2, Problem: "The gate stopped: the review found the same fault twice."}
	w, err := agentDocWaking(ctx, op, v, k, 2)
	if err != nil {
		return nil, err
	}
	text, turnLine := agentDocWakeText(w, k)
	t := w.t
	system, err := prompts.Build(t.step(), t.agentFacts())
	if err != nil {
		return nil, err
	}
	t.wakeStatement = text
	t.traced("you wrote: " + AgentDocConsoleAnswer(AgentDocLastCall))
	trace := t.trace[0]
	msgs := t.lastCall(factoryd.SystemMessage(system), endedInText)
	if err := w.c.StartWake(ctx, agentDocName, agentDocUser, 1, kernel.EventCaseClimbed, text, []string{k.TaskID}, k.ID); err != nil {
		return nil, err
	}
	spans := append([]agentdoc.Span{
		agentDocStanding(system),
		{Name: "project, human and autonomy", Symbol: "agentIdentity", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, PerCard: true,
			Text: agentIdentity(t.agentFacts())},
		{Name: "the last call's message", Symbol: "(*turn).lastCall", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: msgs[1].Content},
		{Name: "why the turn ends", Symbol: "endedInText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: endedInText},
		{Name: fmt.Sprintf("the turn's trace, each line cut at %d bytes, %d KiB in all", traceCut, endTrace>>10), Symbol: "(*turn).traced",
			Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: trace},
	}, agentDocWakeSpans(text, turnLine)...)
	return append(spans, t.toolSpans(t.offered())...), nil
}

// agentDocWake is a wake capture's fixture: the Console on one thread of
// the fixture human, a turn built the Waker's way beside the one StartWake
// runs, which the spans read, and the case the wake holds.
type agentDocWake struct {
	c *Console
	t *turn
	k cases.Case
}

// agentDocWaking wires the wake of case k, open at rung 2 until the thread
// holds calls replies of the agent, then withdrawn, so the turn ends after
// the calls the page shows.
func agentDocWaking(ctx context.Context, op *factoryd.OperatorModel, v policy.Version, k cases.Case, calls int) (*agentDocWake, error) {
	chat := &agentDocChat{thread: messenger.ChatConversation{Number: 1, Login: agentDocUser, State: messenger.ThreadActive}}
	c := agentDocConsole(op, chat, v)
	c.cfg.ChatToken = func(kernel.Project) string { return "agentdoc" }
	c.cfg.RungTwoChoices = func(context.Context, int64) (takes, humans []cases.QuestionChoice, err error) { return nil, nil, nil }
	c.cfg.CaseByID = func(context.Context, int64) (cases.Case, error) {
		got := k
		if chat.replies() >= calls {
			got.Status = cases.CaseWithdrawn
		}
		return got, nil
	}
	t, err := c.wakeTurn(ctx, agentDocProject(), agentDocUser, 1)
	if err != nil {
		return nil, err
	}
	t.a.birth, t.wakeCases = kernel.EventCaseClimbed, []int64{k.ID}
	return &agentDocWake{c: c, t: t, k: k}, nil
}

// agentDocWakeText is the Waker's text of a wake on case k, its first line
// the turn's time (factoryd.CaseTurnLine), and that line.
func agentDocWakeText(w *agentDocWake, k cases.Case) (text, turnLine string) {
	turnLine = factoryd.CaseTurnLine(w.t.caseTime)
	return "Wake: 1 case waits for the factory agent: #14. " + turnLine + "\n#14: " + k.Problem, turnLine
}

// agentDocWakeSpans are the wake's text and its turn's time inside it.
func agentDocWakeSpans(text, turnLine string) []agentdoc.Span {
	return []agentdoc.Span{
		{Name: "the wake's text", Symbol: "(*Console).StartWake", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: text},
		{Name: "the turn's time", Symbol: "factoryd.CaseTurnLine", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: turnLine},
	}
}

// firstCall drives the wake on text through StartWake and answers the
// spans of its first call: the turn's profile and facts, the wake's row
// with the project now at its tail, and the offered tools, with more, the
// spans of the wake's text.
func (w *agentDocWake) firstCall(ctx context.Context, text string, more ...agentdoc.Span) ([]agentdoc.Span, error) {
	t := w.t
	status, err := t.snapshot()
	if err != nil {
		return nil, err
	}
	f := t.agentFacts()
	system, err := prompts.Build(t.step(), f)
	if err != nil {
		return nil, err
	}
	defs := t.offered()
	if err := w.c.StartWake(ctx, agentDocName, agentDocUser, 1, kernel.EventCaseClimbed, text, []string{w.k.TaskID}, w.k.ID); err != nil {
		return nil, err
	}
	now := status
	if images := imagesFact(t.p); images != "" {
		now += "\n" + images
	}
	spans := append([]agentdoc.Span{
		agentDocStanding(system),
		{Name: "project, human and autonomy", Symbol: "agentIdentity", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, PerCard: true,
			Text: agentIdentity(f)},
		{Name: "the project now", Symbol: "agentNow", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: nowMark + agentNow(w.c.clock(), now, "")},
		{Name: "board status", Symbol: "(*turn).snapshot", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: status},
		{Name: "sandbox images", Symbol: "imagesFact", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: imagesFact(t.p)},
	}, more...)
	return append(spans, t.toolSpans(defs)...), nil
}

// toolSpans are the spans of the tools defs the turn offers, each with its
// tier in the turn's request.
func (t *turn) toolSpans(defs []factoryd.OperatorTool) []agentdoc.Span {
	var spans []agentdoc.Span
	for _, d := range defs {
		spans = append(spans, agentdoc.Span{Name: "tool " + d.Name, Symbol: "(*turn).offered",
			Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceTools, Text: agentDocJSON(d), Tier: t.tier(d.Name)})
	}
	return spans
}

// agentDocProject is the fixture project: a coder project the human
// writes, with a namespace its tools may read.
func agentDocProject() kernel.Project {
	return kernel.Project{Name: agentDocName, Repository: agentDocRepo, Agents: policy.AgentsCoder,
		Objects: policy.ObjectsSeed, File: true, Namespaces: []string{"fixture-ns"}}
}

// agentDocConsole wires the fixture Console: every store the drive
// reaches is an in-memory fixture over an empty board, and every door
// factoryd wires that gates a chat tool is set, so the tools offered are
// production's. The capture runs none of them.
func agentDocConsole(op *factoryd.OperatorModel, chat Chat, v policy.Version) *Console {
	return agentDocConsoleAt(agentDocClock, op, chat, v)
}

// agentDocConsoleAt is agentDocConsole under the clock the capture pins.
func agentDocConsoleAt(clock func() time.Time, op *factoryd.OperatorModel, chat Chat, v policy.Version) *Console {
	noTool := errors.New("the capture runs no tools")
	return &Console{turns: newTurnGate(), stops: newStopGate(), ended: make(chan struct{}), clock: clock, cfg: Config{
		Chat: chat, Operator: op, Policies: agentDocPolicies{v}, Projects: agentDocProjects{},
		Writers: func(context.Context) (string, map[string][]string, error) {
			return agentDocRepo, map[string][]string{agentDocRepo: {agentDocUser}}, nil
		},
		Writes:    func(context.Context, string, string) (bool, error) { return true, nil },
		Tasks:     agentDocTasks{},
		Events:    agentDocEvents{},
		Costs:     agentDocCosts{},
		Approvals: agentDocApprovals{},
		CaseDesk:  func(context.Context, string) (factoryd.CaseDesk, error) { return factoryd.CaseDesk{}, nil },
		PoolDrawn: func(context.Context, string, time.Time) (policy.Draw, error) { return policy.Draw{}, nil },
		Steer:     func(context.Context, string, string, string) error { return noTool },
		RequestImage: func(context.Context, string, string, string, string, string, func(string) error) (factoryd.ImageAsk, error) {
			return factoryd.ImageAsk{}, noTool
		},
		GitHubSync: func(context.Context, string, string) (string, error) { return "", noTool },
		Web:        struct{ Web }{},
		Mirrors:    agentDocMirrors{},
		Routines:   agentDocRoutines{},
	}}
}

// agentDocRequest is a request of the fixture human on the fixture
// project: the session rides the context, no cookie is forged.
func agentDocRequest(ctx context.Context, method, target string, body *bytes.Buffer, contentType string) *http.Request {
	var r *http.Request
	if body != nil {
		r = httptest.NewRequest(method, target, body)
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	r.SetPathValue("name", agentDocName)
	return r.WithContext(context.WithValue(ctx, ctxKey{}, &session{user: agentDocUser}))
}

// agentDocPost is the human's chat message as the console's client
// sends it: one multipart form.
func agentDocPost(ctx context.Context) (*http.Request, error) {
	var b bytes.Buffer
	f := multipart.NewWriter(&b)
	if err := f.WriteField("message", agentDocAsk); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return agentDocRequest(ctx, "POST", "/projects/"+agentDocName+"/chat", &b, f.FormDataContentType()), nil
}

// agentDocStanding is the span of what p's profile joins before its
// facts: the forms, the chunks and the paragraph, and the blank line Build
// puts before the facts.
func agentDocStanding(p prompts.Prompt) agentdoc.Span {
	text := p.Standing()
	if text != "" && p.Facts() != "" {
		text += "\n\n"
	}
	return agentdoc.Span{Name: "the profile's texts", Symbol: "prompts.Build", Kind: agentdoc.KindBuilder,
		Place: agentdoc.PlaceSystem, Text: text}
}

// agentDocJSON is v as it sits inside a marshalled request body; a value
// that will not marshal matches nothing and fails the capture.
func agentDocJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// agentDocChat is the chat store the drives run on: one thread and its
// rows in memory, ChatMessages answering the newest limit oldest first
// as the store does.
type agentDocChat struct {
	Chat
	thread messenger.ChatConversation
	rows   []messenger.ChatMessage
	atts   []messenger.ChatAttachment
	next   int64
}

// replies counts the thread's rows of the agent.
func (s *agentDocChat) replies() int {
	n := 0
	for _, r := range s.rows {
		if r.Role == "assistant" {
			n++
		}
	}
	return n
}

// ChatIntake: the drives' project keeps its intake open.
func (s *agentDocChat) ChatIntake(context.Context, string) (factoryd.IntakeRow, bool, error) {
	return factoryd.IntakeRow{}, false, nil
}

func (s *agentDocChat) EnsureChatTask(context.Context, string, string, float64, time.Time) (kernel.Task, error) {
	return kernel.Task{ID: agentDocTask, Kind: kernel.KindChat, Status: "running"}, nil
}

func (s *agentDocChat) AddChatMessage(_ context.Context, _ string, _ string, m messenger.ChatMessage) (int64, error) {
	s.next++
	m.ID, m.At = s.next, agentDocClock()
	s.rows = append(s.rows, m)
	s.thread.Messages++
	return m.ID, nil
}

func (s *agentDocChat) AddAsk(ctx context.Context, repository, login string, m messenger.ChatMessage, _ messenger.PokeDelivery) (int64, error) {
	return s.AddChatMessage(ctx, repository, login, m)
}

func (s *agentDocChat) ChatMessages(context.Context, string, string, int64, int) ([]messenger.ChatMessage, error) {
	rows := s.rows
	if len(rows) > chatContextMax {
		rows = rows[len(rows)-chatContextMax:]
	}
	return rows, nil
}

func (s *agentDocChat) ChatOpenQuestion(context.Context, string, string, int64) (string, bool, error) {
	return "", false, nil
}

func (s *agentDocChat) ChatAsks(context.Context, string, string) ([]messenger.ChatAsk, error) {
	return nil, nil
}

func (s *agentDocChat) OpenChatAsks(context.Context, string, string) ([]messenger.ChatMessage, error) {
	return nil, nil
}

func (s *agentDocChat) PendingProposals(context.Context, string, string, time.Time) ([]messenger.ChatMessage, error) {
	return nil, nil
}

func (s *agentDocChat) DropHumanTimers(context.Context, string, string, int64) error {
	return nil
}

func (s *agentDocChat) LiveAskBinds(context.Context, string, string, int64, time.Time) ([]messenger.ChatProposal, error) {
	return nil, nil
}

func (s *agentDocChat) ChatAttachments(context.Context, string, string, int64) ([]messenger.ChatAttachment, error) {
	return s.atts, nil
}

func (s *agentDocChat) ModelTitle(context.Context, string, string, int64, string, string) (bool, error) {
	return true, nil
}

func (s *agentDocChat) CurrentConversation(context.Context, string, string) (int64, error) {
	return s.thread.Number, nil
}

func (s *agentDocChat) Conversation(context.Context, string, string, int64) (messenger.ChatConversation, bool, error) {
	return s.thread, true, nil
}

func (s *agentDocChat) ProjectMonthSpend(context.Context, string, time.Time) (kernel.ProjectSpend, error) {
	return kernel.ProjectSpend{}, nil
}

func (s *agentDocChat) ThreadTokens(context.Context, string, time.Time) (int, error) {
	return 0, nil
}

func (s *agentDocChat) SaveSummary(context.Context, string, string, int64, messenger.ThreadSummary) error {
	return nil
}

type agentDocPolicies struct{ v policy.Version }

func (p agentDocPolicies) CurrentPolicy(context.Context) (policy.Version, bool, error) {
	return p.v, true, nil
}

type agentDocProjects struct{}

func (agentDocProjects) Projects(context.Context) ([]kernel.Project, error) {
	return []kernel.Project{agentDocProject()}, nil
}

type agentDocTasks struct{ Tasks }

func (agentDocTasks) OpenPlans(context.Context, string) ([]kernel.Task, error) { return nil, nil }

func (agentDocTasks) Task(context.Context, string) (kernel.Task, bool, error) {
	return kernel.Task{}, false, nil
}

func (agentDocTasks) BoardTasks(context.Context, string) ([]cardfaces.BoardTask, error) {
	return nil, nil
}

func (agentDocTasks) FinishedTasks(context.Context, factoryd.FinishedQuery) ([]cardfaces.BoardTask, int, error) {
	return nil, 0, nil
}

type agentDocEvents struct{ Events }

func (agentDocEvents) NewestTaskEvents(context.Context, []string) (map[string]kernel.Event, error) {
	return nil, nil
}

// TaskEventsOfKind: the fixture chat's budget was never spent nor funded.
func (agentDocEvents) TaskEventsOfKind(context.Context, string, string, int) ([]kernel.Event, error) {
	return nil, nil
}

func (agentDocEvents) ClosedAsks(context.Context, []string) (map[string]factoryd.ClosedAsk, error) {
	return nil, nil
}

// agentDocCosts seats the cost stores on zeros; the Costs interface
// carries a method of its own name, so it cannot be embedded.
type agentDocCosts struct{}

func (agentDocCosts) Costs(context.Context, time.Time, time.Time) (policy.Costs, error) {
	return policy.Costs{}, nil
}

func (agentDocCosts) Enforced(context.Context, time.Time) (policy.Enforced, error) {
	return policy.Enforced{}, nil
}

func (agentDocCosts) DaySpend(context.Context, time.Time) (float64, error) { return 0, nil }

func (agentDocCosts) PremiumMonthSpend(context.Context, time.Time) (float64, error) {
	return 0, nil
}

func (agentDocCosts) ModelCalls(context.Context, string) ([]policy.ModelCall, error) {
	return nil, nil
}

func (agentDocCosts) TaskLines(context.Context, string) ([]policy.CostLine, error) { return nil, nil }

func (agentDocCosts) CallTotals(context.Context, []string) (map[string]policy.CallTotals, error) {
	return nil, nil
}

func (agentDocCosts) PlanAccount(context.Context, string, plans.Plan) (factoryd.PlanAccount, error) {
	return factoryd.PlanAccount{}, nil
}

// agentDocMirrors: the fixture project keeps no GitHub export.
type agentDocMirrors struct{ Mirrors }

func (agentDocMirrors) Mirror(context.Context, string, string) (factoryd.Mirror, bool, error) {
	return factoryd.Mirror{}, false, nil
}

// agentDocRoutines: the fixture project runs no routine.
type agentDocRoutines struct{ Routines }

func (agentDocRoutines) Views(context.Context, string) ([]upkeep.RoutineView, error) {
	return nil, nil
}

type agentDocApprovals struct{ Approvals }

func (agentDocApprovals) ApprovalRequests(context.Context, string) ([]kernel.ApprovalRequest, error) {
	return nil, nil
}

// AgentDocConsoleIDsOfMoment answers the moments a console agent's
// whole-request files cover.
var agentDocConsoleMoments = map[string][]string{"project-agent": {"card-thread"}}

// AgentDocConsoleMoment captures one moment of a console agent from a real
// card: the project agent's turn on the card's thread, the context the
// turn itself assembles — its rows replayed with their tool calls, the
// human's message that started it — sent whole through the real client.
// The console's pinned clock keeps the stamps the same bytes.
func AgentDocConsoleMoment(ctx context.Context, id, moment string, v policy.Version, hc *http.Client, card capture.ContextFixture) ([]agentdoc.Span, agentdoc.Recorded, error) {
	if !slices.Contains(agentDocConsoleMoments[id], moment) {
		return nil, agentdoc.Recorded{}, fmt.Errorf("no moment %s of %s", moment, id)
	}
	if card.Thread == nil {
		return nil, agentdoc.Recorded{}, fmt.Errorf("the card holds no thread")
	}
	th := card.Thread
	g := agentdoc.NewGateway(AgentDocConsoleAnswer(id))
	defer g.Close()
	op := &factoryd.OperatorModel{GatewayURL: g.URL, Token: "agentdoc", HTTP: hc}
	conv := messenger.ChatConversation{Number: th.Conversation, Login: th.Login, State: messenger.ThreadActive, TaskID: card.Card.ID, Summary: th.Summary}
	chat := newAgentDocCardChat(conv, th.Rows)
	c := agentDocConsoleAt(agentDocThreadClock(th.Rows), op, chat, v)
	p := agentDocProject()
	if _, err := chat.AddChatMessage(ctx, p.Repository, agentDocUser, messenger.ChatMessage{Role: "user", Content: agentDocAsk}); err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	pr := agentDocRequest(ctx, "GET", "/projects/"+agentDocName+"/chat", nil, "")
	pt, ok := c.chatTurn(httptest.NewRecorder(), pr)
	if !ok {
		return nil, agentdoc.Recorded{}, fmt.Errorf("the card's thread did not open a turn")
	}
	if err := pt.begin(); err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	pt.presetCompact(agentDocTask)
	msgs, err := pt.context()
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	status, err := pt.snapshot()
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	f := pt.agentFacts()
	system, err := prompts.Build("project-agent", f)
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	defs := pt.offered()
	if _, err := op.Stream(ctx, agentDocTask, pt.model(), pt.threadRef(), factoryd.OperatorTokens, msgs, defs, false, func(string) {}, nil); err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	recs := g.Bodies()
	if len(recs) != 1 {
		return nil, agentdoc.Recorded{}, fmt.Errorf("%d calls crossed the wire, want one", len(recs))
	}
	last := msgs[len(msgs)-1].Content
	block := last[strings.LastIndex(last, nowMark+"The project now:\n"):]
	spans := []agentdoc.Span{
		agentDocStanding(system),
		{Name: "project, human and autonomy", Symbol: "agentIdentity", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, PerCard: true,
			Text: agentIdentity(f)},
		{Name: "the project now", Symbol: "agentNow", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: block},
		{Name: "board status", Symbol: "(*turn).snapshot", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: status},
		{Name: "sandbox images", Symbol: "imagesFact", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: imagesFact(p)},
	}
	for _, om := range msgs[1:] {
		text := om.Content + callsText(om.ToolCalls)
		if before, _, ok := strings.Cut(text, block); ok {
			text = before
		}
		if text == "" {
			continue
		}
		spans = append(spans, agentdoc.Span{Name: "the thread's row", Symbol: "(*turn).replay", Kind: agentdoc.KindFixture,
			Place: agentdoc.PlaceUser, PerCard: true, Text: text})
	}
	spans = append(spans, pt.toolSpans(defs)...)
	return spans, recs[0], nil
}

// callsText is the wire's own bytes of the calls a replayed row made, as
// the decoded request joins them under its content.
func callsText(calls []factoryd.OperatorCall) string {
	if len(calls) == 0 {
		return ""
	}
	var texts []string
	for _, c := range calls {
		b, err := c.MarshalJSON()
		if err != nil {
			continue
		}
		texts = append(texts, string(b))
	}
	return strings.Join(texts, "\n")
}

// agentDocCardChat is the chat store over a real card's thread: the
// conversation and its rows as the export kept them.
type agentDocCardChat struct {
	agentDocChat
}

func newAgentDocCardChat(conv messenger.ChatConversation, rows []messenger.ChatMessage) *agentDocCardChat {
	c := &agentDocCardChat{}
	c.thread, c.rows = conv, rows
	c.thread.Messages = int64(len(rows))
	return c
}
