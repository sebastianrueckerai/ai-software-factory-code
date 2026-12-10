package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// testMap is the code memory every plan rig holds for the task's head, so
// that a planner session runs without an exploration session before it.
func testMap() answers.MapAnswer {
	return answers.MapAnswer{
		Directories: []answers.DirNote{{Path: "internal/store", Role: "the Postgres store"}, {Path: "cmd/app", Role: "the binary"}},
		Conventions: []string{"tests sit beside the code"},
		Check:       "bash check changed",
		Memory:      []answers.Place{{Path: "internal/store/links.go", From: 10, To: 12, Excerpt: "func (s *Store) Link(id string) (Link, error) {\n\treturn s.read(id)\n}", Why: "the read the redirect calls"}},
	}
}

// testMapText is testMap as a step reads it.
const testMapText = "Code memory: what the steps before you read of the repository for this card. Each place is a range of a file with its excerpt, read at the commit the card started from.\n" +
	"Directories:\n- internal/store: the Postgres store\n- cmd/app: the binary\n" +
	"Conventions every card follows:\n- tests sit beside the code\n" +
	"Check: bash check changed\n" +
	"Places:\n1. internal/store/links.go:10-12: the read the redirect calls\n" +
	"    func (s *Store) Link(id string) (Link, error) {\n    \treturn s.read(id)\n    }"

// testMapFiled is testMap as the exploration files it.
const testMapFiled = `{"directories":[{"path":"internal/store","role":"the Postgres store"},{"path":"cmd/app","role":"the binary"}],"conventions":["tests sit beside the code"],"check":"bash check changed",` +
	`"memory":[{"path":"internal/store/links.go","from":10,"to":12,"excerpt":"func (s *Store) Link(id string) (Link, error) {\n\treturn s.read(id)\n}","why":"the read the redirect calls"}]}`

// seedMap has task taskID hold testMap as its code memory for head.
func seedMap(t *testing.T, r *Runner, taskID, head string) {
	t.Helper()
	if err := r.store.SetCodeMemory(context.Background(), taskID, CodeMemory{Head: head, MapAnswer: testMap()}); err != nil {
		t.Fatal(err)
	}
}

// execRunPlan is RunPlan on a plan task that holds the code memory of its
// head, unless it holds one already: the planner runs without an exploration
// session before it. args are the activity's, from the task's id on.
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

