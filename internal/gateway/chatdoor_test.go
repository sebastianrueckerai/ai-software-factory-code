package gateway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// chatTask is the chat task EnsureChatTask files: running, the chat
// class, on the project's repository.
func chatTask(status string) gateway.Task {
	return gateway.Task{ID: "t-chat-code-2026-11", Status: status, Classes: []string{policy.ClassChat}, Repository: "sf/code", BudgetEUR: 5}
}

// chatDoorPolicy is toolPolicy with the chat block listing both web
// tools; a caller may drop a tool to test the listing check.
func chatDoorPolicy(tools map[string]policy.ToolCap) policy.Version {
	v := toolPolicy(policy.ToolCap{MaxRequests: 30, MaxEUR: 0.2})
	c := policy.DefaultChat
	c.Tools = tools
	v.Document.Chat = &c
	return v
}

var bothWebTools = map[string]policy.ToolCap{
	policy.ToolWebSearch: {MaxRequests: 30, MaxEUR: 0.2},
	policy.ToolWebScrape: {MaxRequests: 30, MaxEUR: 0.2},
}

type chatDoorEnv struct {
	srv       *httptest.Server
	store     *memStore
	providers *fakeProviders
}

func newChatDoorEnv(t *testing.T, pv policy.Version, tasks ...gateway.Task) *chatDoorEnv {
	t.Helper()
	store := newMemStore(tasks...)
	store.setPolicy(pv)
	providers := newFakeProviders(t)
	s := gateway.NewServer(gateway.ServerOptions{
		Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "u", Session: "s-1"}}, Store: store, Minter: &fakeMinter{}, Prices: testPrices,
		Firecrawl:     &gateway.Firecrawl{BaseURL: providers.URL, Key: "fc-key", HTTP: providers.Client()},
		FactorydToken: "fd-token",
	})
	srv := httptest.NewServer(s.Routes("test"))
	t.Cleanup(srv.Close)
	return &chatDoorEnv{srv: srv, store: store, providers: providers}
}

// call posts one tool call to the door.
func (e *chatDoorEnv) call(t *testing.T, auth, taskID, tool, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/tools/"+tool, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+auth)
	req.Header.Set(gateway.HeaderFactoryTask, taskID)
	res, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(text)
}

// toolRows counts the chat task's booked tool calls and their euros.
func (e *chatDoorEnv) toolRows() (int, float64) {
	e.store.mu.Lock()
	defer e.store.mu.Unlock()
	n, eur := 0, 0.0
	for _, l := range e.store.ledger {
		if l.taskID == chatTask("running").ID && l.kind == policy.KindTool {
			n++
			eur += l.eur
		}
	}
	return n, eur
}

// Postgres moves to another node under a search held at 2 credits, 0.01 EUR,
// that costs 1. The search runs once and books its 0.005 EUR in one row: the
// hold of the unanswered commit is no request of the tool.
func TestAPaidToolCallWaitsOutASwitchoverOfTheDatabase(t *testing.T) {
	mem := newMemStore(chatTask("running"))
	mem.setPolicy(chatDoorPolicy(bothWebTools))
	providers := newFakeProviders(t)
	providers.bodies["POST /v2/search"] = strings.Replace(providerResponses["POST /v2/search"], `"creditsUsed":2`, `"creditsUsed":1`, 1)
	s := gateway.NewServer(gateway.ServerOptions{
		Auth: fakeAuth{}, Store: &awayStore{memStore: mem, left: map[string]int{"policy": 1, "task": 1, "hold": 1, "release": 3}}, Minter: &fakeMinter{}, Prices: testPrices,
		Firecrawl:     &gateway.Firecrawl{BaseURL: providers.URL, Key: "fc-key", HTTP: providers.Client()},
		FactorydToken: "fd-token", UnreachedWait: 10 * time.Second, UnreachedEvery: time.Millisecond,
	})
	srv := httptest.NewServer(s.Routes("test"))
	t.Cleanup(srv.Close)
	e := &chatDoorEnv{srv: srv, store: mem, providers: providers}
	res, text := e.call(t, "fd-token", chatTask("running").ID, policy.ToolWebSearch, `{"query":"example domains"}`)
	if res.StatusCode != http.StatusOK || providers.called("POST /v2/search") != 1 {
		t.Fatalf("answered %d %s after %d searches, want the one search's answer", res.StatusCode, text, providers.called("POST /v2/search"))
	}
	for end := time.Now().Add(10 * time.Second); mem.openHolds() > 0 || len(mem.auditRows()) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d holds open and %d audit rows 10 s after the answer", mem.openHolds(), len(mem.auditRows()))
		}
	}
	if n, eur := e.toolRows(); n != 1 || !near6(eur, 0.005) {
		t.Fatalf("%d tool rows of %v EUR, want one of 0.005", n, eur)
	}
}

