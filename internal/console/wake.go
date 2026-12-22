package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
)

// StartWake runs one turn the factory's Waker starts (the concept's
// wake): the human's turn without their request, on conversation, its
// user row carrying birth as the birth kind, its Forgejo calls the project
// agent's own (wakeTurn). A chat its budget stopped refuses the wake
// before any row, factoryd.ErrChatUnfunded. The turn queues behind one
// already running on the thread, and StartWake ends when the turn does;
// a turn the budget stops on its way is delivered, its thread ending on
// the stop row a fund resumes.
func (c *Console) StartWake(ctx context.Context, project, login string, conversation int64, birth, text string, cards []string, cases ...int64) error {
	if c.cfg.Chat == nil || c.cfg.Operator == nil {
		return errors.New("the console has no chat")
	}
	p, ok, err := c.projectOf(ctx, project)
	if err != nil {
		return fmt.Errorf("the projects: %w", err)
	}
	if !ok {
		return fmt.Errorf("there is no project %s", project)
	}
	t, err := c.wakeTurn(ctx, p, login, conversation)
	if err != nil {
		return err
	}
	t.a.birth = birth
	th, ok, err := c.cfg.Chat.Conversation(ctx, p.Repository, login, conversation)
	if err != nil {
		return fmt.Errorf("read conversation %d: %w", conversation, err)
	}
	if !ok {
		return fmt.Errorf("there is no conversation %d of %s on %s: %w", conversation, login, p.Repository, messenger.ErrWakeVenueGone)
	}
	if th.State == messenger.ThreadArchived {
		return fmt.Errorf("conversation %d is archived: %w", conversation, messenger.ErrWakeVenueGone)
	}
	task, err := c.cfg.Chat.EnsureChatTask(ctx, p.Name, p.Repository, t.cfg.MonthlyEUR, time.Now())
	if err != nil {
		return fmt.Errorf("the chat's task: %w", err)
	}
	if stop, err := c.chatStopOf(ctx, task); err != nil {
		return fmt.Errorf("the chat's stop: %w", err)
	} else if stop.stopped {
		return fmt.Errorf("the chat of %s stands at its judgment budget of %s EUR: %w", p.Name, textutil.EUR(task.BudgetEUR), messenger.ErrChatUnfunded)
	}
	pos, wait := c.turns.enter(t.key())
	defer c.turns.leave(t.key())
	c.books.add(t.key(), cases)
	booked := false
	defer func() {
		if !booked {
			c.books.drop(t.key(), cases)
		}
	}()
	id, err := c.cfg.Chat.AddChatMessage(ctx, p.Repository, login, messenger.ChatMessage{Role: "user", Content: text,
		Conversation: conversation, Queued: pos > 0, BirthKind: birth, Cards: cards})
	if err != nil {
		return fmt.Errorf("store the wake's message: %w", err)
	}
	booked = true // from here a turn of the thread settles the cases: this one, or the one that reads the note
	c.books.note(t.key(), id, cases)
	t.wakeCases, t.wakeCards, t.wakeRow = slices.Clone(cases), slices.Clone(cards), id
	t.detach()
	t.quiet()
	t.takeTurn(pos, wait)
	if pos > 0 {
		landed, err := c.cfg.Chat.StartQueued(ctx, p.Repository, login, id)
		if err != nil {
			return fmt.Errorf("start the queued turn: %w", err)
		}
		if landed == 0 {
			return nil // a turn of the thread already read the wake's note
		}
	}
	release := c.turns.slot(context.Background(), p.Repository, t.parallelTurns())
	defer release()
	t.run(task.ID, "")
	return nil
}

// wakeBook is a thread's wakes not settled yet: the cases they named, the
// cost of the turns that ran for them and the cases those turns served.
type wakeBook struct {
	cases, served []int64
	eur           float64
	// notes are the cases by the row of the wake that named them
	notes map[int64][]int64
}

// wakeBooks holds the wakeBook of each thread.
type wakeBooks struct {
	mu sync.Mutex
	by map[string]*wakeBook
}

// add notes the cases a wake of the thread names.
func (b *wakeBooks) add(key string, cases []int64) {
	if len(cases) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.by == nil {
		b.by = map[string]*wakeBook{}
	}
	if b.by[key] == nil {
		b.by[key] = &wakeBook{}
	}
	for _, id := range cases {
		if !slices.Contains(b.by[key].cases, id) {
			b.by[key].cases = append(b.by[key].cases, id)
		}
	}
}

