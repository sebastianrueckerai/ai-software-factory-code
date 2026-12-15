package console

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// rigEvents is the store's events table with the reads a test makes of
// it: how many rows, and every row in its order.
type rigEvents struct {
	*factoryd.PGStore
	t   *testing.T
	bus *factoryd.EventBus
}

func (e rigEvents) count() int {
	e.t.Helper()
	var n int
	if err := e.DB().QueryRow(`SELECT count(*) FROM events`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e rigEvents) all() []kernel.Event {
	e.t.Helper()
	rows, err := e.DB().Query(`SELECT id, at, repository, COALESCE(task_id, ''), COALESCE(issue_number, 0), kind, actor, via, detail
		FROM events ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []kernel.Event
	for rows.Next() {
		var ev kernel.Event
		var detail []byte
		if err := rows.Scan(&ev.ID, &ev.At, &ev.Repository, &ev.TaskID, &ev.IssueNumber, &ev.Kind, &ev.Actor, &ev.Via, &detail); err != nil {
			e.t.Fatal(err)
		}
		if len(detail) > 0 {
			if err := json.Unmarshal(detail, &ev.Detail); err != nil {
				e.t.Fatal(err)
			}
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// wantRow is what the row of one action must say: exactly one new event,
// via button, by the acting human, of a named project and card.
type wantRow struct {
	kind   string
	repo   string
	taskID string
	detail map[string]any
}

func checkRows(t *testing.T, ev rigEvents, before int, wants ...wantRow) {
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
// "event", the row's id, the feed's JSON of the row. The rig's two merge
// requests hold rows 1 and 2; a first connect replays nothing (row 3), and
// another project's row (4) is not sent.
func TestStreamCarriesARecordedEvent(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-old", Kind: kernel.EventCardFiled, Actor: "alice", Via: kernel.ViaButton, At: at})
	_, br := streamOf(t, r, "")
	r.events.Record(ctx, kernel.Event{Repository: "demo-app/demo-app", TaskID: "t-d", Kind: kernel.EventCardRetried, Actor: "alice", Via: kernel.ViaButton, At: at})
	r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-x", IssueNumber: 4, Kind: kernel.EventCardRetried, Actor: "alice",
		Via: kernel.ViaButton, At: at, Detail: map[string]any{"replacement": 9}})
	want := []string{"id: 5", "event: event",
		`data: {"id":5,"at":"2026-10-11T09:30:00Z","repository":"sf/code","task_id":"t-x","issue_number":4,"kind":"card_retried","actor":"alice","via":"button","detail":{"replacement":9}}`}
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
	_, br := streamOf(t, r, "3") // after the rig's two request rows and t-1's
	row := func(id int, task string) []string {
		return []string{fmt.Sprintf("id: %d", id), "event: event", fmt.Sprintf(
			`data: {"id":%d,"at":"2026-10-11T09:30:00Z","repository":"sf/code","task_id":"%s","issue_number":0,"kind":"card_retried","actor":"alice","via":"button","detail":{}}`, id, task)}
	}
	for _, want := range [][]string{row(4, "t-2"), row(5, "t-3")} {
		if got := nextMessage(t, br); !slices.Equal(got, want) {
			t.Fatalf("replayed %q, want %q", got, want)
		}
	}
	r.events.bus.Publish(r.events.all()[4])
	r.events.Record(ctx, kernel.Event{Repository: "sf/code", TaskID: "t-4", Kind: kernel.EventCardRetried, Actor: "alice", Via: kernel.ViaButton, At: at})
	if got, want := nextMessage(t, br), row(6, "t-4"); !slices.Equal(got, want) {
		t.Fatalf("live after the replay %q, want %q", got, want)
	}
}
