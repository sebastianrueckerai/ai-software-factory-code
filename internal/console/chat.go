package console

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The project agent (architecture 5.7): a tool-calling loop that operates
// one project as the human who chats, through the console's own actions.

const (
	chatHistory    = 100              // messages GET answers
	chatTTL        = 30 * time.Minute // a proposal's and an undo's life, not an ask binding's
	chatMessageMax = 8 << 10
	chatViewMax    = 4 << 10 // the view field a chat's POST carries
	// the composer's images and documents: how many ride one message,
	// each one's size cap, and the whole post's room (four of each, the
	// text and the multipart overhead) the reader stops at
	chatImageMax   = 4
	chatImageBytes = policy.MaxLookBytes
	chatDocMax     = 4
	chatDocBytes   = 32 << 20
	chatPostRoom   = 168 << 20
)

// chatWindow bounds each write of a chat stream: longer than a model
// call, during which the stream writes nothing.
var chatWindow = factoryd.OperatorTimeout + time.Minute

// keep stores a proposal (kind proposal) or an applied action's undo
// (kind undo) of tool with args for the human on the project, for
// chatTTL under a fresh token, and answers the row stored, and forgets
// the expired ones but a used proposal; its Token "" when the store
// fails. A proposal holds what its call captured beside its arguments,
// an undo nothing, and an ask binding is stored by askBinding, which
// carries a set_pool offer's capture the same way and no expiry.
func (t *turn) keep(kind, tool string, args json.RawMessage, description string) messenger.ChatProposal {
	p := messenger.ChatProposal{Token: randomToken(), Kind: kind, Repository: t.p.Repository, Login: t.owner,
		Tool: tool, Args: args, Description: description, ExpiresAt: time.Now().Add(chatTTL), Conversation: t.conv}
	if kind == "proposal" {
		p.Pool = t.pool
	}
	t.pool = nil
	p.Token = t.store(p)
	return p
}

// store puts row p, which answers its token; "" when the store fails. A
// row with no ExpiresAt, an ask's binding, never expires.
func (t *turn) store(p messenger.ChatProposal) string {
	ctx := metrics.Detached(t.r.Context())
	if _, err := t.c.cfg.Chat.PurgeProposals(ctx, time.Now()); err != nil {
		log.Printf("console: the chat's proposals: %v", err)
	}
	if err := t.c.cfg.Chat.PutProposal(ctx, p); err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.a.s.user, t.p.Repository, err)
		return ""
	}
	return p.Token
}

// take uses the human's token of kind on the project once: 404 for one
// unknown, used, expired, another project's or of the other kind, 403 for
// another human's, which stays.
func (t *turn) take(kind, token string) (messenger.ChatProposal, error) {
	p, err := t.c.cfg.Chat.TakeProposal(t.r.Context(), kind, token, t.p.Repository, t.a.s.user, time.Now())
	return p, t.proposalRefusal(err)
}

// peek is take's row read without the spend: the stored proposal of kind
// under token for the human on the project, unused and unexpired, with
// take's refusals for every other row. A correction is judged against it
// before its token is taken, so a wrong one leaves the proposal usable.
func (t *turn) peek(kind, token string) (messenger.ChatProposal, error) {
	p, err := t.c.cfg.Chat.ReadProposal(t.r.Context(), kind, token, t.p.Repository, t.a.s.user, time.Now())
	return p, t.proposalRefusal(err)
}

// proposalRefusal is a proposal store's error as the human's press
// reads it.
func (t *turn) proposalRefusal(err error) error {
	switch {
	case errors.Is(err, messenger.ErrOthersProposal):
		return refuse(http.StatusForbidden, "It is another human's.")
	case errors.Is(err, messenger.ErrNoProposal), errors.Is(err, messenger.ErrUsedProposal):
		return refuse(http.StatusNotFound, "There is no such proposal or undo. It may have expired.")
	}
	return err
}

// turn is one answer of the project agent to the human, streamed.
type turn struct {
	c   *Console
	r   *http.Request
	a   actor
	p   kernel.Project
	cfg policy.ChatConfig
	// tree is the configuration in force: the chat's commands
	tree policy.Tree
	// send writes one event of the stream; after a failed write, which a
	// human who left causes, it writes no more
	send func(event string, data any)
	// freshRead is this turn's read of the board, when it starts running
	// after any queue, stamped on every tool result it stores.
	freshRead time.Time
	// upto is the thread's newest row when the turn started: a row up to
	// it is an earlier turn's or the turn's own message, a row after it
	// the turn stored.
	upto int64
	// line is the id of the human's row the turn was started for, set once
	// the row holds its place in the thread: a turn with no row of its own
	// (a wake, a retry, a resume) has none. wakeCases are the cases of the
	// wakes whose rows the turn reads: its own wake's, and those of the rows
	// it landed.
	line      int64
	wakeCases []int64
	// choices are the wakes' human card choices by case (caseChoices)
	choices sync.Map
	// the wake reply case the turn reads and its read; nextRead is the case
	// whose next read starts once the turn is done; readEnded ends the turn
	readCase  int64
	readNo    int
	nextRead  int64
	readEnded bool
	// wakeRow is the row of the turn's wake; wakeTextRefused says a
	// deciding wake's text was refused once (wakeText); joined says a
	// human's message joined the turn, whose text now answers that human
	wakeRow         int64
	wakeTextRefused bool
	joined          bool
	// began is when the turn started running; cardReads when it last read
	// each card, by task id; staleRefused says staleAsk refused a reply
	began        time.Time
	cardReads    map[string]time.Time
	staleRefused bool
	// readSums are the turn's read results by call (readAgain), and
	// toolCalls counts the turn's tool calls against turnToolCalls
	readSums  map[string]readSum
	toolCalls int
	// wakeCards are the task ids of the cards the turn's wake is about, as
	// the Waker passed them (StartWake), and wakeStatement its text.
	wakeCards     []string
	wakeStatement string
	// caseTime is how long a case's wake runs before its last call
	// (limits.case_turn_time). ending marks that last call, which offers the
	// case's two ends alone (endTools), and endWhy says why the turn came to
	// it. trace is the turn's tool calls with their results' starts, which
	// that call reads instead of the turn's whole context. A last call's
	// calls that leave the case open get another last call, which reads
	// their results, up to refusedRounds of them (endMore counts them).
	caseTime time.Duration
	ending   bool
	endMore  int
	endWhy   string
	trace    []string
	// held are the answers Act held this turn for their confirm: only a
	// call of one of them with confirm runs it
	held map[heldKey]bool
	// low makes the turn's calls think at low depth, once one was cut
	low bool
	// task is the chat task whose account the turn's model calls and
	// looks bill.
	task string
	// conv is the human's thread the turn answers in (roadmap 239); its
	// owner is whose number space that thread is, the human's own until
	// the request names another human's thread, which everyone may read
	// and talk in.
	conv  int64
	owner string
	// ask is the ask row the tool's run left for the answer's own row,
	// which the turn ends on; nil until an ask runs.
	ask *messenger.ChatMessage
	// fetched are the rare tools the thread's schemas are fetched for, in
	// ChatTools order, and attached says a row of the thread carries an
	// attachment: both derive from the rows context reads.
	fetched  []string
	attached bool
	// skills are the skills whose text the thread holds (threadSkills),
	// with those this turn read or was handed.
	skills []string
	// parked are the tools this thread's open ask bindings name: their
	// call refuses while the binding stands, for the human's press runs
	// the bound tool, not the model's reading of a typed reply.
	parked map[string]bool
	// carriedQuestion is the thread's open question when this turn's
	// prompt carries it — a reply passed it without answering — and
	// carried marks that the prompt carries it (card #1345).
	carriedQuestion string
	carried         bool
	// pageQuery is the view the human's page stands on (282): the board's
	// data-query the chat's POST carries, whose controls the view tools
	// merge their words onto. present are the argument keys the call itself
	// named: a parameter the call leaves out keeps the page's choice, one
	// it names with empty text clears it. viewEvent, set by the view tools,
	// reaches the human's screen alone, after the tool's block.
	pageQuery string
	present   map[string]bool
	viewEvent map[string]any
	// trail is the research tool's steps this turn last captured, which
	// the row's call stores beside the thread; empty once it is stamped.
	trail string
	// handed is the skill the call last run handed out, "" for none.
	handed string
	// pool is the set_pool call this turn last captured: the change with
	// the project file's blob and pool the proposal read, which its Do it
	// — the amount the one thing a correction may change — or an ask's
	// bound press writes against. nil until a set_pool call describes
	// one, and again once its proposal or ask binding is stored or the
	// call moves on.
	pool *messenger.PoolCapture
	// offering: a write's check runs at its offer (checkWrite)
	offering bool
	// unread: no human's stream reads the turn (quiet)
	unread bool
	// reads are the turn's read tool calls, which an answer or a hand-up
	// of rung 2 records on its step
	readMu sync.Mutex
	reads  []cases.CaseRead
	// retryPending: a failed turn's retry turn follows, which settles its cost
	retryPending bool
	// providerOut: the model provider stayed down through the turn's own
	// retries, so no retry turn follows it
	providerOut bool
	// sink adds up the usage.cost of every model call the turn makes (a wake's)
	sink *factoryd.CostSink
	// briefs counts, by tool, the model rounds whose filing the door
	// refused: the calls of one round share their try. round holds the
	// current round's verdicts, true for a refusal, which endBriefRound
	// counts.
	briefs brief.Tally
	round  map[string]bool
	// calls are the current round's tool calls so far, which its row
	// stores once the round ends
	calls []messenger.ChatToolCall

	// landed are the ids of the rows this turn landed out of the queue
	// (their ids after landing), failed says it failed with rows read —
	// they go back to the queue for one retry turn — and retry marks
	// that turn, whose own failure strands the rows for the next human
	// turn instead of chaining retries.
	landed []int64
	failed bool
	retry  bool
	// sctx is the context of the turn's model calls and of its waits for
	// the thread's turn and a model slot, which a human's stop ends (the
	// chat-stop plan); nil: the request's own. stopEntry is the turn's
	// entry in the console's stopGate, nil when the turn cannot be
	// stopped.
	sctx      context.Context
	stopEntry *stopEntry
}

// noteRead records one read tool call of the turn.
func (t *turn) noteRead(tool, args string, size int) {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	t.reads = append(t.reads, cases.CaseRead{Tool: tool, Args: textutil.Truncate(scrubText(args), 300), Bytes: size})
}

// readList is the turn's read tool calls so far.
func (t *turn) readList() []cases.CaseRead {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	return slices.Clone(t.reads)
}

// model is the class the turn's model calls run on: big in a wake that
// names a case, else the chat's wake_model in a
// turn the chat starts itself, its mcp_model in one an MCP client asks for
// on a chat token, its model in a human's own.
func (t *turn) model() string {
	switch {
	case t.a.caseWake():
		if _, read := t.reader(); read == 2 {
			return policy.Premium
		}
		return policy.Big
	case t.a.wake:
		return t.cfg.WakeModel
	case t.a.s != nil && t.a.s.chatToken != 0:
		return t.cfg.MCPModel
	}
	return t.cfg.Model
}

// chatTurn is the request's turn on the project's chat; false once a
// refusal is written: 404 without the chat's store and model or for no
// such project. The route's access-table rule has judged the writer.
func (c *Console) chatTurn(w http.ResponseWriter, r *http.Request) (*turn, bool) {
	if c.cfg.Chat == nil || c.cfg.Operator == nil {
		http.NotFound(w, r)
		return nil, false
	}
	p, ok := c.pathProject(w, r)
	if !ok {
		return nil, false
	}
	v, _ := c.inForce(r.Context())
	a := actor{s: current(r), repository: p.Repository, via: kernel.ViaChat, chatTask: factoryd.ChatTaskID(p.Name, p.CreatedAt, time.Now())}
	if pc, ok := v.Projects[p.Name]; ok {
		a.level, a.mergeRule = pc.AutonomyState(), pc.MergeRule
	}
	t := &turn{c: c, r: r, a: a, p: p, tree: v.Tree, owner: a.s.user,
		cfg: v.Document.ChatOf(v.Projects[p.Name])}
	t.a.reads = t.readList
	return t, true
}

// open answers the turn as an event stream.
func (t *turn) open(w http.ResponseWriter) { t.stream(sseWriter(w, chatWindow), w) }

// stream is open's event writer over write; w, nil in a test that reads
// the events without an HTTP response, carries the headers and status.
func (t *turn) stream(write func(string) error, w http.ResponseWriter) {
	if w != nil {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
	}
	var failed error
	var mu sync.Mutex
	t.send = func(event string, data any) {
		mu.Lock()
		defer mu.Unlock()
		b, err := json.Marshal(data)
		if failed == nil && err == nil {
			failed = write(fmt.Sprintf("event: %s\ndata: %s\n\n", event, b))
		}
	}
}

// turnFailed opens the row a quiet turn's failure leaves in its thread,
// which a wake's line reads.
const turnFailed = "This turn failed: "

// fail ends the turn's stream with an error event: no done follows. A
// quiet turn, whose stream no human reads, leaves the failure in its
// thread as a row too, so it never ends unseen.
func (t *turn) fail(msg string) {
	t.failed = true
	t.carryQuestion()
	t.send("error", map[string]string{"message": msg})
	if !t.unread {
		return
	}
	m := messenger.ChatMessage{Role: "assistant", Content: turnFailed + msg, Conversation: t.conv}
	if _, err := t.c.cfg.Chat.AddChatMessage(metrics.Detached(t.r.Context()), t.p.Repository, t.owner, m); err != nil {
		log.Printf("console: the failure of thread %d of %s on %s: %v", t.conv, t.owner, t.p.Repository, err)
	}
}

// quiet streams the turn to no human: a wake's, a fund's resume or a
// card answer's in words, whose failure fail keeps in the thread.
func (t *turn) quiet() {
	t.stream(func(string) error { return nil }, nil)
	t.unread = true
}

// save appends m to the thread's conversation, even once the human
// left, and answers its id; false once the turn failed. An ask row needs
// the thread's human as an escalation does: its messenger copy is queued
// with it.
func (t *turn) save(m messenger.ChatMessage) (int64, bool) {
	ctx := metrics.Detached(t.r.Context())
	m.Conversation = t.conv
	var id int64
	var err error
	if m.Kind == messenger.MessageAsk {
		id, err = t.c.cfg.Chat.AddAsk(ctx, t.p.Repository, t.owner, m, messenger.AskPlan(t.tree, t.p.Repository, m))
	} else {
		id, err = t.c.cfg.Chat.AddChatMessage(ctx, t.p.Repository, t.owner, m)
	}
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		t.fail("The conversation could not be stored.")
		return 0, false
	}
	return id, true
}

// chatGetAnswer is GET /chat's JSON body: the conversation read, its
// thread, its messages and the state of each proposal among them, and
// the fund state while the chat's budget stops it.
// chatRow is a chat row as the page reads it: the row, and the moments its
// content names as the page's script shows them.
type chatRow struct {
	messenger.ChatMessage
	Times []screenTime `json:"times,omitempty"`
	// ReasonTimes are the moments a settled row's reason names.
	ReasonTimes []screenTime `json:"reason_times,omitempty"`
}