// drop takes back cases of a wake that ran no turn.
func (b *wakeBooks) drop(key string, cases []int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.by[key]; w != nil {
		w.cases = slices.DeleteFunc(w.cases, func(id int64) bool { return slices.Contains(cases, id) })
		if len(w.cases) == 0 && w.eur == 0 {
			delete(b.by, key)
		}
	}
}

// note keeps the cases a wake named under its row.
func (b *wakeBooks) note(key string, row int64, cases []int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.by[key]; w != nil && len(cases) > 0 {
		if w.notes == nil {
			w.notes = map[int64][]int64{}
		}
		w.notes[row] = cases
	}
}

// noted are the cases the wake of row named.
func (b *wakeBooks) noted(key string, row int64) []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.by[key]; w != nil {
		return w.notes[row]
	}
	return nil
}

// cases are the cases the thread's unsettled wakes named.
func (b *wakeBooks) cases(key string) []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.by[key]; w != nil {
		return slices.Clone(w.cases)
	}
	return nil
}

// handUpStopped hands each case of the turn's wakes (wakeCases) that rung 2
// still holds to the human: the turn stopped on its refused rounds, and no
// human reads a wake's stop row at once. A case of a wake queued behind the
// turn stays: that wake's own turn follows.
func (t *turn) handUpStopped() {
	if t.c.cfg.HandUpRung2 == nil {
		return
	}
	ctx := context.WithoutCancel(t.r.Context())
	for _, id := range t.wakeCases {
		k, err := t.c.cfg.CaseByID(ctx, id)
		if err == nil {
			_, err = t.c.cfg.HandUpRung2(ctx, k.TaskID, id, factoryd.RungTwoStopped, factoryd.RungTwoRecommendation{}, t.readList())
		}
		if err != nil {
			log.Printf("console: the hand-up of case %d at the stop of a turn on %s: %v", id, t.p.Repository, err)
		}
	}
}

// refused hands up the cases the thread's wakes named, whose turn the model
// refused for good with detail: no rung 2 answer can come of a later call.
func (t *turn) refused(detail string) {
	cases := t.c.books.cases(t.key())
	if t.c.cfg.RefusedRung2 == nil || len(cases) == 0 {
		return
	}
	if err := t.c.cfg.RefusedRung2(context.WithoutCancel(t.r.Context()), cases, detail); err != nil {
		log.Printf("console: hand up the cases %v of thread %d on %s: %v", cases, t.conv, t.p.Repository, err)
	}
}

// providerTries is how many calls a turn makes on a model provider that
// refuses or does not answer: three waits between them.
const providerTries = 4

// providerWait is the wait before a turn's next call on such a provider,
// after the refusal before it; a test shortens it.
var providerWait = taskflow.ProviderBackoff

// providerWaited is how long a turn waited on the provider before it gave
// up.
func providerWaited() string {
	var total time.Duration
	for tries := 1; tries < providerTries; tries++ {
		total += providerWait(tries)
	}
	return textutil.DurationText(total)
}

// providerDown says a model call failed on the provider's side, which a
// later call may pass: a rate limit, a timeout, a 5xx, an unreachable
// provider or a stream that broke off. The context window, a refusal of
// the gateway's and the model's for good are none.
func providerDown(err error) bool {
	var status *factoryd.StatusError
	if errors.As(err, &status) {
		return status.Code == http.StatusTooManyRequests || status.Code == http.StatusRequestTimeout || status.Code >= 500
	}
	var refusal *policy.Refusal
	return !errors.As(err, &refusal)
}

// providerDetail is such a failure in words, scrubbed: the status and the
// message the call answered, its body when it is no error object, else why
// the model could not be reached.
func providerDetail(err error) string {
	var status *factoryd.StatusError
	if !errors.As(err, &status) {
		return scrubText("unreachable: " + err.Error())
	}
	body := strings.TrimSpace(status.Body)
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(body), &e) == nil && e.Error.Message != "" {
		body = e.Error.Message
	}
	return scrubText(fmt.Sprintf("status %d: %s", status.Code, body))
}

