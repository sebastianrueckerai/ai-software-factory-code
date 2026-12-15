package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A card whose merge approval pends speaks for itself in Needs you, and the four-column view
// does not also hold it in In progress, where it read as still verifying. The plans yield
// the same way.
func TestMergeApprovalYieldsTheCardInNeedsYou(t *testing.T) {
	r := newRig(t)
	r.tasks.set("", kernel.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 7, PRNumber: 9})
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if strings.Contains(col(t, body, "In progress"), `data-card="t-m"`) {
		t.Fatal("In progress holds a card whose merge approval speaks for it in Needs you")
	}
	if !strings.Contains(col(t, body, "Needs you"), `data-card="t-m"`) {
		t.Fatal("Needs you holds no approval for the card")
	}
}

// The opened merge card: its full brief holds each why-a-human entry, and
// an agent pull request on red checks asks its return and close as the
// case's own answers, with no merge.
func TestMergeDrawerRendersTheAskAndItsActions(t *testing.T) {
	r := newRig(t)
	ap := factoryd.ApprovalRequest{ID: 6, Kind: factoryd.ApprovalMerge, TaskID: "t-red", Project: "sf/code", PRNumber: 10, Status: "pending",
		Spec: json.RawMessage(`{"risk_class":"normal","red_checks":true,"why_human":["checks round 1 failed","review round 2 said the same"]}`)}
	r.approvals.rows = append(r.approvals.rows, ap)
	r.tasks.set("", kernel.Task{ID: "t-red", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 8, PRNumber: 10})
	k, err := factoryd.RequestCase(ap)
	if err != nil {
		t.Fatal(err)
	}
	k.ID, k.Status = 8, factoryd.CaseAtHuman
	r.openCases = map[string][]factoryd.Case{"t-red": {k}}
	ck, _ := r.loggedIn(t)
	body := drawer(t, r, ck, "t-red", "overview")
	if !strings.Contains(body, "<dt>Why a human</dt><dd><ul><li>checks round 1 failed</li><li>review round 2 said the same</li></ul></dd>") {
		t.Errorf("the full brief lacks the why-a-human entries:\n%s", body)
	}
	for _, key := range []string{factoryd.ActDenyMerge, factoryd.ActDenyMerge + "/reject"} {
		if f := answerForm(t, body, key); f.Action != "/tasks/t-red/resolve" || f.Values.Get("case_id") != "8" || f.Values.Get("action") != key {
			t.Errorf("the %s answer posts %s %v, want the case's resolve", key, f.Action, f.Values)
		}
	}
	if strings.Contains(askBlockOf(t, body), "Merge it") {
		t.Errorf("the red pull request's ask offers the merge:\n%s", askBlockOf(t, body))
	}
}

