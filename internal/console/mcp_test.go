package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sealed"
)

// door is a client of the console's /mcp: the header and the cookie it
// adds to the SDK's requests, and the last refusal it read.
type door struct {
	auth   string
	cookie *http.Cookie
	status int
	body   string
	header http.Header
}

func (d *door) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if d.auth != "" {
		req.Header.Set("Authorization", d.auth)
	}
	if d.cookie != nil {
		req.AddCookie(d.cookie)
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil || res.StatusCode < 400 {
		return res, err
	}
	b, err := io.ReadAll(res.Body)
	res.Body.Close()
	d.status, d.body, d.header = res.StatusCode, string(b), res.Header
	res.Body = io.NopCloser(bytes.NewReader(b))
	return res, err
}

// open connects d to srv's /mcp.
func (d *door) open(srv *httptest.Server) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	return client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: d}, DisableStandaloneSSE: true}, nil)
}

// chatTokenOf stores login's chat token on repository, named laptop and
// live for a day unless edit changes the row, and answers its bearer.
func (r *rig) chatTokenOf(t *testing.T, login, repository string, edit func(*factoryd.ChatToken)) string {
	t.Helper()
	bearer, hash, err := newChatToken()
	if err != nil {
		t.Fatal(err)
	}
	box, err := sealed.Seal(r.c.cfg.SessionKey, chatTokenKeyLabel, "fj-"+login, hash)
	if err != nil {
		t.Fatal(err)
	}
	row := factoryd.ChatToken{Hash: hash, Login: login, Repository: repository, Name: "laptop", Sealed: box, Expires: time.Now().Add(24 * time.Hour)}
	if edit != nil {
		edit(&row)
	}
	if _, err := r.chatTokens.AddChatToken(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	return bearer
}

// mcpRig is the rig behind a server and sebastian's chat token on sf/code.
func mcpRig(t *testing.T) (*rig, *httptest.Server, string) {
	t.Helper()
	r := newRig(t)
	srv := httptest.NewServer(r.c)
	t.Cleanup(srv.Close)
	return r, srv, r.chatTokenOf(t, "sebastian", "sf/code", nil)
}

// opened is d's session on srv; the test fails when the door refuses.
func opened(t *testing.T, srv *httptest.Server, d *door) *mcp.ClientSession {
	t.Helper()
	session, err := d.open(srv)
	if err != nil {
		t.Fatalf("open = %v (%d %q)", err, d.status, d.body)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// callTool is session's call of tool with args: its text, and whether
// the tool refused.
func callTool(session *mcp.ClientSession, tool string, args map[string]any) (string, bool, error) {
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", false, err
	}
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	return text, res.IsError, nil
}

// answerOf is tool's answer to args on session; the test fails when the
// tool refuses.
func answerOf(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	text, refused, err := callTool(session, tool, args)
	if err != nil || refused {
		t.Fatalf("%s(%v) = %q, %v", tool, args, text, err)
	}
	return text
}

// threadsOf is chat_threads' answer on session.
func threadsOf(t *testing.T, session *mcp.ClientSession) string {
	t.Helper()
	return answerOf(t, session, "chat_threads", map[string]any{})
}

// tokenSession serves r and opens sebastian's chat token on sf/code.
func tokenSession(t *testing.T, r *rig) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(r.c)
	t.Cleanup(srv.Close)
	return opened(t, srv, &door{auth: "Bearer " + r.chatTokenOf(t, "sebastian", "sf/code", nil)})
}

// rowsOf is login's rows of conversation n on sf/code as "role: content".
func rowsOf(t *testing.T, chat *fakeChat, login string, n int64) []string {
	t.Helper()
	rows, err := chat.ChatMessages(t.Context(), "sf/code", login, n, 50)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, m := range rows {
		out = append(out, m.Role+": "+m.Content)
	}
	return out
}

func TestMCPRefusesWithoutValidBearer(t *testing.T) {
	r, srv, _ := mcpRig(t)
	unknown, _, err := newChatToken()
	if err != nil {
		t.Fatal(err)
	}
	expired := r.chatTokenOf(t, "sebastian", "sf/code", func(row *factoryd.ChatToken) { row.Expires = time.Now().Add(-time.Minute) })
	revoked := r.chatTokenOf(t, "sebastian", "sf/code", func(row *factoryd.ChatToken) { row.Revoked = time.Now().Add(-time.Minute) })
	foreign, err := sealed.Seal(r.c.cfg.SessionKey, chatTokenKeyLabel, "fj-sebastian", "another hash")
	if err != nil {
		t.Fatal(err)
	}
	misSealed := r.chatTokenOf(t, "sebastian", "sf/code", func(row *factoryd.ChatToken) { row.Sealed = foreign })
	unsealed := r.chatTokenOf(t, "sebastian", "sf/code", func(row *factoryd.ChatToken) { row.Sealed = "" })
	for _, tc := range []struct{ name, auth string }{
		{"none", ""}, {"unknown", "Bearer " + unknown}, {"expired", "Bearer " + expired}, {"revoked", "Bearer " + revoked},
		{"sealed under another hash", "Bearer " + misSealed}, {"sealed empty", "Bearer " + unsealed},
	} {
		d := &door{auth: tc.auth}
		if _, err := d.open(srv); err == nil || d.status != http.StatusUnauthorized || d.body != "unknown, expired or revoked chat token\n" {
			t.Errorf("%s: open = %v, %d %q; want 401 unknown, expired or revoked chat token", tc.name, err, d.status, d.body)
		}
		if got := d.header.Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("%s: WWW-Authenticate = %q, want Bearer", tc.name, got)
		}
	}
	r.chatTokens.mu.Lock()
	defer r.chatTokens.mu.Unlock()
	for _, row := range r.chatTokens.rows {
		if !row.LastUsed.IsZero() {
			t.Errorf("a refused token's last use moved: %+v", row)
		}
	}
}

