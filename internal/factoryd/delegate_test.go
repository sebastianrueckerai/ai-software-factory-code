package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The delegate hand-over files the child on the direct track on the cheap rung,
// a small card of source delegate with the caller as its parent and its
// dependency, before the child's workflow starts; a caller that is not
// running is refused.
func TestDelegationFilesAChildWithADependency(t *testing.T) {
	rf := &rollForgejo{}
	fj, _ := rf.srv(t)
	store := newFakeStore()
	store.projects = []Project{seedProject("sf/ai-software-factory-code")}
	parent := Task{ID: "t-parent", Status: "running", Repository: "sf/ai-software-factory-code", IssueNumber: 41, Author: "sebastian", Priority: 2, Track: "direct"}
	if err := store.CreateTask(context.Background(), parent); err != nil {
		t.Fatal(err)
	}
	wf := &fakeWorkflows{}
	h := DelegationHandler(DelegationDeps{Store: store, Forgejo: fj, Workflows: wf, Timeline: nil, Tries: &BriefTally{},
		Budget: func() policy.Budget {
			return policy.Budget{TaskDefaultEUR: 5, TaskMaxEUR: 15, DayEUR: 20, MonthEUR: 50}
		}})
	post := func(body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h(rr, httptest.NewRequest(http.MethodPost, "/internal/delegations", strings.NewReader(body)))
		return rr
	}
	rr := post(`{"task_id":"t-parent","title":"Add the index","why":"The board reads cards by priority, and the scan is slow.","summary":"It adds an index on the priority column. A test reads cards by priority.","brief":"In store.go add an index on tasks.rung; a test reads it.","acceptance":["TestX passes"," TestY passes "]}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var res struct {
		Issue  int64  `json:"issue"`
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &res); err != nil || res.TaskID == "" || res.Issue == 0 {
		t.Fatalf("answer %s: %v", rr.Body, err)
	}
	child := store.tasks[res.TaskID]
	if child.Source != SourceDelegate || child.Parent != "t-parent" || child.Rung != RungCheap || child.Size != "small" || child.Track != policy.TrackDirect ||
		child.Status != "queued" || child.BudgetEUR != 4 || child.Priority != 2 || child.IssueNumber != res.Issue ||
		child.Why != "The board reads cards by priority, and the scan is slow." || child.Summary != "It adds an index on the priority column. A test reads cards by priority." || child.BriefUnchecked {
		t.Fatalf("child = %+v", child)
	}
	if !strings.HasPrefix(child.Objective, "Add the index\n\nDelegated by card #41 (t-parent)") || !strings.HasSuffix(child.Objective, "\n\n```card\nsize: small\nrung: cheap\nrung_reason: delegated routine work\n```") {
		t.Fatalf("objective = %q", child.Objective)
	}
	if !strings.Contains(child.Objective, "a test reads it.\n\nAcceptance:\n- TestX passes\n- TestY passes\n\n```card\nsize: small\nrung: cheap\nrung_reason: delegated routine work\n```") {
		t.Fatalf("objective = %q, want the brief ending in its acceptance list", child.Objective)
	}
	if !slices.Equal(store.deps[res.TaskID], []string{"t-parent"}) {
		t.Fatalf("deps = %v, want the parent", store.deps[res.TaskID])
	}
	if len(wf.started) != 1 || wf.started[0] != res.TaskID {
		t.Fatalf("workflows started %v, want the child's", wf.started)
	}
	if want := fmt.Sprintf("%d on 41", res.Issue); !slices.Equal(rf.deps, []string{want}) {
		t.Fatalf("issue dependencies = %v, want %q", rf.deps, want)
	}
	if rr := post(`{"task_id":"t-parent","title":"","brief":"x","acceptance":["a"]}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("empty title: %d", rr.Code)
	}
	ten := `"acceptance":["a1","a2","a3","a4","a5","a6","a7","a8","a9","a10"]`
	if rr := post(`{"task_id":"t-parent","title":"Add it","why":"The board reads cards by priority, and the scan is slow.","summary":"It adds an index on the priority column. A test reads cards by priority.","brief":"Do y.\n\nAcceptance:\n- own1\n- own2",` + ten + `}`); rr.Code != http.StatusCreated {
		t.Fatalf("ten items beside a brief with a section of its own: %d %s", rr.Code, rr.Body)
	}
	if body := store.tasks[lastTaskID(t, store, "t-parent")].Objective; strings.Contains(body, "own1") || !strings.Contains(body, "Do y.\n\nAcceptance:\n- a1\n") {
		t.Fatalf("objective = %q, want the brief's own section replaced by the list", body)
	}
	if rr := post(`{"task_id":"t-parent","title":"Add it","brief":"y","acceptance":["a1","a2","a3","a4","a5","a6","a7","a8","a9","a10","a11"]}`); rr.Code != http.StatusBadRequest ||
		strings.TrimSpace(rr.Body.String()) != "delegate: the acceptance list holds 11 items, at most 10: keep the 10 checks that show the work is done" {
		t.Fatalf("eleven items: %d %q", rr.Code, rr.Body)
	}
	for _, none := range []string{`"acceptance":[]`, `"acceptance":[" "]`, `"x":0`} {
		rr := post(`{"task_id":"t-parent","title":"Add it","brief":"y",` + none + `}`)
		if want := "delegate: the acceptance list is empty: add one item for each test or check that shows the work is done"; rr.Code != http.StatusBadRequest || strings.TrimSpace(rr.Body.String()) != want {
			t.Fatalf("acceptance %s: %d %q, want 400 %q", none, rr.Code, rr.Body, want)
		}
	}
	store.tasks["t-parent"] = Task{ID: "t-parent", Status: "done", Repository: "sf/ai-software-factory-code"}
	if rr := post(`{"task_id":"t-parent","title":"x","brief":"y","acceptance":["a"]}`); rr.Code != http.StatusConflict {
		t.Fatalf("a done parent: %d", rr.Code)
	}
}

