package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// verdictRig is sf/code's board with a plan whose cards are done and c2
// (human) and c3 (invariant) still open: its pending criteria approval
// asks the grant or a waiver, and the review's rows stand on the
// integration card (c1 met).
func verdictRig(r *rig) {
	plan, _ := json.Marshal(factoryd.Plan{Summary: "The shortener", Criteria: []factoryd.PlanCriterion{
		{ID: "c1", Kind: factoryd.CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
		{ID: "c2", Kind: factoryd.CriterionHuman, Claim: "the pages read well"},
		{ID: "c3", Kind: factoryd.CriterionInvariant, Suite: "./internal/server"},
	}, Cards: []factoryd.PlanCard{
		{Key: "foundation", Role: "foundation", Title: "Foundation"},
		{Key: "integration", Role: "integration", Title: "Integration"},
	}})
	r.tasks.tasks = []factoryd.BoardTask{
		{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Process: "spec", Objective: "Shortener",
			Repository: "sf/code", IssueNumber: 3, Track: policy.TrackPlan}},
		{Task: kernel.Task{ID: "t-found", Kind: "agent", Status: "done", Repository: "sf/code", IssueNumber: 4,
			Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "foundation"}},
		{Task: kernel.Task{ID: "t-int", Kind: "agent", Status: "done", Repository: "sf/code", IssueNumber: 5,
			Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "integration"}},
	}
	r.tasks.plans = map[string][]factoryd.PlanRevision{"t-plan": {{TaskID: "t-plan", Revision: 1, Plan: plan, SHA256: "sha-1"}}}
	r.tasks.criteria = map[string][]factoryd.CriterionVerdict{"t-int": {
		{Criterion: "c1", Verdict: "met", Evidence: "go test ./... exits 0, 214 tests", Kind: factoryd.CriterionTest, Source: "review"},
	}}
	r.approvals.rows = append(r.approvals.rows, factoryd.ApprovalRequest{ID: 30, Kind: factoryd.ApprovalCriteria, TaskID: "t-plan",
		Project: "sf/code", Status: "pending", Reason: "criteria not met once every card of the plan ended: c2, c3",
		Spec: json.RawMessage(`{"revision":0,"task":"t-int"}`)})
	gateRanOnMain(r, "t-plan", "t-int", "rev 1 t-found:done t-int:done")
	seatRequestCases(r)
}

// gateRanOnMain records a run of plan's criteria gate at main's head for
// the plan as mark names it, so the rows on card task judge main.
func gateRanOnMain(r *rig, plan, task, mark string) {
	r.events.rows = append(r.events.rows, kernel.Event{TaskID: plan, Repository: "sf/code", Kind: kernel.EventCriteriaGateRun, At: time.Now(),
		Detail: map[string]any{"task": task, "pr": 0, "cards": mark, "outcome": "ran"}})
}

// seatRequestCases puts the case each pending request of r opens on the
// desk, as the store's desk reads every live case.
func seatRequestCases(r *rig) {
	if r.openCases == nil {
		r.openCases = map[string][]factoryd.Case{}
	}
	for _, a := range r.approvals.rows {
		for _, q := range r.requestCases(context.Background(), a.TaskID) {
			if q.req.ID == a.ID && !slices.ContainsFunc(r.openCases[a.TaskID], func(k factoryd.Case) bool { return k.ID == q.c.ID }) {
				r.openCases[a.TaskID] = append(r.openCases[a.TaskID], q.c)
			}
		}
	}
}

// criteriaCard is the plan's criteria approval on its opened card.
func criteriaCard(t *testing.T, r *rig, ck *http.Cookie) string {
	t.Helper()
	return approvalFaceOf(t, r.do(httptest.NewRequest(http.MethodGet, "/cards/t-plan/drawer?tab=overview&project=ai-software-factory-code", nil), ck).Body.String(), "t-plan")
}

// page is the opened card of t-plan at its page key, "" for the first.
func criteriaPage(t *testing.T, r *rig, ck *http.Cookie, key string) string {
	t.Helper()
	path := "/cards/t-plan/drawer?tab=overview&project=ai-software-factory-code"
	if key != "" {
		path += "&case=t-plan:" + key
	}
	return getAs(r, ck, path, false).Body.String()
}

