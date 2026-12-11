package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The plan rigs other parts' tests run: the harness on a plan card, the
// rigs of the filing, the switch and the rounds. Nothing here is a test.

type planForgejo struct {
	mu        sync.Mutex
	issues    map[int64]*planIssue
	next      int64
	comments  []*stubComment
	calls     []string
	failLabel int // the nth labels PUT answers 500
	labelPuts int
	branches  map[string]string // the bot's fork: branch → head
	failCall  string            // the call answered failStatus once
	// failStatus is failCall's answer, 500 when 0
	failStatus int
	// onIssue runs as an issue is created, with its title
	onIssue func(title string)
	// onClose runs as issue n closes, as its webhook would
	onClose func(n int64)
	// pulls are "head title\n\nbody" of each pull request created
	pulls []string
}

type planIssue struct {
	title, body, poster, state string
	labels                     []string
	deps                       []int64
}

type stubComment struct {
	id     int64
	issue  int64
	body   string
	author string
}

func newPlanHarness(t *testing.T, results ...PlanResult) *planHarness {
	h := &planHarness{workflowHarness: newWorkflowHarness(t)}
	h.taskConfig = &TaskConfig{Process: "spec", Track: policy.TrackPlan, Class: "planner", Session: policy.SessionPlan, PlanShape: &testShape, Stages: testStages(),
		PlanSessionTime: 20 * time.Minute}
	fn := func(ctx context.Context, taskID, model string, pin int64, findings []string, room, added time.Duration, info []string, comments []int64, remaining time.Duration, roomWaited bool) (PlanResult, error) {
		h.plans, h.models, h.rooms, h.added = append(h.plans, findings), append(h.models, model), append(h.rooms, room), append(h.added, added)
		if len(info) > 0 {
			h.answers = append(h.answers, fmt.Sprintf("%s|%v", strings.Join(info, "|"), comments))
		}
		if err := h.fail[len(h.plans)]; err != nil {
			return PlanResult{}, err
		}
		return results[min(len(h.plans), len(results))-1], nil
	}
	h.env.OnActivity(ActivityRunPlan, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(fn).After(planSession)
	h.env.OnActivity(ActivityRequestPlan, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, revision int, pin int64) (PlanRef, error) {
			h.requests, h.pins = append(h.requests, revision), append(h.pins, pin)
			if h.requestPlan != nil {
				return h.requestPlan(taskID, revision)
			}
			if revision == 0 {
				revision = 1
			}
			ref := PlanRef{Revision: revision, SHA256: "sha-" + strconv.Itoa(revision)}
			switch {
			case h.refuse[revision] != nil:
				ref.Refused = h.refuse[revision]
			case h.file[revision]:
				ref.Filed = []int64{2, 3, 4}
			case h.answered[revision]:
				ref.Answered = true
			default:
				ref.Comment = int64(699 + revision)
			}
			return ref, nil
		})
	h.env.OnActivity(ActivityOpenPlanQuestions, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, revision int) (int, error) {
			h.asked = append(h.asked, revision)
			n := h.open[0]
			h.open = h.open[1:]
			if n == 0 {
				if h.answered == nil {
					h.answered = map[int]bool{}
				}
				h.answered[revision] = true
			}
			return n, nil
		})
	return h
}

type planHarness struct {
	*workflowHarness
	plans       [][]string // RunPlan's findings, per call
	models      []string
	rooms       []time.Duration // RunPlan's raise headroom, per call
	added       []time.Duration // RunPlan's agent time added to the cap at the scheduling, per call
	answers     []string        // RunPlan's answers and their comments, "|"-joined, per call with answers
	requests    []int
	pins        []int64          // RequestPlan's pins, per call
	file        map[int]bool     // the revisions RequestPlan files
	refuse      map[int][]string // the revisions RequestPlan refuses, with why
	answered    map[int]bool     // the revisions whose answers are all in: RequestPlan sends them back answered
	open        []int            // OpenPlanQuestions' answers, in order
	asked       []int            // the revisions OpenPlanQuestions was asked about
	requestPlan func(taskID string, revision int) (PlanRef, error)
	fail        map[int]error
}

