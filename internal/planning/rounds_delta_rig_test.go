package planning_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// roundsGateway is a scripted chat-completions gateway: answers in order,
// past the last the last one again, each after delay.
type roundsGateway struct {
	mu       sync.Mutex
	srv      *httptest.Server
	answers  []string
	finishes []string // per answer; past the last "stop"
	statuses []int    // per answer; past the last 200
	delay    time.Duration
	chats    []map[string]any
	calls    int
}

func roundsNewGateway(answers []string, finishes []string, delay time.Duration) *roundsGateway {
	g := &roundsGateway{answers: answers, finishes: finishes, delay: delay}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tools/label") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choice":"false","p":0.99}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var chat map[string]any
		json.Unmarshal(body, &chat) // #nosec G104 -- a malformed call answers a refusal below
		g.mu.Lock()
		n := g.calls
		g.calls++
		g.chats = append(g.chats, chat)
		i := n
		if i >= len(g.answers) {
			i = len(g.answers) - 1
		}
		answer, finish, status := g.answers[i], "stop", 200
		if i < len(g.finishes) {
			finish = g.finishes[i]
		}
		if i < len(g.statuses) {
			status = g.statuses[i]
		}
		g.mu.Unlock()
		time.Sleep(g.delay)
		if status != 200 {
			http.Error(w, `{"message":"blip"}`, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": 1, "model": "fake/main",
			"choices": []any{map[string]any{"index": 0,
				"message": map[string]any{"role": "assistant", "content": answer}, "finish_reason": finish}},
			"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 45, "total_tokens": 165, "cost": 0.5},
		})
	}))
	return g
}

// chatsN is the gateway's call count.
func (g *roundsGateway) chatsN() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

// lastInput is the last call's last message's content.
func (g *roundsGateway) lastInput() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	msgs, _ := g.chats[len(g.chats)-1]["messages"].([]any)
	last, _ := msgs[len(msgs)-1].(map[string]any)
	s, _ := last["content"].(string)
	return s
}

// roundsDeltaFeature is a delta answer's card that fixes the stats.
func roundsDeltaFeature(depends ...string) string {
	list := []string{}
	list = append(list, depends...)
	deps, _ := json.Marshal(list)
	return `{"card": {"directories": [], "title": "Fix the stats", "why": "So each redirect counts once in the stats.", ` +
		`"summary": "It counts each redirect once. A test follows two redirects and reads two clicks.", "brief": "Count each redirect once.", "depends_on": ` + string(deps) +
		`, "acceptance": [{"criterion": "redirect_302", "text": "TestStats in internal/stats: two redirects: clicks 2"}]}}`
}