// Each open promise of the criteria gap is a page of its own. The ask counts the unmet
// promises and says what stays blocked, and each page names its promise and offers its answers.
// Each answer posts the page's promise unseen to its case, and the full brief holds a row each.
func TestEachOpenPromiseOfAGapIsAPage(t *testing.T) {
	r := newRig(t)
	verdictRig(r)
	ck, _ := r.loggedIn(t)
	const ask = `<p class="o-question">Plan “Shortener” finished, but 2 of 3 <span class="term">promises</span> are not met. Settle each one.</p>`
	const why = `<p class="o-askwhy">Until both are settled, the plan stays open and holds production deploys.</p>`
	small := faceOf(t, needsOf(t, r, ck, "/"), "t-plan")
	for _, want := range []string{`data-case="7030.1"`, `<strong class="title">Plan “Shortener” finished, but 2 of 3 promises are not met. Settle each one.</strong>`,
		`<span class="pos" aria-live="polite">1 of 2</span>`} {
		if !strings.Contains(small, want) {
			t.Errorf("the small card lacks %s:\n%s", want, small)
		}
	}
	for i, tc := range []struct {
		key, story string
		answers    []string
		criterion  string
	}{
		{"", "<li>The plan promised: The pages read well.</li><li>No one judged it yet.</li>",
			[]string{factoryd.ActGrantCriteria, factoryd.ActAnswerCriteria + "/waive", factoryd.ActAnswerCriteria}, "c2"},
		{"7030.2", "<li>The plan promised: The tests in ./internal/server stay green.</li><li>No test checked it yet.</li>",
			[]string{factoryd.ActGrantCriteria, factoryd.ActAnswerCriteria + "/waive"}, "c3"},
	} {
		page := criteriaPage(t, r, ck, tc.key)
		block := askBlockOf(t, page)
		for _, want := range []string{fmt.Sprintf("Your call · %d of 2", i+1), ask, why, tc.story,
			`<span class="effect">Files one more card for the open promises, on the direct track&#39;s budget.</span>`} {
			if !strings.Contains(block, want) {
				t.Errorf("page %d lacks %q:\n%s", i+1, want, block)
			}
		}
		var got []string
		for _, m := range regexp.MustCompile(`class="answer[^"]*" data-answer="([^"]+)"`).FindAllStringSubmatch(block, -1) {
			got = append(got, m[1])
		}
		equal(t, fmt.Sprintf("page %d's answers", i+1), got, tc.answers)
		for _, key := range tc.answers[1:] {
			p := answerForm(t, page, key)
			if p.Action != "/tasks/t-plan/resolve" || p.Values.Get("case_id") != "7030" || p.Values.Get(key+".criterion") != tc.criterion {
				t.Errorf("page %d: %s posts %s %v; want case 7030 and promise %s", i+1, key, p.Action, p.Values, tc.criterion)
			}
		}
	}
	brief := criteriaCard(t, r, ck)
	for _, want := range []string{
		`<b>A link is stored.</b> met</p>` + "\n" + `<p class="reason">go test ./... exits 0, 214 tests</p>`,
		`<b>The pages read well.</b> open</p>`,
		`<b>The tests in ./internal/server stay green.</b> open</p>`,
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("the full brief lacks %q:\n%s", want, brief)
		}
	}
}

