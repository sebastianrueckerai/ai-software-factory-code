package factoryd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// unreadable is an object store whose Get of key fails.
type unreadable struct {
	objects.ObjectStore
	key string
}

func (u unreadable) Get(ctx context.Context, key string) ([]byte, error) {
	if key == u.key {
		return nil, errors.New("s3 down")
	}
	return u.ObjectStore.Get(ctx, key)
}

// plannerRig is plan t-plan running on linkshort before its first
// revision, its spec confirmed, filing under policy version 7; the
// project's documents are sf/docs, which docs serves with Forgejo's API.
func plannerRig(t *testing.T, docs map[string]string) (*Runner, *fakeStore) {
	t.Helper()
	plan := Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
		SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, Priority: 2, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2,
		Objective: "Link shortener\n\nBuild a link shortener."}
	fj := &planForgejo{issues: map[int64]*planIssue{1: {title: "Link shortener", poster: "alice", state: "open"}}, next: 1}
	plans := fj.srv(t).Config.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/repos/sf/docs/")
		switch {
		case !ok:
			plans.ServeHTTP(w, r)
		case strings.HasPrefix(path, "git/trees/"):
			var tree []TreeEntry
			for p := range docs {
				tree = append(tree, TreeEntry{Path: p, Type: "blob"})
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": len(tree), "tree": tree})
		case strings.HasPrefix(path, "contents/"):
			md, found := docs[strings.TrimPrefix(path, "contents/")]
			if !found {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(md)), "encoding": "base64", "sha": "b1"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	r, _, _, store := soloRig(t, plan)
	r.forgejo = &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	r.completion.Forgejo = r.forgejo
	pinned := fixtureVersion(t)
	pinned.Document.Chat = &policy.ChatConfig{DocRepo: "sf/docs"}
	r.cfg.Policy = func() policy.Version { return pinned }
	r.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return pinned, id == 7, nil }
	r.cfg.Workflows = &fakeWorkflows{}
	confirmSpec(t, store)
	return r, store
}

// withBrief is testPlan with its links-api card under brief b.
func withBrief(b BriefText) Plan {
	p := testPlan()
	c := &p.Cards[1]
	c.Title, c.Why, c.Summary = b.Title, b.Why, b.Summary
	return p
}

// deltaAnswer is a delta round's answer of the card fix-stats under b.
func deltaAnswer(t *testing.T, b BriefText) string {
	t.Helper()
	card, err := json.Marshal(map[string]any{"title": b.Title, "why": b.Why, "summary": b.Summary, "brief": "Count each redirect once.",
		"depends_on": []string{"stats"}, "directories": []string{},
		"acceptance": []map[string]string{{"criterion": "redirect_302", "text": "TestStats in internal/stats: two redirects: clicks 2"}}})
	if err != nil {
		t.Fatal(err)
	}
	return `{"card": ` + string(card) + `}`
}

// briefRefs is a project with cards #2100 and #2101, the document
// docs/plan.md with its heading phase-b, docs/board-cards.md with none,
// and two notes.md.
type briefRefs struct{}

func (briefRefs) Issue(n int) (string, string, bool) {
	switch n {
	case 2100:
		return "Narrow the close refusal to plans that hold criteria", "queued", true
	case 2101:
		return "Change two lines in the runner's build files", "waiting-human", true
	}
	return "", "", false
}

func (briefRefs) Files(path string) []string {
	switch path {
	case "docs/plan.md", "docs/board-cards.md":
		return []string{path}
	case "notes.md":
		return []string{"docs/notes.md", "guide/notes.md"}
	}
	return nil
}

func (briefRefs) Heading(file, id string) bool { return file == "docs/plan.md" && id == "phase-b" }

// SeveralAsks stands for the label model: it holds the two texts of the
// table below that name two things.
func (briefRefs) SeveralAsks(text string) bool {
	return text == "Fund it? Park it?" || text == "The plan finished. No test ran. Settle each one."
}

func (briefRefs) Err() error { return nil }

var acceptedBrief = BriefText{Title: "Narrow the close refusal to plans that hold criteria", Why: "So a plan with no criteria closes without a waiver.",
	Summary: "The console refuses to close a plan while criteria are open. This card limits the refusal to plans that hold criteria. A test closes a plan with none and one with two."}