func TestMCPRefusesTokenScheme(t *testing.T) {
	_, srv, bearer := mcpRig(t)
	d := &door{auth: "token " + bearer}
	if _, err := d.open(srv); err == nil || d.status != http.StatusUnauthorized || d.body != "unknown, expired or revoked chat token\n" {
		t.Fatalf("open = %v, %d %q; want 401 unknown, expired or revoked chat token", err, d.status, d.body)
	}
}

// deadlined is a recorder whose write deadline moves, as a server
// connection's does.
type deadlined struct{ *httptest.ResponseRecorder }

func (deadlined) SetWriteDeadline(time.Time) error { return nil }

// The writer check comes before the seal opens: a former writer's token
// with no Forgejo token behind it gets the writer's refusal too.
func TestMCPRefusesFormerWriter(t *testing.T) {
	r, srv, bearer := mcpRig(t)
	unsealed := r.chatTokenOf(t, "sebastian", "sf/code", func(row *factoryd.ChatToken) { row.Sealed = "" })
	for _, tc := range []struct {
		name  string
		repos []string
	}{
		{"writes another project", []string{"sf/code"}},
		{"writes none", []string{"sf/code", "demo-app/demo-app", "linkshort/linkshort"}},
	} {
		r.writers.mu.Lock()
		for _, repo := range tc.repos {
			r.repoWriters[repo] = nil
		}
		r.writers.mu.Unlock()
		r.forgetWriters()
		for _, b := range []string{bearer, unsealed} {
			d := &door{auth: "Bearer " + b}
			if _, err := d.open(srv); err == nil || d.status != http.StatusForbidden || d.body != "sebastian no longer writes sf/code\n" {
				t.Errorf("%s: open = %v, %d %q; want 403 sebastian no longer writes sf/code", tc.name, err, d.status, d.body)
			}
		}
	}
}

// The token door admits a writer of the token's project who does not write
// the factory's own repository.
func TestMCPDoorAdmitsAWriterOfTheProjectAlone(t *testing.T) {
	r, _, _ := mcpRig(t)
	r.repoWriters["sf/code"] = []string{"sebastian"}
	r.repoWriters["demo-app/demo-app"] = []string{"ops"}
	r.forgetWriters()
	if got := threadsOf(t, tokenSessionOf(t, r, "ops", "demo-app/demo-app")); got != "[]" {
		t.Fatalf("chat_threads = %s, want ops's empty list", got)
	}
}

func TestMCPRefusesGoneProject(t *testing.T) {
	r, srv, _ := mcpRig(t)
	d := &door{auth: "Bearer " + r.chatTokenOf(t, "sebastian", "gone/gone", nil)}
	if _, err := d.open(srv); err == nil || d.status != http.StatusUnauthorized || d.body != "project gone/gone is gone; make a new chat token\n" {
		t.Fatalf("open = %v, %d %q; want 401 project gone/gone is gone; make a new chat token", err, d.status, d.body)
	}
}

func TestMCPIgnoresCookie(t *testing.T) {
	r, srv, _ := mcpRig(t)
	ck, _ := r.loggedIn(t)
	d := &door{cookie: ck}
	if _, err := d.open(srv); err == nil || d.status != http.StatusUnauthorized || d.body != "unknown, expired or revoked chat token\n" {
		t.Fatalf("open with a cookie = %v, %d %q; want 401 unknown, expired or revoked chat token", err, d.status, d.body)
	}
}

