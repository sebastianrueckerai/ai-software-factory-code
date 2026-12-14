package workflow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// startRecorder is the workflow client of the intake API: it records which
// task's workflow started.
type startRecorder struct {
	factoryd.Workflows
	started []string
}

func (s *startRecorder) Start(_ context.Context, taskID string) error {
	s.started = append(s.started, taskID)
	return nil
}

// apiWorld stands the intake API's routes as main mounts them, on the world's
// store and fake Forgejo: three projects, one each of a seed project with an
// agent, a seed project with none, and a factory project not yet registered.
type apiWorld struct {
	*world
	starts *startRecorder
	mux    *http.ServeMux
}

func newAPIWorld(t *testing.T) *apiWorld {
	t.Helper()
	w := newWorld(t, func(tree *policy.Tree) {
		tree.Projects = map[string]policy.ProjectConfig{
			"code":  {Repository: "sf/code", Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, Process: "maintenance"},
			"infra": {Repository: "sf/infra", Objects: policy.ObjectsSeed, Agents: policy.AgentsNone},
			"demo":  {Repository: "demo/demo", Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder},
		}
	})
	if _, err := w.pg.EnsureProjectRows(t.Context(), []string{"code", "infra", "demo"}); err != nil {
		t.Fatal(err)
	}
	w.fj.AddRepo("sf/code", map[string]string{"README.md": "code"}).Collaborators[w.fj.BotUser] = "write"
	if _, err := w.f.EnsureLabels(t.Context(), "sf", "code", factoryd.BootLabels); err != nil {
		t.Fatal(err)
	}
	a := &apiWorld{world: w, starts: &startRecorder{}, mux: http.NewServeMux()}
	a.rerun()
	return a
}

// rerun builds the runner again on the world's config with the recording
// workflow client, and mounts its routes behind the tokens "intake" and "gw".
func (a *apiWorld) rerun() {
	a.t.Helper()
	r, err := factoryd.NewRunner(a.cfgWith(a.starts), a.pg, kubeFake{}, a.f, &factoryd.Completion{Store: a.pg, Forgejo: a.f}, a.objects, &factoryd.SupervisorModel{})
	if err != nil {
		a.t.Fatal(err)
	}
	tokens := map[factoryd.Bearer]string{factoryd.BearerIntake: "intake", factoryd.BearerGateway: "gw"}
	for _, route := range factoryd.Routes(r, a.pg, nil, &factoryd.OperatorModel{}) {
		h := route.Handler
		if token, ok := tokens[route.Bearer]; ok {
			next := h
			h = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Header.Get("Authorization") != "Bearer "+token {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, req)
			})
		}
		a.mux.Handle(route.Pattern, h)
	}
}

func (a *apiWorld) post(path, token string, body any) *httptest.ResponseRecorder {
	a.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	return rec
}