// awaitPods waits until the fake cluster holds n pods.
func awaitPods(t *testing.T, kube *fakeKube, done chan error, n int) {
	t.Helper()
	for {
		kube.mu.Lock()
		have := len(kube.podOrder)
		kube.mu.Unlock()
		if have >= n {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("the activity ended with %d of %d pods: %v", have, n, err)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// runPlanOnce runs RunPlan with a planner that files nothing, and the pods
// of the run scripted: the exploration session, when one runs, files filed
// before it ends. It returns how many pods the cluster holds afterwards.
func runPlanOnce(t *testing.T, r *Runner, kube *fakeKube, mapSession bool, filed string) int {
	t.Helper()
	before := len(kube.podOrder)
	done := make(chan error)
	go func() {
		_, err := execActivity(t, r, ActivityRunPlan, "t-plan", "factory/big", int64(7), []string(nil))
		done <- err
	}()
	if mapSession {
		awaitPods(t, kube, done, before+1)
		if found, err := r.FileAnswer(context.Background(), "t-plan", policy.ToolFileMap, json.RawMessage(filed)); err != nil || len(found) != 0 {
			t.Fatalf("file_map = %v, %v", found, err)
		}
		kube.scriptPods(before, resultLine(true, "mapped"))
		before++
	}
	awaitPods(t, kube, done, before+1)
	kube.scriptPods(before, resultLine(true, "no plan"))
	if err := <-done; err != nil {
		t.Fatalf("RunPlan: %v", err)
	}
	return len(kube.podOrder)
}

// One head, one exploration. The first RunPlan runs the exploration step before its planner,
// the second on the same head runs the planner alone, and a task whose head moved explores
// again, with the memory it held in the exploration's brief.
func TestPlanMapRunsOncePerHead(t *testing.T) {
	r, store, kube := filePlanRig(t)
	delete(store.memories, "t-plan")
	filed := testMapFiled
	if got := runPlanOnce(t, r, kube, true, filed); got != 2 {
		t.Fatalf("the first run left %d pods, want the map session's and the planner's", got)
	}
	steps := func() []string {
		var out []string
		for i := range kube.podOrder {
			out = append(out, podEnv(kube.podAt(i))["STEP"]+"@"+podEnv(kube.podAt(i))["MODEL"])
		}
		return out
	}
	if want := []string{"repo-map@factory/small", "planner-spec@factory/big"}; !slices.Equal(steps(), want) {
		t.Fatalf("sessions = %q, want %q", steps(), want)
	}
	if got := runPlanOnce(t, r, kube, false, ""); got != 3 {
		t.Fatalf("the second run on the same head left %d pods, want one planner session more", got)
	}
	tk := store.tasks["t-plan"]
	tk.SHA = "def456"
	store.tasks["t-plan"] = tk
	if got := runPlanOnce(t, r, kube, true, filed); got != 5 {
		t.Fatalf("the run on a moved head left %d pods, want an exploration and a planner more", got)
	}
	if env := podEnv(kube.podAt(3)); env["STEP"] != "repo-map" || env["CODE_MEMORY"] != testMapText {
		t.Fatalf("the second exploration: step %q, memory\n%s\nwant the memory it held", env["STEP"], env["CODE_MEMORY"])
	}
	if m := store.memories["t-plan"]; m.Head != "def456" {
		t.Fatalf("held memory = %+v, want one stamped with the new head", m)
	}
}

// The exploration starts from the repository root's map, which the worker reads,
// at the head it was asked for, and the session that ends without filing a
// code memory is an error that names it.
func TestPlanMapSessionReadsTheRootAtTheHead(t *testing.T) {
	r, store, kube := filePlanRig(t)
	delete(store.memories, "t-plan")
	done := make(chan error)
	go func() {
		_, err := execActivity(t, r, ActivityRunPlan, "t-plan", "factory/big", int64(7), []string(nil))
		done <- err
	}()
	awaitPods(t, kube, done, 1)
	env := podEnv(kube.podAt(0))
	if env["DIRECTORIES"] != `["."]` || env["STEP"] != "repo-map" || env["MODE"] != "report" || env["CODE_MEMORY"] != "" {
		t.Fatalf("map pod env = %v, want step repo-map in report mode over directory .", env)
	}
	store.answered = map[string]bool{"t-plan": true}
	kube.scriptPods(0, resultLine(true, "I read it all"))
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "ended without filing a code memory: I read it all") {
		t.Fatalf("RunPlan = %v, want the map session's missing filing named with its last message", err)
	}
}

// An exploration that ends without its memory ends the run as a planner step that ends so. Each
// ending maps to its run outcome, none is an error Temporal retries, and no planner session follows.
func TestPlanMapThatEndsWithoutItsMapEndsTheRunAsAPlannerStep(t *testing.T) {
	const said = "DashscopeException: budget exhausted (status 429)"
	const unschedulable = "Unschedulable: 0/3 nodes are available: 3 Insufficient memory."
	pull := "start failed: image pull: container clone waits with ErrImagePull: reading manifest abc in reg/worker: manifest unknown"
	pending := func(conditions []PodCondition, containers []ContainerState) func(*Runner, *fakeStore, *fakeKube) {
		return func(r *Runner, _ *fakeStore, kube *fakeKube) {
			r.startPoll, r.startWait = 10*time.Millisecond, 50*time.Millisecond
			kube.onCreatePod = func() {
				p := kube.podOrder[len(kube.podOrder)-1]
				p.phase, p.conditions, p.containers = "Pending", conditions, containers
			}
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*Runner, *fakeStore, *fakeKube)
		want  func(PlanResult) bool
	}{
		{name: "pod never started", setup: pending([]PodCondition{{Type: "PodScheduled", Status: "False", Reason: "Unschedulable", Message: "0/3 nodes are available: 3 Insufficient memory."}}, nil),
			want: func(res PlanResult) bool {
				return strings.HasSuffix(res.NotStarted, ": "+unschedulable) && !res.StartFailed
			}},
		{name: "start failed", setup: pending(nil, []ContainerState{{Name: "clone", State: "waiting", Reason: "ErrImagePull", Message: "reading manifest abc in reg/worker: manifest unknown"}}),
			want: func(res PlanResult) bool {
				return res.StartFailed && strings.Contains(res.Escalate, pull) && res.NotStarted == ""
			}},
		{name: "provider refused", setup: func(_ *Runner, store *fakeStore, kube *fakeKube) {
			store.providerRefusals = map[string]string{"t-plan": "upstream 503"}
			kube.nextLogs = []string{resultLine(false, said)}
		}, want: func(res PlanResult) bool {
			return res.Refused == (ProviderWait{Status: 503, Reason: said}) && res.Escalate == ""
		}},
		{name: "cap refused", setup: func(_ *Runner, store *fakeStore, kube *fakeKube) {
			store.capRefusals = map[string]CapRefusal{"t-plan": {Refusal: policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "spent"}}}
			kube.nextLogs = []string{resultLine(false, "refused at the month cap")}
		}, want: func(res PlanResult) bool {
			return res.Capped != nil && res.Capped.Decision == policy.RefusedMonthCap && res.Refused.Status == 0
		}},
		{name: "no model answer", setup: func(_ *Runner, store *fakeStore, kube *fakeKube) {
			// the fake store answers no call of t-plan, as the proxy's 403
			// of 2026-12-07 left it
			store.answered = map[string]bool{}
			kube.nextLogs = []string{resultLine(false, "APIError: The requested model 'small' is not available for this API key (status 403)")}
		}, want: func(res PlanResult) bool {
			return res.NoAnswer == "APIError: The requested model 'small' is not available for this API key (status 403)" &&
				res.Refused.Status == 0 && res.Capped == nil && res.NotStarted == "" && !res.StartFailed
		}},
		{name: "agent escalated", setup: func(r *Runner, _ *fakeStore, kube *fakeKube) {
			r.stopWait = 200 * time.Millisecond
			kube.nextLogs = []string{hangLogs}
			go func() {
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
					if err := r.EscalateSession(context.Background(), "t-plan", licenseAsk); !errors.Is(err, ErrNoLiveSession) {
						return
					}
				}
			}()
		}, want: func(res PlanResult) bool {
			return strings.HasPrefix(res.Escalate, "The session stopped (agent_escalation, escalate)") && !res.StartFailed
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store, kube := filePlanRig(t)
			delete(store.memories, "t-plan")
			tc.setup(r, store, kube)
			val, err := execActivity(t, r, ActivityRunPlan, "t-plan", "factory/big", int64(7), []string(nil))
			var res PlanResult
			if err == nil {
				err = val.Get(&res)
			}
			if err != nil || !tc.want(res) || len(kube.podOrder) != 1 {
				t.Fatalf("RunPlan = %+v, %v with %d pods; want the map step's own result and no planner pod", res, err, len(kube.podOrder))
			}
		})
	}
}