// The delegated card's title and brief are the agent's: its issue carries
// them as an escalation does, no mention and no link off the allowlist
// live.
func TestDelegationNeutralisesTheAgentsText(t *testing.T) {
	rf := &rollForgejo{}
	fj, _ := rf.srv(t)
	fj.PublicURL = "https://git.example"
	store := newFakeStore()
	store.projects = []Project{seedProject("sf/ai-software-factory-code")}
	if err := store.CreateTask(context.Background(), Task{ID: "t-parent", Status: "running", Repository: "sf/ai-software-factory-code", IssueNumber: 41, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	h := DelegationHandler(DelegationDeps{Store: store, Forgejo: fj, Workflows: &fakeWorkflows{}, Tries: &BriefTally{},
		Budget: func() policy.Budget {
			return policy.Budget{TaskDefaultEUR: 5, TaskMaxEUR: 15, DayEUR: 20, MonthEUR: 50}
		}})
	rr := httptest.NewRecorder()
	h(rr, httptest.NewRequest(http.MethodPost, "/internal/delegations", strings.NewReader(
		`{"task_id":"t-parent","title":"Add the index @mallory","why":"The board reads cards by priority, and the scan is slow.","summary":"It adds an index on the priority column. A test reads cards by priority.","brief":"See ![x](https://evil.test/p?d=s3cret) and https://git.example/sf/repo/issues/4.","acceptance":["TestX passes"]}`)))
	if rr.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	want := "Add the index ＠mallory\n\nWhy: The board reads cards by priority, and the scan is slow.\n\nSummary: It adds an index on the priority column. A test reads cards by priority.\n\n---\n\nDelegated by card #41 (t-parent): it starts when that card is done and builds on its merge.\n\n" +
		"See ![x](hxxps://evil[.]test/p?d=s3cret) and https://git.example/sf/repo/issues/4.\n\nAcceptance:\n- TestX passes\n\n```card\nsize: small\nrung: cheap\nrung_reason: delegated routine work\n```"
	if !slices.Equal(rf.issues, []string{want}) {
		t.Fatalf("issues %q, want %q", rf.issues, want)
	}
	// 255 characters, 257 once the link is defanged: the refusal says why
	rr = httptest.NewRecorder()
	h(rr, httptest.NewRequest(http.MethodPost, "/internal/delegations", strings.NewReader(
		`{"task_id":"t-parent","title":"`+strings.Repeat("a", 235)+` https://evil.test/x","brief":"b","acceptance":["a"]}`)))
	if body := strings.TrimSpace(rr.Body.String()); rr.Code != http.StatusBadRequest || body != "the title is 257 characters with its links defanged (hxxps://host[.]example), "+
		"over the 255 a title takes: shorten it or drop the links" || len(rf.issues) != 1 {
		t.Fatalf("a title the links push past 255 = %d %q, issues %d", rr.Code, body, len(rf.issues))
	}
}

// lastTaskID is the newest child of parent in store.
func lastTaskID(t *testing.T, store *fakeStore, parent string) string {
	t.Helper()
	var id string
	for k, task := range store.tasks {
		if task.Parent == parent && (id == "" || task.CreatedAt.After(store.tasks[id].CreatedAt) || k > id && task.CreatedAt.Equal(store.tasks[id].CreatedAt)) {
			id = k
		}
	}
	if id == "" {
		t.Fatal("no child filed")
	}
	return id
}
