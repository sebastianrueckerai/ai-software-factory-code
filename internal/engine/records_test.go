package engine_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

func timelineOf(t *testing.T) (*factoryd.Timeline, objects.ObjectStore) {
	st := objectstest.New(t)
	o := &objects.S3{Endpoint: st.URL, Region: st.Region, Bucket: st.Bucket, AccessKey: st.AccessKey, SecretKey: st.SecretKey}
	return &factoryd.Timeline{Objects: o}, o
}

// Two activities of one card record at once, and the card's timeline, the
// record a human reads to see what ran, loses no line and writes a once-only
// step once.
func TestACardsTimelineLosesNoLineUnderRace(t *testing.T) {
	tl, o := timelineOf(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := tl.Append(ctx, "t1", "step", map[string]any{"i": i}); err != nil {
				t.Error(err)
			}
			if _, err := tl.AppendOnce(ctx, "t1", "once", nil); err != nil {
				t.Error(err)
			}
			if _, err := tl.AppendUnlessPending(ctx, "t1", "ask", nil, "answer"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	body, _ := o.Get(ctx, "sessions/t1/timeline.jsonl")
	text := string(body)
	if n := strings.Count(text, `"step":"step"`); n != 16 {
		t.Fatalf("%d of 16 appended lines kept:\n%s", n, text)
	}
	if n := strings.Count(text, `"step":"once"`); n != 1 {
		t.Fatalf("a once-only step written %d times", n)
	}
	if n := strings.Count(text, `"step":"ask"`); n != 1 {
		t.Fatalf("a pending step written %d times", n)
	}
	if wrote, err := tl.AppendUnlessPending(ctx, "t1", "ask", nil, "answer"); err != nil || wrote {
		t.Fatalf("a pending step again = %v, %v; want none", wrote, err)
	}
	if err := tl.Append(ctx, "t1", "answer", nil); err != nil {
		t.Fatal(err)
	}
	if wrote, err := tl.AppendUnlessPending(ctx, "t1", "ask", nil, "answer"); err != nil || !wrote {
		t.Fatalf("a step after its closer = %v, %v; want it written", wrote, err)
	}
}

// The ledger of events is what the console's pulse and a card's drawer read:
// an answer comment counts once however many doors report it, a status or
// gate change leaves one row by factoryd and publishes it, and a change that
// changes nothing leaves none.
func TestAnEventIsStoredOnceAndAStatusChangeLeavesOneRow(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	bus := factoryd.NewEventBus()
	s.SetBus(bus)
	ch := make(chan kernel.Event, 16)
	defer bus.Subscribe(repo, ch)()
	answer := kernel.Event{Repository: repo, TaskID: "t-1", Kind: factoryd.EventQuestionAnswered, Actor: "alice", Via: factoryd.ViaButton,
		Detail: map[string]any{"comment": int64(7)}}
	id, err := s.Record(ctx, answer)
	if err != nil || id == 0 {
		t.Fatalf("Record = %d, %v", id, err)
	}
	if got := <-ch; got.ID != id {
		t.Fatalf("published event %d, want the stored %d", got.ID, id)
	}
	answer.Via = factoryd.ViaWebhook
	if again, err := s.Record(ctx, answer); again != 0 || err != nil {
		t.Fatalf("the same answer again = %d, %v; want 0 and no error", again, err)
	}
	if err := s.CreateTask(ctx, kernel.Task{ID: "t-s", Repository: repo, IssueNumber: 7, Kind: "agent", Status: "queued", BudgetEUR: 1, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	rows := func() int {
		r, err := s.ProjectEvents(ctx, repo, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		return len(r)
	}
	before := rows()
	if err := s.MarkStarted(ctx, "t-s"); err != nil {
		t.Fatal(err)
	}
	got := <-ch
	if got.Kind != factoryd.EventTaskStatus || got.Actor != factoryd.FactoryDecider || got.TaskID != "t-s" || got.Detail["status"] != "running" {
		t.Fatalf("status row = %+v, want task_status of t-s running by factoryd", got)
	}
	if err := s.MarkStarted(ctx, "t-s"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGate(ctx, "t-s", factoryd.GateChecks, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGate(ctx, "t-s", factoryd.GateChecks, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := rows() - before; n != 2 {
		t.Fatalf("%d rows for a start, a repeated start, a gate and a repeated gate; want 2", n)
	}
}

// The raise of a card's budget and its card_funded row are one write, the
// cap holds under parallel raises, and a ledger row that cannot be written
// raises nothing: the human's money is neither spent unrecorded nor over the
// ceiling.
func TestAFundedCardRaisesAndRecordsOrNothing(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.CreateTask(ctx, kernel.Task{ID: "t-c", BudgetEUR: 2, Status: "waiting-human", Repository: repo, IssueNumber: 7, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	fund := func() kernel.Event {
		return kernel.Event{Repository: repo, TaskID: "t-c", IssueNumber: 7, Kind: factoryd.EventCardFunded, Actor: "alice", Via: factoryd.ViaChat, Detail: map[string]any{"reason": "go"}}
	}
	from, to, err := s.FundCard(ctx, "t-c", 0.5, 0, fund())
	if err != nil || from != 2 || to != 2.5 {
		t.Fatalf("FundCard = (%v, %v, %v), want (2, 2.5, nil)", from, to, err)
	}
	rows, err := s.TaskEvents(ctx, "t-c", 10)
	if err != nil || len(rows) != 1 || rows[0].Detail["from_eur"] != 2.0 || rows[0].Detail["to_eur"] != 2.5 || rows[0].Detail["amount_eur"] != 0.5 {
		t.Fatalf("rows = %+v, %v; want one card_funded row of 2 to 2.5 by 0.5", rows, err)
	}
	bad := fund()
	bad.Detail = map[string]any{"unmarshalable": make(chan int)}
	if _, _, err := s.FundCard(ctx, "t-c", 1, 0, bad); err == nil {
		t.Fatal("a ledger row that cannot be written was accepted")
	}
	if got, _, _ := s.Task(ctx, "t-c"); got.BudgetEUR != 2.5 {
		t.Fatalf("budget = %v after a failed ledger write, want 2.5", got.BudgetEUR)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var raised, capped int
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := s.FundCard(ctx, "t-c", 1, 5, fund())
			var c *factoryd.CardCapError
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				raised++
			case errors.As(err, &c):
				capped++
			default:
				t.Errorf("FundCard: %v", err)
			}
		}()
	}
	wg.Wait()
	if got, _, _ := s.Task(ctx, "t-c"); raised != 2 || capped != 3 || got.BudgetEUR != 4.5 {
		t.Fatalf("%d raised, %d capped, budget %v; want 2, 3 and 4.5", raised, capped, got.BudgetEUR)
	}
}

// A console stream that stops reading is dropped, its channel closed, and
// the others of the project still get every event: one slow screen never
// stalls the factory's writes.
func TestASlowSubscriberIsDroppedAlone(t *testing.T) {
	b := factoryd.NewEventBus()
	full, roomy, other := make(chan kernel.Event, 1), make(chan kernel.Event, 2), make(chan kernel.Event, 1)
	cancelFull := b.Subscribe("sf/r", full)
	defer b.Subscribe("sf/r", roomy)()
	defer b.Subscribe("sf/other", other)()
	b.Publish(kernel.Event{ID: 1, Repository: "sf/r"})
	b.Publish(kernel.Event{ID: 2, Repository: "sf/r"})
	if e, ok := <-full; !ok || e.ID != 1 {
		t.Fatalf("the full subscriber's first read = %d, %v; want event 1", e.ID, ok)
	}
	if _, ok := <-full; ok {
		t.Fatal("the full subscriber is still open")
	}
	cancelFull()
	if len(roomy) != 2 || len(other) != 0 {
		t.Fatalf("roomy holds %d events and the other project's %d; want 2 and 0", len(roomy), len(other))
	}
}

// A project's scratchpad takes a write only on the base its writer read: a
// second writer on a stale base is refused and the first's text stands.
func TestTheScratchpadRefusesAStaleWrite(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if n, err := s.Notes(ctx, "sf/code"); err != nil || n.Content != "" {
		t.Fatalf("Notes before a write = %+v, %v", n, err)
	}
	empty := factoryd.ContentHash("")
	if ok, err := s.PutNotes(ctx, "sf/code", "sebastian", "round 12", empty); err != nil || !ok {
		t.Fatalf("the first write = %v, %v", ok, err)
	}
	if ok, err := s.PutNotes(ctx, "sf/code", "anna", "stale", empty); err != nil || ok {
		t.Fatalf("a write on the stale base = %v, %v; want refused", ok, err)
	}
	if n, _ := s.Notes(ctx, "sf/code"); n.Content != "round 12" || n.By != "sebastian" {
		t.Fatalf("Notes = %+v, want the first writer's", n)
	}
}