// providerRefused puts the cases the thread's wakes named on the model
// provider's wait with detail, and answers the detail.
func (t *turn) providerRefused(err error) string {
	detail := providerDetail(err)
	cases := t.c.books.cases(t.key())
	if t.c.cfg.ProviderWait == nil || len(cases) == 0 {
		return detail
	}
	if waitErr := t.c.cfg.ProviderWait(context.WithoutCancel(t.r.Context()), cases, detail); waitErr != nil {
		log.Printf("console: the cases %v of thread %d on %s wait on the model provider: %v", cases, t.conv, t.p.Repository, waitErr)
	}
	return detail
}

// waitProvider tells the stream why the turn waits and for how long, keeps
// the stream alive while it does, and ends false when the turn was stopped.
func (t *turn) waitProvider(sctx context.Context, tries int, detail string) bool {
	wait := providerWait(tries)
	t.send("wait", map[string]string{"message": "The model provider did not answer (" + detail +
		"). The turn tries again in " + textutil.DurationText(wait) + "."})
	timer := time.NewTimer(wait)
	defer timer.Stop()
	ticker := time.NewTicker(researchKeep)
	defer ticker.Stop()
	for {
		select {
		case <-sctx.Done():
			return false
		case <-timer.C:
			return true
		case <-ticker.C:
			t.send("ping", nil)
		}
	}
}

// spend adds eur, the cost of a turn, to the thread's book with the cases
// the turn served, its wakes' (wakeCases). When settle, the book's cost goes
// out with the served cases it holds, and the cases of wakes still to run
// stay for their own turns.
func (b *wakeBooks) spend(key string, eur float64, settle bool, served []int64) ([]int64, float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.by[key]
	if w == nil {
		return nil, 0
	}
	w.eur += eur
	for _, id := range served {
		if slices.Contains(w.cases, id) && !slices.Contains(w.served, id) {
			w.served = append(w.served, id)
		}
	}
	if !settle {
		return nil, 0
	}
	out, total := w.served, w.eur
	w.cases = slices.DeleteFunc(w.cases, func(id int64) bool { return slices.Contains(out, id) })
	maps.DeleteFunc(w.notes, func(_ int64, ids []int64) bool {
		return !slices.ContainsFunc(ids, func(id int64) bool { return slices.Contains(w.cases, id) })
	})
	w.served, w.eur = nil, 0
	if len(w.cases) == 0 {
		delete(b.by, key)
	}
	return out, total
}

// settleCost is the end of a turn: the cost of every model call it made
// (their usage.cost, read from the responses; no store) joins its thread's
// book, and unless a retry turn follows, the book's cost is written on the
// rung 2 step of each case the turn's wakes named, shared evenly: its own
// wake's and those of the wake rows it landed. A wake queued behind it
// keeps its case for its own turn.
func (t *turn) settleCost() {
	if t.sink == nil || t.c.cfg.AddStepCost == nil {
		return
	}
	served, eur := t.c.books.spend(t.key(), t.sink.Total(), !t.retryPending, t.wakeCases)
	if len(served) == 0 || eur <= 0 {
		return
	}
	ctx := context.WithoutCancel(t.r.Context())
	for _, id := range served {
		if err := t.c.cfg.AddStepCost(ctx, id, 2, eur/float64(len(served))); err != nil {
			log.Printf("console: the cost of rung 2's step on case %d: %v", id, err)
		}
	}
}

