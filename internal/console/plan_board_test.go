package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// withLinkshort adds the project linkshort, which follows process spec, to
// the rig's projects.
func withLinkshort(r *rig) {
	r.projects.rows = append(r.projects.rows, kernel.Project{Name: "linkshort", Repository: "linkshort/linkshort", MergeRule: "human",
		Objects: "factory", Agents: "coder", File: true, GitToken: "t", Process: "spec", Tracks: testProcesses()["spec"].Tracks})
}

// col is the section of the board's column title: from its heading to the
// column's end.
func col(t *testing.T, body, title string) string {
	t.Helper()
	start := strings.Index(body, ">"+title+" <span")
	if start < 0 {
		t.Fatalf("column %q missing", title)
	}
	return body[start : start+strings.Index(body[start:], "</section>")]
}

// as logs user, a writer of the factory's project, in as a further
// session of the rig.
func (r *rig) as(t *testing.T, user string) (*http.Cookie, *session) {
	t.Helper()
	r.fg.mu.Lock()
	r.fg.user = user
	r.fg.mu.Unlock()
	if !slices.Contains(r.repoWriters["sf/code"], user) {
		r.repoWriters["sf/code"] = append(r.repoWriters["sf/code"], user)
		r.forgetWriters()
	}
	return r.loggedIn(t)
}

// planTasks are a spec's plan on linkshort, done (#1), with its cards: #2
// and #3 queued, #4 waiting on #3 and #5, #5 done; a second spec (#6)
// queued on the plan track; and two cards of the code project, #11
// running and #12 queued.
func planTasks() []cardfaces.BoardTask {
	child := func(id string, n int64, status string) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Status: status, Track: "direct", Process: "spec", Objective: fmt.Sprintf("card %d", n),
			Repository: "linkshort/linkshort", IssueNumber: n, Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: fmt.Sprintf("k%d", n)}
	}
	return []cardfaces.BoardTask{
		{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Track: "plan", Process: "spec", Objective: "Link shortener",
			Repository: "linkshort/linkshort", IssueNumber: 1}},
		{Task: child("t-c2", 2, "queued")},
		{Task: child("t-c3", 3, "queued")},
		{Task: child("t-c4", 4, "waiting-deps"), WaitingOn: "#3, #5", Dependencies: []cases.DepFact{{TaskID: "t-c3"}, {TaskID: "t-c5"}}},
		{Task: child("t-c5", 5, "done")},
		{Task: kernel.Task{ID: "t-spec2", Kind: "agent", Status: "queued", Track: "plan", Process: "spec", Objective: "Another spec",
			Repository: "linkshort/linkshort", IssueNumber: 6}},
		{Task: kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Track: "direct", Process: "maintenance", Objective: "fix the cache",
			Repository: "sf/code", IssueNumber: 11}},
		{Task: kernel.Task{ID: "t-b", Kind: "agent", Status: "queued", Track: "direct", Process: "maintenance", Objective: "an improvement",
			Repository: "sf/code", IssueNumber: 12}},
	}
}

// planRevision is a stored plan of three cards; factoryd's edges make the
// links API depend on the foundation and the integration on both.
func planRevision(task string, n int, sha string) plans.PlanRevision {
	plan, _ := json.Marshal(plans.Plan{Summary: "Foundation first, then the API, then the acceptance tests.", Cards: []plans.PlanCard{
		{Key: "integration", Role: "integration", Title: "Acceptance tests"},
		{Key: "foundation", Role: "foundation", Title: "Foundation"},
		{Key: "links-api", Role: "feature", Title: "Links API"},
	}})
	return plans.PlanRevision{TaskID: task, Revision: n, Plan: plan, SHA256: sha}
}

// failedCard is card #7 of plan t-plan, failed.
func failedCard() cardfaces.BoardTask {
	return cardfaces.BoardTask{Task: kernel.Task{ID: "t-c7", Kind: "agent", Status: "failed", Track: "direct", Process: "spec", Objective: "card 7",
		Repository: "linkshort/linkshort", IssueNumber: 7, Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: "k7"}}
}