// The waiver records the approver's decision on one criterion and the board shows it.
// The grant approves the request and hands the planner its dues.
// An unknown criterion refuses, and so do Met and Not met, which the gap card does not offer.
func TestCriteriaGapWaiveAndGrant(t *testing.T) {
	r := newRig(t)
	verdictRig(r)
	var calls []string
	r.c.cfg.DecideCriterion = func(_ context.Context, id, cid, verdict, by, reason string) error {
		if cid != "c2" && cid != "c3" {
			return factoryd.ErrNoCriterion
		}
		calls = append(calls, fmt.Sprintf("%s %s %s by %s: %s", id, cid, verdict, by, reason))
		r.tasks.mu.Lock()
		defer r.tasks.mu.Unlock()
		r.tasks.criteria["t-int"] = append(r.tasks.criteria["t-int"], factoryd.CriterionVerdict{
			Criterion: cid, Verdict: verdict, Evidence: reason, Kind: factoryd.CriterionInvariant, Source: "approver", DecidedBy: by})
		return nil
	}
	r.c.cfg.GrantCriteria = func(_ context.Context, id, by string, approval int64) (int, error) {
		calls = append(calls, fmt.Sprintf("grant %s by %s approval %d", id, by, approval))
		return 1, nil
	}
	ck, s := r.loggedIn(t)
	board := func() string {
		return criteriaCard(t, r, ck)
	}
	rec := r.do(post("/tasks/t-plan/resolve", inCode(askForm(s.csrf, 30, factoryd.ActAnswerCriteria+"/waive", "criterion", "c3", "note", "the timeout is the provider's SLA"))), ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?project=ai-software-factory-code" {
		t.Fatalf("waive = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// the waiver settles c3: its page goes, c2's stands, and c3's row reads
	// its standing verdict
	if card := board(); !strings.Contains(card, `name="answer_criteria/waive.criterion" value="c2"`) || strings.Contains(card, `value="c3"`) ||
		!strings.Contains(card, `<b>The tests in ./internal/server stay green.</b> waived</p>`+"\n"+`<p class="reason">the timeout is the provider&#39;s SLA</p>`) {
		t.Errorf("after the waiver the card offers c3 still, or lacks its verdict:\n%s", card)
	}
	if a := r.approvals.get(30); a.Status != "pending" {
		t.Errorf("a waiver decided the request itself: %+v", a)
	}
	rec = r.do(post("/tasks/t-plan/resolve", inCode(askForm(s.csrf, 30, factoryd.ActAnswerCriteria+"/waive", "criterion", "c9", "note", "no such one"))), ck)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "The plan holds no criterion c9") {
		t.Fatalf("an unknown criterion's waiver = %d %q", rec.Code, rec.Body.String())
	}
	a := actor{s: s, via: kernel.ViaButton}
	const (
		met    = "This request records no Met for one criterion. Confirm the delivered cards with your evidence, which meets every open criterion, or waive this criterion with your reason."
		notMet = "This request records no Not met for one criterion. Grant one more bounded card for the open criteria, or waive this criterion with your reason."
	)
	for _, kind := range []string{factoryd.ApprovalCriteria, factoryd.ApprovalCriteriaRerun} {
		r.approvals.rows[len(r.approvals.rows)-1].Kind = kind
		for _, press := range [][4]string{{"c2", "met", "", met}, {"c1", "met", "", met}, {"c2", "not_met", "x", notMet}} {
			_, err := r.c.doDecide(t.Context(), a, 30, press[0], press[1], press[2])
			refusedAs(t, err, http.StatusConflict, press[3])
		}
	}
	r.approvals.rows[len(r.approvals.rows)-1].Kind = factoryd.ApprovalCriteria
	if a := r.approvals.get(30); a.Status != "pending" {
		t.Errorf("a refused press decided the request: %+v", a)
	}
	rec = r.do(post("/tasks/t-plan/resolve", inCode(askForm(s.csrf, 30, factoryd.ActGrantCriteria))), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d %q", rec.Code, rec.Body.String())
	}
	want := []string{
		"t-plan c3 waived by sebastian: the timeout is the provider's SLA",
		"grant t-plan by sebastian approval 30",
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	if a := r.approvals.get(30); a.Status != "approved" || a.DecidedBy != "sebastian" || a.DecisionNote != "granted: one more bounded card" {
		t.Errorf("the grant left the request %+v", a)
	}
	equal(t, "the decisions' events", decided(r), []string{
		"t-plan #3 map[approval:30 criterion:c3 reason:the timeout is the provider's SLA verb:waived]",
		"t-plan #3 map[approval:30 criteria:1 verb:granted]",
	})
}

// The work is enough is keyed on every child of the plan done or merged. It records the
// human's confirmation from Other actions, and a child still open shows no such answer.
// The request closes on the sweep, not here.
func TestCriteriaGapConfirm(t *testing.T) {
	r := newRig(t)
	verdictRig(r)
	var calls []string
	r.c.cfg.ConfirmDeliveredCriteria = func(_ context.Context, id, by, line string) (int, error) {
		calls = append(calls, fmt.Sprintf("confirm %s by %s: %q", id, by, line))
		return 2, nil
	}
	ck, s := r.loggedIn(t)
	// The work is enough answers the whole request, not one promise: it
	// stands in Other actions
	if p := answerForm(t, drawer(t, r, ck, "t-plan", "overview"), factoryd.ActConfirmCriteria); p.Action != "/tasks/t-plan/resolve" || p.Label != "The work is enough" {
		t.Errorf("the opened card's The work is enough posts %+v", p)
	}
	rec := r.do(post("/tasks/t-plan/resolve", inCode(askForm(s.csrf, 30, factoryd.ActConfirmCriteria))), ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?project=ai-software-factory-code" {
		t.Fatalf("confirm = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// the answer's own note reaches the confirmation through its form
	send := answerForm(t, drawer(t, r, ck, "t-plan", "overview"), factoryd.ActConfirmCriteria)
	send.Values.Set(factoryd.ActConfirmCriteria+".note", "The board shows both pages.")
	if rec := r.do(post(send.Action, send.Values), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirm with its note = %d: %s", rec.Code, rec.Body)
	}
	if want := []string{`confirm t-plan by sebastian: ""`, `confirm t-plan by sebastian: "The board shows both pages."`}; fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	// a note longer than an answer the sessions read is refused, as a
	// case's answer is, and confirms nothing
	send.Values.Set(factoryd.ActConfirmCriteria+".note", strings.Repeat("a", factoryd.MaxAnswer+1))
	if rec := r.do(post(send.Action, send.Values), ck); rec.Code != http.StatusBadRequest || len(calls) != 2 {
		t.Errorf("confirm with a note of %d bytes = %d, calls %q; want 400 and no confirmation", factoryd.MaxAnswer+1, rec.Code, calls)
	}

	// a child not done or merged shows no button
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == "t-int" {
			r.tasks.tasks[i].Status = "queued"
		}
	}
	r.tasks.mu.Unlock()
	if card := drawer(t, r, ck, "t-plan", "overview"); strings.Contains(card, `data-answer="confirm_criteria"`) {
		t.Errorf("a plan with a child still open offers The work is enough:\n%s", card)
	}
}

// A card cut into a merged successor counts as delivered, so the criteria request offers
// The work is enough. A successor still open does not. The route records the confirmation
// through the same port the face reads.
func TestCriteriaRerunDeliveredFollowsACutCardToItsSuccessor(t *testing.T) {
	r := newRig(t)
	verdictRig(r)
	cut := factoryd.BoardTask{Task: kernel.Task{ID: "t-cut-card", Kind: "agent", Repository: "sf/code", Status: "closed",
		Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "cut"}}
	succ := factoryd.BoardTask{Task: kernel.Task{ID: factoryd.SuccessorID(cut.ID), Kind: "agent", Repository: "sf/code", Status: "merged",
		Parent: "t-plan", Source: kernel.SourceSuccessor, PlanKey: "cut"}}
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, cut, succ)
	r.tasks.mu.Unlock()
	var calls []string
	r.c.cfg.ConfirmDeliveredCriteria = func(_ context.Context, id, by, line string) (int, error) {
		calls = append(calls, fmt.Sprintf("confirm %s by %s: %q", id, by, line))
		return 2, nil
	}
	ck, s := r.loggedIn(t)
	if card := drawer(t, r, ck, "t-plan", "overview"); !strings.Contains(card, `data-answer="confirm_criteria"`) {
		t.Errorf("the criteria card lacks The work is enough when the cut card's successor merged:\n%s", card)
	}
	rec := r.do(post("/tasks/t-plan/resolve", inCode(askForm(s.csrf, 30, factoryd.ActConfirmCriteria))), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("confirm = %d %q", rec.Code, rec.Body.String())
	}
	if want := []string{`confirm t-plan by sebastian: ""`}; fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}

	// an open successor keeps the button off
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == succ.ID {
			r.tasks.tasks[i].Status = "queued"
		}
	}
	r.tasks.mu.Unlock()
	if card := drawer(t, r, ck, "t-plan", "overview"); strings.Contains(card, `data-answer="confirm_criteria"`) {
		t.Errorf("a plan with a cut card whose successor is open offers The work is enough:\n%s", card)
	}
}