// answerInChatTurn stores the human's words as a user row on their
// current thread before it returns, runs the turn on without the request,
// and answers the note the answer route reads to land the human on the
// chat page, where the agent reads the card and answers with its own
// judgement.
func (c *Console) answerInChatTurn(ctx context.Context, a actor, t kernel.Task, text string) (string, error) {
	p, ok, err := c.projectAt(ctx, t.Repository)
	switch {
	case err != nil:
		log.Printf("console: the projects: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the projects")
	case !ok:
		return "", refuse(http.StatusNotFound, "There is no project "+t.Repository+".")
	}
	conv, err := c.cfg.Chat.CurrentConversation(ctx, p.Repository, a.s.user)
	if err != nil {
		log.Printf("console: the chat of %s on %s: %v", a.s.user, p.Repository, err)
		return "", refuse(http.StatusInternalServerError, "cannot read the conversation")
	}
	tu := c.sessionTurn(context.WithoutCancel(ctx), p, a.s, conv)
	text, github, chat := scrubTokens(text)
	notice := ""
	if github || chat {
		notice = "I removed " + removedTokens(github, chat) + " from your answer; it was not stored or sent."
	}
	task, err := c.cfg.Chat.EnsureChatTask(ctx, p.Name, p.Repository, tu.cfg.MonthlyEUR, time.Now())
	if err != nil {
		log.Printf("console: the chat task of %s: %v", p.Name, err)
		return "", refuse(http.StatusInternalServerError, "cannot file the chat's task")
	}
	pos, wait := c.turns.enter(tu.key())
	id, err := c.cfg.Chat.AddChatMessage(ctx, p.Repository, a.s.user, messenger.ChatMessage{Role: "user",
		Content: fmt.Sprintf("About card #%d (%s): %s", t.IssueNumber, t.ID, text), Conversation: conv, Queued: pos > 0,
		Asks: c.asksQuestion(ctx, task.ID, text)})
	if err != nil {
		// its channel leaves the line waking no one; a first message's
		// turn owns the line and ends it
		if pos > 0 {
			c.turns.unline(tu.key(), wait)
		} else {
			c.turns.leave(tu.key())
		}
		log.Printf("console: the chat of %s on %s: %v", a.s.user, p.Repository, err)
		return "", refuse(http.StatusInternalServerError, "cannot store the message")
	}
	go func() {
		defer c.turns.leave(tu.key())
		tu.detach()
		tu.quiet()
		tu.takeTurn(pos, wait)
		if pos > 0 {
			landed, err := c.cfg.Chat.StartQueued(tu.r.Context(), p.Repository, a.s.user, id)
			if err != nil {
				log.Printf("console: start the queued turn of %s on %s: %v", a.s.user, p.Repository, err)
				return
			}
			if landed == 0 {
				return // a turn of the thread already read the answer
			}
			id = landed
		}
		tu.line = id
		release := c.turns.slot(tu.r.Context(), p.Repository, tu.parallelTurns())
		defer release()
		tu.run(task.ID, notice)
	}()
	return answerInChatNote, nil
}

// wakeTurn is a turn on login's thread conversation of project p without
// the human's request, a wake's or a fund's resume: its rows the
// human's, its Forgejo calls the project agent's own on p's chat token
// (wakeSession), the human never having asked.
func (c *Console) wakeTurn(ctx context.Context, p kernel.Project, login string, conversation int64) (*turn, error) {
	s, err := c.wakeSession(p, login)
	if err != nil {
		return nil, err
	}
	t := c.sessionTurn(ctx, p, s, conversation)
	t.a.wake = true
	return t, nil
}

// sessionTurn is s's turn on their thread conversation of project p with
// no browser behind it: a wake's, a card answer's or a chat token's.
func (c *Console) sessionTurn(ctx context.Context, p kernel.Project, s *session, conversation int64) *turn {
	v, _ := c.inForce(ctx)
	t := &turn{c: c, p: p, conv: conversation, owner: s.user, tree: v.Tree, cfg: v.Document.ChatOf(v.Projects[p.Name]),
		a: actor{s: s, repository: p.Repository, via: kernel.ViaChat, chatTask: factoryd.ChatTaskID(p.Name, p.CreatedAt, time.Now()), thread: conversation}}
	if pc, ok := v.Projects[p.Name]; ok {
		t.a.level, t.a.mergeRule = pc.AutonomyState(), pc.MergeRule
	}
	ctx, t.sink = factoryd.WithCostSink(ctx)
	t.r = sessionRequest(ctx, s)
	t.a.reads = t.readList
	return t
}

// wakeSession is the session a wake on p runs on: the woken human's
// name, so the turn's rows and events stay theirs, on p's chat token, so
// every Forgejo call goes out as factoryd.ChatUser whether or not the
// human is logged in. Without a chat token the wake is refused.
func (c *Console) wakeSession(p kernel.Project, login string) (*session, error) {
	var token string
	if c.cfg.ChatToken != nil {
		token = c.cfg.ChatToken(p)
	}
	if token == "" {
		return nil, fmt.Errorf("project %s has no chat token, which a wake acts as %s with: a seed project names it in tokens.chat, "+
			"a factory project's registration mints it", p.Name, kernel.ChatUser)
	}
	return &session{user: login, access: token, fixed: true}, nil
}

// sessionRequest is the turn's request without a browser behind it (the
// pulse's pattern): the session travels in the context, the form fields
// stay empty.
func sessionRequest(ctx context.Context, s *session) *http.Request {
	r, err := http.NewRequestWithContext(context.WithValue(ctx, ctxKey{}, s), http.MethodPost, "/projects/wake/chat", nil)
	if err != nil {
		panic(err)
	}
	return r
}