func TestBearerOpensNoCookieRoute(t *testing.T) {
	r, _, bearer := mcpRig(t)
	for _, tc := range []struct {
		method, path string
		code         int
		location     string
	}{
		{http.MethodGet, "/board", http.StatusSeeOther, "/login"},
		{http.MethodGet, "/projects/ai-software-factory-code/chat", http.StatusSeeOther, "/login"},
		{http.MethodPost, "/projects/ai-software-factory-code/chat", http.StatusUnauthorized, ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := r.do(req)
		if rec.Code != tc.code || rec.Header().Get("Location") != tc.location {
			t.Errorf("%s %s with a bearer = %d to %q, want %d to %q", tc.method, tc.path, rec.Code, rec.Header().Get("Location"), tc.code, tc.location)
		}
	}
}

func TestMCPChatThreadsListsOnlyOwn(t *testing.T) {
	r, srv, bearer := mcpRig(t)
	ctx := context.Background()
	for _, m := range []struct {
		repository, login string
		msg               factoryd.ChatMessage
	}{
		{"sf/code", "sebastian", factoryd.ChatMessage{Conversation: 2, Role: "user", Content: "Fix the cache"}},
		{"sf/code", "sebastian", factoryd.ChatMessage{Conversation: 2, Role: "assistant", Content: "Filed #41."}},
		{"sf/code", "alice", factoryd.ChatMessage{Conversation: 2, Role: "user", Content: "Alice's thread"}},
		{"sf/code", "alice", factoryd.ChatMessage{Conversation: 2, Role: "assistant", Content: "Done."}},
		{"demo-app/demo-app", "sebastian", factoryd.ChatMessage{Conversation: 3, Role: "user", Content: "Another project"}},
	} {
		if _, err := r.chat.AddChatMessage(ctx, m.repository, m.login, m.msg); err != nil {
			t.Fatal(err)
		}
	}
	got := threadsOf(t, opened(t, srv, &door{auth: "Bearer " + bearer}))
	if want := `[{"number":2,"title":"Fix the cache","last":"2026-10-11T09:30:02Z","unread":true,"inbox":false}]`; got != want {
		t.Fatalf("chat_threads = %s\nwant %s", got, want)
	}
	r.chat.mu.Lock()
	defer r.chat.mu.Unlock()
	if r.chat.seen != nil || r.chat.started != nil {
		t.Fatalf("the list marked seen %v or opened %v", r.chat.seen, r.chat.started)
	}
}

func TestMCPTouchesLastUsed(t *testing.T) {
	r, srv, bearer := mcpRig(t)
	before := time.Now()
	threadsOf(t, opened(t, srv, &door{auth: "Bearer " + bearer}))
	r.chatTokens.mu.Lock()
	defer r.chatTokens.mu.Unlock()
	if used := r.chatTokens.rows[0].LastUsed; used.Before(before) || used.After(time.Now()) {
		t.Fatalf("LastUsed = %v, want a time since %v", used, before)
	}
}

func TestTokenSessionNeverRefreshes(t *testing.T) {
	r := newRig(t)
	s := &session{user: "sebastian", access: "fj-sebastian", chatToken: 1, tokenName: "laptop"}
	tok, err := r.c.tokenFor(context.Background(), s, time.Minute)
	if err != nil || tok != "fj-sebastian" {
		t.Fatalf("tokenFor = %q, %v; want fj-sebastian", tok, err)
	}
	r.fg.mu.Lock()
	defer r.fg.mu.Unlock()
	if len(r.fg.grants) != 0 {
		t.Fatalf("Forgejo was asked for tokens: %v", r.fg.grants)
	}
}

// slowChat is the rig's chat store whose thread list takes two seconds.
type slowChat struct{ *fakeChat }

func (s slowChat) Conversations(ctx context.Context, repository, login string) ([]factoryd.ChatConversation, error) {
	time.Sleep(2 * time.Second)
	return s.fakeChat.Conversations(ctx, repository, login)
}

func TestMCPOutlivesWriteTimeout(t *testing.T) {
	r := newRig(t)
	cfg := r.c.cfg
	cfg.Chat = slowChat{r.chat}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(c)
	srv.Config.WriteTimeout = time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	bearer := r.chatTokenOf(t, "sebastian", "sf/code", nil)
	if got := threadsOf(t, opened(t, srv, &door{auth: "Bearer " + bearer})); got != "[]" {
		t.Fatalf("chat_threads past the write timeout = %q, want []", got)
	}
}

// mcpHandler mounted without bearer serves no tool: its server needs the
// token's call.
func TestMCPServesNothingWithoutBearer(t *testing.T) {
	r := newRig(t)
	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"chat_threads","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	r.c.mcpHandler().ServeHTTP(deadlined{rec}, req)
	if rec.Code != http.StatusBadRequest || rec.Body.String() != "no server available\n" {
		t.Fatalf("POST /mcp without bearer = %d %q, want 400 no server available", rec.Code, rec.Body.String())
	}
}

// sent is the answer chat_send gives when nothing but its reply happened.
func sent(conversation int64, reply, failure string, ended bool) string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	return fmt.Sprintf(`{"conversation":%d,"reply":%s,"tools":[],"proposals":[],"applied":[],"budget":"","error":%s,"ended":%t}`,
		conversation, q(reply), q(failure), ended)
}

func TestMCPChatSendAnswersReply(t *testing.T) {
	r, chat, g := newChatRig(t)
	g.replies = [][]string{{say("hel"), say("lo")}}
	session := tokenSession(t, r)
	if got, want := answerOf(t, session, "chat_send", map[string]any{"message": "hi"}),
		`{"conversation":2,"reply":"hello","tools":[],"proposals":[],"applied":[],"budget":"","error":"","ended":true}`; got != want {
		t.Fatalf("chat_send = %s\nwant %s", got, want)
	}
	equal(t, "the side thread", rowsOf(t, chat, "sebastian", 2), []string{"user: hi", "assistant: hello"})
	if titles := g.titles(); len(titles) != 0 {
		t.Fatalf("the token's titled thread was named: %v", titles)
	}
	if cur, _ := chat.CurrentConversation(t.Context(), "sf/code", "sebastian"); cur != 1 {
		t.Fatalf("the current conversation = %d, want 1 still", cur)
	}
	list, _ := chat.Conversations(t.Context(), "sf/code", "sebastian")
	if len(list) != 1 || list[0].Number != 2 || list[0].Title != "laptop" || list[0].Current {
		t.Fatalf("the threads = %+v, want the token's thread 2 titled laptop, not current", list)
	}
	r.chatTokens.mu.Lock()
	defer r.chatTokens.mu.Unlock()
	if got := r.chatTokens.rows[0].Conversation; got != 2 {
		t.Fatalf("the token's conversation = %d, want 2", got)
	}
}

// racedChat is the rig's chat store whose side threads each wait for
// the other caller's, so two first turns both make one before either
// claims.
type racedChat struct {
	*fakeChat
	both *sync.WaitGroup
}