// roundsDeltaWorld is a world whose plan t-plan filed round 1 (three
// cards, merged) and round 2 (twelve cards, merged), redirect_302 unmet
// in the integration card's review rows, the integration card merged at
// the head its gate judged, and a delta due on the plan. Its runner's
// supervisor calls gateway.
func roundsDeltaWorld(t *testing.T, g *roundsGateway, questions ...factoryd.PlanQuestion) *world {
	t.Helper()
	w := roundsFiled(t)
	w.roundsPolicyTimeout(30 * time.Second)
	w.roundsWithCompletionSupervisor(&factoryd.SupervisorModel{GatewayURL: g.srv.URL, Token: "gw", Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}})
	w.runner.Writes = func(_ context.Context, repository, login string) (bool, error) {
		return repository == repo && login == "sebastian", nil
	}
	w.roundsSet("t-plan", "running")
	w.roundsAsk(map[string]any{"origin": kernel.ReplanRound, "revision": 1, "round": 2})
	cards := []any{roundsCardMap(t, roundsStatsCard())}
	for i := range 10 {
		cards = append(cards, roundsCardMap(t, roundsCard("extra-"+string(rune('0'+i)), "feature", "links_crud")))
	}
	cards = append(cards, roundsCardMap(t, roundsIntegration()))
	if len(questions) > 0 {
		qs := []map[string]any{}
		for _, q := range questions {
			b, err := json.Marshal(q)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			json.Unmarshal(b, &m) // #nosec G104 -- marshalled above
			qs = append(qs, m)
		}
		// stored plans keep a question however long it is: the bound is
		// the writer's door, not the revision's
		rev, _ := w.roundsStored(0)
		criteria := []any{}
		for _, c := range rev.Criteria {
			cb, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			json.Unmarshal(cb, &m) // #nosec G104 -- marshalled above
			criteria = append(criteria, m)
		}
		rev.Round = 2
		old := []any{}
		for _, c := range rev.Cards {
			c.Round = 1
			old = append(old, roundsCardMap(t, c))
		}
		for _, m := range cards {
			m.(map[string]any)["round"] = 2
		}
		all := map[string]any{"spec": map[string]any{"outcome": rev.Spec.Outcome, "glossary": rev.Spec.Glossary},
			"summary": rev.Summary, "round": 2, "outline": []any{}, "cards": append(old, cards...), "questions": qs, "criteria": criteria}
		raw, err := json.Marshal(all)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.pg.AddPlanRevision(context.Background(), "t-plan", raw, "sha-2"); err != nil {
			t.Fatal(err)
		}
	} else {
		if res, err := w.roundsFile(roundsStepCards, map[string]any{"cards": cards}); err != nil || len(res.Findings) != 0 {
			t.Fatalf("the round's filing: %+v, %v", res, err)
		}
	}
	if _, err := w.pg.DB().ExecContext(context.Background(), `UPDATE tasks SET required_capabilities = '["coder"]'::jsonb WHERE id = 't-plan'`); err != nil {
		t.Fatal(err)
	}
	ref, err := w.roundsRequest(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(ref.Filed) == 0 {
		// the stored revision's questions wait: the writers answer each
		// with its recommended choice, the confirmation confirms
		qs, _ := w.pg.PlanQuestions(context.Background(), "t-plan", 2)
		var answers []factoryd.PlanAnswer
		for i, q := range qs {
			if q.Kind == factoryd.QuestionConfirmation {
				continue
			}
			answers = append(answers, factoryd.PlanAnswer{Idx: i + 1, Text: q.Recommended})
		}
		if err := factoryd.AnswerPlanQuestions(context.Background(), w.pg, w.wf, "t-plan", 2, answers, "alice"); err != nil {
			t.Fatal(err)
		}
		w.roundsConfirm(2)
		if ref, err = w.roundsRequest(2); err != nil {
			t.Fatal(err)
		}
	}
	if len(ref.Filed) != 12 {
		t.Fatalf("the children: %+v, want 12 cards filed", ref)
	}
	w.roundsMergeByKeys(append(append([]string{"stats"}, "integration"), extraKeys(10)...))
	integration := w.cardsByKey()["integration"]
	if err := w.pg.PutCriteriaVerdicts(context.Background(), integration.ID, "review", kernel.FactoryDecider, []factoryd.CriterionVerdict{
		{Criterion: "links_crud", Verdict: "met", Kind: factoryd.CriterionTest},
		{Criterion: "redirect_302", Verdict: "unmet", Kind: factoryd.CriterionTest, Evidence: "a redirect counts twice in internal/stats", Fix: "planner"},
		{Criterion: "all_green", Verdict: "met", Kind: factoryd.CriterionInvariant},
	}); err != nil {
		t.Fatal(err)
	}
	// the integration card merged last, at the head its gate judged: its
	// rows judge main
	at := time.Now().Add(time.Hour)
	for _, e := range []kernel.Event{
		{Repository: repo, TaskID: integration.ID, Kind: kernel.EventCriteriaJudged, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, At: at.Add(-time.Hour), Detail: map[string]any{"head": "h-" + integration.ID}},
		{Repository: repo, TaskID: integration.ID, Kind: kernel.EventPullRequestMerged, Actor: factoryd.MergeUser, Via: kernel.ViaFactoryd, At: at, Detail: map[string]any{"by": factoryd.MergeUser, "head": "h-" + integration.ID}},
	} {
		if _, err := w.pg.Record(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.pg.PutPlanCatches(context.Background(), "t-plan", 2, factoryd.CatchDelta, factoryd.FinderApprover, []string{"redirect_302 grant 9"}); err != nil {
		t.Fatal(err)
	}
	w.roundsSet("t-plan", "done")
	return w
}

// extraKeys are extra-0 to extra-9.
func extraKeys(n int) []string {
	var out []string
	for i := range n {
		out = append(out, "extra-"+string(rune('0'+i)))
	}
	return out
}

// roundsMustJSON marshals v or fails the test.
func roundsMustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// roundsCardMap is card as its answer carries it, without factoryd's stamps.
func roundsCardMap(t *testing.T, c any) map[string]any {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// roundsPolicyTimeout records the fixture policy with supervisor_timeout
// set to d and runs the world's filings under it.
func (w *world) roundsPolicyTimeout(d time.Duration) {
	w.t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		w.t.Fatal(err)
	}
	files["policy.yaml"] = []byte(strings.Replace(string(files["policy.yaml"]), "supervisor_timeout: 6m", "supervisor_timeout: "+d.String(), 1))
	tree, err := policy.ParseTree(files)
	if err != nil {
		w.t.Fatal(err)
	}
	v, _, err := w.pg.RecordPolicy(context.Background(), "rounds", tree)
	if err != nil {
		w.t.Fatal(err)
	}
	w.version = v
	w.cfg.Policy = func() policy.Version { return w.version }
	w.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return w.version, true, nil }
	w.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
}

// roundsWithCompletionSupervisor rebuilds the runner with the completion
// that ends a card and sup as its supervisor model.
func (w *world) roundsWithCompletionSupervisor(sup *factoryd.SupervisorModel) {
	w.t.Helper()
	done := &factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(w.t)}
	r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj, done, w.objects, sup)
	if err != nil {
		w.t.Fatal(err)
	}
	w.runner = r
}