// A request whose promises no test checked offers Build the missing part
// too: its press reaches Act as one grant_criteria and approves the
// request.
func TestCriteriaNeverJudgedGrantsOneCard(t *testing.T) {
	r := newRig(t)
	verdictRig(r)
	r.approvals.rows[len(r.approvals.rows)-1].Kind = factoryd.ApprovalCriteriaRerun
	r.c.cfg.GrantCriteria = func(context.Context, string, string, int64) (int, error) { return 2, nil }
	ck, s := r.loggedIn(t)
	grant := answerForm(t, drawer(t, r, ck, "t-plan", "overview"), factoryd.ActGrantCriteria)
	if grant.Action != "/tasks/t-plan/resolve" || grant.Label != "Build the missing part" {
		t.Fatalf("the opened card's grant posts %+v", grant)
	}
	rec := r.do(post("/tasks/t-plan/resolve", inCode(askForm(s.csrf, 30, factoryd.ActGrantCriteria))), ck)
	if rec.Code != http.StatusSeeOther || len(r.acted) != 1 || r.acted[0].Res.Action != factoryd.ActGrantCriteria {
		t.Fatalf("approve = %d %q, Act took %+v, want one grant_criteria", rec.Code, rec.Body.String(), r.acted)
	}
	if a := r.approvals.get(30); a.Status != "approved" {
		t.Errorf("the grant left the request %+v", a)
	}
}

