package console

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sealed"
)

// fakeChatTokens is the rig's chat token store.
type fakeChatTokens struct {
	mu   sync.Mutex
	rows []factoryd.ChatToken
}

func (f *fakeChatTokens) AddChatToken(_ context.Context, t factoryd.ChatToken) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t.ID = int64(len(f.rows) + 1)
	t.Created = time.Now()
	f.rows = append(f.rows, t)
	return t.ID, nil
}

func (f *fakeChatTokens) ChatTokenByHash(_ context.Context, hash string) (factoryd.ChatToken, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.rows {
		if t.Hash == hash {
			return t, true, nil
		}
	}
	return factoryd.ChatToken{}, false, nil
}

func (f *fakeChatTokens) ChatTokensOf(_ context.Context, login string) ([]factoryd.ChatToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []factoryd.ChatToken
	for _, t := range f.rows {
		if t.Login == login && t.Revoked.IsZero() {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeChatTokens) RevokeChatToken(_ context.Context, id int64, login string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.ID == id && t.Login == login && t.Revoked.IsZero() {
			f.rows[i].Revoked = now
			return true, nil
		}
	}
	return false, nil
}

// TouchChatToken moves id's last use to now, at most once a minute, as
// the store does.
func (f *fakeChatTokens) TouchChatToken(_ context.Context, id int64, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.ID == id && (t.LastUsed.IsZero() || t.LastUsed.Before(now.Add(-time.Minute))) {
			f.rows[i].LastUsed = now
		}
	}
	return nil
}

// ClaimChatTokenConversation gives token id thread n while it has none
// and answers the thread in force, as the store does.
func (f *fakeChatTokens) ClaimChatTokenConversation(_ context.Context, id, n int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.ID == id {
			if t.Conversation == 0 {
				f.rows[i].Conversation = n
			}
			return f.rows[i].Conversation, nil
		}
	}
	return 0, sql.ErrNoRows
}

// free gives the tokens whose own thread was login's n on repository
// none, as the store's thread delete does.
func (f *fakeChatTokens) free(repository, login string, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, t := range f.rows {
		if t.Repository == repository && t.Login == login && t.Conversation == n {
			f.rows[i].Conversation = 0
		}
	}
}

// tokenRig is the rig with the notifications page and the chat tokens, and
// sebastian logged in.
func tokenRig(t *testing.T) (*rig, *http.Cookie, *session) {
	t.Helper()
	r := newRig(t)
	cfg := r.c.cfg
	cfg.Messengers = &Messengers{Store: &fakeMessengerStore{levels: map[string]string{}}}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	ck, s := r.loggedIn(t)
	return r, ck, s
}

func makeForm(s *session, forgejo string) url.Values {
	return url.Values{"csrf": {s.csrf}, "project": {"sf/code"}, "name": {"laptop"}, "life": {"30"}, "forgejo": {forgejo}}
}

