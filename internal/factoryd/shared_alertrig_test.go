package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// alertForgejo is the projects' repositories as the alert intake sees
// them: issues filed (numbered across all of them), labels set and
// comments posted, in order.
type alertForgejo struct {
	mu       sync.Mutex
	issues   []string // "title\n\nbody"
	repos    []string // each issue's repository
	labels   map[int64][]string
	comments []string           // "#n body"
	closed   []int64            // issues closed
	people   map[int64][]string // comments by a person other than the bot, by issue
	reads    int                // issue comment and label reads
	failNext int                // issue creations to answer 500
	// failComments is how many comment posts still answer 500: Forgejo's
	// blip on the one call a delivery makes
	failComments int
	// failClose is how many issue closes still answer 500
	failClose int
	// deleted are the issues whose patches and new comments answer 404, as
	// a deleted issue's do; forbidden those whose answer 403, as when the
	// bot's credential lost its rights
	deleted, forbidden map[int64]bool
	// refuse is the status an issue's patches and new comments answer
	refuse map[int64]int
	// fileStatus, when set, is what issue creations answer
	fileStatus int
	// states is each patched issue's state now, open or closed
	states map[int64]string
	// listOpen makes the issue search answer the open issues, as Forgejo
	// does; without it the search answers none
	listOpen bool
	// fault, when set and true for a request, answers it 500 with no
	// effect; faultAfter lets the request take effect and answers 500
	fault, faultAfter func(r *http.Request) bool
	// downRepos are the repositories whose every call answers 500
	downRepos map[string]bool
	// refuseAll is the status every call on an issue answers, its reads
	// too, as when Forgejo does not take the bot's credential
	refuseAll map[int64]int
}