// The skeleton's two findings and their ids: the first 12 hex of the
// sha256 of each lowercased text, by sha256sum.
const (
	findingA = "metricDivideReplans lacks e.repository = $1"
	findingB = "metricDividePlansByRounds lacks e.repository = $1"
	idA      = "d13e822977d1"
	idB      = "e190a5db3b2b"
)

var digestStart = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// digestAt is m minutes into the life of the fixtures' card.
func digestAt(m int) time.Time { return digestStart.Add(time.Duration(m) * time.Minute) }

// digestRig is a runner on a fake store, a fake object store and a Forgejo
// that answers every call 404, so the fork holds no branch of a card, with
// card t1410 filed at digestStart by a webhook: medium, budget 5, running.
// Its clock stands at digestStart until a test moves it (at).
type digestRig struct {
	r     *Runner
	store *fakeStore
	tl    *Timeline
}

func newDigestRig(change func(*Task)) digestRig {
	store := newFakeStore()
	objects := &fakeObjectStore{}
	card := Task{ID: "t1410", Kind: "agent", Repository: "sf/app", IssueNumber: 1410, Source: "webhook", Status: "running", Track: policy.TrackDirect,
		BudgetEUR: 5, CreatedAt: digestStart}
	if change != nil {
		change(&card)
	}
	store.tasks[card.ID] = card
	// the card holds the direct track's budget, 5 EUR
	cfg := testRunnerConfig()
	v := cfg.Policy()
	v.Document.Budget.TaskDefaultEUR, v.Document.Budget.PlanEUR = 5, 5
	cfg.Policy = func() policy.Version { return v }
	return digestRig{r: assemble(&runnerBase{store: store, objects: objects, cfg: cfg, now: func() time.Time { return digestStart },
		timeline: &Timeline{Objects: objects, Events: store, Store: store},
		forgejo:  &Forgejo{BaseURL: "http://forgejo.test", BotUser: "factory-agent", HTTP: &http.Client{Transport: notFoundTrips{}}}}),
		store: store, tl: &Timeline{Objects: objects}}
}

// notFoundTrips answers every request 404.
type notFoundTrips struct{}

func (notFoundTrips) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: r}, nil
}

// at moves the rig's clock to minute m.
func (g digestRig) at(m int) { g.r.now = func() time.Time { return digestAt(m) } }

// line appends a timeline line of step at minute m, by the timeline's own
// writer.
func (g digestRig) line(t *testing.T, m int, step string, detail map[string]any) {
	t.Helper()
	g.tl.now = func() time.Time { return digestAt(m) }
	if err := g.tl.Append(context.Background(), "t1410", step, detail); err != nil {
		t.Fatalf("append %s: %v", step, err)
	}
}

func (g digestRig) event(m int, kind, actor string, detail map[string]any) {
	g.store.events = append(g.store.events, Event{ID: int64(len(g.store.events) + 1), At: digestAt(m), Repository: "sf/app",
		TaskID: "t1410", IssueNumber: 1410, Kind: kind, Actor: actor, Detail: detail})
}

// session writes a session of attempt on model small from minute from to
// minute to, ended with outcome.
func (g digestRig) session(t *testing.T, from, to, attempt int, outcome string) string {
	t.Helper()
	id := fmt.Sprintf("s-%d-%d", attempt, from)
	g.line(t, from, "session_start", map[string]any{"session": id, "model": "factory/small", "attempt": attempt})
	g.line(t, to, "session_end", map[string]any{"session": id, "model": "factory/small", "attempt": attempt, "outcome": outcome,
		"summary": "done", "started": rfc3339(digestAt(from))})
	return id
}

func (g digestRig) spend(at time.Time, eur float64) {
	g.store.spends = append(g.store.spends, fakeSpend{task: "t1410", at: at, eur: eur})
}

func (g digestRig) digest(t *testing.T) CardDigest {
	t.Helper()
	d, err := g.r.CardDigest(context.Background(), "t1410")
	if err != nil {
		t.Fatalf("CardDigest: %v", err)
	}
	return d
}