// A task filed through the API is an issue first, labelled agent and
// state/queued, then a row on the default branch's head with the asked budget
// and the reproduction command, and then its workflow: the row never exists
// without the issue that backs it.
func TestTheAPIFilesATaskIssueFirstThenItsRowThenItsWorkflow(t *testing.T) {
	a := newAPIWorld(t)
	head := a.fj.Commit("sf/code", "main", "the head", map[string]string{"x.go": "package x"})
	rec := a.post("/tasks", "intake", map[string]any{"objective": "Fix the cache\n\nIt drops entries.",
		"repository": "sf/code", "budget_eur": 3, "repro_command": " go test ./x -run TestX "})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /tasks = %d %s, want 201", rec.Code, rec.Body)
	}
	var out struct {
		ID    string `json:"id"`
		Issue int64  `json:"issue"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.ID == "" {
		t.Fatalf("the response %s names no task (%v)", rec.Body, err)
	}
	task, ok, err := a.pg.Task(t.Context(), out.ID)
	if err != nil || !ok {
		t.Fatalf("the task %s has no row (%v)", out.ID, err)
	}
	issue := a.fj.Issue("sf/code", task.IssueNumber)
	if issue == nil {
		t.Fatalf("the row names issue #%d, which does not exist", task.IssueNumber)
	}
	if !slices.Contains(issue.Labels, "agent") || !slices.Contains(issue.Labels, "state/queued") {
		t.Errorf("the issue's labels are %v, want agent and state/queued", issue.Labels)
	}
	if task.SHA != head || task.BudgetEUR != 3 || task.ReproCommand != "go test ./x -run TestX" {
		t.Errorf("the row is sha %q budget %v repro %q, want the head %q, 3 and the trimmed command", task.SHA, task.BudgetEUR, task.ReproCommand, head)
	}
	if factoryd.ReproCommand(issue.Body) != "go test ./x -run TestX" {
		t.Errorf("the issue body %q carries no reproduction command", issue.Body)
	}
	if !slices.Equal(a.starts.started, []string{out.ID}) {
		t.Errorf("workflows started %v, want only %s", a.starts.started, out.ID)
	}
}

// A task the API cannot back with an issue leaves no row and starts no
// workflow.
func TestTheAPIWritesNoRowWhenTheIssueCannotBeFiled(t *testing.T) {
	a := newAPIWorld(t)
	a.fj.Commit("sf/code", "main", "the head", map[string]string{"x.go": "package x"})
	a.fj.Fail("POST /api/v1/repos/sf/code/issues", http.StatusInternalServerError, "down")
	rec := a.post("/tasks", "intake", map[string]any{"objective": "Add X", "repository": "sf/code"})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /tasks with Forgejo down = %d, want 500", rec.Code)
	}
	if n := mustQuery[int](t, a.pg, `SELECT count(*) FROM tasks`, func(err any) error { e, _ := err.(error); return e }); n != 0 || len(a.starts.started) != 0 {
		t.Fatalf("%d rows and workflows %v after the failed issue, want none", n, a.starts.started)
	}
}

// The API refuses with 422 a repository no project serves, one whose project
// is not registered yet, and one whose project takes no agent work, and the
// refusal touches neither Forgejo nor the store.
func TestTheAPIRefusesARepositoryWhereNoAgentWorks(t *testing.T) {
	a := newAPIWorld(t)
	before := len(a.fj.Calls("POST"))
	for repo, want := range map[string]string{
		"sf/infra":     "project infra takes no agent tasks (agents: none in projects/infra.yaml): file an issue for a human",
		"sf/elsewhere": "no active project has the repository sf/elsewhere",
		"demo/demo":    "no active project has the repository demo/demo",
	} {
		rec := a.post("/tasks", "intake", map[string]any{"objective": "Rotate the key", "repository": repo})
		if rec.Code != http.StatusUnprocessableEntity || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %q, want 422 %q", repo, rec.Code, rec.Body, want)
		}
	}
	if calls := a.fj.Calls("POST")[before:]; len(calls) != 0 {
		t.Errorf("a refused task reached Forgejo: %v", calls)
	}
}

// Every route of the factory's API answers 401 without its token, and an
// intake route refuses the gateway's token and a gateway route the intake's.
// Only a project's reads of its alerts and its release go without one: they
// check the project's own read token.
func TestEveryRouteRefusesARequestWithoutItsToken(t *testing.T) {
	a := newAPIWorld(t)
	r, err := factoryd.NewRunner(a.cfgWith(a.starts), a.pg, kubeFake{}, a.f, &factoryd.Completion{Store: a.pg, Forgejo: a.f}, a.objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	other := map[factoryd.Bearer]string{factoryd.BearerIntake: "gw", factoryd.BearerGateway: "intake"}
	var open []string
	for _, route := range factoryd.Routes(r, a.pg, nil, &factoryd.OperatorModel{}) {
		if route.Bearer == factoryd.BearerNone {
			open = append(open, route.Pattern)
			continue
		}
		method, path, _ := strings.Cut(route.Pattern, " ")
		path = strings.NewReplacer("{id}", "t1", "{session}", "s-000000000000", "{name}", "code").Replace(path)
		for _, token := range []string{"", other[route.Bearer]} {
			req := httptest.NewRequest(method, path, strings.NewReader("{}"))
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			rec := httptest.NewRecorder()
			a.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with token %q = %d, want 401", route.Pattern, token, rec.Code)
			}
		}
	}
	slices.Sort(open)
	if want := []string{"GET /projects/{name}/alerts", "GET /projects/{name}/release"}; !slices.Equal(open, want) {
		t.Fatalf("the routes without a bearer token are %v, want only %v", open, want)
	}
}
