package console

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A step's time reads as the gates table's start: to the second, in
// Europe/Berlin until the browser reads it in its own zone, 12:41:47 UTC
// on 17 October 14:41:47 CEST. A stamp that does not parse keeps the
// wire's string, so the cell never goes blank; the raw stamp stays for
// the cell's title.
func TestEntryFormatsTheTimeLikeTheGates(t *testing.T) {
	e := entry(map[string]any{"step": "checks", "time": "2026-10-17T12:41:47.048126987Z"})
	if want := `<time datetime="2026-10-17T12:41:47Z" data-layout="2006-01-02 15:04:05 MST">2026-10-17 14:41:47 CEST</time>`; e.Time != template.HTML(want) || e.Raw != "2026-10-17T12:41:47.048126987Z" {
		t.Errorf("entry = %q (raw %q), want %s with the raw stamp kept", e.Time, e.Raw, want)
	}
	e = entry(map[string]any{"step": "checks", "time": "later"})
	if e.Time != "later" || e.Raw != "" {
		t.Errorf("entry = %q (raw %q), want the unparsable time as it is", e.Time, e.Raw)
	}
}

// A session's interim pushes in a row read as one row, the newest with
// their count: a commit can start one a minute. A push of another session,
// or one after another step, keeps its own row.
func TestTimelineFoldsASessionsInterimPushesInARow(t *testing.T) {
	wip := func(session, commit string) map[string]any {
		return map[string]any{"step": "wip_pushed", "session": session, "commit": commit}
	}
	rows := timelineEntries([]map[string]any{
		{"step": "session_start", "session": "s1"},
		wip("s1", "c1"), wip("s1", "c2"), wip("s1", "c3"),
		{"step": "checkin", "session": "s1"},
		wip("s1", "c4"),
		wip("s2", "c5"), wip("s2", "c6"),
	})
	var got []string
	for _, r := range rows {
		got = append(got, r.Step+" "+r.Detail)
	}
	want := []string{
		`session_start {"session":"s1"}`,
		`wip_pushed {"commit":"c3","pushes":3,"session":"s1"}`,
		`checkin {"session":"s1"}`,
		`wip_pushed {"commit":"c4","session":"s1"}`,
		`wip_pushed {"commit":"c6","pushes":2,"session":"s2"}`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
}

// The routines control's choice: within reads its period, 1 to 999 days
// or hours; a number it does not take reads as 1, a unit as days; the
// period is read with within alone, and week is no choice.
func TestReadColsReadsTheRoutinesPeriod(t *testing.T) {
	for _, tc := range []struct {
		query    string
		routines string
		within   int
		unit     string
	}{
		{"routines=within&within=2&unit=hours", "within", 2, "hours"},
		{"routines=within&within=999&unit=days", "within", 999, "days"},
		{"routines=within", "within", 1, "days"},
		{"routines=within&within=0&unit=hours", "within", 1, "hours"},
		{"routines=within&within=1000&unit=hours", "within", 1, "hours"},
		{"routines=within&within=-3", "within", 1, "days"},
		{"routines=within&within=2.5&unit=minutes", "within", 1, "days"},
		{"routines=within&within=x&unit=weeks", "within", 1, "days"},
		{"routines=within&within=12&unit=Hours", "within", 12, "days"},
		{"routines=none&within=2&unit=hours", "none", 0, ""},
		{"routines=all&within=2&unit=hours", "", 0, ""},
		{"routines=week", "", 0, ""},
		{"within=2&unit=hours", "", 0, ""},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		var f boardFilter
		readCols(&f, q.Get)
		if f.Routines != tc.routines || f.Within != tc.within || f.Unit != tc.unit {
			t.Errorf("%s: read %q %d %q, want %q %d %q", tc.query, f.Routines, f.Within, f.Unit, tc.routines, tc.within, tc.unit)
		}
	}
}

// The query and the forms' hidden fields carry within and unit with
// within alone; the routines control's form leaves out all three. The
// period reads in words with the unit singular for 1.
func TestFilterCarriesTheRoutinesPeriod(t *testing.T) {
	within := boardFilter{Project: "p", Q: "x", Routines: "within", Within: 2, Unit: "hours"}
	none := boardFilter{Project: "p", Routines: "none", Within: 2, Unit: "hours"}
	for _, tc := range []struct {
		f    boardFilter
		want string
	}{
		{within, "?project=p&q=x&routines=within&unit=hours&within=2"},
		{none, "?project=p&routines=none"},
		{boardFilter{Project: "p"}, "?project=p"},
	} {
		if got := tc.f.query(); got != tc.want {
			t.Errorf("%+v: query %q, want %q", tc.f, got, tc.want)
		}
	}
	for _, tc := range []struct {
		f      boardFilter
		except []string
		want   []hidden
	}{
		{within, nil, []hidden{{"project", "p"}, {"q", "x"}, {"routines", "within"}, {"within", "2"}, {"unit", "hours"}}},
		{within, []string{"q"}, []hidden{{"project", "p"}, {"routines", "within"}, {"within", "2"}, {"unit", "hours"}}},
		{within, []string{"routines"}, []hidden{{"project", "p"}, {"q", "x"}}},
		{none, nil, []hidden{{"project", "p"}, {"routines", "none"}}},
		{none, []string{"routines"}, []hidden{{"project", "p"}}},
	} {
		if got := tc.f.Hidden(tc.except...); !slices.Equal(got, tc.want) {
			t.Errorf("%+v without %v: hidden %v, want %v", tc.f, tc.except, got, tc.want)
		}
	}
	for _, tc := range []struct {
		within int
		unit   string
		want   string
	}{{1, "days", "1 day"}, {3, "days", "3 days"}, {1, "hours", "1 hour"}, {12, "hours", "12 hours"}} {
		if got := (boardFilter{Routines: "within", Within: tc.within, Unit: tc.unit}).Period(); got != tc.want {
			t.Errorf("Period of %d %s = %q, want %q", tc.within, tc.unit, got, tc.want)
		}
	}
}

// A card behind another in the merge queue is no stale card: it names the
// card ahead. A plan's card held back wears no ring either and names the plan.
func TestBoardNamesTheCardAheadInTheMergeQueue(t *testing.T) {
	r, ev := newRigWithEvents(t)
	ck, _ := r.loggedIn(t)
	old := time.Now().Add(-4 * time.Hour)
	r.tasks.set("",
		factoryd.Task{ID: "t-behind", Kind: "agent", Status: "in-review", Gate: factoryd.GateMergeQueue, Repository: "sf/code", Objective: "behind", CreatedAt: old},
		factoryd.Task{ID: "t-held", Kind: "agent", Status: "in-review", Gate: factoryd.GateMergeQueue, Repository: "sf/code", Objective: "held", CreatedAt: old},
		factoryd.Task{ID: "t-front", Kind: "agent", Status: "in-review", Gate: factoryd.GateMergeQueue, Repository: "sf/code", Objective: "front", CreatedAt: old})
	for i := range r.tasks.tasks {
		switch r.tasks.tasks[i].ID {
		case "t-behind":
			r.tasks.tasks[i].MergeBehind = 1949
		case "t-held":
			r.tasks.tasks[i].HeldFor = 1939
		}
	}
	for id, e := range map[string]factoryd.Event{
		"t-behind": {Kind: factoryd.EventTaskStatus, Detail: map[string]any{"status": "in-review", "gate": factoryd.GateMergeQueue}},
		"t-front":  {Kind: factoryd.EventTaskStatus, Detail: map[string]any{"status": "in-review", "gate": factoryd.GateMergeQueue}},
		"t-held":   {Kind: factoryd.EventCardRetried},
	} {
		e.Repository, e.TaskID, e.Actor, e.Via, e.At = "sf/code", id, "factoryd", factoryd.ViaButton, old
		if _, err := ev.Record(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for id, words := range map[string]string{"t-behind": "waits to merge behind #1949", "t-held": "waits for plan #1939 to close"} {
		face := faceOf(t, body, id)
		if strings.Contains(face, "stale") || strings.Contains(face, "nothing for over") || !strings.Contains(face, words) {
			t.Errorf("%s is stale or lacks %q:\n%s", id, words, face)
		}
	}
	if face := faceOf(t, body, "t-front"); !strings.Contains(face, "stale") || strings.Contains(face, "waits to merge behind") || strings.Contains(face, "waits for plan") {
		t.Errorf("the card at the front of the queue lacks the ring or names a card ahead:\n%s", face)
	}
}
