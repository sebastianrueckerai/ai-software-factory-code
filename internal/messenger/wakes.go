package messenger

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// wakeCaseIDs are the cases handed to rung 2 that a wake was woken for, each
// once, in order: the cases whose rung 2 step the turn's cost lands on.
func wakeCaseIDs(asks []pendingAsk) []int64 {
	var out []int64
	for _, a := range asks {
		if id, _ := sessionfacts.ToInt(a.e.Detail["case_id"]); id != 0 && !slices.Contains(out, int64(id)) {
			out = append(out, int64(id))
		}
	}
	return out
}

// WakeStarter starts one wake turn on the human's thread: the console's
// seam (Console.StartWake). cards are the task ids of the cards the wake
// is about, cases the cases handed to rung 2 it was woken for. The turn
// runs without the human's request and ends before StartWake returns.
type WakeStarter interface {
	StartWake(ctx context.Context, project, login string, conversation int64, birth, text string, cards []string, cases ...int64) error
}

// ErrWakeVenueGone marks a wake refusal that no retry can settle: the
// thread it names is deleted or archived. The Waker drops the wake's
// row instead of holding a cooldown.
var ErrWakeVenueGone = errors.New("the wake's thread is gone")

// ErrChatUnfunded marks a wake refused because the project's chat stands
// at its budget: the chat_budget_spent event recorded the stop, and no
// fund or raise of the policy lifted it since. The Waker holds the wake as
// it holds any refused one, the cooldown marked and the cursor or the
// timer kept, so its cause wakes the turn once the chat is funded.
var ErrChatUnfunded = errors.New("the judgment budget is used up")

// WakeStore is the Waker's rows: the cards, the inbox, the events and the
// wake cursor and marks.
type WakeStore interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	EnsureInbox(ctx context.Context, repository, login string) (int64, error)
	DueChatTimers(ctx context.Context, repository string, now time.Time) ([]ChatTimer, error)
	DeleteChatTimer(ctx context.Context, repository string, id int64) error
	ChatWatchesFor(ctx context.Context, repository, taskID string) ([]ChatWatch, error)
	RemoveChatWatch(ctx context.Context, repository, login, taskID string) (bool, error)
	DeleteChatWatchesOfTask(ctx context.Context, repository, taskID string) error
	CaseSteps(ctx context.Context, caseID int64) ([]cases.CaseStep, error)
	WakeEvents(ctx context.Context, repository string, after int64, limit int) ([]kernel.Event, error)
	WakeCursor(ctx context.Context, repository string) (int64, error)
	SetWakeCursor(ctx context.Context, repository string, id int64) error
	WakeMark(ctx context.Context, repository, key string, at time.Time) error
	WakeMarkAt(ctx context.Context, repository, key string) (time.Time, bool, error)
	CountQueue(ctx context.Context, repository string) (int, error)
	ChatIntakeClosed(ctx context.Context, repository string) (bool, error)
	RoadmapPullStamp(ctx context.Context, repository string) (string, bool, error)
	SetRoadmapPullStamp(ctx context.Context, repository, head string, at time.Time) error
	ChatMessages(ctx context.Context, repository, login string, conversation int64, limit int) ([]ChatMessage, error)
}

// The Waker wakes the project agent's turn on the factory's own events
// (the concept's wake): a case handed to rung 2 becomes one turn on the
// venue human's inbox thread that names every case of the batch. Its
// cursor and marks are rows, so a restart or a repeat changes nothing,
// and no wake follows an event the agent itself caused. Wakes fire on
// cases handed to rung 2, watched cards and timers, never on the clock
// alone.
type Waker struct {
	Store   WakeStore
	Current func() policy.Version
	Start   WakeStarter
	Now     func() time.Time
	// RoadmapHead reads the doc repository's head of docs/roadmap.md, the
	// identity the pull checks and stamps. Nil: the pull never fires.
	RoadmapHead func(ctx context.Context, docRepo string) (string, error)
	// Statement reads case id's statement for rung 2 and Board the
	// project's board digest, both masked: the text of a case's wake. Nil:
	// the wake names the ask alone.
	Statement func(ctx context.Context, caseID int64) (string, error)
	Board     func(ctx context.Context, repository string) (string, error)
	// Choices are the choices of case id's human card that rung 2 may take
	// and those a human alone takes (factoryd's RungTwoChoices): how the
	// wake says its case ends. Nil: every case ends by an action.
	Choices func(ctx context.Context, caseID int64) (takes, humans []cases.QuestionChoice, err error)

	// flights are the repositories whose wake turn runs; a pass leaves
	// such a project to its turn instead of waiting on it
	mu      sync.Mutex
	flights map[string]bool
	wg      sync.WaitGroup
}