// skeletonRig is the render skeleton's card: plan #1344's card on #1402,
// pushed once, reviewed with two findings the check-in confirmed, stopped
// at its session cap, granted one more session by sebastian that pushed
// nothing twice, now at the merge approval with a budget floor ask open.
// Its project flags two sessions in a row without a push.
func skeletonRig(t *testing.T) digestRig {
	g := newDigestRig(func(c *Task) {
		c.Source, c.Parent, c.PlanRevision = SourcePlan, "t1344", 2
		c.Status, c.Gate, c.SpentEUR = "in-review", GateApproval, 4.92
	})
	v := testPolicyVersion()
	v.Document.Budget.TaskDefaultEUR, v.Document.Budget.PlanEUR = 5, 5
	v.Projects["app"] = policy.ProjectConfig{Repository: "sf/app", Waits: &policy.Waits{NoPushSessions: 2}}
	g.r.cfg.Policy = func() policy.Version { return v }
	g.store.tasks["t1344"] = Task{ID: "t1344", Kind: "agent", Repository: "sf/app", IssueNumber: 1344, Track: policy.TrackPlan, PlanName: "session-metrics"}
	if _, err := g.store.AddPlanRevision(context.Background(), "t1344", mustJSON(Plan{}), "r1"); err != nil {
		t.Fatal(err)
	}
	g.store.tasks["t1402"] = Task{ID: "t1402", Kind: "agent", Repository: "sf/app", IssueNumber: 1402, Status: "done"}
	g.store.deps = map[string][]string{"t1410": {"t1402"}}
	first := g.session(t, 41, 55, 1, "pushed")
	g.line(t, 55, "pushed", map[string]any{"session": first, "branch": "factory/t1410", "commit": "a1b2c3d4e5f6a7b8"})
	// 0.19 + 22 × 0.01 = 0.41 over 23 rows inside [+41, +55); the rows at
	// +40 and +55 lie outside
	g.spend(digestAt(40), 0.50)
	g.spend(digestAt(42), 0.19)
	for i := range 22 {
		g.spend(digestAt(43).Add(time.Duration(i)*20*time.Second), 0.01)
	}
	g.spend(digestAt(55), 0.07)
	g.line(t, 58, "model_review", map[string]any{"pr": 12, "commit": "a1b2c3d4e5f6a7b8", "model": "factory/big", "verdict": "concerns",
		"summary": "two reads miss the repository", "findings": []string{findingA, findingB}, "round": 1})
	g.line(t, 62, "checkin", map[string]any{"round": 1, "decision": CheckHandover,
		"verdicts": map[string]CheckVerdict{findingA: {State: CheckConfirmed}, findingB: {State: CheckConfirmed}},
		"record":   CheckInRecord{Moment: CheckInGate, Decision: CheckHandover, ToolCalls: 4}})
	g.event(130, EventQuestionAsked, FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more session?",
		"comment": 27001, "case_kind": string(CaseSessionCap), "reason": "the card used its sessions"})
	g.event(580, EventQuestionAnswered, "sebastian", map[string]any{"answer": "Grant one session", "comment": 27002})
	g.session(t, 581, 590, 4, "no_push")
	g.session(t, 600, 610, 5, "no_push")
	g.spend(digestAt(582), 0.10)
	g.spend(digestAt(601), 0.20)
	g.store.cases = []Case{
		{ID: 1, TaskID: "t1410", Kind: CaseSessionCap, StateKey: "k-cap", Status: CaseResolved, CommentID: 27001,
			Money: &CaseMoney{Kind: string(CaseSessionCap), BudgetEUR: 5, SpentEUR: 4.10}},
		{ID: 2, TaskID: "t1410", Kind: CaseBudgetFloor, StateKey: "k-floor", Status: CaseAtHuman,
			Money: &CaseMoney{Kind: string(CaseBudgetFloor), BudgetEUR: 5, SpentEUR: 4.92}},
	}
	g.store.caseSteps = map[int64][]CaseStep{2: {{CaseID: 2, Rung: 2, Outcome: StepHandedUp}}}
	return g
}

const longDigestLines = 900

// longDigestFile is 900 lines of exactly 100 bytes each, 90,000 bytes or
// 30,000 tokens at 3 bytes, with a fact on line 1 and another among the last 50.
func longDigestFile() string {
	var b strings.Builder
	for i := 1; i <= longDigestLines; i++ {
		line := fmt.Sprintf("line %d", i)
		switch i {
		case 1:
			line = "FACT-first " + line
		case 890:
			line = "FACT-last " + line
		}
		fmt.Fprintf(&b, "%-99s\n", line)
	}
	return b.String()
}

// wideDigestFile is 20 lines of 8,600 bytes each, 172,000 bytes.
func wideDigestFile() string {
	return strings.Repeat(strings.Repeat("w", 8_599)+"\n", 20)
}
