package acceptance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// stubForgejo is demo-app's repository as Forgejo answers it: issues filed
// and labelled, comments posted, the task branch and its pull request. The
// card's workflow reads its state through the same server the intake filed
// on, so no step of the chain is stubbed away.
type stubForgejo struct {
	mu       sync.Mutex
	base     string // the httptest server's URL; set by server
	num      int64
	labels   map[int64][]string
	comments int64
}

func (f *stubForgejo) baseURL() string { return f.base }

func (f *stubForgejo) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		repo := "/api/v1/repos/demo-app/demo-app"
		fork := "/api/v1/repos/factory-agent/demo-app"
		var n int64
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repo:
			io.WriteString(w, `{"default_branch":"main"}`)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/branches/main":
			io.WriteString(w, `{"commit":{"id":"sha-demo-main"}}`)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/issues":
			io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && r.URL.Path == repo+"/issues":
			f.num++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d,"html_url":"https://git.example/demo-app/demo-app/issues/%d"}`, f.num, f.num)
		case r.Method == http.MethodPut && fmtScan(r.URL.Path, repo+"/issues/%d/labels", &n):
			var in struct{ Labels []string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.labels[n] = in.Labels
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d/labels", &n):
			out := []map[string]string{}
			for _, l := range f.labels[n] {
				out = append(out, map[string]string{"name": l})
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				t.Errorf("labels answer: %v", err)
			}
		case r.Method == http.MethodPost && fmtScan(r.URL.Path, repo+"/issues/%d/comments", &n):
			f.comments++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d}`, f.comments)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d/comments", &n):
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d", &n):
			io.WriteString(w, `{"state":"open"}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, fork+"/branches/"):
			io.WriteString(w, `{"commit":{"id":"c-branch"}}`)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/pulls":
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repo+"/pulls/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/users/factory-agent/tokens"):
			io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	}))
	f.base = srv.URL
	return srv
}

func fmtScan(path, format string, n *int64) bool {
	c, err := fmt.Sscanf(path, format, n)
	return err == nil && c == 1 && fmt.Sprintf(format, *n) == path
}

// stubObjects is the timeline's object store in memory.
type stubObjects struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (o *stubObjects) Put(_ context.Context, key string, body []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.data == nil {
		o.data = map[string][]byte{}
	}
	o.data[key] = slices.Clone(body)
	return nil
}

func (o *stubObjects) Get(_ context.Context, key string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.data[key]), nil
}

func (o *stubObjects) Delete(_ context.Context, key string) error {
	return nil
}

// stubComment is one posted comment, the bot its author.
type stubComment struct {
	id   int64
	body string
}