const (
	// wakeTurnGap is how close two wakes may sit.
	wakeTurnGap = 10 * time.Second
	// wakeCooldown is how long a project whose wake failed waits.
	wakeCooldown = 60 * time.Second
	// wakeBatch bounds the events one read takes.
	wakeBatch = 100
	// WakeTimersMax is a project's cap across watches and timers, the
	// runaway self-scheduling guard: an add past it is refused with the
	// count (ErrChatWakeCap).
	WakeTimersMax = 16
)

// ErrChatWakeCap is a project's watches-and-timers cap: the adding store
// call returns it wrapped with the count.
var ErrChatWakeCap = errors.New("this project's watches and timers are full")

// wakeKinds are the events the Waker reads: the cases handed to rung 2, and
// the task moves the watches judge. An ask wakes nobody: its case climbs to
// rung 2 on case_climbed, or reaches the human with no rung able to run.
var wakeKinds = []string{kernel.EventCaseClimbed, kernel.EventTaskStatus, kernel.EventTaskEnded}

// Loop passes every interval until ctx ends.
func (w *Waker) Loop(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := w.Pass(ctx); err != nil {
				log.Printf("wake: %v", err)
			}
		}
	}
}

// Pass reads every project's events past its cursor once and wakes what
// they ask.
func (w *Waker) Pass(ctx context.Context) error {
	v := w.Current()
	now := w.now()
	for name, p := range v.Tree.Projects {
		if err := w.passProject(ctx, v, name, p, now); err != nil {
			// one project's failure holds only that project back
			log.Printf("wake: %s: %v", name, err)
		}
	}
	return nil
}

// launch takes repository's wake turn for this Waker: false when one
// already runs, so the caller leaves the project to it.
func (w *Waker) launch(repository string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.flights == nil {
		w.flights = map[string]bool{}
	}
	if w.flights[repository] {
		return false
	}
	w.flights[repository] = true
	w.wg.Add(1)
	return true
}

// land gives repository's wake turn back.
func (w *Waker) land(repository string) {
	w.mu.Lock()
	delete(w.flights, repository)
	w.mu.Unlock()
	w.wg.Done()
}

// flying says repository's wake turn runs.
func (w *Waker) flying(repository string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flights[repository]
}

// Drain waits for every wake turn a pass started.
func (w *Waker) Drain() { w.wg.Wait() }

// goWake runs one wake turn on its own goroutine, one at a time per
// project: turn starts it and keeps its own bookkeeping — the marks, the
// row deletes, the cursor — and its error lands in the log, for a turn
// minutes long must hold no pass and no other project back.
func (w *Waker) goWake(ctx context.Context, repository string, turn func(ctx context.Context) error) {
	if !w.launch(repository) {
		return
	}
	go func() {
		defer w.land(repository)
		if err := turn(ctx); err != nil {
			log.Printf("wake %s: %v", repository, err)
		}
	}()
}

// onePerCase is asks with each case once, at its first row: a case handed
// to rung 2's wake again (WakeAgain) before its first row woke anyone is
// one ask of the batch.
func onePerCase(asks []pendingAsk) []pendingAsk {
	var out []pendingAsk
	for _, a := range asks {
		id, _ := sessionfacts.ToInt(a.e.Detail["case_id"])
		if id == 0 || !slices.ContainsFunc(out, func(o pendingAsk) bool { j, _ := sessionfacts.ToInt(o.e.Detail["case_id"]); return j == id }) {
			out = append(out, a)
		}
	}
	return out
}

