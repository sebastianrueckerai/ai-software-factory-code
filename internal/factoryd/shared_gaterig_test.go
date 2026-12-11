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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/converter"
)

// Helpers of other parts tests over the gates runner rig, moved unchanged from the deleted gates test files.
// answerRepairs is the store side of the answer repair cards: the cards
// filed, each standing while it waits, as PGStore.StandingQuestion reads
// them.
type answerRepairs struct {
	filed []Task
	// lines are the lines added to each card's ask, by card id
	lines map[string][]string
}

// asked are the aliases the recorded calls asked.
func asked(ll *fakeLiteLLM) []string {
	var out []string
	for _, c := range ll.chats {
		out = append(out, c["model"].(string))
	}
	return out
}

// autoProject is repository as the code repository's project on the merge
// rule auto.
func autoProject(repository string) Project {
	p := seedProject(repository)
	p.MergeRule = policy.MergeAuto
	return p
}

// byPart are the recorded calls of a diff in parts in the order of their
// parts: parallel calls arrive in any order.
func byPart(ll *fakeLiteLLM) []map[string]any {
	part := func(chat map[string]any) int {
		var k int
		if label := chatPart(chat); strings.Contains(label, "part ") {
			fmt.Sscanf(label[strings.LastIndex(label, "part "):], "part %d", &k)
		}
		return k
	}
	return slices.SortedFunc(slices.Values(ll.chats), func(a, b map[string]any) int { return part(a) - part(b) })
}

// diffFile is a new file's diff of exactly size bytes: its added lines,
// then one added line of x that fills it.
func diffFile(path string, size int, added ...string) string {
	head := fmt.Sprintf("diff --git a/%s b/%s\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", path, path, path, len(added)+1)
	for _, l := range added {
		head += "+" + l + "\n"
	}
	return head + "+" + strings.Repeat("x", size-len(head)-2) + "\n"
}

func fullAutoGates(_ string) (GateResults, Review) {
	yes := true
	return GateResults{
		Policy:       PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto},
		Reproduction: ReproResult{Ran: true, Exit: 0, BaseExit: 1},
		ChecksPassed: true,
	}, Review{Verdict: "approve", Summary: "ok", StrictImprovement: &yes}
}

// gateForgejo plays the pull request files, diff, merge, state and
// comment endpoints of sf/repo#9.
type gateForgejo struct {
	mu          sync.Mutex
	mintError   string            // when set, a token mint answers 500 with it
	committers  map[string]string // commit → its committer email; unlisted commits are a worker's
	commitFail  []int             // answers of the next commit reads, each a failure status
	files       []string          // ChangedFile JSON objects
	diff        string
	mergeStatus []int // answers in order, the last repeating
	merges      []map[string]any
	mergeAuth   []string // each merge's Authorization header
	merged      bool     // GET /pulls/9 reports merged
	mergeCommit string   // and the commit the merge made on the base
	mergedBy    string   // and by whom; "" = factory-merge
	head        string   // GET /pulls/9's head sha; "" = c1
	diffPush    string   // a read of the diff moves the head here: a push lands while the gate reads it
	base        string   // and its base; "" = main
	conflict    bool     // and it no longer merges into its base (mergeable false)
	mergeWait   bool     // a 405 answers "Please try again later", Forgejo's conflict check still running
	checking    int      // GET /pulls/9 reports mergeable false this many times first, Forgejo's check still running
	updateAs    int      // POST /pulls/9/update answers this status; 0 = 200
	updateBody  string   // and this body on a refusal; "" = a conflict message
	updateHead  string   // and moves the head there; "" = it moves nothing
	updates     int      // the updates asked for
	diffFail    int      // the pull request's diff answers this status; 0 = the diff
	headReads   []string // the next reads of GET /pulls/9 answer these heads, then head
	mergeBase   string   // GET /pulls/9's merge_base; "" = "old-base", which main's head ("m1") is not, "none" = no merge base
	status      string   // the combined status of every commit; "" = success, "none" = no status reported
	statusesRaw string   // when set, the statuses JSON array the combined status serves; state as status's
	statusReads []string // the commits whose status was read
	stateFail   int      // GET /pulls/9 answers 502 this many times first
	diffDelay   time.Duration
	comments    []string
	reviews     []map[string]any // POST /pulls/9/reviews bodies
	reviewAuth  []string         // and each one's Authorization header
	reviewFail  int              // the review post answers this status; 0 = 200
	calls       []string         // "review" and "merge", in order
	// raw serves GET raw of other repositories (the document repo's
	// design decisions): "owner/name/raw/<path>" to its content.
	raw map[string]string
	// tree is sf/repo's files by commit, "<path>@<commit>" to its content,
	// which GET raw at the commit and the commit's tree serve
	tree map[string]string
	// rawRefs are the refs of the raw file reads, in order
	rawRefs []string
	// diffs are other pull requests' diffs by number; 9's is diff unless
	// diffs holds one
	diffs map[int64]string
}