func (s racedChat) SideConversation(ctx context.Context, repository, login, title string) (int64, error) {
	n, err := s.fakeChat.SideConversation(ctx, repository, login, title)
	s.both.Done()
	s.both.Wait()
	return n, err
}

func TestMCPChatSendFirstTurnsShareOneThread(t *testing.T) {
	r, chat, g := newChatRig(t)
	g.replies = [][]string{{say("one")}, {say("two")}}
	cfg := r.c.cfg
	both := &sync.WaitGroup{}
	both.Add(2)
	cfg.Chat = racedChat{chat, both}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	session := tokenSession(t, r)
	answers := make(chan string, 2)
	for _, msg := range []string{"first", "second"} {
		go func() {
			text, refused, err := callTool(session, "chat_send", map[string]any{"message": msg})
			if err != nil || refused {
				t.Errorf("chat_send %s = %q, %v", msg, text, err)
			}
			answers <- text
		}()
	}
	var convs []int64
	for range 2 {
		var a struct{ Conversation int64 }
		if err := json.Unmarshal([]byte(<-answers), &a); err != nil {
			t.Fatal(err)
		}
		convs = append(convs, a.Conversation)
	}
	list, _ := chat.Conversations(t.Context(), "sf/code", "sebastian")
	if convs[0] != convs[1] || len(list) != 1 || list[0].Number != convs[0] || list[0].Title != "laptop" {
		t.Fatalf("the answers name threads %v, the human has %+v; want one thread laptop that both name", convs, list)
	}
	rows := rowsOf(t, chat, "sebastian", convs[0])
	slices.Sort(rows)
	if !slices.Contains(rows, "user: first") || !slices.Contains(rows, "user: second") {
		t.Fatalf("thread %d holds %q, want both messages", convs[0], rows)
	}
}

func TestMCPChatSendRefusesForeignConversation(t *testing.T) {
	r, chat, g := newChatRig(t)
	if _, err := chat.AddChatMessage(t.Context(), "sf/code", "alice", factoryd.ChatMessage{Conversation: 2, Role: "user", Content: "Alice's thread"}); err != nil {
		t.Fatal(err)
	}
	session := tokenSession(t, r)
	for tool, args := range map[string]map[string]any{
		"chat_send": {"message": "hi", "conversation": 2},
		"chat_read": {"conversation": 2},
	} {
		if text, refused, err := callTool(session, tool, args); err != nil || !refused || text != "conversation 2 is not yours in sf/code" {
			t.Errorf("%s on alice's thread = %q refused %v, %v; want conversation 2 is not yours in sf/code", tool, text, refused, err)
		}
	}
	equal(t, "sebastian's rows", rowsOf(t, chat, "sebastian", 2), []string{})
	equal(t, "alice's rows", rowsOf(t, chat, "alice", 2), []string{"user: Alice's thread"})
	if n := len(g.calls()); n != 0 {
		t.Fatalf("%d model calls, want none", n)
	}
}

// The inbox is the factory's thread: chat_threads marks it, and
// chat_send naming it is refused with the console's own sentence, nothing
// stored and no model called.
func TestMCPChatSendRefusesTheInbox(t *testing.T) {
	r, chat, g := newChatRig(t)
	inbox, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	session := tokenSession(t, r)
	if got, want := threadsOf(t, session), `[{"number":2,"title":"Inbox","last":"2026-10-11T09:30:00Z","unread":false,"inbox":true}]`; got != want {
		t.Fatalf("chat_threads = %s\nwant %s", got, want)
	}
	text, refused, err := callTool(session, "chat_send", map[string]any{"message": "hi", "conversation": inbox})
	if err != nil || !refused || text != "The inbox is the factory's thread: answer with its buttons, and write in a thread of your own." {
		t.Fatalf("chat_send to the inbox = %q refused %v, %v", text, refused, err)
	}
	equal(t, "the inbox", rowsOf(t, chat, "sebastian", inbox), []string{})
	if n := len(g.calls()); n != 0 {
		t.Fatalf("%d model calls, want none", n)
	}
}

func TestMCPChatSendOutlastsWait(t *testing.T) {
	r, _, g := newChatRig(t)
	wait := chatSendWait
	chatSendWait = 50 * time.Millisecond
	t.Cleanup(func() { chatSendWait = wait })
	g.replies = [][]string{{say("late hello")}}
	g.hold = make(chan struct{})
	release := sync.OnceFunc(func() { close(g.hold) })
	defer release()
	session := tokenSession(t, r)
	if got := answerOf(t, session, "chat_send", map[string]any{"message": "hi"}); got != sent(2, "", "", false) {
		t.Fatalf("chat_send = %s\nwant %s", got, sent(2, "", "", false))
	}
	release()
	want := `{"messages":[{"id":1,"role":"user","text":"hi","at":"2026-10-11T09:30:01Z","source":"laptop"},` +
		`{"id":2,"role":"assistant","text":"late hello","at":"2026-10-11T09:30:02Z","source":"laptop"}],"more":false}`
	got := ""
	for deadline := time.Now().Add(5 * time.Second); got != want && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		got = answerOf(t, session, "chat_read", map[string]any{})
	}
	if got != want {
		t.Fatalf("chat_read after the turn = %s\nwant %s", got, want)
	}
}