func TestMakeChatTokenShowsItOnce(t *testing.T) {
	r, ck, s := tokenRig(t)
	r.fg.tokens = map[string]string{"fj-secret": "sebastian"}
	rec := r.do(post("/notifications/tokens", makeForm(s, "fj-secret")), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST = %d %q", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	body := rec.Body.String()
	i := strings.Index(body, "sfc_")
	if i < 0 || len(body) < i+47 {
		t.Fatalf("no bearer in the answer:\n%s", body)
	}
	bearer := body[i : i+47]
	if redact.ChatToken.FindString(bearer) != bearer {
		t.Fatalf("bearer %q is not sfc_ and 43 characters", bearer)
	}
	line := `claude mcp add --transport http factory-ai-software-factory-code https://console.example/mcp --header &#34;Authorization: Bearer ` + bearer + `&#34;`
	if !strings.Contains(body, line) {
		t.Fatalf("the answer misses the line %q:\n%s", line, body)
	}
	row, ok, _ := r.chatTokens.ChatTokenByHash(context.Background(), chatTokenHash(bearer))
	if !ok || len(r.chatTokens.rows) != 1 {
		t.Fatalf("the store holds %d rows, by hash %v", len(r.chatTokens.rows), ok)
	}
	if row.Login != "sebastian" || row.Repository != "sf/code" || row.Name != "laptop" {
		t.Fatalf("row = %+v", row)
	}
	if d := row.Expires.Sub(time.Now()); d < 29*24*time.Hour || d > 30*24*time.Hour {
		t.Fatalf("expires in %v, want 30 days", d)
	}
	if strings.Contains(row.Sealed, "fj-secret") || strings.Contains(row.Hash, bearer) {
		t.Fatalf("the row holds a plain secret: %+v", row)
	}
	opened, err := sealed.Open(r.c.cfg.SessionKey, chatTokenKeyLabel, row.Sealed, row.Hash)
	if err != nil || opened != "fj-secret" {
		t.Fatalf("Open = %q, %v", opened, err)
	}
	equal(t, "the write probes", r.fg.probes, []string{"/api/v1/repos/sf/code/issues []", "/api/v1/repos/sf/code/pulls []"})
	if len(r.fg.issues) != 0 {
		t.Fatalf("the probes filed %+v", r.fg.issues)
	}
	evs := eventsOf(r, kernel.EventChatTokenMade)
	if len(evs) != 1 || evs[0].Actor != "sebastian" || evs[0].Via != kernel.ViaButton {
		t.Fatalf("events = %+v", evs)
	}
	equal(t, "the made event's detail", evs[0].Detail, map[string]any{"token": map[string]any{"id": int64(1), "name": "laptop"}, "project": "sf/code"})

	if !strings.Contains(body, time.Now().Format("2006-01-02")) {
		t.Fatalf("the answer's table misses the created date")
	}
	page := r.do(httptest.NewRequest(http.MethodGet, "/notifications", nil), ck).Body.String()
	if !strings.Contains(page, "laptop") || strings.Contains(page, "sfc_") {
		t.Fatalf("the page after shows %q and sfc_ %v", "laptop", strings.Contains(page, "sfc_"))
	}
}

func TestMakeChatTokenRefuses(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *fakeForgejo, form url.Values)
		code   int
		want   string
	}{
		{"another login", func(f *fakeForgejo, _ url.Values) { f.tokens["fj"] = "mallory" }, http.StatusBadRequest, "this Forgejo token belongs to mallory, not to you"},
		{"admin reach", func(f *fakeForgejo, _ url.Values) { f.adminReach = true }, http.StatusBadRequest, "This Forgejo token reaches more than read:user, write:repository and write:issue. Make one with only those three scopes."},
		{"notification reach", func(f *fakeForgejo, _ url.Values) { f.notificationReach = true }, http.StatusBadRequest, "This Forgejo token reaches more than read:user, write:repository and write:issue. Make one with only those three scopes."},
		{"unknown token", func(f *fakeForgejo, form url.Values) { form.Set("forgejo", "nope") }, http.StatusBadRequest, "Forgejo refused this token"},
		{"project not written", func(_ *fakeForgejo, form url.Values) { form.Set("project", "other/repo") }, http.StatusForbidden, "you do not write other/repo"},
		{"no project", func(_ *fakeForgejo, form url.Values) { form.Set("project", " ") }, http.StatusBadRequest, "choose a project you write"},
		{"life 365", func(_ *fakeForgejo, form url.Values) { form.Set("life", "365") }, http.StatusBadRequest, "choose 7, 30 or 90 days"},
		{"no life", func(_ *fakeForgejo, form url.Values) { form.Del("life") }, http.StatusBadRequest, "choose 7, 30 or 90 days"},
		{"probe 500", func(f *fakeForgejo, _ url.Values) { f.probeStatus = http.StatusInternalServerError }, http.StatusBadRequest, "Forgejo refused this token"},
		{"no write:issue", func(f *fakeForgejo, _ url.Values) { f.lacks = "write:issue" }, http.StatusBadRequest,
			"This Forgejo token lacks write:issue. Make one with read:user, write:repository and write:issue."},
		{"no write:repository", func(f *fakeForgejo, _ url.Values) { f.lacks = "write:repository" }, http.StatusBadRequest,
			"This Forgejo token lacks write:repository. Make one with read:user, write:repository and write:issue."},
		{"probe filed", func(f *fakeForgejo, _ url.Values) { f.probeFiles = true }, http.StatusBadGateway,
			"Forgejo accepted an empty probe on ai-software-factory-code. Check the project for a stray issue or pull request, and tell the factory's owner."},
		{"empty name", func(_ *fakeForgejo, form url.Values) { form.Set("name", "  ") }, http.StatusBadRequest, "the name needs 1 to 64 characters"},
		{"long name", func(_ *fakeForgejo, form url.Values) { form.Set("name", strings.Repeat("ä", 65)) }, http.StatusBadRequest, "the name needs 1 to 64 characters"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, ck, s := tokenRig(t)
			r.fg.tokens = map[string]string{"fj": "sebastian"}
			form := makeForm(s, "fj")
			tc.mutate(r.fg, form)
			rec := r.do(post("/notifications/tokens", form), ck)
			if rec.Code != tc.code || strings.TrimSpace(rec.Body.String()) != tc.want {
				t.Fatalf("POST = %d %q, want %d %q", rec.Code, rec.Body.String(), tc.code, tc.want)
			}
			if len(r.chatTokens.rows) != 0 {
				t.Fatalf("the store holds %+v", r.chatTokens.rows)
			}
		})
	}
}