type chatGetAnswer struct {
	Conversation int64                      `json:"conversation"`
	Thread       messenger.ChatConversation `json:"thread"`
	Messages     []chatRow                  `json:"messages"`
	Proposals    []messenger.ProposalState  `json:"proposals,omitempty"`
	Budget       *chatBudget                `json:"budget,omitempty"`
	// OpenQuestion is the thread's question a reply passed without
	// answering, which the next turn's prompt carries (card #1345);
	// absent while none is open.
	OpenQuestion string `json:"open_question,omitempty"`
}

// chatGet answers GET /projects/{name}/chat: the human's current
// conversation on the project, or the one ?conversation names, which
// becomes their current one while it is active and not the inbox; its
// last chatHistory messages, oldest first, and each proposal's state
// among them, pending, used or expired, and while the chat's budget stops
// it the fund state, as JSON. Reading it marks it seen.
func (c *Console) chatGet(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	th, err := t.thread(r, false)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	ctx, repo, owner := r.Context(), t.p.Repository, t.owner
	if owner == t.a.s.user && r.URL.Query().Get("conversation") != "" && th.State == messenger.ThreadActive && !th.Current && th.Messages > 0 && !th.Inbox {
		if err := c.cfg.Chat.OpenConversation(ctx, repo, owner, t.conv); err != nil {
			log.Printf("console: open the chat of %s on %s: %v", owner, repo, err)
		} else {
			th.Current = true
		}
	}
	msgs, window, err := c.windowRows(ctx, repo, owner, t.conv, chatHistory)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", owner, repo, err)
		http.Error(w, "cannot read the conversation", http.StatusInternalServerError)
		return
	}
	t.attachRows(ctx, msgs)
	stop, err := c.chatStopNow(ctx, t.p)
	if err != nil {
		log.Printf("console: the chat stop of %s: %v", repo, err)
	}
	t.settleRows(ctx, msgs, owner, th.SeenUpto, stop)
	msgs = slices.DeleteFunc(msgs, func(m messenger.ChatMessage) bool { return m.ID < window && !openAsk(m) })
	t.inboxViews(ctx, msgs)
	// the owner's Clear old swept the rows up to their marker from view;
	// an open ask, fund row or poke with choices stays whatever the
	// marker says, and the record keeps every row. Past the summary's fold
	// the answer carries no summary either: no summary card over rows the
	// human swept, while the stored thread keeps its summary for the
	// turns.
	if th.ClearedUpto > 0 {
		kept := make([]messenger.ChatMessage, 0, len(msgs))
		for _, m := range msgs {
			if m.ID <= th.ClearedUpto && !(openAsk(m) || fundRow(m) && !m.Settled) {
				th.Cleared++
				continue
			}
			kept = append(kept, m)
		}
		msgs = kept
		if th.ClearedUpto >= th.SummaryUpto {
			th.Summary, th.SummaryUpto = "", 0
		}
	}
	// reading marks the human's own thread seen; another human's keeps
	// its owner's unread marker
	if owner == t.a.s.user {
		if err := c.cfg.Chat.MarkSeen(ctx, repo, owner, t.conv); err != nil {
			log.Printf("console: the chat of %s on %s: %v", owner, repo, err)
		}
	}
	if msgs == nil {
		msgs = []messenger.ChatMessage{}
	}
	var tokens []string
	for _, m := range msgs {
		for _, call := range m.ToolCalls {
			if call.Proposal != "" {
				tokens = append(tokens, call.Proposal)
			}
		}
	}
	th.Unread, th.Working = 0, c.turns.working(t.key())
	if th.Tokens, th.CostEUR, err = c.cfg.Chat.ThreadTotals(ctx, t.threadRef()); err != nil {
		log.Printf("console: the totals of %s: %v", t.threadRef(), err)
	}
	rows := make([]chatRow, len(msgs))
	for i, m := range msgs {
		rows[i] = chatRow{m, screenTimes(m.Moments), screenTimes(m.ReasonMoments)}
	}
	answer := chatGetAnswer{Conversation: t.conv, Thread: th, Messages: rows, Budget: c.fundState(ctx, stop, t.a.s.user, repo)}
	if q, passed, err := c.cfg.Chat.ChatOpenQuestion(ctx, repo, owner, t.conv); err != nil {
		log.Printf("console: the open question of %s on %s: %v", owner, repo, err)
	} else if passed {
		answer.OpenQuestion = q
	}
	if len(tokens) > 0 {
		states, err := c.cfg.Chat.ProposalStates(ctx, repo, owner, tokens, time.Now())
		if err != nil {
			log.Printf("console: the chat proposals of %s on %s: %v", owner, repo, err)
		} else {
			answer.Proposals = states
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		log.Printf("console: the chat of %s on %s: %v", owner, repo, err)
	}
}