// Typed text on the opened card is draft state, and every typed field carries the preserve
// treatment. A press sends only its own answer's fields, and the card says what stays blocked.
func TestTheBoardKeepsTypedTextAndNamesItsClose(t *testing.T) {
	r := newRig(t)
	verdictRig(r)
	ck, _ := r.loggedIn(t)
	card := criteriaCard(t, r, ck)
	if !strings.Contains(card, `<p class="o-askwhy">Until both are settled, the plan stays open and holds production deploys.</p>`) {
		t.Errorf("the card does not say what stays blocked:\n%s", card)
	}
	ask := askBlockOf(t, drawer(t, r, ck, "t-plan", "overview"))
	for _, form := range strings.Split(ask, "<form ")[1:] {
		if n := len(regexp.MustCompile(`<input[^>]*type="text"[^>]*>|<textarea[^>]*>`).FindAllString(form, -1)); n > 1 {
			t.Errorf("an answer holds %d typed fields:\n%s", n, form)
		}
	}
	if n := len(regexp.MustCompile(`<textarea[^>]*>`).FindAllString(ask, -1)); n != 1 {
		t.Errorf("the ask holds %d typed fields, want Drop this promise's reason:\n%s", n, ask)
	}
	for _, f := range regexp.MustCompile(`<input[^>]*type="text"[^>]*>|<textarea[^>]*>`).FindAllString(card, -1) {
		if !strings.Contains(f, " hx-preserve") || !strings.Contains(f, ` id="`) {
			t.Errorf("a typed field loses its text on a swap: %s", f)
		}
	}
}

// decided are r's criterion_decided events, each its card, issue and
// detail.
func decided(r *rig) []string {
	var out []string
	for _, e := range r.events.all() {
		if e.Kind == kernel.EventCriterionDecided {
			out = append(out, fmt.Sprintf("%s #%d %v", e.TaskID, e.IssueNumber, e.Detail))
		}
	}
	return out
}

