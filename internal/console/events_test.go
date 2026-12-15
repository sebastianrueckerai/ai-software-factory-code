package console

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// fakeEvents is factoryd.Events: it keeps every row, publishes it on bus
// as PGStore does, and answers a project's feed and the newest event of
// each card. Like PGStore it refuses an event with no repository or no
// kind, so a handler that forgets the project of its event fails here
// instead of passing silently.
type fakeEvents struct {
	mu   sync.Mutex
	rows []kernel.Event
	next int64
	bus  *factoryd.EventBus
	// fail, when set, is every Record's answer
	fail error
}

func (f *fakeEvents) Record(_ context.Context, e kernel.Event) (int64, error) {
	if e.Repository == "" || e.Kind == "" {
		return 0, fmt.Errorf("event: repository and kind are required")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return 0, f.fail
	}
	answer := func(kind string) bool {
		return kind == kernel.EventQuestionAnswered || kind == kernel.EventSessionGranted
	}
	if answer(e.Kind) && e.Detail != nil && e.Detail["comment"] != nil {
		comment := e.Detail["comment"]
		for _, r := range f.rows {
			if r.TaskID == e.TaskID && answer(r.Kind) && r.Detail != nil && r.Detail["comment"] == comment {
				return 0, nil
			}
		}
	}
	f.next++
	e.ID = f.next
	if e.At.IsZero() {
		e.At = time.Now()
	}
	f.rows = append(f.rows, e)
	f.bus.Publish(e)
	return e.ID, nil
}

func (f *fakeEvents) FiledPR(_ context.Context, name string) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.rows) - 1; i >= 0; i-- {
		if e := f.rows[i]; e.Repository == name+"/"+name && e.Kind == kernel.EventProjectFiled {
			pr, _ := e.Detail["pr"].(int64)
			return pr, pr > 0, nil
		}
	}
	return 0, false, nil
}

func (f *fakeEvents) ProjectEvents(_ context.Context, repository string, after int64, limit int) ([]kernel.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []kernel.Event
	for i := len(f.rows) - 1; i >= 0; i-- {
		e := f.rows[i]
		if e.Repository == repository && e.ID > after {
			out = append(out, e)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeEvents) TaskEvents(_ context.Context, id string, limit int) ([]kernel.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []kernel.Event
	for i := len(f.rows) - 1; i >= 0 && len(out) < limit; i-- {
		if f.rows[i].TaskID == id {
			out = append(out, f.rows[i])
		}
	}
	return out, nil
}

func (f *fakeEvents) TaskEventsOfKind(_ context.Context, id, kind string, limit int) ([]kernel.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []kernel.Event
	for i := len(f.rows) - 1; i >= 0 && len(out) < limit; i-- {
		if f.rows[i].TaskID == id && f.rows[i].Kind == kind {
			out = append(out, f.rows[i])
		}
	}
	return out, nil
}

func (f *fakeEvents) TaskEventsFor(ctx context.Context, ids []string, limit int) (map[string][]kernel.Event, error) {
	out := map[string][]kernel.Event{}
	for _, id := range ids {
		evs, err := f.TaskEvents(ctx, id, limit)
		if err != nil {
			return nil, err
		}
		out[id] = evs
	}
	return out, nil
}

func (f *fakeEvents) NewestTaskEvents(_ context.Context, tasks []string) (map[string]kernel.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	set := map[string]bool{}
	for _, t := range tasks {
		set[t] = true
	}
	out := map[string]kernel.Event{}
	for i := len(f.rows) - 1; i >= 0; i-- {
		e := f.rows[i]
		if e.TaskID != "" && set[e.TaskID] {
			if _, ok := out[e.TaskID]; !ok {
				out[e.TaskID] = e
			}
		}
	}
	return out, nil
}

// ClosedAsks reads the rows as the store's query does.
func (f *fakeEvents) ClosedAsks(_ context.Context, tasks []string) (map[string]factoryd.ClosedAsk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]factoryd.ClosedAsk{}
	for _, id := range tasks {
		w := -1
		for i := len(f.rows) - 1; i >= 0 && w < 0; i-- {
			if e := f.rows[i]; e.TaskID == id && factoryd.AskOrAnswer(e.Kind) {
				w = i
			}
		}
		if w < 0 {
			continue
		}
		e := f.rows[w]
		reason, _ := e.Detail["reason"].(string)
		if e.Kind != kernel.EventQuestionWithdrawn || e.Actor != kernel.FactoryDecider || reason == "" {
			continue
		}
		seen := map[string]bool{}
		for _, later := range f.rows[w+1:] {
			if later.TaskID == id && later.Kind == kernel.EventTaskStatus {
				seen[fmt.Sprint(later.Detail["status"])] = true
			}
		}
		out[id] = factoryd.ClosedAsk{At: e.At, Reason: reason, Moments: factoryd.MomentsOf(e.Detail), Statuses: len(seen)}
	}
	return out, nil
}

func (f *fakeEvents) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

func (f *fakeEvents) all() []kernel.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kernel.Event(nil), f.rows...)
}

