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

// capRig is the members rig (alice writes and approves the factory's code,
// bob approves demo) with a fake reset store and a wake that records what
// it ran for.
func capRig(t *testing.T) (*rig, *fakeCaps, *[]string) {
	t.Helper()
	r := newRig(t)
	members(r)
	caps, wakes := &fakeCaps{}, new([]string)
	r.c.cfg.Caps = caps
	r.c.cfg.WakeCapWaits = func(_ context.Context, why string) error { *wakes = append(*wakes, why); return nil }
	return r, caps, wakes
}

func TestCapResetDay(t *testing.T) {
	r, caps, wakes := capRig(t)
	ck, s := memberLogin(t, r, "alice")
	req := post("/caps/day/reset", url.Values{"csrf": {s.csrf}, "seen": {"0"}})
	req.Header.Set("HX-Request", "true")
	rec := r.do(req, ck)
	if !pressRefreshes(rec) {
		t.Fatalf("reset = %d %q, want 204 with board-refresh", rec.Code, rec.Body)
	}
	equal(t, "the resets", caps.calls, []capCall{{"day", "", "alice", 0}})
	equal(t, "the wakes", *wakes, []string{"console: alice reset the day cap's count (reset 1)"})
}

func TestCapResetAccess(t *testing.T) {
	r, caps, wakes := capRig(t)
	ak, as := memberLogin(t, r, "alice")
	bk, bs := memberLogin(t, r, "bob")

	for _, tc := range []struct {
		name   string
		req    *http.Request
		cookie *http.Cookie
		want   int
	}{
		{"no csrf", post("/caps/day/reset", url.Values{}), ak, http.StatusForbidden},
		{"no csrf on a project", post("/projects/demo/cap/reset", url.Values{}), bk, http.StatusForbidden},
		{"no factory writer", post("/caps/month/reset", url.Values{"csrf": {bs.csrf}}), bk, http.StatusForbidden},
		{"another project's approver", post("/projects/demo/cap/reset", url.Values{"csrf": {as.csrf}}), ak, http.StatusForbidden},
		{"no factory writer on the premium cap", post("/caps/premium/reset", url.Values{"csrf": {bs.csrf}}), bk, http.StatusForbidden},
		{"another cap", post("/caps/chat/reset", url.Values{"csrf": {as.csrf}}), ak, http.StatusNotFound},
		{"the project's cap as a factory cap", post("/caps/project/reset", url.Values{"csrf": {as.csrf}}), ak, http.StatusNotFound},
	} {
		if rec := r.do(tc.req, tc.cookie); rec.Code != tc.want {
			t.Errorf("%s = %d %q, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
	}

	req := post("/caps/day/reset", url.Values{"csrf": {as.csrf}})
	req.Header.Set("Authorization", "Bearer chat-token")
	if rec := r.do(req); rec.Code != http.StatusUnauthorized {
		t.Errorf("a bearer token alone = %d %q, want 401", rec.Code, rec.Body)
	}
	if len(caps.calls) != 0 || len(*wakes) != 0 {
		t.Errorf("a refused reset wrote %v and woke for %q", caps.calls, *wakes)
	}
}

// namesReset reports whether a tool name says reset, the one verb of a
// cap's restart; the only tool that does is the board filter's own.
func namesReset(name string) bool {
	return name != "board_view_reset" && strings.Contains(strings.ToLower(name), "reset")
}

// A reset is a human's press: no chat tool and no MCP tool names it, and
// its two routes need a human's roles.
func TestNoAgentToolResets(t *testing.T) {
	// board_view_reset clears a board filter, not a cap's count.
	check := func(kind, name string) {
		if namesReset(name) {
			t.Errorf("%s %q names a reset", kind, name)
		}
	}
	for name, want := range map[string]bool{"reset_cap": true, "cap-reset": true, "ResetCaps": true, "caps": false, "board_view_reset": false} {
		if namesReset(name) != want {
			t.Errorf("namesReset(%q) = %v, want %v", name, !want, want)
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

	posts := map[string]bool{}
	for _, p := range (&Console{}).postRoutes() {
		posts[p.pattern] = true
	}
	for pattern, want := range map[string]accessRule{
		"POST /caps/{cap}/reset":          {need: factoryWriter, scope: scFactory, what: "reset a factory cap's count"},
		"POST /projects/{name}/cap/reset": {need: approver, scope: scProject, what: "reset the project's month count"},
	} {
		if !posts[pattern] || accessTable[pattern] != want {
			t.Errorf("%s: a POST route %v with rule %+v, want %+v", pattern, posts[pattern], accessTable[pattern], want)
		}
	}
}