// chatAttachment answers GET /projects/{name}/chat/attachments/{id}: an
// attachment's bytes from the object store, its sniffed type on it, a
// download rather than a page: uploaded bytes never render as the
// console. Any human who sees the project reads any thread's attachment, as
// they read its rows; another project's or a made-up id is no attachment
// at all.
func (c *Console) chatAttachment(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	a, ok, err := c.cfg.Chat.ChatAttachmentByID(r.Context(), t.p.Repository, id)
	if err != nil {
		log.Printf("console: the attachment of %s on %s: %v", t.a.s.user, t.p.Repository, err)
		http.Error(w, "cannot read the attachment", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	b, err := c.cfg.Timelines.Get(r.Context(), fmt.Sprintf("attachments/%d/%d", a.Conversation, a.ID))
	if err != nil {
		log.Printf("console: the attachment of %s on %s: %v", t.a.s.user, t.p.Repository, err)
		http.Error(w, "cannot read the attachment", http.StatusInternalServerError)
		return
	}
	if len(b) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", a.ContentType)
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	if _, err := w.Write(b); err != nil {
		log.Printf("console: the attachment of %s on %s: %v", t.a.s.user, t.p.Repository, err)
	}
}

// endedEvents are the newest rows read of an ended card: its end, the
// monitor's ask that asks its issue closed and the rows that answer it.
const endedEvents = 20

// askFacts reads the settle rule's facts for the cards named: of each
// card in asks its status, which tells the board's Needs-you fact, with
// its events, and of each card in pokes, named by a poke with choices,
// its events and its parent's end. A card in a final state settled its
// asks at its end but the monitor's that asks its issue closed, which
// comes after the end, so only its newest endedEvents rows are read,
// unless a poke with choices names the card, whose buttons stand until an
// event moves the card on or its parent ends. One query per fact and
// state, whatever the cards' number.
func askFacts(ctx context.Context, c *Console, asks, pokes []string) (map[string]string, map[string][]kernel.Event, map[string]time.Time) {
	events := map[string][]kernel.Event{}
	ends, err := c.cfg.Tasks.ParentEnds(ctx, pokes)
	if err != nil {
		log.Printf("console: the cards' parents: %v", err)
	}
	statuses, err := c.cfg.Tasks.TaskStatuses(ctx, asks)
	if err != nil {
		log.Printf("console: the cards' statuses: %v", err)
	}
	var live, ended []string
	for _, id := range asks {
		switch {
		case kernel.Final(statuses[id]) && !slices.Contains(pokes, id):
			ended = append(ended, id)
		case statuses[id] != "":
			live = append(live, id)
		}
	}
	whole := slices.Clone(pokes)
	for _, id := range live {
		if !slices.Contains(whole, id) {
			whole = append(whole, id)
		}
	}
	for _, read := range []struct {
		ids   []string
		limit int
	}{{whole, startEvents}, {ended, endedEvents}} {
		evs, err := c.cfg.Events.TaskEventsFor(ctx, read.ids, read.limit)
		if err != nil {
			log.Printf("console: the cards' events: %v", err)
		}
		maps.Copy(events, evs)
	}
	return statuses, events, ends
}

// attachRows lays the conversation's images under their message rows, for
// the read and the turn's context alike: each row's Attachments, names
// first. Nothing is written; the rows derive at read.
func (t *turn) attachRows(ctx context.Context, msgs []messenger.ChatMessage) {
	atts, err := t.c.cfg.Chat.ChatAttachments(ctx, t.p.Repository, t.owner, t.conv)
	if err != nil {
		log.Printf("console: the images of %s on %s: %v", t.owner, t.p.Repository, err)
		return
	}
	by := make(map[int64][]messenger.ChatAttachment, len(atts))
	for _, a := range atts {
		by[a.MessageID] = append(by[a.MessageID], a)
	}
	for i := range msgs {
		msgs[i].Attachments = by[msgs[i].ID]
	}
}

// settleRows stamps each poke row's derived state onto the log of
// login's thread (the notification-settling concept): an ask past
// its settling event or its wait facts gets its reason line, a poke with
// choices settles by choiceSettle, another poke the human has read
// recedes, and a fund row settles by the chat's stop. A row whose choices
// hold the review overrule names it as the one a press of which needs the
// human's reason.
// Nothing is written; the state derives at read, seenUpto the thread's
// seen marker before this read.
func (t *turn) settleRows(ctx context.Context, msgs []messenger.ChatMessage, login string, seenUpto int64, stop chatStop) {
	pending, err := t.c.cfg.Approvals.ApprovalRequests(ctx, "pending")
	if err != nil {
		log.Printf("console: the approval requests: %v", err)
	}
	var ids, pokes []string
	for _, m := range msgs {
		switch {
		case m.TaskID == "":
		case m.Kind == messenger.MessageEscalation && !slices.Contains(ids, m.TaskID):
			ids = append(ids, m.TaskID)
		case choicePoke(m) && !slices.Contains(pokes, m.TaskID):
			pokes = append(pokes, m.TaskID)
		}
	}
	statuses, events, ends := askFacts(ctx, t.c, ids, pokes)
	// a card's own thread (the card door): an open ask row names it,
	// whosever binding it carries
	threads, whose := map[string]int64{}, map[string]string{}
	if ts, err := t.c.cfg.Chat.CardThreads(ctx, t.p.Repository, ids); err == nil {
		for id, th := range ts {
			threads[id], whose[id] = th.Conversation, th.Login
		}
	}
	for i, m := range msgs {
		if fundRow(m) {
			msgs[i].Settled, msgs[i].Reason, msgs[i].SettledAt = fundSettle(m, stop)
			continue
		}
		if m.Kind == messenger.MessageAsk {
			msgs[i].Settled = !messenger.AskOpen(msgs, i)
			continue
		}
		if m.Kind != messenger.MessagePoke && m.Kind != messenger.MessageEscalation {
			continue
		}
		if choicePoke(m) {
			var pressed time.Time
			if j := slices.IndexFunc(msgs[i+1:], func(n messenger.ChatMessage) bool { return messenger.Answers(n, m) }); j >= 0 {
				pressed = msgs[i+1+j].At
			}
			if s := choiceSettle(m, pressed, events[m.TaskID], ends[m.TaskID], login); !s.Open {
				msgs[i].Settled, msgs[i].Reason, msgs[i].SettledAt = true, messenger.ReasonLead(s), s.At
				msgs[i].ReasonMoments = cases.MomentsOf(s.Event.Detail).In(msgs[i].Reason)
			}
			continue
		}
		if messenger.AskFamily(m) == "" {
			if msgs[i].Settled = m.ID <= seenUpto; msgs[i].Settled {
				msgs[i].Reason = "seen"
			}
			continue
		}
		if s := messenger.SettleOf(m, events[m.TaskID], statuses[m.TaskID], messenger.ApprovalWaits(pending, m.TaskID)); !s.Open {
			msgs[i].Settled, msgs[i].Reason, msgs[i].SettledAt = true, messenger.ReasonLead(s), s.At
			msgs[i].ReasonMoments = cases.MomentsOf(s.Event.Detail).In(msgs[i].Reason)
		} else if n := threads[m.TaskID]; n != 0 {
			msgs[i].Thread, msgs[i].ThreadOwner = n, whose[m.TaskID]
		}
	}
}

// choicePoke reports whether row m is a poke that offers choices: an
// inform with buttons, as a failed card's two, which
// choiceSettle settles.
func choicePoke(m messenger.ChatMessage) bool {
	return m.Kind == messenger.MessagePoke && len(m.Choices) > 0 && messenger.AskFamily(m) == ""
}

// cardMoves are the events that move a card on: a status or gate
// change, its end, a retry filing its replacement, a close.
var cardMoves = []string{kernel.EventTaskStatus, kernel.EventTaskEnded, kernel.EventCardRetried, kernel.EventCardClosed}

// choiceSettle is choice poke m's state (the notification-settling
// concept), the one rule the thread's rows, the cleared view through
// them and the switcher's badge read: its buttons stand while their
// action still applies. pressed, the time of the human's first press or
// words after it in its thread (factoryd.Answers), zero for none, settles it
// "answered by <login> · 15:04"; so does the first of events, its card's,
// at or after it that moves the card on, with the event's word, actor and
// time; so does parentEnd, the end of the card a step's card stands on,
// zero while it runs, as "moved on" at the later of it and the row's
// birth; whichever came first.
func choiceSettle(m messenger.ChatMessage, pressed time.Time, events []kernel.Event, parentEnd time.Time, login string) messenger.PokeSettle {
	var first kernel.Event
	for _, e := range events {
		if e.At.Before(m.At) || !slices.Contains(cardMoves, e.Kind) {
			continue
		}
		if first.ID == 0 || e.At.Before(first.At) || e.At.Equal(first.At) && e.ID < first.ID {
			first = e
		}
	}
	settle := messenger.PokeSettle{Open: true}
	if first.ID != 0 {
		settle = messenger.PokeSettle{Word: messenger.SettleWord(first.Kind), By: first.Actor, At: first.At, Event: first}
	}
	if at := parentEnd; !at.IsZero() {
		if at.Before(m.At) {
			at = m.At
		}
		if settle.Open || at.Before(settle.At) {
			settle = messenger.PokeSettle{Word: "moved on", At: at}
		}
	}
	if !pressed.IsZero() && (settle.Open || pressed.Before(settle.At)) {
		return messenger.PokeSettle{Word: "answered", By: login, At: pressed}
	}
	return settle
}

// windowRows are the newest limit rows of login's thread conv on
// repository, oldest first, after the thread's older rows that may still
// ask the human (ChatRequestsBefore), so a view holds every request the
// thread list counts. window is the first of the newest rows' id: a view
// drops an older row that settles.
func (c *Console) windowRows(ctx context.Context, repository, login string, conv int64, limit int) ([]messenger.ChatMessage, int64, error) {
	msgs, err := c.cfg.Chat.ChatMessages(ctx, repository, login, conv, limit)
	if err != nil || len(msgs) < limit {
		return msgs, 0, err
	}
	older, err := c.cfg.Chat.ChatRequestsBefore(ctx, repository, login, msgs[0].Conversation, msgs[0].ID)
	return append(older, msgs...), msgs[0].ID, err
}

// settleCounts splits each thread's unread turns for the switcher's badge
// (the notification-settling concept): the escalations, the pokes with
// choices and the chat's waits (chatWaits) are its needs-you side, read or
// not, the unread rows past the seen marker that are neither its new
// side, and the thread's distinct cards with an open escalation or poke
// row and its waits are its waits-you side, the tab title's count. A read
// that fails leaves the counts as they fall.
func (c *Console) settleCounts(ctx context.Context, repository, login string, list []messenger.ChatConversation) {
	asks, err := c.cfg.Chat.ChatAsks(ctx, repository, login)
	if err != nil {
		log.Printf("console: the asks of %s on %s: %v", login, repository, err)
		return
	}
	open, err := c.chatWaits(ctx, repository, login)
	if err != nil {
		log.Printf("console: the open asks and proposals of %s on %s: %v", login, repository, err)
		return
	}
	for i := range list {
		list[i].NewRows = list[i].Unread
	}
	waiting := make([]map[string]bool, len(list))
	counted := map[int64]bool{}
	need := func(m messenger.ChatMessage, key string) {
		i := slices.IndexFunc(list, func(th messenger.ChatConversation) bool { return th.Login == login && th.Number == m.Conversation })
		if i < 0 {
			return
		}
		if waiting[i] == nil {
			waiting[i] = map[string]bool{}
		}
		waiting[i][key] = true
		if m.Kind != messenger.MessageEscalation && m.Kind != messenger.MessageAsk && !choicePoke(m) && len(m.ToolCalls) == 0 {
			return
		}
		list[i].NeedsYou++
		if m.ID > list[i].SeenUpto && !counted[m.ID] {
			list[i].NewRows--
		}
		counted[m.ID] = true
	}
	for _, m := range open {
		if len(m.ToolCalls) > 0 {
			need(m, "proposal "+m.ToolCalls[0].Proposal)
			continue
		}
		need(m, "ask "+strconv.FormatInt(m.ID, 10))
	}
	if len(asks) > 0 {
		pending, err := c.cfg.Approvals.ApprovalRequests(ctx, "pending")
		if err != nil {
			log.Printf("console: the approval requests: %v", err)
		}
		var ids, pokes []string
		for _, a := range asks {
			if !slices.Contains(ids, a.TaskID) {
				ids = append(ids, a.TaskID)
			}
			if choicePoke(a.ChatMessage) && !slices.Contains(pokes, a.TaskID) {
				pokes = append(pokes, a.TaskID)
			}
		}
		statuses, events, ends := askFacts(ctx, c, ids, pokes)
		for _, a := range asks {
			m := a.ChatMessage
			var s messenger.PokeSettle
			if choicePoke(m) {
				s = choiceSettle(m, a.Pressed, events[m.TaskID], ends[m.TaskID], login)
			} else {
				s = messenger.SettleOf(m, events[m.TaskID], statuses[m.TaskID], messenger.ApprovalWaits(pending, m.TaskID))
			}
			if s.Open {
				need(m, m.TaskID)
			}
		}
	}
	for i := range list {
		list[i].WaitsYou = int64(len(waiting[i]))
		list[i].NewRows = max(list[i].NewRows, 0)
	}
}

// chatWaits are login's chat rows on repository that wait on the human,
// oldest first: the asks that stand open by the rule their thread shows
// (factoryd.AskOpen) and a row per proposal of login's that no press took
// before it expired. Each needs the human as a card in Needs you does.
// None without a chat.
func (c *Console) chatWaits(ctx context.Context, repository, login string) ([]messenger.ChatMessage, error) {
	if c.cfg.Chat == nil {
		return nil, nil
	}
	asks, err := c.cfg.Chat.OpenChatAsks(ctx, repository, login)
	if err != nil {
		return nil, err
	}
	proposals, err := c.cfg.Chat.PendingProposals(ctx, repository, login, time.Now())
	if err != nil {
		return nil, err
	}
	out := append(asks, proposals...)
	slices.SortStableFunc(out, func(a, b messenger.ChatMessage) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// chatPost answers POST /projects/{name}/chat, the human's message, with
// the agent's turn as an event stream: text pieces, tool blocks,
// proposals and applied lines in the order they happen, then done (or
// error, which ends it). Every GitHub token in the message is scrubbed
// before it is stored or sent, and the turn starts with the server's
// line saying so. A command of the config tree's, /name alone, sends its
// message; any other /word is text. The body is one multipart form —
// chat.js, the only client, sends it so — whose images and documents
// fields carry the attachments riding the message, stored with it and
// named img1.. and doc1.. by arrival.
func (c *Console) chatPost(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "multipart/form-data" {
		http.Error(w, "The chat's message form changed. Reload the page.", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, chatPostRoom)
	if err := r.ParseMultipartForm(chatImageBytes); err != nil {
		http.Error(w, "The message form did not read. It holds at most 4 images of 8 MiB and 4 documents of 32 MiB each beside the text.", http.StatusBadRequest)
		return
	}
	images, refusal := chatImages(r)
	if refusal != "" {
		http.Error(w, refusal, http.StatusBadRequest)
		return
	}
	docs, refusal := chatDocuments(r)
	if refusal != "" {
		http.Error(w, refusal, http.StatusBadRequest)
		return
	}
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	in, err := t.input(r.PostFormValue("message"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if v := r.PostFormValue("view"); len(v) <= chatViewMax {
		in.View = v
	}
	in.Images, in.Documents = images, docs
	th, err := t.thread(r, true)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	in.Names = names(th)
	if err := t.say(th, in, func() { t.open(w) }); err != nil {
		c.fail(w, r, err)
	}
}

// turnInput is a human's message as a turn takes it: its words, scrubbed,
// the view their page stands on, its attachments, the notice of a token
// scrubbed from it, and whether it is its thread's first, which names
// the thread.
type turnInput struct {
	Message, View string
	Images        []chatImage
	Documents     []chatDocument
	Notice        string // scrubTokens' notice
	Names         bool
}

// input is text as a turn takes it: trimmed, a config tree's /name alone
// its command's message, every token scrubbed; a refusal for no words or
// more than 8 KiB.
func (t *turn) input(text string) (turnInput, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > chatMessageMax {
		return turnInput{}, refuse(http.StatusBadRequest, "Write a message of up to 8 KiB.")
	}
	if m, ok := t.tree.CommandMessage(strings.TrimPrefix(text, "/")); ok && strings.HasPrefix(text, "/") {
		text = m
	}
	var in turnInput
	var github, chat bool
	if in.Message, github, chat = scrubTokens(text); github || chat {
		in.Notice = "I removed " + removedTokens(github, chat) + " from your message; it was not stored or sent."
	}
	if github {
		in.Notice += " " + t.c.exportForm(t.p.Name)
	}
	return in, nil
}

// names says the next message is th's first and names it (roadmap 304):
// never the inbox's, whose title stays, nor a card thread's, whose
// "#task" stays.
func names(th messenger.ChatConversation) bool {
	return th.Messages == 0 && !th.Inbox && th.TaskID == ""
}

// inboxRefusal answers a typed message to the inbox, which only the
// factory and its rows' buttons write in.
const inboxRefusal = "The inbox is the factory's thread: answer with its buttons, and write in a thread of your own."

// say runs the turn on in in th, the turn's thread as its caller
// resolved it: it files the month's chat task, stores the message and its
// attachments, and answers it — joining the thread's turn in flight,
// queued behind it, or on its own. The inbox refuses it, 409. A refusal
// comes back before open opens the stream; after that the turn fails
// through fail. It returns when the turn ends.
func (t *turn) say(th messenger.ChatConversation, in turnInput, open func()) error {
	c := t.c
	ctx := t.r.Context()
	if th.Inbox {
		return refuse(http.StatusConflict, inboxRefusal)
	}
	t.pageQuery = in.View
	task, err := c.cfg.Chat.EnsureChatTask(ctx, t.p.Name, t.p.Repository, t.cfg.MonthlyEUR, time.Now())
	if err != nil {
		log.Printf("console: the chat task of %s: %v", t.p.Name, err)
		return refuse(http.StatusInternalServerError, "cannot file the chat's task")
	}
	pos, wait := c.turns.enter(t.key())
	joined, inLine := false, pos > 0
	defer func() {
		switch {
		case joined:
			// join() took the sender's channel out of the line
		case inLine:
			// the turn never waited: its message could not store, or a
			// human's stop ended its wait and its channel left the line
			c.turns.unline(t.key(), wait)
		default:
			c.turns.leave(t.key())
		}
	}()
	if in.Message == chatCompactCommand {
		t.detach()
		open()
		t.takeTurn(pos, wait)
		inLine = false
		release := c.turns.slot(context.Background(), t.p.Repository, t.parallelTurns())
		defer release()
		t.compactByHand(task.ID)
		return nil
	}
	id, err := c.cfg.Chat.AddChatMessage(ctx, t.p.Repository, t.owner, messenger.ChatMessage{Role: "user", Content: in.Message, Conversation: t.conv, Queued: pos > 0,
		Asks: c.asksQuestion(ctx, task.ID, in.Message)})
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		return refuse(http.StatusInternalServerError, "cannot store the message")
	}
	for _, img := range in.Images {
		a, err := c.cfg.Chat.AddChatAttachment(ctx, t.p.Repository, t.owner, messenger.ChatAttachment{Conversation: t.conv, MessageID: id,
			Name: img.name, FileName: img.fileName, ContentType: img.contentType, Bytes: int64(len(img.data))})
		if err == nil {
			err = c.cfg.Timelines.Put(ctx, fmt.Sprintf("attachments/%d/%d", t.conv, a.ID), img.data)
		}
		if err != nil {
			log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
			c.abandonMessage(t.r, t, id)
			return refuse(http.StatusInternalServerError, "cannot store the message")
		}
	}
	for _, doc := range in.Documents {
		a, err := c.cfg.Chat.AddChatAttachment(ctx, t.p.Repository, t.owner, messenger.ChatAttachment{Conversation: t.conv, MessageID: id,
			Name: doc.name, FileName: doc.fileName, ContentType: doc.contentType, Bytes: int64(len(doc.data))})
		if err == nil {
			err = c.cfg.Timelines.Put(ctx, fmt.Sprintf("attachments/%d/%d", t.conv, a.ID), doc.data)
		}
		if err != nil {
			log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
			c.abandonMessage(t.r, t, id)
			return refuse(http.StatusInternalServerError, "cannot store the message")
		}
	}
	// the thread's first message names the thread once the message and
	// its attachments are in
	if in.Names {
		go c.nameThread(metrics.Detached(ctx), t.p.Repository, t.owner, t.conv, task.ID, in.Message)
	}
	// a listening turn in flight reads the message at its next model call
	// and answers it in its own stream
	if pos > 0 && c.turns.join(t.key(), wait, id) {
		joined = true
		open()
		t.send("joined", map[string]int64{"id": id})
		t.send("done", struct{}{})
		return nil
	}
	t.detach()
	open()
	// the turn's stop (the chat-stop plan) opens with the turn's claim,
	// not its first model call: its model calls run under a context a
	// human's press ends, and a press while the turn still waits —
	// behind the thread's turn in flight, for a model slot — ends it
	// there and then
	sctx, cancel := context.WithCancel(t.r.Context())
	defer cancel()
	t.sctx, t.stopEntry = sctx, c.stops.enter(t.key(), cancel)
	defer c.stops.leave(t.key(), t.stopEntry)
	if t.takeTurn(pos, wait) {
		inLine = false
	} else {
		// the press ended the turn while it queued behind the thread's
		// turn in flight: its message stays for the thread's next turn
		t.stopEnd("")
		return nil
	}
	if sctx.Err() != nil {
		// the press landed in the moment the line handed the turn over:
		// the turn owns the thread and ends it stopped
		t.stopEnd("")
		return nil
	}
	if pos > 0 {
		landed, err := c.cfg.Chat.StartQueued(t.r.Context(), t.p.Repository, t.owner, id)
		if err != nil {
			log.Printf("console: start the queued turn of %s on %s: %v", t.owner, t.p.Repository, err)
			t.fail("The queued message could not start its turn; send it again.")
			return nil
		}
		if landed == 0 {
			// a turn of the thread already read the message: its answer is
			// this POST's end
			t.send("joined", map[string]int64{"id": id})
			t.send("done", struct{}{})
			return nil
		}
		id = landed
	}
	t.line = id
	release := c.turns.slot(sctx, t.p.Repository, t.parallelTurns())
	if release == nil {
		// the press ended the turn while it waited for one of the
		// project's model turns: its message stays for the next turn
		t.stopEnd("")
		return nil
	}
	defer release()
	t.run(task.ID, in.Notice)
	return nil
}

// chatStopPost answers POST /projects/{name}/chat/stop: the human stops
// the thread's turn — the one in flight, which ends at its next step
// boundary: its model call at once, a tool call once the one in flight
// ran — or one still waiting to run, which ends at once with its message
// left unanswered; either keeps the answer so far and a stop row. A
// press with no turn in flight or waiting, or a second one on the same
// turn, changes nothing: 204 either way. One chat_stopped event names
// the human and the thread.
func (c *Console) chatStopPost(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	if _, err := t.thread(r, true); err != nil {
		c.fail(w, r, err)
		return
	}
	if c.stops.cancel(t.key(), t.a.s.user) {
		c.event(metrics.Detached(r.Context()), kernel.Event{Repository: t.p.Repository, Kind: kernel.EventChatStopped,
			Actor: t.a.s.user, Via: kernel.ViaButton, Detail: map[string]any{"thread": t.conv}})
	}
	w.WriteHeader(http.StatusNoContent)
}

// stopEvent is the stopped turn's stream event: the stop row.
type stopEvent struct {
	Message messenger.ChatMessage `json:"message"`
}

// turnPaused is what a human reads whose turn a pause of the work ended.
const turnPaused = "The factory paused its work and stopped this turn. Your message is stored. Send a new message to go on."

// stopEnd ends the turn a human stopped: the answer that had arrived
// stays as a row marked cut (none when it had said nothing), the stop row
// names the human who pressed, and the stream answers stopped and ends.
// A stopped turn settles no open question and leaves the messages that
// joined it unread: the next turn of any kind reads them first.
// A turn that a pause of factoryd's work ended writes no row: the wake is
// sent again, and a human reads what to do.
func (t *turn) stopEnd(partial string) {
	if t.r.Context().Err() != nil {
		t.fail(turnPaused)
		return
	}
	if strings.TrimSpace(partial) != "" {
		if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: partial, Cut: true}); !ok {
			return
		}
	}
	row := messenger.ChatMessage{Role: "assistant", Kind: messenger.MessageStop,
		Content: "Stopped by " + t.c.stops.who(t.stopEntry) + "."}
	id, ok := t.save(row)
	if !ok {
		return
	}
	row.ID, row.At, row.Conversation = id, time.Now(), t.conv
	t.send("stopped", stopEvent{Message: row})
	t.send("done", struct{}{})
}

// abandonMessage withdraws a message whose images could not all be
// stored: its row, its image rows and the objects already written, so no
// half-message stays behind. A withdrawal that itself fails logs and
// leaves the rows: the human resends.
func (c *Console) abandonMessage(r *http.Request, t *turn, id int64) {
	ids, err := c.cfg.Chat.AbandonChatMessage(r.Context(), t.p.Repository, t.owner, t.conv, id)
	if err != nil {
		log.Printf("console: withdraw the message of %s on %s: %v", t.owner, t.p.Repository, err)
		return
	}
	for _, a := range ids {
		if err := c.cfg.Timelines.Delete(r.Context(), fmt.Sprintf("attachments/%d/%d", t.conv, a)); err != nil {
			log.Printf("console: sweep an image of %s on %s: %v", t.owner, t.p.Repository, err)
		}
	}
}

// chatImage is one image riding a message: its canonical name, the file's
// own name, its sniffed type and its bytes.
type chatImage struct {
	name, fileName, contentType string
	data                        []byte
}

// readPart reads one form file whole up to limit, one byte past it so
// the caller sees the bound broken.
func readPart(fh *multipart.FileHeader, limit int64) ([]byte, error) {
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close() // #nosec G104 -- the read has the whole part; the form file's close carries nothing
	return io.ReadAll(io.LimitReader(f, limit+1))
}

// chatImages are the form's images parts in order, named img1.. by
// arrival — the names the human's text refers to — each within the
// bounds and typed by its leading bytes, never by a name or header a
// client sends; a refusal names the rule it broke.
func chatImages(r *http.Request) ([]chatImage, string) {
	files := r.MultipartForm.File["images"]
	if len(files) > chatImageMax {
		return nil, fmt.Sprintf("at most %d images ride one message", chatImageMax)
	}
	out := make([]chatImage, 0, len(files))
	for i, fh := range files {
		data, err := readPart(fh, chatImageBytes)
		if err != nil {
			return nil, fmt.Sprintf("%s did not read", fh.Filename)
		}
		name := fmt.Sprintf("img%d", i+1)
		fileName := []rune(fh.Filename)
		if len(fileName) > 200 {
			fileName = fileName[:200]
		}
		if int64(len(data)) > chatImageBytes {
			return nil, fmt.Sprintf("%s (%s): an image is at most %d MiB", name, string(fileName), chatImageBytes>>20)
		}
		ct := http.DetectContentType(data)
		if !slices.Contains(policy.LookTypes, ct) {
			return nil, fmt.Sprintf("%s (%s) is not a PNG, JPEG, WebP or GIF image", name, string(fileName))
		}
		out = append(out, chatImage{name: name, fileName: string(fileName), contentType: ct, data: data})
	}
	return out, ""
}

// chatDocument is one document riding a message, as chatImage is an image.
type chatDocument struct {
	name, fileName, contentType string
	data                        []byte
}

// chatDocuments are the form's documents parts in order, named doc1.. by
// arrival, each within the bounds and typed by its leading bytes: text
// of any kind or a PDF, nothing else; a refusal names the rule it broke.
func chatDocuments(r *http.Request) ([]chatDocument, string) {
	files := r.MultipartForm.File["documents"]
	if len(files) > chatDocMax {
		return nil, fmt.Sprintf("at most %d documents ride one message", chatDocMax)
	}
	out := make([]chatDocument, 0, len(files))
	for i, fh := range files {
		data, err := readPart(fh, chatDocBytes)
		if err != nil {
			return nil, fmt.Sprintf("%s did not read", fh.Filename)
		}
		name := fmt.Sprintf("doc%d", i+1)
		fileName := []rune(fh.Filename)
		if len(fileName) > 200 {
			fileName = fileName[:200]
		}
		if int64(len(data)) > chatDocBytes {
			return nil, fmt.Sprintf("%s (%s): a document is at most %d MiB", name, string(fileName), chatDocBytes>>20)
		}
		ct := http.DetectContentType(data)
		if !strings.HasPrefix(ct, "text/") && ct != "application/pdf" {
			return nil, fmt.Sprintf("%s: a document is text or a PDF", string(fileName))
		}
		out = append(out, chatDocument{name: name, fileName: string(fileName), contentType: ct, data: data})
	}
	return out, ""
}

// scrubTokens is text with every GitHub token and chat token replaced by
// tokenMask, and whether it held a GitHub token and a chat token.
func scrubTokens(text string) (out string, github, chat bool) {
	gh := redact.GitHubToken.ReplaceAllLiteralString(text, tokenMask)
	out = redact.ChatToken.ReplaceAllLiteralString(gh, tokenMask)
	return out, gh != text, out != gh
}

// scrubber masks what redact masks in every text a refusal builds from an
// error: New sets it to the Config's scrubber, which holds the boot secrets.
var scrubber = func() *atomic.Pointer[redact.Scrubber] {
	p := &atomic.Pointer[redact.Scrubber]{}
	p.Store(redact.New())
	return p
}()

// scrubText is text with every token-shaped secret masked by scrubTokens
// and every other credential by redact.Scrubber.
func scrubText(text string) string {
	out, _, _ := scrubTokens(text)
	return scrubber.Load().String(out)
}

// errText is err's scrubbed words, the <err> a refusal sentence embeds;
// "" for no error.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return scrubText(err.Error())
}

// removedTokens names the tokens scrubTokens removed.
func removedTokens(github, chat bool) string {
	switch {
	case github && chat:
		return "a GitHub token and a chat token"
	case github:
		return "a GitHub token"
	}
	return "a chat token"
}

// run answers the conversation's newest message: the server's notice
// first, when there is one, which the model reads from the next turn on,
// then model calls on chat task id, each ending its tool calls, until an
// answer calls none or proposes one and no message came meanwhile. A
// message the human sends while it runs joins it and the next call
// reads it; one the turn read but failed to answer goes back to the
// queue for one retry turn of the server. A call the gateway refuses for
// money ends the turn on a stop row (stop).
func (t *turn) run(id, notice string) {
	t.task = id
	ctx := t.r.Context()
	sctx := cmp.Or(t.sctx, ctx)
	t.c.turns.listen(t.key())
	defer t.settleCost()
	if t.line != 0 {
		// the human's row that started this turn is the wake the thread's
		// timers that wait for the human stood for
		if err := t.c.cfg.Chat.DropHumanTimers(ctx, t.p.Repository, t.owner, t.conv); err != nil {
			log.Printf("console: the timers of %s's thread %d on %s: %v", t.owner, t.conv, t.p.Repository, err)
		}
	}
	defer func() {
		if sctx.Err() != nil {
			return // a stopped turn leaves the messages that joined it unread
		}
		var stranded []int64
		for ids := t.c.turns.heard(t.key(), true); len(ids) > 0; ids = t.c.turns.heard(t.key(), true) {
			if t.failed {
				stranded = append(stranded, ids...) // their rows stay queued for the retry
				continue
			}
			t.land(ids)
		}
		if !t.failed {
			return
		}
		ctx := metrics.Detached(t.r.Context())
		for _, id := range t.landed {
			if err := t.c.cfg.Chat.RequeueChatMessage(ctx, t.p.Repository, t.owner, id); err != nil {
				log.Printf("console: requeue the message %d of %s on %s: %v", id, t.owner, t.p.Repository, err)
			}
		}
		if !t.retry && !t.providerOut && (len(stranded) > 0 || len(t.landed) > 0) {
			t.retryPending = true
			go t.c.retryTurn(ctx, t.p, t.owner, t.conv)
		}
	}()
	t.landUnread()
	err := t.begin()
	var msgs []factoryd.OperatorMessage
	if err == nil {
		t.presetCompact(id)
		msgs, err = t.context()
	}
	if err != nil {
		log.Printf("console: the chat context of %s: %v", t.p.Name, err)
		t.fail("The project could not be read.")
		return
	}
	if notice != "" {
		if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: notice}); !ok {
			return
		}
		t.send("text", map[string]string{"text": notice + "\n\n"})
	}
	t.parked = map[string]bool{}
	if binds, err := t.c.cfg.Chat.LiveAskBinds(ctx, t.p.Repository, t.owner, t.conv, t.c.clock()); err != nil {
		log.Printf("console: the ask bindings of %s on %s: %v", t.owner, t.p.Name, err)
	} else {
		for _, b := range binds {
			t.parked[b.Tool] = true
		}
	}
	forced, refused := 0, 0
	var bound time.Duration
	if t.a.caseWake() {
		bound = t.caseTime
	}
	tokens := factoryd.CallTokens(bound)
	for {
		if sctx.Err() != nil {
			t.stopEnd("")
			return
		}
		if gone := t.wakeCasesGone(); gone != "" {
			// the case ended by another's hand: no call after it
			if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: gone}); ok {
				t.send("text", map[string]string{"text": gone})
				t.send("done", struct{}{})
			}
			return
		}
		if !t.ending && time.Since(t.began) >= t.caseTime && len(t.heldCases()) > 0 {
			msgs = t.lastCall(msgs[0], "the turn ran its "+textutil.DurationText(t.caseTime))
		}
		// the thread's rows and this turn's fetches decide the tool list
		defs := t.offered()
		// the reasoning rides the bus only (the session_said rule): the
		// fold reads it live, no row keeps it
		think := func(d string) { t.send("think", map[string]string{"text": d}) }
		var out *unstamper
		var answer factoryd.OperatorMessage
		var err error
		wasLow := t.low
		for tries := 1; ; tries++ {
			out = &unstamper{send: func(s string) { t.send("text", map[string]string{"text": s}) }}
			if t.ending {
				answer, err = t.c.cfg.Operator.StreamTool(sctx, id, t.model(), t.threadRef(), tokens, msgs, defs, t.low, out.write, think)
			} else {
				answer, err = t.c.cfg.Operator.Stream(sctx, id, t.model(), t.threadRef(), tokens, msgs, defs, t.low, out.write, think)
			}
			// a call cut at its limit or its own timeout thought it away:
			// the turn's later calls think at low depth
			t.low = t.low || answer.Cut || factoryd.CutByTimeout(err)
			if err == nil || sctx.Err() != nil || !providerDown(err) || tries == providerTries {
				break
			}
			// the provider refused or could not be reached: no verdict, the
			// turn waits and makes the same call again
			if !t.waitProvider(sctx, tries, t.providerRefused(err)) {
				t.stopEnd(unstamp(answer.Content))
				return
			}
		}
		if err != nil {
			log.Printf("console: the chat of %s on %s: %v", t.a.s.user, t.p.Name, err)
			if sctx.Err() != nil {
				// the human's stop ended the call: the words that had
				// arrived stay, the tool calls being described never ran
				t.stopEnd(unstamp(answer.Content))
				return
			}
			if t.ending {
				t.endLast("failed: " + textutil.OneLine(scrubText(err.Error())))
				return
			}
			var refusal *policy.Refusal
			if errors.As(err, &refusal) && refusal.Decision == gateway.RefusedContext {
				// the forced trigger: compact and retry, at most twice, the
				// second keeping half the tail
				if forced < 2 {
					forced++
					if done, cerr := t.compact(id, keepTurns/forced); cerr != nil {
						log.Printf("console: compact %s on the provider's refusal: %v", t.threadRef(), cerr)
					} else if done {
						// the compacted context holds no earlier read whole
						t.readSums = nil
						if msgs, err = t.context(); err == nil {
							continue
						}
					}
				}
				t.fail("The thread is past the model's context window even after compacting it (" + gateway.RefusedContext + "): start a new thread to go on.")
				return
			}
			if errors.As(err, &refusal) && t.stop(refusal) {
				return
			}
			if errors.As(err, &refusal) {
				t.refused("the gateway refused the call: " + refusal.Reason)
				t.fail("The gateway refused the call: " + refusal.Reason)
				return
			}
			var status *factoryd.StatusError
			// a 4xx answer refused the call for good (a rate limit and a
			// timeout aside: the turn retried those on the provider)
			if errors.As(err, &status) && status.Code >= 400 && status.Code < 500 &&
				status.Code != http.StatusTooManyRequests && status.Code != http.StatusRequestTimeout {
				t.refused("the model refused the call (" + strconv.Itoa(status.Code) + "): " + status.Body)
				t.fail("The model refused the call (" + strconv.Itoa(status.Code) + "): " + status.Body +
					" Retrying will not change it; the refusal needs a fix.")
				return
			}
			t.providerOut = true
			t.fail("The model provider did not answer for " + providerWaited() + " (" + providerDetail(err) +
				"). Try again later; the asks this turn was to judge wait on the provider until it answers again.")
			return
		}
		out.flush()
		answer.Content = unstamp(answer.Content)
		if answer.Cut && strings.TrimSpace(answer.Content) == "" && len(answer.ToolCalls) == 0 {
			limit := cmp.Or(answer.Limit, tokens)
			if t.ending {
				t.endLast(fmt.Sprintf("was cut at its output limit of %d tokens", limit))
				return
			}
			if len(t.heldCases()) > 0 {
				if !wasLow {
					// the call thought all its output away: the same call
					// again, at low depth
					continue
				}
				// no human reads a case wake's row: the case gets its last call
				msgs = t.lastCall(msgs[0], fmt.Sprintf("a call was cut at its output limit of %d tokens before it wrote anything", limit))
				continue
			}
			// the model spent its output on reasoning: say so instead of an
			// empty row
			cut := fmt.Sprintf("The answer stopped at the model's output limit of %d tokens before it wrote anything.", limit)
			if t.a.birth == "" || t.joined {
				cut += " Send a message to try again."
			}
			if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: cut}); ok {
				t.send("text", map[string]string{"text": cut})
				t.send("done", struct{}{})
			}
			return
		}
		row := messenger.ChatMessage{Role: "assistant", Content: answer.Content}
		if answer.Content != "" {
			t.traced("you wrote: " + answer.Content)
		}
		proposed := false
		refused++
		var results []factoryd.OperatorMessage
		for i, call := range answer.ToolCalls {
			start := time.Now()
			result, token, code := t.call(call)
			proposed = proposed || token != ""
			if code == 0 {
				refused = 0
			}
			answer.ToolCalls[i].Arguments = objectArgs(call.Arguments)
			t.traced(call.Name + " " + textutil.Truncate(answer.ToolCalls[i].Arguments, 200) + ": " + result)
			row.ToolCalls = append(row.ToolCalls, messenger.ChatToolCall{ID: call.ID, Name: call.Name, Arguments: answer.ToolCalls[i].Arguments,
				Result: result, At: start, Ms: time.Since(start).Milliseconds(), ReadAt: t.freshRead, Proposal: token, Trail: t.trail, Status: code,
				Handed: t.handed})
			t.calls = row.ToolCalls
			t.trail, t.handed = "", ""
			results = append(results, factoryd.OperatorMessage{Role: "tool", ToolCallID: call.ID, Content: result})
		}
		t.endBriefRound()
		t.calls = nil
		if t.ask != nil {
			row.Kind, row.Content, row.Choices, row.Proposal = t.ask.Kind, t.ask.Content, t.ask.Choices, t.ask.Proposal
			t.ask = nil
		}
		_, ok := t.save(row)
		if !ok {
			return
		}
		if sctx.Err() != nil {
			// the tools that ran are recorded; the turn ends on the stop
			t.stopEnd("")
			return
		}
		if t.ending {
			if t.againAfter(len(answer.ToolCalls) > 0) {
				msgs = append(append(msgs, answer), results...)
				continue
			}
			t.endLast("ended no case" + t.endMoreText())
			return
		}
		refusal := t.wakeText(answer)
		if refusal == "" {
			refusal = t.staleAsk(answer)
		}
		if refusal != "" {
			if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Kind: messenger.MessageRefusal, Content: refusal}); !ok {
				return
			}
		}
		ended := len(answer.ToolCalls) == 0 && refusal == "" || proposed || row.Kind == messenger.MessageAsk || t.readEnded
		if ids := t.c.turns.heard(t.key(), ended); len(ids) > 0 {
			t.joined = true
			t.land(ids)
			t.freshRead = time.Now()
			t.send("heard", map[string][]int64{"ids": ids})
			if msgs, err = t.context(); err != nil {
				log.Printf("console: the chat context of %s: %v", t.p.Name, err)
				t.fail("The project could not be read.")
				return
			}
			refused = 0
			continue
		}
		if ended {
			if len(answer.ToolCalls) == 0 && len(t.heldCases()) > 0 {
				msgs = t.lastCall(msgs[0], endedInText)
				continue
			}
			if t.replyOpens(row) {
				if err := t.handOn(strconv.FormatInt(t.wakeRow, 10), factoryd.ReplyTell, row.Content, nil); err != nil {
					log.Printf("console: the case of a wake's reply on %s: %v", t.p.Name, err)
				}
			}
			t.questionTurn(row)
			t.send("done", struct{}{})
			t.startRead()
			return
		}
		t.toolCalls += len(answer.ToolCalls)
		if refused == refusedRounds || t.toolCalls >= turnToolCalls {
			t.handUp(factoryd.RungTwoStopped)
			stopped := fmt.Sprintf("The turn stopped: in its last %d rounds every action was refused or read what it had read before. Send a message to go on.", refusedRounds)
			if refused != refusedRounds {
				stopped = fmt.Sprintf("The turn stopped at its bound of %d tool calls. Send a message to go on.", turnToolCalls)
			}
			if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: stopped}); ok {
				t.carryQuestion()
				t.send("text", map[string]string{"text": stopped})
				t.send("done", struct{}{})
			}
			return
		}
		msgs = append(append(msgs, answer), results...)
		if refusal != "" {
			msgs = append(msgs, factoryd.OperatorMessage{Role: "user", Content: refusal})
		}
	}
}