func TestMCPChatSendBudgetStop(t *testing.T) {
	r, chat, g := newChatRig(t)
	const reason = "free headroom 0.00 EUR (day 20.000000 of 20.000000); the day cap budget.day_eur in policy.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit"
	g.replies = [][]string{{refuseFor(policy.RefusedDayCap, reason)}}
	stop := "The factory's day cap is used up: the chat goes on when the UTC day turns, once a human resets the day's count in the status panel, or once a commit raises budget.day_eur in policy.yaml.\n" + reason
	var a struct {
		Budget, Error string
		Ended         bool
	}
	if err := json.Unmarshal([]byte(answerOf(t, tokenSession(t, r), "chat_send", map[string]any{"message": "hi"})), &a); err != nil {
		t.Fatal(err)
	}
	if a.Budget != stop || a.Error != "" || !a.Ended {
		t.Fatalf("chat_send = %+v, want the stop %q, ended", a, stop)
	}
	equal(t, "the thread", rowsOf(t, chat, "sebastian", 2), []string{"user: hi", "assistant: " + stop})
}

// chat_fund is the console's Fund and go on for an approver: without eur
// the chat's budget rises by the stop's suggestion, the raise's event
// names the token, and the thread the budget stopped goes on by itself.
func TestMCPChatFundResumesTheStoppedThread(t *testing.T) {
	r, chat, g := newChatRig(t)
	chat.now = time.Now
	crumbsChat(t, r)
	g.replies = [][]string{{refuseFor(policy.RefusedBudget, budgetReason)}, {say("Going on.")}}
	session := tokenSession(t, r)
	answerOf(t, session, "chat_send", map[string]any{"message": "what is open?"})
	if got, want := answerOf(t, session, "chat_fund", map[string]any{}),
		`{"from_eur":15,"to_eur":16,"result":"Raised the judgment budget from 15.00 to 16.00 EUR. Every thread the budget stopped goes on by itself; chat_read reads it."}`; got != want {
		t.Fatalf("chat_fund = %s\nwant %s", got, want)
	}
	if !waitFor(t, 2*time.Second, func() bool {
		rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", 2, 1)
		return len(rows) == 1 && rows[0].Content == "Going on."
	}) {
		t.Fatal("the stopped thread did not go on")
	}
	funds := eventsOf(r, kernel.EventChatFunded)
	if len(funds) != 1 || funds[0].Actor != "sebastian" || funds[0].Via != kernel.ViaChat || funds[0].Detail["amount_eur"] != 1.0 ||
		funds[0].Detail["reason"] != "funded in the chat" {
		t.Fatalf("the fund's event rows = %+v", funds)
	}
	equal(t, "the fund's token", funds[0].Detail["token"], map[string]any{"id": int64(1), "name": "laptop"})
}

// A writer who approves nothing is refused with the control's own words
// and raises nothing.
func TestMCPChatFundRefusesAWriter(t *testing.T) {
	r, _, _ := newChatRig(t)
	r.repoWriters["sf/code"] = append(r.repoWriters["sf/code"], "anna")
	r.forgetWriters()
	chat := stoppedChat(t, r)
	text, refused, err := callTool(tokenSessionOf(t, r, "anna", "sf/code"), "chat_fund", map[string]any{"eur": 5})
	if err != nil || !refused || text != "Only the approvers of project ai-software-factory-code may fund the chat." {
		t.Fatalf("chat_fund = %q refused %v, %v", text, refused, err)
	}
	if task, _, _ := r.tasks.Task(t.Context(), chat.ID); task.BudgetEUR != 15 {
		t.Fatalf("a refused fund moved budget_eur to %v", task.BudgetEUR)
	}
	if rows := eventsOf(r, kernel.EventChatFunded); len(rows) != 0 {
		t.Fatalf("a refused fund wrote %+v", rows)
	}
}

func TestMCPChatSendRevokedMidTurn(t *testing.T) {
	r, chat, g := newChatRig(t)
	g.replies = [][]string{{say("still here")}}
	g.hold, g.arrived = make(chan struct{}), make(chan struct{}, 1)
	release := sync.OnceFunc(func() { close(g.hold) })
	defer release()
	srv := httptest.NewServer(r.c)
	t.Cleanup(srv.Close)
	d := &door{auth: "Bearer " + r.chatTokenOf(t, "sebastian", "sf/code", nil)}
	session := opened(t, srv, d)
	answer := make(chan string, 1)
	go func() {
		text, refused, err := callTool(session, "chat_send", map[string]any{"message": "hi"})
		if err != nil || refused {
			t.Errorf("chat_send = %q, %v", text, err)
		}
		answer <- text
	}()
	select {
	case <-g.arrived:
	case got := <-answer:
		t.Fatalf("chat_send answered %q before its model call", got)
	}
	if ok, err := r.chatTokens.RevokeChatToken(t.Context(), 1, "sebastian", time.Now()); !ok || err != nil {
		t.Fatalf("revoke = %v, %v", ok, err)
	}
	release()
	if got := <-answer; got != sent(2, "still here", "", true) {
		t.Fatalf("chat_send across the revoke = %s\nwant %s", got, sent(2, "still here", "", true))
	}
	equal(t, "the thread", rowsOf(t, chat, "sebastian", 2), []string{"user: hi", "assistant: still here"})
	if _, _, err := callTool(session, "chat_threads", map[string]any{}); err == nil || d.status != http.StatusUnauthorized {
		t.Fatalf("the call after the revoke = %v, %d; want 401", err, d.status)
	}
}

