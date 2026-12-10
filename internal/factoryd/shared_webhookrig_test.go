package factoryd

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const webhookSecret = "test-webhook-secret"

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// intakeForgejoStub answers the handful of read endpoints handleIssue and
// handleIssueComment call out to: repo default branch, branch head SHA, a
// pull request's head branch, and the issue-labels GET/PUT pair behind
// SetStateLabel (state mirroring). requests records every path
// hit, so tests can assert a lookup was — or was not — made; a test can read
// back the labels the stub now holds for an issue via the same *Forgejo's
// IssueLabels.
// openIssues are the open issues intakeForgejoStub lists.
var openIssues = []string{
	`{"number":7,"title":"Add the runner","body":"objective body","user":{"login":"sebastian"},"labels":[{"name":"agent"},{"name":"priority/p1"}]}`,
	`{"number":8,"title":"Filed by the bot","user":{"login":"factory-agent"},"labels":[{"name":"agent"}]}`,
	`{"number":10,"title":"Already a task","user":{"login":"sebastian"},"labels":[{"name":"agent"}]}`,
	`{"number":9,"title":"Needs a decision","user":{"login":"sebastian"},"labels":[{"name":"human"}]}`,
	`{"number":11,"title":"Unlabelled","user":{"login":"outsider"},"labels":[]}`,
	`{"number":12,"title":"A wish","user":{"login":"outsider"},"labels":[{"name":"improvement"}]}`,
	`{"number":13,"title":"A wish a writer took","user":{"login":"outsider"},"labels":[{"name":"improvement"},{"name":"agent"}]}`,
	`{"number":14,"title":"A wish labelled by no writer","user":{"login":"outsider"},"labels":[{"name":"improvement"},{"name":"agent"}]}`,
}