// pendingAsk is one unhandled ask of a batch, with its mark key.
type pendingAsk struct {
	e   kernel.Event
	key string
}

// passProject wakes one project: a due timer fires on its own thread,
// then the new events wake the watched cards and the asks. A batch
// nothing new wakes from only moves the cursor. The turn mark and the
// cooldown each hold a wake and the cursor back, and a refused wake (a
// stopped chat's ErrChatUnfunded among them) marks the cooldown, so its
// cause stays and a later pass takes it. A wake turn still running holds
// the project's passes too: its bookkeeping lands when it ends.
func (w *Waker) passProject(ctx context.Context, v policy.Version, name string, p policy.ProjectConfig, now time.Time) error {
	if w.flying(p.Repository) {
		return nil
	}
	if err := w.fireTimer(ctx, name, p, now); err != nil {
		return err
	}
	if err := w.fireRefill(ctx, v, name, p, now); err != nil {
		return err
	}
	after, err := w.Store.WakeCursor(ctx, p.Repository)
	if err != nil {
		return err
	}
	events, err := w.Store.WakeEvents(ctx, p.Repository, after, wakeBatch)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	newest := events[len(events)-1].ID
	var pending []pendingAsk
	var watched []pendingCard
	moved := map[string]bool{}
	for _, e := range events {
		if e.Kind == kernel.EventTaskEnded {
			// the card is gone however its end was filed: its watches and
			// bound timers go with it
			if err := w.Store.DeleteChatWatchesOfTask(ctx, p.Repository, e.TaskID); err != nil {
				return err
			}
		}
		if e.Via == kernel.ViaChat {
			continue // the agent's own doing wakes nobody
		}
		if e.Kind == kernel.EventCaseClimbed {
			if worked, err := w.staleCaseEvent(ctx, e); err != nil {
				return err
			} else if worked {
				continue
			}
			key := askKey(e)
			if _, done, err := w.Store.WakeMarkAt(ctx, p.Repository, key); err != nil {
				return err
			} else if done {
				continue
			}
			pending = append(pending, pendingAsk{e, key})
			continue
		}
		if e.Kind == kernel.EventTaskStatus && p.Autonomy != policy.AutonomyManual && watchWakes(e) && !moved[e.TaskID] {
			moved[e.TaskID] = true // one wake judges a card per batch
			watches, err := w.Store.ChatWatchesFor(ctx, p.Repository, e.TaskID)
			if err != nil {
				return err
			}
			if len(watches) == 0 {
				continue
			}
			if marked, err := w.markedWithin(ctx, p.Repository, "card:"+e.TaskID, time.Minute, now); err != nil {
				return err
			} else if marked {
				continue // the card woke its watchers within the minute
			}
			watched = append(watched, pendingCard{e, watches[0]})
		}
	}
	if len(pending) == 0 && len(watched) == 0 {
		return w.Store.SetWakeCursor(ctx, p.Repository, newest)
	}
	if held, err := w.held(ctx, p.Repository, now); err != nil {
		return err
	} else if held {
		return nil
	}
	if len(watched) > 0 {
		c := watched[0]
		w.goWake(ctx, p.Repository, func(ctx context.Context) error {
			if err := w.Start.StartWake(ctx, name, c.watch.Login, c.watch.Conversation, factoryd.WakeCard, w.cardText(ctx, c.e), []string{c.e.TaskID}); err != nil {
				if errors.Is(err, ErrWakeVenueGone) {
					log.Printf("wake %s: %v", name, err)
					// the watch's thread is gone for good: the row goes with it,
					// and this card no longer holds the batch back
					if _, err := w.Store.RemoveChatWatch(ctx, p.Repository, c.watch.Login, c.watch.TaskID); err != nil {
						return err
					}
					if len(pending) == 0 && len(watched) == 1 {
						return w.Store.SetWakeCursor(ctx, p.Repository, newest)
					}
					return nil
				}
				log.Printf("wake %s: %v", name, err)
				return w.Store.WakeMark(ctx, p.Repository, "cooldown", now)
			}
			for _, key := range []string{"card:" + c.e.TaskID, "turn"} {
				if err := w.Store.WakeMark(ctx, p.Repository, key, now); err != nil {
					return err
				}
			}
			if len(pending) == 0 && len(watched) == 1 {
				return w.Store.SetWakeCursor(ctx, p.Repository, newest)
			}
			return nil // the rest of the batch stays for the next pass
		})
		return nil
	}
	logins := pokeTo(v.Tree, p.Repository)
	if len(logins) == 0 {
		return w.Store.SetWakeCursor(ctx, p.Repository, newest)
	}
	conv, err := w.Store.EnsureInbox(ctx, p.Repository, logins[0])
	if err != nil {
		return err
	}
	asks, text := pending, w.askText(ctx, onePerCase(pending), p.Repository, v.Document.Limits.CaseTurnTimeCap())
	w.goWake(ctx, p.Repository, func(ctx context.Context) error {
		if err := w.Start.StartWake(ctx, name, logins[0], conv, kernel.EventCaseClimbed, text, askCards(pending), wakeCaseIDs(pending)...); err != nil {
			log.Printf("wake %s: %v", name, err)
			return w.Store.WakeMark(ctx, p.Repository, "cooldown", now)
		}
		for _, a := range asks {
			if err := w.Store.WakeMark(ctx, p.Repository, a.key, now); err != nil {
				return err
			}
		}
		if err := w.Store.WakeMark(ctx, p.Repository, "turn", now); err != nil {
			return err
		}
		return w.Store.SetWakeCursor(ctx, p.Repository, newest)
	})
	return nil
}