// wantRow is what the row of one action must say: exactly one new event,
// via button, by the acting human, of a named project and card.
type wantRow struct {
	kind   string
	repo   string
	taskID string
	detail map[string]any
}

func checkRows(t *testing.T, ev *fakeEvents, before int, wants ...wantRow) {
	t.Helper()
	rows := ev.all()[before:]
	if len(rows) != len(wants) {
		t.Fatalf("%d event rows, want %d: %+v", len(rows), len(wants), rows)
	}
	for i, w := range wants {
		e := rows[i]
		switch {
		case e.Kind != w.kind:
			t.Errorf("row %d: kind %s, want %s", i, e.Kind, w.kind)
		case e.Via != kernel.ViaButton:
			t.Errorf("row %d: via %q, want button", i, e.Via)
		case e.Actor != "sebastian":
			t.Errorf("row %d: actor %q, want sebastian", i, e.Actor)
		case e.Repository != w.repo:
			t.Errorf("row %d: repository %q, want %q", i, e.Repository, w.repo)
		case w.taskID != "" && e.TaskID != w.taskID:
			t.Errorf("row %d: task %q, want %q", i, e.TaskID, w.taskID)
		}
		if w.detail != nil && fmt.Sprint(e.Detail) != fmt.Sprint(w.detail) {
			t.Errorf("row %d: detail %v, want %v", i, e.Detail, w.detail)
		}
	}
}

// streamOf opens the code project's stream on a real server as the
// logged-in human, sending lastID as Last-Event-ID unless it is empty.
// The stream, the request and the server end with the test.
func streamOf(t *testing.T, r *rig, lastID string) (*http.Response, *bufio.Reader) {
	t.Helper()
	return streamAt(t, r, "ai-software-factory-code", "", lastID)
}

// streamAt is streamOf of project name under the board's query.
func streamAt(t *testing.T, r *rig, name, query, lastID string) (*http.Response, *bufio.Reader) {
	t.Helper()
	ck, _ := r.loggedIn(t)
	srv := httptest.NewServer(r.c)
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/projects/"+name+"/events/stream"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(ck)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		resp.Body.Close()
		srv.Close()
	})
	br := bufio.NewReader(resp.Body)
	if resp.StatusCode == http.StatusOK {
		if got := nextMessage(t, br); !slices.Equal(got, pinged) {
			t.Fatalf("the stream opened with %q, want %q", got, pinged)
		}
	}
	return resp, br
}

// pinged is the stream's heartbeat as nextMessage reads it: event ping,
// the console's build its data.
var pinged = []string{"event: ping", "data: " + build}

// nextMessage is the stream's next message, or comment, as its lines up
// to the blank line that ends it; the test fails after two seconds.
func nextMessage(t *testing.T, br *bufio.Reader) []string {
	t.Helper()
	got := make(chan []string, 1)
	go func() {
		var lines []string
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				got <- append(lines, "read: "+err.Error())
				return
			}
			if line = strings.TrimSuffix(line, "\n"); line == "" {
				got <- lines
				return
			}
			lines = append(lines, line)
		}
	}()
	select {
	case lines := <-got:
		return lines
	case <-time.After(2 * time.Second):
		t.Fatal("no message on the stream within 2 s")
		return nil
	}
}

// at is a fixed event time, so a message's JSON is known to the byte.
var at = time.Date(2026, 10, 11, 9, 30, 0, 0, time.UTC)

// The stream answers 403 to a member who neither writes the project, nor
// the factory's code, nor reads its repository.
func TestStreamAnswers403ForNonMember(t *testing.T) {
	r := newRig(t)
	members(r)
	ck, _ := memberLogin(t, r, "bob")
	req := httptest.NewRequest(http.MethodGet, "/projects/ai-software-factory-code/events/stream", nil)
	if rec := r.do(req, ck); rec.Code != http.StatusForbidden {
		t.Fatalf("bob, who sees no code project = %d, want 403", rec.Code)
	}
}

// failingRepo answers 500 to a read of repository demo/demo.
type failingRepo struct{ base http.RoundTripper }

func (f failingRepo) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/api/v1/repos/demo/demo" {
		return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	}
	return f.base.RoundTrip(r)
}