func TestMCPChatReadNeverMarksSeen(t *testing.T) {
	r, chat, g := newChatRig(t)
	g.replies = [][]string{{say("hello")}}
	session := tokenSession(t, r)
	answerOf(t, session, "chat_send", map[string]any{"message": "hi"})
	if got := answerOf(t, session, "chat_read", map[string]any{}); !strings.Contains(got, `"text":"hello"`) {
		t.Fatalf("chat_read = %s, want the reply", got)
	}
	answerOf(t, session, "chat_read", map[string]any{"conversation": 2})
	list, _ := chat.Conversations(t.Context(), "sf/code", "sebastian")
	if len(list) != 1 || list[0].Unread != 1 {
		t.Fatalf("the threads = %+v, want the token's thread unread", list)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if chat.seen != nil || chat.started != nil {
		t.Fatalf("the token marked seen %v or opened or made current %v", chat.seen, chat.started)
	}
}

// A message sent while the thread's turn runs joins that turn: its answer
// says the turn has not ended, and chat_read reads the reply to both.
func TestMCPChatSendJoinsTheRunningTurn(t *testing.T) {
	r, _, g := newChatRig(t)
	wait := chatSendWait
	chatSendWait = 50 * time.Millisecond
	t.Cleanup(func() { chatSendWait = wait })
	g.replies = [][]string{{say("one")}, {say("two")}}
	g.hold, g.arrived = make(chan struct{}), make(chan struct{}, 2)
	release := sync.OnceFunc(func() { close(g.hold) })
	defer release()
	session := tokenSession(t, r)
	if got := answerOf(t, session, "chat_send", map[string]any{"message": "hi"}); got != sent(2, "", "", false) {
		t.Fatalf("the first chat_send = %s\nwant %s", got, sent(2, "", "", false))
	}
	<-g.arrived
	chatSendWait = wait
	if got := answerOf(t, session, "chat_send", map[string]any{"message": "and more"}); got != sent(2, "", "", false) {
		t.Fatalf("the joining chat_send = %s\nwant %s", got, sent(2, "", "", false))
	}
	release()
	want := `{"messages":[{"id":1,"role":"user","text":"hi","at":"2026-10-11T09:30:01Z","source":"laptop"},` +
		`{"id":3,"role":"assistant","text":"one","at":"2026-10-11T09:30:03Z","source":"laptop"},` +
		`{"id":4,"role":"user","text":"and more","at":"2026-10-11T09:30:04Z","source":"laptop"},` +
		`{"id":5,"role":"assistant","text":"two","at":"2026-10-11T09:30:05Z","source":"laptop"}],"more":false}`
	got := ""
	for deadline := time.Now().Add(5 * time.Second); got != want && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		got = answerOf(t, session, "chat_read", map[string]any{})
	}
	if got != want {
		t.Fatalf("chat_read after the turn = %s\nwant %s", got, want)
	}
}

// A human's stop in the browser ends the token's turn: the answer says so
// in its error.
func TestMCPChatSendStoppedByTheHuman(t *testing.T) {
	r, chat, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{say("never said")}}
	g.hold, g.arrived = make(chan struct{}), make(chan struct{}, 1)
	defer close(g.hold)
	session := tokenSession(t, r)
	answer := make(chan string, 1)
	go func() {
		text, refused, err := callTool(session, "chat_send", map[string]any{"message": "hi"})
		if err != nil || refused {
			t.Errorf("chat_send = %q, %v", text, err)
		}
		answer <- text
	}()
	select {
	case <-g.arrived:
	case got := <-answer:
		t.Fatalf("chat_send answered %q before its model call", got)
	}
	if code, body, _ := chatPost(t, r, ck, s, chatPath+"/stop", url.Values{"conversation": {"2"}}); code != http.StatusNoContent {
		t.Fatalf("the stop = %d %q", code, body)
	}
	if got := <-answer; got != sent(2, "", "Stopped by sebastian.", true) {
		t.Fatalf("chat_send = %s\nwant %s", got, sent(2, "", "Stopped by sebastian.", true))
	}
	equal(t, "the thread", rowsOf(t, chat, "sebastian", 2), []string{"user: hi", "assistant: Stopped by sebastian."})
}

// leavingClaim is the rig's chat token store whose claim finds its
// client gone: it ends the context and fails, as the store does on a
// cancelled one.
type leavingClaim struct {
	*fakeChatTokens
	leave context.CancelFunc
}

func (l leavingClaim) ClaimChatTokenConversation(ctx context.Context, _, _ int64) (int64, error) {
	l.leave()
	return 0, ctx.Err()
}

// cancelledChat is the rig's chat store whose thread delete fails on an
// ended context, as the store's does.
type cancelledChat struct{ *fakeChat }

func (c cancelledChat) DeleteConversation(ctx context.Context, repository, login string, n int64) (int64, []int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	return c.fakeChat.DeleteConversation(ctx, repository, login, n)
}

// A client that leaves between the side thread and its claim leaves no
// empty thread titled with the token's name behind.
func TestMCPOwnThreadDropsItsThreadWhenTheClientLeaves(t *testing.T) {
	r := newRig(t)
	r.chatTokenOf(t, "sebastian", "sf/code", nil)
	ctx, cancel := context.WithCancel(t.Context())
	cfg := r.c.cfg
	cfg.ChatTokens, cfg.Chat = leavingClaim{r.chatTokens, cancel}, cancelledChat{r.chat}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.chatTokens.mu.Lock()
	row := r.chatTokens.rows[0]
	r.chatTokens.mu.Unlock()
	if n, err := c.ownThread(ctx, tokenCall{row: row}); err == nil || err.Error() != "cannot open the token's conversation" {
		t.Fatalf("ownThread = %d, %v; want the refusal", n, err)
	}
	if list, _ := r.chat.Conversations(t.Context(), "sf/code", "sebastian"); len(list) != 0 {
		t.Fatalf("the human's threads = %+v, want none", list)
	}
}