// refusedAs fails t unless err is the refusal status with msg.
func refusedAs(t *testing.T, err error, status int, msg string) {
	t.Helper()
	var no *refusal
	if !errors.As(err, &no) || no.status != status || no.msg != msg {
		t.Fatalf("the refusal = %v, want %d %q", err, status, msg)
	}
}

// humanCriteria are humanBoard's plan's criteria.
var humanCriteria = []factoryd.PlanCriterion{
	{ID: "size_bound", Kind: factoryd.CriterionTest, Claim: "every size row stays under its bound", Inputs: "GET /sizes", Expected: "3 rows"},
	{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "the sizes page reads calm", Prompt: "Judge whether the page names every size."},
	{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
	{ID: "pages_ok", Kind: factoryd.CriterionHuman, Claim: "The pages read well", Evidence: "Open /sizes and /doors at 390 px"},
	{ID: "page_links", Kind: factoryd.CriterionHuman, Claim: "Every page links home", Evidence: "the links on /help"},
}

// humanBoard is sf/code's board with plan t-plan's integration card t-int
// (#5) in review on merge request 31 (pull request #12): the gate's and
// the judgement's rows stand on it, the human criteria pages_ok and
// page_links have none, and pages_ok's proof wrote its artifact. The
// feature card t-sizes (#6) waits on merge request 32 (pull request #13).
func humanBoard() labScene {
	plan, _ := json.Marshal(factoryd.Plan{Summary: "The sizes and doors pages", Criteria: humanCriteria, Cards: []factoryd.PlanCard{
		{Key: "sizes", Role: kernel.RoleFeature, Title: "The sizes page"},
		{Key: "integration", Role: kernel.RoleIntegration, Title: "The pages together"},
	}})
	spec := json.RawMessage(`{"risk_class":"standard","head_sha":"8e3a1b0c"}`)
	return labScene{
		tasks: []factoryd.BoardTask{
			{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Process: "spec", Objective: "Sizes and doors",
				Repository: "sf/code", IssueNumber: 3}},
			{Task: kernel.Task{ID: "t-sizes", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 6, PRNumber: 13,
				Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "sizes"}},
			{Task: kernel.Task{ID: "t-int", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 5, PRNumber: 12,
				Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "integration"}},
		},
		plans: map[string][]factoryd.PlanRevision{"t-plan": {{TaskID: "t-plan", Revision: 1, Plan: plan, SHA256: "sha-1"}}},
		criteria: map[string][]factoryd.CriterionVerdict{"t-int": {
			{Criterion: "size_bound", Verdict: "met", Evidence: "blind: criterion size_bound: TestSizeBound in ./proofs/size_bound passed",
				Kind: factoryd.CriterionTest, Source: factoryd.CriteriaSourceGate},
			{Criterion: "reads_calm", Verdict: "met", Evidence: "the page names every size (model big, prompt 6b2355d78a19)",
				Kind: factoryd.CriterionJudgement, Source: factoryd.CriteriaSourceJudgement},
			{Criterion: "all_green", Verdict: "unmet", Evidence: "criterion all_green: suite ./... failed: Failed boom",
				Kind: factoryd.CriterionInvariant, Source: factoryd.CriteriaSourceGate},
		}},
		objects: map[string]string{factoryd.ArtifactKey("t-int", "pages_ok"): pagesOK("sizes: 3 rows\ndoors: 2 rows")},
		approvals: []factoryd.ApprovalRequest{
			{ID: 31, Kind: factoryd.ApprovalMerge, TaskID: "t-int", Project: "sf/code", PRNumber: 12, Status: "pending",
				Reason: "the project's merge rule is human", Spec: spec},
			{ID: 32, Kind: factoryd.ApprovalMerge, TaskID: "t-sizes", Project: "sf/code", PRNumber: 13, Status: "pending",
				Reason: "the project's merge rule is human", Spec: spec},
		},
	}
}

// pagesOK is the stored artifact pages_ok's proof wrote at 8e3a1b0c, its
// content content.
func pagesOK(content string) string {
	b, _ := json.Marshal(factoryd.GateArtifact{Criterion: "pages_ok", Name: "pages_ok.txt", Head: "8e3a1b0c", Content: content})
	return string(b)
}

