package console

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