// confirmed is chat_confirm's answer on session, decoded.
func confirmed(t *testing.T, session *mcp.ClientSession, id string) sendAnswer {
	t.Helper()
	var a sendAnswer
	if err := json.Unmarshal([]byte(answerOf(t, session, "chat_confirm", map[string]any{"proposal": id})), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

// raised is the id of the one proposal chat_send answers to message.
func raised(t *testing.T, session *mcp.ClientSession, message string) string {
	t.Helper()
	var a sendAnswer
	if err := json.Unmarshal([]byte(answerOf(t, session, "chat_send", map[string]any{"message": message})), &a); err != nil {
		t.Fatal(err)
	}
	if len(a.Proposals) != 1 {
		t.Fatalf("chat_send raised %+v, want one proposal", a.Proposals)
	}
	return a.Proposals[0].ID
}

func TestMCPChatConfirmApplies(t *testing.T) {
	r, _, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyManual, MergeRule: policy.MergeHuman}}
	args := `{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Track the cache hit rate.\n\nAcceptance:\n- The metrics report works\n","track":"direct","track_reason":"a small read"}`
	g.replies = [][]string{{call(1, "new_card", args)}, {call(2, "new_card", args)}}
	session := tokenSession(t, r)
	id := raised(t, session, "file a card for cache metrics")
	before := r.events.count()
	g.replies = [][]string{}
	filed := "Filed sf/code#41 on track direct."
	a := confirmed(t, session, id)
	equal(t, "the answer", a, sendAnswer{Conversation: 2, Tools: []mcpTool{{Name: "new_card", Result: filed}},
		Proposals: []mcpProposal{}, Applied: []mcpApplied{{Tool: "new_card", Result: filed}}, Ended: true})
	chatRows(t, r.events, before, "sebastian", kernel.Event{Repository: "sf/code", IssueNumber: 41, Kind: kernel.EventCardFiled,
		Detail: map[string]any{"track": "direct", "reason": "a small read", "title": "Cache metrics", "autonomy": "manual", "merge_rule": "human",
			"decider": "member", "chat_task": factoryd.ChatTaskID("ai-software-factory-code", time.Time{}, time.Now()), "thread": int64(2),
			"token": map[string]any{"id": int64(1), "name": "laptop"}}})
	if p, _ := r.chat.proposal(id); p.used.IsZero() {
		t.Fatal("the confirmed proposal is still unused")
	}
}

func TestMCPChatConfirmApprovesMergeAsTheHuman(t *testing.T) {
	r, _, g := newChatRig(t)
	g.replies = [][]string{{call(1, "approve_merge", `{"task_id":"t-m"}`)}}
	session := tokenSession(t, r)
	id := raised(t, session, "approve #5")
	r.fg.calls = nil
	g.replies = [][]string{}
	a := confirmed(t, session, id)
	if a.Error != "" || !a.Ended || len(a.Applied) != 1 || a.Applied[0].Tool != "approve_merge" {
		t.Fatalf("chat_confirm = %+v, want approve_merge applied", a)
	}
	want := "POST /api/v1/repos/sf/code/pulls/9/reviews Bearer fj-sebastian"
	var reviews []string
	for _, c := range r.fg.calls {
		if strings.Contains(c, "/reviews") {
			reviews = append(reviews, c)
		}
	}
	equal(t, "the review calls", reviews, []string{want})
	if rv := r.fg.reviews[0]; rv["event"] != "APPROVED" || rv["commit_id"] != "abc123" {
		t.Fatalf("review = %v, want APPROVED at abc123", rv)
	}
}

func TestMCPChatConfirmRefusesNonApprover(t *testing.T) {
	r, _, g := newChatRig(t)
	r.repoWriters["sf/code"] = append(r.repoWriters["sf/code"], "anna")
	r.forgetWriters()
	srv := httptest.NewServer(r.c)
	t.Cleanup(srv.Close)
	session := opened(t, srv, &door{auth: "Bearer " + r.chatTokenOf(t, "anna", "sf/code", nil)})
	if err := r.chat.PutProposal(t.Context(), factoryd.ChatProposal{Token: "p-anna-proposal", Kind: "proposal", Repository: "sf/code", Login: "anna",
		Tool: "approve_merge", Args: json.RawMessage(`{"task_id":"t-m"}`), ExpiresAt: time.Now().Add(time.Hour), Conversation: 1}); err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{say("Only an approver may.")}}
	a := confirmed(t, session, "p-anna-proposal")
	const refusal = "Only the approvers of project ai-software-factory-code may authorize spend."
	if a.Error != refusal || len(a.Applied) != 0 || len(r.fg.reviews) != 0 || r.approvals.get(4).Status != "pending" {
		t.Fatalf("chat_confirm = %+v, reviews %v, want the button's refusal %q and nothing approved", a, r.fg.reviews, refusal)
	}
	equal(t, "the tools", a.Tools, []mcpTool{{Name: "approve_merge", Result: "Refused: " + refusal}})
}