// openAsk reports whether row m, settled by settleRows, asks the human and
// stands open: the inbox lists it first, and Clear leaves it in view.
func openAsk(m messenger.ChatMessage) bool {
	return (messenger.AskFamily(m) != "" || choicePoke(m)) && !m.Settled
}

// wakeCasesGone is the stop of a case's wake whose every case ended by
// another's hand since the wake: withdrawn, or answered by a human. ""
// while one waits for the turn, or the turn answered it.
func (t *turn) wakeCasesGone() string {
	if !t.a.caseWake() || len(t.wakeCases) == 0 {
		return ""
	}
	ctx := metrics.Detached(t.r.Context())
	var gone []string
	for _, id := range t.wakeCases {
		k, err := t.c.cfg.CaseByID(ctx, id)
		switch {
		case err != nil:
			return ""
		case k.Status == cases.CaseWithdrawn:
			gone = append(gone, fmt.Sprintf("case %d was withdrawn", id))
		case k.Status == cases.CaseResolved && k.Resolution != nil && k.Resolution.Rung == 3:
			gone = append(gone, fmt.Sprintf("case %d was answered by %s", id, k.Resolution.By))
		default:
			return ""
		}
	}
	return "The turn stopped before its next call: " + textutil.AndList(gone) + ", so no case waits for it."
}