// file_map keeps every text on one line and cut at its bound, which its schema leaves out, drops
// blank entries, caps lists, and refuses a map with no directory, a memory with no place, and a place with no
// range or no excerpt, naming the place.
func TestMapAnswerBounds(t *testing.T) {
	dirs := make([]answers.DirNote, 41)
	for i := range dirs {
		dirs[i] = answers.DirNote{Path: "d" + strings.Repeat("x", i), Role: "r"}
	}
	conventions := make([]string, 13)
	for i := range conventions {
		conventions[i] = "c" + strings.Repeat("y", i)
	}
	raw, _ := json.Marshal(answers.MapAnswer{
		Directories: append([]answers.DirNote{{Path: " a/b ", Role: strings.Repeat("a", 200)}, {Path: " ", Role: "no path"}, {Path: "e", Role: "two\nlines\t here"}}, dirs...),
		Conventions: append([]string{"  ", "one\nline"}, conventions...),
		Check:       strings.Repeat("k", 201),
		Memory:      []answers.Place{{Path: " ./a/b.go ", From: 3, To: 4, Excerpt: "\nx := 1\n" + strings.Repeat("e", 1600), Why: "one\nline"}},
	})
	got, found := checkMapFiling(raw)
	if len(found) != 0 {
		t.Fatalf("findings %q", found)
	}
	if len(got.Directories) != 40 || got.Directories[0] != (answers.DirNote{Path: "a/b", Role: strings.Repeat("a", 160) + "…"}) ||
		got.Directories[1] != (answers.DirNote{Path: "e", Role: "two lines here"}) {
		t.Errorf("directories = %d, first %+v, second %+v; want 40, a role cut at 160 and marked, newline and tab turned into one space", len(got.Directories), got.Directories[0], got.Directories[1])
	}
	if len(got.Conventions) != 12 || got.Conventions[0] != "one line" || got.Conventions[1] != "c" {
		t.Errorf("conventions = %d, %q, %q; want 12 with the blank one dropped and the newline joined", len(got.Conventions), got.Conventions[0], got.Conventions[1])
	}
	if got.Check != strings.Repeat("k", 200)+"…" {
		t.Errorf("check = %d bytes, want 200 and the cut mark", len(got.Check))
	}
	// "x := 1\n" is 7 bytes, so 1493 of the e's fill the excerpt's 1500
	if want := (answers.Place{Path: "a/b.go", From: 3, To: 4, Excerpt: "x := 1\n" + strings.Repeat("e", 1493) + "…", Why: "one line"}); len(got.Memory) != 1 || got.Memory[0] != want {
		t.Errorf("memory = %+v, want %+v", got.Memory, want)
	}
	for _, tc := range []struct{ memory, want string }{
		{`[]`, "file_map: the memory holds no place: file the places of the code the card's work touches or depends on, each with path, from, to, excerpt and why"},
		{`[{"path":"a.go","from":5,"to":4,"excerpt":"x","why":"w"}]`, `file_map: memory place 1, "a.go" from 5 to 4 names no range of a file: name its path, and from at or before to`},
		{`[{"path":"a.go","from":1,"to":2,"excerpt":"x","why":"w"},{"path":"b.go","from":1,"to":2,"excerpt":" \n","why":"w"}]`, "file_map: memory place 2, b.go:1-2 has no excerpt: copy the lines of the range that matter"},
	} {
		_, found := checkMapFiling(json.RawMessage(`{"directories":[{"path":"a","role":"r"}],"conventions":[],"check":"","memory":` + tc.memory + `}`))
		if !slices.Equal(found, []string{tc.want}) {
			t.Errorf("memory %s: findings %q, want %q", tc.memory, found, tc.want)
		}
	}
	if _, found := checkMapFiling(json.RawMessage(`{"directories":[{"path":" ","role":"x"}],"conventions":[],"check":"","memory":[{"path":"a","from":1,"to":1,"excerpt":"x","why":"w"}]}`)); len(found) != 1 || !strings.Contains(found[0], "names no directory") {
		t.Errorf("a map with no directory: findings %q", found)
	}
	if _, found := checkMapFiling(json.RawMessage(`{"directories":[],"conventions":[],"check":"","extra":1}`)); len(found) != 1 || !strings.HasPrefix(found[0], "file_map: the answer does not decode") {
		t.Errorf("an unknown field: findings %q", found)
	}
	schema, _ := json.Marshal(prompts.AnswerTool(reflect.TypeFor[answers.MapAnswer]()).Parameters)
	for _, want := range []string{`"maxItems":40`, `"maxItems":12`, `"maxItems":20`} {
		if !strings.Contains(string(schema), want) {
			t.Errorf("the map's tool schema lacks %s: %s", want, schema)
		}
	}
	if strings.Contains(string(schema), `"maxLength"`) {
		t.Errorf("the map's tool schema bounds a text's length, which file_map cuts: %s", schema)
	}
}