var gateTask = Task{ID: "t1", Status: "in-review", Objective: "Add a make check target", Repository: "sf/repo",
	SHA: "base", IssueNumber: 4, Source: "api", PRNumber: 9, Kind: "agent", Track: "direct", RequiredCapabilities: []string{policy.ClassCoder}}

func getInto[T any](t *testing.T, val converter.EncodedValue, err error) T {
	t.Helper()
	var out T
	if err != nil {
		t.Fatal(err)
	}
	if err := val.Get(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// messages are the messages of recorded call i.
func messages(ll *fakeLiteLLM, i int) []map[string]any {
	var out []map[string]any
	for _, m := range ll.chats[i]["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

func newAuditRunner(t *testing.T, fj *gateForgejo, ll *fakeLiteLLM, on bool) (*Runner, *fakeObjectStore) {
	t.Helper()
	r, _, objects := newGateRunner(t, gateTask, fj)
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	v := auditVersion(on)
	r.cfg.Policy = func() policy.Version { return v }
	return r, objects
}

func newGateRunner(t *testing.T, task Task, fj *gateForgejo) (*Runner, *fakeStore, *fakeObjectStore) {
	t.Helper()
	quickMergeWaits(t)
	r, store, objects := newActivityRunner(t, task, &prForgejo{})
	r.forgejo = &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw", Seeded: testSeeded}
	return r, store, objects
}

// quickMergeWaits bounds the wait for Forgejo's mergeability check at 5ms
// for the test.
func quickMergeWaits(t *testing.T) {
	prev, bound, poll, grace := mergeWaitBound, landChecksBound, landChecksPoll, landNoStatusGrace
	mergeWaitBound, landChecksBound, landChecksPoll, landNoStatusGrace = 5*time.Millisecond, 5*time.Millisecond, time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { mergeWaitBound, landChecksBound, landChecksPoll, landNoStatusGrace = prev, bound, poll, grace })
}

// refusal is the last message of recorded call i: the refusal a rung
// answers.
func refusal(ll *fakeLiteLLM, i int) string {
	msgs := messages(ll, i)
	s, _ := msgs[len(msgs)-1]["content"].(string)
	return s
}

func reproLine(exit int, output string) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "repro", Repro: &harness.Repro{Exit: exit, Output: output}})
	return string(b)
}