func depsConfig() *TaskConfig {
	return &TaskConfig{Process: "spec", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
		Stages: testStages(), Queue: policy.QueueProject, Dependencies: &policy.Dependencies{WaitUntil: "done", OnFailed: "human"}}
}

func fileWholePlan(r *Runner, ctx context.Context, taskID, plan string) (PlanResult, error) {
	p, found := decodePlan("```json\n" + plan + "\n```")
	if len(found) > 0 {
		return PlanResult{Findings: found}, nil
	}
	t, _, err := r.task(ctx, taskID)
	if err != nil {
		return PlanResult{}, err
	}
	shape, _, err := planShape(r.cfg.Policy(), t)
	if err != nil {
		return PlanResult{}, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return PlanResult{}, err
	}
	newest, _, err := r.planAt(ctx, taskID, 0)
	if err != nil {
		return PlanResult{}, err
	}
	step, pending, err := pendingIn(tl, taskID)
	if err != nil {
		return PlanResult{}, err
	}
	path := planPath(shape, newest, step, pending)
	draft, err := r.planDraftState(ctx, taskID, path)
	if err != nil {
		return PlanResult{}, err
	}
	var res PlanResult
	for i, name := range path {
		if name == stepRepoMap || !draft.runs(path, i) {
			continue
		}
		part, err := partOfPlan(name, p)
		if err != nil {
			return PlanResult{}, err
		}
		if res, err = r.FilePart(ctx, taskID, name, part); err != nil || len(res.Findings) > 0 {
			return res, err
		}
	}
	return res, nil
}

func planJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func twoRounds() Plan {
	p := testPlan()
	p.Round = 2
	for i := range p.Cards {
		p.Cards[i].Round = 1
	}
	integration := p.Cards[3]
	integration.Round = 2
	p.Cards = append(p.Cards[:3], PlanCard{Key: "stats", Role: RoleFeature, Title: "Click stats", Why: "So a human sees how often a link is used.",
		Summary: "The stats endpoint answers a link's clicks. A test counts two redirects.", Brief: "GET /api/links/{id}/stats answers the clicks.",
		Directories: []string{"internal/stats"}, DependsOn: []string{"redirects"},
		Acceptance: []PlanItem{{Criterion: "redirect_302", Text: "TestStats in internal/stats: two redirects: clicks 2"}}, Round: 2},
		integration)
	return p
}