// The planner's brief carries the code memory: the planner pod's CODE_MEMORY is the
// memory as the planner reads it, and the exploration's filing is checked at file_map,
// not at the planner.
func TestPlannerFactsCarryTheMap(t *testing.T) {
	r, _, kube := filePlanRig(t)
	seedMap(t, r, "t-plan", "abc123")
	if got := runPlanOnce(t, r, kube, false, ""); got != 1 {
		t.Fatalf("pods = %d, want the planner's alone: the card holds the memory", got)
	}
	env := podEnv(kube.podAt(0))
	if env["STEP"] != "planner-spec" || env["CODE_MEMORY"] != testMapText {
		t.Fatalf("planner pod: step %q, CODE_MEMORY\n%s\nwant\n%s", env["STEP"], env["CODE_MEMORY"], testMapText)
	}
}

// The code memory stands beside the plan draft, not in it: a refused filing keeps the plan
// alone in the draft, and the stored revision deletes the draft and leaves the memory.
func TestCodeMemoryOutlivesThePlanDraft(t *testing.T) {
	r, store, _ := draftRig(t)
	ctx := context.Background()
	seedMap(t, r, "t-plan", "abc123")
	if note, err := r.planDraftNote(ctx, "t-plan", CaseAgentTimeCap); err != nil || note != "" {
		t.Fatalf("a memory alone is a refused filing: %q, %v", note, err)
	}
	over := testPlan()
	over.Cards[1].Rung = "huge"
	if _, err := fileWholePlan(r, ctx, "t-plan", planJSON(t, over)); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := store.PlanDraft(ctx, "t-plan"); !strings.Contains(string(d.Plan), `"huge"`) || strings.Contains(string(d.Plan), "Postgres store") {
		t.Fatalf("after a refusal: draft %s, want the plan and no memory", d.Plan)
	}
	if res, err := fileWholePlan(r, ctx, "t-plan", planJSON(t, testPlan())); err != nil || res.Revision != 1 {
		t.Fatalf("filed %+v, %v", res, err)
	}
	if _, ok, _ := store.PlanDraft(ctx, "t-plan"); ok {
		t.Fatal("the revision left the draft")
	}
	if m := store.memories["t-plan"]; m.Head != "abc123" || !reflect.DeepEqual(m.MapAnswer, testMap()) {
		t.Fatalf("after the revision: memory %+v, want testMap at abc123", m)
	}
}