// watchWakes reports whether watched card move e wakes its watcher: the
// card ended, where the agent may tell or ask the human. Every other move
// asks nothing of the watcher: the factory carries the card on by itself,
// a stop that needs the agent's judgment opens a case whose climb wakes it
// (case_climbed), and a stop on a human reaches the human by its own ask.
func watchWakes(e kernel.Event) bool {
	status, _ := e.Detail["status"].(string)
	return kernel.Final(status)
}

// pendingCard is one watched card's move of a batch, with the watch its
// wake turns on.
type pendingCard struct {
	e     kernel.Event
	watch ChatWatch
}

// fireTimer wakes the thread of the oldest due timer that may fire, with
// its note, then the row is gone: one timer at a time, never combined
// with anything. A timer that waits for the human fires at its time only
// once its thread holds no open ask: the human's answer starts the
// thread's next turn, so a wake before would pay for a turn that has
// nothing to read. With the ask still open at its time the row goes with
// no wake: the ask reached the human with its own copy, and the answer
// starts the next turn, so the timer holds none of the project's slots
// for good. The due timers come with whether their thread's ask stands
// open (DueChatTimers), so a pass reads a thread's rows for the timer
// that fires alone, once (timerText). The wake turn runs on its own
// goroutine and keeps its own bookkeeping. A held turn or cooldown, and a
// refused wake (a stopped chat's among them), each leave the row for a
// later pass.
func (w *Waker) fireTimer(ctx context.Context, name string, p policy.ProjectConfig, now time.Time) error {
	due, err := w.Store.DueChatTimers(ctx, p.Repository, now)
	if err != nil || len(due) == 0 {
		return err
	}
	if held, err := w.held(ctx, p.Repository, now); err != nil {
		return err
	} else if held {
		return nil
	}
	var fire *ChatTimer
	for j := range due {
		t := &due[j]
		if t.WaitsFor != WaitsHuman || !t.AskOpen {
			if fire == nil {
				fire = t
			}
			continue
		}
		if err := w.Store.DeleteChatTimer(ctx, p.Repository, t.ID); err != nil {
			return err
		}
	}
	if fire == nil {
		return nil
	}
	t := fire
	rows, err := w.Store.ChatMessages(ctx, t.Repository, t.Login, t.Conversation, wakeAskRows)
	if err != nil {
		log.Printf("wake timer %d: the asks of its thread: %v", t.ID, err)
	}
	text := timerText(*t, rows, err, now)
	var cards []string
	if t.TaskID != "" {
		cards = []string{t.TaskID}
	}
	w.goWake(ctx, p.Repository, func(ctx context.Context) error {
		if err := w.Start.StartWake(ctx, name, t.Login, t.Conversation, factoryd.WakeTimer, text, cards); err != nil {
			if errors.Is(err, ErrWakeVenueGone) {
				log.Printf("wake %s: %v", name, err)
				// the timer's thread is gone for good: the row goes with it
				return w.Store.DeleteChatTimer(ctx, p.Repository, t.ID)
			}
			log.Printf("wake %s: %v", name, err)
			return w.Store.WakeMark(ctx, p.Repository, "cooldown", now)
		}
		if err := w.Store.DeleteChatTimer(ctx, p.Repository, t.ID); err != nil {
			return err
		}
		return w.Store.WakeMark(ctx, p.Repository, "turn", now)
	})
	return nil
}