func newAlertForgejo(t *testing.T) (*Forgejo, *alertForgejo) {
	t.Helper()
	fj := &alertForgejo{labels: map[int64][]string{}, people: map[int64][]string{}, states: map[int64]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fj.mu.Lock()
		defer fj.mu.Unlock()
		if u, p, ok := r.BasicAuth(); !ok || u != "factory-agent" || p != "bot-pw" {
			t.Errorf("%s %s not as the bot", r.Method, r.URL.Path)
		}
		parts := strings.SplitN(r.URL.Path, "/", 7) // "", api, v1, repos, owner, name, rest
		if len(parts) < 6 || parts[3] != "repos" {
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		repo := strings.Join(parts[:6], "/")
		var n int64
		if fj.fault != nil && fj.fault(r) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if fj.faultAfter != nil && fj.faultAfter(r) {
			// the call takes effect and its answer is lost
			answer := w
			w = httptest.NewRecorder()
			defer answer.WriteHeader(http.StatusInternalServerError)
		}
		if fj.downRepos[parts[4]+"/"+parts[5]] {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if rest := strings.TrimPrefix(r.URL.Path, repo+"/issues/"); rest != r.URL.Path {
			fmt.Sscanf(rest, "%d", &n) // #nosec G104 -- test stub
			if status := fj.refuseAll[n]; status != 0 {
				http.Error(w, "refused", status)
				return
			}
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repo:
			io.WriteString(w, `{"default_branch":"main"}`)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/branches/main":
			io.WriteString(w, `{"commit":{"id":"sha-demo-main"}}`)
		case r.Method == http.MethodPost && r.URL.Path == repo+"/issues" && fj.fileStatus != 0:
			http.Error(w, "refused", fj.fileStatus)
		case r.Method == http.MethodPost && r.URL.Path == repo+"/issues" && fj.failNext > 0:
			fj.failNext--
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPost && r.URL.Path == repo+"/issues":
			var in struct{ Title, Body string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.issues = append(fj.issues, in.Title+"\n\n"+in.Body)
			fj.repos = append(fj.repos, parts[4]+"/"+parts[5])
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d,"html_url":"https://git.example/%s/%s/issues/%d"}`, len(fj.issues), parts[4], parts[5], len(fj.issues))
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d/comments", &n):
			fj.reads++
			out := []map[string]any{}
			for _, c := range fj.comments {
				if body, ok := strings.CutPrefix(c, fmt.Sprintf("#%d ", n)); ok {
					out = append(out, map[string]any{"body": body, "user": map[string]string{"login": "factory-agent"}})
				}
			}
			for _, body := range fj.people[n] {
				out = append(out, map[string]any{"body": body, "user": map[string]string{"login": "sebastian"}})
			}
			json.NewEncoder(w).Encode(out) // #nosec G104 -- test stub
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d/labels", &n):
			fj.reads++
			out := []map[string]string{}
			for _, l := range fj.labels[n] {
				out = append(out, map[string]string{"name": l})
			}
			json.NewEncoder(w).Encode(out) // #nosec G104 -- test stub
		case r.Method == http.MethodPut && fmtScan(r.URL.Path, repo+"/issues/%d/labels", &n):
			var in struct{ Labels []string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.labels[n] = in.Labels
			io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && fmtScan(r.URL.Path, repo+"/issues/%d/comments", &n):
			if fj.refuse[n] != 0 {
				http.Error(w, "refused", fj.refuse[n])
				return
			}
			if fj.deleted[n] {
				http.Error(w, "issue does not exist", http.StatusNotFound)
				return
			}
			if fj.forbidden[n] {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if fj.failComments > 0 {
				fj.failComments--
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var in struct{ Body string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.comments = append(fj.comments, fmt.Sprintf("#%d %s", n, in.Body))
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":1}`)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/issues" && fj.listOpen && r.URL.Query().Get("page") == "1":
			out := []map[string]any{}
			for i, issue := range fj.issues {
				title, _, _ := strings.Cut(issue, "\n\n")
				if fj.repos[i] == parts[4]+"/"+parts[5] && fj.states[int64(i+1)] != "closed" {
					out = append(out, map[string]any{"number": i + 1, "title": title, "user": map[string]string{"login": "factory-agent"}})
				}
			}
			json.NewEncoder(w).Encode(out) // #nosec G104 -- test stub
		case r.Method == http.MethodGet && r.URL.Path == repo+"/issues":
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d/dependencies", &n):
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d", &n):
			fmt.Fprintf(w, `{"state":%q}`, cmp.Or(fj.states[n], "open"))
		case r.Method == http.MethodPatch && fmtScan(r.URL.Path, repo+"/issues/%d", &n):
			if fj.refuse[n] != 0 {
				http.Error(w, "refused", fj.refuse[n])
				return
			}
			if fj.deleted[n] {
				http.Error(w, "issue does not exist", http.StatusNotFound)
				return
			}
			if fj.forbidden[n] {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if fj.failClose > 0 {
				fj.failClose--
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var in struct{ State string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			fj.states[n] = in.State
			fj.closed = append(fj.closed, n)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}, fj
}

func fmtScan(path, format string, n *int64) bool {
	c, err := fmt.Sscanf(path, format, n)
	return err == nil && c == 1 && fmt.Sprintf(format, *n) == path
}

// fakeNamespaces answers the factory/project label of each namespace and
// counts the reads.
type fakeNamespaces struct {
	mu     sync.Mutex
	labels map[string]string
	reads  int
}

func (f *fakeNamespaces) NamespaceLabel(_ context.Context, name, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if key != ProjectLabel {
		return "", fmt.Errorf("label %q, want %q", key, ProjectLabel)
	}
	return f.labels[name], nil
}

type alertRig struct {
	in    *AlertIntake
	store *fakeStore
	fj    *alertForgejo
	ns    *fakeNamespaces
	flows *fakeWorkflows
}

func newAlertRig(t *testing.T) *alertRig {
	t.Helper()
	forgejo, fj := newAlertForgejo(t)
	store := newFakeStore()
	ns := &fakeNamespaces{labels: map[string]string{"demo-staging": "demo-app", "demo-prod": "demo-app", "stray": "gone",
		"foreign": "demo-app", "legacy": "old"}}
	projects := &memProjects{m: map[string]Project{
		"demo-app": {Name: "demo-app", Repository: "demo-app/demo-app", Objects: "factory", Agents: "coder", File: true, GitToken: "git-tok", Namespaces: []string{"demo-staging", "demo-prod"},
			Process: "maintenance", Tracks: maintenanceTracks},
		// a row without a file: its project was removed from the configuration
		"old": {Name: "old", Repository: "sf/old", GitToken: "git-tok", Namespaces: []string{"legacy"}},
	}}
	flows := &fakeWorkflows{}
	in := &AlertIntake{User: "signoz", Password: "hook-pw", Namespaces: ns, Projects: projects, Store: store,
		Forgejo: forgejo, Workflows: flows, Budget: testBudget}
	return &alertRig{in: in, store: store, fj: fj, ns: ns, flows: flows}
}

func (r *alertRig) post(t *testing.T, user, password string, alerts ...map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"version": "4", "status": "firing", "receiver": "factoryd", "alerts": alerts})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhooks/signoz", bytes.NewReader(body))
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	rr := httptest.NewRecorder()
	r.in.ServeHTTP(rr, req)
	return rr
}

// sigAlert is one alert as SigNoz v0.143.0's webhook sends it (the
// Alertmanager v4 message): the rule's labels, the group-by labels and
// SigNoz's own (alertname, ruleId, ruleSource, threshold.name).
func sigAlert(status, fingerprint, namespace, startsAt, endsAt string) map[string]any {
	return map[string]any{
		"status": status,
		"labels": map[string]string{"alertname": "5xx rate above 5 %", "namespace": namespace, "project": "demo-app",
			"severity": "critical", "ruleId": "r-1", "threshold.name": "critical"},
		"annotations":  map[string]string{"value": "14.29", "summary": "5xx share of the requests over 5 minutes"},
		"startsAt":     startsAt,
		"endsAt":       endsAt,
		"generatorURL": "https://signoz.example/alerts/overview?ruleId=r-1",
		"fingerprint":  fingerprint,
	}
}

const (
	firedAt    = "2026-09-28T20:01:29Z"
	neverEnds  = "0001-01-01T00:00:00Z"
	resolvedAt = "2026-09-28T20:40:29Z"
)

// RollRow is one roll the fake recorder captured, the columns the real
// row keeps.
type RollRow struct {
	Repository, Namespace, Digest, Commit string
	ReadyAt                               time.Time
}

func getAlerts(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
