package freeze_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// pgStore is a PGStore on this package's database, every table the tests
// write emptied and the freeze cursor back at 0.
func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "freeze"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	exec(t, s, `TRUNCATE tasks, cases, case_steps, case_signals, events, intake_events, ledger, alerts, policy_versions,
		policy_activations, chat_tokens, chat_messages, chat_conversations, holds, cap_resets, task_deps RESTART IDENTITY CASCADE`)
	exec(t, s, `UPDATE freeze_cursor SET cursor = 0`)
	return s
}

// exec runs a statement on s's database.
func exec(t *testing.T, s *factoryd.PGStore, query string, args ...any) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// newForge is the fake Forgejo with repositories repos, and the factory's
// client of it as its bot.
func newForge(t *testing.T, repos ...string) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	f := forgetest.New(t)
	c := client(f.URL, f)
	for _, r := range repos {
		f.AddRepo(r, nil)
		f.Grant(r, f.BotUser, "write")
		owner, name, _ := strings.Cut(r, "/")
		if _, err := c.EnsureLabels(context.Background(), owner, name, factoryd.ProjectIssueLabels(policy.Tracks{})); err != nil {
			t.Fatal(err)
		}
	}
	return f, c
}

func client(url string, f *forgetest.Forgejo) *forge.Forgejo {
	return &forge.Forgejo{BaseURL: url, PublicURL: "https://git.example", BotUser: f.BotUser, BotPassword: f.BotPassword}
}

// faulty stands in front of f: a request that fault answers true for gets
// status with a Forgejo error body, every other one reaches f. The client
// it returns talks to it.
type faulty struct {
	mu    sync.Mutex
	fault func(r *http.Request) bool
	code  int
}

func withFaults(t *testing.T, f *forgetest.Forgejo) (*faulty, *forge.Forgejo) {
	t.Helper()
	target, err := url.Parse(f.URL)
	if err != nil {
		t.Fatal(err)
	}
	fl := &faulty{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl.mu.Lock()
		fault, code := fl.fault, fl.code
		fl.mu.Unlock()
		if fault != nil && fault(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, `{"message":"injected fault"}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return fl, client(srv.URL, f)
}

// set makes the requests fault matches fail with code; nil fault lets all through.
func (fl *faulty) set(code int, fault func(r *http.Request) bool) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	fl.code, fl.fault = code, fault
}

// on matches requests of method whose path ends in suffix.
func on(method, suffix string) func(r *http.Request) bool {
	return func(r *http.Request) bool {
		return r.Method == method && len(r.URL.Path) >= len(suffix) && r.URL.Path[len(r.URL.Path)-len(suffix):] == suffix
	}
}

// any matches every request.
func anyRequest(*http.Request) bool { return true }

// ask is the question card id asks now: its newest ask row's.
func ask(t *testing.T, s *factoryd.PGStore, id string) factoryd.HumanQuestion {
	t.Helper()
	anchors, err := s.AskAnchors(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range slices.Backward(anchors) {
		if a.Shaped != nil {
			return *a.Shaped
		}
	}
	t.Fatalf("card %s asks nothing: %+v", id, anchors)
	return factoryd.HumanQuestion{}
}

// events are card id's rows of kind, oldest first.
func events(t *testing.T, s *factoryd.PGStore, id, kind string) []kernel.Event {
	t.Helper()
	evs, err := s.TaskEventsOfKind(context.Background(), id, kind, 1000)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(evs)
	return evs
}

// intake are card id's intake rows of kind, their bodies in order.
func intake(t *testing.T, s *factoryd.PGStore, id, kind string) []string {
	t.Helper()
	rows, err := s.IntakeEvents(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		if r.Kind == kind {
			out = append(out, r.Body)
		}
	}
	return out
}

// comments are the bodies of issue n's comments on f's repository repo.
func comments(f *forgetest.Forgejo, repo string, n int64) []string {
	is := f.Issue(repo, n)
	var out []string
	f.Edit(func() {
		if is != nil {
			for _, c := range is.Comments {
				out = append(out, c.Body)
			}
		}
	})
	return out
}

// state is issue n's state on f's repository repo: open or closed.
func state(f *forgetest.Forgejo, repo string, n int64) string {
	is := f.Issue(repo, n)
	var st string
	f.Edit(func() {
		if is != nil {
			st = is.State
		}
	})
	return st
}

// task reads card id, failing when it is missing.
func task(t *testing.T, s *factoryd.PGStore, id string) kernel.Task {
	t.Helper()
	got, ok, err := s.Task(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("task %s: ok %v, %v", id, ok, err)
	}
	return got
}

// create stores tasks.
func create(t *testing.T, s *factoryd.PGStore, tasks ...kernel.Task) {
	t.Helper()
	for _, tk := range tasks {
		if err := s.CreateTask(context.Background(), tk); err != nil {
			t.Fatalf("CreateTask %s: %v", tk.ID, err)
		}
	}
}

// timeline is a Timeline on s with a fake object store.
func timeline(t *testing.T, s *factoryd.PGStore) *factoryd.Timeline {
	o := objectstest.New(t)
	return &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, Store: s, Events: s}
}

// projects makes a policy version naming each project of names on sf/<name> the
// one in force.
func projects(t *testing.T, s *factoryd.PGStore, names ...string) policy.Version {
	t.Helper()
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{}}
	for _, n := range names {
		tree.Projects[n] = policy.ProjectConfig{Repository: "sf/" + n}
	}
	v, _, err := s.RecordPolicy(context.Background(), "projects-"+strings.Join(names, "-"), tree)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// record stores event e.
func record(t *testing.T, s *factoryd.PGStore, e kernel.Event) {
	t.Helper()
	if _, err := s.Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

// waiting are the cards waiting on a human.
func waiting(t *testing.T, s *factoryd.PGStore) []kernel.Task {
	t.Helper()
	open, err := s.ListTasksByStatus(context.Background(), "waiting-human")
	if err != nil {
		t.Fatal(err)
	}
	return open
}

// issues is how many issues f's repository repo holds.
func issues(f *forgetest.Forgejo, repo string) int {
	r := f.Repo(repo)
	n := 0
	f.Edit(func() { n = len(r.Issues) })
	return n
}