// fireRefill wakes the roadmap pull (2026-11-01): when the project's
// intake is open, its waiting cards fall below the tree's refill_below
// and the doc repository's head of docs/roadmap.md is one no pull turn
// of the project read, one turn reads the roadmap and files its ripe
// items. The wake stamps the head it read, so a turn that files nothing
// never loops and a failed start moves no stamp; the turn gaps and the
// cooldown hold the pull like any wake.
func (w *Waker) fireRefill(ctx context.Context, v policy.Version, name string, p policy.ProjectConfig, now time.Time) error {
	below := v.Tree.RefillBelowOf(p.Repository)
	if below <= 0 || w.RoadmapHead == nil {
		return nil
	}
	closed, err := w.Store.ChatIntakeClosed(ctx, p.Repository)
	if err != nil || closed {
		return err
	}
	docRepo := v.Tree.Document.ChatOf(p).DocRepo
	if docRepo == "" {
		return nil
	}
	waiting, err := w.Store.CountQueue(ctx, p.Repository)
	if err != nil {
		return err
	}
	if waiting >= below {
		return nil
	}
	if held, err := w.held(ctx, p.Repository, now); err != nil {
		return err
	} else if held {
		return nil
	}
	head, err := w.RoadmapHead(ctx, docRepo)
	if err != nil {
		// one unread head skips this pass — the whole loop of projects
		// must not wait on one Forgejo answer
		log.Printf("waker: the roadmap head of %s: %v", docRepo, err)
		return nil
	}
	if stamped, ok, err := w.Store.RoadmapPullStamp(ctx, p.Repository); err != nil {
		return err
	} else if ok && stamped == head {
		return nil
	}
	logins := pokeTo(v.Tree, p.Repository)
	if len(logins) == 0 {
		return nil
	}
	conv, err := w.Store.EnsureInbox(ctx, p.Repository, logins[0])
	if err != nil {
		return err
	}
	w.goWake(ctx, p.Repository, func(ctx context.Context) error {
		if err := w.Start.StartWake(ctx, name, logins[0], conv, factoryd.WakeRefill, refillText(name, below), nil); err != nil {
			log.Printf("wake %s: %v", name, err)
			return w.Store.WakeMark(ctx, p.Repository, "cooldown", now)
		}
		if err := w.Store.SetRoadmapPullStamp(ctx, p.Repository, head, now); err != nil {
			return err
		}
		return w.Store.WakeMark(ctx, p.Repository, "turn", now)
	})
	return nil
}

// refillText is the roadmap pull's wake: what the turn reads and files.
func refillText(project string, below int) string {
	return fmt.Sprintf("The queue of %s is below %d: read docs/roadmap.md of the project's doc repository, "+
		"file every item whose Priority is filled and whose number no card cites, then end the turn with `read_reply`.", project, below)
}

// held says a turn or the cooldown holds repository's wakes back.
func (w *Waker) held(ctx context.Context, repository string, now time.Time) (bool, error) {
	for _, gap := range []struct {
		key    string
		within time.Duration
	}{{"turn", wakeTurnGap}, {"cooldown", wakeCooldown}} {
		if marked, err := w.markedWithin(ctx, repository, gap.key, gap.within, now); err != nil {
			return false, err
		} else if marked {
			return true, nil
		}
	}
	return false, nil
}