// A criteria request shows through its case's page, whose Close the plan
// now is the plan's own close, open to every writer as the server's close
// is once nothing is open; Drop them and close is an approver's.
func TestACriteriaCasesPageTakesThePlansClose(t *testing.T) {
	v := &boardView{csrf: "c1", user: "ana"}
	k := card{Task: kernel.Task{ID: "t-plan", Repository: "sf/code", Status: "done", Track: policy.TrackPlan}}
	row := caseRow{Case: factoryd.Case{ID: 41, TaskID: "t-plan", Kind: factoryd.CasePlanCriteria, Status: factoryd.CaseAtHuman}}
	closePlan, _ := factoryd.AnswerOf(factoryd.AnswerClosePlan)
	if p, name := casePress(v, k, row, closePlan, closePlan.Key()); p == nil || p.Post != "/tasks/t-plan/resolve" || len(p.Values) != 1 || p.Values[0] != (hidden{"action", factoryd.ActClose}) ||
		p.DataTo != "closed" || name("note") != "close.note" {
		t.Errorf("Close the plan now on the case's page posts %+v, want the plan's own close", p)
	}
	if !mayAnswer(v, k, factoryd.AnswerClosePlan) || mayAnswer(v, k, factoryd.AnswerDropAndEnd) {
		t.Error("a writer who approves nothing: Close the plan now is not theirs, or Drop them and close is")
	}
}

// A merge request whose spec does not read says so in its own words, and
// not as rows it could not read.
func TestAMergeRequestWhoseSpecDoesNotReadSaysSo(t *testing.T) {
	r := newRig(t)
	r.tasks.set("", kernel.Task{ID: "t-res", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 21, Track: policy.TrackDirect})
	r.approvals.rows = append(r.approvals.rows, factoryd.ApprovalRequest{ID: 77, Kind: factoryd.ApprovalMerge, TaskID: "t-res", Project: "sf/code",
		Status: "pending", PRNumber: 9, Spec: json.RawMessage(`[]`)})
	ck, _ := r.loggedIn(t)
	body := drawer(t, r, ck, "t-res", "overview")
	if !strings.Contains(body, "The console could not read the merge request: the request&#39;s spec does not read") || strings.Contains(body, "could not read the criterion rows") {
		t.Errorf("the drawer does not name the spec that does not read:\n%s", body)
	}
}

// inCode is form v as the board of the code project posts it.
func inCode(v url.Values) url.Values {
	v.Set("project", "ai-software-factory-code")
	return v
}

// humanRig seeds r with humanBoard. A decided criterion lands as the
// approver's row on t-int, and the calls it took are returned.
func humanRig(r *rig) *[]string {
	s := humanBoard()
	r.tasks.tasks, r.tasks.plans, r.tasks.criteria = s.tasks, s.plans, s.criteria
	for k, v := range s.objects {
		_ = r.c.cfg.Timelines.Put(context.Background(), k, []byte(v))
	}
	r.approvals.rows = append(r.approvals.rows, s.approvals...)
	seatRequestCases(r)
	var calls []string
	r.c.cfg.DecideCriterion = func(_ context.Context, id, cid, verdict, by, reason string) error {
		i := slices.IndexFunc(humanCriteria, func(c factoryd.PlanCriterion) bool { return c.ID == cid })
		if i < 0 {
			return factoryd.ErrNoCriterion
		}
		calls = append(calls, fmt.Sprintf("%s %s %s by %s: %s", id, cid, verdict, by, reason))
		r.tasks.mu.Lock()
		defer r.tasks.mu.Unlock()
		r.tasks.criteria["t-int"] = append(r.tasks.criteria["t-int"], factoryd.CriterionVerdict{Criterion: cid, Verdict: verdict,
			Evidence: reason, Kind: humanCriteria[i].Kind, Source: factoryd.CriteriaSourceApprover, DecidedBy: by})
		return nil
	}
	return &calls
}