// cardMention is a card's issue number in a reply.
var cardMention = regexp.MustCompile(`#(\d+)\b`)

// staleAsk is the refusal of answer, a reply that ends the turn as text,
// when it names a card whose case a human answered after the turn began
// and after its last read of that card: the reply would speak of an ask
// that stands no more. It refuses once a turn; "" lets the reply through.
func (t *turn) staleAsk(answer factoryd.OperatorMessage) string {
	if t.staleRefused || len(answer.ToolCalls) > 0 || t.c.cfg.CasesOf == nil {
		return ""
	}
	ctx := metrics.Detached(t.r.Context())
	prose := brief.CodeSpan.ReplaceAllString(brief.FencedBlock.ReplaceAllString(answer.Content, ""), " ")
	seen := map[int64]bool{}
	for _, m := range cardMention.FindAllStringSubmatch(prose, staleCards) {
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || seen[n] {
			continue
		}
		seen[n] = true
		k, ok, err := t.c.cfg.Tasks.TaskByIssue(ctx, t.p.Repository, n)
		if err != nil || !ok {
			continue
		}
		all, err := t.c.cfg.CasesOf(ctx, k.ID)
		if err != nil {
			log.Printf("console: the cases of %s: %v", k.ID, err)
			continue
		}
		since, after := t.began, "this turn began"
		if at, ok := t.cardReads[k.ID]; ok {
			since, after = at, fmt.Sprintf("this turn last read #%d", n)
		}
		for _, c := range slices.Backward(all) {
			if c.Status == cases.CaseResolved && c.ResolvedAt != nil && c.ResolvedAt.After(since) && c.Resolution != nil && c.Resolution.Rung == 3 {
				t.staleRefused = true
				return fmt.Sprintf("Refused: case %d of #%d was answered by %s at %s, after %s, so this reply speaks of an ask that stands no more. Read #%d again, then reply on what holds now.",
					c.ID, n, c.Resolution.By, kernel.Moment{At: *c.ResolvedAt, Layout: "15:04:05"}.Words(), after, n)
			}
		}
	}
	return ""
}

// staleCards bounds the card mentions staleAsk reads in one reply.
const staleCards = 10

// refusedRounds bounds a turn's rounds in a row whose every tool call was
// refused or read nothing new (readAgain): an agent that corrects nothing,
// or watches by reading, in that many ends its turn, and not the chat's
// budget. The cases of its wakes go to the human (handUp).
const refusedRounds = 5

// turnToolCalls bounds a turn's tool calls: past every turn of the
// factory's first months, whose longest research read 489.
const turnToolCalls = 500

// readSum is a read's result as a turn last saw it, and when it first
// answered so.
type readSum struct {
	sum [sha256.Size]byte
	at  time.Time
}

// readAgain says a read of tool name with args answers result as it did
// earlier in this turn, and since when: nothing it reads has moved.
func (t *turn) readAgain(name, args, result string) (time.Time, bool) {
	var v any
	_ = json.Unmarshal([]byte(cmp.Or(args, "{}")), &v)
	key, _ := json.Marshal([]any{name, v})
	sum := sha256.Sum256([]byte(result))
	if was, ok := t.readSums[string(key)]; ok && was.sum == sum {
		return was.at, true
	}
	if t.readSums == nil {
		t.readSums = map[string]readSum{}
	}
	t.readSums[string(key)] = readSum{sum, time.Now()}
	return time.Time{}, false
}

// unmoved is the result of a read that answers what it answered at at.
func unmoved(at time.Time) string {
	return "Nothing moved since " + kernel.Moment{At: at, Layout: "15:04:05"}.Words() + ": this read answers what it answered then, which you have above. " +
		"`watch_card` wakes this thread when a card ends, `set_timer` at a time you set: set one and end the turn instead of reading again."
}

// questionTurn settles the thread's open question at the turn's end: the
// reply after a carried question clears it — unless the turn ends on an
// ask, which waits for the human rather than answers them — and any
// other reply that leaves a question behind marks it carried, so the
// next turn's prompt carries it (card #1345).
func (t *turn) questionTurn(row messenger.ChatMessage) {
	t.settleQuestion(row.Kind != messenger.MessageAsk)
}

// asksQuestion is the label model's fact whether a human's text asks a
// question, on chat task taskID's account. A call that fails is no fact:
// the thread keeps no open question for the text.
func (c *Console) asksQuestion(ctx context.Context, taskID, text string) bool {
	if c.cfg.Facts == nil {
		return false
	}
	asks, err := c.cfg.Facts.TextFact(ctx, taskID, policy.PurposeAskedQuestion, text)
	if err != nil {
		log.Printf("console: does the message of %s ask a question: %v", taskID, err)
	}
	return asks
}

// carryQuestion marks the thread's open question carried at the end of a
// turn that gave no reply, a stop for money or a failure: it answers
// nothing, so it clears nothing, and the next turn's prompt carries the
// question. The human's own Stop press settles none, on purpose.
func (t *turn) carryQuestion() { t.settleQuestion(false) }

// settleQuestion carries the thread's open question, and clears it first
// when it was carried and the turn's reply answers it.
func (t *turn) settleQuestion(answers bool) {
	ctx := metrics.Detached(t.r.Context())
	q, passed, err := t.c.cfg.Chat.ChatOpenQuestion(ctx, t.p.Repository, t.owner, t.conv)
	if err != nil {
		log.Printf("console: the open question of %s on %s: %v", t.owner, t.p.Repository, err)
		return
	}
	switch {
	case q == "":
	case answers && t.carried && q == t.carriedQuestion:
		if err := t.c.cfg.Chat.PutChatQuestion(ctx, t.p.Repository, t.owner, t.conv, "", false); err != nil {
			log.Printf("console: clear the open question of %s on %s: %v", t.owner, t.p.Repository, err)
		}
	case !passed:
		if err := t.c.cfg.Chat.PutChatQuestion(ctx, t.p.Repository, t.owner, t.conv, q, true); err != nil {
			log.Printf("console: carry the open question of %s on %s: %v", t.owner, t.p.Repository, err)
		}
	}
}

// land puts the messages that joined the turn, rows ids, after the rows
// it stored so far, where the context reads them, and takes the cases of
// the wakes among them (wakeCases). A row another turn already landed
// lands nowhere: its id comes back 0 and the turn did not read it.
func (t *turn) land(ids []int64) {
	for _, id := range ids {
		landed, err := t.c.cfg.Chat.StartQueued(metrics.Detached(t.r.Context()), t.p.Repository, t.owner, id)
		if err != nil {
			log.Printf("console: land the joined message %d of %s on %s: %v", id, t.owner, t.p.Repository, err)
			continue
		}
		if landed > 0 {
			// a case wake's row it reads makes the case this turn's own
			t.landed = append(t.landed, landed)
			t.wakeCases = append(t.wakeCases, t.c.books.noted(t.key(), id)...)
		}
	}
}

// landUnread starts the thread's rows still queued — a stop left them
// unread — so this turn, of any kind, reads them first.
func (t *turn) landUnread() {
	ctx := metrics.Detached(t.r.Context())
	rows, err := t.c.cfg.Chat.ChatMessages(ctx, t.p.Repository, t.owner, t.conv, compactRead)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		return
	}
	var ids []int64
	for _, m := range rows {
		if m.Queued {
			ids = append(ids, m.ID)
		}
	}
	t.land(ids)
}

// queuedRows says the thread still holds rows in the queue; a read that
// fails says yes, so its caller's turn rather than a skip settles them.
func (t *turn) queuedRows() bool {
	ctx := metrics.Detached(t.r.Context())
	rows, err := t.c.cfg.Chat.ChatMessages(ctx, t.p.Repository, t.owner, t.conv, compactRead)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		return true
	}
	return slices.ContainsFunc(rows, func(m messenger.ChatMessage) bool { return m.Queued })
}

// inboxMergeRefusal answers a merge decision in the inbox on a merge rule
// other than auto, where a human decides every merge.
const inboxMergeRefusal = "A human approves merges on merge rule human: "

// inboxMerge refuses tool name when it decides a merge in the inbox on a
// merge rule other than auto; a thread of the human's own proposes it.
func (t *turn) inboxMerge(name string) error {
	if name != "approve_merge" && name != "deny_merge" || t.a.mergeRule == policy.MergeAuto {
		return nil
	}
	th, _, err := t.c.cfg.Chat.Conversation(t.r.Context(), t.p.Repository, t.owner, t.conv)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		return refuse(http.StatusInternalServerError, "cannot read the conversation")
	}
	if th.Inbox {
		return refuseAgent(http.StatusForbidden, inboxMergeRefusal+t.a.foundStep())
	}
	return nil
}

// call runs one tool call of the agent, or proposes it when the chat's
// confirm names it, the call closes a plan whose criteria stand open
// (waivesCriteria), or the tool is the human's alone to decide, except the
// Waker's answer on a case, which Act's rule for the autonomy level judges
// alone, and
// answers the result the agent reads, the proposal's token and the HTTP
// status a refusal answered, 0 for none.
func (t *turn) call(call factoryd.OperatorCall) (result, proposal string, status int) {
	tool, ok := t.c.chatTool(call.Name)
	t.pool = nil
	var in toolInput
	args := call.Arguments
	if ok {
		args = tool.normalized(args)
	}
	refusal := t.stepRefusal(call.Name)
	switch {
	case refusal != "":
		result, status = refusal, http.StatusConflict
	case call.Name == ToolSchemaName:
		result = t.toolSchema(cmp.Or(args, "{}"))
	case !ok:
		result = "There is no tool " + call.Name + "."
	case t.unfetched(call.Name):
		result, status = fmt.Sprintf("Refused: %s is a rare tool and its schema is not in this thread. Call %s with name %q, then call %s.", call.Name, ToolSchemaName, call.Name, call.Name), http.StatusConflict
	case t.parked[call.Name]:
		result = "Refused: an open ask of this thread binds `" + call.Name + "`, and only the human's press runs it. " + askOpenRule
	case t.gate(call.Name, &result):
	case json.Unmarshal([]byte(cmp.Or(args, "{}")), &in) != nil:
		result = "The arguments are no JSON object of " + call.Name + "'s parameters."
	default:
		asked := in
		kept, err := t.keptCall(tool, args, in)
		if err != nil {
			result, status = "Refused: "+t.sentence(err), refusalCode(err)
			break
		}
		in = kept
		in.Seen = "" // the state an offer judged, which no call of the agent names
		if err := t.inboxMerge(tool.name); err != nil {
			result, status = "Refused: "+t.sentence(err), refusalCode(err)
			break
		}
		if err := t.byTaskID(&in); err != nil {
			result, status = "Refused: "+t.sentence(err), refusalCode(err)
			break
		}
		confirm := slices.Contains(t.cfg.Confirm, tool.name) || tool.name == "close" && t.c.waivesCriteria(t.r.Context(), in.TaskID)
		if !tool.memberOnly && (!confirm || t.a.caseWake() && t.rungTwoEnds(tool.name, in)) {
			t.a.decider = "agent"
			out, code := t.runTool(tool, args, in)
			return out, "", code
		}
		if err := t.admitTool(tool.name, in); err != nil {
			result, status = "Refused: "+t.sentence(err), refusalCode(err)
			break
		}
		desc, err := t.describe(tool, &in)
		if err = keptRefusal(tool.name, in, err); err != nil {
			result, status = "Refused: "+t.sentence(err), refusalCode(err)
			break
		}
		raw := json.RawMessage(cmp.Or(args, "{}"))
		if !reflect.DeepEqual(in, asked) {
			raw, _ = json.Marshal(in)
		}
		if t.a.wake {
			return t.pressAsk(tool.name, raw)
		}
		p := t.keep("proposal", tool.name, raw, desc)
		if p.Token == "" {
			result = "The proposal could not be stored; nothing runs."
			break
		}
		event := map[string]any{"id": p.Token, "tool": tool.name, "arguments": raw, "description": desc, "expires": p.ExpiresAt}
		if preview := p.Pool.Preview(); preview != nil {
			event["pool"] = preview
		}
		t.send("proposal", event)
		return fmt.Sprintf("Proposed to %s: %s. Nothing runs until they press Do it.", t.owner, strings.TrimSuffix(desc, ".")), p.Token, 0
	}
	t.block(call.Name, args, 0, result)
	return result, "", status
}