// timerText is timer t's wake: its note, then what the turn does with
// it, then what the note cannot know, read from the thread's newest
// wakeAskRows rows oldest first, at now. A timer that waits for the human
// names the thread's newest ask and the row that closed it
// (humanAnswered); any other names the thread's open asks (OpenAsks). A
// read that failed (readErr) says so.
func timerText(t ChatTimer, rows []ChatMessage, readErr error, now time.Time) string {
	text := "Timer: " + t.Note + ". Run the check it stood for, then set a new timer if the thing still needs watching. "
	switch {
	case readErr != nil:
		return text + "The open asks of this thread could not be read."
	case t.WaitsFor == WaitsHuman:
		return text + humanAnswered(rows, now)
	}
	var asks []string
	for _, m := range OpenAsks(rows) {
		asks = append(asks, fmt.Sprintf("row %d asked %s", m.ID, textutil.Ago(now.Sub(m.At))))
	}
	return text + "Open asks of this thread: " + cmp.Or(strings.Join(asks, ", "), "none") + "."
}

// humanAnswered is the sentence of a timer that waited for the human: the
// newest ask among rows, its thread's rows oldest first, and the row that
// closed it (AskCloser). A human's row that starts a turn takes the
// thread's such timers (DropHumanTimers), so the row it names started no
// turn: a press of the ask's bound choice that ran. An ask that stands
// open in the rows opened since the due timers were read, behind a turn
// of the thread that is in flight.
func humanAnswered(rows []ChatMessage, now time.Time) string {
	i := len(rows) - 1
	for i >= 0 && rows[i].Kind != MessageAsk {
		i--
	}
	if i < 0 {
		return "It waited for the human, and the newest rows of this thread hold no ask."
	}
	ask := rows[i]
	n, closed := AskCloser(rows, i)
	if !closed {
		return fmt.Sprintf("It waited for the human's answer to the ask of row %d, asked %s, which stands open now.", ask.ID, textutil.Ago(now.Sub(ask.At)))
	}
	return fmt.Sprintf("It waited for the human's answer to the ask of row %d, asked %s: row %d answered it %s with “%s”.",
		ask.ID, textutil.Ago(now.Sub(ask.At)), n.ID, textutil.Ago(now.Sub(n.At)), textutil.Truncate(n.Content, 200))
}

// wakeAskRows bounds the rows of a timer's thread read for its open asks,
// as the console's inbox reads them.
const wakeAskRows = 500

// cardText is the watched card's wake: the card, then the turn's charge.
func (w *Waker) cardText(ctx context.Context, e kernel.Event) string {
	t, _, _ := w.Store.Task(ctx, e.TaskID)
	return fmt.Sprintf("The watched card %s ended: read it, act on how it ended, and end the turn with `read_reply`.", cases.CardIssueOrID(e, t))
}

// askCards are the task ids of the cards of asks, each once.
func askCards(asks []pendingAsk) []string {
	var ids []string
	for _, a := range asks {
		if a.e.TaskID != "" && !slices.Contains(ids, a.e.TaskID) {
			ids = append(ids, a.e.TaskID)
		}
	}
	return ids
}