// A plan's integration card shows each opened proof of the plan: the original, and beside it
// the pull request's version at the head when they differ, its run at main, and the review
// model's judgment. A feature card and the board's column copy show none.
func TestDrawerShowsTheOpenedProofBesideTheRepositorysVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  map[string]string
		fail bool
		want []string
		pres int
	}{
		{"with its run at main", map[string]string{"8e3a1b0c acceptance/group_open_test.go": "v1 code"}, false, []string{
			`<pre class="proof original" tabindex="0">v1 code</pre>`, `<p class="meta">At main its run found no test of its name, as when the test does not build.</p>`,
			`<pre class="proof at-main" tabindex="0">undefined: hours.Open</pre>`,
			`<p class="meta">The review model judged that the plan&#39;s cards cannot make it pass: it needs a change in code that no card of the plan changes. No card adds hours.Open.</p>`}, 2},
		{"changed", map[string]string{"8e3a1b0c acceptance/group_open_test.go": "v2 code"}, false, []string{`<h5>group_open: acceptance/group_open_test.go, changed</h5>`,
			`<pre class="proof original" tabindex="0">v1 code</pre>`, `<pre class="proof repository" tabindex="0">v2 code</pre>`}, 2},
		{"unchanged", map[string]string{"8e3a1b0c acceptance/group_open_test.go": "v1 code"}, false, []string{`<h5>group_open: acceptance/group_open_test.go, unchanged</h5>`,
			`<pre class="proof original" tabindex="0">v1 code</pre>`}, 1},
		{"not in the pull request", nil, false, []string{`<h5>group_open: acceptance/group_open_test.go, not in the pull request</h5>`,
			`<pre class="proof original" tabindex="0">v1 code</pre>`}, 1},
		{"unread", nil, true, []string{`<p class="problem">The console could not read the opened proofs. Reload the board.</p>`}, 0},
		{"a feature card", map[string]string{"8e3a1b0c acceptance/group_open_test.go": "v2 code"}, false, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			plan, _ := json.Marshal(factoryd.Plan{Summary: "The opening hours", Cards: []factoryd.PlanCard{
				{Key: "hours", Role: kernel.RoleFeature, Title: "Hours"},
				{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration"},
			}})
			r.tasks.set("",
				kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Process: "spec", Objective: "Opening hours", Repository: "sf/code", IssueNumber: 3},
				kernel.Task{ID: "t-int", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 12, Parent: "t-plan",
					Source: kernel.SourcePlan, PlanKey: map[bool]string{true: "hours", false: "integration"}[tc.name == "a feature card"], PlanRevision: 1, PRNumber: 14})
			r.tasks.plans = map[string][]factoryd.PlanRevision{"t-plan": {{TaskID: "t-plan", Revision: 1, Plan: plan, SHA256: "sha-1"}}}
			r.tasks.proofs = map[string][]factoryd.PlanProof{"t-plan": {
				{Idx: 1, Origin: factoryd.ProofOriginCriterion, Criterion: "size_bound", ID: "size_bound", Path: "proofs/size_bound/size_bound_test.go",
					Code: "package size_bound", State: factoryd.ProofStored},
				{Idx: 2, Origin: factoryd.ProofOriginCriterion, Criterion: "group_open", ID: "group_open", Path: "acceptance/group_open_test.go",
					Code: "v1 code", State: factoryd.ProofOpened},
			}}
			if tc.name == "with its run at main" {
				r.tasks.proofs["t-plan"][1].Result, r.tasks.proofs["t-plan"][1].Output = "missing", "undefined: hours.Open"
				r.tasks.proofs["t-plan"][1].Judgment, r.tasks.proofs["t-plan"][1].Blocker = factoryd.JudgmentCannotPass, factoryd.BlockerOutside
				r.tasks.proofs["t-plan"][1].JudgmentReason = "No card adds hours.Open"
			}
			r.approvals.rows = append(r.approvals.rows, factoryd.ApprovalRequest{ID: 41, Kind: factoryd.ApprovalMerge, TaskID: "t-int",
				Project: "sf/code", PRNumber: 14, Status: "pending", Spec: json.RawMessage(`{"risk_class":"normal","head_sha":"8e3a1b0c"}`)})
			r.fg.rawAt = tc.raw
			ck, _ := r.loggedIn(t)
			r.fg.failAPI = tc.fail
			body := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-int/drawer?tab=overview", nil), ck).Body.String()
			r.fg.failAPI = false
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Fatalf("the drawer lacks %s:\n%s", w, body)
				}
			}
			if got := strings.Count(body, `<pre class="proof`); got != tc.pres || strings.Contains(body, "size_bound") {
				t.Fatalf("the drawer holds %d proof blocks, want %d, and no stored proof:\n%s", got, tc.pres, body)
			}
			board := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
			if !strings.Contains(board, `data-card="t-int"`) || strings.Contains(board, `class="proof`) {
				t.Fatal("the board's column copy of the merge card shows an opened proof, or no card")
			}
		})
	}
}

// The merged card's chain word wears the chain's own hue: red where the
// chain failed, amber while it stalls, the merged teal while it runs —
// never green words for a red chain.
func TestAMergedCardWearsItsChainState(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	card := func(id, state string) factoryd.BoardTask {
		return factoryd.BoardTask{Task: kernel.Task{ID: id, Kind: "agent", Status: "merged", Repository: "sf/code",
			PRNumber: 9, Objective: id + " change"}, ChainState: state}
	}
	r.tasks.tasks = []factoryd.BoardTask{card("t-red", "failure"), card("t-run", "running"), card("t-stall", "stalled")}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	progress := col(t, body, "In progress")
	for id, word := range map[string]string{
		"t-red":   `<span class="st st-failed"><i class="dot" aria-hidden="true"></i>chain red</span>`,
		"t-run":   `<span class="st st-merged"><i class="dot" aria-hidden="true"></i>chain running</span>`,
		"t-stall": `<span class="st st-waiting"><i class="dot" aria-hidden="true"></i>stalled</span>`,
	} {
		if face := faceOf(t, progress, id); !strings.Contains(face, word) {
			t.Errorf("In progress lacks %s wearing %s:\n%s", id, word, face)
		}
	}
}