// pressAsk is the answer to a call that needs a human's press in a turn no
// human started: nobody reads a proposal there, so the call becomes an ask
// whose Do it choice runs it, and the turn ends on it.
func (t *turn) pressAsk(name string, raw json.RawMessage) (string, string, int) {
	ask, ok := t.c.chatTool("ask")
	if !ok {
		return "There is no tool ask.", "", 0
	}
	if t.ask != nil {
		return "Refused: this turn's ask stands already, and one ask ends a turn: offer `" + name + "` once the human has answered it.", "", http.StatusConflict
	}
	const doIt = "Do it"
	args, _ := json.Marshal(map[string]any{"ask": "This needs your press.", "choices": []string{doIt, "Leave it"},
		"tool": name, "args": raw, "choice": doIt})
	var in toolInput
	_ = json.Unmarshal(args, &in)
	t.a.decider = "agent"
	out, code := t.runTool(ask, string(args), in)
	return out, "", code
}

// rungTwoEnds says call in of tool name ends rung 2's case in its wake, so
// it runs as the agent at every level, past the confirm list: an answer to
// the case, the room on a card that holds a live case, which Act proposes
// below autonomous, or a plan's answer or request for changes, whose guard
// refuses rung 2 below full auto with the hand-up's words. A room on a
// card with no live case would run on no case, which Act never proposes,
// so it stays on the confirm list.
func (t *turn) rungTwoEnds(name string, in toolInput) bool {
	switch name {
	case "answer":
		return in.CaseID != 0 || in.Revision != 0
	case "request_changes":
		return true
	case "give_room":
		k, err := t.card(in)
		if err != nil {
			return false
		}
		live, err := t.c.newestCase(t.r.Context(), k)
		return err == nil && live.ID != 0
	}
	return false
}

// tokenMask stands in for a GitHub token in every message, row and log
// line.
const tokenMask = "[token]"

// runTool runs tool with its arguments args (in, decoded) as the human:
// a tool block, and for a write that took effect an applied line with its
// undo, when it has one. It answers the result and the HTTP status a
// refusal answered, 0 for none.
func (t *turn) runTool(tool chatTool, args string, in toolInput) (string, int) {
	var named map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &named) == nil {
		t.present = make(map[string]bool, len(named))
		for k := range named {
			t.present[k] = true
		}
	}
	start := time.Now()
	if err := t.admitTool(tool.name, in); err != nil {
		result := "Refused: " + t.sentence(err)
		t.block(tool.name, args, time.Since(start), result)
		return result, refusalCode(err)
	}
	var proposed bool
	t.a.proposed = &proposed
	out, inv, err := t.runWrite(tool, in)
	err = keptRefusal(tool.name, in, err)
	t.a.proposed = nil
	result := out
	code := 0
	if err != nil {
		result, code = "Refused: "+t.sentence(err), refusalCode(err)
	}
	result = sanitize.Inbound(result)
	if err == nil && tool.reads() {
		if at, same := t.readAgain(tool.name, args, result); same {
			result, code = unmoved(at), http.StatusNotModified
		}
		t.noteRead(tool.name, args, len(result))
		if in.TaskID != "" {
			if t.cardReads == nil {
				t.cardReads = map[string]time.Time{}
			}
			t.cardReads[in.TaskID] = time.Now()
		}
	}
	t.block(tool.name, args, time.Since(start), result)
	if t.viewEvent != nil {
		t.send("view", t.viewEvent)
		t.viewEvent = nil
	}
	if err != nil || !tool.write || proposed {
		return result, code
	}
	applied := map[string]string{"tool": tool.name, "result": out}
	if inv != nil {
		args, _ := json.Marshal(inv.args)
		applied["undo"] = t.keep("undo", inv.tool, args, tool.name).Token
	}
	switch {
	case applied["undo"] != "":
		result += " The human may undo it."
	case tool.name != "answer" || in.Action == "" || cases.FinalAction(in.Action):
		result += noUndoSentence
	}
	t.send("applied", applied)
	return result, code
}

// noUndoSentence ends the stored result of a write that has no inverse;
// an answer that names an action ends with it as the action table marks
// the action (cases.Action.Final).
const noUndoSentence = " It cannot be undone."

// block sends a tool block: the call, its arguments (as a string when
// they are no JSON), how long it took, the result truncated to fit.
func (t *turn) block(name, args string, took time.Duration, result string) {
	arguments := json.RawMessage(cmp.Or(args, "{}"))
	if !json.Valid(arguments) {
		arguments, _ = json.Marshal(args)
	}
	// a refusal is read whole, within reason: a Forgejo message is not bounded
	limit := 300
	if strings.HasPrefix(result, "Refused: ") {
		limit = 2000
	}
	result = textutil.Truncate(result, limit)
	event := map[string]any{"name": name, "arguments": arguments,
		"duration_ms": took.Milliseconds(), "result": result}
	if t.trail != "" {
		event["trail"] = textutil.Truncate(t.trail, 8000)
	}
	t.send("tool", event)
}

// sentence is errSentence for the turn's actor.
func (t *turn) sentence(err error) string { return errSentence(t.a, err) }

// briefTry is the try on which tool files its brief at the filing door:
// one more than the agent's rounds the door refused, and a human's Do it
// files on the last, as the proposal it confirms already passed the door.
func (t *turn) briefTry(tool string) int {
	if t.a.decider == "member" {
		return brief.Tries
	}
	return t.briefs.Try(tool)
}

// briefDone notes the door's verdict on tool's brief in this round: a
// refusal, or a brief that passed.
func (t *turn) briefDone(tool string, err error) {
	var no *briefRefusal
	switch {
	case errors.As(err, &no):
		if t.round == nil {
			t.round = map[string]bool{}
		}
		t.round[tool] = true
	case err == nil && !t.round[tool]:
		if t.round == nil {
			t.round = map[string]bool{}
		}
		t.round[tool] = false
	}
}

// endBriefRound counts the round's tries: a tool the door refused in it
// takes one more try, a tool whose briefs all passed starts anew.
func (t *turn) endBriefRound() {
	for tool, refused := range t.round {
		if refused {
			t.briefs.Refused(tool)
		} else {
			t.briefs.Reset(tool)
		}
	}
	t.round = nil
}

// forgejoCause is a Forgejo failure's own sentence: Forgejo's message
// when its API answered one, else the error's scrubbed words — the <err>
// a site's own refusal sentence embeds.
func forgejoCause(err error) string {
	var fj *forgejoRefusal
	var api *apiError
	if errors.As(err, &fj) {
		err = fj.err
	}
	if errors.As(err, &api) {
		return api.reason()
	}
	return errText(err)
}

// errSentence is err as a's human and the agent read it, the cause of a
// failure that is no refusal logged.
func errSentence(a actor, err error) string {
	var no *refusal
	var fj *forgejoRefusal
	var stale factoryd.ErrStalePlan
	var api *apiError
	switch {
	case errors.As(err, &no):
		return no.msg
	case errors.Is(err, errLoggedOut):
		log.Printf("console: %s via %s: %v", a.who(), a.via, err)
		what := "do the step"
		if errors.As(err, &fj) {
			what = fj.what
		}
		return loginEnded(what)
	case errors.As(err, &fj) && fj.say != "":
		log.Printf("console: %s via %s: %v", a.who(), a.via, err)
		return fmt.Sprintf(fj.say, forgejoCause(err))
	case errors.As(err, &fj) && errors.As(fj.err, &api):
		log.Printf("console: %s via %s: %v", a.who(), a.via, err)
		return "Forgejo refused to " + fj.what + ": " + api.reason()
	case errors.As(err, &fj):
		log.Printf("console: %s via %s: %v", a.who(), a.via, err)
		return "Forgejo refused to " + fj.what + ": " + errText(fj.err) + ". Try again in a moment."
	case errors.As(err, &stale):
		return stale.Error()
	}
	log.Printf("console: %s via %s: %v", a.who(), a.via, err)
	return "The action failed: " + errText(err) + ". Try the call again, or read the board to see the factory's state."
}

// refusalCode is err's HTTP status when err is a refusal, 0 for any
// other error: the code the history keeps beside the refusal's sentence.
func refusalCode(err error) int {
	var no *refusal
	if errors.As(err, &no) {
		return no.status
	}
	return 0
}

// chatProposal answers POST /projects/{name}/chat/proposals/{id}: the
// human's Do it runs the proposal, streamed as a turn is. Its body may
// correct a set_pool proposal's amount — one correction object, decoded
// and judged against the stored proposal before the token is spent, so a
// wrong correction leaves the proposal usable. A pool press writes once,
// before any stream: the human is re-admitted through the tool's own
// approver rule and the conversation binds first, so a refused admission
// or a failed bind answers before anything writes; the guarded writer
// runs once for a valid press, and only the successful already-landed
// result streams — every other outcome is the typed press's real HTTP
// status, never an SSE refusal. A captured pool change whose file moved
// since the proposal answers 409 without a write; that attempt was
// valid, the token stays spent and the change is proposed anew.
func (c *Console) chatProposal(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	fix, err := readPoolCorrection(r)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if err := t.press(r.PathValue("id"), fix, func() { t.open(w) }); err != nil {
		c.fail(w, r, err)
	}
}

// press runs the human's proposal id, corrected by fix when it is one,
// as chatProposal's Do it does. A refusal before the stream opens is the
// error; open starts the stream once the proposal is taken and its
// thread bound.
func (t *turn) press(id string, fix *poolCorrection, open func()) error {
	c := t.c
	if fix != nil {
		p, err := t.peek("proposal", id)
		if err != nil {
			return err
		}
		if err := fix.against(p); err != nil {
			return err
		}
	}
	p, err := t.take("proposal", id)
	if err != nil {
		return err
	}
	if p.Pool != nil {
		if err := t.readmit(p.Tool); err != nil {
			return err
		}
		t.pool = p.Pool
		if err := t.checkPool(&toolInput{}); err != nil {
			return err
		}
		if err := t.inThread(p.Conversation); err != nil {
			return err
		}
		pr := t.poolPress(p, fix)
		if pr.err != nil {
			return pr.err
		}
		pos, wait := c.turns.enter(t.key())
		defer c.turns.leave(t.key())
		t.detach()
		open()
		t.takeTurn(pos, wait)
		t.poolLanded(p, fix, pr)
		return nil
	}
	if err := t.inThread(p.Conversation); err != nil {
		return err
	}
	pos, wait := c.turns.enter(t.key())
	defer c.turns.leave(t.key())
	t.detach()
	open()
	leave := t.pressTurn(pos, wait)
	defer leave()
	t.apply(p, fix)
	return nil
}

// pressTurn takes the thread's turn for a pressed proposal at pos behind
// wait, its stop entered first, as say's is: a stop reaches the press
// before a message that comes while its tool runs. The wait runs out, as
// the proposal is spent and its tool runs; the stop ends the follow-up
// turn (apply). leave takes the stop back.
func (t *turn) pressTurn(pos int, wait <-chan struct{}) (leave func()) {
	sctx, cancel := context.WithCancel(t.r.Context())
	t.stopEntry = t.c.stops.enter(t.key(), cancel)
	t.takeTurn(pos, wait)
	t.sctx = sctx
	return func() {
		t.c.stops.leave(t.key(), t.stopEntry)
		cancel()
	}
}

// poolCorrection is a human's correction of a set_pool proposal's
// amount: eur alone, as the one number the human may change of what the
// proposal captured — the operation, the reason and the baseline stay the
// row's.
type poolCorrection struct{ eur float64 }

// correctionForm is what a corrected press's body holds, as its refusals
// name it.
const correctionForm = `one JSON object {"correction":{"eur":12}} and nothing else`

// correctionBytes is the most a corrected press's body holds. One byte
// past it and the body refuses whole, never reads as its first bytes
// alone: a correction hidden past the bound must not read as none.
const correctionBytes = 8 << 10

// readPoolCorrection is the correction in the press's request: a body
// holding none — the plain press of today — answers nil. A body over
// correctionBytes never reads as a shorter one: it refuses whole. A body
// holding one must be exactly the correction object: null, a string, a
// bool, an object or an array for eur, a second correction, a field
// beside eur, a duplicate of either, or JSON after the object refuses
// with 400.
func readPoolCorrection(r *http.Request) (*poolCorrection, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, correctionBytes+1))
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "The correction's body does not read. Press the proposal again.")
	}
	if len(body) > correctionBytes {
		return nil, refuse(http.StatusBadRequest, fmt.Sprintf("The correction's body is over %d bytes. Press the proposal again.", correctionBytes))
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	return decodePoolCorrection(body)
}