// scriptReproPods answers the gate's two pods in order, each once it
// exists: the run at the base, then the run at the head.
func scriptReproPods(kube *fakeKube, bodies ...string) {
	for i, body := range bodies {
		for {
			kube.mu.Lock()
			n := len(kube.podOrder)
			kube.mu.Unlock()
			if n > i {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		kube.scriptPods(i, body)
	}
}

// startedWithin checks the last step named step carries started (RFC3339)
// no earlier than from and no later than the step's own time.
func startedWithin(t *testing.T, objects *fakeObjectStore, step string, from time.Time) {
	t.Helper()
	m := timelineStep(t, objects, "t1", step)
	started, err := time.Parse(time.RFC3339, fmt.Sprint(m["started"]))
	if err != nil {
		t.Fatalf("%s started = %v: %v", step, m["started"], err)
	}
	at, _ := time.Parse(time.RFC3339, fmt.Sprint(m["time"]))
	if started.Before(from) || started.After(at) {
		t.Fatalf("%s started %s, want within [%s, %s]", step, started, from, at)
	}
}

// testPolicyAt reads every pin as the test policy version.
func testPolicyAt(_ context.Context, _ int64) (policy.Version, bool) {
	return testPolicyVersion(), true
}

func timeline(t *testing.T, objects *fakeObjectStore) string {
	t.Helper()
	b, _ := objects.Get(context.Background(), "sessions/t1/timeline.jsonl")
	return string(b)
}

// timelineStep is the last step named step on the task's timeline.
func timelineStep(t *testing.T, objects *fakeObjectStore, taskID, step string) map[string]any {
	t.Helper()
	b, _ := objects.Get(context.Background(), "sessions/"+taskID+"/timeline.jsonl")
	var last map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["step"] == step {
			last = m
		}
	}
	if last == nil {
		t.Fatalf("no %s step on the timeline: %s", step, b)
	}
	return last
}

// userMessage is the user message of a recorded model call.
func userMessage(chat map[string]any) string {
	msgs, _ := chat["messages"].([]any)
	user, _ := msgs[1].(map[string]any)["content"].(string)
	return user
}

// withoutReceipt drops the merge receipt's comment, which the run that
// first writes the receipt posts on every merge, from the comments the
// fakes hold: the tests that watch the other comments read the rest.
func withoutReceipt(comments []string) []string {
	return slices.DeleteFunc(slices.Clone(comments), func(c string) bool {
		return strings.HasPrefix(c, "Merge receipt of task ")
	})
}

// auditVersion is testPolicyVersion with big as the coder
// class's audit model and sf/repo's project switching the audit on.
func auditVersion(on bool) policy.Version {
	v := testPolicyVersion()
	coder := v.Document.Classes["coder"]
	coder.AuditModel = "big"
	v.Document.Classes["coder"] = coder
	v.Projects["repo"] = policy.ProjectConfig{Repository: "sf/repo", MergeRule: policy.MergeHuman, Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder, Audit: on}
	return v
}

// chatPart is the part label of a recorded call's input.
func chatPart(chat map[string]any) string {
	var in struct {
		Part string `json:"part"`
	}
	json.Unmarshal([]byte(userMessage(chat)), &in)
	return in.Part
}

func (f *gateForgejo) nextHead() string {
	if len(f.headReads) > 0 {
		h := f.headReads[0]
		f.headReads = f.headReads[1:]
		return h
	}
	return cmp.Or(f.head, "c1")
}

func (f *gateForgejo) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch p := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/sf/repo"); {
		case r.Method == "GET" && p == "/pulls/9/files":
			servePage(w, r, 2, f.files...)
		case r.Method == "GET" && strings.HasPrefix(p, "/pulls/") && strings.HasSuffix(p, ".diff"):
			n, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/pulls/"), ".diff"), 10, 64)
			if f.diffFail != 0 {
				w.WriteHeader(f.diffFail)
				return
			}
			d, ok := f.diffs[n]
			switch {
			case !ok && n == 9:
				d = f.diff
			case !ok:
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			time.Sleep(f.diffDelay)
			io.WriteString(w, d)
			if f.diffPush != "" {
				f.head = f.diffPush
			}
		case r.Method == "POST" && p == "/pulls/9/reviews":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.calls = append(f.calls, "review")
			f.reviews = append(f.reviews, body)
			f.reviewAuth = append(f.reviewAuth, r.Header.Get("Authorization"))
			if f.reviewFail != 0 {
				w.WriteHeader(f.reviewFail)
				io.WriteString(w, `{"message":"user does not have permission to review"}`)
				return
			}
			io.WriteString(w, `{"id":61,"state":"APPROVED"}`)
		case r.Method == "POST" && p == "/pulls/9/merge":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.calls = append(f.calls, "merge")
			f.merges = append(f.merges, body)
			f.mergeAuth = append(f.mergeAuth, r.Header.Get("Authorization"))
			status := f.mergeStatus[min(len(f.merges), len(f.mergeStatus))-1]
			if status == http.StatusOK {
				f.merged = true
			}
			w.WriteHeader(status)
			if f.mergeWait && status == http.StatusMethodNotAllowed && len(f.merges) <= len(f.mergeStatus) {
				io.WriteString(w, `{"message":"Please try again later"}`)
			} else {
				io.WriteString(w, `{"message":"not allowed to merge"}`)
			}
		case r.Method == "GET" && p == "/branches/main":
			io.WriteString(w, `{"commit":{"id":"m1"}}`)
		case r.Method == "POST" && p == "/pulls/9/update":
			f.updates++
			if f.updateAs != 0 {
				w.WriteHeader(f.updateAs)
				io.WriteString(w, cmp.Or(f.updateBody, `{"message":"conflict"}`))
				return
			}
			f.head = cmp.Or(f.updateHead, f.head)
			w.WriteHeader(http.StatusOK)
		case r.Method == "GET" && p == "/pulls/9":
			if f.stateFail > 0 {
				f.stateFail--
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			mergeable := !f.conflict && f.checking == 0
			f.checking = max(f.checking-1, 0)
			pr := map[string]any{"number": 9, "state": map[bool]string{true: "closed", false: "open"}[f.merged], "merged": f.merged,
				"mergeable": mergeable, "merge_base": strings.TrimSuffix(cmp.Or(f.mergeBase, "old-base"), "none"),
				"head": map[string]any{"sha": f.nextHead()}, "base": map[string]any{"ref": cmp.Or(f.base, "main")}}
			if f.merged {
				pr["merged_by"] = map[string]any{"login": cmp.Or(f.mergedBy, "factory-merge")}
				pr["merge_commit_sha"] = f.mergeCommit
			}
			json.NewEncoder(w).Encode(pr)
		case r.Method == "GET" && strings.HasPrefix(p, "/commits/") && strings.HasSuffix(p, "/status"):
			f.statusReads = append(f.statusReads, strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/status"))
			state := cmp.Or(f.status, "success")
			if state == "none" {
				io.WriteString(w, `{"state":"","statuses":[]}`)
				return
			}
			if f.statusesRaw != "" {
				fmt.Fprintf(w, `{"state":%q,"statuses":%s}`, state, f.statusesRaw)
				return
			}
			fmt.Fprintf(w, `{"state":%q,"statuses":[{"context":"ci / check","status":%q}]}`, state, state)
		case r.Method == "GET" && p == "/issues/9/comments":
			var out []map[string]any
			for i, c := range f.comments {
				out = append(out, map[string]any{"id": 801 + i, "body": c, "user": map[string]string{"login": "factory-agent"}})
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == "POST" && p == "/issues/9/comments":
			var body struct{ Body string }
			json.NewDecoder(r.Body).Decode(&body)
			f.comments = append(f.comments, body.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d}`, 800+len(f.comments))
		case r.Method == "PATCH" && strings.HasPrefix(p, "/issues/comments/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(p, "/issues/comments/"), 10, 64)
			var body struct{ Body string }
			json.NewDecoder(r.Body).Decode(&body)
			if i := int(id) - 801; i >= 0 && i < len(f.comments) {
				f.comments[i] = body.Body
			}
			io.WriteString(w, `{}`)
		case r.Method == "GET" && f.tree != nil && strings.HasPrefix(p, "/raw/"):
			c, ok := f.tree[strings.TrimPrefix(p, "/raw/")+"@"+r.URL.Query().Get("ref")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			io.WriteString(w, c)
		case r.Method == "GET" && strings.HasPrefix(p, "/git/trees/"):
			var entries []TreeEntry
			for k := range f.tree {
				if file, at, _ := strings.Cut(k, "@"); at == strings.TrimPrefix(p, "/git/trees/") {
					entries = append(entries, TreeEntry{Path: file, Type: "blob"})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": len(entries), "tree": entries})
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/raw/"):
			rest := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/")
			f.rawRefs = append(f.rawRefs, r.URL.Query().Get("ref"))
			if c, ok := f.raw[rest]; ok {
				io.WriteString(w, c)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		case r.Method == "GET" && r.URL.Path == "/api/v1/users/factory-agent/tokens":
			io.WriteString(w, `[]`)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/api/v1/users/factory-agent/tokens/"):
			w.WriteHeader(http.StatusNoContent)
		case f.mintError != "" && r.Method == "POST" && r.URL.Path == "/api/v1/users/factory-agent/tokens":
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, f.mintError)
		case r.Method == "POST" && r.URL.Path == "/api/v1/users/factory-agent/tokens":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":1,"sha1":"gate-mint-secret"}`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/git/commits/"):
			if len(f.commitFail) > 0 {
				status := f.commitFail[0]
				f.commitFail = f.commitFail[1:]
				http.Error(w, "forgejo down", status)
				return
			}
			_, sha, _ := strings.Cut(r.URL.Path, "/git/commits/")
			fmt.Fprintf(w, `{"commit":{"committer":{"email":%q}},"parents":[]}`, cmp.Or(f.committers[sha], "factory-agent@factory.local"))
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (c *answerRepairs) AddAskLine(ctx context.Context, taskID, source, line string) error {
	if source != SourceAnswerRepair {
		return fmt.Errorf("an ask line from %s, want %s", source, SourceAnswerRepair)
	}
	if c.lines == nil {
		c.lines = map[string][]string{}
	}
	if !slices.Contains(c.lines[taskID], line) {
		c.lines[taskID] = append(c.lines[taskID], line)
	}
	return nil
}

func (c *answerRepairs) CreateHumanCard(ctx context.Context, t Task, ask HumanAsk) (Task, bool, error) {
	c.filed = append(c.filed, t)
	return t, true, nil
}

func (c *answerRepairs) TaskByIssue(ctx context.Context, repository string, issueNumber int64) (Task, bool, error) {
	return Task{}, false, nil
}

func (c *answerRepairs) StandingQuestion(ctx context.Context, repository, marker string) (Task, bool, error) {
	for _, t := range c.filed {
		if t.Repository == repository && slices.Contains(humanCardWaits, t.Status) && strings.Contains(t.Objective, marker) {
			return t, true, nil
		}
	}
	return Task{}, false, nil
}

// onDecideTrack answers DecideTrack with res and err and records each
// call, with the count screened points to (nil: none).
func (h *workflowHarness) onDecideTrack(screened *int, res TrackResult, err error) *[]trackCall {
	var calls []trackCall
	h.env.OnActivity(ActivityDecideTrack, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, info []string) (TrackResult, error) {
			c := trackCall{sessions: len(h.sessions), info: strings.Join(info, "|")}
			if screened != nil {
				c.screened = *screened
			}
			calls = append(calls, c)
			return res, err
		})
	return &calls
}

// onBecomePlan answers BecomePlan with res and counts its calls.

// onBecomePlan answers BecomePlan with res and counts its calls.
func (h *workflowHarness) onBecomePlan(res PlanSwitchResult) *int {
	n := 0
	h.env.OnActivity(ActivityBecomePlan, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, sw PlanSwitch) (PlanSwitchResult, error) {
			n++
			return res, nil
		})
	return &n
}

// onThinIssue answers ThinIssue with ask and counts its calls.
func (h *workflowHarness) onThinIssue(ask string) *int {
	n := 0
	h.env.OnActivity(ActivityThinIssue, mock.Anything, "t1").Return(
		func(ctx context.Context, taskID string) (string, error) {
			n++
			return ask, nil
		})
	return &n
}

// A thin issue (the label model's yes at 0.9) files the fixed question to
// its author and starts no session: no answer in 14 days closes it as not
// reproducible, unrouted.
// trackCall is a DecideTrack call: the sessions and the screenings that
// ran before it, and the answers it was given, joined by "|".
type trackCall struct {
	sessions, screened int
	info               string
}