// A card's press moves the card at once: every column names the statuses it holds, and the
// approval's answer the status of its task. The press lands in one row and answers with the
// board's refresh alone when htmx sends it, while a browser's form keeps its redirect.
func TestCardPressAnswersWithTheBoardAlone(t *testing.T) {
	r := newRig(t)
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{ID: "t-card", Kind: "agent", Status: "in-review",
		Repository: "sf/code", IssueNumber: 9, PRNumber: 9}})
	r.approvals.rows = append(r.approvals.rows, factoryd.ApprovalRequest{ID: 31, Kind: factoryd.ApprovalMerge, TaskID: "t-card",
		Project: "sf/code", PRNumber: 9, Status: "pending", Spec: json.RawMessage(`{"head_sha":"b7e04c19d2a3"}`)})
	var approved []string
	r.c.cfg.ApproveMerge = func(_ context.Context, taskID string, pr int64, approver string) error {
		approved = append(approved, fmt.Sprintf("%s #%d by %s", taskID, pr, approver))
		return nil
	}
	ck, s := r.loggedIn(t)
	for page, wants := range map[string][]string{
		"/?project=ai-software-factory-code": {`id="needs-you" data-holds="waiting-human waiting-poster">`,
			`data-holds="queued waiting-deps waiting-image">`, `data-holds="running closing waiting-agent in-review merged">`, `data-holds="done failed closed"`},
		"/cards/t-card/drawer?tab=overview": {
			`<form method="post" action="/tasks/t-card/resolve" hx-post="/tasks/t-card/resolve" class="answer" data-answer="approve_merge" data-to="in-review">`},
	} {
		body := r.do(httptest.NewRequest(http.MethodGet, page, nil), ck).Body.String()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %s", page, want)
			}
		}
	}
	form := askForm(s.csrf, 31, factoryd.ActApproveMerge)
	form.Set("project", "ai-software-factory-code")
	before := r.events.count()
	rec := r.do(htmxPost("/tasks/t-card/resolve", form), ck)
	if body := rec.Body.String(); rec.Code != http.StatusNoContent || body != "" || rec.Header().Get("HX-Trigger") != "board-refresh" {
		t.Fatalf("the htmx approve = %d (%q):\n%s", rec.Code, rec.Header().Get("HX-Trigger"), body)
	}
	if !slices.Equal(approved, []string{"t-card #9 by sebastian"}) {
		t.Fatalf("the htmx approve merged %v, want t-card #9 by sebastian", approved)
	}
	checkRows(t, r.events, before, wantRow{kind: kernel.EventMergeApproved, repo: "sf/code", taskID: "t-card", detail: map[string]any{"pr": int64(9)}})
	if rec := r.do(post("/tasks/t-card/resolve", form), ck); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?project=ai-software-factory-code" {
		t.Fatalf("the browser's approve = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

// A merge request waits for its case's face: while the case is open on its rungs the card
// stays in In progress with nothing to ask or merge. Once the case is at the human the card's
// row in Needs you asks the merge with the rungs' view and suggested answer.
func TestAMergeRequestWaitsForItsCasesFace(t *testing.T) {
	r := newRig(t)
	r.tasks.set("", kernel.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 7, PRNumber: 9})
	// the case as the request opens it, open at rung 0
	k, err := factoryd.RequestCase(r.approvals.get(4))
	if err != nil || k.Status != factoryd.CaseOpen {
		t.Fatalf("the request's case = %+v, %v; want it open", k, err)
	}
	k.ID = 41
	r.openCases = map[string][]factoryd.Case{"t-m": {k}}
	ck, _ := r.loggedIn(t)
	board := func() string { return r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String() }
	body := board()
	if needs := col(t, body, "Needs you"); strings.Contains(needs, `data-card="t-m"`) || strings.Contains(needs, "/approvals/4/") {
		t.Fatalf("Needs you lists the request while its case is open:\n%s", needs)
	}
	if progress := col(t, body, "In progress"); !strings.Contains(progress, `data-card="t-m"`) {
		t.Fatalf("In progress lacks the card whose merge case is open:\n%s", progress)
	}
	if got := drawer(t, r, ck, "t-m", "overview"); strings.Contains(got, `<section class="o-ask"`) || strings.Contains(got, "/approvals/4/") {
		t.Fatalf("the opened card offers the merge while its case is open:\n%s", got)
	}
	r.openCases["t-m"][0].Status = factoryd.CaseAtHuman
	r.caseAsks = map[int64]factoryd.CaseAsk{41: {Detail: map[string]any{"info": "The factory agent found:\n\n> The column is added with its default.",
		"preselected": map[string]any{"action": factoryd.ActApproveMerge}, "recommendation": "The migration is additive.", "recommended_by": "the factory agent"}}}
	body = board()
	if small := faceOf(t, col(t, body, "Needs you"), "t-m"); !strings.Contains(small, `<strong class="title">Merge this card&#39;s pull request?</strong>`) {
		t.Fatalf("the card's row in Needs you lacks its ask once the case is at the human:\n%s", small)
	}
	if strings.Contains(col(t, body, "In progress"), `data-card="t-m"`) {
		t.Fatal("In progress holds the card whose merge case is at the human")
	}
	page := drawer(t, r, ck, "t-m", "overview")
	for _, want := range []string{"The column is added with its default.", `action="/tasks/t-m/resolve" hx-post="/tasks/t-m/resolve" class="answer suggested" data-answer="approve_merge"`,
		`<p class="o-by">suggested by the factory agent: <span class="quote">The migration is additive.</span></p>`} {
		if !strings.Contains(page, want) {
			t.Fatalf("the opened card lacks %q once the case is at the human:\n%s", want, askBlockOf(t, page))
		}
	}
}