// decodePoolCorrection is readPoolCorrection's judgement of a body that
// holds one.
func decodePoolCorrection(body []byte) (*poolCorrection, error) {
	wrong := func() error {
		return refuse(http.StatusBadRequest, "The correction is "+correctionForm+".")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	next := func() (json.Token, error) {
		tok, err := dec.Token()
		if err != nil {
			return nil, wrong()
		}
		return tok, nil
	}
	delim := func(tok json.Token, open byte) bool {
		d, ok := tok.(json.Delim)
		return ok && d == json.Delim(open)
	}
	tok, err := next()
	if err != nil {
		return nil, err
	}
	if !delim(tok, '{') {
		return nil, wrong()
	}
	var fix poolCorrection
	correction, eur := false, false
	for dec.More() {
		k, err := next()
		if err != nil {
			return nil, err
		}
		switch k.(string) {
		case "correction":
			if correction {
				return nil, wrong()
			}
			correction = true
			tok, err := next()
			if err != nil {
				return nil, err
			}
			if !delim(tok, '{') {
				return nil, wrong()
			}
			for dec.More() {
				k, err := next()
				if err != nil {
					return nil, err
				}
				if k.(string) != "eur" || eur {
					return nil, wrong()
				}
				eur = true
				tok, err := next()
				if err != nil {
					return nil, err
				}
				n, ok := tok.(json.Number)
				if !ok {
					return nil, wrong()
				}
				f, err := n.Float64()
				if err != nil {
					return nil, refuse(http.StatusBadRequest, "a pool change's amount is a finite number in EUR")
				}
				fix.eur = f
			}
			if tok, err = next(); err != nil {
				return nil, err
			}
			if !delim(tok, '}') {
				return nil, wrong()
			}
		default:
			return nil, wrong()
		}
	}
	if tok, err = next(); err != nil {
		return nil, err
	}
	if !delim(tok, '}') || !correction || !eur {
		return nil, wrong()
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, wrong()
	}
	return &fix, nil
}

// against judges the correction against the proposal it corrects: only a
// set_pool proposal's amount may be corrected, and the amount takes the
// change's own rules — poolCents' with the row's captured action, reason
// and source, so the correction writes no operation, reason or baseline
// of its own.
func (c *poolCorrection) against(p messenger.ChatProposal) error {
	if p.Pool == nil {
		return refuse(http.StatusBadRequest, fmt.Sprintf("You cannot correct a %s proposal. You can correct only the pool's amount.", p.Tool))
	}
	if _, err := poolCents(poolChange{action: p.Pool.Action, eur: c.eur, reason: p.Pool.Reason, source: p.Pool.Source}); err != nil {
		return err
	}
	return nil
}

// stalePool is the captured pool change's guard before the stream: the
// blob sha its proposal read against the project file on infra's main
// now, with the write's own refusals — the file gone, or changed since
// the proposal, which nothing rebases onto. The guarded writer checks
// again under its lock.
func (t *turn) stalePool(source string) error {
	path := policy.ProjectFile(t.p.Name)
	_, blob, present, err := t.c.infraFile(t.r.Context(), path)
	switch {
	case err != nil:
		return err
	case !present:
		return refuse(http.StatusNotFound, "There is no file "+path+" on infra's main.")
	case blob != source:
		return refuse(http.StatusConflict, fmt.Sprintf("%s changed since the change was proposed (its blob is now %s): read it again and propose the change anew", path, blob))
	}
	return nil
}

// apply is the human's Do it on proposal p — fix, when the press
// corrected it, the one amount the row lets change — the tool runs with
// its stored arguments, streamed, and the result lands in the
// conversation (pressed).
func (t *turn) apply(p messenger.ChatProposal, fix *poolCorrection) {
	t.a.decider = "member"
	t.pool = p.Pool
	var in toolInput
	tool, ok := t.c.chatTool(p.Tool)
	result := "There is no tool " + p.Tool + "."
	code := 0
	start := time.Now()
	if ok && json.Unmarshal(p.Args, &in) == nil {
		if fix != nil {
			// the corrected press runs the captured change with its amount
			// alone changed, in the row's arguments and in the tool's input
			in.EUR = fix.eur
			if b, err := json.Marshal(poolArgs{Action: p.Pool.Action, EUR: fix.eur, Reason: p.Pool.Reason}); err == nil {
				p.Args = b
			}
		}
		result, code = t.runTool(tool, string(p.Args), in)
	}
	t.pressed(p, string(p.Args), start, result, code)
}

// pressed lands press p's result, its call with args run from start, as
// the press's do- row. A refusal feeds the agent a turn, which reads the
// refused row and answers it as an in-turn refusal; a success ends the
// stream.
func (t *turn) pressed(p messenger.ChatProposal, args string, start time.Time, result string, code int) {
	t.freshRead = time.Now()
	if _, ok := t.save(messenger.ChatMessage{Role: "assistant", ToolCalls: []messenger.ChatToolCall{
		{ID: "do-" + p.Token[:12], Name: p.Tool, Arguments: args, Result: result, At: start,
			Ms: time.Since(start).Milliseconds(), ReadAt: t.freshRead, Status: code}}}); !ok {
		return
	}
	if !strings.HasPrefix(result, "Refused: ") {
		t.send("done", struct{}{})
		return
	}
	// the follow-up turn is stoppable as a sent message's turn is, on the
	// press's stop (pressTurn); a stop while the tool ran skips it, and the
	// applied tool stands
	release := t.c.turns.slot(t.sctx, t.p.Repository, t.parallelTurns())
	if release == nil {
		t.stopEnd("")
		return
	}
	defer release()
	task, err := t.c.cfg.Chat.EnsureChatTask(t.r.Context(), t.p.Name, t.p.Repository, t.cfg.MonthlyEUR, time.Now())
	if err != nil {
		log.Printf("console: the chat task of %s: %v", t.p.Name, err)
		t.fail("The chat's task could not be read.")
		return
	}
	t.run(task.ID, "")
}

// chatUndo answers POST /projects/{name}/chat/undo/{token}: the inverse
// of an applied action run as the human, named by the tool it undoes and
// with no undo of its own, streamed as a turn is.
func (c *Console) chatUndo(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	u, err := t.take("undo", r.PathValue("token"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if err := t.inThread(u.Conversation); err != nil {
		c.fail(w, r, err)
		return
	}
	pos, wait := c.turns.enter(t.key())
	defer c.turns.leave(t.key())
	t.detach()
	t.open(w)
	t.takeTurn(pos, wait)
	t.a.decider = "member"
	start := time.Now()
	in := toolInput{undo: true}
	out, err := "", error(refuse(http.StatusNotFound, "There is no tool "+u.Tool+"."))
	if i := slices.IndexFunc(tools, func(tool chatTool) bool { return tool.name == u.Tool }); i >= 0 && json.Unmarshal(u.Args, &in) == nil {
		if e := t.admitTool(tools[i].name, in); e != nil {
			out, err = "", e
		} else {
			out, _, err = t.runWrite(tools[i], in)
		}
	}
	result := out
	if err != nil {
		result = "Refused: " + t.sentence(err)
	}
	t.block("undo "+u.Description, "{}", time.Since(start), result)
	if err == nil {
		t.send("applied", map[string]string{"tool": u.Description, "result": out})
	}
	if _, ok := t.save(messenger.ChatMessage{Role: "assistant", Content: "Undo of " + u.Description + ": " + result}); ok {
		t.send("done", struct{}{})
	}
}

// context is the turn's conversation for the model: the system prompt
// with the thread's summary, its rows after the summary as the turn
// replays them, and the project now (agentNow) at the tail of the last
// message (nowMark): the time, the status line read at this turn's start,
// the line of its sandbox images and the thread's open question when a
// reply passed it. The system prompt and the
// replay are the same bytes from turn to turn of a thread, a compaction's
// new summary aside, so the provider's prompt cache serves them; what the
// turn reads now rides the last message, whose stored row replays later
// without it. The board and the events are the
// tools'. The turn stamps every tool result it stores with the time of
// this read.
func (t *turn) context() ([]factoryd.OperatorMessage, error) {
	status, err := t.snapshot()
	if err != nil {
		return nil, err
	}
	th, _, err := t.c.cfg.Chat.Conversation(t.r.Context(), t.p.Repository, t.owner, t.conv)
	if err != nil {
		return nil, err
	}
	history, err := t.c.cfg.Chat.ChatMessages(t.r.Context(), t.p.Repository, t.owner, t.conv, chatContextMax)
	if err != nil {
		return nil, err
	}
	t.attachRows(t.r.Context(), history)
	t.attached = slices.ContainsFunc(history, func(m messenger.ChatMessage) bool { return len(m.Attachments) > 0 })
	live := liveRows(th, history)
	t.fetched = threadTools(live)
	t.skills = threadSkills(live, t.change())
	now := status
	if line := imagesFact(t.p); line != "" {
		now += "\n" + line
	}
	f := t.agentFacts()
	f.Summary = th.Summary
	t.carriedQuestion, t.carried = "", false
	if q, passed, err := t.c.cfg.Chat.ChatOpenQuestion(t.r.Context(), t.p.Repository, t.owner, t.conv); err != nil {
		log.Printf("console: the open question of %s on %s: %v", t.owner, t.p.Repository, err)
	} else if q != "" && passed {
		t.carriedQuestion, t.carried = q, true
	}
	system, err := prompts.Build(t.step(), f)
	if err != nil {
		return nil, err
	}
	msgs := append([]factoryd.OperatorMessage{factoryd.SystemMessage(system)}, t.replay(live)...)
	return withNow(msgs, agentNow(t.freshRead, sanitize.Inbound(now), t.carriedQuestion)), nil
}

// nowMark parts a turn's last user message from the project now that
// rides its tail.
const nowMark = "\n\n---\n"

// withNow is msgs with block, the project now, at the tail of their last
// message when that is a user's, the human's or a wake's, under nowMark,
// else as a user message of its own after a refused press's tool result:
// no two user messages stand in a row.
func withNow(msgs []factoryd.OperatorMessage, block string) []factoryd.OperatorMessage {
	if last := &msgs[len(msgs)-1]; last.Role == "user" {
		last.Content += nowMark + block
		return msgs
	}
	return append(msgs, factoryd.OperatorMessage{Role: "user", Content: block})
}

// replay is rows as the turn's context holds them, each tool call
// followed by its result. A row up to upto is an earlier turn's: its
// assistant words carry when they were said, and its read
// is left out for when it was read and the call that reads the present,
// so neither stands as the project now; a write's result, the record of
// an action, stays whole. A budget row, the factory's stop, and a stop
// row, a human's, are dropped: a resumed turn goes on from
// the message, the cut answer or the tool results it stopped at. A
// refusal row is the message the refused reply was answered with.
// refusedReply opens a refusal row as the turn's context replays it.
const refusedReply = "[the factory refused your reply] "

func (t *turn) replay(rows []messenger.ChatMessage) []factoryd.OperatorMessage {
	var msgs []factoryd.OperatorMessage
	for _, m := range rows {
		if m.Kind == messenger.MessageBudget || m.Kind == messenger.MessageStop {
			continue
		}
		earlier := m.ID <= t.upto
		om := factoryd.OperatorMessage{Role: m.Role, Content: m.Content}
		if m.Kind == messenger.MessageRefusal {
			// one fixed prefix, so the factory's refusal never reads as the
			// human's words
			om.Role, om.Content = "user", refusedReply+m.Content
		}
		if earlier && om.Role == "assistant" && m.Content != "" {
			om.Content = "[said at " + saidAt(m.At) + "] " + m.Content
		}
		var lines []string
		if len(m.Attachments) > 0 {
			// the human's images and documents ride the row as their
			// names and meta only: the model reads them by tool, never
			// from here
			var images, docs []string
			for _, a := range m.Attachments {
				name := fmt.Sprintf("%s (%s, %s)", a.Name, a.FileName, imageSize(a.Bytes))
				if strings.HasPrefix(a.ContentType, "image/") {
					images = append(images, name)
				} else {
					docs = append(docs, name)
				}
			}
			if len(images) > 0 {
				lines = append(lines, "[attached images: "+strings.Join(images, ", ")+"]")
			}
			if len(docs) > 0 {
				lines = append(lines, "[attached documents: "+strings.Join(docs, ", ")+"]")
			}
		}
		if len(lines) > 0 {
			if om.Content != "" {
				om.Content += "\n"
			}
			om.Content += strings.Join(lines, "\n")
		}
		for _, call := range m.ToolCalls {
			om.ToolCalls = append(om.ToolCalls, factoryd.OperatorCall{ID: call.ID, Name: call.Name, Arguments: objectArgs(call.Arguments)})
		}
		msgs = append(msgs, om)
		for _, call := range m.ToolCalls {
			result := call.Result
			if earlier && call.Name == ToolSchemaName {
				result = "[fetched in an earlier turn: the schema stands in your tool list]"
			}
			if earlier && isRead(call.Name) && !isPriced(call.Name) && !asked(call.Arguments) {
				if call.Name == "read_attachment" {
					result = "[read at " + saidAt(call.ReadAt) + ", in an earlier turn: its result is left out; the document is unchanged, call read_attachment again for the same words]"
				} else {
					result = "[read at " + saidAt(call.ReadAt) + ", in an earlier turn: its result is left out, as the project may have changed since; call " +
						call.Name + " again for the present]"
				}
			}
			msgs = append(msgs, factoryd.OperatorMessage{Role: "tool", ToolCallID: call.ID, Content: result})
		}
	}
	return msgs
}

// asked is true for a read's recorded arguments that carry an ask: its
// answer is a digest's, never the project's, and stays whole in replay.
func asked(args string) bool {
	var in struct {
		Ask string `json:"ask"`
	}
	return json.Unmarshal([]byte(cmp.Or(args, "{}")), &in) == nil && strings.TrimSpace(in.Ask) != ""
}

// imageSize is n bytes as the replay's names line shows it.
func imageSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
}

// imageNamed is the conversation's newest image under name. A name no
// human sent refuses naming the images there are.
func (t *turn) imageNamed(name string) (*messenger.ChatAttachment, error) {
	atts, err := t.c.cfg.Chat.ChatAttachments(t.r.Context(), t.p.Repository, t.owner, t.conv)
	if err != nil {
		return nil, err
	}
	var found *messenger.ChatAttachment
	var names []string
	for i := len(atts) - 1; i >= 0; i-- {
		if !strings.HasPrefix(atts[i].ContentType, "image/") {
			continue
		}
		if !slices.Contains(names, atts[i].Name) {
			names = append(names, atts[i].Name)
		}
		if atts[i].Name == name && found == nil {
			found = &atts[i]
		}
	}
	if found == nil {
		if len(names) == 0 {
			return nil, refuse(http.StatusBadRequest, fmt.Sprintf("no image %q: this conversation holds no image", name))
		}
		return nil, refuse(http.StatusBadRequest, fmt.Sprintf("no image %q: the conversation's images are %s", name, strings.Join(names, ", ")))
	}
	return found, nil
}

// lookImage is the analyze_image tool's run: the conversation's newest
// image under in.Name, looked at once by the vision model on the chat
// task's account.
func (t *turn) lookImage(in toolInput) (string, error) {
	if ask := strings.TrimSpace(in.Ask); utf8.RuneCountInString(ask) > 2000 {
		return "", refuse(http.StatusBadRequest, "ask: what to look for, at most 2000 characters")
	}
	found, err := t.imageNamed(in.Name)
	if err != nil {
		return "", err
	}
	b, err := t.c.cfg.Timelines.Get(t.r.Context(), fmt.Sprintf("attachments/%d/%d", found.Conversation, found.ID))
	if err != nil {
		return "", err
	}
	look, err := t.c.cfg.Operator.Vision(t.r.Context(), t.task, t.cfg.VisionModel, t.threadRef(), in.Ask, b, found.ContentType)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s (%s): %s", found.Name, found.FileName, look), nil
}

// assetExt is the extension an uploaded image's name takes from its
// content type.
var assetExt = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif"}

// assets resolves names to the conversation's images with their bytes, each
// named as its Forgejo asset (img1.png), a repeated name once. An unknown
// name refuses.
func (t *turn) assets(names []string) ([]upload, error) {
	return t.images(names, true)
}

// images are the thread's images names, each once, by the file names
// their assets take, with their bytes when read.
func (t *turn) images(names []string, read bool) ([]upload, error) {
	var out []upload
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			continue
		}
		found, err := t.imageNamed(name)
		if err != nil {
			return nil, err
		}
		up := upload{name: found.Name + assetExt[found.ContentType]}
		if read {
			if up.data, err = t.c.cfg.Timelines.Get(t.r.Context(), fmt.Sprintf("attachments/%d/%d", found.Conversation, found.ID)); err != nil {
				return nil, err
			}
		}
		out = append(out, up)
	}
	return out, nil
}