// A step's brief shows the map's sections it holds and the places numbered from 1, each
// with its excerpt indented. The whole memory closes with the spec's sites; the criteria's
// view holds the sites' places alone, and a memory with nothing in it is no text.
func TestMemoryText(t *testing.T) {
	head := "Code memory: what the steps before you read of the repository for this card. Each place is a range of a file with its excerpt, read at the commit the card started from."
	two := CodeMemory{MapAnswer: answers.MapAnswer{Directories: []answers.DirNote{{Path: "a", Role: "b"}}, Memory: []answers.Place{
		{Path: "x.go", From: 1, To: 2, Excerpt: "one\ntwo", Why: "the first"},
		{Path: "y.go", From: 7, To: 7, Excerpt: "seven", Why: "the second"},
	}}}
	for _, tc := range []struct {
		name  string
		m     CodeMemory
		sites []int
		only  bool
		want  string
	}{
		{"empty", CodeMemory{}, []int{1}, false, ""},
		{"map alone", CodeMemory{MapAnswer: answers.MapAnswer{Directories: []answers.DirNote{{Path: "a", Role: "b"}}}}, nil, false, head + "\nDirectories:\n- a: b"},
		{"whole with sites", two, []int{2}, false, head + "\nDirectories:\n- a: b\nPlaces:\n1. x.go:1-2: the first\n    one\n    two\n2. y.go:7-7: the second\n    seven\nThe spec changes places 2."},
		{"sites alone", two, []int{2}, true, head + "\nDirectories:\n- a: b\nPlaces:\n2. y.go:7-7: the second\n    seven"},
		{"no sites", two, nil, true, head + "\nDirectories:\n- a: b\nThe spec names no place it changes."},
	} {
		if got := memoryText(tc.m, tc.sites, tc.only); got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.name, got, tc.want)
		}
	}
}