// annasRefusedProposal is a proposal of anna's that approve_merge refuses
// her.
func annasRefusedProposal(t *testing.T, r *rig) {
	t.Helper()
	r.repoWriters["sf/code"] = append(r.repoWriters["sf/code"], "anna")
	r.forgetWriters()
	if err := r.chat.PutProposal(t.Context(), factoryd.ChatProposal{Token: "p-anna-proposal", Kind: "proposal", Repository: "sf/code", Login: "anna",
		Tool: "approve_merge", Args: json.RawMessage(`{"task_id":"t-m"}`), ExpiresAt: time.Now().Add(time.Hour), Conversation: 1}); err != nil {
		t.Fatal(err)
	}
}

const annasRefusal = "Only the approvers of project ai-software-factory-code may authorize spend."

// The pressed tool's refusal is the answer's error even when the follow-up
// turn ends in an error of its own.
func TestMCPChatConfirmRefusalOutranksTheFollowUpError(t *testing.T) {
	r, _, g := newChatRig(t)
	annasRefusedProposal(t, r)
	g.replies = [][]string{nil, nil, nil, nil}
	a := confirmed(t, tokenSessionOf(t, r, "anna", "sf/code"), "p-anna-proposal")
	if a.Error != annasRefusal || len(a.Applied) != 0 {
		t.Fatalf("chat_confirm = %+v, want the pressed tool's refusal %q as the error", a, annasRefusal)
	}
}

func TestMCPChatConfirmUsedOnce(t *testing.T) {
	r, _, g := newChatRig(t)
	g.replies = [][]string{{call(1, "close", `{"task_id":"t-m"}`)}}
	session := tokenSession(t, r)
	id := raised(t, session, "close #5")
	g.replies = [][]string{}
	confirmed(t, session, id)
	for _, again := range []string{id, "no-such-proposal"} {
		text, refused, err := callTool(session, "chat_confirm", map[string]any{"proposal": again})
		if err != nil || !refused || text != "There is no such proposal or undo. It may have expired." {
			t.Fatalf("chat_confirm(%s) = %q, refused %v, %v, want the used-or-expired refusal", again, text, refused, err)
		}
	}
}

func TestMCPChatConfirmRefusesOtherHumansProposal(t *testing.T) {
	r, _, _ := newChatRig(t)
	put := func(token, login, repository string) {
		t.Helper()
		if err := r.chat.PutProposal(t.Context(), factoryd.ChatProposal{Token: token, Kind: "proposal", Repository: repository, Login: login,
			Tool: "close", Args: json.RawMessage(`{"task_id":"t-m"}`), ExpiresAt: time.Now().Add(time.Hour), Conversation: 1}); err != nil {
			t.Fatal(err)
		}
	}
	put("p-anna-proposal", "anna", "sf/code")
	put("p-elsewhere-proposal", "sebastian", "linkshort/linkshort")
	session := tokenSession(t, r)
	for token, want := range map[string]string{"p-anna-proposal": "It is another human's.",
		"p-elsewhere-proposal": "There is no such proposal or undo. It may have expired."} {
		text, refused, err := callTool(session, "chat_confirm", map[string]any{"proposal": token})
		if err != nil || !refused || text != want {
			t.Fatalf("chat_confirm(%s) = %q, refused %v, %v, want %q", token, text, refused, err, want)
		}
		if p, _ := r.chat.proposal(token); !p.used.IsZero() {
			t.Fatalf("a refused confirm used %s", token)
		}
	}
}

// chat_confirm on a pool proposal writes the change its turn captured, as
// the button's Do it does; a project file that moved since the proposal
// refuses before anything writes, the proposal spent.
func TestMCPChatConfirmPoolAgainstItsCapture(t *testing.T) {
	r, g, infra := poolChatRig(t, 10, 3)
	poolChatReload(r, 15)
	const topUpArgs = `{"action":"top_up","eur":5,"reason":"a second finding"}`
	g.replies = [][]string{{fetchCall(1, "set_pool", topUpArgs)}}
	session := tokenSession(t, r)
	id := raised(t, session, "top the pool up")
	const landed = "The pool of ai-software-factory-code is 15.00 EUR now, was 10.00 EUR: sf/infra#12 carries the change and the policy in force holds it."
	equal(t, "the answer", confirmed(t, session, id), sendAnswer{Conversation: 2, Tools: []mcpTool{{Name: "set_pool", Result: landed}},
		Proposals: []mcpProposal{}, Applied: []mcpApplied{{Tool: "set_pool", Result: landed}}, Ended: true})
	if len(infra.contents) != 1 {
		t.Fatalf("the confirm wrote %d commits, want 1", len(infra.contents))
	}

	g.replies = [][]string{{call(1, "set_pool", topUpArgs)}}
	id = raised(t, session, "top the pool up again")
	infra.shas = map[string]string{"factory/projects/ai-software-factory-code.yaml": "blob2"}
	text, refused, err := callTool(session, "chat_confirm", map[string]any{"proposal": id})
	const want = "projects/ai-software-factory-code.yaml changed since the change was proposed (its blob is now blob2): read it again and propose the change anew"
	if err != nil || !refused || text != want {
		t.Fatalf("chat_confirm on a moved file = %q, refused %v, %v, want the tool's error %q", text, refused, err, want)
	}
	if len(infra.contents) != 1 || len(infra.pulls) != 1 || len(infra.merges) != 1 {
		t.Fatalf("the stale confirm wrote: %d commits, %d pull requests, %d merges", len(infra.contents), len(infra.pulls), len(infra.merges))
	}
	if p, _ := r.chat.proposal(id); p.used.IsZero() {
		t.Fatal("the stale confirm left its proposal unspent")
	}
}