// A merge request whose case climbs its rungs rides no other case's row:
// card t-m's monitor flag at the human is its row in Needs you, its page
// and its opened card, each with nothing of the merge.
func TestAClimbingMergeRidesNoOtherCasesRow(t *testing.T) {
	r := newRig(t)
	r.tasks.set("", kernel.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 7, PRNumber: 9})
	r.openCases = map[string][]factoryd.Case{"t-m": {
		{ID: 41, TaskID: "t-m", Repository: "sf/code", Kind: factoryd.CaseMergeApproval, Status: factoryd.CaseOpen, OwnerRung: 2,
			Problem: "Pull request #9 waits for a merge approval", Facts: map[string]any{"approval": 4.0, "class": "high"}},
		{ID: 42, TaskID: "t-m", Repository: "sf/code", Kind: factoryd.CaseMonitorFlag, Status: factoryd.CaseAtHuman,
			Problem: "the review waits past its bound", Facts: map[string]any{"flag": "wait_over_bound"}}}}
	ck, _ := r.loggedIn(t)
	for where, path := range map[string]string{"Needs you": "/", "the case's page": "/projects/ai-software-factory-code/cards/t-m/cases/42",
		"the opened card": "/cards/t-m/drawer?tab=overview"} {
		got := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck).Body.String()
		if where == "Needs you" {
			got = col(t, got, "Needs you")
		}
		if !strings.Contains(got, "This card has waited too long for its turn. Is that fine?") || strings.Contains(got, "/approvals/4/") || strings.Contains(got, "Merge this card") {
			t.Errorf("%s: want the flag's ask with nothing of the climbing merge:\n%s", where, got)
		}
	}
}

// A merge's, a plan's and a criteria request's answer has one door, its
// case's: the request's own door takes a resource request alone, and no
// route takes a promise's verdict or a plan's confirmation by request.
func TestTheRequestDoorTakesAResourceRequestAlone(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	withRequestCards(r)
	r.fg.calls = nil
	for path, form := range map[string]url.Values{
		"/approvals/4/approve": {"csrf": {s.csrf}},
		"/approvals/4/deny":    {"csrf": {s.csrf}, "action": {"request_changes"}, "note": {"split it"}},
	} {
		rec := r.do(post(path, form), ck)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Open the card and press the answer there.") {
			t.Errorf("POST %s = %d %q, want 409 naming the card's ask", path, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/approvals/4/criterion", "/approvals/4/confirm"} {
		if rec := r.do(post(path, url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404: the route is gone", path, rec.Code)
		}
	}
	if len(r.fg.calls) != 0 || r.approvals.get(4).Status != "pending" {
		t.Errorf("a refused press acted: %q, request %s", r.fg.calls, r.approvals.get(4).Status)
	}
	if rec := r.do(post("/approvals/3/approve", url.Values{"csrf": {s.csrf}}), ck); rec.Code != http.StatusSeeOther || r.approvals.get(3).Status != "approved" {
		t.Errorf("the resource request's approve = %d, request %s", rec.Code, r.approvals.get(3).Status)
	}
}
