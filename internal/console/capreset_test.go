package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A reset names a factory cap that exists: another name is 404 and resets
// nothing. Who may press is the access table's.
func TestCapResetAccess(t *testing.T) {
	r := newRig(t)
	members(r)
	ak, as := memberLogin(t, r, "alice")
	for _, cap := range []string{"chat", "project"} {
		if rec := r.do(post("/caps/"+cap+"/reset", url.Values{"csrf": {as.csrf}}), ak); rec.Code != http.StatusNotFound {
			t.Errorf("/caps/%s/reset = %d %q, want 404", cap, rec.Code, rec.Body)
		}
	}
	var n int
	if r.sql(t, `SELECT count(*) FROM cap_resets`, &n); n != 0 {
		t.Errorf("a refused reset wrote %d resets", n)
	}
}

// A human's Reset of the day's cap restarts its count as theirs, ending the
// day's spend so far, and wakes the cards that wait on a cap once. The
// count's restart is the store's (policy's TestResetRestartsTheDayCount).
func TestADayCapResetIsTheHumansAndWakesTheWaitsOnce(t *testing.T) {
	r := newRig(t)
	members(r)
	wakes := []string{}
	r.c.cfg.WakeCapWaits = func(_ context.Context, why string) error { wakes = append(wakes, why); return nil }
	now := time.Now().UTC()
	r.spend(t, "sf/code", now, 1.25, false)
	ak, as := memberLogin(t, r, "alice")
	rec := r.do(post("/caps/day/reset", url.Values{"csrf": {as.csrf}, "seen": {"0"}}), ak)
	equal(t, "the press", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/"})
	day := now.Truncate(24 * time.Hour)
	resets, err := r.pg.CapResets(context.Background(), day, day.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	for i := range resets {
		resets[i].At = time.Time{}
	}
	equal(t, "the reset", resets, []policy.CapReset{{ID: 1, Cap: policy.CapDay, Login: "alice", BeforeEUR: 1.25}})
	equal(t, "the wakes", wakes, []string{"console: alice reset the day cap's count (reset 1)"})
}

// namesReset reports whether a tool name says reset, the one verb of a
// cap's restart; the only tool that does is the board filter's own.
func namesReset(name string) bool {
	return name != "board_view_reset" && strings.Contains(strings.ToLower(name), "reset")
}

// A reset is a human's press: no chat tool and no MCP tool names it.
func TestNoAgentToolResets(t *testing.T) {
	// board_view_reset clears a board filter, not a cap's count.
	check := func(kind, name string) {
		if namesReset(name) {
			t.Errorf("%s %q names a reset", kind, name)
		}
	}
	for key := range accessTable {
		if !strings.HasPrefix(key, "POST ") && !strings.HasPrefix(key, "GET ") {
			check("access-table tool", key)
		}
	}
	for _, tool := range tools {
		check("chat tool", tool.name)
	}
	for _, name := range policy.ChatTools {
		check("policy chat tool", name)
	}
	_, srv, bearer := mcpRig(t)
	res, err := opened(t, srv, &door{auth: "Bearer " + bearer}).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		check("MCP tool", tool.Name)
	}

}