func intakeForgejoStub(t *testing.T) (*Forgejo, *[]string) {
	t.Helper()
	var requests []string
	labels := map[string][]string{} // keyed by the issue's labels path
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		switch {
		case isWriterRead(r.URL.Path):
			serveWriters(t, w, r)
		case r.URL.Path == "/api/v1/repos/sf/ai-software-factory-code":
			io.WriteString(w, `{"default_branch":"main"}`)
		case strings.HasSuffix(r.URL.Path, "/branches/main"):
			io.WriteString(w, `{"commit":{"id":"sha-main-head"}}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/") && strings.Contains(r.URL.Path, "/branches/"):
			if r.Method == http.MethodDelete {
				requests = append(requests, "DELETE "+r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			io.WriteString(w, `{"commit":{"id":"sha-branch-head"}}`)
		case strings.Contains(r.URL.Path, "/pulls/"):
			// pull request 33 is a factory pull request card's: the template
			// update branch on the projects fork, not the agent's factory/<id>
			if strings.HasSuffix(r.URL.Path, "/pulls/33") {
				io.WriteString(w, `{"head":{"ref":"factory/template-update","repo":{"full_name":"factory-projects/ai-software-factory-code"}}}`)
				return
			}
			io.WriteString(w, `{"head":{"ref":"factory/t-pr","repo":{"full_name":"factory-agent/ai-software-factory-code"}}}`)
		case strings.HasSuffix(r.URL.Path, "/labels") && r.Method == http.MethodGet:
			names := labels[r.URL.Path]
			out := make([]map[string]string, len(names))
			for i, n := range names {
				out[i] = map[string]string{"name": n}
			}
			json.NewEncoder(w).Encode(out) // #nosec G104 -- best-effort test stub response
		case strings.HasSuffix(r.URL.Path, "/labels") && r.Method == http.MethodPut:
			var payload struct {
				Labels []string `json:"labels"`
			}
			json.NewDecoder(r.Body).Decode(&payload) // #nosec G104 -- test stub, malformed body just yields nil labels
			labels[r.URL.Path] = payload.Labels
			io.WriteString(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/comments") && r.Method == http.MethodGet:
			io.WriteString(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/comments") && r.Method == http.MethodPost:
			var payload struct {
				Body string `json:"body"`
			}
			json.NewDecoder(r.Body).Decode(&payload) // #nosec G104 -- test stub
			requests = append(requests, "comment "+r.URL.Path+": "+payload.Body)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":1}`)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/ai-software-factory-code/issues/") && strings.Count(r.URL.Path, "/") == 7:
			requests = append(requests, "close "+r.URL.Path)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"state":"closed"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/ai-software-factory-code/issues/") && strings.Count(r.URL.Path, "/") == 7:
			io.WriteString(w, `{"state":"open"}`)
		case r.URL.Path == "/api/v1/repos/sf/ai-software-factory-code/issues" && r.Method == http.MethodGet:
			if q := r.URL.Query(); q.Get("state") != "open" || q.Get("type") != "issues" || q.Has("labels") {
				t.Errorf("issue list query %q, want every open issue", r.URL.RawQuery)
			}
			servePage(w, r, 50, openIssues...)
		case strings.HasSuffix(r.URL.Path, "/issues/13/timeline") && r.Method == http.MethodGet:
			// sebastian, a writer, added agent to the outsider's wish
			servePage(w, r, 50, `{"type":"label","body":"1","label":{"name":"agent"},"user":{"login":"sebastian"}}`)
		case strings.HasSuffix(r.URL.Path, "/timeline") && r.Method == http.MethodGet:
			io.WriteString(w, `[]`)
		case strings.Count(r.URL.Path, "/") == 4: // /api/v1/repos/{owner}/{repo}
			io.WriteString(w, `{"default_branch":"main"}`)
		default:
			t.Fatalf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw", Seeded: testSeeded, CIOrgToken: "org-read-tok"}, &requests
}

// testBudget is a policy budget whose default differs from the deployed one.
func testBudget() policy.Budget {
	return policy.Budget{TaskDefaultEUR: 1.5, PlanEUR: 1.5, TaskMaxEUR: 4, DayEUR: 20, MonthEUR: 50}
}

// testPolicy is intake's policy: testBudget, and alice the one approver
// (sebastian writes the code repository and approves nothing).
func testPolicy() policy.Tree {
	return policy.Tree{Document: policy.Document{Budget: testBudget(), Approvers: []string{"alice"}}}
}

func newTestIntake(t *testing.T) (*Intake, *fakeStore, *[]string) {
	t.Helper()
	forgejo, requests := intakeForgejoStub(t)
	store := newFakeStore()
	in := &Intake{Store: store, Forgejo: forgejo, Workflows: &fakeWorkflows{}, BotUser: "factory-agent", Secret: webhookSecret, Policy: testPolicy,
		Timeline: &Timeline{Objects: &fakeObjectStore{}, Store: store, Events: store}}
	return in, store, requests
}

func postWebhook(in *Intake, eventType string, body []byte, signature string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhooks/forgejo", bytes.NewReader(body))
	req.Header.Set("X-Forgejo-Event-Type", eventType)
	if signature != "" {
		req.Header.Set("X-Forgejo-Signature", signature)
	}
	rr := httptest.NewRecorder()
	in.ServeHTTP(rr, req)
	return rr
}

func issueOpenedBody(number int64, poster string, labels []string, title, body string) []byte {
	var lbls []map[string]string
	for _, l := range labels {
		lbls = append(lbls, map[string]string{"name": l})
	}
	b, _ := json.Marshal(map[string]any{
		"action": "opened",
		"issue": map[string]any{
			"number": number, "title": title, "body": body, "created_at": "2026-09-28T09:00:00+02:00",
			"user":   map[string]string{"login": poster},
			"labels": lbls,
		},
		"repository": map[string]any{"full_name": "sf/ai-software-factory-code", "default_branch": "main"},
	})
	return b
}

// resyncForgejoStub is Forgejo as the heal pass re-reads it for task t1:
// pull request 5 merged, issue 30 closed by closer (per its timeline),
// comments on both from the bot, the owner and a stranger.
func resyncForgejoStub(t *testing.T, closer string) (*Forgejo, *[]string) {
	t.Helper()
	var requests []string
	srv := httptest.NewServer(firstPage(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/labels"):
			io.WriteString(w, `[]`)
		case isWriterRead(r.URL.Path):
			serveWriters(t, w, r)
		case r.URL.Path == "/api/v1/repos/sf/ai-software-factory-code/pulls/5":
			io.WriteString(w, `{"number":5,"state":"closed","merged":true,"head":{"ref":"factory/t1","sha":"c7","repo":{"full_name":"factory-agent/ai-software-factory-code"}}}`)
		case r.URL.Path == "/api/v1/repos/sf/ai-software-factory-code/issues/30":
			io.WriteString(w, `{"state":"closed"}`)
		case r.URL.Path == "/api/v1/repos/sf/ai-software-factory-code/issues/30/timeline":
			// reopened once by the owner, then closed by closer: the last close counts
			io.WriteString(w, `[{"type":"comment","user":{"login":"sebastian"}},{"type":"close","user":{"login":"sebastian"}},{"type":"reopen","user":{"login":"sebastian"}},{"type":"close","user":{"login":"`+closer+`"}}]`)
		case r.URL.Path == "/api/v1/repos/sf/ai-software-factory-code/issues/30/comments":
			io.WriteString(w, `[{"id":79,"user":{"login":"factory-agent"},"body":"escalation","created_at":"2026-09-20T10:00:00Z"},{"id":80,"user":{"login":"sebastian"},"body":"answer: do X","created_at":"2026-09-20T10:01:00Z"},{"id":81,"user":{"login":"reader"},"body":"drive-by","created_at":"2026-09-20T10:02:00Z"}]`)
		case r.URL.Path == "/api/v1/repos/sf/ai-software-factory-code/issues/5/comments":
			io.WriteString(w, `[{"id":90,"user":{"login":"sebastian"},"body":"please rename","created_at":"2026-09-20T10:05:00Z"}]`)
		default:
			t.Fatalf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw", Seeded: testSeeded, CIOrgToken: "org-read-tok"}, &requests
}

// isWriterRead is one of RepoWriters' reads.
func isWriterRead(path string) bool {
	return strings.HasSuffix(path, "/assignees") || strings.HasSuffix(path, "/collaborators") ||
		strings.HasPrefix(path, "/api/v1/orgs/") || strings.HasPrefix(path, "/api/v1/teams/")
}

// serveWriters answers RepoWriters' reads for a code repository whose
// Owners team holds sebastian and whose bot, merge gate user and chat user
// are write collaborators, each read on its token.
func serveWriters(t *testing.T, w http.ResponseWriter, r *http.Request) {
	want := "token registrar-tok"
	if strings.HasPrefix(r.URL.Path, "/api/v1/orgs/") || strings.HasPrefix(r.URL.Path, "/api/v1/teams/") {
		want = "token org-read-tok"
	}
	if got := r.Header.Get("Authorization"); got != want {
		t.Errorf("%s read with %q, want %q", r.URL.Path, got, want)
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/v1/orgs/"):
		servePage(w, r, 50, `{"id":1,"permission":"owner","includes_all_repositories":true,"units_map":{"repo.code":"owner"}}`)
	case r.URL.Path == "/api/v1/teams/1/members":
		servePage(w, r, 50, `{"login":"sebastian"}`)
	case strings.HasSuffix(r.URL.Path, "/collaborators"):
		servePage(w, r, 50, `{"login":"factory-agent"}`, `{"login":"factory-gate"}`, `{"login":"factory-chat"}`)
	case strings.HasSuffix(r.URL.Path, "/assignees"):
		io.WriteString(w, `[{"login":"sebastian"},{"login":"factory-agent"},{"login":"factory-gate"},{"login":"factory-chat"}]`)
	default:
		http.NotFound(w, r)
	}
}

// codeRepoOnly is a heal pass over the code repository alone.
type codeRepoOnly struct{}

func (codeRepoOnly) Projects(context.Context) ([]Project, error) {
	return []Project{seedProject("sf/ai-software-factory-code")}, nil
}

// The tracks of the shipped processes: maintenance builds every card
// directly, spec plans too.
var (
	maintenanceTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}
	specTracks        = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder},
		Plan: &policy.Track{Class: "planner", Plan: &policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}}}
)