// Retry, by an approver, files the replacement, which starts once a work slot is free. A
// refusal answers 409 with its sentence, and a writer who is no approver gets 403.
func TestRetryFilesTheReplacement(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	r.cards(t, append(planTasks(), failedCard())...)
	r.repoWriters["linkshort/linkshort"] = append(r.repoWriters["linkshort/linkshort"], "alice")
	r.forgetWriters()
	ck, s := r.loggedIn(t)
	ak, as := r.as(t, "alice")
	retry := func(ck *http.Cookie, csrf string) *httptest.ResponseRecorder {
		req := post("/tasks/t-c7/resolve", url.Values{"csrf": {csrf}, "action": {cases.ActRetry}})
		req.Header.Set("HX-Request", "true")
		return r.do(req, ck)
	}
	r.fg.calls = nil
	if rec := retry(ak, as.csrf); rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "Only the approvers of project linkshort may retry a card." ||
		len(r.retried) != 0 || len(r.fg.calls) != 0 {
		t.Fatalf("alice retries: %d %q, retried %v, forgejo %v", rec.Code, rec.Body, r.retried, r.fg.calls)
	}
	rec := retry(ck, s.csrf)
	if !pressRefreshes(rec) {
		t.Fatalf("retry: %d %.400s", rec.Code, rec.Body)
	}
	if !slices.Equal(r.retried, []string{"t-c7 by sebastian"}) || len(r.fg.labelled) != 0 {
		t.Errorf("RetryCard calls %v, labelled %v; want one call and no label", r.retried, r.fg.labelled)
	}
	r.retryErr = factoryd.ErrNoRetry("Card #7 was already retried.")
	if rec := retry(ck, s.csrf); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != "Card #7 was already retried." {
		t.Errorf("a refused retry: %d %q", rec.Code, rec.Body)
	}
	r.retryErr = errors.New("the retry of t-c7 as t-x stopped at filing its issue: forgejo 502")
	if rec := retry(ck, s.csrf); rec.Code != http.StatusInternalServerError ||
		strings.TrimSpace(rec.Body.String()) != "The card could not be retried: the retry of t-c7 as t-x stopped at filing its issue: forgejo 502. Press Retry again, or replan the card when it keeps failing." {
		t.Errorf("a failed retry: %d %q", rec.Code, rec.Body)
	}
}

// The go choice of a card that waits on a person hands its work to the factory, notes the
// new issue on the card's issue and closes it. A card whose question does not offer it, and
// a card already closed, refuse and file nothing.
func TestGoHandsTheWaitingCardOver(t *testing.T) {
	r := newRig(t)
	waiting := humanAsk("t-wait", 15, cases.QuestionChoice{Value: "go", Label: "Have the factory do it"}, cases.QuestionChoice{Value: "close", Label: "Done"})
	waiting.Objective, waiting.Source = "Bump the weekly numbers.", kernel.SourceRoutine
	nogo := humanAsk("t-nogo", 17, cases.QuestionChoice{Value: "close", Label: "Done"})
	r.cards(t, planTasks()...)
	ck, s := r.loggedIn(t)
	hand := func(id, csrf string) *httptest.ResponseRecorder {
		req := post("/tasks/"+id+"/answer", url.Values{"csrf": {csrf}, "value": {"go"}})
		req.Header.Set("HX-Request", "true")
		return r.do(req, ck)
	}
	rn := newRealAct(t, "t-nogo", 17, kernel.SourceRoutine, *nogo.Question, policy.AutonomyManual)
	rn.wire(r, "t-nogo", false)
	// the real Act refuses a value the question does not offer, before any work runs
	if rec := hand("t-nogo", s.csrf); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != "card #17 takes one of its choices, with your note beside it: Done (close)" || len(r.handed) != 0 {
		t.Fatalf("the card that offers no go: %d %q, handed %v", rec.Code, rec.Body, r.handed)
	}
	// the card's case is the real store's, and the real Act judges each go
	ra := newRealAct(t, "t-wait", 15, kernel.SourceRoutine, *waiting.Question, policy.AutonomyManual)
	ra.wire(r, "t-wait", false)
	r.goErr = factoryd.ErrNoGo("Card #15 was already handed over.")
	if rec := hand("t-wait", s.csrf); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != "Card #15 was already handed over." {
		t.Errorf("a refused go: %d %q", rec.Code, rec.Body)
	}
	r.goErr = errors.New("the go of t-wait stopped at filing its issue: forgejo 502")
	if rec := hand("t-wait", s.csrf); rec.Code != http.StatusInternalServerError ||
		strings.TrimSpace(rec.Body.String()) != "The card could not be handed to the factory: the go of t-wait stopped at filing its issue: forgejo 502. Try again in a moment." {
		t.Errorf("a failed go: %d %q", rec.Code, rec.Body)
	}
	if k := ra.caseNow(t); k.Status != cases.CaseAtHuman || len(r.fg.patched) != 0 {
		t.Fatalf("after two failed goes the case is %s and the issue patched %v; want it at the human and open", k.Status, r.fg.patched)
	}
	r.goErr, r.handed = nil, nil
	rec := hand("t-wait", s.csrf)
	if !pressRefreshes(rec) {
		t.Fatalf("the go: %d %.400s", rec.Code, rec.Body)
	}
	if !slices.Equal(r.handed, []string{"t-wait by sebastian"}) {
		t.Errorf("GoCard calls %v", r.handed)
	}
	if got := r.fg.comments["/api/v1/repos/"+raRepo+"/issues/15/comments"]; got != "The factory runs it as #16." {
		t.Errorf("the close note = %q", got)
	}
	if !slices.Equal(r.fg.patched, []string{"/api/v1/repos/" + raRepo + "/issues/15 {\"state\":\"closed\"}"}) {
		t.Errorf("the issue stays open: %v", r.fg.patched)
	}
	if k := ra.caseNow(t); k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Action != cases.AnswerGo {
		t.Errorf("the case after the go = %s %+v, want it resolved by the go", k.Status, k.Resolution)
	}
	// the first go resolved the case, so a second finds it ended and hands nothing
	if rec := hand("t-wait", s.csrf); rec.Code != http.StatusConflict || len(r.handed) != 1 {
		t.Errorf("the second go: %d %q, handed %v", rec.Code, rec.Body, r.handed)
	}
}