// Explore runs the exploration step before a direct card's first coding session only for a
// card filed from an issue that holds no code memory: the session explores at the card's
// commit on small, and its filing becomes the card's memory, stamped with that commit. A
// card that holds a memory, such as the project agent's reads, and a plan's card run none.
func TestExploreRunsForADirectIssueCardWithoutMemory(t *testing.T) {
	card := Task{ID: "t-fix", Kind: "agent", Status: "running", Track: policy.TrackDirect, Source: SourceWebhook, Repository: "linkshort/linkshort",
		SHA: "abc123", IssueNumber: 3, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"coder"}, BudgetEUR: 2, Objective: "Fix the redirect\n\nThe redirect drops the query."}
	r, kube, _, store := soloRig(t, card)
	v := fixtureVersion(t)
	r.cfg.Policy = func() policy.Version { return v }
	r.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return v, id == 7, nil }
	explore := func() bool {
		t.Helper()
		val, err := execActivity(t, r, ActivityExplore, "t-fix", "factory/big", int64(7), time.Duration(0))
		var ran bool
		if err == nil {
			err = val.Get(&ran)
		}
		if err != nil {
			t.Fatalf("Explore: %v", err)
		}
		return ran
	}
	done := make(chan bool)
	go func() { done <- explore() }()
	awaitPods(t, kube, nil, 1)
	if env := podEnv(kube.podAt(0)); env["STEP"] != "repo-map" || env["MODEL"] != "factory/small" || env["REPO_SHA"] != "abc123" {
		t.Fatalf("the exploration pod: step %q, model %q, sha %q; want repo-map on factory/small at abc123", env["STEP"], env["MODEL"], env["REPO_SHA"])
	}
	if found, err := r.FileAnswer(context.Background(), "t-fix", policy.ToolFileMap, json.RawMessage(testMapFiled)); err != nil || len(found) != 0 {
		t.Fatalf("file_map = %v, %v", found, err)
	}
	kube.scriptPods(0, resultLine(true, "explored"))
	if !<-done {
		t.Fatal("Explore ran no session, want one")
	}
	if m := store.memories["t-fix"]; m.Head != "abc123" || !reflect.DeepEqual(m.MapAnswer, testMap()) {
		t.Fatalf("t-fix's memory = %+v, want testMap at abc123", m)
	}
	// the card holds a memory now, as a chat filing's card does: no second exploration
	if explore() || len(kube.podOrder) != 1 {
		t.Fatalf("a card with a memory explored again: %d pods", len(kube.podOrder))
	}
	plan := card
	plan.ID, plan.Source, plan.Parent, plan.IssueNumber = "t-card", SourcePlan, "t-plan", 4
	if err := store.CreateTask(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	val, err := execActivity(t, r, ActivityExplore, "t-card", "factory/big", int64(7), time.Duration(0))
	var ran bool
	if err != nil || val.Get(&ran) != nil || ran || len(kube.podOrder) != 1 {
		t.Fatalf("a plan's card explored: ran %v, %v, %d pods", ran, err, len(kube.podOrder))
	}
}