// A writer who loses the project's write right gets no row from the next heartbeat on. The
// stream stays read-only for a human who can still read, and ends for one who cannot.
func TestStreamStopsRowsToAFormerWriter(t *testing.T) {
	wait, beat := countersWait, heartbeat
	countersWait, heartbeat = time.Hour, 30*time.Millisecond
	t.Cleanup(func() { countersWait, heartbeat = wait, beat })
	for _, tc := range []struct{ user, also string }{{"sebastian", "sf/code"}, {"bob", "linkshort/linkshort"}} {
		r := newRig(t)
		members(r)
		r.repoWriters["demo/demo"] = []string{"bob", "sebastian"}
		r.repoWriters[tc.also] = append(r.repoWriters[tc.also], tc.user)
		r.forgetWriters()
		r.c.cfg.HTTP = &http.Client{Transport: failingRepo{http.DefaultTransport}}
		memberLogin(t, r, tc.user)
		_, br := streamAt(t, r, "demo", "", "")
		r.repoWriters["demo/demo"] = nil
		r.forgetWriters()
		// the second heartbeat after it checked the member again
		for pings := 0; pings < 2; {
			if got := nextMessage(t, br); slices.Equal(got, pinged) {
				pings++
			}
		}
		r.events.Record(context.Background(), kernel.Event{Repository: "demo/demo", TaskID: "t-x", Kind: kernel.EventCardSteered, Actor: "alice",
			Via: kernel.ViaButton, At: at, Detail: map[string]any{"text": "a writer's steer"}})
		for pings := 0; pings < 2; {
			switch got := nextMessage(t, br); {
			case slices.Equal(got, pinged):
				pings++
			case len(got) > 0 && got[0] == "event: board":
			default:
				t.Fatalf("%s, a former writer: the stream sent %q", tc.user, got)
			}
		}
	}
}

// A Record on the project reaches an open stream as one message: event
// "event", the row's id, the feed's JSON of the row. A first connect
// replays nothing (row 1), and another project's row (2) is not sent.
func TestStreamCarriesARecordedEvent(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-old", Kind: kernel.EventCardFiled, Actor: "alice", Via: kernel.ViaButton, At: at})
	_, br := streamOf(t, r, "")
	r.events.Record(ctx, kernel.Event{Repository: "demo-app/demo-app", TaskID: "t-d", Kind: kernel.EventCardRetried, Actor: "alice", Via: kernel.ViaButton, At: at})
	r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-x", IssueNumber: 4, Kind: kernel.EventCardRetried, Actor: "alice",
		Via: kernel.ViaButton, At: at, Detail: map[string]any{"replacement": 9}})
	want := []string{"id: 3", "event: event",
		`data: {"id":3,"at":"2026-10-11T09:30:00Z","repository":"sf/code","task_id":"t-x","issue_number":4,"kind":"card_retried","actor":"alice","via":"button","detail":{"replacement":9}}`}
	if got := nextMessage(t, br); !slices.Equal(got, want) {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

// Last-Event-ID replays the project's rows after it, oldest first, then the stream goes on
// live and skips a live event at or below the last one it sent.
func TestStreamReplaysAfterLastEventID(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	for _, task := range []string{"t-1", "t-2", "t-3"} {
		r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: task, Kind: kernel.EventCardRetried, Actor: "alice", Via: kernel.ViaButton, At: at})
	}
	_, br := streamOf(t, r, "1")
	row := func(id int, task string) []string {
		return []string{fmt.Sprintf("id: %d", id), "event: event", fmt.Sprintf(
			`data: {"id":%d,"at":"2026-10-11T09:30:00Z","repository":"sf/code","task_id":"%s","issue_number":0,"kind":"card_retried","actor":"alice","via":"button","detail":{}}`, id, task)}
	}
	for _, want := range [][]string{row(2, "t-2"), row(3, "t-3")} {
		if got := nextMessage(t, br); !slices.Equal(got, want) {
			t.Fatalf("replayed %q, want %q", got, want)
		}
	}
	r.events.bus.Publish(r.events.all()[2])
	r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-4", Kind: kernel.EventCardRetried, Actor: "alice", Via: kernel.ViaButton, At: at})
	if got, want := nextMessage(t, br), row(4, "t-4"); !slices.Equal(got, want) {
		t.Fatalf("live after the replay %q, want %q", got, want)
	}
}

func TestCardFragmentAnswers404ForNonWriter(t *testing.T) {
	r := newRig(t)
	r.tasks.set("", kernel.Task{ID: "t-x", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 99})
	ck, _ := r.loggedIn(t)
	r.repoWriters["sf/code"] = []string{"someone-else"}
	r.forgetWriters()
	rec := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-x", nil), ck)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-writer = %d, want 404", rec.Code)
	}
}