func TestMakeChatTokenNeedsCSRF(t *testing.T) {
	r, ck, s := tokenRig(t)
	r.fg.tokens = map[string]string{"fj": "sebastian"}
	form := makeForm(s, "fj")
	form.Del("csrf")
	if rec := r.do(post("/notifications/tokens", form), ck); rec.Code != http.StatusForbidden || len(r.chatTokens.rows) != 0 {
		t.Fatalf("POST = %d, rows %d", rec.Code, len(r.chatTokens.rows))
	}
}

func TestRevokeChatTokenOnlyOwn(t *testing.T) {
	r, ck, s := tokenRig(t)
	r.chatTokens.rows = []factoryd.ChatToken{
		{ID: 1, Login: "sebastian", Repository: "sf/code", Name: "laptop"},
		{ID: 2, Login: "alice", Repository: "sf/code", Name: "hers"},
	}
	rec := r.do(post("/notifications/tokens/revoke", url.Values{"csrf": {s.csrf}, "id": {"2"}}), ck)
	if rec.Code != http.StatusBadRequest || !r.chatTokens.rows[1].Revoked.IsZero() {
		t.Fatalf("another human's id = %d %q, revoked %v", rec.Code, rec.Body.String(), r.chatTokens.rows[1].Revoked)
	}
	rec = r.do(post("/notifications/tokens/revoke", url.Values{"csrf": {s.csrf}, "id": {"1"}}), ck)
	if rec.Code != http.StatusSeeOther || r.chatTokens.rows[0].Revoked.IsZero() {
		t.Fatalf("own id = %d, revoked %v", rec.Code, r.chatTokens.rows[0].Revoked)
	}
	if rec = r.do(post("/notifications/tokens/revoke", url.Values{"csrf": {s.csrf}, "id": {"1"}}), ck); rec.Code != http.StatusBadRequest {
		t.Fatalf("a second press = %d", rec.Code)
	}
	evs := eventsOf(r, kernel.EventChatTokenRevoked)
	if len(evs) != 1 || evs[0].Actor != "sebastian" {
		t.Fatalf("events = %+v", evs)
	}
	equal(t, "the revoked event's detail", evs[0].Detail, map[string]any{"token": map[string]any{"id": int64(1), "name": "laptop"}, "project": "sf/code"})
}

func TestScrubTokensRemovesChatToken(t *testing.T) {
	bearer := "sfc_" + strings.Repeat("aBcD-_", 7) + "a"
	got, github, chat := scrubTokens("my key is " + bearer + " ok")
	if github || !chat || got != "my key is "+tokenMask+" ok" {
		t.Fatalf("scrubTokens = %q, GitHub %v, chat %v", got, github, chat)
	}
}

func TestChatTokenBearerShape(t *testing.T) {
	b, h, err := newChatToken()
	if err != nil || len(b) != 47 || redact.ChatToken.FindString(b) != b || h != chatTokenHash(b) || len(h) != 64 {
		t.Fatalf("newChatToken = %q, %q, %v", b, h, err)
	}
}