// The happy path: both web tools answer with the provider's text and the
// cost lands on the chat task's account, audited under the policy version.
func TestChatDoorRunsTheWebTools(t *testing.T) {
	e := newChatDoorEnv(t, chatDoorPolicy(bothWebTools), chatTask("running"))
	res, text := e.call(t, "fd-token", "t-chat-code-2026-11", policy.ToolWebSearch, `{"query":"example domains","limit":3}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("web_search status %d: %s", res.StatusCode, text)
	}
	if !strings.Contains(text, "Example Domains") || !strings.Contains(text, "iana.org") {
		t.Fatalf("web_search answer %q, want the found pages' titles and urls", text)
	}
	res, text = e.call(t, "fd-token", "t-chat-code-2026-11", policy.ToolWebScrape, `{"url":"https://example.com/"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("web_scrape status %d: %s", res.StatusCode, text)
	}
	if !strings.Contains(text, "Example Domain") {
		t.Fatalf("web_scrape answer %q, want the page", text)
	}
	if n, eur := e.toolRows(); n != 2 || !near6(eur, 3*0.005) {
		t.Fatalf("booked %d tool calls at %.6f EUR, want 2 at 0.015", n, eur)
	}
	rows := e.store.auditRows()
	last := rows[len(rows)-1]
	if last.Tool != policy.ToolWebScrape || last.Decision != "allowed" || last.PolicyVersion == nil || *last.PolicyVersion != 7 {
		t.Fatalf("last audit row = %+v, want an allowed web_scrape under policy 7", last)
	}
}

// Every refusal names itself in X-Gateway-Decision and answers an error
// body: no sandbox JWT opens the door, the task must exist and be the
// chat's, and the arguments must hold.
func TestChatDoorRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		auth, taskID, tool, body string
		tasks                    []gateway.Task
		status                   int
		decision, typ, reason    string
	}{
		"a sandbox JWT": {"sandbox-jwt", "42", policy.ToolWebSearch, `{"query":"x"}`, []gateway.Task{chatTask("running"), running("coder")},
			http.StatusUnauthorized, "refused_auth", "authentication_error", "factoryd shared token"},
		"no task header": {"fd-token", "", policy.ToolWebSearch, `{"query":"x"}`, []gateway.Task{chatTask("running")}, http.StatusBadRequest, "refused_auth", "invalid_request_error", gateway.HeaderFactoryTask},
		"an unknown task": {"fd-token", "t-chat-none", policy.ToolWebSearch, `{"query":"x"}`, []gateway.Task{chatTask("running")},
			http.StatusNotFound, "refused_task_unknown", "invalid_request_error", "no task row"},
		"an agent task": {"fd-token", "42", policy.ToolWebSearch, `{"query":"x"}`, []gateway.Task{chatTask("running"), running("coder")},
			http.StatusForbidden, "refused_capability", "permission_error", "is not one"},
		"a closed chat task": {"fd-token", "t-chat-code-2026-11", policy.ToolWebSearch, `{"query":"x"}`, []gateway.Task{chatTask("closed")},
			http.StatusConflict, "refused_task_status", "invalid_request_error", "the task is closed"},
		"an empty query": {"fd-token", "t-chat-code-2026-11", policy.ToolWebSearch, `{"query":" "}`, []gateway.Task{chatTask("running")},
			http.StatusBadRequest, "refused_arguments", "invalid_request_error", "query"},
		"a private URL": {"fd-token", "t-chat-code-2026-11", policy.ToolWebScrape, `{"url":"http://10.0.0.5/"}`, []gateway.Task{chatTask("running")},
			http.StatusBadRequest, "refused_arguments", "invalid_request_error", "not a public DNS name"},
		"an unknown tool": {"fd-token", "t-chat-code-2026-11", "replicate_predict", `{}`, []gateway.Task{chatTask("running")},
			http.StatusForbidden, "refused_capability", "permission_error", "chat.tools"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newChatDoorEnv(t, chatDoorPolicy(bothWebTools), tc.tasks...)
			res, text := e.call(t, tc.auth, tc.taskID, tc.tool, tc.body)
			if res.StatusCode != tc.status {
				t.Fatalf("status %d: %s", res.StatusCode, text)
			}
			if got := res.Header.Get(gateway.HeaderDecision); got != tc.decision {
				t.Fatalf("%s = %q, want %q", gateway.HeaderDecision, got, tc.decision)
			}
			if !strings.Contains(text, `"type":`+`"`+tc.typ) || !strings.Contains(text, tc.reason) {
				t.Fatalf("body %q, want type %q and %q", text, tc.typ, tc.reason)
			}
			if n, _ := e.toolRows(); n != 0 {
				t.Fatalf("booked %d tool calls, want none on a refusal", n)
			}
		})
	}
}
