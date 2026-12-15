package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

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

// A card behind another in the merge queue is no stale card: it names the
// card ahead. A plan's card held back wears no ring either and names the plan.
func TestBoardNamesTheCardAheadInTheMergeQueue(t *testing.T) {
	r, ev := newRigWithEvents(t)
	ck, _ := r.loggedIn(t)
	old := time.Now().Add(-4 * time.Hour)
	r.tasks.set("",
		kernel.Task{ID: "t-behind", Kind: "agent", Status: "in-review", Gate: factoryd.GateMergeQueue, Repository: "sf/code", Objective: "behind", CreatedAt: old},
		kernel.Task{ID: "t-held", Kind: "agent", Status: "in-review", Gate: factoryd.GateMergeQueue, Repository: "sf/code", Objective: "held", CreatedAt: old},
		kernel.Task{ID: "t-front", Kind: "agent", Status: "in-review", Gate: factoryd.GateMergeQueue, Repository: "sf/code", Objective: "front", CreatedAt: old})
	for i := range r.tasks.tasks {
		switch r.tasks.tasks[i].ID {
		case "t-behind":
			r.tasks.tasks[i].MergeBehind = 1949
		case "t-held":
			r.tasks.tasks[i].HeldFor = 1939
		}
	}
	for id, e := range map[string]kernel.Event{
		"t-behind": {Kind: kernel.EventTaskStatus, Detail: map[string]any{"status": "in-review", "gate": factoryd.GateMergeQueue}},
		"t-front":  {Kind: kernel.EventTaskStatus, Detail: map[string]any{"status": "in-review", "gate": factoryd.GateMergeQueue}},
		"t-held":   {Kind: kernel.EventCardRetried},
	} {
		e.Repository, e.TaskID, e.Actor, e.Via, e.At = "sf/code", id, "factoryd", kernel.ViaButton, old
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
