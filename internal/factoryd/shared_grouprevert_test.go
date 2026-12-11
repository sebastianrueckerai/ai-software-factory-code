package factoryd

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
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// groupForgejo plays a group revert's calls on sf/repo and the bot's fork
// factory-agent/repo: main's head h1, the fork's branches, the open pull
// requests and the issues and pull requests it creates; and a card's end:
// the comments, the issues closed and opened again, every pull request
// unmerged.
type groupForgejo struct {
	mu           sync.Mutex
	branches     map[string]string // the fork's branches: name → head
	open         []map[string]any
	issues       []string // "title\n\nbody" of each issue created
	pulls        []string // "head title\n\nbody" of each pull request created
	noIssue      bool     // POST /issues answers 500
	closed       []int64  // the pull requests closed
	comments     []string // "#n body" of each comment
	issuesClosed []int64
	reopened     []int64
	refuseReopen bool // PATCH /issues/{n} to open answers 403
}

// commentsOn are the bodies of the comments on issue n.
func (f *groupForgejo) commentsOn(n int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.comments {
		if body, ok := strings.CutPrefix(c, fmt.Sprintf("#%d ", n)); ok {
			out = append(out, body)
		}
	}
	return out
}

func (f *groupForgejo) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(firstPage(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body struct {
			Head, Title, Body, State string
			NewBranch                string `json:"new_branch_name"`
			OldBranch                string `json:"old_branch_name"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/api/v1/repos/factory-agent/repo":
			io.WriteString(w, `{"fork":true,"private":true,"has_actions":false,"parent":{"full_name":"sf/repo"}}`)
		case r.Method == "GET" && p == "/api/v1/repos/sf/repo/commits/rv1/status":
			io.WriteString(w, `{"state":"failure","statuses":[]}`)
		case r.Method == "GET" && p == "/api/v1/repos/sf/repo/branches/main":
			io.WriteString(w, `{"commit":{"id":"h1"}}`)
		case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/repos/factory-agent/repo/branches/"):
			head, ok := f.branches[strings.TrimPrefix(p, "/api/v1/repos/factory-agent/repo/branches/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"commit":{"id":%q}}`, head)
		case r.Method == "GET" && p == "/api/v1/repos/sf/repo/pulls":
			json.NewEncoder(w).Encode(f.open)
		case r.Method == "POST" && p == "/api/v1/repos/sf/repo/pulls":
			f.pulls = append(f.pulls, body.Head+" "+body.Title+"\n\n"+body.Body)
			owner, ref, _ := strings.Cut(body.Head, ":")
			pr := map[string]any{"number": 71, "head": map[string]any{"ref": ref, "repo": map[string]any{"full_name": owner + "/repo"}}}
			f.open = append(f.open, pr)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(pr)
		case r.Method == "POST" && p == "/api/v1/repos/sf/repo/issues" && f.noIssue:
			http.Error(w, "forgejo down", http.StatusInternalServerError)
		case r.Method == "POST" && p == "/api/v1/repos/sf/repo/issues":
			f.issues = append(f.issues, body.Title+"\n\n"+body.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d}`, 20+len(f.issues))
		case r.Method == "PUT" && strings.HasSuffix(p, "/labels"):
			io.WriteString(w, `[]`)
		case r.Method == "PATCH" && strings.HasPrefix(p, "/api/v1/repos/sf/repo/pulls/"):
			var n int64
			fmt.Sscanf(strings.TrimPrefix(p, "/api/v1/repos/sf/repo/pulls/"), "%d", &n)
			f.closed = append(f.closed, n)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/repos/sf/repo/pulls/"):
			var n int64
			fmt.Sscanf(strings.TrimPrefix(p, "/api/v1/repos/sf/repo/pulls/"), "%d", &n)
			state := "open"
			if slices.Contains(f.closed, n) {
				state = "closed"
			}
			fmt.Fprintf(w, `{"number":%d,"state":%q,"merged":false}`, n, state)
		case r.Method == "GET" && p == "/api/v1/users/factory-agent/tokens",
			r.Method == "GET" && strings.HasSuffix(p, "/labels"),
			r.Method == "GET" && strings.HasSuffix(p, "/dependencies"):
			io.WriteString(w, `[]`)
		case strings.HasPrefix(p, "/api/v1/repos/sf/repo/issues/") && strings.HasSuffix(p, "/comments"):
			var n int64
			fmt.Sscanf(strings.TrimPrefix(p, "/api/v1/repos/sf/repo/issues/"), "%d", &n)
			if r.Method == "GET" {
				list := []map[string]any{}
				for _, c := range f.comments {
					if b, ok := strings.CutPrefix(c, fmt.Sprintf("#%d ", n)); ok {
						list = append(list, map[string]any{"body": b, "user": map[string]string{"login": "factory-agent"}})
					}
				}
				json.NewEncoder(w).Encode(list)
				return
			}
			f.comments = append(f.comments, fmt.Sprintf("#%d %s", n, body.Body))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d}`, 800+len(f.comments))
		case strings.HasPrefix(p, "/api/v1/repos/sf/repo/issues/"):
			var n int64
			fmt.Sscanf(strings.TrimPrefix(p, "/api/v1/repos/sf/repo/issues/"), "%d", &n)
			if r.Method == "GET" {
				state := "open"
				if slices.Contains(f.issuesClosed, n) && !slices.Contains(f.reopened, n) {
					state = "closed"
				}
				fmt.Fprintf(w, `{"state":%q}`, state)
				return
			}
			if body.State == "open" && f.refuseReopen {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if body.State == "open" {
				f.reopened = append(f.reopened, n)
			} else {
				f.issuesClosed = append(f.issuesClosed, n)
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		case r.Method == "POST" && p == "/api/v1/repos/factory-agent/repo/branches":
			if f.branches == nil {
				f.branches = map[string]string{}
			}
			f.branches[body.NewBranch] = f.branches[body.OldBranch]
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/repos/factory-agent/repo/branches/"):
			delete(f.branches, strings.TrimPrefix(p, "/api/v1/repos/factory-agent/repo/branches/"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/git/commits/"):
			io.WriteString(w, `{"commit":{"committer":{"email":"factory-agent@factory.local"}},"parents":[]}`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, p)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// groupRevertRig is plan p (issue 10) on sf/repo with its merged cards c1
// (issue 14, merge m1) and c2 (issue 15, merge m2), and groupRevertBranch
// swapped for a stub that records each call, with whether p's pause stood
// at it, and orders the merges newest first as git would, m2 being the
// newer; answer is the stub's answer.
type groupRevertRig struct {
	r      *Runner
	store  *fakeStore
	fj     *groupForgejo
	wf     *fakeWorkflows
	plan   Task
	cards  []Task
	calls  []string
	answer func() (string, error)
}

func newGroupRevertRig(t *testing.T) *groupRevertRig {
	t.Helper()
	g := &groupRevertRig{fj: &groupForgejo{}, wf: &fakeWorkflows{}, answer: func() (string, error) { return "", nil }}
	g.plan = Task{ID: "p", Kind: "agent", Track: policy.TrackPlan, Source: "webhook", Repository: "sf/repo", IssueNumber: 10, Status: "running",
		PlanName: "link API"}
	g.r, _, g.store = newTestRunner(t, g.plan, newFakeKube(), &fakeObjectStore{})
	g.r.forgejo = &Forgejo{BaseURL: g.fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	g.r.cfg.Workflows = g.wf
	for _, c := range []Task{{ID: "c1", IssueNumber: 14, MergeCommit: "m1"}, {ID: "c2", IssueNumber: 15, MergeCommit: "m2"}} {
		c.Kind, c.Track, c.Source, c.Parent, c.Repository, c.Status = "agent", policy.TrackDirect, SourcePlan, "p", "sf/repo", "done"
		if err := g.store.CreateTask(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		g.cards = append(g.cards, c)
	}
	saved := groupRevertBranch
	t.Cleanup(func() { groupRevertBranch = saved })
	groupRevertBranch = func(ctx context.Context, f *Forgejo, repo Repo, shas []string, salvage string, salvageExists bool, branch string) (string, error) {
		pause, paused := g.store.pauses["sf/repo"]
		g.calls = append(g.calls, fmt.Sprintf("%s %q %s %t %s, paused for %s: %t", repo, shas, salvage, salvageExists, branch, pause.RevertTask, paused && pause.Plan == "p"))
		slices.Reverse(shas)
		return g.answer()
	}
	return g
}

func (g *groupRevertRig) revert(t *testing.T) (string, error) {
	t.Helper()
	return g.r.RevertGroup(context.Background(), g.plan, g.cards, "asked by sebastian: the api is wrong")
}

// groupSteps are plan p's steps named step, without their time.
func groupSteps(t *testing.T, r *Runner, step string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range stepsNamed(t, r, "p", step) {
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "time")
		out = append(out, m)
	}
	return out
}

// revertEndRig is newGroupRevertRig with plan p done, its replan waiting
// with off_main, and its pause on the plain revert card t-rv (issue 20,
// pull request 70 of factory/t-rv, head rv1, on main's head h1), which
// takes c1 and c2 off main; w1 waits at the head of sf/repo's merge queue.
// A card's end reaches fj, its completion's too.
func revertEndRig(t *testing.T) *groupRevertRig {
	t.Helper()
	g := newGroupRevertRig(t)
	g.r.completion.Forgejo = g.r.forgejo
	ctx := context.Background()
	p := g.store.tasks["p"]
	p.Status = "done"
	g.store.tasks["p"] = p
	if err := g.r.timeline.Append(ctx, "p", stepReplan, map[string]any{"origin": ReplanPerson, "by": "sebastian", "comment": "the api is wrong", "revision": 1, "off_main": true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Task{
		{ID: "t-rv", Source: SourceRevert, IssueNumber: 20, PRNumber: 70, SHA: "h1", Status: "in-review"},
		{ID: "w1", Source: "webhook", IssueNumber: 30, PRNumber: 75, SHA: "h1", Status: "in-review"},
	} {
		c.Kind, c.Track, c.Repository = "agent", policy.TrackDirect, "sf/repo"
		if err := g.store.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	w1 := g.store.tasks["w1"]
	w1.Gate = GateMergeQueue
	g.store.tasks["w1"] = w1
	g.store.queue = append(g.store.queue, queueEntry{project: "sf/repo", task: "w1", at: time.Now()})
	g.store.pauses = map[string]QueuePause{"sf/repo": {Project: "sf/repo", Since: time.Now().Add(-time.Hour), Plan: "p", Reverts: []string{"c1", "c2"}, RevertTask: "t-rv"}}
	g.fj.branches = map[string]string{"factory/t-rv": "rv1"}
	return g
}

// landed sets t-rv's merge commit, as the merge records it.
func (g *groupRevertRig) landed() {
	rv := g.store.tasks["t-rv"]
	rv.MergeCommit = "rv-merge"
	g.store.tasks["t-rv"] = rv
}

// finishedAgo is a finish stamp d before now.
func finishedAgo(d time.Duration) *time.Time {
	at := time.Now().Add(-d)
	return &at
}