// withAssets is text ending in the line that names the assets the intake
// and the sessions read, or text whole without any.
func withAssets(text string, ups []upload) string {
	if len(ups) == 0 {
		return text
	}
	names := make([]string, len(ups))
	for i, u := range ups {
		names[i] = u.name
	}
	return text + "\n\nAttachments: " + strings.Join(names, ", ")
}

// uploadAssets posts each upload to the assets path on repository as a's
// decider (posterOf) and answers the sentence naming the images that did
// not go up as the thread names them, "" when all went up.
func (c *Console) uploadAssets(ctx context.Context, a actor, repository, path string, ups []upload) string {
	if len(ups) == 0 {
		return ""
	}
	var names []string
	for _, u := range ups {
		names = append(names, strings.TrimSuffix(u.name, filepath.Ext(u.name)))
	}
	poster, err := c.posterOf(ctx, a, repository)
	if err != nil {
		return " The project agent's token could not be read, so " + strings.Join(names, ", ") + " did not go up: attach them again with comment's attachments."
	}
	var failed []string
	for _, u := range ups {
		if err := c.as(ctx, poster.s, http.MethodPost, path+"?name="+url.QueryEscape(u.name), u, http.StatusCreated, nil); err != nil {
			log.Printf("console: upload %s to %s: %v", u.name, path, err)
			failed = append(failed, strings.TrimSuffix(u.name, filepath.Ext(u.name)))
		}
	}
	if len(failed) == 0 {
		return ""
	}
	return " Forgejo did not take " + strings.Join(failed, ", ") + ": attach them again with comment's attachments."
}

// document resolves the conversation's newest document under in.Name
// with its bytes. A name no human sent refuses naming the documents
// there are; a PDF refuses as not text.
func (t *turn) document(in toolInput) (*messenger.ChatAttachment, []byte, error) {
	atts, err := t.c.cfg.Chat.ChatAttachments(t.r.Context(), t.p.Repository, t.owner, t.conv)
	if err != nil {
		return nil, nil, err
	}
	var found *messenger.ChatAttachment
	var names []string
	for i := len(atts) - 1; i >= 0; i-- {
		if strings.HasPrefix(atts[i].ContentType, "image/") {
			continue
		}
		if !slices.Contains(names, atts[i].Name) {
			names = append(names, atts[i].Name)
		}
		if atts[i].Name == in.Name && found == nil {
			found = &atts[i]
		}
	}
	if found == nil {
		if len(names) == 0 {
			return nil, nil, refuse(http.StatusBadRequest, fmt.Sprintf("no document %q: this conversation holds no document", in.Name))
		}
		return nil, nil, refuse(http.StatusBadRequest, fmt.Sprintf("no document %q: the conversation's documents are %s", in.Name, strings.Join(names, ", ")))
	}
	if found.ContentType == "application/pdf" {
		return nil, nil, refuse(http.StatusBadRequest, fmt.Sprintf("%s (%s) is a PDF, not text: paste the words you need as text, or attach an image of the page.", found.Name, found.FileName))
	}
	b, err := t.c.cfg.Timelines.Get(t.r.Context(), fmt.Sprintf("attachments/%d/%d", found.Conversation, found.ID))
	if err != nil {
		return nil, nil, err
	}
	return found, b, nil
}

// readAttachment is the read_attachment tool's run: the conversation's
// newest document under in.Name, read by read_doc's engine with its chip
// label.
func (t *turn) readAttachment(in toolInput) (string, error) {
	found, b, err := t.document(in)
	if err != nil {
		return "", err
	}
	return readTextDocument(fmt.Sprintf("%s (%s)", found.Name, found.FileName), b, in.From, in.To, in.Find, in.Regex)
}

// docSummarize bounds the bytes a one-shot summary reads of a document
// past it.
const docSummarize = 48 << 10

// documentDigestAsk is a document's summary's ask when the agent gives none.
const documentDigestAsk = "Summarise this document."

// summarizeAttachment is the summarize_attachment tool's run: the
// conversation's newest document under in.Name handed to one model call
// of the ask on the chat task's account, its first docSummarize bytes at
// a line boundary when it runs past. The answer carries the chip label's
// prefix, the cut named.
func (t *turn) summarizeAttachment(in toolInput) (string, error) {
	found, b, err := t.document(in)
	if err != nil {
		return "", err
	}
	label := fmt.Sprintf("%s (%s)", found.Name, found.FileName)
	if len(b) > docSummarize {
		cut := cutText(b, docSummarize)
		label = fmt.Sprintf("%s (%s, the first %s of %s)", found.Name, found.FileName, imageSize(int64(len(cut))), imageSize(int64(len(b))))
		b = cut
	}
	answer, err := t.c.cfg.Operator.Digest(t.r.Context(), t.task, t.threadRef(), cmp.Or(in.Ask, documentDigestAsk), string(b))
	return labelled(label, string(b), answer, err)
}

// cutText is b's first size bytes, ended at a line boundary inside them
// and valid UTF-8 to its end.
func cutText(b []byte, size int) []byte {
	if len(b) <= size {
		return b
	}
	cut := b[:size]
	for !utf8.Valid(cut) {
		cut = cut[:len(cut)-1]
	}
	if i := bytes.LastIndexByte(cut, '\n'); i >= 0 {
		cut = cut[:i+1]
	}
	return cut
}

// withDigest is one digest call over text under ask on the chat task's
// account: the labelled answer the tool returns, whole in replay by the
// asked rule.
func (t *turn) withDigest(label, ask, text string) (string, error) {
	answer, err := t.c.cfg.Operator.Digest(t.r.Context(), t.task, t.threadRef(), ask, text)
	return labelled(label, text, answer, err)
}

// labelled is a digest's answer over text, read under label, as a tool
// returns it.
func labelled(label, text, answer string, err error) (string, error) {
	if errors.Is(err, factoryd.ErrAnsweredNothing) {
		return "", refuse(http.StatusBadGateway, "The small model answered nothing on "+label+": ask again, or read the part you need.")
	}
	if err != nil {
		return "", err
	}
	return cardfaces.DigestAnswer(label, text, answer), nil
}

// saidAt is at as a replayed row and the project now show it: a time and
// no age, so a row's bytes stay the same from turn to turn.
func saidAt(at time.Time) string { return at.UTC().Format("2006-01-02 15:04 UTC") }

// begin starts the turn after any queue: its clock, and upto, the
// thread's newest row.
func (t *turn) begin() error {
	t.freshRead = t.c.clock()
	t.began = time.Now()
	rows, err := t.c.cfg.Chat.ChatMessages(t.r.Context(), t.p.Repository, t.owner, t.conv, 1)
	if err != nil {
		return err
	}
	t.upto = 0
	if len(rows) > 0 {
		t.upto = rows[0].ID
	}
	return nil
}

// copiedStamps are the stamps of replayed rows a model copied to the
// start of its answer, with the space after them.
var copiedStamps = regexp.MustCompile(`^(?:\[(?:said|read) at [^\]\n]{0,300}\]\s*)+`)

// unstamp is answer without the stamps it copied at its start.
func unstamp(answer string) string { return copiedStamps.ReplaceAllString(answer, "") }

// unstamper passes an answer's streamed text to send unstamped: it holds
// the answer's start back while that may still grow into a stamp.
type unstamper struct {
	send    func(string)
	held    string
	passing bool
}

func (u *unstamper) write(s string) {
	if u.passing {
		u.send(s)
		return
	}
	u.held += s
	rest := u.held[len(copiedStamps.FindString(u.held)):]
	for _, stamp := range []string{"[said at ", "[read at "} {
		if rest == "" || strings.HasPrefix(stamp, rest) ||
			strings.HasPrefix(rest, stamp) && len(rest) <= len(stamp)+300 && !strings.ContainsAny(rest, "]\n") {
			return
		}
	}
	u.flush()
}

// flush sends what the stream held, unstamped, and passes the rest.
func (u *unstamper) flush() {
	if !u.passing {
		u.passing = true
		if s := unstamp(u.held); s != "" {
			u.send(s)
		}
	}
}

// agentFacts are the project agent's facts of its system prompt: the
// project, the human and the autonomy.
func (t *turn) agentFacts() agentFacts {
	return agentFacts{Project: t.p.Name, Human: t.a.s.user, Level: cmp.Or(t.a.level, policy.AutonomyManual)}
}

// imagesFact is the context's line on project p's sandbox images, pins in
// force: each with its tools, and what a card without an image runs; ""
// for a project without agents, whose cards run in no sandbox.
func imagesFact(p kernel.Project) string {
	pins := p.Images
	switch {
	case p.Agents == policy.AgentsNone:
		return ""
	case len(pins) == 0:
		return "Sandbox images: none; every card runs the factory image."
	}
	runs := "the factory image"
	if _, ok := pins["default"]; ok {
		runs = "image default"
	}
	return "Sandbox images: " + factoryd.ImageList(pins) + "; a card without an image runs " + runs + "."
}

// snapshot is the project's status line, as the board shows it. A
// project without a board, one factoryd does not work on, gets a line of
// its own facts: that it has none, and its spend this month against its
// month cap.
func (t *turn) snapshot() (string, error) {
	d, err := t.c.boardOf(t.r, boardFilter{Project: t.p.Name}, t.a)
	if errors.Is(err, errNoProject) {
		spend, err := t.c.spendLine(t.r.Context(), t.p)
		return "Status: " + noBoard + "; " + spend, err
	}
	if err != nil {
		return "", err
	}
	s, github, pool := d.Status, "", ""
	if s.GitHub != "" {
		github = "; GitHub: " + s.GitHub
	}
	if s.Pool.Words != "" {
		pool = "; pool: " + s.Pool.Words
	}
	return fmt.Sprintf("Status: %s; %d working%s; %d need you; %s%s%s", s.State, s.Working, s.waiting(), s.NeedYou, spendWords(s.Spend, s.CapEUR, s.FactoryCap, t.c.clock()), pool, github), nil
}

// noBoard is the status of a project without a board: factoryd does not
// work on its repository (Project.Active).
const noBoard = "no board, factoryd does not work on its repository"

// spendLine is project p's spend this UTC month against its month cap,
// the chat's own part apart under its file's cap.
func (c *Console) spendLine(ctx context.Context, p kernel.Project) (string, error) {
	now := c.clock()
	e, err := c.cfg.Costs.Enforced(ctx, now.UTC())
	if err != nil {
		return "", err
	}
	v, _ := c.inForce(ctx)
	spend, cap, factory, err := c.monthFigures(ctx, v, p, e, now)
	if err != nil {
		return "", err
	}
	return spendWords(spend, cap, factory, now), nil
}

// objectArgs is a tool call's arguments as the conversation keeps and
// replays them: {} for any that are no JSON object, which a backend that
// parses the history would refuse.
func objectArgs(args string) string {
	var m map[string]any
	if json.Unmarshal([]byte(args), &m) == nil && m != nil {
		return args
	}
	return "{}"
}

// eventLine is event e as the agent reads it.
func eventLine(e kernel.Event) string {
	card := ""
	if e.TaskID != "" {
		card = fmt.Sprintf(" #%d %s", e.IssueNumber, e.TaskID)
	}
	detail := ""
	if len(e.Detail) > 0 {
		b, _ := json.Marshal(e.Detail)
		detail = " " + string(b)
	}
	return fmt.Sprintf("%s%s %s by %s via %s%s", e.At.UTC().Format("2006-01-02 15:04"), card, e.Kind, e.Actor, e.Via, detail)
}

// chatNew answers POST /projects/{name}/chat/new: starts a new
// conversation for the human and answers 204.
func (c *Console) chatNew(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	if _, err := c.cfg.Chat.NewConversation(r.Context(), t.p.Repository, t.a.s.user); err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.a.s.user, t.p.Repository, err)
		http.Error(w, "cannot start a new conversation", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// chatClear answers POST /projects/{name}/chat/clear: sweeps the open
// thread's old rows from the human's view, the marker its newest row, and
// answers 204. The record keeps every row; an open ask stays in view.
func (c *Console) chatClear(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	if _, err := t.thread(r, false); err != nil {
		c.fail(w, r, err)
		return
	}
	if err := t.mine(); err != nil {
		c.fail(w, r, err)
		return
	}
	if err := c.cfg.Chat.MarkCleared(r.Context(), t.p.Repository, t.owner, t.conv); err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.owner, t.p.Repository, err)
		http.Error(w, "cannot clear the conversation", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// chatConversations answers GET /projects/{name}/chat/conversations:
// the human's own threads alone, the inbox pinned first even when
// empty; the human's own inbox is made here the first time. A
// never-opened thread (no row ever landed) lists nowhere; another
// human's thread stays readable by link but lists in no one else's
// window. Each of the human's own threads carries its unread turns;
// every thread whether a turn runs on it.
func (c *Console) chatConversations(w http.ResponseWriter, r *http.Request) {
	t, ok := c.chatTurn(w, r)
	if !ok {
		return
	}
	if _, err := c.cfg.Chat.EnsureInbox(r.Context(), t.p.Repository, t.a.s.user); err != nil {
		log.Printf("console: the inbox of %s on %s: %v", t.a.s.user, t.p.Repository, err)
	}
	list, err := c.cfg.Chat.ProjectConversations(r.Context(), t.p.Repository)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.a.s.user, t.p.Repository, err)
		http.Error(w, "cannot read the conversations", http.StatusInternalServerError)
		return
	}
	own := make([]messenger.ChatConversation, 0, len(list))
	for _, th := range list {
		switch {
		case th.Login != t.a.s.user:
			// another human's thread: readable by link, listed in no
			// one else's window
		case th.Messages == 0 && !th.Inbox:
			// a never-opened thread lists nowhere
		default:
			own = append(own, th)
		}
	}
	for i := range own {
		own[i].Working = c.turns.working(threadKey(t.p.Repository, own[i].Login, own[i].Number))
	}
	c.settleCounts(r.Context(), t.p.Repository, t.a.s.user, own)
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(own); err != nil {
		log.Printf("console: the chat of %s on %s: %v", t.a.s.user, t.p.Repository, err)
	}
}