// trackIntake is a test intake whose code repository's project follows a
// process of tracks.
func trackIntake(t *testing.T, process string, tracks policy.Tracks) (*Intake, *fakeStore, *[]string) {
	t.Helper()
	in, store, requests := newTestIntake(t)
	p := seedProject("sf/ai-software-factory-code")
	p.Process, p.Tracks = process, tracks
	store.projects = []Project{p}
	return in, store, requests
}

func post(t *testing.T, in *Intake, event string, body []byte) {
	t.Helper()
	if rr := postWebhook(in, event, body, sign(webhookSecret, body)); rr.Code != http.StatusOK {
		t.Fatalf("%s: status = %d, body = %s", event, rr.Code, rr.Body)
	}
}

func card(store *fakeStore, number int64) Task {
	got, _, _ := store.TaskByIssue(context.Background(), "sf/ai-software-factory-code", number)
	return got
}

// fileStub is a Forgejo that files issue 40, keeps its labels and takes
// its close.
func fileStub(t *testing.T) (*Forgejo, *[]string) {
	t.Helper()
	var labels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"number":40,"html_url":"https://forgejo/sf/r/issues/40"}`)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/issues/40/labels"):
			var p struct {
				Labels []string `json:"labels"`
			}
			json.NewDecoder(r.Body).Decode(&p) // #nosec G104 -- test stub
			labels = p.Labels
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues"):
			io.WriteString(w, `[]`)
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/issues/40"):
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		default:
			t.Fatalf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}, &labels
}

// events are the event lines of task id's timeline: the event and its
// track and by where it has them.
func events(t *testing.T, objects *fakeObjectStore, id string) []string {
	t.Helper()
	b, err := objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e["step"] != StepEvent {
			continue
		}
		fields := []string{e["event"].(string)}
		for _, k := range []string{"track", "by", "state", "pr", "cards"} {
			if v, ok := e[k]; ok {
				fields = append(fields, fmt.Sprint(v))
			}
		}
		out = append(out, strings.Join(fields, " "))
	}
	return out
}

func blk(lines ...string) string { return "\n\n```card\n" + strings.Join(lines, "\n") + "\n```" }