// askText is the wake's text: its first line the cases handed to rung 2 of
// the batch counted, with the refs of their cards (CardIssueOrID), and the
// turn's time, limits.case_turn_time, then each
// with its card ref, its statement for rung 2 and the two ends of the turn,
// then the project's board digest once.
func (w *Waker) askText(ctx context.Context, asks []pendingAsk, repository string, turn time.Duration) string {
	verb := "wait"
	if len(asks) == 1 {
		verb = "waits"
	}
	cards := make([]kernel.Task, len(asks))
	var refs []string
	for i, a := range asks {
		cards[i], _, _ = w.Store.Task(ctx, a.e.TaskID)
		if ref := cases.CardIssueOrID(a.e, cards[i]); !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Wake: %s %s for the factory agent: %s. %s", textutil.Plural(len(asks), "case", "cases"), verb, strings.Join(refs, ", "), factoryd.CaseTurnLine(turn))
	for i, a := range asks {
		t := cards[i]
		line, _ := a.e.Detail["problem"].(string)
		id, _ := sessionfacts.ToInt(a.e.Detail["case_id"])
		withStatement := id != 0 && w.Statement != nil
		if withStatement {
			// the statement's first line is the case's problem
			fmt.Fprintf(&b, "\n%s:", cases.CardIssueOrID(a.e, t))
		} else {
			fmt.Fprintf(&b, "\n%s: %s", cases.CardIssueOrID(a.e, t), line)
			continue
		}
		statement, err := w.Statement(ctx, int64(id))
		if err != nil {
			log.Printf("wake %s: the statement of case %d: %v", repository, id, err)
			fmt.Fprintf(&b, " %s\nThe statement of case %d could not be built: %s", line, id, err)
			continue
		}
		end := fmt.Sprintf("End case %d with answer and its case_id, or with hand_up, its case_id and the recommended action.", id)
		kind, _ := a.e.Detail["kind"].(string)
		switch {
		case factoryd.StatementOffers(statement, cases.ActExtend):
			end = fmt.Sprintf("End case %d with give_room for more room, with answer and its case_id for its other actions, or with hand_up, its case_id and the recommended action.", id)
		case kind == string(casekinds.CasePlanQuestion) || kind == string(casekinds.CasePlanConfirmation):
			end = fmt.Sprintf("End case %d with one answer call on the plan's revision, every question of it you decide in answers, with no case_id, or with hand_up, case_id %d and the recommended answer.", id, id)
		case strings.Contains(statement, "\n"+factoryd.ReturnedAlert):
			end = fmt.Sprintf("End case %d with one call: `hand_up` with `case_id` %d. Put the cause of the alert and the change that removes it in `found`, and recommend no choice.", id, id)
		case cases.ChoiceKind(casekinds.CaseKind(kind)) && w.Choices != nil:
			if takes, humans, err := w.Choices(ctx, int64(id)); err != nil {
				log.Printf("wake %s: the choices of case %d: %v", repository, id, err)
			} else {
				end = cmp.Or(choiceEnd(int64(id), takes, humans), end)
			}
		}
		fmt.Fprintf(&b, "\n%s\n%s", statement, end)
	}
	if w.Board != nil {
		if board, err := w.Board(ctx, repository); err != nil {
			log.Printf("wake %s: the board digest: %v", repository, err)
			fmt.Fprintf(&b, "\n\nThe board digest could not be built: %s", err)
		} else {
			b.WriteString("\n\n" + board)
		}
	}
	return b.String()
}

// choiceEnd is how the wake on case id ends, a human card's question whose
// choices rung 2 takes or leaves to a human; "" for a question with none.
func choiceEnd(id int64, takes, humans []cases.QuestionChoice) string {
	only := ""
	if len(humans) > 0 {
		only = fmt.Sprintf(" Only a human takes these choices: %s.", factoryd.ChoiceValues(humans))
	}
	switch {
	case len(takes) > 0:
		return fmt.Sprintf("End case %d in one of two ways. Call `answer` with `case_id` %d, a choice's value as `choice` and your note as `text`. Or call `hand_up` with `case_id` %d and a choice's value as the recommended answer.", id, id, id) + only
	case len(humans) > 0:
		return fmt.Sprintf("End case %d with one call: `hand_up` with `case_id` %d and a choice's value as the recommended answer.", id, id) + only
	}
	return ""
}

// staleCaseEvent says case_climbed e no longer asks rung 2: its step ended
// since.
func (w *Waker) staleCaseEvent(ctx context.Context, e kernel.Event) (bool, error) {
	id, _ := sessionfacts.ToInt(e.Detail["case_id"])
	if id == 0 {
		return false, nil
	}
	steps, err := w.Store.CaseSteps(ctx, int64(id))
	if err != nil {
		return false, err
	}
	_, open := factoryd.InProgress(steps, 2)
	return !open, nil
}

// askKey is the identity of row e, which hands a case to rung 2, on its
// mark: the case and the row, so a reprocessed batch wakes once and a case
// handed to rung 2 again (judgeAgain) wakes again.
func askKey(e kernel.Event) string {
	id, _ := sessionfacts.ToInt(e.Detail["case_id"])
	return fmt.Sprintf("case:%d@%d", id, e.ID)
}

// markedWithin says a mark of repository sits within of now.
func (w *Waker) markedWithin(ctx context.Context, repository, key string, within time.Duration, now time.Time) (bool, error) {
	at, ok, err := w.Store.WakeMarkAt(ctx, repository, key)
	if err != nil || !ok {
		return false, err
	}
	return now.Sub(at) < within, nil
}

func (w *Waker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// WakeEvents lists repository's wake-kind events above after, oldest
// first, at most limit.
func (s *Store) WakeEvents(ctx context.Context, repository string, after int64, limit int) ([]kernel.Event, error) {
	return s.QueryEvents(ctx, `SELECT `+factoryd.EventColumns+` FROM events
		WHERE repository = $1 AND id > $2 AND kind = ANY($3) ORDER BY id LIMIT $4`,
		repository, after, wakeKinds, limit)
}

// WakeCursor is repository's last handled event. The first read plants it
// at the newest event, so no history wakes.
func (s *Store) WakeCursor(ctx context.Context, repository string) (int64, error) {
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO chat_wake_cursor (repository, event_id)
		SELECT $1, coalesce(max(id), 0) FROM events ON CONFLICT DO NOTHING`, repository); err != nil {
		return 0, err
	}
	var id int64
	if err := s.DB().QueryRowContext(ctx, `SELECT event_id FROM chat_wake_cursor WHERE repository = $1`, repository).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

// SetWakeCursor moves repository's cursor to id, never back.
func (s *Store) SetWakeCursor(ctx context.Context, repository string, id int64) error {
	_, err := s.DB().ExecContext(ctx, `INSERT INTO chat_wake_cursor (repository, event_id) VALUES ($1, $2)
		ON CONFLICT (repository) DO UPDATE SET event_id = greatest(chat_wake_cursor.event_id, excluded.event_id)`,
		repository, id)
	return err
}

// WakeMark upserts one of the Waker's marks of repository.
func (s *Store) WakeMark(ctx context.Context, repository, key string, at time.Time) error {
	_, err := s.DB().ExecContext(ctx, `INSERT INTO chat_wake_state (repository, key, at) VALUES ($1, $2, $3)
		ON CONFLICT (repository, key) DO UPDATE SET at = excluded.at`, repository, key, at)
	return err
}

// WakeMarkAt reads one of the Waker's marks of repository.
func (s *Store) WakeMarkAt(ctx context.Context, repository, key string) (time.Time, bool, error) {
	var at time.Time
	err := s.DB().QueryRowContext(ctx, `SELECT at FROM chat_wake_state WHERE repository = $1 AND key = $2`,
		repository, key).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return at, true, nil
}

// DropQueuedWakes deletes the wake rows a stopped factoryd left queued and
// answers how many: the Waker sends each of those wakes again from the events,
// marks and rows that name it, so a turn that lands the old row beside the new
// one reads the wake twice. A human's queued words and a poke stay.
func (s *Store) DropQueuedWakes(ctx context.Context) (int64, error) {
	res, err := s.DB().ExecContext(ctx, `DELETE FROM chat_messages WHERE queued AND role = 'user' AND kind = '' AND birth_kind <> ''`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RoadmapPullStamp is the head of docs/roadmap.md repository's last pull
// turn read, and when it read it; false before the first pull.
func (s *Store) RoadmapPullStamp(ctx context.Context, repository string) (string, bool, error) {
	var head string
	var at time.Time
	err := s.DB().QueryRowContext(ctx, `SELECT head, at FROM roadmap_pull WHERE repository = $1`, repository).
		Scan(&head, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return head, true, nil
}

// SetRoadmapPullStamp stamps repository's pull with the head its wake
// read, so the same roadmap never wakes the project twice.
func (s *Store) SetRoadmapPullStamp(ctx context.Context, repository, head string, at time.Time) error {
	_, err := s.DB().ExecContext(ctx, `INSERT INTO roadmap_pull (repository, head, at) VALUES ($1, $2, $3)
		ON CONFLICT (repository) DO UPDATE SET head = excluded.head, at = excluded.at`, repository, head, at)
	return err
}