// remember adds a place to the memory the card reads: a plan's card adds to its plan's,
// a card without any memory starts its own, and a place without an excerpt is refused
// with the place named. A spec that names a site the memory lacks is refused.
func TestRememberAddsToTheMemoryTheCardReads(t *testing.T) {
	r, store, _ := filePlanRig(t)
	ctx := context.Background()
	seedMap(t, r, "t-plan", "abc123")
	if _, err := store.AddPlanRevision(ctx, "t-plan", json.RawMessage(planJSON(t, testPlan())), "sha-1"); err != nil {
		t.Fatal(err)
	}
	card := planCardTask(testPlan().Cards[0], 10, "running", "")
	lone := Task{ID: "t-lone", Kind: "agent", Status: "running", Track: policy.TrackDirect, Source: SourceWebhook, Repository: "linkshort/linkshort", IssueNumber: 30}
	for _, k := range []Task{card, lone} {
		if err := store.CreateTask(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	place := `{"path":"./web/app.js","from":4,"to":9,"excerpt":"function go() {}","why":"the click handler"}`
	for _, id := range []string{card.ID, "t-lone"} {
		if found, err := r.FileAnswer(ctx, id, policy.ToolRemember, json.RawMessage(place)); err != nil || len(found) != 0 {
			t.Fatalf("%s: remember = %q, %v", id, found, err)
		}
	}
	want := answers.Place{Path: "web/app.js", From: 4, To: 9, Excerpt: "function go() {}", Why: "the click handler"}
	if m := store.memories["t-plan"]; len(m.Memory) != 2 || m.Memory[1] != want {
		t.Errorf("the plan's memory = %+v, want its place and web/app.js", m.Memory)
	}
	if _, ok := store.memories[card.ID]; ok {
		t.Error("the plan's card got a memory of its own")
	}
	if m := store.memories["t-lone"]; len(m.Memory) != 1 || m.Memory[0] != want {
		t.Errorf("t-lone's memory = %+v, want web/app.js alone", m.Memory)
	}
	found, err := r.FileAnswer(ctx, "t-lone", policy.ToolRemember, json.RawMessage(`{"path":"a.go","from":1,"to":2,"excerpt":"","why":"w"}`))
	if want := []string{"remember: the place a.go:1-2 has no excerpt: copy the lines of the range that matter"}; err != nil || !slices.Equal(found, want) {
		t.Errorf("an empty excerpt: %q, %v; want %q", found, err, want)
	}
	if got := siteFindings(policy.ToolFileSpec, []int{1, 3, 1}, 2); !slices.Equal(got, []string{
		"file_spec: spec site 3 names no place of the code memory, which holds places 1 to 2: name a place by its number, or add it with remember first",
		"file_spec: spec site 1 stands twice: name it once",
	}) {
		t.Errorf("siteFindings = %q", got)
	}
}

// A direct card's exploration step is no planner session: it runs on the
// class's 20 minutes, cut by the activity's window, never on the plan
// track's 3 minutes.
func TestExploreOfADirectCardKeepsTheClasssTime(t *testing.T) {
	card := Task{ID: "t-fix", Kind: "agent", Status: "running", Track: policy.TrackDirect, Source: SourceWebhook, Repository: "linkshort/linkshort",
		SHA: "abc123", IssueNumber: 3, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"coder"}, BudgetEUR: 2, Objective: "Fix the redirect\n\nThe redirect drops the query."}
	r, kube, _, store := soloRig(t, card)
	spy := &liveSpy{Store: store}
	r.store = spy
	v := fixtureVersion(t)
	v.Document.Tracks = policy.TrackValues{Direct: policy.DirectTrack{LineBound: 600}, Plan: policy.PlanTrack{SessionTime: 3 * time.Minute}}
	r.cfg.Policy = func() policy.Version { return v }
	r.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return v, id == 7, nil }
	done := make(chan error)
	go func() {
		_, err := execActivity(t, r, ActivityExplore, "t-fix", "factory/big", int64(7), time.Duration(0))
		done <- err
	}()
	awaitPods(t, kube, nil, 1)
	kube.scriptPods(0, resultLine(true, "explored"))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.puts) == 0 {
		t.Fatal("no live row was written")
	}
	if own := spy.puts[0].Deadline.Sub(spy.puts[0].StartedAt); own <= 3*time.Minute {
		t.Fatalf("the exploration's own time is %v, want past the plan track's 3m", own)
	}
}