// roundsDeltaCard is the plan's filed delta card, by its key.
func (w *world) roundsDeltaCard() (kernel.Task, bool) {
	w.t.Helper()
	for _, c := range w.cardsByKey() {
		if strings.HasPrefix(c.PlanKey, "delta-") {
			return c, true
		}
	}
	return kernel.Task{}, false
}

// roundsCatchesOfKind counts the plan's catches of kind.
func (w *world) roundsCatchesOfKind(kind string) int {
	w.t.Helper()
	catches, err := w.pg.PlanCatches(context.Background(), "t-plan")
	if err != nil {
		w.t.Fatal(err)
	}
	n := 0
	for _, c := range catches {
		if c.Kind == kind {
			n++
		}
	}
	return n
}

// roundsOtherPlan is a second plan on the world: t-z, done, with the
// criteria plan's two cards and its criterion rows on its integration
// card, merged at the head its gate judged, and a delta due of its own.
func (w *world) roundsOtherPlan(t *testing.T, met bool) {
	t.Helper()
	ctx := context.Background()
	plan := factoryd.Plan{
		Summary: "the plan",
		Criteria: []factoryd.PlanCriterion{
			{ID: "c1", Kind: factoryd.CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
			{ID: "c2", Kind: factoryd.CriterionHuman, Claim: "the feature reads well"},
			{ID: "c3", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: "feature", Title: "Foundation", Directories: []string{"a"}},
			{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration", Directories: []string{"a"}},
		},
	}
	w.create(kernel.Task{ID: "t-z", Repository: repo, IssueNumber: 99, Source: kernel.SourceChat, Status: "done", Track: policy.TrackPlan})
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AddPlanRevision(ctx, "t-z", b, "sha"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []kernel.Task{
		{ID: "z-foundation", Parent: "t-z", PlanKey: "foundation", Status: "done"},
		{ID: "z-int", Parent: "t-z", PlanKey: "integration", Status: "merged", MergeCommit: "m1"},
	} {
		c.Kind, c.Track, c.Source, c.Repository, c.SHA = "agent", policy.TrackDirect, kernel.SourcePlan, repo, "abc123"
		w.create(c)
		if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET finished_at = now() WHERE id = $1 AND status = 'done'`, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	for _, e := range []kernel.Event{
		{Repository: repo, TaskID: "z-int", Kind: kernel.EventCriteriaJudged, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, At: at.Add(-time.Hour), Detail: map[string]any{"head": "h-z-int"}},
		{Repository: repo, TaskID: "z-int", Kind: kernel.EventPullRequestMerged, Actor: factoryd.MergeUser, Via: kernel.ViaFactoryd, At: at, Detail: map[string]any{"by": factoryd.MergeUser, "head": "h-z-int"}},
	} {
		if _, err := w.pg.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	rows := []factoryd.CriterionVerdict{
		{Criterion: "c1", Verdict: "unmet", Kind: factoryd.CriterionTest, Evidence: "x", Fix: "planner"},
	}
	if met {
		rows = []factoryd.CriterionVerdict{
			{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest},
			{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman},
			{Criterion: "c3", Verdict: "met", Kind: factoryd.CriterionInvariant},
		}
	}
	if err := w.pg.PutCriteriaVerdicts(ctx, "z-int", "review", kernel.FactoryDecider, rows); err != nil {
		t.Fatal(err)
	}
	detail := "c1 grant 3"
	if met {
		detail = "c2 grant 3"
	}
	if _, err := w.pg.PutPlanCatches(ctx, "t-z", 1, factoryd.CatchDelta, factoryd.FinderApprover, []string{detail}); err != nil {
		t.Fatal(err)
	}
	if err := w.objects.Put(ctx, "sessions/t-z/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	r := w.f.Repo(repo)
	w.f.Edit(func() {
		for len(r.Issues) < 98 {
			r.Issues = append(r.Issues, &forgetest.Issue{Number: int64(len(r.Issues) + 1), Title: "filler", State: "closed", User: "alice"})
		}
		r.Issues = append(r.Issues, &forgetest.Issue{Number: 99, Title: "Other", State: "open", User: "factory-agent"})
	})
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET required_capabilities = '["coder"]'::jsonb, process = 'spec' WHERE id = 't-z'`); err != nil {
		t.Fatal(err)
	}
}