func roundRigOf(t *testing.T, one Plan) (*Runner, *fakeStore, *prForgejo) {
	t.Helper()
	ctx := context.Background()
	r, store, fj := replanRig(t, "done", 0)
	r.Writes = func(_ context.Context, repository, login string) (bool, error) {
		return repository == "sf/repo" && login == "sebastian", nil
	}
	delete(store.tasks, "c")
	delete(store.tasks, "s")
	finished := replanAt
	p := store.tasks["p"]
	p.FinishedAt = &finished
	store.tasks["p"] = p
	if _, err := store.AddPlanRevision(ctx, "p", json.RawMessage(planJSON(t, one)), "sha-1"); err != nil {
		t.Fatal(err)
	}
	for i, c := range one.Cards {
		k := planCardTask(c, int64(20+i), "done", "m"+c.Key)
		k.Parent, k.Repository, k.FinishedAt = "p", "sf/repo", &finished
		if err := store.CreateTask(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	return r, store, fj
}

func setStatus(store *fakeStore, id, status string) {
	k := store.tasks[id]
	k.Status = status
	store.tasks[id] = k
}

func testPlan() Plan {
	return Plan{Spec: &Spec{Outcome: "A link shortener: links with slugs that redirect and count clicks.",
		Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}},
		Summary: "The foundation first, then links and redirects, then the acceptance tests.", Criteria: []PlanCriterion{
			{ID: "links_crud", Kind: CriterionTest, Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: CriterionTest, Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."},
		}, Cards: []PlanCard{
			{Key: "foundation", Role: RoleFoundation, Title: "Foundation of layout, contract and schema", Why: "So every card builds on one layout and one contract.",
				Summary: "It lays out the server, the store and one end-to-end test. The test passes on the empty server.", Brief: "Lay out cmd/server, the store and one end-to-end test.",
				Directories: []string{"cmd/server", "internal/"}, Acceptance: []PlanItem{{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}}},
			{Key: "links-api", Role: RoleFeature, Title: "Links API", Why: "So a human can create, list and delete short links.",
				Summary: "It creates, lists and deletes links through the API. A test creates one.", Brief: "Create, list and delete links.",
				Directories: []string{"internal/links"}, Acceptance: []PlanItem{{Criterion: "links_crud", Text: "POST /api/links answers 201"}}},
			{Key: "redirects", Role: RoleFeature, Title: "Redirects and clicks", Why: "So a short link takes its visitor to the long one.",
				Summary: "A slug answers 302 and counts a click. A test follows one redirect.", Brief: "GET /<slug> answers 302 and counts a click.",
				DependsOn: []string{"links-api"}, Directories: []string{"internal/links"}, Acceptance: []PlanItem{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}},
			{Key: "integration", Role: RoleIntegration, Title: "Integration through acceptance tests", Why: "So the plan's criteria hold end to end.",
				Summary: "It turns A1 to A9 into tests under acceptance/. They pass against the built service.", Brief: "Turn A1 to A9 into acceptance/ tests.",
				Directories: []string{"acceptance/", "internal/links"}, Acceptance: []PlanItem{
					{Criterion: "all_green", Text: "go test ./... passes"},
					{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links with a url: 201 and the row in the store"},
					{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
				}},
		}}
}

var (
	testShape  = policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}
	testLimits = policy.Limits{AgentTime: 20 * time.Minute, Steps: 200}
)

func toPlanHarness(t *testing.T, become func() (PlanSwitchResult, error), sessions ...timedSession) (*planHarness, *[]becomePlanCall) {
	h, calls := directCardHarness(t, become, sessions...)
	h.onChecks(ChecksResult{State: ChecksSuccess})
	return h, calls
}

type becomePlanCall struct {
	taskID string
	sw     PlanSwitch
	states string
}

func becomeSwitched() (PlanSwitchResult, error) { return PlanSwitchResult{Switched: true}, nil }

// toPlanHarness is the plan harness on a direct coding card: RunSession
// answers sessions, the pull request's checks are green, Reconcile takes a
// minute. BecomePlan records its calls and answers become; a switch turns
// TaskConfig to the plan card's and zeroes the usage Reconcile reads, as
// the activity does.
func (h *planHarness) toPlanAfter(d time.Duration, sig TaskSignal) {
	h.env.RegisterDelayedCallback(func() { h.env.SignalWorkflow(SignalToPlan, sig) }, d)
}

func (f *planForgejo) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(firstPage(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/linkshort/linkshort/")
		parts := strings.Split(rest, "/")
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		call := r.Method + " " + rest
		if call == f.failCall {
			f.failCall = ""
			f.calls = append(f.calls, call)
			http.Error(w, "forgejo down", cmp.Or(f.failStatus, http.StatusInternalServerError))
			return
		}
		switch {
		case r.Method == "POST" && rest == "issues":
			if f.onIssue != nil {
				f.onIssue(body["title"].(string))
			}
			f.next++
			f.issues[f.next] = &planIssue{title: body["title"].(string), body: body["body"].(string), poster: "factory-agent", state: "open"}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d,"html_url":"https://git.example/linkshort/linkshort/issues/%d"}`, f.next, f.next)
		case r.Method == "GET" && rest == "issues":
			var list []map[string]any
			for n := int64(1); n <= f.next; n++ {
				if is := f.issues[n]; is != nil && (r.URL.Query().Get("state") != "open" || is.state == "open") {
					list = append(list, map[string]any{"number": n, "title": is.title, "body": is.body, "user": map[string]string{"login": is.poster}})
				}
			}
			json.NewEncoder(w).Encode(list)
		case r.Method == "GET" && len(parts) == 3 && parts[2] == "labels":
			n, _ := strconv.ParseInt(parts[1], 10, 64)
			var list []map[string]any
			for _, l := range f.issues[n].labels {
				list = append(list, map[string]any{"name": l})
			}
			json.NewEncoder(w).Encode(list)
		case r.Method == "PUT" && len(parts) == 3 && parts[2] == "labels":
			f.labelPuts++
			if f.labelPuts == f.failLabel {
				w.WriteHeader(http.StatusInternalServerError)
				break
			}
			n, _ := strconv.ParseInt(parts[1], 10, 64)
			f.issues[n].labels = nil
			for _, l := range body["labels"].([]any) {
				f.issues[n].labels = append(f.issues[n].labels, l.(string))
			}
			w.Write([]byte(`[]`))
		case len(parts) == 3 && parts[2] == "dependencies":
			n, _ := strconv.ParseInt(parts[1], 10, 64)
			if r.Method == "GET" {
				var list []map[string]any
				for _, d := range f.issues[n].deps {
					state := "open"
					if is := f.issues[d]; is != nil {
						state = is.state
					}
					list = append(list, map[string]any{"number": d, "state": state})
				}
				json.NewEncoder(w).Encode(list)
				break
			}
			if body["owner"] != "linkshort" || body["repo"] != "linkshort" {
				t.Errorf("dependency body %v", body)
			}
			dep := int64(body["index"].(float64))
			call = fmt.Sprintf("%s %v", call, body["index"])
			if r.Method == "DELETE" {
				f.issues[n].deps = slices.DeleteFunc(f.issues[n].deps, func(d int64) bool { return d == dep })
				w.Write([]byte(`{}`))
				break
			}
			f.issues[n].deps = append(f.issues[n].deps, dep)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{}`))
		case r.Method == "GET" && len(parts) == 3 && parts[2] == "comments":
			n, _ := strconv.ParseInt(parts[1], 10, 64)
			var list []map[string]any
			for _, c := range f.comments {
				if c.issue == n {
					list = append(list, map[string]any{"id": c.id, "body": c.body, "user": map[string]string{"login": c.author}})
				}
			}
			json.NewEncoder(w).Encode(list)
		case r.Method == "POST" && len(parts) == 3 && parts[2] == "comments" && strings.TrimSpace(body["body"].(string)) == "":
			// Forgejo requires a comment's body
			http.Error(w, `{"message":"Body is empty"}`, http.StatusUnprocessableEntity)
		case r.Method == "POST" && len(parts) == 3 && parts[2] == "comments":
			n, _ := strconv.ParseInt(parts[1], 10, 64)
			c := &stubComment{id: int64(700 + len(f.comments)), issue: n, body: body["body"].(string), author: "factory-agent"}
			f.comments = append(f.comments, c)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d}`, c.id)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/users/") && strings.HasSuffix(r.URL.Path, "/tokens"):
			json.NewEncoder(w).Encode([]any{})
		case r.Method == "GET" && len(parts) == 2 && parts[0] == "issues":
			n, _ := strconv.ParseInt(parts[1], 10, 64)
			is, ok := f.issues[n]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"number":%d,"title":%q,"state":%q}`, n, is.title, is.state)
		case r.Method == "GET" && len(parts) == 3 && parts[0] == "issues" && parts[2] == "timeline":
			w.Write([]byte(`[{"type":"close","user":{"login":"factory-agent"}}]`))
		case r.Method == "GET" && strings.HasPrefix(rest, "pulls"):
			json.NewEncoder(w).Encode([]any{})
		case r.Method == "PATCH" && len(parts) == 2 && parts[0] == "issues":
			n, _ := strconv.ParseInt(parts[1], 10, 64)
			if body["state"] == "closed" && slices.ContainsFunc(f.issues[n].deps, func(d int64) bool { return f.issues[d] == nil || f.issues[d].state == "open" }) {
				http.Error(w, `{"message":"cannot close this issue because it still has open dependencies"}`, http.StatusPreconditionFailed)
				break
			}
			f.issues[n].state = body["state"].(string)
			if f.onClose != nil && body["state"] == "closed" {
				f.onClose(n)
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{}`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/linkshort/branches/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/factory-agent/linkshort/branches/")
			call = "GET fork branch " + name
			head, ok := f.branches[name]
			if !ok {
				http.NotFound(w, r)
				break
			}
			fmt.Fprintf(w, `{"commit":{"id":%q}}`, head)
		case r.Method == "POST" && r.URL.Path == "/api/v1/repos/factory-agent/linkshort/branches":
			call = fmt.Sprintf("POST fork branches %s", body["new_branch_name"])
			head, ok := f.branches[body["old_branch_name"].(string)]
			if !ok {
				http.Error(w, `{"message":"The old branch does not exist"}`, http.StatusNotFound)
				break
			}
			if _, exists := f.branches[body["new_branch_name"].(string)]; exists {
				http.Error(w, `{"message":"The branch already exists."}`, http.StatusConflict)
				break
			}
			f.branches[body["new_branch_name"].(string)] = head
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/linkshort/linkshort":
			w.Write([]byte(`{"default_branch":"main"}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/factory-agent/linkshort":
			call = "GET fork"
			w.Write([]byte(`{"fork":true,"private":true,"has_actions":false,"parent":{"full_name":"linkshort/linkshort"}}`))
		case r.Method == "POST" && rest == "pulls":
			f.pulls = append(f.pulls, fmt.Sprintf("%s %s\n\n%s", body["head"], body["title"], body["body"]))
			owner, ref, _ := strings.Cut(body["head"].(string), ":")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d,"head":{"ref":%q,"repo":{"full_name":%q}}}`, 90+len(f.pulls), ref, owner+"/linkshort")
		case r.Method == "GET" && rest == "branches/main":
			w.Write([]byte(`{"commit":{"id":"m1"}}`))
		case r.Method == "PATCH" && len(parts) == 3 && parts[1] == "comments":
			id, _ := strconv.ParseInt(parts[2], 10, 64)
			for _, c := range f.comments {
				if c.id == id {
					c.body = body["body"].(string)
				}
			}
			w.Write([]byte(`{}`))
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/git/commits/"):
			io.WriteString(w, `{"commit":{"committer":{"email":"factory-agent@factory.local"}},"parents":[]}`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.calls = append(f.calls, call)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newPlanRunner(t *testing.T, p Plan) (*Runner, *fakeStore, *fakeObjectStore, *planForgejo) {
	t.Helper()
	plan := Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
		IssueNumber: 1, Author: "alice", AuthorWriter: true, Priority: 2, Objective: "Link shortener\n\nBuild a link shortener."}
	fj := &planForgejo{issues: map[int64]*planIssue{1: {title: "Link shortener", poster: "alice", state: "open"}}, next: 1}
	runner, _, _, store := soloRig(t, plan)
	runner.forgejo = &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	runner.completion.Forgejo = runner.forgejo
	pinned := fixtureVersion(t)
	runner.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return pinned, id == 7, nil }
	raw, sha, err := planSHA(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPlanRevision(context.Background(), "t-plan", raw, sha); err != nil {
		t.Fatal(err)
	}
	return runner, store, runner.objects.(*fakeObjectStore), fj
}

func cardsByKey(t *testing.T, store *fakeStore) map[string]Task {
	t.Helper()
	cards, err := store.PlanCards(context.Background(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Task{}
	for _, c := range cards {
		out[c.PlanKey] = c
	}
	return out
}

func fileRig(t *testing.T, p Plan) (*Runner, *fakeStore, *fakeObjectStore, *planForgejo, *fakeWorkflows) {
	t.Helper()
	r, store, objects, fj := newPlanRunner(t, p)
	plan := store.tasks["t-plan"]
	plan.Status = "running"
	store.tasks["t-plan"] = plan
	confirmSpec(t, store)
	wf := &fakeWorkflows{}
	r.cfg.Workflows = wf
	return r, store, objects, fj, wf
}

func requestPlan(t *testing.T, r *Runner) PlanRef {
	t.Helper()
	val, err := execActivity(t, r, ActivityRequestPlan, "t-plan", 1, int64(7))
	return getInto[PlanRef](t, val, err)
}

func execRunPlan(t *testing.T, r *Runner, args ...any) (converter.EncodedValue, error) {
	t.Helper()
	id := args[0].(string)
	tk, ok, err := r.store.Task(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("task %s: %v, %v", id, ok, err)
	}
	if _, held, err := r.store.CodeMemory(context.Background(), id); err != nil {
		t.Fatal(err)
	} else if !held {
		seedMap(t, r, id, cmp.Or(tk.SHA, "m0"))
	}
	return execActivity(t, r, ActivityRunPlan, args...)
}

func pgBriefStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgStore(t, "factoryd", `TRUNCATE tasks, task_deps, plan_revisions, plan_questions CASCADE`)
	return s
}

func filePlanRig(t *testing.T) (*Runner, *fakeStore, *fakeKube) {
	t.Helper()
	r, kube, _, store := soloRig(t, recordPlanTask())
	v := fixtureVersion(t)
	r.cfg.Policy = func() policy.Version { return v }
	r.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return v, id == 7, nil }
	return r, store, kube
}

func confirmSpec(t *testing.T, store *fakeStore) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := store.PutPlanConfirmation(ctx, "t-plan", 0, PlanQuestion{Text: "Confirmation of the spec"}); err != nil {
		t.Fatal(err)
	}
	if err := store.AnswerPlanQuestion(ctx, "t-plan", 0, 1, DecisionConfirm, "", "alice"); err != nil {
		t.Fatal(err)
	}
}

const planSession = 5 * time.Minute

// planHarness is the workflow harness on a plan card: its RunPlan answers
// results in order, the calls in fail, from 1, failing with their error;
// RequestPlan answers what requestPlan returns when set,
// else revision n (1 for 0) refused with refuse[n] where set, filed as
// issues 2 to 4 where file[n], else waiting on its answers as comment
// 699+n; OpenPlanQuestions answers open in order.

// planHarness is the workflow harness on a plan card: its RunPlan answers
// results in order, the calls in fail, from 1, failing with their error;
// RequestPlan answers what requestPlan returns when set,
// else revision n (1 for 0) refused with refuse[n] where set, filed as
// issues 2 to 4 where file[n], else waiting on its answers as comment
// 699+n; OpenPlanQuestions answers open in order.
func TestPlanLoopFindingsCommentsAndClose(t *testing.T) {
	invalid := []string{"plan: no fenced json block in the last message"}
	h := newPlanHarness(t, PlanResult{Findings: invalid}, PlanResult{Revision: 1, SHA256: "sha-1"}, PlanResult{Revision: 2, SHA256: "sha-2"})
	h.signalAfter(2*time.Hour, SignalHumanComment, TaskSignal{Author: "alice", Body: "split the web card", Comment: 703})
	h.signalAfter(3*time.Hour, SignalHumanComment, TaskSignal{Author: "alice", Body: "a redelivered old remark", Comment: 699})
	h.signalAfter(4*time.Hour, SignalIssueClosed, TaskSignal{Author: "alice"})
	if final := h.run(t); final != "closed" || h.finals[0][1] != ReasonIssueClosed+" before the plan filed its cards" {
		t.Fatalf("finals %v", h.finals)
	}
	want := [][]string{nil, invalid, {"writer alice asked for changes to the plan: split the web card"}}
	if len(h.plans) != 3 || !slices.Equal(h.plans[0], want[0]) || !slices.Equal(h.plans[1], want[1]) || !slices.Equal(h.plans[2], want[2]) {
		t.Fatalf("RunPlan findings %q, want %q", h.plans, want)
	}
	if !slices.Equal(h.requests, []int{1, 2}) || len(h.escalated) != 0 {
		t.Fatalf("requests %v escalated %q", h.requests, h.escalated)
	}
	var ignored []string
	for _, s := range h.recorded {
		if s.step == "signal" && s.detail["signal"] == SignalHumanComment && s.detail["ignored"] != nil {
			ignored = append(ignored, fmt.Sprintf("%v %v", s.detail["comment"], s.detail["ignored"]))
		}
	}
	if !slices.Equal(ignored, []string{"699 older than the plan or question the planner answered"}) {
		t.Fatalf("ignored comments %q", ignored)
	}
}

func partOfPlan(step string, p Plan) (json.RawMessage, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	keys := map[string][]string{
		stepPlanSpec:     {"spec", "summary", "questions"},
		stepPlanCriteria: {"criteria"},
		stepPlanCards:    {"outline", "cards", "questions"},
		stepPlanReplan:   {"spec", "summary", "outline", "criteria", "cards", "questions"},
	}[step]
	part := map[string]any{}
	for _, k := range keys {
		raw, ok := all[k]
		if !ok {
			continue
		}
		if k == "cards" {
			var cards []map[string]json.RawMessage
			if err := json.Unmarshal(raw, &cards); err != nil {
				return nil, err
			}
			for _, c := range cards {
				delete(c, "round")
				delete(c, "companions")
				delete(c, "brief_unchecked")
			}
			part[k] = cards
			continue
		}
		part[k] = raw
	}
	if step == stepPlanRevert {
		cards := []answers.Revert{}
		for _, k := range p.TakeOffMain {
			cards = append(cards, answers.Revert{Key: k, Reason: p.TakeOffReasons[k]})
		}
		part["cards"] = cards
	}
	return json.Marshal(part)
}

func planCardTask(c PlanCard, n int64, status, merge string) Task {
	return Task{ID: "t-" + c.Key, PlanKey: c.Key, IssueNumber: n, Status: status, MergeCommit: merge, PlanRevision: 1, BudgetEUR: 2,
		Objective: c.Title + "\n\n" + c.Brief, Kind: "agent", Track: policy.TrackDirect, Source: SourcePlan, Parent: "t-plan",
		Repository: "linkshort/linkshort", SHA: "abc123"}
}

func directCardHarness(t *testing.T, become func() (PlanSwitchResult, error), sessions ...timedSession) (*planHarness, *[]becomePlanCall) {
	h := newPlanHarness(t, PlanResult{Revision: 1, SHA256: "sha-1"})
	h.file = map[int]bool{1: true}
	plan := h.taskConfig
	h.taskConfig = &TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
		Stages: testStages(), Queue: policy.QueueNone}
	h.reconcileAfter = time.Minute
	var calls []becomePlanCall
	h.env.OnActivity(ActivityBecomePlan, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, sw PlanSwitch) (PlanSwitchResult, error) {
			calls = append(calls, becomePlanCall{taskID, sw, strings.Join(h.states, " ")})
			res, err := become()
			if res.Switched {
				h.taskConfig, h.state.Usage = plan, TaskUsage{}
			}
			return res, err
		})
	h.onTimedSessions(sessions...)
	return h, &calls
}

func seedMap(t *testing.T, r *Runner, taskID, head string) {
	t.Helper()
	if err := r.store.SetCodeMemory(context.Background(), taskID, CodeMemory{Head: head, MapAnswer: testMap()}); err != nil {
		t.Fatal(err)
	}
}

func testMap() answers.MapAnswer {
	return answers.MapAnswer{
		Directories: []answers.DirNote{{Path: "internal/store", Role: "the Postgres store"}, {Path: "cmd/app", Role: "the binary"}},
		Conventions: []string{"tests sit beside the code"},
		Check:       "bash check changed",
		Memory:      []answers.Place{{Path: "internal/store/links.go", From: 10, To: 12, Excerpt: "func (s *Store) Link(id string) (Link, error) {\n\treturn s.read(id)\n}", Why: "the read the redirect calls"}},
	}
}

// toPlanTooBig is ana's to_plan; toPlanAsked the switch it asks for.
var (
	toPlanTooBig = TaskSignal{Author: "ana", Body: "too big"}
	toPlanAsked  = PlanSwitch{Reason: "too big", Work: "Asked by ana."}
)

func (h *planHarness) beforeSessionTime() {
	h.env.OnGetVersion("plan-session-time", workflow.DefaultVersion, versionPlanSessionTime).Return(workflow.DefaultVersion)
}

func cmpOrAny(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
