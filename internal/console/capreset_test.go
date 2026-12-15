package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type capCall struct {
	cap, repository, login string
	seen                   int64
}

// fakeCaps records the resets pressed and answers resets as the store's
// read does: those in the window, newest first as given, or err. A press
// that did not see the newest reset of its cap and repository is refused
// as the store refuses it; one that did joins the resets, stamped at.
type fakeCaps struct {
	mu     sync.Mutex
	calls  []capCall
	resets []policy.CapReset
	at     time.Time
	err    error
}

func (f *fakeCaps) ResetCap(_ context.Context, cap, repository, login string, seen int64) (policy.CapReset, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, capCall{cap, repository, login, seen})
	var newest *policy.CapReset
	var top int64
	for i, r := range f.resets {
		top = max(top, r.ID)
		if r.Cap == cap && r.Repository == repository && (newest == nil || r.ID > newest.ID) {
			newest = &f.resets[i]
		}
	}
	if newest != nil && newest.ID != seen {
		return policy.CapReset{}, &policy.StaleResetError{Newest: *newest}
	}
	r := policy.CapReset{ID: top + 1, Cap: cap, Repository: repository, Login: login, At: f.at}
	f.resets = append([]policy.CapReset{r}, f.resets...)
	return r, nil
}

func (f *fakeCaps) NewestCapReset(_ context.Context, cap, repository string, _ time.Time) (*policy.CapReset, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var newest *policy.CapReset
	for i, r := range f.resets {
		if r.Cap == cap && r.Repository == repository && (newest == nil || r.ID > newest.ID) {
			newest = &f.resets[i]
		}
	}
	return newest, f.err
}

func (f *fakeCaps) CapResets(_ context.Context, from, to time.Time) ([]policy.CapReset, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []policy.CapReset
	for _, r := range f.resets {
		if !r.At.Before(from) && r.At.Before(to) {
			out = append(out, r)
		}
	}
	return out, nil
}

// A reset names a factory cap that exists: another name is 404 and resets
// nothing. Who may press is the access table's.
func TestCapResetAccess(t *testing.T) {
	r := newRig(t)
	members(r)
	caps := &fakeCaps{}
	r.c.cfg.Caps = caps
	ak, as := memberLogin(t, r, "alice")
	for _, cap := range []string{"chat", "project"} {
		if rec := r.do(post("/caps/"+cap+"/reset", url.Values{"csrf": {as.csrf}}), ak); rec.Code != http.StatusNotFound {
			t.Errorf("/caps/%s/reset = %d %q, want 404", cap, rec.Code, rec.Body)
		}
	}
	if len(caps.calls) != 0 {
		t.Errorf("a refused reset wrote %v", caps.calls)
	}
}

// A human's Reset of the day's cap forwards the press to the caps' store as
// theirs, against the reset their panel showed, and wakes the cards that wait
// on a cap once. The count's restart is the store's (policy's
// TestResetRestartsTheDayCount).
func TestADayCapResetIsTheHumansAndWakesTheWaitsOnce(t *testing.T) {
	r := newRig(t)
	members(r)
	caps, wakes := &fakeCaps{}, []string{}
	r.c.cfg.Caps = caps
	r.c.cfg.WakeCapWaits = func(_ context.Context, why string) error { wakes = append(wakes, why); return nil }
	ak, as := memberLogin(t, r, "alice")
	rec := r.do(post("/caps/day/reset", url.Values{"csrf": {as.csrf}, "seen": {"0"}}), ak)
	equal(t, "the press", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/"})
	equal(t, "the reset", caps.calls, []capCall{{cap: policy.CapDay, login: "alice"}})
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
