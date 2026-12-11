package factoryd

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// routineTree is the policy package's fixture tree: the code project's
// weekly bump (Mondays 06:00) and audit (every 20 merges), and
// policy.yaml's template pass (hourly and on each configuration version)
// for linkshort, the one project with a template, in Europe/Berlin.
func routineTree(t *testing.T) policy.Tree {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// withRoutines is tree with project's own routines replaced by rs.
func withRoutines(tree policy.Tree, project string, rs ...policy.Routine) policy.Tree {
	tree.Projects = maps.Clone(tree.Projects)
	p := tree.Projects[project]
	p.Routines = rs
	tree.Projects[project] = p
	return tree
}

// codeIssues is the code repository's issue API as a routine's card uses
// it: the open issues, a new issue (numbered from 71), its labels.
type codeIssues struct {
	mu     sync.Mutex
	issues []string // "title\n\nbody", the first numbered 71
	closed []int64
	// closeFails answers an issue's close 500
	closeFails bool
	labels     map[int64][]string
	// older are open issues the bot filed before, by number: their titles
	older map[int64]string
	// holdOne, when set, parks the next issue POST until the test closes
	// it; parked says it has parked: the go race test's slow hand.
	holdOne chan struct{}
	parked  chan struct{}
	// deps are the issues each issue depends on, by number
	deps map[int64][]int64
}

func (c *codeIssues) srv(t *testing.T) *Forgejo {
	t.Helper()
	srv := httptest.NewServer(c.handler(t))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
}

// handler serves the issue API.
func (c *codeIssues) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/sf/ai-software-factory-code/")
		switch {
		case r.Method == http.MethodGet && path == "issues":
			open := []map[string]any{}
			for n, title := range c.older {
				if r.URL.Query().Get("page") == "1" {
					open = append(open, map[string]any{"number": n, "title": title, "user": map[string]string{"login": "factory-agent"}})
				}
			}
			for i, is := range c.issues {
				if n := int64(71 + i); r.URL.Query().Get("page") == "1" && !slices.Contains(c.closed, n) {
					title, _, _ := strings.Cut(is, "\n\n")
					open = append(open, map[string]any{"number": n, "title": title, "user": map[string]string{"login": "factory-agent"}})
				}
			}
			json.NewEncoder(w).Encode(open) // #nosec G104 -- test stub
		case r.Method == http.MethodPost && path == "issues":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			if c.holdOne != nil {
				hold, parked := c.holdOne, c.parked
				c.holdOne = nil
				c.mu.Unlock()
				close(parked)
				<-hold
				c.mu.Lock()
			}
			c.issues = append(c.issues, in["title"]+"\n\n"+in["body"])
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"number": 70 + len(c.issues)}) // #nosec G104 -- test stub
		case r.Method == http.MethodPatch && strings.HasPrefix(path, "issues/"):
			if c.closeFails {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			n, _ := strconv.ParseInt(strings.TrimPrefix(path, "issues/"), 10, 64)
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in); in["body"] != "" {
				c.issues[n-71] = in["title"] + "\n\n" + in["body"]
				w.WriteHeader(http.StatusCreated)
			} else {
				c.closed = append(c.closed, n)
			}
			json.NewEncoder(w).Encode(map[string]any{}) // #nosec G104 -- test stub
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/labels"):
			n, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "issues/"), "/labels"), 10, 64)
			labels := []map[string]string{}
			for _, l := range c.labels[n] {
				labels = append(labels, map[string]string{"name": l})
			}
			json.NewEncoder(w).Encode(labels) // #nosec G104 -- test stub
		case r.Method == http.MethodPut && strings.HasSuffix(path, "/labels"):
			var in struct{ Labels []string }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			n, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "issues/"), "/labels"), 10, 64)
			c.labels[n] = in.Labels
			json.NewEncoder(w).Encode([]any{}) // #nosec G104 -- test stub
		case strings.HasSuffix(path, "/dependencies"):
			n, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "issues/"), "/dependencies"), 10, 64)
			if r.Method == http.MethodGet {
				list := []map[string]any{}
				for _, d := range c.deps[n] {
					if r.URL.Query().Get("page") == "1" {
						list = append(list, map[string]any{"number": d, "state": "open"})
					}
				}
				json.NewEncoder(w).Encode(list) // #nosec G104 -- test stub
				return
			}
			var in struct{ Index int64 }
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			if c.deps == nil {
				c.deps = map[int64][]int64{}
			}
			c.deps[n] = slices.DeleteFunc(c.deps[n], func(d int64) bool { return d == in.Index })
			if r.Method == http.MethodPost {
				c.deps[n] = append(c.deps[n], in.Index)
				w.WriteHeader(http.StatusCreated)
			}
			json.NewEncoder(w).Encode(map[string]any{}) // #nosec G104 -- test stub
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

// codeProject is the fixture tree's code project, which holds the weekly
// bump and the audit.
const codeProject = "ai-software-factory-code"

// routineRunner is a runner over tree with an empty store, the code
// project in the maintenance process, the code repository's issues, a
// recorder of the workflows it starts and of the events it records.
func routineRunner(t *testing.T, tree policy.Tree) (*Runner, *fakeStore, *codeIssues, *fakeWorkflows) {
	t.Helper()
	issues := &codeIssues{labels: map[int64][]string{}}
	store, wf := newFakeStore(), &fakeWorkflows{}
	store.projects = []Project{{Name: codeProject, Repository: "sf/ai-software-factory-code", File: true, Objects: policy.ObjectsSeed,
		Process: "maintenance", Tracks: maintenanceTracks}}
	v := policy.Version{Tree: tree}
	r := assemble(&runnerBase{store: store, forgejo: issues.srv(t), timeline: &Timeline{Objects: &fakeObjectStore{}, Events: &fakeEventRecorder{}, Store: store},
		cfg: RunnerConfig{Policy: func() policy.Version { return v }, Workflows: wf}, Routines: store})
	return r, store, issues, wf
}

// fakePoke is one poke the Poker writes: m for logins on repository.
type fakePoke struct {
	repository string
	logins     []string
	m          ChatMessage
}

// routinePokes are the pokes the Poker writes for the routine_ran events
// r recorded, as Poker.Pass does: their detail read back as the events
// table gives it, to the project's notify list, else its approvers.
func routinePokes(t *testing.T, r *Runner, store *fakeStore) []fakePoke {
	t.Helper()
	var out []fakePoke
	for _, e := range recordedEvents(r, EventRoutineRan) {
		b, err := json.Marshal(e.Detail)
		if err != nil {
			t.Fatal(err)
		}
		e.Detail = nil
		if err := json.Unmarshal(b, &e.Detail); err != nil {
			t.Fatal(err)
		}
		if m, ok := PokeOf(e, store.tasks[e.TaskID], Task{}); ok {
			out = append(out, fakePoke{repository: e.Repository, logins: pokeTo(r.cfg.Policy().Tree, e.Repository), m: m})
		}
	}
	return out
}

// recordedEvents are the events of kind r recorded, oldest first.
func recordedEvents(r *Runner, kind string) []Event {
	rec := r.timeline.Events.(*fakeEventRecorder)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rows := rec.rows
	if kind == EventQuestionAsked {
		rows = r.store.(*fakeStore).events // a human card's ask lands with its row, in the store
	}
	var out []Event
	for _, e := range rows {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// onlyTask is the store's one task.
func onlyTask(t *testing.T, store *fakeStore) Task {
	t.Helper()
	if len(store.tasks) != 1 {
		t.Fatalf("tasks %+v, want one", store.tasks)
	}
	for _, card := range store.tasks {
		return card
	}
	return Task{}
}