func TestChatTokenFormOffersWrittenProjectsOnly(t *testing.T) {
	r, _, _ := tokenRig(t)
	ck, _ := r.readerOfCode(t, "bob")
	page := r.do(httptest.NewRequest(http.MethodGet, "/notifications", nil), ck).Body.String()
	i := strings.Index(page, `id="token-project"`)
	if i < 0 {
		t.Fatalf("no project select:\n%s", page)
	}
	sel := page[i : i+strings.Index(page[i:], "</select>")]
	if !strings.Contains(sel, `value="demo-app/demo-app"`) || strings.Contains(sel, `value="sf/code"`) {
		t.Fatalf("select = %s", sel)
	}
}

// A human who writes no project gets the sentence that says so in place
// of the form, whose project select would offer nothing.
func TestChatTokenFormNeedsAWrittenProject(t *testing.T) {
	r, sebastian, _ := tokenRig(t)
	ck, _ := r.writerOf(t, "carol", "other/repo")
	page := r.do(httptest.NewRequest(http.MethodGet, "/notifications", nil), ck).Body.String()
	if !strings.Contains(page, "You write no project, so you can make no chat token.") || strings.Contains(page, `action="/notifications/tokens"`) {
		t.Fatalf("the page of a human who writes no project:\n%s", page)
	}
	page = r.do(httptest.NewRequest(http.MethodGet, "/notifications", nil), sebastian).Body.String()
	if strings.Contains(page, "You write no project") || !strings.Contains(page, `action="/notifications/tokens"`) {
		t.Fatalf("a writer's page lacks the form, or says they write no project")
	}
}

// A token's row names its project as the page's level table does, and a
// project the human no longer reads by its repository.
func TestChatTokenRowNamesItsProject(t *testing.T) {
	r, ck, _ := tokenRig(t)
	r.chatTokens.rows = []factoryd.ChatToken{
		{ID: 1, Login: "sebastian", Repository: "sf/code", Name: "laptop", Expires: time.Now().Add(time.Hour)},
		{ID: 2, Login: "sebastian", Repository: "sf/gone", Name: "old", Expires: time.Now().Add(time.Hour)},
	}
	page := r.do(httptest.NewRequest(http.MethodGet, "/notifications", nil), ck).Body.String()
	for _, want := range []string{`<td data-l="project"><span class="cut" title="sf/code">ai-software-factory-code</span></td>`,
		`<td data-l="project"><span class="cut" title="sf/gone">sf/gone</span></td>`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
}

// The page's bar links the factory-level pages only for a human who writes
// the factory, as the board's bar does: each of them refuses anyone else.
func TestNotificationsBarLinksFactoryPagesForWritersOnly(t *testing.T) {
	r, ck, _ := tokenRig(t)
	if page := r.do(httptest.NewRequest(http.MethodGet, "/notifications", nil), ck).Body.String(); !strings.Contains(page, `href="/costs"`) {
		t.Fatalf("a factory writer's page lacks the bar's Costs")
	}
	bob, _ := r.readerOfCode(t, "bob")
	page := r.do(httptest.NewRequest(http.MethodGet, "/notifications", nil), bob).Body.String()
	for _, link := range []string{`href="/tasks/new"`, `href="/costs"`, `href="/resources"`, `href="/settings"`, `href="/policy"`} {
		if strings.Contains(page, link) {
			t.Errorf("a human who does not write the factory sees %s", link)
		}
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/costs", nil), bob); rec.Code == http.StatusOK {
		t.Fatalf("GET /costs for bob = %d, want a refusal, so the link must not show", rec.Code)
	}
}

func TestAPIErrorMasksTheBearerTheCallSent(t *testing.T) {
	const token = "tok-9f8e7d6c5b4a3921"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"bad credential `+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`"}`)
	}))
	defer srv.Close()
	c := &Console{cfg: Config{ForgejoURL: srv.URL, HTTP: srv.Client()}}
	_, err := c.call(context.Background(), token, "GET", "/api/v1/x", nil, 200, 1<<20)
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "bad credential [redacted]") {
		t.Fatalf("error = %v, want the token masked", err)
	}
	var ae *apiError
	if !errors.As(err, &ae) || strings.Contains(ae.reason(), token) {
		t.Fatalf("reason = %v", ae)
	}
}
